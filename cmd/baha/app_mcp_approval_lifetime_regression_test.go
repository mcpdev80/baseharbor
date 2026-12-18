package main

import (
	"encoding/json"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/machine"
)

// TestMCPApprovalLifetimeRegression pins the documented per-invocation
// approval lifetime on the production MCP seam (see
// docs/how-to/machine-operations.md, "Approve mutating operations"). Two
// consecutive baseharbor.app.pull invocations run through the real server
// registration and prove the lifecycle fails closed:
//
//   - Request/Approval: an invocation carrying approval=true passes the
//     approval gate and reaches the shared pull lifecycle;
//   - Validity/Expiry and Enforcement: the approval has no lifetime beyond
//     its own request. The next invocation of the same operation without
//     approval is refused again by the same gate with the typed
//     approval_required error. No approval state survives between
//     invocations, so nothing can expire late, be reused or be replayed.
func TestMCPApprovalLifetimeRegression(t *testing.T) {
	configureTestTarget(t)
	fixture := appPullMCPRepository(t)

	t.Run("approved-invocation-passes-gate", func(t *testing.T) {
		result, callErr := callAppPullMCP(t, fixture.store, mcpCallPull{Approval: true})
		if callErr != nil {
			t.Fatalf("MCP app.pull approval=true transport error: %v", callErr)
		}
		// The clean fixture passes the gate and reaches the shared pull
		// lifecycle; any failure there must not be an approval refusal.
		if result != nil && result.IsError {
			encoded, _ := json.Marshal(result.StructuredContent)
			var payload machineToolError
			if err := json.Unmarshal(encoded, &payload); err == nil && payload.Error != nil {
				if containsApprovalRefusal(payload.Error.Message) {
					t.Fatalf("STOP CRITERION: approval=true must pass the approval gate, but the refusal mentions approval: %s", encoded)
				}
			}
		}
	})

	t.Run("earlier-approval-does-not-authorize-next-invocation", func(t *testing.T) {
		// The earlier approved invocation left no reusable approval behind:
		// this new request without approval must be refused fail-closed by
		// the same approval gate before any execution.
		result, callErr := callAppPullMCP(t, fixture.store, mcpCallPull{Approval: false})
		if callErr != nil {
			t.Fatalf("MCP app.pull approval=false transport error: %v", callErr)
		}
		if result == nil || !result.IsError {
			t.Fatalf("STOP CRITERION: a later invocation without approval must be refused fail-closed even after an approved invocation, got IsError=%v", result != nil && result.IsError)
		}
		encoded, _ := json.Marshal(result.StructuredContent)
		var payload machineToolError
		if err := json.Unmarshal(encoded, &payload); err != nil {
			t.Fatalf("the refusal payload must decode as a machine error: %v\n%s", err, encoded)
		}
		if payload.Error == nil || payload.Error.Code != machine.ErrorApprovalRequired {
			t.Fatalf("STOP CRITERION: the later refusal must carry the typed approval_required code, got: %s", encoded)
		}
		if !containsApprovalRefusal(payload.Error.Message) {
			t.Fatalf("STOP CRITERION: the later refusal must be an approval-gate refusal: %s", encoded)
		}
	})
}
