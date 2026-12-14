package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/identity"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/machinehttp"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

func TestHTTPAdvertisedReadOperationsReachInputValidation(t *testing.T) {
	executor := &bahaMachineExecutor{}
	for _, id := range executor.SupportedOperationIDs() {
		t.Run(id, func(t *testing.T) {
			_, err := executor.Execute(context.Background(), machine.Operation{ID: id}, machine.OperationContext{}, json.RawMessage(`{"SECRET-CREDENTIAL":"must-not-echo"}`), nil)
			if err == nil {
				t.Fatal("unexpected input accepted")
			}
			typed, ok := err.(*machine.Error)
			if !ok || typed.Code != machine.ErrorValidationFailed {
				t.Fatalf("advertised HTTP operation did not reach input validation: %v", err)
			}
			if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "must-not-echo") {
				t.Fatal("input credential echoed")
			}
		})
	}
}

func TestHTTPExplicitRepositoryAttachmentUsesAuthorizedApplicationIdentity(t *testing.T) {
	target := configureIsolatedTestTarget(t)
	intent := application.New("shared-attachment", "dev", false, false, false)
	id, err := deployment.NewDeploymentIdentity(target.Name, intent.ApplicationID, intent.Name, intent.Environment)
	if err != nil {
		t.Fatal(err)
	}
	record := deployment.DeploymentRecord{
		Identity: id,
		Source:   deployment.DeploymentSource{Kind: "repository", Repository: t.TempDir()},
		Applied:  deployment.AppliedDeployment{RuntimeProvider: "docker", LastAppliedRef: "first-revision"},
	}
	if err := deployment.SaveDeploymentRecord(record); err != nil {
		t.Fatal(err)
	}
	executor, err := newInstallationMachineExecutor(withTargetOverride(t.Context(), target.Name), application.Store{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := machinehttp.New(executor, "")
	if err != nil {
		t.Fatal(err)
	}
	scope := machine.OperationContext{Application: id.ApplicationID, Environment: id.Environment, Target: target.Name}
	input := repositoryAttachment{
		ApplicationID: id.ApplicationID, Application: id.Application, Environment: id.Environment,
	}
	principalA := operatorauth.TestPrincipal("", "workstation-a")
	principalB := operatorauth.TestPrincipal("", "workstation-b")
	request := func(method, path string, body []byte, principal *identity.Principal) *http.Request {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.TLS = &tls.ConnectionState{}
		if principal != nil {
			ctx := identity.WithPrincipal(r.Context(), principal)
			r = r.WithContext(operatorauth.WithVerifiedTestOperatorPrincipal(ctx, principal))
		}
		return r
	}
	attach := func(key string, selected machine.OperationContext, selector repositoryAttachment, principal *identity.Principal) *httptest.ResponseRecorder {
		t.Helper()
		payload, err := json.Marshal(selector)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(machinehttp.ExecuteRequest{OperationID: "app.attach.inspect", Context: selected, Input: payload})
		if err != nil {
			t.Fatal(err)
		}
		r := request(http.MethodPost, machine.MachineHTTPBindings()["execute"].Href, body, principal)
		r.Header.Set("Idempotency-Key", key)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		return response
	}
	readExecution := func(response *httptest.ResponseRecorder, principal *identity.Principal) machine.Execution {
		t.Helper()
		if response.Code != http.StatusAccepted || response.Header().Get("Location") == "" {
			t.Fatalf("attachment request not admitted: %d %s", response.Code, response.Body)
		}
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, request(http.MethodGet, response.Header().Get("Location"), nil, principal))
		var execution machine.Execution
		if result.Code != http.StatusOK || json.Unmarshal(result.Body.Bytes(), &execution) != nil {
			t.Fatalf("attachment receipt unavailable: %d %s", result.Code, result.Body)
		}
		return execution
	}
	assertAttachment := func(key, revision string, principal *identity.Principal) {
		t.Helper()
		execution := readExecution(attach(key, scope, input, principal), principal)
		var attached repositoryAttachmentResult
		if execution.State != machine.ExecutionSucceeded || json.Unmarshal(execution.Result, &attached) != nil ||
			attached.ApplicationID != id.ApplicationID || attached.Revision != revision ||
			attached.Application != id.Application || attached.Environment != id.Environment {
			t.Fatalf("attachment differs from the canonical current revision: %+v, error: %+v", attached, execution.Error)
		}
	}
	assertAttachment("first-revision", "first-revision", principalA)
	record.References = deployment.ReferenceDimensions{
		deployment.ReferenceApplied: {Kind: deployment.ReferenceApplied, Release: "second-revision", At: time.Now().UTC()},
	}
	if err := deployment.SaveDeploymentRecord(record); err != nil {
		t.Fatal(err)
	}
	assertAttachment("updated-revision-a", "second-revision", principalA)
	assertAttachment("updated-revision-b", "second-revision", principalB)

	wrong := scope
	wrong.Application = "name-instead-of-the-authorized-id"
	denied := readExecution(attach("application-mismatch", wrong, input, principalB), principalB)
	if denied.State != machine.ExecutionFailed || denied.Error == nil || denied.Error.Code != machine.ErrorPolicyDenied {
		t.Fatalf("mismatched application scope accepted: %+v", denied)
	}
	wrong = scope
	wrong.Target = "local"
	denied = readExecution(attach("target-mismatch", wrong, input, principalB), principalB)
	if denied.State != machine.ExecutionFailed || denied.Error == nil || denied.Error.Code != machine.ErrorPolicyDenied {
		t.Fatalf("foreign Target scope accepted: %+v", denied)
	}
	stale := input
	stale.ApplicationID = application.New(intent.Name, intent.Environment, false, false, false).ApplicationID
	wrong = scope
	wrong.Application = stale.ApplicationID
	denied = readExecution(attach("stale-application", wrong, stale, principalB), principalB)
	if denied.State != machine.ExecutionFailed || len(denied.Result) != 0 {
		t.Fatalf("attachment fell back to the name after an unknown application ID: %+v", denied)
	}
	if response := attach("anonymous", scope, input, nil); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated attachment returned %d", response.Code)
	}
	deployments, err := deployment.ListDeployments(target.Name)
	if err != nil || len(deployments) != 1 || deployments[0].Identity != id ||
		deployment.ReferenceDimensions(deployments[0].References).AppliedReference() != "second-revision" {
		t.Fatalf("attachment changed the authoritative deployment: %v", err)
	}
}

func TestHTTPInputRejectsUnknownNullTrailingAndOversizedData(t *testing.T) {
	for _, raw := range []string{`{"target":"safe","SECRET-CREDENTIAL":"hidden"}`, "null", `{"target":"safe"}{"target":"foreign"}`, strings.Repeat(" ", (1<<20)+1)} {
		var input machineRuntimeTargetInput
		if err := decodeHTTPInput(json.RawMessage(raw), &input); err == nil {
			t.Fatal("invalid input accepted")
		} else if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "hidden") {
			t.Fatal("secret echoed")
		}
	}
	var input machineRuntimeTargetInput
	if err := decodeHTTPInput(json.RawMessage(`{"target":"safe","environment":"dev"}`), &input); err != nil || input.Target != "safe" || input.Environment != "dev" {
		t.Fatalf("valid input rejected: %+v %v", input, err)
	}
}

func TestHTTPActualCoreExecutorStartsAndAdvertisesCanonicalOperations(t *testing.T) {
	executor := newBahaMachineExecutor(application.Store{Root: t.TempDir()})
	handler, err := machinehttp.New(executor, "")
	if err != nil {
		t.Fatal("actual Core HTTP executor cannot start", err)
	}
	request := httptest.NewRequest(http.MethodGet, "https://core.example/api/v1/machine/discovery", nil)
	request.TLS = &tls.ConnectionState{}
	request = request.WithContext(identity.WithPrincipal(request.Context(), &identity.Principal{Issuer: "https://issuer.example", Subject: "startup-operator"}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	var discovery machine.Discovery
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &discovery) != nil {
		t.Fatal("actual Core discovery failed", response.Code)
	}
	supported := executor.SupportedOperationIDs()
	if len(discovery.Operations) == 0 || len(discovery.Operations) != len(supported) {
		t.Fatal("actual Core HTTP support and discovery differ")
	}
	seen := map[string]bool{}
	for _, operation := range discovery.Operations {
		canonical, exists := machine.OperationByID(operation.ID)
		if !exists || canonical != operation || seen[operation.ID] {
			t.Fatal("actual Core HTTP operation differs from canonical metadata", operation.ID)
		}
		seen[operation.ID] = true
	}
	for _, id := range supported {
		if !seen[id] {
			t.Fatal("supported operation missing from real discovery", id)
		}
	}
}
