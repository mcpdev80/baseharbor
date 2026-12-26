package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/health"
	"github.com/mcpdev80/baseharbor/internal/identityprovider"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
)

func authorizeCoreStartup(ctx context.Context, target deployment.ResolvedTarget, explicit bool) (bool, error) {
	if explicit {
		allowed, err := authorizeLocalCoreBootstrap(ctx, target)
		if err != nil || allowed {
			return allowed, err
		}
	}
	return false, authorizeCurrentMCPContext(ctx, "control-plane.up", target.Name, "", "")
}

// inspectCoreBeforeOperatorSetup exposes readiness only. A CLI operator can
// check an owned first startup before enrollment without listing services,
// installation and engine IDs, or provider diagnostics.
func inspectCoreBeforeOperatorSetup(ctx context.Context, target deployment.ResolvedTarget) (controlPlaneReport, bool, error) {
	eligible, err := localCoreBeforeOperatorSetup(ctx, target)
	if err != nil || !eligible {
		return controlPlaneReport{}, false, err
	}
	root, err := targetRuntimeStateRoot(target)
	if err != nil {
		return controlPlaneReport{}, false, err
	}
	if err := inspectLocalBootstrapRoot(root); err != nil {
		return controlPlaneReport{}, false, err
	}
	result := controlPlaneReport{Target: target.Name, State: "not_deployed"}
	state, err := coreinstallation.Load(root)
	if errors.Is(err, os.ErrNotExist) {
		return result, true, nil
	}
	if err != nil {
		return controlPlaneReport{}, false, err
	}
	if state.Spec.Target != target.Name || state.Spec.Runtime != target.RuntimeProvider {
		return controlPlaneReport{}, false, errors.New("Core belongs to another installation selection")
	}
	result.State = "degraded"
	if !state.Ready {
		return result, true, nil
	}
	if err := verifyLocalBootstrapRuntime(ctx, target, false); err != nil {
		return result, true, nil
	}
	files, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		return result, true, nil
	}
	_, ready := health.Format(health.RuntimeChecksForFiles(files))
	if ready && identityprovider.VerifyCoreIdentity(ctx, filepath.Dir(root), target.Name, state.ID, state.IdentityIssuer) == nil {
		result.Ready = true
		result.State = "running"
	}
	return result, true, nil
}

func localCoreBeforeOperatorSetup(ctx context.Context, target deployment.ResolvedTarget) (bool, error) {
	transport, _ := ctx.Value(localInvocationKey{}).(string)
	_, authenticated := operatorauth.PrincipalFromContext(ctx)
	_, scoped := tenancy.FromContext(ctx)
	_, managed := ctx.Value(coreAuthorityContextKey{}).(deployment.ResolvedTarget)
	if transport != "cli" || authenticated || scoped || managed || target.TenantID != "" ||
		(target.AccessProvider != "" && !isLocalRuntimeAccessProvider(target.AccessProvider)) {
		return false, nil
	}
	cfg, err := deployment.ReadConfig()
	if err != nil {
		return false, err
	}
	if len(cfg.Targets[target.Name].OperatorAuth) != 0 {
		return false, nil
	}
	for _, key := range []string{operatorauth.EnvIssuer, operatorauth.EnvClientID, operatorauth.EnvScopes, operatorauth.EnvCallbackPort} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return false, nil
		}
	}
	return true, nil
}

func authorizeLocalCoreBootstrap(ctx context.Context, target deployment.ResolvedTarget) (bool, error) {
	eligible, err := localCoreBeforeOperatorSetup(ctx, target)
	if err != nil || !eligible {
		return false, err
	}
	root, err := targetRuntimeStateRoot(target)
	if err != nil {
		return false, err
	}
	if err := inspectLocalBootstrapRoot(root); err != nil {
		return false, err
	}
	state, err := coreinstallation.Load(root)
	fresh := errors.Is(err, os.ErrNotExist)
	if !fresh {
		if err != nil {
			return false, err
		}
		if state.Ready || !state.LocalBootstrapPending || state.Spec.Target != target.Name || state.Spec.Runtime != target.RuntimeProvider {
			return false, nil
		}
	}
	operation, _ := machine.OperationByID("control-plane.up")
	request := operatorauth.AuthorizationRequest{
		Operation: operation,
		Context:   machine.OperationContext{Target: target.Name, Resource: root},
	}
	grant, err := operatorauth.CheckLocalCoreBootstrapGrant(request, func() error {
		return verifyLocalBootstrapRuntime(ctx, target, fresh)
	})
	if err != nil {
		if fresh && target.Name == "local" && target.RuntimeProvider == "docker" && errors.Is(err, bhruntime.ErrRuntimeNotFound) {
			cfg, configErr := deployment.ReadConfig()
			if configErr != nil {
				return false, configErr
			}
			if _, configured := cfg.Targets[target.Name]; !configured {
				return false, &machine.Error{
					Code: machine.ErrorRuntimeUnavailable, CauseCode: "implicit_docker_unavailable",
					Message:  "The implicit local Target uses Docker, and Docker Compose is unavailable.",
					Next:     "Start rootless Docker, or on a Podman host run 'baha target new podman-local --runtime-provider podman --access local-podman --reference local --default' and then 'baha platform local up'.",
					Resource: target.Name, Cause: err, Retryable: true,
				}
			}
		}
		return false, localRuntimeAuthorityUnavailable(err)
	}
	_, err = operatorauth.AuthorizeMachineOperationWithLocalGrant(ctx, request, grant)
	return err == nil, err
}

func inspectLocalBootstrapRoot(root string) error {
	for parent := filepath.Dir(filepath.Dir(root)); parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
		info, err := os.Lstat(parent)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			return errors.New("Core bootstrap state path is redirected or inaccessible")
		}
	}
	for _, path := range []string{filepath.Dir(root), root, filepath.Join(root, "installation.json")} {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !ownedByEffectiveUser(info) || info.Mode().Perm()&0077 != 0 ||
			(path == filepath.Join(root, "installation.json") && !info.Mode().IsRegular()) ||
			(path != filepath.Join(root, "installation.json") && !info.IsDir()) {
			return errors.New("Core bootstrap requires protected state owned by the local OS user")
		}
	}
	return nil
}

func ownedByEffectiveUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

func verifyLocalBootstrapRuntime(ctx context.Context, target deployment.ResolvedTarget, fresh bool) error {
	provider, err := detectRuntimeForTarget(ctx, target)
	if err != nil {
		return err
	}
	if !localRuntimeEngine(provider) {
		return errors.New("Core bootstrap requires a verified local runtime")
	}
	if engine := bhruntime.DockerEngineForProvider(provider); engine != nil {
		info, err := os.Lstat(strings.TrimPrefix(engine.Endpoint, "unix://"))
		if err != nil || info.Mode()&os.ModeSocket == 0 || !ownedByEffectiveUser(info) {
			return errors.New("Core bootstrap requires a Docker socket owned by the local OS user")
		}
		implicitDocker := target.DockerEndpoint == "" && target.DockerContext == "" && target.DockerMode == ""
		if engine.Mode != "rootless" && !(implicitDocker && engine.VerifiedMacOSDesktopWorkstation()) {
			return errors.New("Core bootstrap requires rootless Docker or the verified native macOS Docker Desktop workstation")
		}
	}
	if err := verifyLocalRuntimeBinding(ctx, target, provider); err != nil {
		return err
	}
	if conflict, err := bhruntime.SharedCoreOwnerConflictForEngine(ctx, provider, targetRuntimeProjectName(target)); err != nil {
		return err
	} else if conflict != nil {
		return conflict
	}
	if fresh {
		for _, project := range []string{targetRuntimeProjectName(target), bhruntime.SharedProjectName(target.Name + "-core")} {
			resources, err := provider.ListOwnedProjectResources(ctx, project)
			if err != nil {
				return err
			}
			if len(resources) > 0 {
				return errors.New("Core runtime resources exist without an authoritative local installation; recover the existing owner")
			}
		}
	}
	return nil
}
