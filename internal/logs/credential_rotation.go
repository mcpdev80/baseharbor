package logs

import (
	"context"
	"errors"
	"fmt"
	"github.com/mcpdev80/baseharbor/internal/application"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/objectstorage"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

// RotateStorageCredentials rotates Loki's provider-owned S3 identity without
// removing healthy capacity. The replacement IAM identity is reconciled into
// the Loki runtime, the stable query endpoint is verified, and only then is the
// previous SeaweedFS identity retired.
func (d *Driver) RotateStorageCredentials(ctx context.Context) error {
	if !application.ComponentHA(d.app, "logs") {
		return errors.New("Loki platform-storage credential rotation requires HA mode")
	}
	if d.runtime == nil || d.issuer == nil {
		return errors.New("Loki platform-storage credential rotation requires managed runtime and issuer")
	}
	storageRuntime, ok := d.runtime.(objectstorage.Runtime)
	if !ok {
		return errors.New("Loki platform-storage credential rotation requires runtime object-storage administration support")
	}
	dataDir := strings.TrimSpace(d.dataDir)
	if dataDir == "" || dataDir == "." {
		var err error
		dataDir, err = bhruntime.DataDir("")
		if err != nil {
			return err
		}
	}
	placement, err := PlacementForAt(dataDir, d.namespace, d.app)
	if err != nil {
		return err
	}
	mode := logCollectionMode(d.runtime)

	reconcile := func(ctx context.Context, bucket objectstorage.PlatformBucket) error {
		files, err := ensureProviderFilesForModeAt(ctx, d.issuer, dataDir, d.namespace, d.app, mode, &bucket)
		if err != nil {
			return err
		}
		if err := d.runtime.ConfigProject(ctx, placement.Project, files.Compose, files.Env); err != nil {
			return err
		}
		return rollLokiStorageMembers(ctx, d.runtime, placement, files)
	}
	verify := func(ctx context.Context, _ objectstorage.PlatformBucket) error {
		files, err := ExistingProviderFilesAt(dataDir, d.namespace, d.app)
		if err != nil {
			return err
		}
		client, err := lokiHTTPClient(d.app, files)
		if err != nil {
			return err
		}
		endpoint, err := ProviderEndpoint(files)
		if err != nil {
			return err
		}
		if err := serviceaccess.WaitHTTPS(ctx, client, endpoint, "/ready"); err != nil {
			return fmt.Errorf("verify Loki after platform credential rotation: %w", err)
		}
		return nil
	}
	return objectstorage.RotatePlatformBucketCredentialsAt(
		ctx,
		storageRuntime,
		d.issuer,
		filepath.Clean(dataDir),
		d.namespace,
		"loki",
		objectstorage.PlatformBucketRotationHooks{
			Reconcile: reconcile,
			Verify:    verify,
			Rollback:  reconcile,
		},
	)
}

// RotateAccessPKI rotates Loki's stable HTTPS/mTLS access identity with
// old+new trust overlap, verifies the replacement path, retires the old CA,
// reprojects new-only material, and verifies the stable endpoint again.
func (d *Driver) RotateAccessPKI(ctx context.Context) error {
	if d.runtime == nil || d.issuer == nil {
		return errors.New("Loki access PKI rotation requires managed runtime and issuer")
	}
	executor, ok := d.runtime.(interface {
		ExecProject(context.Context, string, string, string, string, ...string) (string, error)
	})
	if !ok {
		return errors.New("Loki access PKI rotation requires runtime service execution")
	}
	dataDir := strings.TrimSpace(d.dataDir)
	if dataDir == "" || dataDir == "." {
		var err error
		dataDir, err = bhruntime.DataDir("")
		if err != nil {
			return err
		}
	}
	placement, err := PlacementForAt(dataDir, d.namespace, d.app)
	if err != nil {
		return err
	}
	files, err := ExistingProviderFilesAt(dataDir, d.namespace, d.app)
	if err != nil {
		return err
	}
	registrations, err := readRegistrations(files.Registrations)
	if err != nil {
		return err
	}
	policy, err := serviceaccess.Resolve(lokiAccessEnvironment(d.app, registrations), "loki", serviceaccess.AuthenticationMTLS)
	if err != nil {
		return err
	}
	ha, err := retainedLokiHA(files, placement)
	if err != nil {
		return err
	}
	// Never rotate a legacy plaintext member layout into a broken mixed
	// gateway/member configuration. Normal managed reconciliation upgrades
	// the retained topology without changing its storage/member ownership.
	compose, err := os.ReadFile(files.Compose)
	if err != nil {
		return err
	}
	for _, required := range []string{"./members/server:/run/baseharbor/loki-member:ro", "./members/gateway:/upstream:ro", "./collector-access:/run/baseharbor/loki-access:ro"} {
		if !strings.Contains(string(compose), required) {
			return errors.New("reconcile retained Loki provider to protected member access before rotating public PKI")
		}
	}
	spec := lokiGatewaySpecFor(placement, ha)
	reconcile := func() error {
		if _, err := ensureLokiGateway(ctx, d.issuer, policy, files.Dir, placement, ha); err != nil {
			return err
		}
		if err := d.runtime.ConfigProject(ctx, placement.Project, files.Compose, files.Env); err != nil {
			return err
		}
		if err := reconcileLokiAccessRuntime(ctx, d.runtime, placement, files, spec.ServiceName, ha); err != nil {
			return err
		}
		if _, err := executor.ExecProject(ctx, placement.Project, files.Compose, files.Env, spec.ServiceName,
			"/run/baseharbor/caddy", "reload", "--force", "--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile"); err != nil {
			return fmt.Errorf("reload Loki gateway TLS material: %w", err)
		}
		client, err := lokiHTTPClient(d.app, files)
		if err != nil {
			return err
		}
		endpoint, err := ProviderEndpoint(files)
		if err != nil {
			return err
		}
		verifyCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		if err := serviceaccess.WaitHTTPS(verifyCtx, client, endpoint, "/loki/api/v1/status/buildinfo"); err != nil {
			return fmt.Errorf("verify Loki after PKI reconcile: %w", err)
		}
		return nil
	}
	if err := reconcile(); err != nil {
		return fmt.Errorf("reconcile replacement Loki PKI with overlap: %w", err)
	}
	if err := serviceaccess.RetireTLSOverlap(ctx, d.issuer, policy, filepath.Join(files.Dir, "service-access", "pki")); err != nil {
		return fmt.Errorf("retire previous Loki CA: %w", err)
	}
	if err := reconcile(); err != nil {
		return fmt.Errorf("reconcile Loki after CA retirement: %w", err)
	}
	return nil
}
