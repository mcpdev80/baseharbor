package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/identityprovider"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/openbao"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

// writeManagedOperatorCAFile atomically persists the managed operator CA so the
// operator OIDC discovery path can trust it via the state-dir default file
// (see operatorauth.DefaultTrustPath). The CA is added to the trust pool
// additively on top of the system trust pool; it never replaces it.
func writeManagedOperatorCAFile(ctx context.Context, issuer serviceaccess.Issuer, dataDir string) error {
	if issuer == nil {
		return nil
	}
	trust, err := issuer.TrustBundle(ctx)
	if err != nil {
		return err
	}
	if len(trust.PEM) == 0 {
		return errors.New("managed operator CA trust bundle is empty")
	}
	root := strings.TrimSpace(os.Getenv("BASEHARBOR_STATE_DIR"))
	if root == "" {
		root = dataDir
	}
	dir := filepath.Join(root, operatorauth.DefaultManagedCAFile)
	dir = filepath.Dir(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, filepath.Base(operatorauth.DefaultManagedCAFile))
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, trust.PEM, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func ensureOperatorAuthForBoundary(ctx context.Context, target, environment string) error {
	if !operatorauth.ManagedEnvironment(environment) || !operatorauth.EnforcementEnabled(ctx) {
		return nil
	}
	// The operator-auth boundary may be deferred past caller-error usage
	// validation: a usage failure must surface before an authorization failure.
	// The caller re-authorizes the actual runtime operation explicitly before
	// anything runs; this never weakens the enforced boundary.
	if operatorauth.ShouldSkipResolveOperatorBoundary(ctx) {
		return nil
	}
	if _, ok := operatorauth.PrincipalFromContext(ctx); ok {
		return nil
	}
	if _, local, err := verifiedLocalWorkloadAuthority(ctx, target, environment); err != nil {
		return err
	} else if local {
		return nil
	}
	cfg, err := resolveOperatorAuthBoundaryConfig(ctx, target, environment)
	if err != nil {
		return operatorBoundaryError(err, target, environment)
	}
	interactive, hasInteractiveIO := operatorauth.InteractiveFromContext(ctx)
	hasTerminalInput := interactive.In != nil && readerIsTerminal(interactive.In)
	headlessLoginRequested := strings.TrimSpace(os.Getenv("BASEHARBOR_OPERATOR_OIDC_AUTH_CODE_FILE")) != ""
	if noInput(ctx) || (hasInteractiveIO && !hasTerminalInput && !headlessLoginRequested) {
		ctx = operatorauth.WithInteractive(ctx, nil, nil, nil)
	}
	_, err = operatorauth.Ensure(ctx, target, environment, cfg)
	if err != nil {
		return operatorBoundaryError(err, target, environment)
	}
	if cfg.Provider == "managed-keycloak" {
		return finalizeManagedOperatorKeycloak(ctx, target, environment)
	}
	return nil
}

func operatorBoundaryError(err error, target, environment string) error {
	if !errors.Is(err, operatorauth.ErrConfigurationRequired) && !errors.Is(err, operatorauth.ErrAuthenticationRequired) {
		return err
	}
	problem := machine.Classify(err)
	problem.Resource = target + "/" + environment
	if errors.Is(err, operatorauth.ErrConfigurationRequired) {
		problem.Message = "operator authentication requires OIDC configuration for managed environments"
	}
	return problem
}

func resolveStoredOperatorAuthBoundary(target, environment string) (operatorauth.Config, bool, error) {
	stored, found, err := deployment.OperatorAuthForTargetEnvironment(target, environment)
	if err != nil {
		return operatorauth.Config{}, false, err
	}
	if !found {
		return operatorauth.Config{}, false, nil
	}
	cfg, err := operatorAuthRuntimeConfig(stored)
	if err != nil {
		return operatorauth.Config{}, false, err
	}
	return cfg, true, nil
}

func resolveOperatorAuthBoundaryConfig(ctx context.Context, target, environment string) (operatorauth.Config, error) {
	stored, found, err := deployment.OperatorAuthForTargetEnvironment(target, environment)
	if err != nil {
		return operatorauth.Config{}, err
	}
	if found {
		return operatorAuthRuntimeConfig(stored)
	}

	if envCfg, envErr := operatorauth.ConfigFromEnv(); envErr == nil {
		if persistErr := persistOperatorAuthBoundary(target, environment, envCfg); persistErr != nil {
			return operatorauth.Config{}, persistErr
		}
		return envCfg, nil
	}

	interactive, ok := operatorauth.InteractiveFromContext(ctx)
	if noInput(ctx) || assumeYes(ctx) || !ok || interactive.In == nil || !readerIsTerminal(interactive.In) {
		return operatorauth.Config{}, operatorauth.ErrConfigurationRequired
	}

	fmt.Fprintf(interactive.Out, "%s requires authenticated BaseHarbor operator access.\n", strings.ToUpper(environment))
	configure, err := promptYesNo(bufio.NewReader(interactive.In), interactive.Out, "Operator authentication is not configured. Configure it now?", true)
	if err != nil {
		return operatorauth.Config{}, err
	}
	if !configure {
		return operatorauth.Config{}, operatorauth.ErrConfigurationRequired
	}
	return bootstrapOperatorAuthBoundary(ctx, target, environment, interactive)
}

// The tenant command checks local Core ownership before offering managed setup.
// Other login and operation entry points still use the ordinary auth boundary.
func resolveExplicitOperatorLoginConfig(ctx context.Context, target, environment string, initTenant, configureManaged bool) (operatorauth.Config, error) {
	if initTenant && configureManaged {
		cfg, found, err := resolveStoredOperatorAuthBoundary(target, environment)
		if err != nil {
			return operatorauth.Config{}, err
		}
		if found {
			if cfg.Provider != "managed-keycloak" {
				return operatorauth.Config{}, usageError("an external operator OIDC provider is already configured", "Omit --configure-managed-keycloak to use the configured provider.")
			}
			return cfg, nil
		}
		if _, err := operatorauth.ConfigFromEnv(); err == nil {
			return operatorauth.Config{}, usageError("an operator OIDC provider is configured through the environment", "Omit --configure-managed-keycloak to use the configured provider.")
		}
		cfg, err = bootstrapManagedOperatorKeycloak(ctx, target, environment)
		if err != nil {
			return operatorauth.Config{}, err
		}
		return cfg, persistOperatorAuthBoundary(target, environment, cfg)
	}
	cfg, err := resolveOperatorAuthBoundaryConfig(ctx, target, environment)
	if initTenant && errors.Is(err, operatorauth.ErrConfigurationRequired) {
		problem := machine.Classify(operatorBoundaryError(err, target, environment))
		problem.Next = "On the owning Core, rerun 'baha access tenant init -e ENV --configure-managed-keycloak --no-browser' with the selected environment, or supply an external OIDC configuration."
		return operatorauth.Config{}, problem
	}
	return cfg, err
}

func bootstrapOperatorAuthBoundary(ctx context.Context, target, environment string, interactive operatorauth.Interactive) (operatorauth.Config, error) {
	reader := bufio.NewReader(interactive.In)
	fmt.Fprintln(interactive.Out, "Operator authentication:")
	fmt.Fprintln(interactive.Out, "  1. Managed/shared Keycloak")
	fmt.Fprintln(interactive.Out, "  2. External OIDC provider")
	choice, err := promptLine(reader, interactive.Out, "Selection", "1")
	if err != nil {
		return operatorauth.Config{}, err
	}

	var cfg operatorauth.Config
	switch strings.TrimSpace(choice) {
	case "1", "managed", "managed-keycloak", "keycloak":
		cfg, err = bootstrapManagedOperatorKeycloak(ctx, target, environment)
	case "2", "external", "external-oidc":
		cfg, err = bootstrapExternalOperatorOIDC(reader, interactive.Out)
	default:
		return operatorauth.Config{}, fmt.Errorf("unsupported operator authentication selection %q", choice)
	}
	if err != nil {
		return operatorauth.Config{}, err
	}
	if err := persistOperatorAuthBoundary(target, environment, cfg); err != nil {
		return operatorauth.Config{}, err
	}
	return cfg, nil
}

func bootstrapExternalOperatorOIDC(reader *bufio.Reader, out interface{ Write([]byte) (int, error) }) (operatorauth.Config, error) {
	issuer, err := promptLine(reader, out, "OIDC issuer", "")
	if err != nil {
		return operatorauth.Config{}, err
	}
	clientID, err := promptLine(reader, out, "OIDC native client ID", "")
	if err != nil {
		return operatorauth.Config{}, err
	}
	cfg := operatorauth.Config{
		Provider: "external-oidc",
		Issuer:   strings.TrimRight(strings.TrimSpace(issuer), "/"),
		ClientID: strings.TrimSpace(clientID),
		Scopes:   []string{"openid", "profile", "email"},
	}
	if err := cfg.Validate(); err != nil {
		return operatorauth.Config{}, err
	}
	return cfg, nil
}

func operatorAuthRuntimeConfig(stored deployment.OperatorAuthEnvironmentConfig) (operatorauth.Config, error) {
	cfg := operatorauth.Config{
		Provider:     strings.TrimSpace(stored.Provider),
		Issuer:       strings.TrimRight(strings.TrimSpace(stored.Issuer), "/"),
		ClientID:     strings.TrimSpace(stored.ClientID),
		Scopes:       append([]string(nil), stored.Scopes...),
		CallbackPort: stored.CallbackPort,
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "profile", "email"}
	}
	if err := cfg.Validate(); err != nil {
		return operatorauth.Config{}, err
	}
	return cfg, nil
}

func persistOperatorAuthBoundary(target, environment string, cfg operatorauth.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	err := deployment.SetOperatorAuthForTargetEnvironment(target, environment, deployment.OperatorAuthEnvironmentConfig{
		Provider:     cfg.Provider,
		Issuer:       cfg.Issuer,
		ClientID:     cfg.ClientID,
		Scopes:       append([]string(nil), cfg.Scopes...),
		CallbackPort: cfg.CallbackPort,
	})
	if err != nil {
		if strings.TrimSpace(target) == "local" && strings.Contains(err.Error(), "not configured") {
			return errors.New("managed test/prod operator authentication requires an explicit BaseHarbor target; create one with 'baha target new' or configure OIDC through environment inputs for this invocation")
		}
		return err
	}
	return nil
}

func bootstrapManagedOperatorKeycloak(ctx context.Context, target, environment string) (operatorauth.Config, error) {
	configured, err := deployment.LoadConfig()
	if err != nil {
		return operatorauth.Config{}, err
	}
	resolvedTarget, err := configured.ResolveTarget(target, "")
	if err != nil {
		return operatorauth.Config{}, err
	}
	compose, err := detectRuntimeForTarget(ctx, resolvedTarget)
	if err != nil {
		return operatorauth.Config{}, err
	}
	platformFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		return operatorauth.Config{}, errors.New("managed operator Keycloak requires the BaseHarbor control plane to be ready; run 'baha platform local up' first or choose an external OIDC provider")
	}
	issuer := openbao.NewServiceIssuer(compose, platformFiles)
	status, err := issuer.Status(ctx)
	if err != nil || !status.Ready {
		if err != nil {
			return operatorauth.Config{}, fmt.Errorf("managed operator Keycloak requires ready BaseHarbor PKI: %w", err)
		}
		return operatorauth.Config{}, errors.New("managed operator Keycloak requires ready BaseHarbor PKI")
	}
	dataDir, err := deployment.TargetStateRoot(target)
	if err != nil {
		return operatorauth.Config{}, err
	}
	managed, err := identityprovider.EnsureManagedOperatorOIDC(ctx, compose, issuer, dataDir, target, target, environment)
	if err != nil {
		return operatorauth.Config{}, err
	}
	if err := writeManagedOperatorCAFile(ctx, issuer, dataDir); err != nil {
		// A failed CA write is non-fatal for the login itself but removes the
		// headless-completion path; surface it clearly.
		return operatorauth.Config{}, fmt.Errorf("persist managed operator CA for headless login: %w", err)
	}
	cfg := operatorauth.Config{
		Provider:     "managed-keycloak",
		Issuer:       managed.Issuer,
		ClientID:     managed.ClientID,
		Scopes:       []string{"openid", "profile", "email"},
		CallbackPort: managed.CallbackPort,
	}
	if err := cfg.Validate(); err != nil {
		return operatorauth.Config{}, err
	}
	return cfg, nil
}

func finalizeManagedOperatorKeycloak(ctx context.Context, target, environment string) error {
	configured, err := deployment.LoadConfig()
	if err != nil {
		return err
	}
	resolvedTarget, err := configured.ResolveTarget(target, "")
	if err != nil {
		return err
	}
	compose, err := detectRuntimeForTarget(ctx, resolvedTarget)
	if err != nil {
		return err
	}
	platformFiles, err := existingTargetRuntimeFiles(ctx)
	if err != nil {
		return err
	}
	issuer := openbao.NewServiceIssuer(compose, platformFiles)
	dataDir, err := deployment.TargetStateRoot(target)
	if err != nil {
		return err
	}
	return identityprovider.FinalizeManagedOperatorOIDC(ctx, compose, issuer, dataDir, target, target, environment)
}
