package main

import (
	"context"
	"os"
	"os/exec"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/delivery"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLocalStdioRuntimeAuthorityProcess(t *testing.T) {
	if os.Getenv("BASEHARBOR_TEST_LOCAL_STDIO_HELPER") != "1" {
		t.Skip("subprocess entry for the isolated actual local stdio runtime acceptance")
	}
	if err := runWithIO(context.Background(), []string{"system", "mcp", "serve"}, os.Stdout, os.Stderr); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func qualifyActualLocalStdioWorkloadAuthority(t *testing.T, ctx context.Context, target deployment.ResolvedTarget, manifest application.Manifest) {
	t.Helper()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLocalStdioRuntimeAuthorityProcess$")
	cmd.Env = append(os.Environ(), "BASEHARBOR_TEST_LOCAL_STDIO_HELPER=1")
	client := mcp.NewClient(&mcp.Implementation{Name: "actual-local-workload-authority", Version: "v1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal("actual local stdio transport did not initialize")
	}
	defer session.Close()
	resolved, err := resolveApplication(ctx, application.Store{}, nil, "plan")
	if err != nil {
		t.Fatal(err)
	}
	submission, _ := candidateSubmissionForResolvedApp(ctx, resolved)
	confirmCandidate := delivery.CandidateConsentDigest(submission)
	if confirmCandidate == "" {
		t.Fatal("actual local stdio apply lacks an exact candidate consent digest")
	}
	for _, tool := range []string{"baseharbor.app.plan", "baseharbor.app.up", "baseharbor.app.status", "baseharbor.app.doctor"} {
		arguments := map[string]any{"target": target.Name, "environment": manifest.Environment, "name": manifest.Name}
		if tool == "baseharbor.app.up" {
			arguments["confirm_candidate"] = confirmCandidate
		}
		callMCPAcceptanceTool(t, ctx, session, tool, arguments)
	}
	footprint := callMCPAcceptanceTool(t, ctx, session, "baseharbor.app.footprint.show", map[string]any{
		"target": target.Name, "environment": manifest.Environment, "name": manifest.Name,
	})
	fields, ok := footprint.StructuredContent.(map[string]any)
	applicationID, _ := fields["application_id"].(string)
	if !ok || fields["version"] != application.FootprintVersion || fields["target"] != target.Name || applicationID == "" || applicationID != resolved.Manifest.ApplicationID {
		t.Fatalf("local stdio Footprint did not bind the canonical application and Target: %v", footprint.StructuredContent)
	}
	t.Log("actual local stdio prod plan/apply/status/doctor and Footprint succeeded on the owned rootless Target without an OIDC login or management bootstrap")
}
