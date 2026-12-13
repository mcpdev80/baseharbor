package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/devaccess"
	"github.com/mcpdev80/baseharbor/internal/devgateway"
	"github.com/mcpdev80/baseharbor/internal/exposure"
	"github.com/mcpdev80/baseharbor/internal/identityprovider"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

type managedIdentityExecution struct {
	execution *capability.Execution
	keycloak  *identityprovider.KeycloakDriver
	provider  capability.ProviderKind
	target    string
	manifest  application.Manifest
	runtime   bhruntime.RuntimeProvider
	files     application.RuntimeFiles
}

func prepareManagedIdentity(ctx context.Context, compose bhruntime.RuntimeProvider, resolved resolvedApplication, issuer serviceaccess.Issuer) (*managedIdentityExecution, error) {
	m := resolved.Manifest
	if !application.HasIdentity(m) {
		return nil, nil
	}
	bindings, err := application.CapabilityBindings(m)
	if err != nil {
		return nil, err
	}
	var identity capability.Binding
	found := false
	for _, binding := range bindings {
		if binding.Resource.Kind == capability.Identity {
			identity = binding
			found = true
			break
		}
	}
	if !found || identity.Identity == nil {
		return nil, fmt.Errorf("identity capability binding is missing")
	}

	files := application.RuntimeFilesFor(resolved.Store, m)
	var driver capability.Driver
	prepared := &managedIdentityExecution{
		provider: identity.Resource.Provider,
		target:   resolved.Target.Name,
		manifest: m,
		runtime:  compose,
		files:    files,
	}
	switch identity.Resource.Provider {
	case capability.ProviderKeycloak:
		// 0428-190: the resolved caller edge computes the canonical runtime
		// resource project ONCE with the shared registry builder and passes it
		// as the transient, non-persisted registration-context ownership anchor
		// through to the Keycloak realization, together with the store namespace
		// and the manifest environment of the same runtime configuration. The
		// registry validator reconstructs the canonical project with the SAME
		// builder and requires exact equality with the anchor. Nothing about
		// the stored signal target, the Compose project or the Witness
		// attribution changes.
		ownershipAnchor := observability.CanonicalRuntimeProjectName(resolved.Store.Namespace, m.Name, m.Environment)
		keycloak := identityprovider.NewKeycloakDriver(compose, m, files, issuer, resolved.TargetStateRoot, resolved.Target.Name, ownershipAnchor, resolved.Store.Namespace, m.Environment)
		driver = keycloak
		prepared.keycloak = keycloak
	case capability.ProviderExternalOIDC:
		external, err := identityprovider.NewRegisteredExternalDriver(m, files, resolved.TargetStateRoot)
		if err != nil {
			return nil, err
		}
		driver = external
	default:
		return nil, fmt.Errorf("unsupported identity provider %q", identity.Resource.Provider)
	}

	request := capability.Request{
		Requirement: capability.Requirement{Kind: capability.Identity, Name: identity.Resource.Name},
		Workload:    identity.Workload,
		Identity:    identity.Identity,
		Driver:      driver,
	}
	execution, _, err := capability.Prepare(ctx, m.Name, []capability.Request{request})
	if err != nil {
		return nil, err
	}
	prepared.execution = execution
	return prepared, nil
}

func provisionAndVerifyManagedIdentity(ctx context.Context, out io.Writer, prepared *managedIdentityExecution, exposure *managedExposureExecution) error {
	if prepared == nil {
		return nil
	}
	if prepared.keycloak != nil {
		origins, err := managedIdentityExposureOrigins(prepared, exposure)
		if err != nil {
			return err
		}
		if managedIdentityNeedsRealizedExposure(prepared) && len(origins) == 0 {
			return fmt.Errorf("managed identity cannot be verified before its public exposure is realized")
		}
		if err := prepared.keycloak.SetApplicationOrigins(origins); err != nil {
			return err
		}
	}
	if _, err := prepared.execution.ProvisionAndBind(ctx); err != nil {
		return err
	}
	if _, err := prepared.execution.Verify(ctx); err != nil {
		return err
	}
	fmt.Fprintf(out, "[READY] identity provider=%s standard=OIDC/OAuth2\n", prepared.provider)
	return nil
}

func managedIdentityExposureOrigins(identity *managedIdentityExecution, prepared *managedExposureExecution) ([]string, error) {
	if prepared == nil {
		return nil, nil
	}
	state := prepared.driver.State()
	// Before realization, development callback origins already follow the
	// declared public route names and the selected Target gateway. Resolve
	// those logical origins without pretending the provider has materialized.
	if identity != nil && devaccess.Enabled(identity.manifest.Environment) && len(state.Routes) == 0 {
		for _, route := range identity.manifest.Exposures {
			state.Routes = append(state.Routes, exposure.Route{Name: route.Name, Service: route.Service, Protocol: route.Protocol, Visibility: route.Visibility})
		}
	}
	return managedIdentityOriginsForRoutes(identity, state.Host, state.Routes)
}

func managedIdentityOriginsForRoutes(identity *managedIdentityExecution, host string, routes []exposure.Route) ([]string, error) {
	seen := map[string]struct{}{}
	var origins []string
	publicCount := 0
	for _, route := range routes {
		if !strings.EqualFold(route.Visibility, "internal") {
			publicCount++
		}
	}
	for _, route := range routes {
		if strings.EqualFold(route.Visibility, "internal") {
			continue
		}
		var origin string
		if identity != nil && devaccess.Enabled(identity.manifest.Environment) {
			service := devaccess.ExposureService(route.Name, publicCount)
			host, err := devaccess.ApplicationHost(identity.target, identity.manifest.Name, service)
			if err != nil {
				return nil, err
			}
			origin = devgateway.URLForRuntime(identity.target, host, identity.runtime)
		} else {
			host := strings.TrimSpace(host)
			if host == "" || route.PublishedPort < 1 || route.PublishedPort > 65535 || (route.ProviderProtocol != "" && route.ProviderProtocol != route.Protocol) {
				return nil, fmt.Errorf("managed application exposure is incomplete for identity redirect resolution")
			}
			origin = route.Protocol + "://" + net.JoinHostPort(host, strconv.Itoa(route.PublishedPort))
		}
		if _, ok := seen[origin]; ok {
			continue
		}
		seen[origin] = struct{}{}
		origins = append(origins, origin)
	}
	return origins, nil
}

func verifyExistingManagedIdentity(ctx context.Context, compose bhruntime.RuntimeProvider, resolved resolvedApplication, issuer serviceaccess.Issuer) error {
	m := resolved.Manifest
	if !application.HasIdentity(m) {
		return nil
	}
	bindings, err := application.CapabilityBindings(m)
	if err != nil {
		return err
	}
	var identityBinding capability.Binding
	found := false
	for _, binding := range bindings {
		if binding.Resource.Kind == capability.Identity {
			identityBinding = binding
			found = true
			break
		}
	}
	if !found || identityBinding.Identity == nil {
		return fmt.Errorf("identity capability binding is missing")
	}

	files := application.RuntimeFilesFor(resolved.Store, m)
	switch identityBinding.Resource.Provider {
	case capability.ProviderKeycloak:
		if issuer == nil && devaccess.Enabled(m.Environment) {
			issuer, err = resolveApplicationServiceIssuer(ctx, resolved, compose)
			if err != nil {
				return fmt.Errorf("load selected trust authority for identity verification: %w", err)
			}
		}
		var origins []string
		if len(m.Exposures) > 0 {
			state, _, err := exposure.Load(files)
			if err != nil {
				return fmt.Errorf("load managed exposure for identity verification: %w", err)
			}
			seen := map[string]struct{}{}
			publicCount := 0
			for _, route := range state.Routes {
				if !strings.EqualFold(route.Visibility, "internal") {
					publicCount++
				}
			}
			for _, route := range state.Routes {
				if strings.EqualFold(route.Visibility, "internal") {
					continue
				}
				origin := ""
				if devaccess.Enabled(m.Environment) {
					service := devaccess.ExposureService(route.Name, publicCount)
					host, err := devaccess.ApplicationHost(resolved.Target.Name, m.Name, service)
					if err != nil {
						return err
					}
					origin = devgateway.URLForRuntime(resolved.Target.Name, host, compose)
				} else {
					origin = route.Protocol + "://" + net.JoinHostPort(state.Host, strconv.Itoa(route.PublishedPort))
				}
				if _, ok := seen[origin]; ok {
					continue
				}
				seen[origin] = struct{}{}
				origins = append(origins, origin)
			}
		}
		// 0428-190: same transient, non-persisted ownership context at this
		// resolved caller edge (see prepareManagedIdentity); the anchor and its
		// namespace/environment metadata are only consumed if a registration
		// runs inside the verify path.
		ownershipAnchor := observability.CanonicalRuntimeProjectName(resolved.Store.Namespace, m.Name, m.Environment)
		driver := identityprovider.NewKeycloakDriver(compose, m, files, issuer, resolved.TargetStateRoot, resolved.Target.Name, ownershipAnchor, resolved.Store.Namespace, m.Environment)
		return driver.VerifyExisting(ctx, identityBinding, origins)
	case capability.ProviderExternalOIDC:
		driver, err := identityprovider.NewRegisteredExternalDriver(m, files, resolved.TargetStateRoot)
		if err != nil {
			return err
		}
		return driver.Verify(ctx, identityBinding.Resource, identityBinding)
	default:
		return fmt.Errorf("unsupported identity provider %q", identityBinding.Resource.Provider)
	}
}
