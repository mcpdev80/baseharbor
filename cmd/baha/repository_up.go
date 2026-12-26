package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	platformopenbao "github.com/mcpdev80/baseharbor/internal/openbao"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func repositoryApplicationUp(ctx context.Context, in io.Reader, out, errOut io.Writer, opts runtimeUpOptions) error {
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("resolve current directory: %w", err)
	}
	found, err := application.HasRepositoryApplication(cwd)
	if err != nil {
		return err
	}
	if !found {
		initialized, err := initializeRepositoryManifestForUp(ctx, in, out, errOut, opts)
		if err != nil {
			return err
		}
		if !initialized {
			return nil
		}
	}

	store := application.DefaultStore()
	resolved, err := resolveApplication(ctx, store, nil, "apply")
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Application repository detected: %s (%s)\n", resolved.Manifest.Name, resolved.Manifest.Environment)

	decision, _, err := repositoryUpCurrentDecision(ctx, resolved)
	if err != nil {
		return err
	}
	switch decision {
	case repositoryUpNoop:
		if err := recordObservedDeployment(resolved, "ready", true); err != nil {
			return err
		}
		if err := maybeOfferManagedHostTrustWhenReady(ctx, in, out, opts); err != nil {
			return err
		}
		fmt.Fprintln(out, "Application is already READY. No application changes.")
		return nil
	case repositoryUpStart:
		if err := maybeOfferManagedHostTrustWhenReady(ctx, in, out, opts); err != nil {
			return err
		}
		fmt.Fprintln(out, "Application runtime exists but is stopped; starting existing runtime...")
		return executeApplicationUpLifecycle(ctx, store, nil, out, errOut)
	case repositoryUpWorkloadApply:
		handled, err := reconcileDevelopmentWorkloadChanges(ctx, in, out, errOut, opts, resolved)
		if err != nil {
			return err
		}
		if handled {
			return nil
		}
	}

	reportRepositoryContractEvolution(ctx, out, errOut, resolved)

	// For a first application up requesting Secrets on a genuinely absent, verified
	// owned selected core runtime, skip the premature OpenBao readiness probe and let
	// the existing authorized selective provider materialization lifecycle handle it.
	// The materialization occurs in executeApplicationApplyLifecycle via
	// materializeResolvedApplicationBroker, which performs the consent-checked selective
	// SQL/OpenBao materialization. The same skip applies to a legitimately retired owned
	// control plane whose containers were removed while its files and owner record
	// remain (the Secrets re-add case): materializeResolvedApplicationBroker then routes
	// through materializeControlPlaneProviders into runtimeUpExistingSelection, which
	// restarts the retired OpenBao containers. That lifecycle is gated by the very same
	// requiresManagedOpenBao condition and ends in the identical ensureRepositoryOpenBaoReady
	// verification, so an uninitialized control plane is bootstrapped, a sealed one is
	// unsealed only from operator recovery material, and an unverifiable or unauthenticated
	// manager still fails closed; the premature probe is redundant for a verified owned
	// control plane. A missing, damaged, foreign, non-ready or unverifiable owner state is
	// not skipped and continues to fail closed under the existing readiness probe.
	if requiresManagedOpenBao(resolved.Manifest) && !isFreshCorelessSecretsAbsence(ctx) && !isRetiredCorelessSecretsRuntime(ctx) {
		if err := ensureRepositoryOpenBaoReady(ctx, in, out, errOut, opts); err != nil {
			return err
		}
	}
	if err := maybeOfferManagedHostTrustWhenReady(ctx, in, out, opts); err != nil {
		return err
	}

	fmt.Fprintln(out, "Converging application backend and workload...")
	return executeApplicationApplyLifecycle(ctx, store, nil, out, errOut)
}

func reconcileDevelopmentWorkloadChanges(
	ctx context.Context,
	in io.Reader,
	out, errOut io.Writer,
	opts runtimeUpOptions,
	resolved resolvedApplication,
) (bool, error) {
	composeSource, err := selectedRepositoryComposeSource(resolved.repositoryRoot(), resolved.Manifest)
	if err != nil {
		return false, err
	}
	if composeSource == "" {
		return false, nil
	}

	reportRepositoryContractEvolution(ctx, out, errOut, resolved)
	if requiresManagedOpenBao(resolved.Manifest) {
		if err := ensureRepositoryOpenBaoReady(ctx, in, out, errOut, opts); err != nil {
			return true, err
		}
	}
	if err := maybeOfferManagedHostTrustWhenReady(ctx, in, out, opts); err != nil {
		return true, err
	}

	fmt.Fprintln(out, "Development source/configuration changes detected; reconciling workload only...")
	compose, err := detectRuntimeForApplication(ctx, resolved, bhruntime.CapabilityWorkloadLifecycle)
	if err != nil {
		return true, err
	}
	files, err := application.ExistingRuntimeFiles(resolved.Store, resolved.Manifest)
	if err != nil {
		return true, err
	}
	applied, err := applyRepositoryWorkload(ctx, out, compose, resolved, files)
	if err != nil {
		return true, err
	}
	if !applied {
		return false, nil
	}

	status, err := collectApplicationStatus(ctx, resolved.Store, nil)
	if err != nil {
		return true, fmt.Errorf("verify application after development workload reconcile: %w", err)
	}
	if !status.Ready {
		return true, errors.New("development workload reconcile completed but application did not return to READY")
	}
	if err := recordRepositoryAppliedFingerprint(ctx, resolved, files); err != nil {
		return true, fmt.Errorf("record development workload source state: %w", err)
	}
	if err := recordAppliedDeployment(ctx, resolved, files); err != nil {
		return true, fmt.Errorf("record development workload deployment: %w", err)
	}
	fmt.Fprintln(out, "Application is READY after targeted development workload reconcile.")
	if err := recordApplicationAudit(ctx, resolved, "up", "success", "verified", "development working tree reconciled through workload-only fast path"); err != nil {
		return true, err
	}
	return true, nil
}

func initializeRepositoryManifestForUp(ctx context.Context, in io.Reader, out, errOut io.Writer, opts runtimeUpOptions) (bool, error) {
	detected, err := detectAppProject(".")
	if err != nil {
		return false, err
	}
	if !detectedApplicationProject(detected) {
		return false, nil
	}

	fmt.Fprintf(out, "Application project detected: %s\n", detected.Name)
	fmt.Fprintln(out, "No baseharbor.yaml exists yet.")

	if opts.Yes {
		fmt.Fprintln(out, "Creating the application contract from detected safe defaults...")
		if err := appGuidedInitCommand().Run(ctx, []string{"--quick"}, out, errOut); err != nil {
			return true, err
		}
		return true, nil
	}

	if noInput(ctx) || !readerIsTerminal(in) {
		return true, usageError(
			"an application project was detected but baseharbor.yaml is missing",
			"Run 'baha app up --yes' to use unambiguous detected defaults, or run 'baha app setup init' interactively to review the application contract.",
		)
	}

	fmt.Fprintln(out, "Starting guided application setup before application startup...")
	if err := appGuidedInitCommand().Run(ctx, nil, out, errOut); err != nil {
		return true, err
	}
	return true, nil
}

func detectedApplicationProject(d appProjectDetection) bool {
	return len(d.ComposeCandidates) > 0 || len(d.EnvFiles) > 0
}

// isFreshCorelessSecretsAbsence detects a genuinely absent, verified owned
// selected core runtime for a first application up requesting Secrets. It
// returns true only when every control-plane runtime artifact is legitimately
// absent (os.ErrNotExist) AND the owned installation.json is a genuine, valid
// owner installation that is Ready and bound to exactly the selected Target and
// its Runtime: that verified owned selected core runtime with genuinely absent
// artifacts is the exact initial case this function permits, and the
// materialization lifecycle handles its provider setup. Any existing,
// incomplete, damaged, foreign, non-ready or unverifiable runtime or owner
// state returns false so the existing readiness probe keeps failing closed over
// it. A bare ErrNotExist from the runtime reader cannot by itself prove
// freshness: the same error also surfaces for incomplete metadata (for example
// a retained compose.yaml without runtime.env, or a complete pair without its
// topology profile). The artifact sweep below therefore positively proves the
// whole control plane is absent, mirroring the fail-closed core-state inspection
// in managedTrustCoreState.
func isFreshCorelessSecretsAbsence(ctx context.Context) bool {
	target, err := effectiveTarget(ctx)
	if err != nil {
		return false
	}
	root, err := targetRuntimeStateRoot(target)
	if err != nil {
		return false
	}
	if _, err := existingTargetRuntimeFiles(ctx); err == nil {
		// A complete runtime exists; the readiness probe stays in charge.
		return false
	} else if !errors.Is(err, os.ErrNotExist) {
		// Unreadable or damaged runtime metadata fails closed.
		return false
	}
	for _, name := range []string{"compose.yaml", "runtime.env", "topology.json"} {
		if _, statErr := os.Lstat(filepath.Join(root, name)); statErr == nil {
			// Any retained runtime artifact makes this an incomplete installation, never
			// a fresh Coreless absence.
			return false
		} else if !errors.Is(statErr, os.ErrNotExist) {
			// An unreadable artifact (permission, I/O, non-ENOENT) fails closed.
			return false
		}
	}
	// installation.json is the owner record. Only a genuine, authenticated, valid
	// owner installation that is Ready and bound to exactly the selected Target and
	// its Runtime proves the "owned selected core runtime" whose artifacts are
	// genuinely absent: that verified owned absence is the exact initial case this
	// function permits, and the materialization lifecycle handles provider setup.
	// A missing, damaged, foreign or non-ready installation.json fails closed.
	state, loadErr := coreinstallation.Load(root)
	if loadErr != nil {
		// Missing (os.ErrNotExist), damaged or unverifiable installation fails closed.
		return false
	}
	if !state.Ready {
		// An incomplete or non-ready owner installation fails closed.
		return false
	}
	if state.Spec.Target != target.Name || state.Spec.Runtime != target.RuntimeProvider {
		// A foreign owner (different Target or Runtime) is never fresh.
		return false
	}
	// The owned selected core runtime is verified and genuinely absent: permit the
	// consent-checked selective materialization lifecycle.
	return true
}

// isRetiredCorelessSecretsRuntime detects a legitimately retired owned control
// plane whose containers were removed while its control-plane files and owner
// installation remain. It is the mirror of isFreshCorelessSecretsAbsence for the
// re-add Secrets case: the retired OpenBao runtime cannot be reached by the
// premature readiness probe, but the authorized selective materialization
// lifecycle can restart and verify it. It returns true only when the control
// plane runtime files exist AND installation.json is a genuine, authenticated,
// valid owner installation that is Ready and bound to exactly the selected
// Target and its Runtime. In that verified-owned case the premature probe is
// skipped and the apply lifecycle's materializeControlPlaneProviders routes into
// runtimeUpExistingSelection, which restarts the retired containers and then
// verifies them fail-closed (bootstrap when uninitialized, operator recovery
// when sealed, manager authentication otherwise); the same skip is gated by
// requiresManagedOpenBao, which is exactly the lifecycle's RequiresRuntimeBroker
// condition, so the verification always runs. Any missing, damaged, foreign,
// non-ready or unverifiable runtime or owner state returns false so the existing
// readiness probe keeps failing closed over it.
func isRetiredCorelessSecretsRuntime(ctx context.Context) bool {
	target, err := effectiveTarget(ctx)
	if err != nil {
		return false
	}
	root, err := targetRuntimeStateRoot(target)
	if err != nil {
		return false
	}
	if _, err := existingTargetRuntimeFiles(ctx); err != nil {
		// Missing control plane is the fresh Coreless absence (handled by
		// isFreshCorelessSecretsAbsence); unreadable or damaged metadata fails
		// closed into the readiness probe.
		return false
	}
	// installation.json is the owner record. Only a genuine, authenticated, valid
	// owner installation that is Ready and bound to exactly the selected Target and
	// its Runtime proves the owned control plane whose retired containers the
	// materialization lifecycle may restart. A missing, damaged, foreign or
	// non-ready installation.json fails closed.
	state, loadErr := coreinstallation.Load(root)
	if loadErr != nil {
		return false
	}
	if !state.Ready {
		return false
	}
	if state.Spec.Target != target.Name || state.Spec.Runtime != target.RuntimeProvider {
		return false
	}
	// The owned control plane is verified and its files remain; the retired
	// containers are the lifecycle's to restart and verify fail-closed.
	return true
}

func ensureRepositoryOpenBaoReady(ctx context.Context, in io.Reader, out, errOut io.Writer, opts runtimeUpOptions) error {
	return ensureOpenBaoReady(ctx, in, out, opts,
		func(path string) error {
			return openBaoBootstrapCommand().Run(ctx, []string{"--recovery-file", path}, out, errOut)
		},
		func(path string) error {
			return openBaoUnsealCommand().Run(ctx, []string{"--recovery-file", path}, out, errOut)
		})
}

func ensureOpenBaoReady(ctx context.Context, in io.Reader, out io.Writer, opts runtimeUpOptions, initialize, unseal func(string) error) error {
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	compose, files, err := openBaoRuntime(checkCtx)
	if err != nil {
		return err
	}
	state, err := waitForOpenBaoStateReady(checkCtx, compose, files)
	if err != nil {
		return err
	}

	switch {
	case !state.Initialized:
		recoveryPath, err := recoveryFileForRepositoryUp(ctx, in, out, opts, "initialize")
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "OpenBao is not initialized; bootstrapping the managed trust plane...")
		return initialize(recoveryPath)
	case state.Sealed:
		recoveryPath, err := recoveryFileForRepositoryUp(ctx, in, out, opts, "unseal")
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "OpenBao is sealed; unsealing from the operator recovery file...")
		return unseal(recoveryPath)
	default:
		if err := platformopenbao.CheckManager(checkCtx, compose, files); err != nil {
			return errors.New("OpenBao is initialized and unsealed but manager authentication is unavailable; run 'baha platform secrets status' for details")
		}
		fmt.Fprintln(out, "[OK] OpenBao managed trust plane ready")
		return nil
	}
}

func recoveryFileForRepositoryUp(ctx context.Context, in io.Reader, out io.Writer, opts runtimeUpOptions, action string) (string, error) {
	path, source, err := resolveTargetRecoveryFile(ctx, opts.RecoveryFile)
	if action == "initialize" {
		path, source, err = preflightNewTargetRecoveryFile(ctx, opts.RecoveryFile)
	}
	if err != nil {
		return "", err
	}

	if action == "unseal" {
		nonInteractive := opts.Yes || noInput(ctx) || !readerIsTerminal(in)
		if source == "explicit" || source == "persisted target" || nonInteractive {
			info, statErr := os.Stat(path)
			if statErr != nil {
				return "", fmt.Errorf("OpenBao recovery file %s (%s) is unavailable: %w; override with --recovery-file PATH", path, source, statErr)
			}
			if info.IsDir() {
				return "", fmt.Errorf("OpenBao recovery path %s (%s) is a directory; override with --recovery-file PATH", path, source)
			}
			return path, nil
		}

		fmt.Fprintln(out, "OpenBao needs the existing operator-held recovery file used when it was initialized.")
		reader := bufio.NewReader(in)
		for {
			fmt.Fprintf(out, "OpenBao recovery file [%s]: ", path)
			value, readErr := reader.ReadString('\n')
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return "", readErr
			}
			selected := strings.TrimSpace(value)
			if selected == "" {
				selected = path
			}
			info, statErr := os.Stat(selected)
			if statErr != nil {
				if errors.Is(statErr, os.ErrNotExist) {
					fmt.Fprintln(out, "Error: existing OpenBao recovery file was not found.")
					if errors.Is(readErr, io.EOF) {
						return "", usageError("existing OpenBao recovery file was not found", "Choose the recovery file created when OpenBao was initialized.")
					}
					continue
				}
				return "", fmt.Errorf("inspect OpenBao recovery file: %w", statErr)
			}
			if info.IsDir() {
				fmt.Fprintln(out, "Error: OpenBao recovery path must be a file, not a directory.")
				if errors.Is(readErr, io.EOF) {
					return "", usageError("OpenBao recovery path must be a file", "Choose the recovery file created when OpenBao was initialized.")
				}
				continue
			}
			return selected, nil
		}
	}

	if opts.Yes || noInput(ctx) || !readerIsTerminal(in) || source == "explicit" || source == "persisted target" {
		if _, statErr := os.Stat(path); statErr == nil {
			return "", fmt.Errorf("new OpenBao recovery output file already exists at %s; BaseHarbor never overwrites recovery material", path)
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return "", fmt.Errorf("inspect OpenBao recovery output path %s: %w", path, statErr)
		}
		return path, nil
	}

	fmt.Fprintln(out, "OpenBao needs a NEW operator-held recovery output file.")
	fmt.Fprintln(out, "The file must not already exist, must be outside BaseHarbor state, and will be created owner-only (0600).")
	reader := bufio.NewReader(in)
	for {
		fmt.Fprintf(out, "OpenBao recovery file [%s]: ", path)
		value, readErr := reader.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return "", readErr
		}
		selected := strings.TrimSpace(value)
		if selected == "" {
			selected = path
		}
		if _, statErr := os.Stat(selected); statErr == nil {
			fmt.Fprintln(out, "Error: new OpenBao recovery output file already exists.")
			fmt.Fprintln(out, "Choose a new path; BaseHarbor never overwrites an existing recovery file.")
			if errors.Is(readErr, io.EOF) {
				return "", usageError("new OpenBao recovery output file already exists", "Choose a new path; BaseHarbor never overwrites an existing recovery file.")
			}
			continue
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return "", fmt.Errorf("inspect OpenBao recovery output path %s: %w", selected, statErr)
		}
		return selected, nil
	}
}
