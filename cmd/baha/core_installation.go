package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/health"
	"github.com/mcpdev80/baseharbor/internal/hostresource"
	"github.com/mcpdev80/baseharbor/internal/identityprovider"
	"github.com/mcpdev80/baseharbor/internal/machine"
	platformopenbao "github.com/mcpdev80/baseharbor/internal/openbao"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/stableid"
)

func selectInstallationRole(reader *bufio.Reader, out io.Writer) (coreinstallation.MachineRole, error) {
	fmt.Fprintln(out, "Is this installation running on a machine where you write code?")
	fmt.Fprintln(out, "  1. Yes, this is a development machine")
	fmt.Fprintln(out, "  2. No, this is a deployment machine")
	fmt.Fprint(out, "Choice [1]: ")
	answer, err := reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "", "1", "yes", "y":
		return coreinstallation.Development, nil
	case "2", "no", "n":
		return coreinstallation.Deployment, nil
	default:
		return "", errors.New("choose development or deployment machine")
	}
}

func installCore(ctx context.Context, in io.Reader, out io.Writer, opts runtimeUpOptions) (coreinstallation.State, error) {
	ctx = withAssumeYes(ctx, opts.Yes)
	interactive := !opts.Yes && !noInput(ctx) && readerIsTerminal(in)
	if interactive {
		in = bufio.NewReader(in)
	}
	target, err := effectiveTarget(ctx)
	if err != nil {
		return coreinstallation.State{}, err
	}
	if err := checkBoundCoreTarget(ctx, target); err != nil {
		return coreinstallation.State{}, err
	}
	if target.AccessProvider != "" && !isLocalRuntimeAccessProvider(target.AccessProvider) {
		return coreinstallation.State{}, machine.NewError(machine.ErrorCapabilityMissing,
			"Core bootstrap requires a local installation Target.", "Select the installation's local Core Target.", false)
	}
	root, err := targetRuntimeStateRoot(target)
	if err != nil {
		return coreinstallation.State{}, err
	}
	dataRoot, err := targetDataRoot(target)
	if err != nil {
		return coreinstallation.State{}, err
	}
	if _, err := authorizeCoreStartup(ctx, target, opts.ControlPlaneOnly); err != nil {
		return coreinstallation.State{}, err
	}
	unlock, err := lockApplicationTargetLifecycle(resolvedApplication{Target: target, TargetStateRoot: dataRoot}, false)
	if err != nil {
		return coreinstallation.State{}, err
	}
	defer unlock()
	localBootstrap, err := authorizeCoreStartup(ctx, target, opts.ControlPlaneOnly)
	if err != nil {
		return coreinstallation.State{}, err
	}
	role := opts.MachineRole
	if role == "" {
		role = coreinstallation.MachineRole(os.Getenv("BASEHARBOR_INSTALLATION_MACHINE_ROLE"))
	}
	existing, err := coreinstallation.Load(root)
	if err == nil {
		if role == "" {
			role = existing.Spec.MachineRole
		}
		if !opts.HA {
			opts.HA = existing.Spec.HA
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return coreinstallation.State{}, err
	}
	if role == "" {
		if interactive {
			role, err = selectInstallationRole(bufio.NewReader(in), out)
			if err != nil {
				return coreinstallation.State{}, err
			}
		} else {
			role = coreinstallation.Development
		}
	}
	spec := coreinstallation.Spec{Target: target.Name, Runtime: target.RuntimeProvider, MachineRole: role, HA: opts.HA}
	var compose bhruntime.RuntimeProvider
	var files bhruntime.Files
	term := cli.NewTerminal(ctx, out, out)
	steps := coreinstallation.Steps{
		LocalBootstrap: localBootstrap,
		Preflight: func(ctx context.Context, state coreinstallation.State) error {
			// Existing owned resources are reconciled rather than budgeted a second time.
			estimate, err := hostresource.EstimateCore(opts.HA, state.Capabilities)
			if err != nil {
				return err
			}
			fmt.Fprintln(out, "BaseHarbor Core: SQL + Secrets + Identity. Console is optional.")
			fmt.Fprintln(out, "Placement: installation shared realization; application isolation can add provider instances and resource use.")
			fmt.Fprintln(out, "Measured Core idle/startup memory: unavailable until this runtime is sampled.")
			fmt.Fprintln(out, "Shared Docker reference: about 2.6 GiB idle; sampled startup peak up to 4.73 GiB. Other hosts/topologies may differ.")
			if !state.Capabilities["sql"] {
				path, _, err := preflightNewTargetRecoveryFile(ctx, opts.RecoveryFile)
				if err != nil {
					return err
				}
				opts.RecoveryFile = path
			}
			return runHostMemoryPreflight(ctx, in, out, bhruntime.ProviderKind(target.RuntimeProvider), estimate, true)
		},
		SQL: func(ctx context.Context, state coreinstallation.State) error {
			// Existing provider lifecycle already performs ownership, config and TLS checks.
			start := runtimeUpGuidedProviders
			if localBootstrap {
				start = materializeControlPlaneProviders
			}
			if err := start(ctx, in, out, opts); err != nil {
				return err
			}
			var err error
			compose, files, err = openBaoRuntime(ctx)
			return err
		},
		Secrets: func(ctx context.Context, state coreinstallation.State) error {
			return progress(ctx, term, "Initialize and secure Core Secrets", func(progressOut io.Writer) error {
				if localBootstrap {
					return initializeCoreBootstrapSecrets(ctx, in, progressOut, opts, compose, files)
				}
				return ensureRepositoryOpenBaoReady(ctx, in, progressOut, io.Discard, opts)
			})
		},
		Identity: func(ctx context.Context, state coreinstallation.State) (string, error) {
			var issuer string
			err := progress(ctx, term, "Configure Core Identity", func(io.Writer) error {
				dataDir, err := targetDataRoot(target)
				if err != nil {
					return err
				}
				issuer, err = identityprovider.EnsureCoreIdentity(ctx, compose, platformopenbao.NewServiceIssuer(compose, files), dataDir, target.Name, state.ID, state.Spec.HA)
				return err
			})
			return issuer, err
		},
		Verify: func(ctx context.Context, state coreinstallation.State) error {
			return progress(ctx, term, "Verify SQL, Secrets and Identity", func(io.Writer) error {
				_, ready := health.Format(health.RuntimeChecksForFiles(files))
				if !ready {
					return machine.NewError(machine.ErrorVerificationFailed, "Core SQL/Secrets are not ready.", "Inspect the selected installation before continuing the application.", true)
				}
				if err := platformopenbao.CheckManager(ctx, compose, files); err != nil {
					return err
				}
				dataDir, err := targetDataRoot(target)
				if err != nil {
					return err
				}
				return identityprovider.VerifyCoreIdentity(ctx, dataDir, target.Name, state.ID, state.IdentityIssuer)
			})
		},
	}
	// Explicit Core takes precedence over an application-created projection.
	// Invalidate its origin under the Target-wide lock before any provider mutation.
	if err := clearAppControlPlaneOrigin(root); err != nil {
		return coreinstallation.State{}, fmt.Errorf("clear application origin for Core takeover: %w", err)
	}
	if err := ensureTargetDockerBinding(ctx, target); err != nil {
		return coreinstallation.State{}, err
	}
	// Owned-authority passthrough: when this serve process is a management host
	// that already owns the durable installation state root (the server holds the
	// kernel lifecycle lock on it for its whole lifetime), execute the Core
	// lifecycle on the owned authority instead of acquiring a second,
	// non-reentrant lifecycle lock on the same root — which would dead-lock the
	// owning server. The management-host test proves the same-host lifecycle op
	// succeeds through this path.
	if owned := ownedHostStateRoot(ctx); owned != "" && owned == root {
		state, rerr := coreinstallation.Run(ctx, root, spec, steps)
		if rerr == nil {
			fmt.Fprintln(out, "BaseHarbor Core READY: SQL + Secrets + Identity.")
			fmt.Fprintln(out, "Next: run 'baha platform local status' and 'baha platform local doctor'.")
		}
		return state, rerr
	}
	state, err := coreinstallation.Run(ctx, root, spec, steps)
	if err == nil {
		fmt.Fprintln(out, "BaseHarbor Core READY: SQL + Secrets + Identity.")
		if localBootstrap {
			fmt.Fprintln(out, "Next: run 'baha access tenant init -e dev' and select Managed/shared Keycloak to sign in as the first tenant owner.")
		} else {
			fmt.Fprintln(out, "Next: run 'baha platform local status' and 'baha platform local doctor'.")
		}
	}
	return state, err
}

func initializeCoreBootstrapSecrets(ctx context.Context, in io.Reader, out io.Writer, opts runtimeUpOptions, compose bhruntime.RuntimeProvider, files bhruntime.Files) error {
	return ensureOpenBaoReady(ctx, in, out, opts,
		func(path string) error {
			initCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			return initializeOwnedOpenBao(initCtx, compose, files, path, func(detail string) { cli.ReportActivityDetail(out, detail) })
		},
		func(path string) error {
			unsealCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			return unsealOwnedOpenBao(unsealCtx, compose, files, path)
		})
}

func ensureCoreRuntimeImage(ctx context.Context, target deployment.ResolvedTarget, out io.Writer) error {
	provider, err := detectRuntimeForTarget(ctx, target)
	if err != nil {
		return err
	}
	return pullCoreRuntimeImage(ctx, provider, out)
}

func pullCoreRuntimeImage(ctx context.Context, provider bhruntime.RuntimeProvider, out io.Writer) error {
	if handled, err := ensureMatchingDevelopmentRuntimeImage(ctx, provider, out); handled {
		return err
	}
	image := strings.TrimSpace(os.Getenv("BASEHARBOR_RUNTIME_IMAGE"))
	if image == "" {
		image = defaultRuntimeImage(version)
	}
	if err := pullResolvedRuntimeImageProgress(ctx, provider, image, "", func(detail string) {
		cli.ReportActivityDetail(out, detail)
	}); err != nil {
		return fmt.Errorf("ensure BaseHarbor runtime image before Core setup: %w", err)
	}
	return nil
}

func coreRequired() error {
	return &machine.Error{Code: machine.ErrorCapabilityMissing, CauseCode: "core_required", Message: "BaseHarbor needs its Core services before the first application can run.", Next: "Request the installation's Core bootstrap operation explicitly, then continue the original application operation.", Retryable: true}
}

func requireApplicationCore(ctx context.Context, in io.Reader, out io.Writer) error {
	target, remote, err := applicationCoreTarget(ctx)
	if err != nil {
		return err
	}
	root, err := targetRuntimeStateRoot(target)
	if err != nil {
		return err
	}
	state, err := coreinstallation.Load(root)
	if err == nil && state.Ready {
		if state.Spec.Target != target.Name || state.Spec.Runtime != target.RuntimeProvider {
			return machine.NewError(machine.ErrorOwnershipAmbiguous, "Core belongs to a different installation selection.", "Select the owning installation.", false)
		}
		files, err := bhruntime.ExistingFilesForProject(root, targetRuntimeProjectName(target))
		if err != nil {
			return err
		}
		_, ready := health.Format(health.RuntimeChecksForFiles(files))
		if ready {
			// Probe real Identity discovery; cached READY is never proof of a live provider.
			issuer := state.IdentityIssuer
			dataDir, err := targetDataRoot(target)
			if err != nil {
				return err
			}
			return identityprovider.VerifyCoreIdentity(ctx, dataDir, target.Name, state.ID, issuer)
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if remote {
		return coreRequired()
	}
	if noInput(ctx) || (!readerIsTerminal(in) && !isBufferedCoreInput(in)) {
		if !assumeYes(ctx) {
			return coreRequired()
		}
	}
	role := coreinstallation.MachineRole("")
	if !assumeYes(ctx) {
		reader, ok := in.(*bufio.Reader)
		if !ok {
			reader = bufio.NewReader(in)
		}
		fmt.Fprintln(out, "BaseHarbor needs its Core services before the first application can run.")
		yes, err := promptYesNo(reader, out, "Set them up now?", true)
		if err != nil {
			return err
		}
		if !yes {
			return coreRequired()
		}
		if state.ID == "" {
			role, err = selectInstallationRole(reader, out)
			if err != nil {
				return err
			}
		}
		in = reader
	}
	_, err = applicationCoreBootstrap(ctx, in, out, runtimeUpOptions{Yes: true, ControlPlaneOnly: true, MachineRole: role})
	return err
}

func isBufferedCoreInput(in io.Reader) bool { _, ok := in.(*bufio.Reader); return ok }

// Shared application prerequisite, injectable at construction boundaries in tests.
var applicationCorePrerequisite = requireApplicationCore

var applicationCoreBootstrap = installCore

type applicationInputKey struct{}

func applicationInput(ctx context.Context, fallback io.Reader) io.Reader {
	if in, ok := ctx.Value(applicationInputKey{}).(io.Reader); ok {
		return in
	}
	return fallback
}

func withApplicationInput(ctx context.Context, in io.Reader) context.Context {
	if readerIsTerminal(in) {
		return context.WithValue(ctx, applicationInputKey{}, bufio.NewReader(in))
	}
	return ctx
}

// appControlPlaneOrigin records the acknowledged application operation that
// created the selected native projection. The installation remains its owner.
type appControlPlaneOrigin struct {
	InstallationID string `json:"installation_id"`
	TargetBinding  string `json:"target_binding"`
	DeploymentID   string `json:"deployment_id"`
	ConsentDigest  string `json:"consent_digest"`
	OwnerDigest    string `json:"owner_digest"`
	nativeAbsent   bool
}

const appControlPlaneOriginKey = "application_materialization"

// recordAppControlPlaneOrigin extends the existing protected topology after
// authenticated readiness. The caller holds the installation lifecycle lock.
func recordAppControlPlaneOrigin(root, project string, origin appControlPlaneOrigin) error {
	path := filepath.Join(root, "topology.json")
	profile, err := readControlPlaneTopology(path)
	if err != nil {
		return err
	}
	if _, found := profile[appControlPlaneOriginKey]; found {
		return errors.New("control-plane topology already has application origin")
	}
	origin.OwnerDigest, err = controlPlaneOriginOwnerDigest(root, project, origin)
	if err != nil {
		return err
	}
	if !origin.valid() {
		return errors.New("invalid application control-plane origin")
	}
	profile[appControlPlaneOriginKey], err = json.Marshal(origin)
	if err != nil {
		return err
	}
	return writeControlPlaneTopology(path, profile)
}

// hasAppControlPlaneOrigin verifies provenance and the current protected
// projection. Old, incomplete and damaged records convey no authority.
func hasAppControlPlaneOrigin(root, project, installationID, targetBinding string) bool {
	profile, err := readControlPlaneTopology(filepath.Join(root, "topology.json"))
	if err != nil {
		return false
	}
	var origin appControlPlaneOrigin
	decoder := json.NewDecoder(bytes.NewReader(profile[appControlPlaneOriginKey]))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&origin) != nil || decoder.Decode(new(any)) != io.EOF || !origin.valid() ||
		origin.InstallationID != installationID || origin.TargetBinding != targetBinding {
		return false
	}
	digest, err := controlPlaneOriginOwnerDigest(root, project, origin)
	return err == nil && origin.OwnerDigest == digest
}

// clearAppControlPlaneOrigin makes the Core takeover durable before provider
// mutation. Older topology files require no write.
func clearAppControlPlaneOrigin(root string) error {
	path := filepath.Join(root, "topology.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	profile, err := readControlPlaneTopology(path)
	if err != nil {
		return err
	}
	if _, found := profile[appControlPlaneOriginKey]; !found {
		return nil
	}
	delete(profile, appControlPlaneOriginKey)
	return writeControlPlaneTopology(path, profile)
}

func (origin appControlPlaneOrigin) valid() bool {
	if stableid.ValidateUUIDv4("installation", origin.InstallationID) != nil ||
		stableid.ValidateUUIDv4("deployment", origin.DeploymentID) != nil {
		return false
	}
	for _, digest := range []string{origin.TargetBinding, origin.ConsentDigest, origin.OwnerDigest} {
		raw, err := hex.DecodeString(digest)
		if err != nil || len(raw) != sha256.Size || digest != hex.EncodeToString(raw) {
			return false
		}
	}
	return true
}

func controlPlaneOriginOwnerDigest(root, project string, origin appControlPlaneOrigin) (string, error) {
	inventory, err := bhruntime.ExistingControlPlaneRuntimeInventory(root, project)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	origin.OwnerDigest = ""
	binding, err := json.Marshal(struct {
		Files  bhruntime.Files
		Origin appControlPlaneOrigin
	}{inventory.Files, origin})
	if err != nil {
		return "", err
	}
	hash.Write(binding)
	for _, path := range []string{filepath.Join(root, "installation.json"), inventory.Files.Compose, inventory.Files.Env} {
		data, err := readAppControlPlaneOwnerFile(path)
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(data)
		hash.Write(sum[:])
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func readControlPlaneTopology(path string) (map[string]json.RawMessage, error) {
	raw, err := readAppControlPlaneOwnerFile(path)
	if err != nil {
		return nil, err
	}
	var profile map[string]json.RawMessage
	if err := json.Unmarshal(raw, &profile); err != nil {
		return nil, err
	}
	if profile == nil {
		return nil, errors.New("invalid control-plane topology")
	}
	return profile, nil
}

func writeControlPlaneTopology(path string, profile map[string]json.RawMessage) error {
	data, err := json.Marshal(profile)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".topology-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(append(data, '\n'))
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// The canonical runtime inventory validates its Compose and ENV files before
// the receipt is checked. Pin only exact protected file reads in its digest.
func readAppControlPlaneOwnerFile(path string) ([]byte, error) {
	for parent := filepath.Dir(path); parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
		info, err := os.Lstat(parent)
		if err != nil || !info.IsDir() {
			return nil, errors.New("application control-plane origin requires a canonical owner directory")
		}
	}
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || !bhruntime.ProtectedStateOwner(path, before) || before.Size() > 8<<20 {
		return nil, errors.New("application control-plane origin requires a protected owner file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return nil, errors.New("application control-plane owner changed during inspection")
	}
	data, err := io.ReadAll(io.LimitReader(file, (8<<20)+1))
	after, statErr := os.Lstat(path)
	if err != nil || statErr != nil || len(data) > 8<<20 || !os.SameFile(before, after) ||
		!after.Mode().IsRegular() || !bhruntime.ProtectedStateOwner(path, after) {
		return nil, errors.New("application control-plane owner could not be verified")
	}
	return data, nil
}
