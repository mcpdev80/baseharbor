package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSecretToolsDenyManagedOperationsBeforeProtectedInput(t *testing.T) {
	configureTestTarget(t)
	manifest := workspaceMutationFixture(t, "prod")
	t.Chdir(filepath.Dir(manifest))
	session := workspaceMutationClientUnauthenticated(t)
	for _, id := range []string{"secret.list", "secret.set", "secret.delete", "secret.tls-set"} {
		input := map[string]any{}
		switch id {
		case "secret.set":
			input["key"] = "API_TOKEN"
			input["file"] = "missing-private-input"
		case "secret.delete":
			input["key"] = "API_TOKEN"
			input["approval"] = true
		case "secret.tls-set":
			input["certificate_file"] = "missing-cert"
			input["private_key_file"] = "missing-key"
		}
		operation, ok := machine.OperationByID(id)
		if !ok || operation.MCPTool == "" {
			t.Fatalf("missing public MCP tool for %s", id)
		}
		result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: operation.MCPTool, Arguments: input})
		if err != nil || !result.IsError {
			t.Fatalf("%s accepted: %#v %v", id, result, err)
		}
		payload, _ := json.Marshal(result)
		if !bytes.Contains(payload, []byte("authentication_failed")) || bytes.Contains(payload, []byte("missing-private-input")) {
			t.Fatalf("%s denial leaked or read protected input: %s", id, payload)
		}
	}
}
func TestProtectedSecretInputPreservesBytesAndRejectsUnsafeFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	secret := []byte("DO_NOT_EXPOSE\nexact bytes\n")
	if err := os.WriteFile(path, secret, 0600); err != nil {
		t.Fatal(err)
	}
	value, err := readProtectedSecretInput(path)
	if err != nil || !bytes.Equal(value, secret) {
		t.Fatalf("protected input changed: %v", err)
	}
	zeroBytes(value)
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readProtectedSecretInput(path); err == nil {
		t.Fatal("publicly readable secret accepted")
	}
	link := path + "-link"
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readProtectedSecretInput(link); err == nil {
		t.Fatal("symlink accepted")
	}
}
