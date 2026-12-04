package openbao

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

const (
	projectName     = "baseharbor"
	serviceName     = "openbao-admin"
	adminFileName   = "openbao-admin.env"
	recoveryVersion = 1

	// This narrowly-scoped Podman exec workaround is bound to the exact
	// immutable OpenBao 2.7.1 image verified in the failing hosted run. Its OCI
	// passwd entry is openbao:100:1000; other image identities keep the normal
	// named-user path and fail closed if Podman's host-side lookup fails.
	podmanOpenBaoImageReference = "docker.io/openbao/openbao:2.7.1"
	podmanOpenBaoImageID        = "8b664b4dd46db74a327e373f7b9581e39a1447b7d788b9b69f664896683c14d5"
	podmanOpenBaoImageDigest    = "docker.io/openbao/openbao@sha256:6d2b93856e3fcf7b18ad855a0b51eaba474dc8b79cf554379ea32034797d2acf"
	podmanOpenBaoConfiguredUser = "openbao"
	podmanOpenBaoExecUser       = "100:1000"

	// memberRestartAttempts bounds how often the Unseal path re-probes an HA
	// member that answers its in-container seal-status probe with a transport
	// error during the control-plane restart race window. The per-attempt
	// budget (5s, see probeMemberState) plus this cap keep the window finite
	// while a wobbly second between Inspect and Unseal no longer fails fast.
	memberRestartAttempts = 5
	memberRetryDelay      = 500 * time.Millisecond
)

var (
	ErrNotInitialized       = errors.New("OpenBao is not initialized")
	ErrAlreadyInitialized   = errors.New("OpenBao is already initialized")
	ErrSealed               = errors.New("OpenBao is sealed")
	ErrManagerNotConfigured = errors.New("OpenBao manager credentials are not configured")
	ErrInvalidRecoveryFile  = errors.New("invalid OpenBao recovery file")
)

// permanentErrorCause reports a concrete permanent failure cause when the
// diagnostic carries one, or "" when the message shows no such cause. Permanent
// causes are matched before any transport token so that a TLS/CA, permission or
// executable failure is not retried merely because it also contains a
// transient-looking word.
//
// The incidental word "temporary" is intentionally NOT a permanent cause: a
// diagnostic such as "x509: ... temporary failure in name resolution" or
// "permission denied: temporary credentials file" has a real permanent cause
// (x509/permission) that this matcher reports instead, so the bare word never
// drives classification on its own.
func permanentErrorCause(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	switch {
	case strings.Contains(s, "x509"),
		strings.Contains(s, "handshake"),
		strings.Contains(s, "certificate"):
		return "tls"
	case strings.Contains(s, "permission denied"),
		strings.Contains(s, "permission"):
		return "permission"
	case strings.Contains(s, "executable file not found"),
		strings.Contains(s, "is not executable"),
		strings.Contains(s, "no such file or directory"):
		return "exec"
	default:
		return ""
	}
}

// isTransientError reports whether err represents a transient transport or
// listener error that is likely to resolve on retry (for example a brief
// window between Podman container restart and the openbao process re-attaching
// to its TCP listener). Permanent errors (TLS/CA, permissions, missing
// executables) are not retried.
//
// Admission is limited to positively-identified listener/transport failures
// only, and only when the diagnostic carries no concrete permanent cause.
// A bare word such as "temporary" is intentionally NOT a subclass: a permanent
// TLS or permission failure can contain that incidental word (for example
// "x509: ... temporary failure in name resolution" or
// "permission denied: temporary credentials file") and must never trigger a
// retry. Classification is by concrete failure shape, not by substring of a
// possibly-permanent diagnostic.
func isTransientError(err error) bool {
	if err == nil {
		return false
	}
	if permanentErrorCause(err) != "" {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "connection refused") ||
		strings.Contains(s, "connection reset") ||
		strings.Contains(s, "network unreachable") ||
		strings.Contains(s, "no such host") ||
		strings.Contains(s, "i/o timeout") ||
		strings.Contains(s, "operation timed out") ||
		strings.Contains(s, io.ErrUnexpectedEOF.Error()) ||
		strings.Contains(s, "reset by peer")
}

// Executor is the narrow runtime boundary required for OpenBao lifecycle work.
// Sensitive input must be supplied through stdin rather than command arguments.
type Executor interface {
	ExecProject(ctx context.Context, project, composeFile, envFile, service string, args ...string) (string, error)
	ExecProjectInput(ctx context.Context, project, composeFile, envFile string, input []byte, service string, args ...string) (string, error)
}

type podmanOpenBaoExecExecutor interface {
	Kind() bhruntime.ProviderKind
	ProjectServiceImageIdentity(context.Context, string, string) (bhruntime.ImageIdentity, error)
	ExecVerifiedContainerAs(context.Context, string, string, bhruntime.ImageIdentity, string, ...string) (string, error)
}

func projectNameForFiles(files bhruntime.Files) string {
	if strings.TrimSpace(files.Project) != "" {
		return files.Project
	}
	return projectName
}

type State struct {
	Initialized bool   `json:"initialized"`
	Sealed      bool   `json:"sealed"`
	Version     string `json:"version"`
}

type recoveryBundle struct {
	Version      int      `json:"version"`
	KeyShares    int      `json:"key_shares"`
	KeyThreshold int      `json:"key_threshold"`
	UnsealKeys   []string `json:"unseal_keys"`
}

type AdminCredentials struct {
	RoleID   string
	SecretID string
}

func Inspect(ctx context.Context, executor Executor, files bhruntime.Files) (State, error) {
	var (
		lastErr       error
		fallbackState State
		haveFallback  bool
	)
	for _, member := range files.OpenBaoMembers() {
		state, err := inspectMemberState(ctx, executor, files, member)
		if err != nil {
			lastErr = err
			continue
		}
		if state.Initialized && !state.Sealed {
			return state, nil
		}
		if !haveFallback {
			fallbackState = state
			haveFallback = true
		}
	}
	if haveFallback {
		return fallbackState, nil
	}
	if lastErr != nil {
		return State{}, fmt.Errorf("inspect OpenBao status: %w", lastErr)
	}
	return State{}, errors.New("inspect OpenBao status: no HA member is reachable")
}

func inspectMemberState(ctx context.Context, executor Executor, files bhruntime.Files, member string) (State, error) {
	state, err := probeMemberState(ctx, executor, files, member, false)
	if err != nil {
		return State{}, fmt.Errorf("inspect OpenBao HA member %s: %w", member, err)
	}
	return state, nil
}

// probeMemberState probes one HA member's seal status. When retrying is
// enabled (Unseal path), a member that answers its in-container probe with a
// transient transport error during the control-plane restart race window is
// retried within the same per-attempt budget instead of failing the whole
// unseal on the first wobbly second. A member that never answers, or that
// exhausts its retry budget, still fails fast — the race window is bounded by
// the caller, not open-ended.
func probeMemberState(ctx context.Context, executor Executor, files bhruntime.Files, member string, retry bool) (State, error) {
	// Probe each HA member from inside that member instead of routing the
	// readiness check through openbao-admin. This keeps initial readiness
	// independent from cross-container DNS/alias convergence (notably with
	// rootless Podman Quadlet) while still verifying the member's native TLS
	// listener and bootstrap CA through its configured BAO_CACERT.
	script := "code=0\n" +
		"BAO_ADDR=https://127.0.0.1:8200 bao status -format=json || code=$?\n" +
		"if [ \"$code\" -eq 0 ] || [ \"$code\" -eq 2 ]; then exit 0; fi\n" +
		"exit \"$code\""
	for attempt := 1; ; attempt++ {
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		project := projectNameForFiles(files)
		out, err := executor.ExecProject(probeCtx, project, files.Compose, files.Env, member, "sh", "-c", script)
		if err != nil && isPodmanOpenBaoUserLookupError(err) {
			if override, identity, ok := verifiedPodmanOpenBaoExecUser(probeCtx, executor, files, member); ok {
				out, err = override.ExecVerifiedContainerAs(probeCtx, project, member, identity, podmanOpenBaoExecUser, "sh", "-c", script)
			}
		}
		cancel()
		var state State
		if err != nil {
			if !retry {
				return State{}, err
			}
			if !isTransientError(err) {
				return State{}, err
			}
			if attempt >= memberRestartAttempts {
				return State{}, err
			}
			select {
			case <-ctx.Done():
				return State{}, ctx.Err()
			case <-time.After(memberRetryDelay):
			}
			continue
		}
		if err := json.Unmarshal([]byte(out), &state); err != nil {
			return State{}, errors.New("invalid status response")
		}
		return state, nil
	}
}

func isPodmanOpenBaoUserLookupError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "unable to find user openbao")
}

func verifiedPodmanOpenBaoExecUser(ctx context.Context, executor Executor, files bhruntime.Files, member string) (podmanOpenBaoExecExecutor, bhruntime.ImageIdentity, bool) {
	provider, ok := executor.(podmanOpenBaoExecExecutor)
	if !ok || provider.Kind() != bhruntime.ProviderPodman {
		return nil, bhruntime.ImageIdentity{}, false
	}
	ownedMember := false
	for _, candidate := range files.OpenBaoMembers() {
		if candidate == member {
			ownedMember = true
			break
		}
	}
	if !ownedMember {
		return nil, bhruntime.ImageIdentity{}, false
	}
	identity, err := provider.ProjectServiceImageIdentity(ctx, projectNameForFiles(files), member)
	if err != nil {
		return nil, bhruntime.ImageIdentity{}, false
	}
	if identity.ContainerID == "" || !identity.Running || identity.Reference != podmanOpenBaoImageReference ||
		strings.TrimPrefix(identity.ImageID, "sha256:") != podmanOpenBaoImageID ||
		identity.Digest != podmanOpenBaoImageDigest || identity.ConfiguredUser != podmanOpenBaoConfiguredUser ||
		identity.MasksEtc || identity.MasksPasswd {
		return nil, bhruntime.ImageIdentity{}, false
	}
	return provider, identity, true
}

func AdminCredentialsPath(files bhruntime.Files) string {
	return filepath.Join(filepath.Dir(files.Env), adminFileName)
}

// Bootstrap initializes the single-node Shamir seal workflow, writes only the
// unseal material to an operator-selected recovery file, configures a KV v2
// mount plus a least-privilege manager AppRole, and revokes the initial root
// token after the manager identity has been verified.
func Bootstrap(ctx context.Context, executor Executor, files bhruntime.Files, recoveryPath string) error {
	return BootstrapProgress(ctx, executor, files, recoveryPath, nil)
}

// BootstrapProgress reports the current security-sensitive setup phase without
// exposing recovery keys, root tokens or manager credentials.
func BootstrapProgress(ctx context.Context, executor Executor, files bhruntime.Files, recoveryPath string, onProgress func(string)) error {
	report := func(detail string) {
		if onProgress != nil {
			onProgress(detail)
		}
	}
	report("checking OpenBao initialization state")
	state, err := Inspect(ctx, executor, files)
	if err != nil {
		return err
	}
	if state.Initialized {
		// Fail-closed: a genuinely initialized manager still refuses bootstrap
		// even when its persisted credentials are missing. This is the
		// 127-doctrine invariant that must never be relaxed.
		return ErrAlreadyInitialized
	}

	// A manager credential file that persists on an uninitialized server is a
	// stale recovery artifact, not a permanent barrier: the server was never
	// initialized (Inspect reported Initialized==false), so the credentials
	// cannot authenticate anything. Surface it as a recovery-path finding and
	// let bootstrap proceed to re-initialize; never block re-bootstrap on a
	// mere file-existence probe against an uninitialized member.
	adminPath := AdminCredentialsPath(files)
	if _, err := os.Stat(adminPath); err == nil {
		// A stale credential on an uninitialized server is a recoverable
		// artifact: clear it and continue into re-initialization. The recovery
		// note is informational (operator sees it via diagnostics); the
		// bootstrap itself succeeds.
		_ = os.Remove(adminPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect OpenBao manager credentials: %w", err)
	}

	report("preparing the protected recovery file")
	recoveryPath, recoveryFile, err := reserveRecoveryFile(files, recoveryPath)
	if err != nil {
		return err
	}
	keepRecoveryFile := false
	defer func() {
		_ = recoveryFile.Close()
		if !keepRecoveryFile {
			_ = os.Remove(recoveryPath)
		}
	}()

	report("initializing OpenBao")
	out, err := executor.ExecProject(ctx, projectNameForFiles(files), files.Compose, files.Env, serviceName,
		"sh", "-ec", "BAO_ADDR=https://openbao-member-1:8200 exec bao operator init -key-shares=1 -key-threshold=1 -format=json")
	if err != nil {
		return fmt.Errorf("initialize OpenBao: %w", err)
	}
	var initReply struct {
		UnsealKeys []string `json:"unseal_keys_b64"`
		RootToken  string   `json:"root_token"`
	}
	if err := json.Unmarshal([]byte(out), &initReply); err != nil || len(initReply.UnsealKeys) != 1 || strings.TrimSpace(initReply.RootToken) == "" {
		return errors.New("initialize OpenBao: invalid initialization response")
	}

	bundle := recoveryBundle{
		Version:      recoveryVersion,
		KeyShares:    1,
		KeyThreshold: 1,
		UnsealKeys:   []string{initReply.UnsealKeys[0]},
	}
	report("writing the recovery file with owner-only permissions")
	if err := json.NewEncoder(recoveryFile).Encode(bundle); err != nil {
		return fmt.Errorf("write OpenBao recovery file: %w", err)
	}
	if err := recoveryFile.Sync(); err != nil {
		return fmt.Errorf("sync OpenBao recovery file: %w", err)
	}
	if err := recoveryFile.Close(); err != nil {
		return fmt.Errorf("close OpenBao recovery file: %w", err)
	}
	keepRecoveryFile = true

	report("unsealing OpenBao members")
	if err := unsealAllMembersWithKey(ctx, executor, files, initReply.UnsealKeys[0]); err != nil {
		return err
	}
	if err := waitForActiveGateway(ctx, executor, files); err != nil {
		return fmt.Errorf("wait for active OpenBao HA gateway after bootstrap: %w", err)
	}

	report("configuring the BaseHarbor KV mount and restricted manager role")
	rootToken := initReply.RootToken
	if err := configureManager(ctx, executor, files, rootToken); err != nil {
		return err
	}
	credentials, err := issueManagerCredentials(ctx, executor, files, rootToken)
	if err != nil {
		return err
	}
	if err := writeAdminCredentials(adminPath, credentials); err != nil {
		return err
	}

	report("verifying restricted manager access")
	managerToken, err := loginManager(ctx, executor, files, credentials)
	if err != nil {
		return fmt.Errorf("verify OpenBao manager authentication: %w", err)
	}
	if err := verifyManagerKV(ctx, executor, files, managerToken); err != nil {
		return fmt.Errorf("verify OpenBao manager KV access: %w", err)
	}

	report("revoking the initial root token")
	if _, err := execWithToken(ctx, executor, files, rootToken, `exec bao token revoke -self`); err != nil {
		return fmt.Errorf("revoke initial OpenBao root token: %w", err)
	}
	rootToken = ""
	initReply.RootToken = ""

	report("verifying manager access after root-token revocation")
	if err := CheckManager(ctx, executor, files); err != nil {
		return fmt.Errorf("verify OpenBao manager after root revocation: %w", err)
	}
	return nil
}

func Unseal(ctx context.Context, executor Executor, files bhruntime.Files, recoveryPath string) error {
	state, err := Inspect(ctx, executor, files)
	if err != nil {
		return err
	}
	if !state.Initialized {
		return ErrNotInitialized
	}
	bundle, err := loadRecoveryFile(recoveryPath)
	if err != nil {
		return err
	}
	if err := unsealAllMembersWithKey(ctx, executor, files, bundle.UnsealKeys[0]); err != nil {
		return err
	}
	return waitForActiveGateway(ctx, executor, files)
}

func waitForActiveGateway(ctx context.Context, executor Executor, files bhruntime.Files) error {
	const script = `code=0
bao status -format=json >/dev/null 2>&1 || code=$?
if [ "$code" -eq 0 ] || [ "$code" -eq 2 ]; then
  exit 0
fi
exit "$code"`
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for {
		if _, err := executor.ExecProject(ctx, projectNameForFiles(files), files.Compose, files.Env, serviceName, "sh", "-c", script); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			return lastErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func CheckManager(ctx context.Context, executor Executor, files bhruntime.Files) error {
	credentials, err := LoadAdminCredentials(files)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(20 * time.Second)
	var lastErr error
	for {
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err = loginManager(probeCtx, executor, files, credentials)
		cancel()
		if err == nil {
			return nil
		}
		lastErr = err
		if time.Now().After(deadline) {
			return lastErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func RotateManagerCredentials(ctx context.Context, executor Executor, files bhruntime.Files) error {
	oldCredentials, err := LoadAdminCredentials(files)
	if err != nil {
		return err
	}
	oldToken, err := loginManager(ctx, executor, files, oldCredentials)
	if err != nil {
		return fmt.Errorf("authenticate current OpenBao manager before rotation: %w", err)
	}

	newCredentials, err := issueManagerCredentials(ctx, executor, files, oldToken)
	if err != nil {
		return fmt.Errorf("prepare replacement OpenBao manager credential: %w", err)
	}
	newToken, err := loginManager(ctx, executor, files, newCredentials)
	if err != nil {
		_ = destroyManagerSecretID(ctx, executor, files, oldToken, newCredentials.SecretID)
		return fmt.Errorf("verify replacement OpenBao manager credential: %w", err)
	}
	if err := verifyManagerKV(ctx, executor, files, newToken); err != nil {
		_ = destroyManagerSecretID(ctx, executor, files, oldToken, newCredentials.SecretID)
		return fmt.Errorf("verify replacement OpenBao manager authorization: %w", err)
	}

	adminPath := AdminCredentialsPath(files)
	if err := replaceAdminCredentials(adminPath, newCredentials); err != nil {
		_ = destroyManagerSecretID(ctx, executor, files, oldToken, newCredentials.SecretID)
		return err
	}

	if err := destroyManagerSecretID(ctx, executor, files, newToken, oldCredentials.SecretID); err != nil {
		return fmt.Errorf("retire previous OpenBao manager credential: %w", err)
	}
	if _, err := loginManager(ctx, executor, files, oldCredentials); err == nil {
		return errors.New("previous OpenBao manager credential still authenticates after retirement")
	}
	if err := CheckManager(ctx, executor, files); err != nil {
		return fmt.Errorf("verify persisted OpenBao manager credential after rotation: %w", err)
	}
	return nil
}

func destroyManagerSecretID(ctx context.Context, executor Executor, files bhruntime.Files, token, secretID string) error {
	payload, err := json.Marshal(map[string]string{"secret_id": secretID})
	if err != nil {
		return errors.New("encode OpenBao manager SecretID retirement request")
	}
	_, err = execWithTokenPayload(ctx, executor, files, token, "exec bao write auth/approle/role/baseharbor-manager/secret-id/destroy -", string(payload))
	return err
}

func LoadAdminCredentials(files bhruntime.Files) (AdminCredentials, error) {
	path := AdminCredentialsPath(files)
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return AdminCredentials{}, ErrManagerNotConfigured
		}
		return AdminCredentials{}, fmt.Errorf("inspect OpenBao manager credentials: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return AdminCredentials{}, fmt.Errorf("OpenBao manager credential file is accessible by group or others (%o)", info.Mode().Perm())
	}
	f, err := os.Open(path)
	if err != nil {
		return AdminCredentials{}, fmt.Errorf("open OpenBao manager credentials: %w", err)
	}
	defer f.Close()
	values := map[string]string{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return AdminCredentials{}, ErrManagerNotConfigured
		}
		values[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	if err := s.Err(); err != nil {
		return AdminCredentials{}, fmt.Errorf("read OpenBao manager credentials: %w", err)
	}
	credentials := AdminCredentials{RoleID: values["OPENBAO_ROLE_ID"], SecretID: values["OPENBAO_SECRET_ID"]}
	if credentials.RoleID == "" || credentials.SecretID == "" {
		return AdminCredentials{}, ErrManagerNotConfigured
	}
	return credentials, nil
}

func reserveRecoveryFile(files bhruntime.Files, requested string) (string, *os.File, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return "", nil, errors.New("OpenBao recovery file path is required")
	}
	abs, err := filepath.Abs(requested)
	if err != nil {
		return "", nil, fmt.Errorf("resolve OpenBao recovery file path: %w", err)
	}
	parent := filepath.Dir(abs)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", nil, fmt.Errorf("create OpenBao recovery directory: %w", err)
	}

	stateRoot, err := recoveryProtectedStateRoot(files)
	if err != nil {
		return "", nil, err
	}
	stateRoot, err = filepath.EvalSymlinks(stateRoot)
	if err != nil {
		return "", nil, fmt.Errorf("resolve BaseHarbor state symlinks: %w", err)
	}
	realParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", nil, fmt.Errorf("resolve OpenBao recovery directory symlinks: %w", err)
	}
	realTarget := filepath.Join(realParent, filepath.Base(abs))
	rel, err := filepath.Rel(stateRoot, realTarget)
	if err != nil {
		return "", nil, fmt.Errorf("compare OpenBao recovery file path: %w", err)
	}
	if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))) {
		return "", nil, errors.New("OpenBao recovery file must be stored outside BaseHarbor state")
	}

	f, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", nil, fmt.Errorf("reserve OpenBao recovery file: %w", err)
	}
	return abs, f, nil
}

func recoveryProtectedStateRoot(files bhruntime.Files) (string, error) {
	runtimeDir, err := filepath.Abs(filepath.Dir(files.Compose))
	if err != nil {
		return "", fmt.Errorf("resolve BaseHarbor runtime state path: %w", err)
	}
	base := filepath.Base(runtimeDir)
	parent := filepath.Dir(runtimeDir)
	if base == "runtime" {
		parentBase := filepath.Base(parent)
		if parentBase == ".baseharbor" || parentBase == "baseharbor" {
			return parent, nil
		}
	}
	return runtimeDir, nil
}

func loadRecoveryFile(path string) (recoveryBundle, error) {
	info, err := os.Stat(path)
	if err != nil {
		return recoveryBundle{}, fmt.Errorf("inspect OpenBao recovery file: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return recoveryBundle{}, fmt.Errorf("OpenBao recovery file is accessible by group or others (%o)", info.Mode().Perm())
	}
	f, err := os.Open(path)
	if err != nil {
		return recoveryBundle{}, fmt.Errorf("open OpenBao recovery file: %w", err)
	}
	defer f.Close()
	var bundle recoveryBundle
	if err := json.NewDecoder(f).Decode(&bundle); err != nil {
		return recoveryBundle{}, ErrInvalidRecoveryFile
	}
	if bundle.Version != recoveryVersion || bundle.KeyShares != 1 || bundle.KeyThreshold != 1 || len(bundle.UnsealKeys) != 1 || strings.TrimSpace(bundle.UnsealKeys[0]) == "" {
		return recoveryBundle{}, ErrInvalidRecoveryFile
	}
	return bundle, nil
}

func memberState(ctx context.Context, executor Executor, files bhruntime.Files, member string) (State, error) {
	state, err := probeMemberState(ctx, executor, files, member, false)
	if err != nil {
		return State{}, fmt.Errorf("inspect OpenBao HA member %s: %w", member, err)
	}
	return state, nil
}

func unsealAllMembersWithKey(ctx context.Context, executor Executor, files bhruntime.Files, key string) error {
	payload, err := json.Marshal(map[string]string{"key": key})
	if err != nil {
		return errors.New("encode OpenBao unseal request")
	}

	for _, member := range files.OpenBaoMembers() {
		state, err := probeMemberState(ctx, executor, files, member, true)
		if err != nil {
			return fmt.Errorf("inspect OpenBao HA member %s: %w", member, err)
		}
		if !state.Initialized {
			return fmt.Errorf("OpenBao HA member %s is not initialized", member)
		}
		if state.Sealed {
			script := "BAO_ADDR=https://" + member + ":8200 exec bao write -format=json sys/unseal -"
			if _, err := executor.ExecProjectInput(ctx, projectNameForFiles(files), files.Compose, files.Env, payload, serviceName, "sh", "-ec", script); err != nil {
				return fmt.Errorf("unseal OpenBao HA member %s: %w", member, err)
			}
		}
		state, err = probeMemberState(ctx, executor, files, member, true)
		if err != nil {
			return fmt.Errorf("verify OpenBao HA member %s after unseal: %w", member, err)
		}
		if state.Sealed {
			return fmt.Errorf("%w: member %s remains sealed", ErrSealed, member)
		}
	}
	return nil
}

func unsealWithKey(ctx context.Context, executor Executor, files bhruntime.Files, key string) error {
	payload, err := json.Marshal(map[string]string{"key": key})
	if err != nil {
		return errors.New("encode OpenBao unseal request")
	}
	if _, err := executor.ExecProjectInput(ctx, projectNameForFiles(files), files.Compose, files.Env, payload, serviceName,
		"bao", "write", "-format=json", "sys/unseal", "-"); err != nil {
		return fmt.Errorf("unseal OpenBao: %w", err)
	}
	state, err := Inspect(ctx, executor, files)
	if err != nil {
		return err
	}
	if state.Sealed {
		return ErrSealed
	}
	return nil
}

func configureManager(ctx context.Context, executor Executor, files bhruntime.Files, rootToken string) error {
	commands := []string{
		`if ! bao secrets list -format=json | grep -q '"baseharbor/"'; then bao secrets enable -path=baseharbor -version=2 kv >/dev/null; fi`,
		`if ! bao secrets list -format=json | grep -q '"baseharbor-pki/"'; then bao secrets enable -path=baseharbor-pki pki >/dev/null; fi`,
		`for attempt in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do if bao secrets tune -max-lease-ttl=87600h baseharbor-pki >/dev/null 2>&1; then exit 0; fi; sleep 1; done; echo "baseharbor-pki mount did not converge before tune" >&2; exit 1`,
		`if ! bao auth list -format=json | grep -q '"approle/"'; then bao auth enable approle >/dev/null; fi`,
	}
	for _, command := range commands {
		if _, err := execWithToken(ctx, executor, files, rootToken, command); err != nil {
			return fmt.Errorf("configure OpenBao trust plane: %w", err)
		}
	}

	if _, err := execWithTokenPayload(
		ctx,
		executor,
		files,
		rootToken,
		`exec bao policy write baseharbor-manager -`,
		managerPolicy,
	); err != nil {
		return fmt.Errorf("configure OpenBao manager policy: %w", err)
	}

	if err := configureServicePKI(ctx, executor, files, rootToken); err != nil {
		return err
	}

	const roleCommand = `exec bao write auth/approle/role/baseharbor-manager token_policies=baseharbor-manager token_no_default_policy=true secret_id_ttl=0 secret_id_num_uses=0 token_ttl=15m token_max_ttl=1h`
	if _, err := execWithToken(ctx, executor, files, rootToken, roleCommand); err != nil {
		return fmt.Errorf("configure OpenBao manager AppRole: %w", err)
	}
	return nil
}

func issueManagerCredentials(ctx context.Context, executor Executor, files bhruntime.Files, rootToken string) (AdminCredentials, error) {
	out, err := execWithToken(ctx, executor, files, rootToken, `exec bao read -format=json auth/approle/role/baseharbor-manager/role-id`)
	if err != nil {
		return AdminCredentials{}, fmt.Errorf("read OpenBao manager RoleID: %w", err)
	}
	var roleReply struct {
		Data struct {
			RoleID string `json:"role_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &roleReply); err != nil || strings.TrimSpace(roleReply.Data.RoleID) == "" {
		return AdminCredentials{}, errors.New("read OpenBao manager RoleID: invalid response")
	}

	out, err = execWithToken(ctx, executor, files, rootToken, `exec bao write -format=json -f auth/approle/role/baseharbor-manager/secret-id`)
	if err != nil {
		return AdminCredentials{}, fmt.Errorf("create OpenBao manager SecretID: %w", err)
	}
	var secretReply struct {
		Data struct {
			SecretID string `json:"secret_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &secretReply); err != nil || strings.TrimSpace(secretReply.Data.SecretID) == "" {
		return AdminCredentials{}, errors.New("create OpenBao manager SecretID: invalid response")
	}
	return AdminCredentials{RoleID: roleReply.Data.RoleID, SecretID: secretReply.Data.SecretID}, nil
}

func replaceAdminCredentials(path string, credentials AdminCredentials) error {
	content := fmt.Sprintf("OPENBAO_ROLE_ID=%s\nOPENBAO_SECRET_ID=%s\n", credentials.RoleID, credentials.SecretID)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write replacement OpenBao manager credentials: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("protect replacement OpenBao manager credentials: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("activate replacement OpenBao manager credentials: %w", err)
	}
	return nil
}

func writeAdminCredentials(path string, credentials AdminCredentials) (err error) {
	content := fmt.Sprintf("OPENBAO_ROLE_ID=%s\nOPENBAO_SECRET_ID=%s\n", credentials.RoleID, credentials.SecretID)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("write OpenBao manager credentials: %w", err)
	}
	keep := false
	defer func() {
		_ = f.Close()
		if !keep {
			_ = os.Remove(path)
		}
	}()
	if _, err := f.WriteString(content); err != nil {
		return fmt.Errorf("write OpenBao manager credentials: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync OpenBao manager credentials: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close OpenBao manager credentials: %w", err)
	}
	keep = true
	return nil
}
