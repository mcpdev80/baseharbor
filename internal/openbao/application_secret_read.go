package openbao

import (
	"context"
	"errors"
	"fmt"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// GetApplicationSecret returns one application-scoped secret value. Callers
// must already be authorized for the owning application; OpenBao credentials
// further confine the read to that application's namespace.
func GetApplicationSecret(ctx context.Context, executor Executor, files bhruntime.Files, identity ApplicationIdentity, credentialsPath, key string) ([]byte, error) {
	value, _, err := GetApplicationSecretWithCategory(ctx, executor, files, identity, credentialsPath, key)
	return value, err
}

// GetApplicationSecretWithCategory reads the value and category from the same KV version.
func GetApplicationSecretWithCategory(ctx context.Context, executor Executor, files bhruntime.Files, identity ApplicationIdentity, credentialsPath, key string) ([]byte, string, error) {
	document, err := getApplicationSecretDocument(ctx, executor, files, identity, credentialsPath, key)
	if err != nil {
		return nil, "", err
	}
	return []byte(document.Value), document.Category, nil
}

func getApplicationSecretDocument(ctx context.Context, executor Executor, files bhruntime.Files, identity ApplicationIdentity, credentialsPath, key string) (applicationSecretDocument, error) {
	if err := validateApplicationSecretKey(key); err != nil {
		return applicationSecretDocument{}, err
	}
	if err := InspectApplicationScope(ctx, executor, files, identity, credentialsPath); err != nil {
		return applicationSecretDocument{}, err
	}
	credentials, err := loadApplicationCredentials(credentialsPath)
	if err != nil {
		return applicationSecretDocument{}, err
	}
	token, err := loginApplication(ctx, executor, files, credentials)
	if err != nil {
		return applicationSecretDocument{}, err
	}
	keys, err := listApplicationSecretKeysWithToken(ctx, executor, files, token, identity)
	if err != nil {
		return applicationSecretDocument{}, err
	}
	if !containsApplicationSecretKey(keys, key) {
		return applicationSecretDocument{}, ErrApplicationSecretNotFound
	}
	document, err := readApplicationSecretDocument(ctx, executor, files, token, applicationSecretKeyPath(identity, key))
	if err != nil {
		return applicationSecretDocument{}, errors.New("read application secret from OpenBao failed")
	}
	if len(document.Value) == 0 {
		return applicationSecretDocument{}, errors.New("application secret value is empty")
	}
	return document, nil
}

func GetApplicationSecrets(ctx context.Context, executor Executor, files bhruntime.Files, identity ApplicationIdentity, credentialsPath string, keys []string) (map[string][]byte, error) {
	values := make(map[string][]byte, len(keys))
	if len(keys) == 0 {
		return values, nil
	}
	for _, key := range keys {
		if err := validateApplicationSecretKey(key); err != nil {
			return nil, err
		}
	}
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
	available, err := listApplicationSecretKeysWithToken(ctx, executor, files, token, identity)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		if !containsApplicationSecretKey(available, key) {
			return nil, fmt.Errorf("%w: %s", ErrApplicationSecretNotFound, key)
		}
	}
	values, err = readApplicationSecretValues(ctx, executor, files, token, identity, keys)
	if err != nil {
		return nil, errors.New("read application secrets from OpenBao failed")
	}
	for _, key := range keys {
		if len(values[key]) == 0 {
			return nil, fmt.Errorf("application secret value is empty: %s", key)
		}
	}
	return values, nil
}
