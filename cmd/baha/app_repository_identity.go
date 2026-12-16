package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/environment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	"github.com/mcpdev80/baseharbor/internal/repositoryinspect"
)

type repositoryAttachment struct {
	ApplicationID string `json:"application_id"`
	Application   string `json:"application"`
	Environment   string `json:"environment"`
}

type repositoryAttachmentResult struct {
	Application   string `json:"application"`
	ApplicationID string `json:"application_id"`
	Environment   string `json:"environment"`
	Revision      string `json:"revision"`
}

func attachRepositoryApplication(ctx context.Context, root, targetName string, selector repositoryAttachment) (repositoryAttachmentResult, error) {
	targetName = strings.TrimSpace(targetName)
	if err := validateRepositoryAttachmentSelector(targetName, selector); err != nil {
		return repositoryAttachmentResult{}, err
	}
	if strings.TrimSpace(root) == "" {
		return repositoryAttachmentResult{}, errors.New("attachment requires the checkout path")
	}
	// A checkout attachment observes an existing deployment. It must not
	// obtain local workload authority that can allocate an environment ID.
	ctx = withTargetOverride(withoutLocalInvocation(ctx), targetName)
	target, err := effectiveTarget(ctx)
	if err != nil {
		return repositoryAttachmentResult{}, err
	}
	if target.Name != targetName {
		return repositoryAttachmentResult{}, machine.NewError(machine.ErrorPolicyDenied,
			"The resolved Target does not match the requested checkout attachment.", "Select the exact owning Target.", false)
	}
	if _, _, err := applicationCoreTarget(ctx); err != nil {
		return repositoryAttachmentResult{}, err
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return repositoryAttachmentResult{}, err
	}
	manifestPath := filepath.Join(absolute, application.RepositoryManifestName)
	if err := authorizeRepositoryAttachment(ctx, target, selector, manifestPath); err != nil {
		return repositoryAttachmentResult{}, err
	}
	return readRepositoryAttachment(target, selector)
}

func validateRepositoryAttachmentSelector(targetName string, selector repositoryAttachment) error {
	if targetName == "" || selector.ApplicationID == "" || selector.Environment == "" || selector.Application == "" {
		return errors.New("attachment requires an application ID, name, Target, and environment")
	}
	if err := application.ValidateApplicationID(selector.ApplicationID); err != nil {
		return err
	}
	return environment.ValidateName(selector.Environment)
}

func readRepositoryAttachment(target deployment.ResolvedTarget, selector repositoryAttachment) (repositoryAttachmentResult, error) {
	record, found, err := deployment.FindDeployment(target.Name, selector.ApplicationID, selector.Environment)
	if err != nil {
		return repositoryAttachmentResult{}, err
	}
	if !found || record.Identity.Application != selector.Application {
		return repositoryAttachmentResult{}, errors.New("no canonical application matches the requested attachment")
	}
	revision := strings.TrimSpace(record.Applied.LastAppliedRef)
	if len(record.References) > 0 {
		// A submission records the reference before it is applied.
		revision = ""
		if applied := record.References[deployment.ReferenceApplied]; applied != nil && !applied.At.IsZero() {
			revision = strings.TrimSpace(applied.Release)
		}
	}
	if revision == "" {
		return repositoryAttachmentResult{}, errors.New("the canonical application has no applied revision")
	}
	return repositoryAttachmentResult{
		Application:   record.Identity.Application,
		ApplicationID: record.Identity.ApplicationID,
		Environment:   record.Identity.Environment,
		Revision:      revision,
	}, nil
}

func authorizeRepositoryAttachment(ctx context.Context, target deployment.ResolvedTarget, selector repositoryAttachment, manifestPath string) error {
	ctx = operatorauth.ClearResolveOperatorBoundary(ctx)
	if err := ensureOperatorAuthForBoundary(ctx, target.Name, selector.Environment); err != nil {
		return machine.Wrap(machine.ErrorAuthenticationFailed, err, "Authenticate the operator on the selected Core and environment.", false)
	}
	cfg, protected, err := resolveStoredOperatorAuthBoundary(target.Name, selector.Environment)
	if err != nil {
		return err
	}
	if protected {
		principal, ok := operatorauth.PrincipalFromContext(ctx)
		if !ok || !principal.IssuerVerified || strings.TrimRight(principal.Issuer, "/") != strings.TrimRight(cfg.Issuer, "/") {
			return machine.NewAuthenticationDenied("The operator session does not match the selected environment's configured issuer.")
		}
	}
	return authorizeRepositoryAttachmentScope(ctx, target, selector, manifestPath)
}

func authorizeRepositoryAttachmentScope(ctx context.Context, target deployment.ResolvedTarget, selector repositoryAttachment, manifestPath string) error {
	operation, ok := machine.OperationByID("app.adopt")
	if !ok {
		return machine.NewError(machine.ErrorValidationFailed, "Unknown BaseHarbor application attachment operation.",
			"Use a registered machine operation.", false)
	}
	_, err := operatorauth.AuthorizeMachineOperation(ctx, operatorauth.AuthorizationRequest{
		Operation:      operation,
		TargetTenantID: target.TenantID,
		ApplicationID:  selector.ApplicationID,
		Context: machine.OperationContext{
			Application: selector.ApplicationID,
			Environment: selector.Environment,
			Target:      target.Name,
			Workspace:   manifestPath,
		},
	})
	return err
}

func resolveRepositoryLifecycleIntent(ctx context.Context, target deployment.ResolvedTarget, selection application.RepositoryEnvironmentSelection, command string) (application.RepositoryEnvironmentSelection, error) {
	m := selection.Manifest
	if !application.HasExplicitWorkload(m) {
		inspection, err := repositoryinspect.Inspect(ctx, selection.RepositoryRoot)
		if err != nil {
			return selection, err
		}
		if inspection.SelectedWorkloadSource != nil && inspection.SelectedWorkloadSource.Kind == repositoryinspect.WorkloadSourceCompose {
			analysis, err := repositoryinspect.AnalyzeComposeFile(selection.RepositoryRoot, inspection.SelectedWorkloadSource.Path)
			if err != nil {
				return selection, err
			}
			// Reuse the existing classifier, but consume only actual workload.
			// Detected infrastructure is never promoted to managed intent.
			if len(analysis.WorkloadServices) > 0 {
				m = application.WithWorkloadComponents(m, analysis.WorkloadServices...)
			}
		}
	}
	if err := m.Validate(); err != nil {
		return selection, &machine.Error{Code: machine.ErrorInvalidWorkload, CauseCode: "workload_missing", Message: "Application has no supported workload or runtime service.", Next: "Add a supported Compose source and run baha app init.", Cause: err}
	}
	owner := application.Store{Root: filepath.Join(selection.RepositoryRoot, ".baseharbor", "apps")}
	snapshot, err := repositoryIdentityClaims(target, selection.RepositoryRoot, owner, m)
	if err != nil {
		return selection, err
	}
	m, err = application.ResolveIdentity(m, snapshot)
	if err != nil {
		return selection, machine.Wrap(machine.ErrorOwnershipAmbiguous, err, "Reconcile the repository's existing application identity before continuing.", false)
	}
	if m.ApplicationID == "" {
		if command != "init" && command != "apply" && command != "up" {
			return selection, &machine.Error{Code: machine.ErrorCapabilityMissing, CauseCode: "application_initialization_required", Message: "Application identity has not been initialized.", Next: "Run baha app setup init once; the authored manifest will remain unchanged."}
		}
		if err := preflightRepositoryWorkload(resolvedApplication{Manifest: m, RepositoryRoot: selection.RepositoryRoot, FromRepository: true}); err != nil {
			return selection, err
		}
		stateRoot, err := deployment.TargetStateRoot(target.Name)
		if err != nil {
			return selection, err
		}
		if _, err := (capability.RegistryStore{Path: filepath.Join(stateRoot, "provider-registry.json")}).Load(); err != nil {
			return selection, err
		}
		if _, authenticated := operatorauth.PrincipalFromContext(ctx); !authenticated {
			_, local, err := localRuntimeAuthorityTarget(ctx, target.Name, m.Environment)
			if err != nil {
				return selection, err
			}
			if local {
				m, err = authorizeLocalRepositoryAdoption(ctx, target, m, selection.ManifestPath)
				if err != nil {
					return selection, err
				}
			}
		}
		if m.ApplicationID == "" {
			if err := authorizeMCPOperation(ctx, "app.adopt", target.Name, m.Environment, "", selection.ManifestPath); err != nil {
				return selection, err
			}
		}
		m, err = owner.InitializeIdentity(m, snapshot)
		if err != nil {
			return selection, err
		}
	}
	selection.Manifest = m
	return selection, nil
}

func repositoryIdentityClaims(target deployment.ResolvedTarget, root string, owner application.Store, m application.Manifest) (application.IdentitySnapshot, error) {
	snapshot := application.IdentitySnapshot{}
	items, err := owner.List()
	if err != nil {
		return snapshot, err
	}
	for _, item := range items {
		if item.Name == m.Name {
			snapshot.PreviouslyRegistered = true
			snapshot.ApplicationIDs = append(snapshot.ApplicationIDs, item.ApplicationID)
		}
	}
	cfg, err := deployment.LoadConfig()
	if err != nil {
		return snapshot, err
	}
	targets := map[string]bool{target.Name: true}
	for name := range cfg.Targets {
		targets[name] = true
	}
	for name := range targets {
		records, err := deployment.ListDeployments(name)
		if err != nil {
			return snapshot, err
		}
		for _, record := range records {
			if record.Source.Repository != "" && filepath.Clean(record.Source.Repository) == filepath.Clean(root) {
				snapshot.PreviouslyRegistered = true
				snapshot.ApplicationIDs = append(snapshot.ApplicationIDs, record.Identity.ApplicationID)
			}
		}
	}
	return snapshot, nil
}
