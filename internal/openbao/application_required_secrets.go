package openbao

import (
	"context"
	"errors"
	"fmt"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// RequiredSecretStatus contains readiness metadata only. It never exposes the
// secret value that was read to prove usability. Generated is caller-supplied
// declaration metadata and is intentionally not inferred from the stored value.
type RequiredSecretStatus struct {
	Name      string
	Present   bool
	Usable    bool
	Generated bool
	Category  string
}

// CheckApplicationScopeAndRequiredSecrets proves scoped write, read and cleanup
// access and uses that same application login to check the required secrets.
func CheckApplicationScopeAndRequiredSecrets(ctx context.Context, executor Executor, files bhruntime.Files, identity ApplicationIdentity, credentialsPath string, required []string) ([]RequiredSecretStatus, error) {
	token, err := checkApplicationScope(ctx, executor, files, identity, credentialsPath)
	if err != nil || len(required) == 0 {
		return nil, err
	}
	if _, _, err := verifyCurrentApplicationScopeOwnership(ctx, executor, files, identity, false); err != nil {
		return nil, err
	}
	return inspectRequiredApplicationSecretsWithToken(ctx, executor, files, token, identity, required)
}

func InspectRequiredApplicationSecrets(ctx context.Context, executor Executor, files bhruntime.Files, identity ApplicationIdentity, credentialsPath string, required []string) ([]RequiredSecretStatus, error) {
	if len(required) == 0 {
		return nil, nil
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
	return inspectRequiredApplicationSecretsWithToken(ctx, executor, files, token, identity, required)
}

func inspectRequiredApplicationSecretsWithToken(ctx context.Context, executor Executor, files bhruntime.Files, token string, identity ApplicationIdentity, required []string) ([]RequiredSecretStatus, error) {
	keys, err := listApplicationSecretKeysWithToken(ctx, executor, files, token, identity)
	if err != nil {
		return nil, err
	}
	present := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		present[key] = struct{}{}
	}

	presentRequired := make([]string, 0, len(required))
	for _, name := range required {
		if _, ok := present[name]; ok {
			presentRequired = append(presentRequired, name)
		}
	}
	values, readErr := readApplicationSecretDocuments(ctx, executor, files, token, identity, presentRequired)
	if readErr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("read required application secrets: %w", readErr)
	}

	statuses := make([]RequiredSecretStatus, 0, len(required))
	for _, name := range required {
		status := RequiredSecretStatus{Name: name}
		if _, ok := present[name]; !ok {
			statuses = append(statuses, status)
			continue
		}
		status.Present = true
		document, usable := values[name]
		status.Usable = usable
		status.Category = document.Category
		statuses = append(statuses, status)
	}
	return statuses, nil
}

func RequireApplicationSecrets(statuses []RequiredSecretStatus) error {
	missing := make([]string, 0)
	unusable := make([]string, 0)
	for _, status := range statuses {
		switch {
		case !status.Present:
			missing = append(missing, status.Name)
		case !status.Usable:
			unusable = append(unusable, status.Name)
		}
	}
	if len(missing) == 0 && len(unusable) == 0 {
		return nil
	}
	if len(missing) > 0 && len(unusable) == 0 {
		return fmt.Errorf("required application secrets are missing: %v", missing)
	}
	if len(missing) == 0 {
		return fmt.Errorf("required application secrets are present but unusable: %v", unusable)
	}
	return errors.New("one or more required application secrets are missing or unusable")
}
