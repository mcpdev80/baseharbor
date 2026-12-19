package main

import (
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPEnvironmentDestroyRequiresExactPlanAndDeletionConsent(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv("BASEHARBOR_TARGET", "")
	for _, name := range []string{"candidate", "neighbor"} {
		if _, err := deployment.CreateEnvironment("local", name); err != nil {
			t.Fatal(err)
		}
	}
	client := workspaceMutationClient(t)
	call := func(client *mcp.ClientSession, choice, digest string, confirmDeletion bool) *mcp.CallToolResult {
		t.Helper()
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "baseharbor.env.destroy",
			Arguments: map[string]any{
				"target": "local", "environment": "candidate", "data_choice": choice,
				"confirm_plan": digest, "confirm_delete_data": confirmDeletion,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	readPlan := func(choice string) machineEnvironmentDestroyPlan {
		t.Helper()
		result := call(client, choice, "", false)
		if result.IsError {
			t.Fatalf("environment plan failed: %+v", result)
		}
		var plan machineEnvironmentDestroyPlan
		raw, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &plan); err != nil || plan.PlanDigest == "" {
			t.Fatalf("bad environment plan: %s (%v)", raw, err)
		}
		return plan
	}

	if result := call(workspaceMutationClientUnauthenticated(t), "", "", false); !result.IsError {
		t.Fatalf("an unauthenticated machine client obtained a destroy plan: %+v", result)
	}
	keep := readPlan("")
	if keep.DataChoice != "keep-data" || keep.Destructive {
		t.Fatalf("unexpected default plan: %+v", keep)
	}
	deletePlan := readPlan("delete-data")
	if !deletePlan.Destructive || keep.PlanDigest == deletePlan.PlanDigest {
		t.Fatalf("the delete-data consequences did not change the plan: %+v", deletePlan)
	}
	for _, result := range []*mcp.CallToolResult{
		call(client, "delete-data", keep.PlanDigest, true),
		call(client, "delete-data", deletePlan.PlanDigest, false),
	} {
		if !result.IsError {
			t.Fatalf("unconfirmed environment mutation succeeded: %+v", result)
		}
	}
	if _, err := deployment.ReadEnvironment("local", "candidate"); err != nil {
		t.Fatalf("preview or denied mutation changed the environment: %v", err)
	}
	if err := deployment.DestroyEnvironmentIdentity("local", "candidate", deployment.EnvironmentDestroyKeepData); err != nil {
		t.Fatal(err)
	}
	replacement, err := deployment.CreateEnvironment("local", "candidate")
	if err != nil {
		t.Fatal(err)
	}
	if result := call(client, "", keep.PlanDigest, false); !result.IsError {
		t.Fatalf("approval for an old environment identity was accepted: %+v", result)
	}
	if observed, err := deployment.ReadEnvironment("local", "candidate"); err != nil || observed.Identity != replacement.Identity {
		t.Fatalf("the denied stale approval changed the replacement identity: %+v, %v", observed, err)
	}
	keep = readPlan("")
	if result := call(client, "", keep.PlanDigest, false); result.IsError {
		t.Fatalf("exact confirmed keep-data plan failed: %+v", result)
	}
	if _, err := deployment.ReadEnvironment("local", "candidate"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("verified environment identity was not removed: %v", err)
	}
	if _, err := deployment.ReadEnvironment("local", "neighbor"); err != nil {
		t.Fatalf("unrelated environment changed: %v", err)
	}
}
