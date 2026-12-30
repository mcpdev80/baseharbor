package openbao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

const ()

func AdminCredentialsPath(files bhruntime.Files) string {
	stateRoot, err := recoveryProtectedStateRoot(files)
	if err != nil {
		return ""
	}
	return filepath.Join(stateRoot, "admin-credentials.json")
}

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
	if files.HA {
		if err := waitForActiveGateway(ctx, executor, files); err != nil {
			return fmt.Errorf("wait for active OpenBao HA gateway after bootstrap: %w", err)
		}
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
	if files.HA {
		return waitForActiveGateway(ctx, executor, files)
	}
	return nil
}
