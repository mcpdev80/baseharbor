package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
)

var applicationEnvironmentOverride string

// damagedScanRuntimeForTarget is the seam the damaged-state network check uses
// to obtain a runtime inspector for a resolved target. It defaults to a closure
// over detectRuntimeForTarget (whose result satisfies the minimal inspector
// surface) and is overridden by tests with a fake inspector so the
// record-plus-network damage can be exercised without a live runtime.
var damagedScanRuntimeForTarget = func(ctx context.Context, t deployment.ResolvedTarget) (deployment.NetworkInspector, error) {
	provider, err := detectRuntimeForTarget(ctx, t)
	if err != nil {
		return nil, err
	}
	return provider, nil
}

// inspectDamagedNetworkForTarget resolves the runtime inspector for a registry
// damaged-scan enrichment, returning a nil inspector when the runtime cannot be
// resolved so the damaged error stays record-only (never fabricating an absent
// network from an unverifiable inspect). It mirrors damagedScanRuntimeForTarget
// but treats a resolution failure as a nil inspector rather than an error.
func inspectDamagedNetworkForTarget(ctx context.Context, t deployment.ResolvedTarget) deployment.NetworkInspector {
	inspector, err := damagedScanRuntimeForTarget(ctx, t)
	if err != nil {
		return nil
	}
	return inspector
}

func pushApplicationEnvironmentOverride(environment string) func() {
	previous := applicationEnvironmentOverride
	applicationEnvironmentOverride = strings.TrimSpace(environment)
	return func() { applicationEnvironmentOverride = previous }
}

func applyApplicationEnvironmentOverride(m application.Manifest) (application.Manifest, error) {
	if applicationEnvironmentOverride == "" {
		return m, nil
	}
	m.Environment = applicationEnvironmentOverride
	if err := m.Validate(); err != nil {
		return application.Manifest{}, fmt.Errorf("invalid --environment override: %w", err)
	}
	return m, nil
}

type resolvedApplication struct {
	Target               deployment.ResolvedTarget
	DeploymentIdentity   deployment.DeploymentIdentity
	DeploymentRecord     *deployment.DeploymentRecord
	Manifest             application.Manifest
	ManifestPath         string
	RepositoryRoot       string
	TargetStateRoot      string
	DeploymentStateRoot  string
	Store                application.Store
	SourceAvailable      bool
	FromRepository       bool
	IncompleteDeployment bool
}

func (r resolvedApplication) repositoryRoot() string {
	if r.RepositoryRoot != "" {
		return r.RepositoryRoot
	}
	if r.ManifestPath != "" {
		return filepath.Dir(r.ManifestPath)
	}
	if r.DeploymentRecord != nil {
		return r.DeploymentRecord.Source.Repository
	}
	return ""
}

func (r resolvedApplication) stateRoot() string {
	return r.DeploymentStateRoot
}

type verifiedHTTPSourceContextKey struct{}

func withVerifiedHTTPSource(ctx context.Context, source resolvedApplication) context.Context {
	return context.WithValue(ctx, verifiedHTTPSourceContextKey{}, source)
}

func resolveApplication(ctx context.Context, store application.Store, args []string, command string) (resolvedApplication, error) {
	if verified, ok := ctx.Value(verifiedHTTPSourceContextKey{}).(resolvedApplication); ok {
		if (command != "apply" && command != "status" && command != "init") || !verified.SourceAvailable || verified.RepositoryRoot == "" {
			return resolvedApplication{}, errors.New("verified HTTP source is not available for this operation")
		}
		return verified, nil
	}
	ctx = localWorkloadScope(ctx, applicationBoundaryOperation(command))
	return resolveApplicationEnvironment(ctx, store, args, command, applicationEnvironmentOverride)
}

func resolveApplicationEnvironment(ctx context.Context, _ application.Store, args []string, command, environment string, selectedDeploymentID ...string) (resolved resolvedApplication, err error) {
	// The optional last argument is the deployment id the operator selected
	// explicitly (the uuid-addressed repair). Omitting it — every other caller
	// — keeps the behaviour below identical to the shared path.
	selected := ""
	if len(selectedDeploymentID) > 0 {
		selected = strings.TrimSpace(selectedDeploymentID[0])
	}

	defer func() {
		if err == nil {
			resolved.Manifest, err = appliedBackendSelection(resolved, selected, command)
		}
	}()
	ctx = localWorkloadScope(ctx, applicationBoundaryOperation(command))
	filtered, argumentEnvironment, err := extractApplicationEnvironment(args, command)
	if err != nil {
		return resolvedApplication{}, err
	}
	if argumentEnvironment != "" {
		if environment != "" && environment != argumentEnvironment {
			return resolvedApplication{}, usageError("conflicting environment selections", "Specify the environment only once.")
		}
		environment = argumentEnvironment
	}
	// A --uuid selector is an option pair, not a NAME: strip it BEFORE the
	// one-NAME limit. It routes directly at the registry seam below and
	// bypasses the CWD/name resolution; it is also the repair door on a
	// poisoned registry (0427-175), so the registry-conflict gate must not
	// pre-empt an explicitly targeted uuid command. The split list produces the
	// selector value and every selector usage error, so a malformed or
	// value-less selector still fails closed here. The command seam's explicit
	// selection only has to win where the split list cannot see it: the
	// environment splitter consumes the --uuid FLAG and leaves the bare VALUE
	// behind, so the pair can read as NO selector at all.
	selectionUUID, uuidErr := extractApplicationUUID(filtered)
	if uuidErr != nil {
		return resolvedApplication{}, uuidErr
	}
	if selected != "" {
		selectionUUID = selected
	}
	nameArgs := withoutUUIDSelector(filtered)
	if len(nameArgs) > 1 {
		return resolvedApplication{}, usageError("baha app "+command+" accepts at most one NAME", "Run it without NAME inside an application repository, or pass NAME explicitly.")
	}
	if strings.TrimSpace(selectionUUID) == "" {
		// A poisoned registry (two deployment records claiming one
		// application_id) must never route a command at an ARBITRARY one of
		// the twins: every resolution path first proves the registry healthy
		// (0427-175, hp4 BF-01). The conflict names both uuids and the
		// working uuid-addressed repair; CWD discovery and the name filter
		// below keep their own guards on top of this one. A failure to
		// resolve the probe Target is not the registry's problem.
		if probeTarget, probeErr := effectiveTarget(ctx); probeErr == nil {
			if conflictErr := refuseRegistryApplicationIDConflict(probeTarget.Name); conflictErr != nil {
				return resolvedApplication{}, conflictErr
			}
		}
	}

	target, err := effectiveTarget(ctx)
	if err != nil {
		return resolvedApplication{}, err
	}
	targetRoot, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		return resolvedApplication{}, err
	}

	if len(nameArgs) == 0 && strings.TrimSpace(selectionUUID) == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return resolvedApplication{}, fmt.Errorf("resolve current directory: %w", err)
		}
		selection, err := application.ResolveRepositoryEnvironment(cwd, environment)
		if err == nil {
			if authErr := ensureOperatorAuthForBoundary(ctx, target.Name, selection.Manifest.Environment); authErr != nil {
				return resolvedApplication{}, authErr
			}
			selection, err = resolveRepositoryLifecycleIntent(ctx, target, selection, command)
			if err != nil {
				return resolvedApplication{}, err
			}
			resolved, resolveErr := resolvedRepositoryApplication(ctx, target, targetRoot, selection, command)
			if resolveErr != nil {
				// A manifest-discovered deployment may itself collide with a
				// second registration of the same application_id on the
				// Target: classify that registry conflict (0427-175) before
				// any other handling.
				if errors.Is(resolveErr, deployment.ErrRegistryConflict) {
					return resolvedApplication{}, invalidProviderConsumerInventory(resolveErr)
				}
				return resolvedApplication{}, resolveErr
			}
			if authErr := ensureOperatorAuthForBoundary(ctx, resolved.Target.Name, resolved.Manifest.Environment); authErr != nil {
				return resolvedApplication{}, authErr
			}
			return resolved, nil
		}
		if !errors.Is(err, application.ErrRepositoryManifestNotFound) {
			return resolvedApplication{}, err
		}
		return resolvedApplication{}, usageError(
			"no application deployment could be resolved",
			"Run inside a repository containing baseharbor.yaml, or pass an application NAME registered on the effective target.",
		)
	}

	// A --uuid selector routes directly at the registry seam, bypassing the
	// name filter entirely. It is the unambiguous identity for name-colliding
	// deployments (0427-149) that no -e value can disambiguate, and it is the
	// repair door on a poisoned Target — 'baha app status --uuid <id>' with no
	// repository context takes exactly this path (0427-175).
	var positionalName string
	if len(nameArgs) == 1 {
		positionalName = nameArgs[0]
	}

	// When a name is provided, first try to resolve from the registry.
	// If that fails with "not found", check if we're in a repository with a manifest.
	// This gives better diagnostics: "you asked for 'j-commerce' but the repository
	// contains 'demo'" instead of just "no registered deployment".
	resolved, err = resolveRegisteredApplication(ctx, target, targetRoot, positionalName, environment, command, selectionUUID)
	if err != nil {
		// If the named application wasn't found and we're inside a repository,
		// provide a better error message that mentions the repository manifest.
		// The suggestion is tailored to the operation: only apply gets a deployment
		// suggestion; plan/preflight/show/status get inspection guidance without
		// pushing deployment.
		if positionalName != "" {
			var machineErr *machine.Error
			if errors.As(err, &machineErr) && machineErr.CauseCode == "application_deployment_not_found" {
				// Check if there's a manifest in the current repository
				cwd, cwdErr := os.Getwd()
				if cwdErr == nil {
					selection, manifestErr := application.ResolveRepositoryEnvironment(cwd, environment)
					// Only an absent repository manifest leaves the diagnosis
					// unchanged. A manifest that exists but cannot be resolved
					// (malformed, or several environment manifests without an
					// explicit -e/--environment) carries its own actionable
					// repair, so it must reach the operator instead of being
					// flattened into a plain not-found. This mirrors the
					// no-NAME discovery path below, which propagates every
					// error except ErrRepositoryManifestNotFound.
					if manifestErr != nil && !errors.Is(manifestErr, application.ErrRepositoryManifestNotFound) {
						return resolvedApplication{}, manifestErr
					}
					if manifestErr == nil {
						// A manifest exists in the repository.
						if positionalName == selection.Manifest.Name {
							// The name matches the repository manifest but has no
							// registered deployment yet. This is not a mismatch: the
							// user named the right application; it just has not been
							// deployed on this target. Propose apply for apply and a
							// neutral diagnostic for inspection commands.
							var resource string
							if environment != "" {
								resource = target.Name + "/" + positionalName + "/" + environment
							} else {
								resource = target.Name + "/" + positionalName
							}
							var next string
							if command == "apply" {
								next = fmt.Sprintf("Application %q exists in the repository but has no registered deployment on target %q. Run 'baha app apply' to deploy it.", positionalName, target.Name)
							} else {
								next = fmt.Sprintf("Application %q exists in the repository but has no registered deployment on target %q.", positionalName, target.Name)
							}
							var msg string
							if environment != "" {
								msg = fmt.Sprintf("application %q environment %q has no registered deployment on target %q, but the current repository contains a manifest for %q", positionalName, environment, target.Name, selection.Manifest.Name)
							} else {
								msg = fmt.Sprintf("application %q has no registered deployment on target %q, but the current repository contains a manifest for %q", positionalName, target.Name, selection.Manifest.Name)
							}
							return resolvedApplication{}, &machine.Error{
								Code:      machine.ErrorNotFound,
								CauseCode: "application_deployment_not_found",
								Message:   msg,
								Resource:  resource,
								Next:      next,
							}
						}
						// The name differs from the repository manifest: provide
						// name-mismatch diagnostics. The "Next" suggestion depends on
						// the operation type. Only apply pushes deployment; inspection
						// commands stay neutral.
						var resource string
						if environment != "" {
							resource = target.Name + "/" + positionalName + "/" + environment
						} else {
							resource = target.Name + "/" + positionalName
						}
						var nextSuggestion string
						if command == "apply" {
							nextSuggestion = fmt.Sprintf("Run 'baha app apply' to use the repository manifest (%q), or pass a NAME that matches a registered application on target %q.", selection.Manifest.Name, target.Name)
						} else {
							nextSuggestion = fmt.Sprintf("The repository contains a manifest for %q. Pass a NAME that matches a registered application on target %q.", selection.Manifest.Name, target.Name)
						}
						var msg string
						if environment != "" {
							msg = fmt.Sprintf("application %q environment %q has no registered deployment on target %q, but the current repository contains a manifest for %q", positionalName, environment, target.Name, selection.Manifest.Name)
						} else {
							msg = fmt.Sprintf("application %q has no registered deployment on target %q, but the current repository contains a manifest for %q", positionalName, target.Name, selection.Manifest.Name)
						}
						return resolvedApplication{}, &machine.Error{
							Code:      machine.ErrorNotFound,
							CauseCode: "application_name_mismatch_in_repository",
							Message:   msg,
							Resource:  resource,
							Next:      nextSuggestion,
						}
					}
				}
			}
		}
		return resolvedApplication{}, err
	}
	if err := ensureOperatorAuthForBoundary(ctx, resolved.Target.Name, resolved.Manifest.Environment); err != nil {
		return resolvedApplication{}, err
	}
	return resolved, nil
}

func resolvedRepositoryApplication(ctx context.Context, target deployment.ResolvedTarget, targetRoot string, selection application.RepositoryEnvironmentSelection, command ...string) (resolvedApplication, error) {
	m := selection.Manifest
	existing, found, err := registeredRepositoryDeployment(context.Background(), target, targetRoot, m, command)
	if err != nil {
		// A registry-path damaged-state error (found in the deployment listing
		// for THIS target) is a target-level damaged-state conflict, not the
		// requested application's damage. The deploy directory is a per-deploy
		// UUID with no retained deployment.json, so there is NO trusted retained
		// identity source that binds it to the requested app — its owner is
		// unknown. Attributing the requested application's record or workload
		// network to it would mislabel a foreign/unknown-owner orphan as the
		// requested app's BF-03 damage (bug-hunt no-false-attribution invariant).
		//
		// Report the record half under an explicit unknown-owner identity and do
		// NOT enrich with the requested app's network half. Only a damaged entry
		// bound to the requested app by a trusted retained identity source may
		// carry the requested app's record/network diagnosis.
		if damaged, ok := deployment.DamagedDeploymentState(err, nil); ok && damaged != nil && damaged.Ownerless() {
			damaged.Identity.Target = target.Name
			damaged.Identity.Application = "unknown"
			damaged.Identity.ApplicationID = ""
			damaged.Identity.Environment = ""
			return resolvedApplication{}, damaged
		}
		return resolvedApplication{}, err
	}

	var id deployment.DeploymentIdentity
	var record *deployment.DeploymentRecord
	if found {
		id = existing.Identity
		id.Application = m.Name
		existing.Identity = id
		record = &existing
	} else {
		id, err = deployment.NewDeploymentIdentity(target.Name, m.ApplicationID, m.Name, m.Environment)
		if err != nil {
			return resolvedApplication{}, err
		}
	}

	deploymentRoot, err := deployment.DeploymentRoot(id)
	if err != nil {
		return resolvedApplication{}, err
	}
	// Damaged deployment state precedes the generic repository-inspection budget
	// check (bug-hunt BF-03): a retained deploy directory without its
	// deployment.json must surface the precise, recoverable damaged-state error
	// instead of the misleading "repository inspection file limit exceeded"
	// message. FindDeployment already returned no authoritative record, so the
	// damage is discovered by scanning the deployment namespace for a retained,
	// orphaned deploy directory that only carries the never-delivered proof.
	//
	// The app-scoped scan additionally verifies THIS app's workload runtime
	// network (source of truth: the retained manifest identity, never the UUID
	// deploy directory) so the observed record-plus-network damage is reported
	// together. An unrelated app's orphaned directory is still flagged, but its
	// network is not attributed to this resolved app.
	runtimeForDamagedScan, runtimeErr := damagedScanRuntimeForTarget(ctx, target)
	if runtimeErr != nil {
		// A runtime that cannot be resolved must not suppress the record damage:
		// fall back to the namespace-only scan with a nil inspector.
		runtimeForDamagedScan = nil
	}
	damaged, damagedDir, networkName, networkDamage, netErr := deployment.DamagedDeploymentNamespaceScoped(
		target.Name, m.ApplicationID, m.Environment, m.Name, runtimeForDamagedScan,
	)
	if netErr != nil {
		return resolvedApplication{}, netErr
	} else if damaged {
		// BUG-HUNT BF-03 / 0427-159 r6 (F1): the deploy directory is a per-deploy
		// UUID with no deployment.json, so the only trusted basis to attribute it
		// to THIS requested app is the durable ownership band that survived the
		// record's truncation (production reads it via LoadRetainedOwnerBand).
		// Without a band that names THIS requested app the directory is an
		// unbound orphan and must NOT acquire the requesting app's identity or
		// network. A band naming a DIFFERENT application is foreign and likewise
		// must not be attributed to the requested app. Only a band whose retained
		// identity matches this app binds the damage to the requested app.
		bandID, bandApp, bandEnv, bandOK, bandErr := deployment.LoadRetainedOwnerBand(damagedDir)
		if bandErr != nil || !bandOK || bandID != m.ApplicationID || bandApp != m.Name || bandEnv != m.Environment {
			damagedIdentity := deployment.DeploymentIdentity{
				Target:        target.Name,
				Application:   "unknown",
				Environment:   "",
				ApplicationID: "",
			}
			return resolvedApplication{}, &deployment.DamagedDeploymentError{
				Identity:    damagedIdentity,
				Root:        damagedDir,
				Network:     "",
				NetworkName: "",
			}
		}
		id := deployment.DeploymentIdentity{
			Target:        target.Name,
			Application:   m.Name,
			Environment:   m.Environment,
			ApplicationID: m.ApplicationID,
		}
		return resolvedApplication{}, &deployment.DamagedDeploymentError{
			Identity:    id,
			Root:        damagedDir,
			Network:     networkDamage,
			NetworkName: networkName,
		}
	}
	return resolvedApplication{
		Target:              target,
		DeploymentIdentity:  id,
		DeploymentRecord:    record,
		Manifest:            selection.Manifest,
		ManifestPath:        selection.ManifestPath,
		RepositoryRoot:      selection.RepositoryRoot,
		TargetStateRoot:     targetRoot,
		DeploymentStateRoot: deploymentRoot,
		Store:               application.Store{Root: filepath.Join(deploymentRoot, "state"), Namespace: target.Name},
		SourceAvailable:     true,
		FromRepository:      true,
	}, nil
}

func resolveRegisteredApplication(ctx context.Context, target deployment.ResolvedTarget, targetRoot, name, environment, command string, deploymentUUID string) (resolvedApplication, error) {
	records, warnings, err := deployment.ListDeploymentsForDisplay(target.Name)
	if err != nil {
		return resolvedApplication{}, err
	}
	// A --uuid selector resolves the exact deployment directory, bypassing the
	// name/environment filter. It is the only unambiguous identity for a
	// name-colliding deployment that no -e value can disambiguate (0427-149).
	if strings.TrimSpace(deploymentUUID) != "" {
		for _, record := range records {
			if record.Identity.DeploymentID == deploymentUUID {
				// The uuid selector IS the selection: pass it through so the
				// record stays authoritative for its identity (0427-175).
				return resolveRecordByIdentity(ctx, target, targetRoot, record, command, deploymentUUID)
			}
		}
		return resolvedApplication{}, &machine.Error{
			Code:      machine.ErrorNotFound,
			CauseCode: "deployment_uuid_not_found",
			Message:   fmt.Sprintf("deployment %q has no registered deployment on target %q", deploymentUUID, target.Name),
			Resource:  target.Name + "/" + deploymentUUID,
			Next:      "Run 'baha app list --all-targets' to inspect registered deployments and their deployment ids.",
		}
	}
	var matches []deployment.DeploymentRecord
	for _, record := range records {
		if record.Identity.Application != name {
			continue
		}
		if environment != "" && record.Identity.Environment != environment {
			continue
		}
		matches = append(matches, record)
	}
	if len(matches) == 0 {
		var incomplete []resolvedApplication
		for _, warning := range warnings {
			stateErr, ok := deployment.DeploymentRecordState(warning)
			if !ok || stateErr.Kind != "incomplete" {
				continue
			}
			candidate, matched, resolveErr := resolveIncompleteRegisteredApplication(target, targetRoot, stateErr.Identity, name, environment, command)
			if resolveErr != nil {
				return resolvedApplication{}, resolveErr
			}
			if matched {
				incomplete = append(incomplete, candidate)
			}
		}
		if len(incomplete) == 1 {
			return incomplete[0], nil
		}
		if len(incomplete) > 1 {
			return resolvedApplication{}, &machine.Error{
				Code:        machine.ErrorOwnershipAmbiguous,
				CauseCode:   "AMBIGUOUS_INCOMPLETE_DEPLOYMENT",
				Message:     fmt.Sprintf("multiple incomplete deployments match application %q on target %q", name, target.Name),
				Resource:    target.Name + "/" + name,
				Next:        "Select an environment with -e/--environment, or inspect protected deployment state before cleanup.",
				Remediation: string(machine.RemediationOperatorReview),
			}
		}
		// A non-missing owner error (an unreadable owner, or a present-but-
		// malformed Core state) is a host-state problem, not an absent
		// deployment. The best-effort list tagged the offending warning either
		// "access-denied" or "malformed"; propagate the true verdict here
		// instead of folding it into the generic "no registered deployment"
		// lie that previously hid the real cause (path + right / valid state).
		for _, warning := range warnings {
			stateErr, ok := deployment.DeploymentRecordState(warning)
			if !ok {
				continue
			}
			if stateErr.Kind == "access-denied" {
				return resolvedApplication{}, &machine.Error{
					Code:        machine.ErrorInternal,
					CauseCode:   "deployment_owner_access_denied",
					Message:     fmt.Sprintf("deployment state for %s/%s/%s is not readable by this user: %v", stateErr.Identity.Target, stateErr.Identity.Application, stateErr.Identity.Environment, stateErr.Err),
					Resource:    target.Name + "/" + stateErr.Identity.DeploymentID,
					Next:        "Inspect the Core installation.json under targets/<target>/runtime and restore owner/permissions so its state becomes loadable.",
					Remediation: string(machine.RemediationOperatorReview),
				}
			}
			if stateErr.Kind == "malformed" {
				return resolvedApplication{}, &machine.Error{
					Code:        machine.ErrorInternal,
					CauseCode:   "deployment_owner_malformed_state",
					Message:     fmt.Sprintf("deployment state for %s/%s/%s holds a Core installation that could not be validated: %v", stateErr.Identity.Target, stateErr.Identity.Application, stateErr.Identity.Environment, stateErr.Err),
					Resource:    target.Name + "/" + stateErr.Identity.DeploymentID,
					Next:        "Restore a genuine Core installation under targets/<target>/runtime before its state is loadable.",
					Remediation: string(machine.RemediationOperatorReview),
				}
			}
			if stateErr.Kind == "deployable_version_mismatch" {
				found, expected := parseDeploymentRecordVersionMismatch(stateErr.Err)
				return resolvedApplication{}, &machine.Error{
					Code:        machine.ErrorInternal,
					CauseCode:   "deployment_record_version_mismatch",
					Message:     fmt.Sprintf("deployment %s/%s/%s was written by an older BaseHarbor (record version %d); this version supports version %d and refuses to load or migrate it", stateErr.Identity.Target, stateErr.Identity.Application, stateErr.Identity.Environment, found, expected),
					Resource:    target.Name + "/" + stateErr.Identity.DeploymentID,
					Next:        "Run the same or a newer BaseHarbor that wrote this deployment's state to inspect or remove it.",
					Remediation: string(machine.RemediationOperatorReview),
				}
			}
		}
		if environment == "" {
			return resolvedApplication{}, &machine.Error{
				Code:      machine.ErrorNotFound,
				CauseCode: "application_deployment_not_found",
				Message:   fmt.Sprintf("application %q has no registered deployment on target %q", name, target.Name),
				Resource:  target.Name + "/" + name,
				Next:      applicationNotRegisteredNext(command),
			}
		}
		return resolvedApplication{}, &machine.Error{
			Code:      machine.ErrorNotFound,
			CauseCode: "application_deployment_not_found",
			Message:   fmt.Sprintf("application %q environment %q has no registered deployment on target %q", name, environment, target.Name),
			Resource:  target.Name + "/" + name + "/" + environment,
			Next:      applicationNotRegisteredNext(command),
		}
	}
	if len(matches) > 1 {
		// Multiple registrations share this application NAME. When they span
		// distinct environments a plain -e/--environment disambiguates them.
		// When they share the SAME environment (a pre-existing name duplicate
		// that the registry now refuses to create anew, 0427-149) no -e value
		// can resolve the collision, so surface the concrete deployment uuids
		// and route the operator onto the uuid path — the only unambiguous
		// identity for edit/show/plan/destroy. This is the actionable
		// alternative to the former opaque "environment selection required".
		environments := make([]string, 0, len(matches))
		byEnv := make(map[string][]string)
		for _, record := range matches {
			environments = append(environments, record.Identity.Environment)
			byEnv[record.Identity.Environment] = append(byEnv[record.Identity.Environment], record.Identity.DeploymentID)
		}
		perEnvironment := make([]string, 0, len(byEnv))
		for env, ids := range byEnv {
			perEnvironment = append(perEnvironment, env+": "+strings.Join(ids, ", "))
		}
		return resolvedApplication{}, &machine.Error{
			Code:        machine.ErrorOwnershipAmbiguous,
			CauseCode:   "application_name_ambiguous",
			Message:     fmt.Sprintf("application %q has multiple registered deployments on target %q: %v", name, target.Name, strings.Join(perEnvironment, "; ")),
			Resource:    target.Name + "/" + name,
			Next:        "Select one deployment by uuid: baha app " + command + " --uuid <deployment-id>, or by a distinct environment with -e/--environment.",
			Remediation: string(machine.RemediationOperatorReview),
		}
	}
	record := matches[0]
	return resolveRecordByIdentity(ctx, target, targetRoot, record, command)
}

// resolveRecordByIdentity reconstructs a resolved application from a single
// authoritative deployment record. It is shared by the name filter (exact
func resolveIncompleteRegisteredApplication(
	target deployment.ResolvedTarget,
	targetRoot string,
	id deployment.DeploymentIdentity,
	name, environment, command string,
) (resolvedApplication, bool, error) {
	deploymentRoot, err := deployment.DeploymentRoot(id)
	if err != nil {
		return resolvedApplication{}, false, err
	}
	store := application.Store{Root: filepath.Join(deploymentRoot, "state"), Namespace: target.Name}
	manifests, err := store.List()
	if err != nil {
		return resolvedApplication{}, false, incompleteError(id, "INCOMPLETE_DEPLOYMENT_STATE", "cannot be reconstructed safely", err)
	}

	var matches []application.Manifest
	for _, manifest := range manifests {
		if manifest.Name != name {
			continue
		}
		if environment != "" && manifest.Environment != environment {
			continue
		}
		matches = append(matches, manifest)
	}
	if len(matches) == 0 {
		if len(manifests) == 0 {
			return resolvedApplication{}, false, incompleteError(id, "INCOMPLETE_DEPLOYMENT_STATE", "has no protected application identity", nil)
		}
		return resolvedApplication{}, false, nil
	}
	if len(matches) > 1 {
		return resolvedApplication{}, false, incompleteError(id, "INCOMPLETE_DEPLOYMENT_IDENTITY_AMBIGUOUS", "contains multiple matching application identities", nil)
	}

	m := matches[0]
	id.ApplicationID = m.ApplicationID
	id.Application = m.Name
	id.Environment = m.Environment
	if err := id.Validate(); err != nil {
		return resolvedApplication{}, false, incompleteError(id, "INCOMPLETE_DEPLOYMENT_IDENTITY_MISMATCH", "does not provide a valid stable identity", err)
	}
	manifestPath := filepath.Join(store.Root, m.Name, "baseharbor.yaml")
	if commandRequiresLiveSource(command) {
		return resolvedApplication{}, false, &machine.Error{
			Code:      machine.ErrorSourceMissing,
			CauseCode: "INCOMPLETE_DEPLOYMENT_SOURCE",
			Message:   fmt.Sprintf("incomplete deployment %s/%s has no durable source record", id.Target, id.DeploymentID),
			Resource:  id.Target + "/" + id.DeploymentID,
			Next:      "Run the operation from the repository source so BaseHarbor can re-establish the deployment record.",
		}
	}
	return resolvedApplication{
		Target:               target,
		DeploymentIdentity:   id,
		Manifest:             m,
		ManifestPath:         manifestPath,
		TargetStateRoot:      targetRoot,
		DeploymentStateRoot:  deploymentRoot,
		Store:                store,
		SourceAvailable:      false,
		FromRepository:       false,
		IncompleteDeployment: true,
	}, true, nil
}

// incompleteError builds the machine error for an incomplete-deployment failure.
// All four call sites share the same resource/next/remediation shape, so this
// helper keeps the four cause codes and messages readable instead of repeating
// the boilerplate around each one.
func incompleteError(id deployment.DeploymentIdentity, causeCode, messageSuffix string, cause error) *machine.Error {
	return &machine.Error{
		Code:        machine.ErrorOwnershipAmbiguous,
		CauseCode:   causeCode,
		Message:     fmt.Sprintf("incomplete deployment %s/%s %s", id.Target, id.DeploymentID, messageSuffix),
		Resource:    id.Target + "/" + id.DeploymentID,
		Next:        "Inspect the protected deployment state before cleanup.",
		Remediation: string(machine.RemediationOperatorReview),
		Cause:       cause,
	}
}

// applicationNotRegisteredNext returns the "Next:" guidance for a
// "no registered deployment" error. Only apply receives an explicit
// deployment suggestion; other operations get neutral guidance that
// describes the state without pushing deployment.
func applicationNotRegisteredNext(command string) string {
	if command == "apply" {
		return "Run 'baha app list' to inspect registered applications, or run the command inside the application repository to deploy it."
	}
	return "Run 'baha app list' to inspect registered applications, or run the command inside the application repository."
}

func commandRequiresLiveSource(command string) bool {
	switch command {
	case "apply", "update", "plan", "preflight", "init":
		return true
	default:
		return false
	}
}

// parseDeploymentRecordVersionMismatch extracts the found and supported
// deployment record versions from the inner message of a
// deployable-version-mismatch deployment error so the CLI can surface the
// exact versions instead of a generic "no registered deployment".
func parseDeploymentRecordVersionMismatch(innerErr error) (found, expected int) {
	return deployment.DeploymentRecordVersionMismatchVersions(innerErr)
}
func extractApplicationEnvironment(args []string, command string) ([]string, string, error) {
	filtered := make([]string, 0, len(args))
	environment := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-e" || arg == "--environment":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return nil, "", usageError("--environment requires ENV", "Example: baha app "+command+" -e prod")
			}
			i++
			value := strings.TrimSpace(args[i])
			if environment != "" && environment != value {
				return nil, "", usageError("conflicting environment selections", "Specify -e/--environment only once.")
			}
			environment = value
		case strings.HasPrefix(arg, "--environment="):
			value := strings.TrimSpace(strings.TrimPrefix(arg, "--environment="))
			if value == "" {
				return nil, "", usageError("--environment requires ENV", "Example: baha app "+command+" --environment=prod")
			}
			if environment != "" && environment != value {
				return nil, "", usageError("conflicting environment selections", "Specify -e/--environment only once.")
			}
			environment = value
		case arg == "--uuid" || strings.HasPrefix(arg, "--uuid="):
			// The --uuid selector is consumed here: it is removed from the
			// positional args so it never counts toward the one-NAME limit and
			// never reaches the name filter. The value is captured separately by
			// extractApplicationUUID for the registered-application path.
			if arg == "--uuid" && i+1 >= len(args) {
				return nil, "", usageError("--uuid requires a deployment id", "Example: baha app "+command+" --uuid <deployment-id>")
			}
			if arg == "--uuid" {
				i++
			}
		default:
			filtered = append(filtered, arg)
		}
	}
	return filtered, environment, nil
}

// extractApplicationUUID pulls an optional --uuid <deployment-id> selector out
// of the raw args for the registered-application resolution path. It is the
// unambiguous identity for a name-colliding deployment that no -e value can
// disambiguate (0427-149). Only valid against the registered-application path;
// a repository/cwd command rejects it. A malformed uuid is rejected so the
// operator cannot accidentally resolve the wrong deployment.
func extractApplicationUUID(args []string) (string, error) {
	uuid := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--uuid":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return "", fmt.Errorf("--uuid requires a deployment id")
			}
			i++
			value := strings.TrimSpace(args[i])
			if uuid != "" && uuid != value {
				return "", usageError("conflicting deployment id selections", "Specify --uuid only once.")
			}
			uuid = value
		case strings.HasPrefix(arg, "--uuid="):
			value := strings.TrimSpace(strings.TrimPrefix(arg, "--uuid="))
			if uuid != "" && uuid != value {
				return "", usageError("conflicting deployment id selections", "Specify --uuid only once.")
			}
			uuid = value
		}
	}
	return uuid, nil
}

func configureRepositoryComposeEnvironment(repoRoot, stateRoot string) error {
	if strings.TrimSpace(os.Getenv("COMPOSE_ENV_FILES")) != "" {
		return nil
	}
	var paths []string
	for _, path := range []string{
		repositoryInitEnvPathFromStateRoot(stateRoot),
		filepath.Join(repoRoot, ".env"),
	} {
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect repository Compose environment file: %w", err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("repository Compose environment file %s is not a regular file", path)
		}
		paths = append(paths, path)
	}
	if len(paths) == 0 {
		return nil
	}
	if err := os.Setenv("COMPOSE_ENV_FILES", strings.Join(paths, ",")); err != nil {
		return fmt.Errorf("configure repository Compose environment files: %w", err)
	}
	return nil
}

func checkManifestPermissions(path string, fromRepository bool) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fromRepository {
		if info.Mode().Perm()&0o002 != 0 {
			return fmt.Errorf("repository manifest %s is writable by others (%o)", path, info.Mode().Perm())
		}
		return nil
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is accessible by group or others (%o)", path, info.Mode().Perm())
	}
	return nil
}
