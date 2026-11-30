package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/delivery"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/targetenrollment"
	"github.com/mcpdev80/baseharbor/internal/targetsession"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestRemoteApplyCandidateConsentConnectorRuntime drives the Core-side remote
// application lifecycle through an authenticated outbound Connector and the
// selected Docker/rootless-Podman runtime. The accepted digest is supplied at
// Core's request boundary; the workstation challenge/retry is covered
// separately by management remote journey tests. The test CA and admission
// registry do not qualify production enrollment or persisted certificate
// admission.
func TestRemoteApplyCandidateConsentConnectorRuntime(t *testing.T) {
	if os.Getenv("BASEHARBOR_REMOTE_APPLY_CONSENT_ACCEPTANCE") != "true" {
		t.Skip("explicit Core remote-apply Connector/runtime qualification")
	}
	engine := os.Getenv("BASEHARBOR_CONNECTOR_RUNTIME_KIND")
	image := os.Getenv("BASEHARBOR_CONNECTOR_RUNTIME_IMAGE")
	binary := os.Getenv("BASEHARBOR_TEST_CONNECTOR_BIN")
	if (engine != "docker" && engine != "podman") || !strings.Contains(image, "@sha256:") || !filepath.IsAbs(binary) {
		t.Fatal("Docker or rootless Podman, an immutable runtime image, and the exact Connector binary are required")
	}
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Setenv("BASEHARBOR_ENV", "")
	// Runtime and Core operations have a bounded test context, but the fixture
	// services must outlive it: after a timeout, Cleanup still needs a live
	// Connector route to remove any application resources published earlier.
	serviceCtx, stopServices := context.WithCancel(context.Background())
	// t.Cleanup is LIFO. Register service shutdown first so the application
	// cleanup, Connector stop, and Pool shutdown all run before it.
	t.Cleanup(stopServices)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	run := func(args ...string) string {
		t.Helper()
		output, err := exec.CommandContext(ctx, engine, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("runtime command %q failed: %v\n%s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	if engine == "podman" && run("info", "--format", "{{.Host.Security.Rootless}}") != "true" {
		t.Fatal("Podman qualification must run rootless")
	}

	base, core, _ := remoteApplicationCoreFixtureEmpty(t)
	cfg, err := deployment.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	const nodeID = "remote-apply-consent"
	access := cfg.Access["connector"]
	access.Reference = nodeID
	cfg.Access["connector"] = access
	definition := cfg.Targets["remote"]
	definition.Runtime.Provider = engine
	definition.Access.Reference = "connector"
	cfg.Targets["remote"] = definition
	cfg.DefaultTarget = "remote"
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	nodeTarget, err := cfg.ResolveTarget("remote", "")
	if err != nil {
		t.Fatal(err)
	}
	scope, err := connectorScopeForTarget(nodeTarget)
	if err != nil {
		t.Fatal(err)
	}
	connectorNode := targetsession.Node{TenantID: scope.TenantID, TargetID: scope.TargetID, NodeID: scope.NodeID, Runtime: scope.Runtime, Identity: scope.Identity()}

	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	coreIdentity := "spiffe://baseharbor/platform/core/remote-apply-consent-" + hex.EncodeToString(nonce[:])
	issuer := serviceissuer.New(t)
	nodeURI, _ := url.Parse(connectorNode.Identity)
	coreURI, _ := url.Parse(coreIdentity)
	nodeCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{CommonName: connectorNode.Identity, URIs: []*url.URL{nodeURI}, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	coreCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{CommonName: "core.test", DNSNames: []string{"core.test"}, URIs: []*url.URL{coreURI}, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	trust, err := issuer.TrustBundle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, data := range map[string][]byte{"node.crt": nodeCert.Certificate, "node.key": nodeCert.PrivateKey, "ca.pem": trust.PEM} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	serverPair, err := tls.X509KeyPair(coreCert.Certificate, coreCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(trust.PEM) {
		t.Fatal("test CA did not load")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pool := targetsession.NewPool()
	registry := remoteApplyConsentRegistry{scope: scope}
	poolBaseCtx := targetsession.WithPool(withCoreAuthority(base, core), pool)
	poolCtx, cancelPoolOperations := context.WithTimeout(poolBaseCtx, 5*time.Minute)
	// Operations are bounded, but this cancellation is deliberately registered
	// before application cleanup so Cleanup can use poolBaseCtx instead.
	t.Cleanup(cancelPoolOperations)
	serveCtx, stopServe := context.WithCancel(serviceCtx)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- pool.Serve(serveCtx, listener, &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, Certificates: []tls.Certificate{serverPair}}, registry, coreIdentity)
	}()
	t.Cleanup(func() {
		stopServe()
		_ = listener.Close()
		select {
		case err := <-serveDone:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("stop test targetsession pool: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("targetsession pool did not stop")
		}
	})
	log, err := os.Create(filepath.Join(dir, "connector.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	quadletRoot := filepath.Join(dir, "quadlets")
	if engine == "podman" {
		runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
		if !filepath.IsAbs(runtimeDir) {
			t.Fatal("rootless Podman qualification requires an absolute XDG_RUNTIME_DIR")
		}
		if directoryMissing(t, runtimeDir) {
			t.Fatal("rootless Podman qualification requires an existing XDG_RUNTIME_DIR")
		}
		runtimeInfo, err := os.Lstat(runtimeDir)
		if err != nil {
			t.Fatalf("inspect rootless Podman runtime directory: %v", err)
		}
		if runtimeInfo.Mode().Perm()&0077 != 0 {
			t.Fatalf("rootless Podman runtime directory %s is accessible by other users", runtimeDir)
		}
		containersRoot := filepath.Join(runtimeDir, "containers")
		quadletRoot = filepath.Join(runtimeDir, "containers", "systemd")
		containersRootMissing := directoryMissing(t, containersRoot)
		quadletRootMissing := directoryMissing(t, quadletRoot)
		if err := os.MkdirAll(quadletRoot, 0700); err != nil {
			t.Fatal(err)
		}
		if containersRootMissing || quadletRootMissing {
			// Remove only empty directories this test had to create. If a
			// foreign or leftover unit remains, preserve it and report the
			// cleanup failure instead of recursively deleting the shared root.
			t.Cleanup(func() {
				if quadletRootMissing {
					if err := os.Remove(quadletRoot); err != nil && !errors.Is(err, os.ErrNotExist) {
						entries, _ := os.ReadDir(quadletRoot)
						var remaining []string
						for _, entry := range entries {
							remaining = append(remaining, entry.Name())
						}
						t.Errorf("remove empty test-created Quadlet directory %s: %v; remaining entries: %v", quadletRoot, err, remaining)
						return
					}
				}
				if containersRootMissing {
					if err := os.Remove(containersRoot); err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Errorf("remove empty test-created Podman containers directory %s: %v", containersRoot, err)
					}
				}
			})
		}
	}
	connectorStateRoot := filepath.Join(dir, "connector-state")
	connector := exec.CommandContext(serviceCtx, binary, "--runtime", engine, "--core", listener.Addr().String(), "--server-name", "core.test", "--core-identity", coreIdentity,
		"--tenant-id", scope.TenantID, "--target-id", scope.TargetID, "--node-id", scope.NodeID,
		"--state-root", connectorStateRoot, "--quadlet-root", quadletRoot,
		"--cert", filepath.Join(dir, "node.crt"), "--key", filepath.Join(dir, "node.key"), "--ca", filepath.Join(dir, "ca.pem"))
	connector.Stdout, connector.Stderr = log, log
	if err := connector.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopRemoteApplyConnector(t, connector)
	})
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := pool.LiveCapabilities(scope); err == nil {
			break
		}
		if time.Now().After(deadline) {
			data, _ := os.ReadFile(log.Name())
			t.Fatalf("real Connector did not establish its authenticated session: %s", data)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}

	t.Setenv(application.ProviderScopeEnv("postgresql"), "application")
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Setenv("BASEHARBOR_ENV", "")
	t.Chdir(t.TempDir())
	if err := os.WriteFile("compose.yaml", []byte("name: remote-consent-"+hex.EncodeToString(nonce[:])+"\nservices:\n  api:\n    image: "+image+"\n    user: '1000:1000'\n    healthcheck:\n      test: [CMD, /bin/sh, -ec, 'test -f /tmp/ready']\n      interval: 1s\n      timeout: 1s\n      retries: 10\n    command: [/bin/sh, -ec, 'printf ready >/tmp/ready; exec sleep 300']\n"), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := application.WithWorkloadComponents(application.New("remote-consent-"+hex.EncodeToString(nonce[:]), "dev", false, false, false), "api")
	mustWriteInitializedAuthoredManifest(t, application.RepositoryManifestName, manifest)
	resolved, err := resolveApplication(poolCtx, application.DefaultStore(), nil, "apply")
	if err != nil {
		t.Fatal(err)
	}
	submission, _ := candidateSubmissionForResolvedApp(poolCtx, resolved)
	wantDigest := delivery.CandidateConsentDigest(submission)
	if wantDigest == "" {
		t.Fatal("resolved remote candidate has no canonical consent digest")
	}
	t.Cleanup(func() {
		// Activation follows durable publication of this exact deployment's
		// receipt. Cleanup uses only that nonce-scoped receipt; it never sweeps
		// the selected engine or resets provider volumes.
		record, err := deployment.LoadDeploymentRecord(resolved.DeploymentIdentity)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err != nil {
			t.Errorf("read test-owned deployment record before cleanup: %v", err)
			return
		}
		if record.Applied.RemoteProject == nil {
			// A pending record is durable before Publish starts, but Publish
			// can finish remote Stage and then lose its response or fail while
			// saving the returned receipt. There is no receipt-bound delete
			// operation for that ambiguous case, so do not claim it was clean.
			t.Errorf("test-owned deployment has no durable remote project receipt; a partial Publish may have staged an artifact that this route cannot safely identify or remove")
			return
		}
		cleanupCtx, stop := context.WithTimeout(poolBaseCtx, time.Minute)
		defer stop()
		runtime, intent, err := restoreRemoteApplication(cleanupCtx, resolved)
		if err != nil {
			t.Errorf("restore test-owned remote application for cleanup: %v", err)
			return
		}
		if err := runtime.DestroyApplication(cleanupCtx, intent, false); err != nil {
			t.Errorf("remove test-owned remote application: %v", err)
		}
	})

	for _, accepted := range []bool{false, true} {
		var output strings.Builder
		var pendingObserved bool
		var persistedPending deployment.DeploymentRecord
		var observerErr error
		var beforeRuntime, beforeQuadlets string
		if !accepted {
			beforeRuntime = remoteApplyRuntimeSnapshot(t, run)
			beforeQuadlets = remoteApplyDirectorySnapshot(t, quadletRoot)
		}
		runCtx := poolCtx
		if accepted {
			runCtx = withCandidateConsentDigest(runCtx, wantDigest)
			runCtx = withCandidateConsentPendingObserverForTest(runCtx, func() {
				pendingObserved = true
				persistedPending, observerErr = deployment.LoadDeploymentRecord(resolved.DeploymentIdentity)
			})
		}
		cliErr := executeRemoteApplicationApply(runCtx, resolved, &output)
		if !accepted {
			if cliErr == nil {
				t.Fatal("remote candidate without an explicit accepted digest unexpectedly applied")
			}
			if !strings.Contains(output.String(), "confirm-hash") || !strings.Contains(output.String(), "Re-run with --confirm-candidate") || strings.Contains(output.String(), "[y/N]") {
				t.Fatalf("remote challenge did not stay display-only and fail closed: %v\n%s", cliErr, output.String())
			}
			if _, err := deployment.LoadDeploymentRecord(resolved.DeploymentIdentity); err == nil {
				t.Fatal("refused candidate wrote a deployment record")
			}
			if got := remoteApplyRuntimeSnapshot(t, run); got != beforeRuntime {
				t.Fatalf("refused candidate changed remote runtime resources\nbefore:\n%s\nafter:\n%s", beforeRuntime, got)
			}
			if got := remoteApplyDirectorySnapshot(t, quadletRoot); got != beforeQuadlets {
				t.Fatalf("refused candidate changed Quadlet files\nbefore:\n%s\nafter:\n%s", beforeQuadlets, got)
			}
			if entries, err := os.ReadDir(filepath.Join(connectorStateRoot, "staging", "bundles")); err == nil && len(entries) != 0 {
				t.Fatalf("refused candidate staged remote artifacts: %v", entries)
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("inspect remote staging after refusal: %v", err)
			}
			continue
		}
		if cliErr != nil {
			var diagnostics strings.Builder
			if observedRuntime, _, restoreErr := restoreRemoteApplication(poolCtx, resolved); restoreErr != nil {
				fmt.Fprintf(&diagnostics, "restore published remote runtime for diagnostics: %v\n", restoreErr)
			} else if observed, observeErr := observedRuntime.Observe(poolCtx); observeErr != nil {
				fmt.Fprintf(&diagnostics, "observe published remote runtime for diagnostics: %v\n", observeErr)
			} else {
				fmt.Fprintf(&diagnostics, "published remote service observations: %+v\n", observed)
			}
			connectorLog, _ := os.ReadFile(log.Name())
			t.Fatalf("remote apply with the client's accepted digest failed: %v\n%s\n%sconnector log:\n%s", cliErr, output.String(), diagnostics.String(), connectorLog)
		}
		shown := consentHashFromOutput(output.String())
		if shown == "" {
			t.Fatalf("successful remote apply did not show an exact candidate hash:\n%s", output.String())
		}
		if shown != wantDigest {
			t.Fatalf("remote route showed candidate hash %q, want independently computed canonical digest %q", shown, wantDigest)
		}
		if strings.Contains(output.String(), "[y/N]") {
			t.Fatalf("Core unexpectedly consumed interactive terminal consent:\n%s", output.String())
		}
		if !pendingObserved {
			t.Fatal("accepted remote route did not reach the synchronous pending-record observer")
		}
		if observerErr != nil {
			t.Fatalf("read test-owned pending deployment record at the durable write boundary: %v", observerErr)
		}
		if persistedPending.Consent == nil || persistedPending.Consent.Digest != shown || persistedPending.Consent.By != "operator" {
			t.Fatalf("durable pending consent does not match the exact accepted candidate hash %q: persisted=%+v", shown, persistedPending.Consent)
		}
		record, err := deployment.LoadDeploymentRecord(resolved.DeploymentIdentity)
		if err != nil {
			t.Fatal(err)
		}
		if record.Applied.RemoteProject == nil || record.Observed.State != "ready" || !record.Observed.Ready {
			t.Fatalf("remote publication/application was not retained as verified: state=%+v applied=%+v", record.Observed, record.Applied.RemoteProject)
		}
		// A successful remote submission does not authorize a later request. A
		// retry at the write boundary without a fresh accepted digest fails
		// closed and leaves the verified record untouched.
		if _, err := recordDeploymentBeforeMutation(poolCtx, resolved, "applying", ""); !errors.Is(err, errConsentRequiredForCandidateSubmission) {
			t.Fatalf("retry without a fresh confirmation did not fail closed: %v", err)
		}
		afterRetry, err := deployment.LoadDeploymentRecord(resolved.DeploymentIdentity)
		if err != nil {
			t.Fatal(err)
		}
		if afterRetry.Applied.RemoteProject == nil || afterRetry.Applied.RemoteProject.BundleID != record.Applied.RemoteProject.BundleID ||
			afterRetry.Observed.State != "ready" || !afterRetry.Observed.Ready {
			t.Fatalf("refused retry changed the verified deployment record: before=%+v after=%+v", record, afterRetry)
		}
	}
}

func remoteApplyRuntimeSnapshot(t *testing.T, run func(...string) string) string {
	t.Helper()
	var snapshot strings.Builder
	for _, args := range [][]string{{"ps", "-aq"}, {"network", "ls", "-q"}, {"volume", "ls", "-q"}, {"images", "-q"}} {
		fmt.Fprintf(&snapshot, "%s\n%s\n", strings.Join(args, " "), run(args...))
	}
	return snapshot.String()
}

func remoteApplyDirectorySnapshot(t *testing.T, root string) string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "<absent>"
		}
		t.Fatalf("read runtime-owned directory %s: %v", root, err)
	}
	var snapshot strings.Builder
	for _, entry := range entries {
		fmt.Fprintf(&snapshot, "%s\n", entry.Name())
		if entry.Type().IsRegular() {
			data, err := os.ReadFile(filepath.Join(root, entry.Name()))
			if err != nil {
				t.Fatalf("read runtime-owned file %s: %v", entry.Name(), err)
			}
			fmt.Fprintf(&snapshot, "%x\n", sha256.Sum256(data))
		}
	}
	return snapshot.String()
}

func directoryMissing(t *testing.T, path string) bool {
	t.Helper()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil {
		t.Fatalf("inspect test runtime directory %s: %v", path, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("test runtime path %s is not a real directory", path)
	}
	return false
}

func stopRemoteApplyConnector(t *testing.T, connector *exec.Cmd) {
	t.Helper()
	if connector == nil || connector.Process == nil {
		return
	}
	if err := connector.Process.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("request graceful test Connector shutdown: %v", err)
	}
	waited := make(chan error, 1)
	go func() { waited <- connector.Wait() }()
	select {
	case <-waited:
		return
	case <-time.After(3 * time.Second):
	}
	if err := connector.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("force-stop test Connector after graceful shutdown timeout: %v", err)
	}
	select {
	case <-waited:
	case <-time.After(3 * time.Second):
		t.Error("test Connector did not exit after force-stop")
	}
}

type remoteApplyConsentRegistry struct{ scope targetenrollment.Scope }

func (r remoteApplyConsentRegistry) AdmitCertificate(_ context.Context, scope targetenrollment.Scope, serial string, expires time.Time) error {
	if scope != r.scope || serial == "" || !expires.After(time.Now()) {
		return targetenrollment.ErrDenied
	}
	return nil
}

func consentHashFromOutput(output string) string {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "confirm-hash" && len(fields[1]) == 64 {
			return fields[1]
		}
	}
	return ""
}
