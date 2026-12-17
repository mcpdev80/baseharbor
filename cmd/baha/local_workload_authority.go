package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
)

type localInvocationKey struct{}
type localApplicationIDKey struct{}
type localWorkloadOperationKey struct{}

func withLocalInvocation(ctx context.Context, transport string) context.Context {
	return context.WithValue(ctx, localInvocationKey{}, transport)
}

func withoutLocalInvocation(ctx context.Context) context.Context {
	return withLocalInvocation(ctx, "")
}

// isLocalRuntimeAccessProvider reports a host-local Target access provider
// form: the bare "local" alias or the runtime-specific "local-<runtime>"
// name. The grant path still verifies the local engine below before it
// trusts the invocation.
func isLocalRuntimeAccessProvider(provider string) bool {
	return provider == "local" || strings.HasPrefix(provider, "local-")
}

func localWorkloadScope(ctx context.Context, operation string) context.Context {
	if !operatorauth.LocalWorkloadOperation(operation) {
		operation = ""
	}
	return context.WithValue(ctx, localWorkloadOperationKey{}, operation)
}

// The opaque grant is invocation-local and binds the runtime check to typed
// operation and UID values. It protects against accidental internal misuse;
// the local OS user remains the security boundary. Portable labels never
// replace the existing remote/tenant/management/OIDC checks.
func verifiedLocalWorkloadAuthority(ctx context.Context, target, environment string) (operatorauth.LocalOperationGrant, bool, error) {
	return verifiedLocalWorkloadAuthorityWithRuntime(ctx, target, environment, detectRuntimeForTarget)
}

// localRuntimeAuthorityTarget checks invocation and Target policy before the
// runtime probe. It does not resolve or create an environment identity.
func localRuntimeAuthorityTarget(ctx context.Context, target, environment string) (deployment.ResolvedTarget, bool, error) {
	transport, _ := ctx.Value(localInvocationKey{}).(string)
	if transport != "cli" && transport != "stdio" {
		return deployment.ResolvedTarget{}, false, nil
	}
	if _, scoped := tenancy.FromContext(ctx); scoped {
		return deployment.ResolvedTarget{}, false, nil
	}
	if _, managed := ctx.Value(coreAuthorityContextKey{}).(deployment.ResolvedTarget); managed {
		return deployment.ResolvedTarget{}, false, nil
	}
	selected, err := effectiveTarget(withTargetOverride(ctx, target))
	if err != nil {
		return deployment.ResolvedTarget{}, false, err
	}
	if selected.Name != strings.TrimSpace(target) || selected.TenantID != "" {
		return deployment.ResolvedTarget{}, false, nil
	}
	// Host-local Target access arrives in two shapes: the bare alias "local"
	// and the runtime-specific "local-<runtime>" provider name the fixtures and
	// registration commands record for "--access local-docker" (and its Podman
	// sibling) when the local reference defaults the provider. Both stay
	// host-local: the runtime probe below still decides whether this
	// invocation actually owns the local engine, so accepting the name never
	// widens the trust boundary. Remote and connector providers keep failing
	// closed.
	if selected.AccessProvider != "" && !isLocalRuntimeAccessProvider(selected.AccessProvider) {
		return deployment.ResolvedTarget{}, false, nil
	}
	if _, found, err := deployment.OperatorAuthForTargetEnvironment(target, environment); err != nil {
		return deployment.ResolvedTarget{}, false, err
	} else if found {
		return deployment.ResolvedTarget{}, false, nil
	}
	for _, name := range []string{operatorauth.EnvIssuer, operatorauth.EnvClientID, operatorauth.EnvScopes, operatorauth.EnvCallbackPort} {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			return deployment.ResolvedTarget{}, false, nil
		}
	}
	root, err := targetRuntimeStateRoot(selected)
	if err != nil {
		return deployment.ResolvedTarget{}, false, err
	}
	targetRoot, err := deployment.TargetStateRoot(selected.Name)
	if err != nil {
		return deployment.ResolvedTarget{}, false, err
	}
	for _, dir := range []string{targetRoot, root} {
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return deployment.ResolvedTarget{}, false, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 {
			return deployment.ResolvedTarget{}, false, errors.New("local runtime owner directories are unprotected or redirected; preserve state and recover its authority")
		}
	}
	if _, err := coreinstallation.Load(root); err == nil {
		return deployment.ResolvedTarget{}, false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return deployment.ResolvedTarget{}, false, err
	}
	if _, err := os.Lstat(filepath.Join(root, "installation.json")); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return deployment.ResolvedTarget{}, false, err
		}
		return deployment.ResolvedTarget{}, false, errors.New("management installation ownership is incomplete; recover its existing authority before retry")
	}
	return selected, true, nil
}

func verifiedLocalWorkloadAuthorityWithRuntime(ctx context.Context, target, environment string, resolve func(context.Context, deployment.ResolvedTarget) (bhruntime.RuntimeProvider, error)) (operatorauth.LocalOperationGrant, bool, error) {
	var authority operatorauth.LocalOperationGrant
	operation, _ := ctx.Value(localWorkloadOperationKey{}).(string)
	if !operatorauth.LocalWorkloadOperation(operation) {
		return authority, false, nil
	}
	selected, local, err := localRuntimeAuthorityTarget(ctx, target, environment)
	if err != nil || !local {
		return authority, false, err
	}
	provider, err := resolve(ctx, selected)
	if err != nil {
		return authority, false, localRuntimeAuthorityUnavailable(err)
	}
	if !localRuntimeEngine(provider) {
		return authority, false, nil
	}
	operationContract, ok := machine.OperationByID(operation)
	if !ok {
		return nil, false, nil
	}
	applicationID, _ := ctx.Value(localApplicationIDKey{}).(string)
	if applicationID == "" {
		// Observation callers can report the runtime check but cannot issue a
		// grant without a canonical application UID.
		return nil, true, nil
	}
	grant, err := operatorauth.CheckLocalRuntimeGrantWithEnvironment(operationContract, applicationID, func() error {
		return verifyLocalRuntimeBinding(ctx, selected, provider)
	}, func() (string, error) {
		return deployment.EnvironmentID(target, environment)
	})
	if err != nil {
		return nil, false, localRuntimeAuthorityUnavailable(err)
	}
	return grant, true, nil
}

func verifyLocalRuntimeBinding(ctx context.Context, selected deployment.ResolvedTarget, provider bhruntime.RuntimeProvider) error {
	if err := validateTargetDockerBinding(ctx, selected, provider, false); err != nil {
		return err
	}
	if provider.Kind() == bhruntime.ProviderPodman {
		local, ok := provider.(interface{ VerifyLocalRuntimeAuthority(context.Context) error })
		if !ok {
			return errors.New("native local runtime observation is unavailable")
		}
		return local.VerifyLocalRuntimeAuthority(ctx)
	}
	return nil
}

func localRuntimeEngine(provider bhruntime.RuntimeProvider) bool {
	if provider == nil {
		return false
	}
	if provider.Kind() == bhruntime.ProviderPodman {
		return true
	} // Requires the native observation above.
	engine := bhruntime.DockerEngineForProvider(provider)
	return provider.Kind() == bhruntime.ProviderDocker && engine != nil && engine.Verified && engine.DaemonID != "" && strings.HasPrefix(engine.Endpoint, "unix:///") && (engine.Mode == "rootless" || engine.Mode == "rootful")
}

func localRuntimeAuthorityUnavailable(cause error) error {
	return &machine.Error{Code: machine.ErrorRuntimeUnavailable, CauseCode: "local_runtime_authority_unverifiable", Message: "The selected local runtime authority could not be verified.", Next: "Verify the selected Target and its local engine binding, then retry; no OIDC service or fallback runtime was installed.", Cause: cause, Retryable: true}
}

func applicationBoundaryOperation(command string) string {
	switch command {
	case "init", "adopt":
		return "app.adopt"
	case "create", "configure", "environment", "connection":
		return "app." + command
	case "up":
		return "apply"
	case "down":
		return "app.stop"
	case "show":
		return "app.show"
	case "footprint show":
		return "app.footprint.show"
	case "preflight":
		return "app.preflight"
	default:
		return command
	}
}
