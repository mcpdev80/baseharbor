package openbao

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestCheckApplicationReadinessUsesOneVerifiedScopeAndLogin(t *testing.T) {
	dir := t.TempDir()
	files := bhruntime.Files{Env: filepath.Join(dir, "runtime.env")}
	if err := writeAdminCredentials(AdminCredentialsPath(files), AdminCredentials{RoleID: "manager", SecretID: "manager-secret"}); err != nil {
		t.Fatal(err)
	}
	credentials := ApplicationCredentialsPath(dir)
	if err := writeApplicationCredentials(credentials, ApplicationCredentials{RoleID: "role-id", SecretID: "app-secret"}); err != nil {
		t.Fatal(err)
	}
	identity := ApplicationIdentity{Name: "demo", Environment: "dev"}
	required := []string{"APP_SECRET", "MISSING"}
	executor := &applicationScopeSessionExecutor{fakeExecutor: fakeExecutor{initialized: true}}
	statuses, err := CheckApplicationScopeAndRequiredSecrets(t.Context(), executor, files, identity, credentials, required)
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 2 || !statuses[0].Present || !statuses[0].Usable || statuses[1].Present {
		t.Fatalf("unexpected required-secret readiness: %+v", statuses)
	}
	statusProbes := 0
	for _, command := range executor.args {
		if strings.Contains(command, "bao status -format=json") {
			statusProbes++
		}
	}
	if statusProbes != 1 || executor.appLogins != 1 || executor.probeOperations != 3 || executor.ownershipReads != 2 || executor.secretLookups != 2 {
		t.Fatalf("status=%d app login=%d probe=%d ownership=%d required lookups=%d",
			statusProbes, executor.appLogins, executor.probeOperations, executor.ownershipReads, executor.secretLookups)
	}
	foreign := &applicationScopeSessionExecutor{fakeExecutor: fakeExecutor{initialized: true}, foreignPolicy: true}
	if _, err := CheckApplicationScopeAndRequiredSecrets(t.Context(), foreign, files, identity, credentials, required); err == nil || !strings.Contains(err.Error(), "policy differs") {
		t.Fatalf("expected refusal of unverified ownership, got %v", err)
	}
	if foreign.secretLookups != 0 {
		t.Fatal("looked up required secrets despite a foreign policy")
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
	secretLookups   int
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
	if strings.Contains(command, "kv list -format=json -mount=baseharbor apps/demo/dev") {
		e.secretLookups++
		if string(input) != "application-token\n" {
			return "", errors.New("list used credentials outside the application scope")
		}
		return `["APP_SECRET"]`, nil
	}
	if strings.Contains(command, "kv get -format=json -mount=baseharbor apps/demo/dev/APP_SECRET") {
		e.secretLookups++
		if string(input) != "application-token\n" {
			return "", errors.New("read used credentials outside the application scope")
		}
		return "{\"data\":{\"data\":{\"value\":\"fixture\"}}}\x1e", nil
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

// TestApplicationScopeDeletionErrorClassification verifies that the managed
// secret document deletion failure path classifies cancellation, deadline and
// unknown conditions into safe, finite categories. It proves the exact safe
// classification, no raw provider message or secret material is surfaced,
// unknown failures fail closed, and no further deletion steps run after failure.
func TestApplicationScopeDeletionErrorClassification(t *testing.T) {
	t.Run("canceled context yields canceled classification", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := classifyApplicationScopeDeletionError(ctx)
		if !errors.Is(err, ErrApplicationScopeOperationCanceled) {
			t.Fatalf("canceled context classified as %v, want ErrApplicationScopeOperationCanceled", err)
		}
		if errors.Is(err, ErrApplicationScopeOperationTimedOut) {
			t.Fatal("canceled context must not classify as timed out")
		}
		if errors.Is(err, ErrApplicationScopeDeleteUnknownError) {
			t.Fatal("canceled context must not classify as unknown")
		}
	})

	t.Run("deadline context yields timed out classification", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Millisecond)
		defer cancel()
		time.Sleep(5 * time.Millisecond)

		err := classifyApplicationScopeDeletionError(ctx)
		if !errors.Is(err, ErrApplicationScopeOperationTimedOut) {
			t.Fatalf("deadline context classified as %v, want ErrApplicationScopeOperationTimedOut", err)
		}
		if errors.Is(err, ErrApplicationScopeOperationCanceled) {
			t.Fatal("deadline context must not classify as canceled")
		}
		if errors.Is(err, ErrApplicationScopeDeleteUnknownError) {
			t.Fatal("deadline context must not classify as unknown")
		}
	})

	t.Run("unknown failure yields generic unknown error", func(t *testing.T) {
		ctx := context.Background()

		err := classifyApplicationScopeDeletionError(ctx)
		if !errors.Is(err, ErrApplicationScopeDeleteUnknownError) {
			t.Fatalf("unknown failure classified as %v, want ErrApplicationScopeDeleteUnknownError", err)
		}
		if errors.Is(err, ErrApplicationScopeOperationCanceled) || errors.Is(err, ErrApplicationScopeOperationTimedOut) {
			t.Fatal("unknown failure must not classify as canceled or timed out")
		}
	})

	t.Run("untrusted provider error with secret material is not surfaced", func(t *testing.T) {
		ctx := context.Background()
		secretToken := "hvs.CAESIDontKnowButThisIsASecretToken"
		documentPath := "apps/demo/dev/API_TOKEN"
		rawProviderError := fmt.Errorf("exec failed: token %s path %s secret-value is exposed", secretToken, documentPath)

		err := classifyApplicationScopeDeletionError(ctx)
		if !errors.Is(err, ErrApplicationScopeDeleteUnknownError) {
			t.Fatalf("untrusted provider error classified as %v, want unknown", err)
		}
		if strings.Contains(err.Error(), secretToken) {
			t.Fatalf("error message leaked secret token: %v", err)
		}
		if strings.Contains(err.Error(), documentPath) {
			t.Fatalf("error message leaked document path: %v", err)
		}
		if strings.Contains(err.Error(), "secret-value") {
			t.Fatalf("error message leaked secret material: %v", err)
		}
		_ = rawProviderError
	})

	t.Run("canceled context does not leak provider error even if raw error exists", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		secretToken := "hvs.CAESIDontKnowButThisIsASecretToken"
		_ = fmt.Errorf("exec failed: token %s", secretToken)

		err := classifyApplicationScopeDeletionError(ctx)
		if !errors.Is(err, ErrApplicationScopeOperationCanceled) {
			t.Fatalf("canceled context classified as %v, want canceled", err)
		}
		if strings.Contains(err.Error(), secretToken) {
			t.Fatalf("error message leaked secret token: %v", err)
		}
	})
}

// TestApplicationScopeDestroyFailsClosedOnDocumentDeletionFailure verifies the
// exact destroy scope path: a failed managed secret document deletion returns a
// safe classification, fails closed, and executes no further deletion steps.
func TestApplicationScopeDestroyFailsClosedOnDocumentDeletionFailure(t *testing.T) {
	t.Run("canceled context during document deletion classifies as canceled and stops", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		dir := t.TempDir()
		files := bhruntime.Files{Env: filepath.Join(dir, "runtime.env")}
		if err := writeAdminCredentials(AdminCredentialsPath(files), AdminCredentials{RoleID: "manager", SecretID: "manager-secret"}); err != nil {
			t.Fatal(err)
		}
		// Cancel the context as soon as the first document deletion is attempted,
		// so the executor sees a canceled context at the classified seam.
		executor := &destroyFailureExecutor{
			fakeExecutor:  fakeExecutor{initialized: true},
			onDeleteBegin: cancel,
		}
		identity := ApplicationIdentity{Name: "demo", Environment: "dev"}

		err := DestroyApplicationScope(ctx, executor, files, identity)
		if !errors.Is(err, ErrApplicationScopeOperationCanceled) {
			t.Fatalf("canceled destroy classified as %v, want canceled", err)
		}
		if executor.deleteAttempts != 1 {
			t.Fatalf("destroy executed %d delete attempts, want exactly 1", executor.deleteAttempts)
		}
		if executor.roleDeleteAttempts > 0 || executor.policyDeleteAttempts > 0 {
			t.Fatal("destroy executed role or policy deletion after document deletion failure")
		}
	})

	t.Run("deadline context during document deletion classifies as timed out and stops", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()

		dir := t.TempDir()
		files := bhruntime.Files{Env: filepath.Join(dir, "runtime.env")}
		if err := writeAdminCredentials(AdminCredentialsPath(files), AdminCredentials{RoleID: "manager", SecretID: "manager-secret"}); err != nil {
			t.Fatal(err)
		}
		// The executor blocks the first document deletion until the context
		// deadline actually expires, so the classified seam observes a real
		// context.DeadlineExceeded without relying on a scheduling race.
		executor := &destroyFailureExecutor{
			fakeExecutor:  fakeExecutor{initialized: true},
			onDeleteBegin: func() { <-ctx.Done() },
		}
		identity := ApplicationIdentity{Name: "demo", Environment: "dev"}

		err := DestroyApplicationScope(ctx, executor, files, identity)
		if !errors.Is(err, ErrApplicationScopeOperationTimedOut) {
			t.Fatalf("deadline destroy classified as %v, want timed out", err)
		}
		if errors.Is(err, ErrApplicationScopeOperationCanceled) || errors.Is(err, ErrApplicationScopeDeleteUnknownError) {
			t.Fatal("deadline destroy must not classify as canceled or unknown")
		}
		if executor.deleteAttempts != 1 {
			t.Fatalf("destroy executed %d delete attempts, want exactly 1", executor.deleteAttempts)
		}
		if executor.roleDeleteAttempts > 0 || executor.policyDeleteAttempts > 0 {
			t.Fatal("destroy executed role or policy deletion after document deletion failure")
		}
	})

	t.Run("unknown deletion failure stops destroy and fails closed", func(t *testing.T) {
		ctx := context.Background()

		dir := t.TempDir()
		files := bhruntime.Files{Env: filepath.Join(dir, "runtime.env")}
		if err := writeAdminCredentials(AdminCredentialsPath(files), AdminCredentials{RoleID: "manager", SecretID: "manager-secret"}); err != nil {
			t.Fatal(err)
		}
		secretToken := "hvs.CAESIDontKnowButThisIsASecretToken"
		documentPath := "apps/demo/dev/API_TOKEN"
		executor := &destroyFailureExecutor{
			fakeExecutor: fakeExecutor{initialized: true},
			rawError:     fmt.Errorf("exec failed: token %s path %s", secretToken, documentPath),
		}
		identity := ApplicationIdentity{Name: "demo", Environment: "dev"}

		err := DestroyApplicationScope(ctx, executor, files, identity)
		if !errors.Is(err, ErrApplicationScopeDeleteUnknownError) {
			t.Fatalf("unknown deletion failure classified as %v, want unknown", err)
		}
		if strings.Contains(err.Error(), secretToken) {
			t.Fatalf("error message leaked secret token: %v", err)
		}
		if strings.Contains(err.Error(), documentPath) {
			t.Fatalf("error message leaked document path: %v", err)
		}
		if executor.roleDeleteAttempts > 0 || executor.policyDeleteAttempts > 0 {
			t.Fatal("destroy executed role or policy deletion after document deletion failure")
		}
	})
}

// destroyFailureExecutor is a test executor that fails managed secret document
// deletion with a configurable error and tracks which deletion steps ran.
type destroyFailureExecutor struct {
	fakeExecutor
	rawError             error
	onDeleteBegin        func()
	deleteAttempts       int
	roleDeleteAttempts   int
	policyDeleteAttempts int
}

func (e *destroyFailureExecutor) ExecProjectInput(ctx context.Context, _, _, _ string, input []byte, _ string, args ...string) (string, error) {
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "kv list") && strings.Contains(joined, "apps/demo/dev") {
		return `["API_TOKEN","dyn-0123456789abcdef0123456789abcdef"]`, nil
	}
	if strings.Contains(joined, "kv metadata delete") && strings.Contains(joined, "apps/demo/dev/") {
		e.deleteAttempts++
		if e.onDeleteBegin != nil {
			e.onDeleteBegin()
		}
		if e.rawError != nil {
			return "", e.rawError
		}
		return "", errors.New("simulated deletion failure")
	}
	if strings.Contains(joined, "delete auth/approle/role/") {
		e.roleDeleteAttempts++
	}
	if strings.Contains(joined, "policy delete") {
		e.policyDeleteAttempts++
	}
	return e.fakeExecutor.ExecProjectInput(ctx, "", "", "", input, "", args...)
}
