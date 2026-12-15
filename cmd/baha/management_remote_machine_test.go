package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/machine"
)

func TestPinnedRemoteMachineDiscoveryRejectsForeignBindings(t *testing.T) {
	discovery := machine.MachineDiscovery()
	discovery.HTTP = machine.MachineHTTPBindings()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/machine/discovery" || r.Header.Get("Authorization") != "Bearer operator-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(discovery)
	}))
	defer server.Close()
	connection := &verifiedRemoteCore{
		client: server.Client(), origin: server.URL, token: "operator-token",
		target: "remote", tenant: "tenant-a",
	}
	if _, err := connection.discoverMachineOperations(context.Background()); err != nil {
		t.Fatalf("pinned machine discovery refused: %v", err)
	}
	original := discovery.HTTP["execute"]
	discovery.HTTP["execute"] = machine.HTTPBinding{Href: "https://foreign.example/executions", Method: "POST"}
	if _, err := connection.discoverMachineOperations(context.Background()); err == nil {
		t.Fatal("foreign machine execution endpoint accepted")
	}
	discovery.HTTP["execute"] = original
	discovery.ExecutionVersion = "unsupported"
	if _, err := connection.discoverMachineOperations(context.Background()); err == nil {
		t.Fatal("foreign machine execution contract accepted")
	}
}

func TestRemoteMachineDiscoveryRequiresVerifiedConnection(t *testing.T) {
	var connection verifiedRemoteCore
	if _, err := connection.discoverMachineOperations(context.Background()); err == nil {
		t.Fatal("machine discovery accepted an unverified connection")
	}
}

func TestPinnedRemoteMachineExecutionKeepsAuthorityAndIdempotency(t *testing.T) {
	discovery := machine.MachineDiscovery()
	discovery.HTTP = machine.MachineHTTPBindings()
	var postCount int
	forgedLocation := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer operator-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/machine/discovery":
			_ = json.NewEncoder(w).Encode(discovery)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/machine/executions":
			var request struct {
				OperationID string                   `json:"operation_id"`
				Context     machine.OperationContext `json:"context"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil ||
				r.Header.Get("Idempotency-Key") != "stable-req-one" ||
				request.OperationID != "app.status" || request.Context.Target != "local" ||
				request.Context.Environment != "dev" || request.Context.Application != "demo" {
				http.Error(w, "bad machine request", http.StatusBadRequest)
				return
			}
			postCount++
			location := "/api/v1/machine/executions/execution-one"
			if forgedLocation {
				location = "https://foreign.example/steal"
			}
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(machine.Execution{
				ContractVersion: machine.ExecutionContractVersion,
				ExecutionID:     "execution-one",
				OperationID:     "app.status",
				Context:         request.Context,
				State:           machine.ExecutionPending,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	connection := &verifiedRemoteCore{
		client: server.Client(), origin: server.URL, token: "operator-token",
		target: "dev-docker-1", coreTarget: "local", tenant: "tenant-a",
	}
	selectors := machine.OperationContext{Application: "demo", Environment: "dev", Target: "dev-docker-1"}
	accepted, err := connection.requestMachineExecution(context.Background(), "status", selectors, nil, "stable-req-one")
	if err != nil {
		t.Fatalf("pinned machine operation rejected: %v", err)
	}
	if accepted.Context.Target != "dev-docker-1" {
		t.Fatalf("Core selector leaked into workstation response: %+v", accepted.Context)
	}
	if postCount != 1 {
		t.Fatalf("expected one admitted operation, got %d", postCount)
	}
	selectors.Target = "foreign"
	if _, err := connection.requestMachineExecution(context.Background(), "status", selectors, nil, "stable-req-one"); err == nil {
		t.Fatal("foreign Target submitted a remote machine operation")
	}
	if postCount != 1 {
		t.Fatal("foreign Target reached remote execution endpoint")
	}
	selectors.Target = "dev-docker-1"
	forgedLocation = true
	if _, err := connection.requestMachineExecution(context.Background(), "status", selectors, nil, "stable-req-one"); err == nil {
		t.Fatal("foreign execution Location was trusted")
	}
}

func TestRemoteInstallationDestroyUsesSameRequestTerminalReceipt(t *testing.T) {
	discovery := machine.MachineDiscovery()
	discovery.HTTP = machine.MachineHTTPBindings()
	discovery.Capabilities = append(discovery.Capabilities, "execution.terminal.installation-destroy")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer operator-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/machine/discovery" {
			_ = json.NewEncoder(w).Encode(discovery)
			return
		}
		var request struct {
			OperationID     string                   `json:"operation_id"`
			Context         machine.OperationContext `json:"context"`
			WaitForTerminal bool                     `json:"wait_for_terminal"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/machine/executions" || json.NewDecoder(r.Body).Decode(&request) != nil ||
			request.OperationID != "platform.destroy" || request.Context.Target != "local" || !request.WaitForTerminal ||
			r.Header.Get("Idempotency-Key") != "one-shot-destroy" {
			http.Error(w, "invalid terminal destroy request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Location", "/api/v1/machine/executions/destroy-terminal")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(machine.Execution{
			ContractVersion: machine.ExecutionContractVersion,
			ExecutionID:     "destroy-terminal",
			OperationID:     request.OperationID,
			Context:         request.Context,
			State:           machine.ExecutionSucceeded,
			Result:          json.RawMessage(`{"destroyed":true}`),
		})
	}))
	defer server.Close()
	connection := &verifiedRemoteCore{
		client: server.Client(), origin: server.URL, token: "operator-token",
		target: "dev-docker-1", coreTarget: "local", tenant: "tenant-a",
	}
	execution, err := connection.requestMachineExecutionTerminal(context.Background(), "installation.destroy",
		machine.OperationContext{Environment: "dev", Target: "dev-docker-1"}, json.RawMessage(`{"approval":true}`), "one-shot-destroy")
	if err != nil {
		t.Fatalf("terminal destroy receipt rejected: %v", err)
	}
	if execution.State != machine.ExecutionSucceeded || execution.Context.Target != "dev-docker-1" || string(execution.Result) != `{"destroyed":true}` {
		t.Fatalf("terminal execution receipt = %#v", execution)
	}
}

func TestRemoteInstallationDestroyTransportLossKeepsIdempotencyIdentity(t *testing.T) {
	discovery := machine.MachineDiscovery()
	discovery.HTTP = machine.MachineHTTPBindings()
	discovery.Capabilities = append(discovery.Capabilities, "execution.terminal.installation-destroy")
	posts := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer operator-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/machine/discovery" {
			_ = json.NewEncoder(w).Encode(discovery)
			return
		}
		posts++
		if r.Header.Get("Idempotency-Key") != "drop-once" || posts > 2 {
			t.Errorf("transport replay changed identity or retried without bound: post=%d key=%q", posts, r.Header.Get("Idempotency-Key"))
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("TLS test server cannot simulate a dropped response")
		}
		connection, _, err := hijacker.Hijack()
		if err != nil {
			t.Fatal(err)
		}
		_ = connection.Close()
	}))
	defer server.Close()
	connection := &verifiedRemoteCore{
		client: server.Client(), origin: server.URL, token: "operator-token",
		target: "dev-docker-1", coreTarget: "local", tenant: "tenant-a",
	}
	_, err := connection.requestMachineExecutionTerminal(context.Background(), "installation.destroy",
		machine.OperationContext{Environment: "dev", Target: "dev-docker-1"}, json.RawMessage(`{"approval":true}`), "drop-once")
	if err == nil || posts < 1 || posts > 2 {
		t.Fatalf("transport-loss result err=%v POST count=%d; wanted an ambiguous bounded attempt", err, posts)
	}
}

func TestRemoteMachineExecutionCompletionNeverTreatsAdmissionAsSuccess(t *testing.T) {
	admitted := machine.Execution{
		ContractVersion: machine.ExecutionContractVersion,
		ExecutionID:     "execution-one",
		OperationID:     "apply",
		Context:         machine.OperationContext{Application: "demo", Environment: "dev", Target: "remote"},
		State:           machine.ExecutionPending,
	}
	actual := admitted
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet ||
			r.URL.Path != "/api/v1/machine/executions/execution-one" ||
			r.Header.Get("Authorization") != "Bearer operator-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(actual)
	}))
	defer server.Close()
	connection := &verifiedRemoteCore{
		client: server.Client(), origin: server.URL, token: "operator-token",
		target: "remote", tenant: "tenant-a",
	}
	if _, err := connection.confirmRemoteExecutionSuccess(context.Background(), admitted); err == nil {
		t.Fatal("pending remote execution was reported as successful")
	}
	actual.State = machine.ExecutionSucceeded
	actual.Result = json.RawMessage(`{"ready":true}`)
	result, err := connection.confirmRemoteExecutionSuccess(context.Background(), admitted)
	if err != nil || string(result) != `{"ready":true}` {
		t.Fatalf("remote terminal success not observed: %q, %v", result, err)
	}
	actual.Context.Target = "foreign"
	if _, err := connection.confirmRemoteExecutionSuccess(context.Background(), admitted); err == nil {
		t.Fatal("foreign Target's machine execution was accepted")
	}
	actual = admitted
	actual.State = machine.ExecutionFailed
	actual.Error = machine.NewError(machine.ErrorVerificationFailed, "application is not READY", "", false)
	if _, err := connection.confirmRemoteExecutionSuccess(context.Background(), admitted); err == nil {
		t.Fatal("remote failed execution was reported as successful")
	}
	admitted.ExecutionID = "../forged"
	if _, err := connection.readMachineExecution(context.Background(), admitted); err == nil {
		t.Fatal("unsafe execution ID was accepted as a URL path")
	}
}

func TestRemoteMachineExecutionReadsLargeDestroyPlanDetails(t *testing.T) {
	const detailSize = 2 << 20
	admitted := machine.Execution{
		ContractVersion: machine.ExecutionContractVersion,
		ExecutionID:     "execution-large-plan",
		OperationID:     "destroy",
		Context:         machine.OperationContext{Application: "demo", Environment: "dev", Target: "remote"},
		State:           machine.ExecutionPending,
	}
	actual := admitted
	actual.State = machine.ExecutionFailed
	actual.Error = machine.NewError(machine.ErrorConflict, "provider impact confirmation required", "", false)
	actual.Error.Details = map[string]string{"plan": strings.Repeat("x", detailSize)}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(actual)
	}))
	defer server.Close()
	connection := &verifiedRemoteCore{client: server.Client(), origin: server.URL, target: "remote", tenant: "tenant-a"}

	got, err := connection.readMachineExecution(context.Background(), admitted)
	if err != nil {
		t.Fatalf("large but bounded destroy plan response was rejected: %v", err)
	}
	gotDetails, ok := got.Error.Details.(map[string]any)
	plan, planOK := gotDetails["plan"].(string)
	if !ok || !planOK || len(plan) != detailSize {
		t.Fatalf("large destroy plan details were truncated: %#v", got.Error.Details)
	}
}

func TestRemoteMachineExecutionRejectsResponseOverLimit(t *testing.T) {
	admitted := machine.Execution{
		ContractVersion: machine.ExecutionContractVersion,
		ExecutionID:     "execution-too-large",
		OperationID:     "destroy",
		Context:         machine.OperationContext{Application: "demo", Environment: "dev", Target: "remote"},
		State:           machine.ExecutionPending,
	}
	actual := admitted
	actual.State = machine.ExecutionFailed
	actual.Error = machine.NewError(machine.ErrorConflict, "provider impact confirmation required", "", false)
	actual.Error.Details = strings.Repeat("x", maxRemoteMachineExecutionResponseBytes)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintln(w, `{"padding":"`+actual.Error.Details.(string)+`"}`)
	}))
	defer server.Close()
	connection := &verifiedRemoteCore{client: server.Client(), origin: server.URL, target: "remote", tenant: "tenant-a"}

	if _, err := connection.readMachineExecution(context.Background(), admitted); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized execution response did not fail with an explicit bounded-size error: %v", err)
	}
}
