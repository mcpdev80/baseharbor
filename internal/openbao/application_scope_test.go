package openbao

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func TestEnsureApplicationScopeReusesVerifiedApplicationSession(t *testing.T) {
	dir := t.TempDir()
	files := bhruntime.Files{Env: filepath.Join(dir, "runtime.env")}
	if err := writeAdminCredentials(AdminCredentialsPath(files), AdminCredentials{RoleID: "manager", SecretID: "manager-secret"}); err != nil {
		t.Fatal(err)
	}
	credentials := ApplicationCredentialsPath(dir)
	if err := writeApplicationCredentials(credentials, ApplicationCredentials{RoleID: "role-id", SecretID: "app-secret"}); err != nil {
		t.Fatal(err)
	}
	executor := &applicationScopeSessionExecutor{fakeExecutor: fakeExecutor{initialized: true}}
	identity := ApplicationIdentity{Name: "demo", Environment: "dev"}
	if err := EnsureApplicationScope(context.Background(), executor, files, identity, credentials); err != nil {
		t.Fatal(err)
	}
	if executor.ownershipReads != 2 || executor.appLogins != 1 || executor.probeOperations != 3 || executor.markerReads != 2 || !executor.markerWritten {
		t.Fatalf("ownership reads = %d, logins = %d, probe operations = %d, marker reads = %d, marker written = %v",
			executor.ownershipReads, executor.appLogins, executor.probeOperations, executor.markerReads, executor.markerWritten)
	}

	foreign := &applicationScopeSessionExecutor{fakeExecutor: fakeExecutor{initialized: true}, foreignPolicy: true}
	if err := EnsureApplicationScope(context.Background(), foreign, files, identity, credentials); err == nil || !strings.Contains(err.Error(), "policy differs") {
		t.Fatalf("expected rejection of an unexpected policy, got %v", err)
	}
	if foreign.appLogins != 0 || foreign.markerWritten {
		t.Fatal("application marker setup ran despite a policy ownership mismatch")
	}
}

type applicationScopeSessionExecutor struct {
	fakeExecutor
	ownershipReads  int
	appLogins       int
	probeOperations int
	markerReads     int
	markerWritten   bool
	foreignPolicy   bool
}

func (e *applicationScopeSessionExecutor) ExecProjectInput(ctx context.Context, project, compose, env string, input []byte, service string, args ...string) (string, error) {
	command := strings.Join(args, " ")
	if strings.Contains(command, "auth/approle/login") && strings.Contains(string(input), `"secret_id":"app-secret"`) {
		e.appLogins++
		return `{"auth":{"client_token":"application-token"}}`, nil
	}
	if strings.Contains(command, "exec bao read -format=json auth/approle/role/baseharbor-app-demo-dev") && !strings.Contains(command, "/role-id") {
		e.ownershipReads++
		return `{"data":{"token_policies":["baseharbor-app-demo-dev"],"token_no_default_policy":true}}`, nil
	}
	if strings.Contains(command, "exec bao policy read baseharbor-app-demo-dev") {
		e.ownershipReads++
		if e.foreignPolicy {
			return applicationPolicy(ApplicationIdentity{Name: "other", Environment: "dev"}), nil
		}
		return applicationPolicy(ApplicationIdentity{Name: "demo", Environment: "dev"}), nil
	}
	if strings.Contains(command, "apps/_baseharbor-probes/demo/dev") {
		e.probeOperations++
		if string(input) != "application-token\n" {
			return "", errors.New("verification used credentials outside the application scope")
		}
	}
	if strings.Contains(command, "apps/demo/dev/_baseharbor") {
		if !strings.HasPrefix(string(input), "application-token\n") {
			return "", errors.New("namespace marker used credentials outside the application scope")
		}
		if strings.Contains(command, "kv put") && string(input) == "application-token\nmanaged" {
			e.markerWritten = true
			return "", nil
		}
		e.markerReads++
		if !e.markerWritten {
			return "", errors.New("missing marker")
		}
		return "managed", nil
	}
	return e.fakeExecutor.ExecProjectInput(ctx, project, compose, env, input, service, args...)
}

func TestApplicationPolicyIsScopedToApplicationAndEnvironment(t *testing.T) {
	alpha := ApplicationIdentity{Name: "alpha", Environment: "dev"}
	beta := ApplicationIdentity{Name: "beta", Environment: "dev"}
	policy := applicationPolicy(alpha)

	if !strings.Contains(policy, `path "baseharbor/data/apps/alpha/dev"`) {
		t.Fatal("policy does not contain the application's exact legacy data path")
	}
	if !strings.Contains(policy, `path "baseharbor/data/apps/alpha/dev/*"`) {
		t.Fatal("policy does not contain the application's isolated secret namespace")
	}
	if strings.Contains(policy, applicationSecretPath(beta)) {
		t.Fatal("policy contains another application's secret path")
	}
	if strings.Contains(policy, `path "baseharbor/data/apps/*"`) {
		t.Fatal("application policy grants a cross-application wildcard")
	}
	if strings.Count(policy, `path "baseharbor/metadata/apps/alpha/dev"`) != 1 {
		t.Fatal("application secret root metadata policy must be defined exactly once")
	}
	rootMetadata := `path "baseharbor/metadata/apps/alpha/dev" {
  capabilities = ["read", "list", "delete"]
}`
	if !strings.Contains(policy, rootMetadata) {
		t.Fatal("application secret root is missing exact metadata list capability")
	}
	probeMetadata := `path "baseharbor/metadata/apps/_baseharbor-probes/alpha/dev" {
  capabilities = ["read", "delete"]
}`
	if !strings.Contains(policy, probeMetadata) {
		t.Fatal("application verification probe gained unexpected metadata capabilities")
	}
}

func TestOpenBaoCommandFailureDetailOmitsShellAndSensitiveInput(t *testing.T) {
	err := fmt.Errorf("compose exec -T openbao-admin sh -ceu IFS= read -r BAO_TOKEN\\nexport BAO_TOKEN\\nexec bao read role: No value found at auth/approle/role/demo")
	if got := openBaoCommandFailureDetail(err); got != "No value found at auth/approle/role/demo" {
		t.Fatalf("failure detail = %q, want concise OpenBao stderr without shell input", got)
	}
	if got := openBaoCommandFailureDetail(fmt.Errorf("command failed with BAO_TOKEN=secret")); got != "command failed" {
		t.Fatalf("sensitive failure detail = %q, want generic message", got)
	}
}

func TestApplicationScopeDestroyRecognizesOnlyExactMissingObjects(t *testing.T) {
	roleErr := fmt.Errorf("compose exec ...: No value found at auth/approle/role/baseharbor-app-demo-dev")
	if !isMissingApplicationRole(roleErr, "baseharbor-app-demo-dev") {
		t.Fatal("exactly missing application AppRole was not recognized")
	}
	if isMissingApplicationRole(fmt.Errorf("compose exec ...: permission denied"), "baseharbor-app-demo-dev") {
		t.Fatal("permission failure was treated as an absent AppRole")
	}
	policyErr := fmt.Errorf("compose exec ...: No policy named: baseharbor-app-demo-dev")
	if !isMissingApplicationPolicy(policyErr, "baseharbor-app-demo-dev") {
		t.Fatal("exactly missing application policy was not recognized")
	}
	if isMissingApplicationPolicy(fmt.Errorf("compose exec ...: permission denied"), "baseharbor-app-demo-dev") {
		t.Fatal("permission failure was treated as an absent policy")
	}
}

func TestApplicationIdentityNamesAreDeterministicAndSeparated(t *testing.T) {
	dev := ApplicationIdentity{Name: "mailflow", Environment: "dev"}
	prod := ApplicationIdentity{Name: "mailflow", Environment: "prod"}
	if applicationPolicyName(dev) == applicationPolicyName(prod) {
		t.Fatal("environments must not share an OpenBao policy name")
	}
	if applicationRoleName(dev) != "baseharbor-app-mailflow-dev" {
		t.Fatalf("unexpected role name %q", applicationRoleName(dev))
	}
	if applicationSecretPath(prod) != "apps/mailflow/prod" {
		t.Fatalf("unexpected secret path %q", applicationSecretPath(prod))
	}
}

func TestApplicationCredentialsAreOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime", "openbao.env")
	credentials := ApplicationCredentials{RoleID: "role", SecretID: "secret"}
	if err := writeApplicationCredentials(path, credentials); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 credentials, got %o", info.Mode().Perm())
	}
	loaded, err := loadApplicationCredentials(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded != credentials {
		t.Fatalf("unexpected credentials %#v", loaded)
	}
}

func TestLoadApplicationCredentialsRejectsBroadPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "openbao.env")
	if err := os.WriteFile(path, []byte("OPENBAO_ROLE_ID=role\nOPENBAO_SECRET_ID=secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadApplicationCredentials(path); err == nil {
		t.Fatal("expected broad permissions to be rejected")
	}
}

func TestApplicationIdentityRejectsUnsafeNames(t *testing.T) {
	for _, identity := range []ApplicationIdentity{
		{Name: "../other", Environment: "dev"},
		{Name: "alpha", Environment: "DEV"},
		{Name: "-alpha", Environment: "dev"},
	} {
		if err := validateApplicationIdentity(identity); err == nil {
			t.Fatalf("expected identity %#v to be rejected", identity)
		}
	}
}

func TestApplicationPolicyProvisioningUsesCanonicalACLPath(t *testing.T) {
	policyName := applicationPolicyName(ApplicationIdentity{Name: "demo", Environment: "dev"})
	command := fmt.Sprintf(`exec bao write sys/policies/acl/%s policy=- >/dev/null`, policyName)
	if !strings.Contains(command, "sys/policies/acl/baseharbor-app-demo-dev") {
		t.Fatalf("policy command does not use canonical ACL path: %s", command)
	}
	if strings.Contains(command, "bao policy write") {
		t.Fatalf("policy command must not use redirect-prone policy wrapper: %s", command)
	}
}
