package openbao

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

const (
	applicationSecretSentinel = "_baseharbor"
	maxApplicationSecretBytes = 1 << 20
)

var ErrApplicationSecretNotFound = errors.New("application secret does not exist")

func EnsureApplicationSecretNamespace(ctx context.Context, executor Executor, files bhruntime.Files, identity ApplicationIdentity, credentialsPath string) error {
	if err := InspectApplicationScope(ctx, executor, files, identity, credentialsPath); err != nil {
		return err
	}
	credentials, err := loadApplicationCredentials(credentialsPath)
	if err != nil {
		return err
	}
	token, err := loginApplication(ctx, executor, files, credentials)
	if err != nil {
		return err
	}

	path := applicationSecretKeyPath(identity, applicationSecretSentinel)
	out, readErr := execWithToken(ctx, executor, files, token, fmt.Sprintf(`exec bao kv get -field=value -mount=baseharbor %s`, path))
	if readErr == nil {
		if strings.TrimSpace(out) != "managed" {
			return errors.New("OpenBao application secret namespace marker has an unexpected value")
		}
		return nil
	}

	if _, err := execWithTokenInput(ctx, executor, files, token, fmt.Sprintf(`exec bao kv put -mount=baseharbor %s value=-`, path), []byte("managed")); err != nil {
		return errors.New("OpenBao application secret namespace could not be initialized")
	}
	out, err = execWithToken(ctx, executor, files, token, fmt.Sprintf(`exec bao kv get -field=value -mount=baseharbor %s`, path))
	if err != nil || strings.TrimSpace(out) != "managed" {
		return errors.New("OpenBao application secret namespace verification failed")
	}
	return nil
}

func SetApplicationSecret(ctx context.Context, executor Executor, files bhruntime.Files, identity ApplicationIdentity, credentialsPath, key string, value []byte) error {
	return SetApplicationSecretWithCategory(ctx, executor, files, identity, credentialsPath, key, value, "")
}

// SetApplicationSecretWithCategory stores the value and optional category in one KV version.
func SetApplicationSecretWithCategory(ctx context.Context, executor Executor, files bhruntime.Files, identity ApplicationIdentity, credentialsPath, key string, value []byte, category string) error {
	if err := validateApplicationSecretKey(key); err != nil {
		return err
	}
	if err := validateApplicationSecretPayload(value, category); err != nil {
		return err
	}
	if err := InspectApplicationScope(ctx, executor, files, identity, credentialsPath); err != nil {
		return err
	}
	credentials, err := loadApplicationCredentials(credentialsPath)
	if err != nil {
		return err
	}
	token, err := loginApplication(ctx, executor, files, credentials)
	if err != nil {
		return err
	}
	path := applicationSecretKeyPath(identity, key)
	command := fmt.Sprintf(`exec bao kv put -mount=baseharbor %s value=-`, path)
	input := value
	if category != "" {
		command = fmt.Sprintf(`exec bao kv put -mount=baseharbor %s -`, path)
		input, err = json.Marshal(applicationSecretDocument{Value: string(value), Category: category})
		if err != nil {
			return errors.New("encode protected application secret document")
		}
		defer clear(input)
	}
	if _, err := execWithTokenInput(ctx, executor, files, token, command, input); err != nil {
		return errors.New("write application secret to OpenBao failed")
	}
	document, err := readApplicationSecretDocument(ctx, executor, files, token, path)
	if err != nil {
		return errors.New("verify application secret after write failed")
	}
	if !bytes.Equal([]byte(document.Value), value) || document.Category != category {
		return errors.New("verify application secret after write failed: stored document differs from stdin payload")
	}
	return nil
}

func validateApplicationSecretPayload(value []byte, category string) error {
	if len(value) == 0 {
		return errors.New("application secret value must not be empty")
	}
	if len(value) > maxApplicationSecretBytes {
		return fmt.Errorf("application secret value exceeds the %d-byte limit", maxApplicationSecretBytes)
	}
	if !utf8.Valid(value) {
		return errors.New("application secret value must be valid UTF-8 text")
	}
	if !utf8.ValidString(category) || len(category) > maxApplicationSecretBytes-len(value) {
		return errors.New("application secret category must be UTF-8 and fit within the secret size limit")
	}
	if category != "" && strings.TrimSpace(category) == "" {
		return errors.New("application secret category must contain a label")
	}
	return nil
}

func ListApplicationSecretKeys(ctx context.Context, executor Executor, files bhruntime.Files, identity ApplicationIdentity, credentialsPath string) ([]string, error) {
	if err := InspectApplicationScope(ctx, executor, files, identity, credentialsPath); err != nil {
		return nil, err
	}
	credentials, err := loadApplicationCredentials(credentialsPath)
	if err != nil {
		return nil, err
	}
	token, err := loginApplication(ctx, executor, files, credentials)
	if err != nil {
		return nil, err
	}
	return listApplicationSecretKeysWithToken(ctx, executor, files, token, identity)
}

func DeleteApplicationSecret(ctx context.Context, executor Executor, files bhruntime.Files, identity ApplicationIdentity, credentialsPath, key string) error {
	if err := validateApplicationSecretKey(key); err != nil {
		return err
	}
	keys, err := ListApplicationSecretKeys(ctx, executor, files, identity, credentialsPath)
	if err != nil {
		return err
	}
	if !containsApplicationSecretKey(keys, key) {
		return ErrApplicationSecretNotFound
	}

	credentials, err := loadApplicationCredentials(credentialsPath)
	if err != nil {
		return err
	}
	token, err := loginApplication(ctx, executor, files, credentials)
	if err != nil {
		return err
	}
	path := applicationSecretKeyPath(identity, key)
	if _, err := execWithToken(ctx, executor, files, token, fmt.Sprintf(`exec bao kv metadata delete -mount=baseharbor %s`, path)); err != nil {
		return errors.New("delete application secret from OpenBao failed")
	}
	keys, err = listApplicationSecretKeysWithToken(ctx, executor, files, token, identity)
	if err != nil {
		return errors.New("verify application secret deletion failed")
	}
	if containsApplicationSecretKey(keys, key) {
		return errors.New("verify application secret deletion failed: key is still present")
	}
	return nil
}

func readApplicationSecretDocument(ctx context.Context, executor Executor, files bhruntime.Files, token, path string) (applicationSecretDocument, error) {
	out, err := execWithToken(ctx, executor, files, token, fmt.Sprintf(`exec bao kv get -format=json -mount=baseharbor %s`, path))
	if err != nil {
		return applicationSecretDocument{}, err
	}
	return decodeApplicationSecretDocument(out)
}

func readApplicationSecretValues(ctx context.Context, executor Executor, files bhruntime.Files, token string, identity ApplicationIdentity, keys []string) (map[string][]byte, error) {
	documents, err := readApplicationSecretDocuments(ctx, executor, files, token, identity, keys)
	if err != nil {
		return nil, err
	}
	values := make(map[string][]byte, len(documents))
	for key, document := range documents {
		values[key] = []byte(document.Value)
	}
	return values, nil
}

func readApplicationSecretDocuments(ctx context.Context, executor Executor, files bhruntime.Files, token string, identity ApplicationIdentity, keys []string) (map[string]applicationSecretDocument, error) {
	values := make(map[string]applicationSecretDocument, len(keys))
	if len(keys) == 0 {
		return values, nil
	}
	var script strings.Builder
	for _, key := range keys {
		if err := validateApplicationSecretKey(key); err != nil {
			return nil, err
		}
		path := applicationSecretKeyPath(identity, key)
		fmt.Fprintf(&script, "bao kv get -format=json -mount=baseharbor %s\nprintf '\\036'\n", path)
	}
	out, err := execWithToken(ctx, executor, files, token, script.String())
	if err != nil {
		return nil, err
	}
	parts := strings.Split(out, "\x1e")
	if len(parts) < len(keys) {
		return nil, errors.New("application secret batch read returned an incomplete response")
	}
	for i, key := range keys {
		value, err := decodeApplicationSecretDocument(parts[i])
		if err != nil {
			return nil, err
		}
		values[key] = value
	}
	return values, nil
}

type applicationSecretDocument struct {
	Value    string `json:"value"`
	Category string `json:"category,omitempty"`
}

func decodeApplicationSecretValue(out string) ([]byte, error) {
	document, err := decodeApplicationSecretDocument(out)
	if err != nil {
		return nil, err
	}
	return []byte(document.Value), nil
}

func decodeApplicationSecretDocument(out string) (applicationSecretDocument, error) {
	var reply struct {
		Data struct {
			Data applicationSecretDocument `json:"data"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &reply); err != nil {
		return applicationSecretDocument{}, errors.New("application secret read returned an invalid response")
	}
	return reply.Data.Data, nil
}

func listApplicationSecretKeysWithToken(ctx context.Context, executor Executor, files bhruntime.Files, token string, identity ApplicationIdentity) ([]string, error) {
	out, err := execWithToken(ctx, executor, files, token, fmt.Sprintf(`exec bao kv list -format=json -mount=baseharbor %s`, applicationSecretPath(identity)))
	if err != nil {
		return nil, errors.New("list application secrets failed; run 'baha app apply NAME' to reconcile the managed secret namespace")
	}
	return parseApplicationSecretKeyList(out)
}

func listApplicationSecretDocuments(ctx context.Context, executor Executor, files bhruntime.Files, token string, identity ApplicationIdentity) ([]string, error) {
	out, err := execWithToken(ctx, executor, files, token, fmt.Sprintf(`exec bao kv list -format=json -mount=baseharbor %s`, applicationSecretPath(identity)))
	return parseManagedApplicationSecretDocuments(out, err)
}

func parseManagedApplicationSecretDocuments(out string, commandErr error) ([]string, error) {
	if commandErr != nil {
		// OpenBao's CLI exits nonzero for an absent KV v2 namespace and emits
		// exactly {}. Treat this as an already-clean namespace while preserving
		// authorization, transport, and other command failures.
		if strings.TrimSpace(out) == "{}" {
			return []string{}, nil
		}
		return nil, fmt.Errorf("list managed OpenBao application secret documents failed: %w", commandErr)
	}
	var raw []string
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, errors.New("list managed OpenBao application secret documents returned an invalid response")
	}
	for _, key := range raw {
		if key == applicationSecretSentinel {
			continue
		}
		if err := validateApplicationSecretKey(key); err != nil {
			return nil, errors.New("managed OpenBao application secret namespace contains an unexpected entry")
		}
	}
	return raw, nil
}

func parseApplicationSecretKeyList(out string) ([]string, error) {
	var raw []string
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, errors.New("list application secrets returned an invalid response")
	}
	keys := make([]string, 0, len(raw))
	for _, key := range raw {
		if key == applicationSecretSentinel {
			continue
		}
		if err := validateApplicationSecretKey(key); err != nil {
			return nil, errors.New("application secret namespace contains an unexpected entry")
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, nil
}

func containsApplicationSecretKey(keys []string, wanted string) bool {
	for _, key := range keys {
		if key == wanted {
			return true
		}
	}
	return false
}

func validateApplicationSecretKey(key string) error {
	if key == "" {
		return errors.New("application secret key is required")
	}
	if len(key) > 128 {
		return errors.New("application secret key must be at most 128 characters")
	}
	if key == applicationSecretSentinel || strings.HasPrefix(key, "__baseharbor_") {
		return errors.New("application secret key uses a reserved BaseHarbor name")
	}
	for i, r := range key {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.') {
			return fmt.Errorf("invalid application secret key %q", key)
		}
		if i == 0 && (r == '-' || r == '.') {
			return fmt.Errorf("invalid application secret key %q", key)
		}
	}
	return nil
}

func applicationSecretKeyPath(identity ApplicationIdentity, key string) string {
	return applicationSecretPath(identity) + "/" + key
}

func execWithTokenInput(ctx context.Context, executor Executor, files bhruntime.Files, token, command string, payload []byte) (string, error) {
	const prefix = `IFS= read -r BAO_TOKEN
export BAO_TOKEN
`
	input := make([]byte, 0, len(token)+1+len(payload))
	input = append(input, token...)
	input = append(input, '\n')
	input = append(input, payload...)
	return executor.ExecProjectInput(ctx, projectNameForFiles(files), files.Compose, files.Env, input, serviceName, "sh", "-ceu", prefix+command)
}
