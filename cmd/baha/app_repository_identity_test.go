package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func minimalRepositorySelection(t *testing.T) application.RepositoryEnvironmentSelection {
	t.Helper()
	root := t.TempDir()
	authored := "version: 1\napp:\n  name: plain\n  environment: dev\n"
	if err := os.WriteFile(filepath.Join(root, "baseharbor.yaml"), []byte(authored), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte("services:\n  api:\n    image: alpine:3.22\n    command: [sleep, infinity]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	selection, err := application.ResolveRepositoryEnvironment(root, "")
	if err != nil {
		t.Fatal(err)
	}
	return selection
}

func TestMCPAppAdoptExplicitAttachmentAcrossClients(t *testing.T) {
	testIsolatedSelectionContext(t)
	target := configureTestTarget(t)
	firstCheckout, secondCheckout := t.TempDir(), t.TempDir()
	firstClient, secondClient := workspaceMutationClient(t), workspaceMutationClient(t)
	intent := application.New("attachment", "dev", false, false, false)
	id, err := deployment.NewDeploymentIdentity(target.Name, intent.ApplicationID, intent.Name, intent.Environment)
	if err != nil {
		t.Fatal(err)
	}
	arguments := func(root string, attachmentID any) map[string]any {
		return map[string]any{
			"target": target.Name, "repository": root, "attach_application_id": attachmentID,
			"intent": map[string]any{"Version": 1, "Name": intent.Name, "Environment": intent.Environment},
		}
	}
	record := deployment.DeploymentRecord{
		Identity: id,
		Source:   deployment.DeploymentSource{Kind: "repository", Repository: firstCheckout},
		Applied:  deployment.AppliedDeployment{RuntimeProvider: "docker", LastAppliedRef: "first-revision"},
	}
	if err := deployment.SaveDeploymentRecord(record); err != nil {
		t.Fatal(err)
	}

	assertAttachment := func(t *testing.T, client *mcp.ClientSession, root, revision string) {
		t.Helper()
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "baseharbor.app.setup.init", Arguments: arguments(root, id.ApplicationID),
		})
		if err != nil || result.IsError {
			failure, _ := json.Marshal(result)
			t.Fatalf("explicit MCP attachment failed: %s, %v", failure, err)
		}
		encoded, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var attached repositoryAttachmentResult
		if err := json.Unmarshal(encoded, &attached); err != nil {
			t.Fatal(err)
		}
		if attached.ApplicationID != id.ApplicationID || attached.Revision != revision {
			t.Fatalf("attachment selected %+v, want application %s revision %s", attached, id.ApplicationID, revision)
		}
		files, err := os.ReadDir(root)
		if err != nil || len(files) != 0 {
			t.Fatalf("attachment changed the checkout: %v, %v", files, err)
		}
	}
	assertAttachment(t, firstClient, firstCheckout, "first-revision")
	record.References = deployment.ReferenceDimensions{
		deployment.ReferenceApplied: {Kind: deployment.ReferenceApplied, Release: "updated-revision", At: time.Now().UTC()},
	}
	if err := deployment.SaveDeploymentRecord(record); err != nil {
		t.Fatal(err)
	}
	for _, client := range []struct {
		name, root string
		session    *mcp.ClientSession
	}{{"first", firstCheckout, firstClient}, {"second", secondCheckout, secondClient}} {
		t.Run(client.name, func(t *testing.T) {
			t.Parallel()
			assertAttachment(t, client.session, client.root, "updated-revision")
			records, err := deployment.ListDeployments(target.Name)
			if err != nil || len(records) != 1 || records[0].Identity != id ||
				deployment.ReferenceDimensions(records[0].References).AppliedReference() != "updated-revision" {
				t.Fatalf("attachment changed Core identity records: %v, %v", records, err)
			}
		})
	}
	for _, value := range []any{"", nil} {
		root := t.TempDir()
		result, err := secondClient.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "baseharbor.app.setup.init", Arguments: arguments(root, value),
		})
		if err != nil || !result.IsError {
			t.Fatalf("empty attachment selector %v was accepted: %+v, %v", value, result, err)
		}
		files, err := os.ReadDir(root)
		if err != nil || len(files) != 0 {
			t.Fatalf("rejected attachment changed the checkout: %v, %v", files, err)
		}
	}
	withoutTarget := arguments(secondCheckout, id.ApplicationID)
	delete(withoutTarget, "target")
	result, err := secondClient.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "baseharbor.app.setup.init", Arguments: withoutTarget,
	})
	if err != nil || !result.IsError {
		t.Fatalf("attachment implicitly selected a Target: %+v, %v", result, err)
	}
	unauthenticated := workspaceMutationClientUnauthenticated(t)
	result, err = unauthenticated.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "baseharbor.app.setup.init", Arguments: arguments(secondCheckout, id.ApplicationID),
	})
	if err != nil || !result.IsError {
		t.Fatalf("unauthenticated attachment was admitted: %+v, %v", result, err)
	}
	encoded, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var denied struct {
		Error         machine.Error `json:"error"`
		ApplicationID string        `json:"application_id"`
		Revision      string        `json:"revision"`
	}
	if err := json.Unmarshal(encoded, &denied); err != nil {
		t.Fatal(err)
	}
	if denied.Error.Code != machine.ErrorAuthenticationFailed || denied.ApplicationID != "" || denied.Revision != "" {
		t.Fatalf("unexpected unauthenticated attachment response: %s", encoded)
	}
}

func TestMCPAppAdoptAttachmentChecksTheOwningAuthority(t *testing.T) {
	testIsolatedSelectionContext(t)
	target := configureTestTarget(t)
	const otherTarget = "attachment-second-core"
	const ownerTenant = "93913ee2-a171-4906-8ca6-ba98b063a460"
	cfg, err := deployment.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	secondDefinition := cfg.Targets[target.Name]
	secondDefinition.TargetUID = mustNewTargetUIDFixture(t)
	secondDefinition.TenantID = ownerTenant
	cfg.Targets[otherTarget] = secondDefinition
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if err := registerInstallationForTarget(t, otherTarget); err != nil {
		t.Fatal(err)
	}
	const env = "dev"
	if err := deployment.SetOperatorAuthForTargetEnvironment(otherTarget, env, deployment.OperatorAuthEnvironmentConfig{
		Provider: "external-oidc", Issuer: "https://issuer.test", ClientID: "cli-test",
	}); err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	identity, err := deployment.NewDeploymentIdentity(otherTarget, application.MustNewApplicationID(), "attachment", env)
	if err != nil {
		t.Fatal(err)
	}
	record := deployment.DeploymentRecord{
		Identity: identity,
		Source:   deployment.DeploymentSource{Kind: "repository", Repository: t.TempDir()},
		Applied:  deployment.AppliedDeployment{RuntimeProvider: "docker", LastAppliedRef: "authoritative-revision"},
	}
	if err := deployment.SaveDeploymentRecord(record); err != nil {
		t.Fatal(err)
	}
	operator := testOperatorContext(context.Background())
	localTenant := &tenancy.Context{TenantID: ownerTenant, ExternalIdentityID: "test-person", Roles: []string{"editor"}}
	otherTenant := &tenancy.Context{TenantID: "485e2434-863b-4db4-b383-dee2adda36ce", ExternalIdentityID: "test-person", Roles: []string{"editor"}}
	otherIssuer := operatorauth.WithVerifiedTestOperatorPrincipal(context.Background(), operatorauth.TestPrincipal("https://foreign.test", "editor"))
	ownerClaims := operatorauth.WithMembershipProvider(testOperatorContext(context.Background()), &firstRunMembershipProvider{
		memberships: []tenancy.Membership{{TenantID: ownerTenant, Role: "editor"}},
	})
	for _, test := range []struct {
		name string
		ctx  context.Context
		code machine.ErrorCode
	}{
		{"other installation", withCoreAuthority(tenancy.WithContext(operator, localTenant), target), machine.ErrorPolicyDenied},
		{"other tenant", tenancy.WithContext(operator, otherTenant), machine.ErrorPolicyDenied},
		{"other issuer", tenancy.WithContext(otherIssuer, localTenant), machine.ErrorAuthenticationFailed},
		{"other tenant via verified claims", operator, machine.ErrorPolicyDenied},
		{"owner", tenancy.WithContext(operator, localTenant), ""},
		{"owner via verified claims", ownerClaims, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := workspaceMutationClientWithContext(t, test.ctx)
			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
				Name: "baseharbor.app.setup.init",
				Arguments: map[string]any{
					"target": otherTarget, "repository": checkout, "attach_application_id": identity.ApplicationID,
					"intent": map[string]any{"Version": 1, "Name": identity.Application, "Environment": env},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(result.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			var bound struct {
				Error         machine.Error `json:"error"`
				ApplicationID string        `json:"application_id"`
				Revision      string        `json:"revision"`
			}
			if err := json.Unmarshal(raw, &bound); err != nil {
				t.Fatal(err)
			}
			if test.code == "" {
				if result.IsError || bound.ApplicationID != identity.ApplicationID || bound.Revision != "authoritative-revision" {
					t.Fatalf("the owner could not attach: %s", raw)
				}
			} else if !result.IsError || bound.Error.Code != test.code || bound.ApplicationID != "" || bound.Revision != "" {
				t.Fatalf("attachment exposed a foreign deployment: %s", raw)
			}
			if files, err := os.ReadDir(checkout); err != nil || len(files) != 0 {
				t.Fatalf("attachment changed the checkout: %v %v", files, err)
			}
		})
	}
}

func TestExplicitRepositoryAttachmentReadsCurrentCoreRevision(t *testing.T) {
	testIsolatedSelectionContext(t)
	target := configureTestTarget(t)
	ctx := testOperatorContext(context.Background())
	firstCheckout := t.TempDir()
	secondCheckout := t.TempDir()
	m := application.WithWorkloadComponents(application.New("attachment", "dev", false, false, false), "api")
	id, err := deployment.NewDeploymentIdentity(target.Name, m.ApplicationID, m.Name, m.Environment)
	if err != nil {
		t.Fatal(err)
	}
	selector := repositoryAttachment{ApplicationID: id.ApplicationID, Application: m.Name, Environment: m.Environment}
	record := deployment.DeploymentRecord{
		Identity: id,
		Source:   deployment.DeploymentSource{Kind: "repository", Repository: firstCheckout},
		Applied:  deployment.AppliedDeployment{RuntimeProvider: "docker", LastAppliedRef: "first-revision"},
	}
	if err := deployment.SaveDeploymentRecord(record); err != nil {
		t.Fatal(err)
	}
	first, err := attachRepositoryApplication(ctx, firstCheckout, target.Name, selector)
	if err != nil || first.ApplicationID != id.ApplicationID || first.Revision != "first-revision" {
		t.Fatalf("first checkout: %+v, %v", first, err)
	}
	record.References = deployment.ReferenceDimensions{
		deployment.ReferenceApplied: {Release: "submitted-revision"},
	}
	if err := deployment.SaveDeploymentRecord(record); err != nil {
		t.Fatal(err)
	}
	pending, err := attachRepositoryApplication(ctx, secondCheckout, target.Name, selector)
	if err == nil || pending.Revision != "" {
		t.Fatalf("attachment reported a submitted revision as applied: %+v, %v", pending, err)
	}
	record.References = deployment.ReferenceDimensions{
		deployment.ReferenceApplied:  {Kind: deployment.ReferenceApplied, Release: "updated-revision", At: time.Now().UTC()},
		deployment.ReferenceIntended: {Kind: deployment.ReferenceIntended, Release: "next-revision"},
	}
	if err := deployment.SaveDeploymentRecord(record); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{firstCheckout, secondCheckout} {
		t.Run(filepath.Base(root), func(t *testing.T) {
			t.Parallel()
			result, err := attachRepositoryApplication(testOperatorContext(t.Context()), root, target.Name, selector)
			if err != nil || result.ApplicationID != first.ApplicationID || result.Revision != "updated-revision" {
				t.Fatalf("checkout attachment: %+v, %v", result, err)
			}
			files, err := os.ReadDir(root)
			if err != nil || len(files) != 0 {
				t.Fatalf("attachment modified the checkout: %v, %v", files, err)
			}
			records, err := deployment.ListDeployments(target.Name)
			if err != nil || len(records) != 1 || records[0].Identity != id || deployment.ReferenceDimensions(records[0].References).AppliedReference() != "updated-revision" {
				t.Fatalf("attachment changed the Core deployment: %+v, %v", records, err)
			}
		})
	}

	for _, tc := range []struct {
		name        string
		alter       func(*repositoryAttachment)
		wantMessage string
	}{
		{"missing-id", func(a *repositoryAttachment) { a.ApplicationID = "" }, "requires an application ID"},
		{"stale-id", func(a *repositoryAttachment) { a.ApplicationID = application.MustNewApplicationID() }, "no canonical application"},
		{"foreign-environment", func(a *repositoryAttachment) { a.Environment = "prod" }, "no canonical application"},
		{"foreign-name", func(a *repositoryAttachment) { a.Application = "foreign" }, "no canonical application"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := selector
			tc.alter(&request)
			_, err := attachRepositoryApplication(ctx, secondCheckout, target.Name, request)
			if err == nil || !strings.Contains(err.Error(), tc.wantMessage) {
				t.Fatalf("expected %q, got %v", tc.wantMessage, err)
			}
		})
	}
	t.Run("unauthenticated", func(t *testing.T) {
		result, err := attachRepositoryApplication(context.Background(), secondCheckout, target.Name, selector)
		if err == nil || machine.Classify(err).Code != machine.ErrorAuthenticationFailed || result.ApplicationID != "" || result.Revision != "" {
			t.Fatalf("unauthenticated attachment returned %+v, %v", result, err)
		}
	})
	t.Run("foreign-target", func(t *testing.T) {
		const foreignTarget = "attachment-other-core"
		config, err := deployment.LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		foreign := config.Targets[target.Name]
		foreign.TargetUID = mustNewTargetUIDFixture(t)
		config.Targets[foreignTarget] = foreign
		if err := config.Save(); err != nil {
			t.Fatal(err)
		}
		if err := registerInstallationForTarget(t, foreignTarget); err != nil {
			t.Fatal(err)
		}
		result, err := attachRepositoryApplication(ctx, secondCheckout, foreignTarget, selector)
		if err == nil || !strings.Contains(err.Error(), "no canonical application") || result.ApplicationID != "" {
			t.Fatalf("foreign Target returned %+v, %v", result, err)
		}
	})
}

func TestExplicitRepositoryAttachmentRejectsAmbiguousCoreRegistry(t *testing.T) {
	testIsolatedSelectionContext(t)
	target, _ := seedPoisonedTwinRegistry(t)
	records, problems, err := deployment.ListDeploymentsForDisplay(target.Name)
	if err != nil || len(problems) != 0 || len(records) != 2 {
		t.Fatalf("read fixture twin deployments: %v, %v, %v", records, problems, err)
	}
	root := t.TempDir()
	identity := records[0].Identity
	selector := repositoryAttachment{ApplicationID: identity.ApplicationID, Application: identity.Application, Environment: identity.Environment}
	result, err := attachRepositoryApplication(testOperatorContext(t.Context()), root, target.Name, selector)
	if !errors.Is(err, deployment.ErrRegistryConflict) || result.ApplicationID != "" || result.Revision != "" {
		t.Fatalf("ambiguous attachment returned %+v, %v", result, err)
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 0 {
		t.Fatalf("attachment modified the checkout: %v, %v", files, err)
	}
}

func TestMinimalRepositoryIdentityInitializationAndReadSurfaces(t *testing.T) {
	target := configureTestTarget(t)
	selection := minimalRepositorySelection(t)
	authored, _ := os.ReadFile(selection.ManifestPath)
	for _, command := range []string{"plan", "status", "doctor", "stop", "destroy"} {
		_, err := resolveRepositoryLifecycleIntent(testOperatorContext(context.Background()), target, selection, command)
		var failure *machine.Error
		if !errors.As(err, &failure) || failure.CauseCode != "application_initialization_required" {
			t.Fatalf("%s: %v", command, err)
		}
	}
	if _, err := os.Stat(filepath.Join(selection.RepositoryRoot, ".baseharbor")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only surface initialized identity: %v", err)
	}
	initialized, err := resolveRepositoryLifecycleIntent(testOperatorContext(context.Background()), target, selection, "init")
	if err != nil {
		t.Fatal(err)
	}
	if initialized.Manifest.ApplicationID == "" || initialized.Manifest.Services.SQL || !application.HasExplicitWorkload(initialized.Manifest) {
		t.Fatalf("incorrect minimal realization: %+v", initialized.Manifest)
	}
	for _, command := range []string{"init", "apply", "up", "plan", "status", "doctor", "stop", "destroy"} {
		next, err := resolveRepositoryLifecycleIntent(testOperatorContext(context.Background()), target, selection, command)
		if err != nil || next.Manifest.ApplicationID != initialized.Manifest.ApplicationID {
			t.Fatalf("%s identity drift: %v", command, err)
		}
	}
	after, _ := os.ReadFile(selection.ManifestPath)
	if string(after) != string(authored) {
		t.Fatal("authored intent rewritten")
	}
}

func TestMinimalRepositoryMissingSourceDoesNotInitialize(t *testing.T) {
	target := configureTestTarget(t)
	selection := minimalRepositorySelection(t)
	if err := os.Remove(filepath.Join(selection.RepositoryRoot, "compose.yaml")); err != nil {
		t.Fatal(err)
	}
	_, err := resolveRepositoryLifecycleIntent(testOperatorContext(context.Background()), target, selection, "apply")
	var failure *machine.Error
	if !errors.As(err, &failure) || failure.CauseCode != "workload_missing" {
		t.Fatalf("missing actionable workload error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(selection.RepositoryRoot, ".baseharbor")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing source allocated state: %v", err)
	}
}

func TestMinimalInitializationRejectsCorruptTargetBeforeAllocating(t *testing.T) {
	target := configureTestTarget(t)
	selection := minimalRepositorySelection(t)
	stateRoot, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateRoot, "provider-registry.json"), []byte("{corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveRepositoryLifecycleIntent(testOperatorContext(context.Background()), target, selection, "apply"); err == nil {
		t.Fatal("corrupt Target accepted for identity mutation")
	}
	if _, err := os.Stat(filepath.Join(selection.RepositoryRoot, ".baseharbor")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupt Target allocated identity: %v", err)
	}
}

func TestProviderPreflightRevalidatesUploadedSourceWithCoreOwnedIdentity(t *testing.T) {
	target := configureTestTarget(t)
	selection := minimalRepositorySelection(t)
	// This resembles an immutable workstation upload: authored YAML has no
	// machine-owned ID and no local Core identity store in its source root.
	if selection.Manifest.ApplicationID != "" {
		t.Fatal("authored fixture unexpectedly claims an application identity")
	}
	owned := application.WithWorkloadComponents(application.New("plain", "dev", false, false, false), "api")
	resolved := resolvedApplication{
		Target:   target,
		Manifest: owned,
		DeploymentIdentity: deployment.DeploymentIdentity{
			Target: target.Name, ApplicationID: owned.ApplicationID,
			Application: owned.Name, Environment: owned.Environment,
		},
	}
	bound, err := bindAuthoritativeProviderRevalidationIdentity(resolved, selection)
	if err != nil || bound.Manifest.ApplicationID != owned.ApplicationID {
		t.Fatalf("Core-owned source identity was not preserved: %+v, %v", bound.Manifest, err)
	}
	validated, err := resolveRepositoryLifecycleIntent(testOperatorContext(context.Background()), target, bound, "plan")
	if err != nil || validated.Manifest.ApplicationID != owned.ApplicationID {
		t.Fatalf("read-only Core source preflight lost the identity: %+v, %v", validated.Manifest, err)
	}
	if _, err := os.Stat(filepath.Join(selection.RepositoryRoot, ".baseharbor")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only source validation created local identity state: %v", err)
	}
	for name, mutate := range map[string]func(*application.RepositoryEnvironmentSelection){
		"foreign-application": func(s *application.RepositoryEnvironmentSelection) { s.Manifest.Name = "foreign" },
		"foreign-environment": func(s *application.RepositoryEnvironmentSelection) { s.Manifest.Environment = "prod" },
		"foreign-identity": func(s *application.RepositoryEnvironmentSelection) {
			s.Manifest.ApplicationID = application.MustNewApplicationID()
		},
	} {
		t.Run(name, func(t *testing.T) {
			foreign := selection
			mutate(&foreign)
			if _, err := bindAuthoritativeProviderRevalidationIdentity(resolved, foreign); err == nil {
				t.Fatal("provider source revalidation admitted foreign ownership")
			}
		})
	}
}

func TestVerifiedHTTPSourceProviderPreflightUsesSameCoreIdentityProjection(t *testing.T) {
	target := configureTestTarget(t)
	selection := minimalRepositorySelection(t)
	m := application.WithWorkloadComponents(application.New("plain", "dev", false, false, false), "api")
	root, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	resolved := resolvedApplication{}
	resolved.Target = target
	resolved.TargetStateRoot = root
	resolved.Manifest = m
	resolved.DeploymentIdentity = deployment.DeploymentIdentity{
		Target:        target.Name,
		ApplicationID: m.ApplicationID,
		Application:   m.Name,
		Environment:   m.Environment,
	}
	prepared, err := prepareVerifiedHTTPSource(testOperatorContext(context.Background()), resolved, selection)
	if err != nil {
		t.Fatalf("Core rejected its own verified uploaded source: %v", err)
	}
	if prepared.Manifest.ApplicationID != m.ApplicationID || !prepared.FromRepository || !prepared.SourceAvailable {
		t.Fatalf("prepared source lost the authorized Core identity: %+v", prepared)
	}
	if err := revalidateApplicationProviderIntent(testOperatorContext(context.Background()), prepared); err != nil {
		t.Fatalf("identical uploaded source was rejected as stale provider consent: %v", err)
	}
	if _, err := os.Stat(filepath.Join(selection.RepositoryRoot, ".baseharbor")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source normalization wrote workstation-owned identity state: %v", err)
	}
	foreign := selection
	foreign.Manifest.Name = "foreign"
	if _, err := prepareVerifiedHTTPSource(testOperatorContext(context.Background()), resolved, foreign); err == nil {
		t.Fatal("foreign source was accepted as the registered Core application")
	}
}
