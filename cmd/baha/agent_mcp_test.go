package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/orgconfig"
)

func TestAgentDescribeJSON(t *testing.T) {
	var out bytes.Buffer
	if err := runWithIOAsTestOperator(context.Background(), []string{"system", "agent", "describe", "-o", "json"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var got agentDescription
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ContractVersion != machine.ContractVersion {
		t.Fatalf("contract version = %q", got.ContractVersion)
	}
	if got.MCP.ProtocolVersion != "2026-07-28" || got.MCP.Transport != "stdio" || got.MCP.Remote {
		t.Fatalf("unexpected MCP discovery: %#v", got.MCP)
	}
	if len(got.Operations) != len(machine.Operations()) {
		t.Fatalf("operations = %d, want %d", len(got.Operations), len(machine.Operations()))
	}
	if len(got.MCP.Tools) != len(machine.MCPTools()) {
		t.Fatalf("MCP tools = %d, want %d", len(got.MCP.Tools), len(machine.MCPTools()))
	}
	destroy, ok := machine.OperationByID("destroy")
	if !ok || destroy.Safety != machine.SafetyDestructive || !destroy.ConfirmationRequired {
		t.Fatalf("destroy safety metadata = %#v", destroy)
	}
	for _, operation := range got.Operations {
		// Human-only authorization seams (secret.reveal, 0428-057) and host-
		// only execution categories (app.exec, 0428-063; #787) carry no MCP
		// tool by design and say so in the operation description.
		if operation.MCPTool == "" && !strings.Contains(operation.Description, "MCP tool boundary by design") {
			t.Fatalf("operation missing MCP tool: %#v", operation)
		}
	}
}

func TestMCPGenericClientDiscoversCompleteSemanticSurfaceAndExercisesReadOnlyTools(t *testing.T) {
	// Contract fixtures have no engine; never inspect a runner's daemon.
	t.Setenv("PATH", t.TempDir())
	target := configureTestTarget(t)
	root := t.TempDir()
	manifest := application.Manifest{
		Version:       application.CurrentVersion,
		ApplicationID: application.MustNewApplicationID(),
		Name:          "mcp-demo",
		Environment:   "dev",
		Workload:      application.WorkloadConfig{Components: []string{"api"}},
	}
	if err := manifest.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := writeInitializedAuthoredManifest(t, filepath.Join(root, application.RepositoryManifestName), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte("services:\n  api:\n    image: alpine:3.22\n    command: [\"sleep\", \"3600\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const secretMarker = "BASEHARBOR_MCP_SECRET_DO_NOT_LEAK_7a01"
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("DATABASE_PASSWORD="+secretMarker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	store := testDeploymentStore(t, target, manifest)
	if _, err := store.Create(manifest); err != nil {
		t.Fatal(err)
	}
	registerTestDeployment(t, target, manifest, root, filepath.Join(root, application.RepositoryManifestName))
	server := newMCPServer(store)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(testOperatorContext(context.Background()), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "baseharbor-test-client", Version: "v1"}, nil)
	clientSession, err := client.Connect(context.Background(), clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientSession.Close() })
	unauthenticatedSession := workspaceMutationClientUnauthenticated(t)

	list, err := clientSession.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]machine.Operation{}
	for _, operation := range machine.Operations() {
		if operation.MCPTool != "" {
			want[operation.MCPTool] = operation
		}
	}
	if len(list.Tools) != len(want) {
		t.Fatalf("MCP tool count = %d, want %d", len(list.Tools), len(want))
	}
	for _, tool := range list.Tools {
		operation, exists := want[tool.Name]
		if !exists {
			t.Fatalf("unexpected MCP tool %q", tool.Name)
		}
		if tool.Annotations == nil {
			t.Fatalf("tool %q has no safety annotations", tool.Name)
		}
		if tool.Annotations.ReadOnlyHint != (operation.Safety == machine.SafetyReadOnly) {
			t.Fatalf("tool %q read-only annotation does not match operation %#v", tool.Name, operation)
		}
		if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint != (operation.Safety == machine.SafetyDestructive) {
			t.Fatalf("tool %q destructive annotation does not match operation %#v", tool.Name, operation)
		}
	}
	for _, forbidden := range []string{"exec", "shell", "docker", "compose", "podman"} {
		for _, tool := range list.Tools {
			if strings.Contains(strings.ToLower(tool.Name), forbidden) {
				t.Fatalf("forbidden generic execution primitive exposed: %s", tool.Name)
			}
		}
	}

	// 0428-225 regression: the four optional-Peses lifecycle tools must be on the
	// live MCP surface AND in the machine contract in the same direction. The
	// hosted release static-mcp gate failed with
	// "MCP contract mismatch: missing=[] unexpected=[baseharbor.app.perses.*]"
	// when the surface exposed them but the expected list did not. The contract
	// (internal/machine/contract.go) is the record and is correct, so the surface
	// must carry them: a regression that strips the surface fails here first.
	for _, toolName := range []string{
		"baseharbor.app.perses.status",
		"baseharbor.app.perses.enable",
		"baseharbor.app.perses.disable",
		"baseharbor.app.perses.remove",
	} {
		found := false
		for _, tool := range list.Tools {
			if tool.Name == toolName {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("perses tool %q missing from live MCP surface: it is declared in the machine contract", toolName)
		}
	}

	calls := []struct {
		name string
		args map[string]any
	}{
		{name: "baseharbor.target.current", args: map[string]any{}},
		{name: "baseharbor.app.setup.inspect", args: map[string]any{"path": root}},
		{name: "baseharbor.app.plan", args: map[string]any{"name": manifest.Name}},
		{name: "baseharbor.app.status", args: map[string]any{"name": manifest.Name}},
		{name: "baseharbor.app.doctor", args: map[string]any{"name": manifest.Name}},
		{name: "baseharbor.app.observe", args: map[string]any{"name": manifest.Name}},
		{name: "baseharbor.app.evidence", args: map[string]any{"name": manifest.Name}},
		{name: "baseharbor.app.policy.check", args: map[string]any{"name": manifest.Name}},
		{name: "baseharbor.app.policy.explain", args: map[string]any{"name": manifest.Name}},
	}
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{Name: tc.name, Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError {
				body, _ := json.Marshal(result.Content)
				t.Fatalf("tool returned error: %s", body)
			}
			encoded, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(encoded, []byte(`"contract_version":"v1"`)) {
				t.Fatalf("machine contract version missing from %s: %s", tc.name, encoded)
			}
			if bytes.Contains(encoded, []byte(secretMarker)) {
				t.Fatalf("secret marker leaked from %s", tc.name)
			}
		})
	}

	t.Run("replaced tools and input fields are rejected", func(t *testing.T) {
		oldTool, err := clientSession.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "baseharbor.apply", Arguments: map[string]any{},
		})
		if err == nil && (oldTool == nil || !oldTool.IsError) {
			t.Fatal("retired baseharbor.apply tool accepted a call")
		}
		parent := t.TempDir()
		path := filepath.Join(parent, "obsolete")
		input := map[string]any{"name": "obsolete", "path": path}
		oldInput, err := clientSession.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "baseharbor.app.setup.new", Arguments: input,
		})
		if err == nil && (oldInput == nil || !oldInput.IsError) {
			t.Fatal("retired app setup path field was accepted")
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("obsolete input caused a filesystem change: %v", err)
		}
	})
	t.Run("app new uses semantic greenfield flow for all reference adapters", func(t *testing.T) {
		cases := []struct {
			stack string
			files []string
		}{
			{stack: "go", files: []string{"baseharbor.yaml", "go.mod", "main.go", "compose.yaml"}},
			{stack: "nextjs", files: []string{"baseharbor.yaml", "package.json", "app/page.tsx", "compose.yaml"}},
			{stack: "python", files: []string{"baseharbor.yaml", "pyproject.toml", "app.py", "compose.yaml"}},
			{stack: "quarkus", files: []string{"baseharbor.yaml", "pom.xml", "src/main/java/dev/baseharbor/AppResource.java", "compose.yaml"}},
		}
		for _, tc := range cases {
			t.Run(tc.stack, func(t *testing.T) {
				parent := t.TempDir()
				name := "agent-" + tc.stack
				root := filepath.Join(parent, name)
				result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
					Name: "baseharbor.app.setup.new",
					Arguments: map[string]any{
						"directory":    parent,
						"name":         name,
						"stack":        tc.stack,
						"capabilities": []string{"exposure.http", "database.sql", "cache.key-value", "object-storage.s3", "secrets", "telemetry.otlp"},
						"secrets":      []string{"APP_SECRET"},
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				if result.IsError {
					t.Fatalf("app new returned error: %#v", result.Content)
				}
				for _, name := range tc.files {
					if _, err := os.Stat(filepath.Join(root, name)); err != nil {
						t.Fatalf("generated file %s: %v", name, err)
					}
				}
				encoded, err := json.Marshal(result)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Contains(encoded, []byte(`"contract_version":"v1"`)) {
					t.Fatalf("machine contract version missing from app new: %s", encoded)
				}
				if !bytes.Contains(encoded, []byte(`"satisfied":true`)) {
					t.Fatalf("app new validation is not satisfied: %s", encoded)
				}
			})
		}
	})

	t.Run("managed read fails closed before repository inspection", func(t *testing.T) {
		prodRoot := t.TempDir()
		prodManifest := application.Manifest{
			Version:       application.CurrentVersion,
			ApplicationID: application.MustNewApplicationID(),
			Name:          "managed-read-denied",
			Environment:   "prod",
			Workload:      application.WorkloadConfig{Components: []string{"api"}},
		}
		if err := prodManifest.Validate(); err != nil {
			t.Fatal(err)
		}
		if err := writeInitializedAuthoredManifest(t, filepath.Join(prodRoot, application.RepositoryManifestName), prodManifest, 0o644); err != nil {
			t.Fatal(err)
		}
		result, err := unauthenticatedSession.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "baseharbor.app.setup.inspect",
			Arguments: map[string]any{"path": prodRoot},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Fatalf("managed read without authenticated operator unexpectedly succeeded: %#v", result)
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(encoded, []byte(`"code":"authentication_failed"`)) &&
			!bytes.Contains(structuredToolResultPayload(t, result), []byte(`"code":"authentication_failed"`)) {
			t.Fatalf("managed read authorization error is not typed: %s", encoded)
		}
	})

	t.Run("managed mutation fails closed before filesystem mutation", func(t *testing.T) {
		parent := t.TempDir()
		name := "managed-denied"
		result, err := unauthenticatedSession.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "baseharbor.app.setup.new",
			Arguments: map[string]any{
				"directory":   parent,
				"name":        name,
				"environment": "prod",
				"stack":       "go",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Fatalf("managed mutation without authenticated operator unexpectedly succeeded: %#v", result)
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(encoded, []byte(`"code":"authentication_failed"`)) &&
			!bytes.Contains(structuredToolResultPayload(t, result), []byte(`"code":"authentication_failed"`)) {
			t.Fatalf("managed authorization error is not typed: %s", encoded)
		}
		if _, err := os.Stat(filepath.Join(parent, name)); !os.IsNotExist(err) {
			t.Fatalf("managed mutation touched filesystem before authorization: %v", err)
		}
	})

	t.Run("destroy requires explicit approval", func(t *testing.T) {
		result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "baseharbor.app.setup.destroy",
			Arguments: map[string]any{"name": manifest.Name, "approval": false},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Fatalf("destroy without approval unexpectedly succeeded: %#v", result)
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(encoded, []byte(`"code":"approval_required"`)) &&
			!bytes.Contains(structuredToolResultPayload(t, result), []byte(`"code":"approval_required"`)) {
			t.Fatalf("destroy approval error is not typed: %s", encoded)
		}
	})

	t.Run("backup rejects inline-or-missing secret input before mutation", func(t *testing.T) {
		result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "baseharbor.app.data.backup",
			Arguments: map[string]any{"name": manifest.Name},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Fatalf("backup without password file unexpectedly succeeded: %#v", result)
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(encoded, []byte(`"code":"validation_failed"`)) &&
			!bytes.Contains(structuredToolResultPayload(t, result), []byte(`"code":"validation_failed"`)) {
			t.Fatalf("backup validation error is not typed: %s", encoded)
		}
		if bytes.Contains(encoded, []byte(secretMarker)) {
			t.Fatalf("secret marker leaked from backup validation: %s", encoded)
		}
	})
}

func TestMachineCLIErrorClassification(t *testing.T) {
	err := usageError("bad input", "use a valid input")
	got := machine.Classify(classifyMachineCLIError(err))
	if got.Code != machine.ErrorValidationFailed {
		t.Fatalf("code = %q", got.Code)
	}
	if got.Next != "use a valid input" {
		t.Fatalf("next = %q", got.Next)
	}
}

func TestMachineCLIErrorClassificationExpectedPreconditions(t *testing.T) {
	tests := []struct {
		name string
		err  error
		code machine.ErrorCode
	}{
		{
			name: "repository manifest missing",
			err:  application.ErrRepositoryManifestNotFound,
			code: machine.ErrorSourceMissing,
		},
		{
			name: "organization not configured",
			err:  orgconfig.ErrNotConfigured,
			code: machine.ErrorValidationFailed,
		},
		{
			name: "organization source unsupported",
			err:  orgconfig.ErrUnsupportedSource,
			code: machine.ErrorUnsupported,
		},
		{
			name: "organization source unavailable",
			err:  orgconfig.ErrSourceUnavailable,
			code: machine.ErrorProviderUnavailable,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := machine.Classify(classifyMachineCLIError(tc.err))
			if got == nil || got.Code != tc.code {
				t.Fatalf("classified = %#v, want %q", got, tc.code)
			}
		})
	}
}

func TestMachineClassifyPreservesTypedNotFound(t *testing.T) {
	input := &machine.Error{
		Code:      machine.ErrorNotFound,
		CauseCode: "application_deployment_not_found",
		Message:   "application not found",
		Next:      "inspect applications",
		Cause:     errors.New("missing"),
	}
	got := machine.Classify(classifyMachineCLIError(input))
	if got.Code != machine.ErrorNotFound || got.CauseCode != input.CauseCode || got.Next != input.Next {
		t.Fatalf("typed not-found changed: %#v", got)
	}
}
