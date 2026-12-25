package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mcpdev80/baseharbor/internal/application"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
)

func TestMCPGenericClientRealApplicationLifecycle(t *testing.T) {
	if os.Getenv("BASEHARBOR_MCP_LIFECYCLE_ACCEPTANCE") != "true" {
		t.Skip("MCP lifecycle acceptance is opt-in")
	}
	// The full journey — cold trust-plane bootstrap, plan/up/update/repair,
	// backup/restore/down and teardown — measured 370.76s end to end on a clean
	// rootless Podman host. The previous 5-minute budget cut the journey off
	// around app.repair, before the lifecycle could finish. Nine minutes leaves
	// headroom over the measured run while staying inside the workflow's existing
	// 10-minute `go test` default, so no CI workflow change is required.
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	if _, err := testruntime.Resolve(ctx); err != nil {
		t.Skipf("runtime unavailable: %v", err)
	}
	ensureRuntimeIntegrationTrustPlane(t, ctx)
	isolateRuntimeForTest(t, "mcp-generic-lifecycle")
	configureRuntimeIntegrationTestOperatorAuth(t)

	root := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}

	manifest := application.Manifest{
		Version:       application.CurrentVersion,
		ApplicationID: application.MustNewApplicationID(),
		Name:          "mcp-lifecycle",
		Environment:   "dev",
		Services:      application.Services{SQL: true},
		Workload:      application.WorkloadConfig{Components: []string{"api"}},
	}
	if err := manifest.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := writeInitializedAuthoredManifest(t, application.RepositoryManifestName, manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("compose.yaml", []byte("services:\n  api:\n    image: alpine:3.22\n    command: [\"sleep\", \"3600\"]\n    healthcheck:\n      test: [\"CMD-SHELL\", \"echo ok\"]\n      interval: 1s\n      timeout: 1s\n      retries: 10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(".gitignore", []byte(".baseharbor/\n*.bhbackup\nbackup-password\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	remote := filepath.Join(t.TempDir(), "remote.git")
	mustGitUpdateTest(t, "", "init", "--bare", remote)
	mustGitUpdateTest(t, root, "init", "-b", "main")
	configureGitUpdateTestIdentity(t, root)
	mustGitUpdateTest(t, root, "add", application.RepositoryManifestName, "compose.yaml", ".gitignore")
	mustGitUpdateTest(t, root, "commit", "-m", "initial")
	mustGitUpdateTest(t, root, "remote", "add", "origin", remote)
	mustGitUpdateTest(t, root, "push", "-u", "origin", "main")

	server := newMCPServer(application.DefaultStore())
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(testOperatorContext(ctx), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "generic-coding-agent", Version: "v1"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	defer clientSession.Close()

	callMCPAcceptanceTool(t, ctx, clientSession, "baseharbor.app.setup.inspect", map[string]any{"path": root})
	planResult := callMCPAcceptanceTool(t, ctx, clientSession, "baseharbor.app.plan", map[string]any{})

	// Retry loop for baseharbor.app.up: tolerate validation_failed and provider_change_consent
	var upResult *mcp.CallToolResult
	var upErr error
	consent := mcpAcceptanceProviderChangeConsent(t, planResult)

	args := map[string]any{
		"provider_change_consent": consent,
	}

	for attempt := 0; attempt < 4; attempt++ {
		result, err := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: "baseharbor.app.up", Arguments: args})
		if err != nil {
			upErr = fmt.Errorf("baseharbor.app.up transport call failed: %v", err)
			break
		}

		if !result.IsError {
			upResult = result
			break
		}

		body := formatMCPAcceptanceContent(result)

		// Check if this is a provider acknowledgement challenge - keep the
		// plan-bound provider_change_consent and retry.
		if mcpAcceptanceConsentChallenge(body) {
			continue
		}

		// Check if this is a validation_failed issue - extract candidate digest
		// and update both provider_change_consent (the explicit error
		// details.plan_id of the same plan-shaped challenge, when present) and
		// confirm_candidate (--confirm-candidate regex).
		if strings.Contains(body, "validation_failed") {
			re := regexp.MustCompile(`--confirm-candidate\s+([0-9a-f]{64})`)
			matches := re.FindStringSubmatch(body)
			if len(matches) == 2 {
				args["confirm_candidate"] = matches[1]
			}
			// Refresh consent only from the explicit error.details.plan_id. The
			// apply challenge carries the ProviderImpactPlan there; never accept an
			// arbitrary nested plan_id, whose selection would be nondeterministic.
			var payload struct {
				Error struct {
					Details struct {
						PlanID string `json:"plan_id"`
					} `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(body), &payload); err == nil && payload.Error.Details.PlanID != "" {
				args["provider_change_consent"] = map[string]any{
					"plan_id": payload.Error.Details.PlanID, "first": true, "second": true, "delete_data": false,
				}
			}
			continue
		}

		// Any other error is fatal
		upErr = fmt.Errorf("baseharbor.app.up returned machine error: %s", body)
		break
	}

	if upErr != nil {
		t.Fatal(upErr)
	}
	if upResult == nil {
		t.Fatal("baseharbor.app.up did not complete within retry limit")
	}
	callMCPAcceptanceTool(t, ctx, clientSession, "baseharbor.app.status", map[string]any{})
	callMCPAcceptanceTool(t, ctx, clientSession, "baseharbor.app.doctor", map[string]any{})
	callMCPAcceptanceTool(t, ctx, clientSession, "baseharbor.app.observe", map[string]any{})

	upstream := filepath.Join(t.TempDir(), "upstream")
	mustGitUpdateTest(t, "", "clone", "--branch", "main", remote, upstream)
	configureGitUpdateTestIdentity(t, upstream)
	if err := os.WriteFile(filepath.Join(upstream, "README.md"), []byte("updated through MCP acceptance\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGitUpdateTest(t, upstream, "add", "README.md")
	mustGitUpdateTest(t, upstream, "commit", "-m", "upstream update")
	mustGitUpdateTest(t, upstream, "push", "origin", "main")
	callMCPAcceptanceToolWithCandidateRetry(t, ctx, clientSession, "baseharbor.app.update", map[string]any{"no_backup": true})

	resolved, err := resolveApplication(ctx, application.DefaultStore(), nil, "MCP lifecycle acceptance drift")
	if err != nil {
		t.Fatal(err)
	}
	files, err := application.ExistingRuntimeFiles(resolved.Store, resolved.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := detectRuntimeForApplication(ctx, resolved, bhruntime.CapabilityWorkloadLifecycle)
	if err != nil {
		t.Fatal(err)
	}
	stopped, err := stopRepositoryWorkload(ctx, runtime, resolved, files)
	if err != nil {
		t.Fatal(err)
	}
	if !stopped {
		t.Fatal("expected repository workload to be stopped to create repairable drift")
	}
	callMCPAcceptanceToolWithCandidateRetry(t, ctx, clientSession, "baseharbor.app.repair", map[string]any{})
	callMCPAcceptanceTool(t, ctx, clientSession, "baseharbor.app.doctor", map[string]any{})

	passwordPath := filepath.Join(root, "backup-password")
	if err := os.WriteFile(passwordPath, []byte("correct horse battery staple\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(root, "mcp-lifecycle.bhbackup")
	callMCPAcceptanceTool(t, ctx, clientSession, "baseharbor.app.data.backup", map[string]any{
		"password_file": passwordPath,
		"output_path":   backupPath,
	})
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("MCP backup archive missing: %v", err)
	}

	// Every scope-authority mutation below can meet the fresh-host provider
	// acknowledgement challenge (approval_required with impact-confirmation-
	// required or data-deletion-consent-required). Each retry binds the exact
	// current plan through the error's details.scope; no separate plan read is
	// needed and no gate is skipped: the server still enforces the two-stage
	// plan-bound acknowledgement plus the separate data-deletion consent.
	callMCPAcceptanceToolWithConsentRetry(t, ctx, clientSession, "baseharbor.app.setup.destroy", map[string]any{"approval": true})
	callMCPAcceptanceToolWithConsentRetry(t, ctx, clientSession, "baseharbor.app.data.restore", map[string]any{
		"backup_path":   backupPath,
		"password_file": passwordPath,
	})
	callMCPAcceptanceToolWithConsentRetry(t, ctx, clientSession, "baseharbor.app.down", map[string]any{})
	callMCPAcceptanceTool(t, ctx, clientSession, "baseharbor.app.status", map[string]any{})
	callMCPAcceptanceTool(t, ctx, clientSession, "baseharbor.app.doctor", map[string]any{})
	callMCPAcceptanceToolWithConsentRetry(t, ctx, clientSession, "baseharbor.app.setup.destroy", map[string]any{"approval": true})
}

func mcpAcceptanceProviderChangeConsent(t *testing.T, planResult *mcp.CallToolResult) map[string]any {
	t.Helper()
	// The machine contract requires a plan-bound consent: the current impact
	// plan id plus both acknowledgement stages (application.ProviderChangeConsent
	// json schema). Read exactly provider_plan.impact.plan_id — the same
	// identity the apply authorization validates against. Never walk arbitrary
	// maps: Go map iteration order is random, so a walk would nondeterministically
	// bind a stale or foreign plan id and fail with stale-impact-consent.
	raw := formatMCPAcceptanceContent(planResult)
	var payload struct {
		ProviderPlan struct {
			Impact struct {
				PlanID string `json:"plan_id"`
			} `json:"impact"`
		} `json:"provider_plan"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("plan result is not JSON: %v\n%s", err, raw)
	}
	if payload.ProviderPlan.Impact.PlanID == "" {
		t.Fatalf("plan result lacks provider_plan.impact.plan_id for consent: %s", raw)
	}
	return map[string]any{"plan_id": payload.ProviderPlan.Impact.PlanID, "first": true, "second": true, "delete_data": false}
}

// mcpAcceptanceConsentFromError extracts provider_change_consent from an
// approval_required error's details.scope. The composed scope is the only
// consent authority for destroy/restore/stop: its plan_id binds the whole
// scope and its destructive flag requires the separate delete_data
// acknowledgement. scope.targets[].plan_id and providers.impact.plan_id are
// different identities and never consent here; binding them fails with
// stale-impact-consent.
func mcpAcceptanceConsentFromError(t *testing.T, errorResult *mcp.CallToolResult) map[string]any {
	t.Helper()
	raw := formatMCPAcceptanceContent(errorResult)
	var payload struct {
		Error struct {
			Details struct {
				Scope struct {
					PlanID      string `json:"plan_id"`
					Destructive bool   `json:"destructive"`
				} `json:"scope"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("error result is not JSON: %v\n%s", err, raw)
	}
	scope := payload.Error.Details.Scope
	if scope.PlanID == "" {
		t.Fatalf("error result lacks error.details.scope.plan_id for consent: %s", raw)
	}
	return map[string]any{
		"plan_id":     scope.PlanID,
		"first":       true,
		"second":      true,
		"delete_data": scope.Destructive,
	}
}

// mcpAcceptanceConsentChallenge reports whether a machine error body is the
// provider acknowledgement challenge: approval_required carrying
// impact-confirmation-required or data-deletion-consent-required. Both stages
// and the separate data-deletion consent are deterministic first-provisioning
// states on a fresh host, never product regressions.
func mcpAcceptanceConsentChallenge(body string) bool {
	return strings.Contains(body, "\"approval_required\"") ||
		strings.Contains(body, "impact-confirmation-required") ||
		strings.Contains(body, "data-deletion-consent-required")
}

// callMCPAcceptanceToolWithConsentRetry calls a scope-authority tool and, when
// the response is the provider acknowledgement challenge, retries once with
// the plan-bound provider_change_consent extracted from the error's
// details.scope (plan_id plus delete_data bound to scope.destructive). Every
// other error stays fatal; no gate is weakened or skipped.
func callMCPAcceptanceToolWithConsentRetry(t *testing.T, ctx context.Context, session *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s transport call failed: %v", name, err)
	}
	if !result.IsError {
		return result
	}
	body := formatMCPAcceptanceContent(result)
	if !mcpAcceptanceConsentChallenge(body) {
		t.Fatalf("%s returned machine error: %s", name, body)
	}
	retryArgs := make(map[string]any, len(args)+1)
	for key, value := range args {
		retryArgs[key] = value
	}
	retryArgs["provider_change_consent"] = mcpAcceptanceConsentFromError(t, result)
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: retryArgs})
	if err != nil {
		t.Fatalf("%s retry transport call failed: %v", name, err)
	}
	if result.IsError {
		t.Fatalf("%s retry returned machine error: %s", name, formatMCPAcceptanceContent(result))
	}
	return result
}

func callMCPAcceptanceTool(t *testing.T, ctx context.Context, session *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s transport call failed: %v", name, err)
	}
	if result.IsError {
		t.Fatalf("%s returned machine error: %s", name, formatMCPAcceptanceContent(result))
	}
	return result
}

// callMCPAcceptanceToolWithCandidateRetry calls the tool, and if it returns
// validation_failed with a --confirm-candidate digest, retries with that
// confirm_candidate argument. This covers operations that require operator
// consent for candidate submissions (app.update, app.repair).
func callMCPAcceptanceToolWithCandidateRetry(t *testing.T, ctx context.Context, session *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s transport call failed: %v", name, err)
	}
	if !result.IsError {
		return result
	}
	body := formatMCPAcceptanceContent(result)
	if strings.Contains(body, "validation_failed") && strings.Contains(body, "--confirm-candidate") {
		re := regexp.MustCompile(`--confirm-candidate\s+([0-9a-f]{64})`)
		matches := re.FindStringSubmatch(body)
		if len(matches) == 2 {
			retryArgs := make(map[string]any, len(args)+1)
			for k, v := range args {
				retryArgs[k] = v
			}
			retryArgs["confirm_candidate"] = matches[1]
			result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: retryArgs})
			if err != nil {
				t.Fatalf("%s retry transport call failed: %v", name, err)
			}
			if result.IsError {
				t.Fatalf("%s retry returned machine error: %s", name, formatMCPAcceptanceContent(result))
			}
			return result
		}
	}
	t.Fatalf("%s returned machine error: %s", name, body)
	return nil
}

func formatMCPAcceptanceContent(result *mcp.CallToolResult) string {
	if result == nil {
		return "<nil>"
	}
	var parts []string
	for _, content := range result.Content {
		switch value := content.(type) {
		case *mcp.TextContent:
			parts = append(parts, value.Text)
		default:
			parts = append(parts, fmt.Sprintf("%v", content))
		}
	}
	return strings.Join(parts, "\n")
}
