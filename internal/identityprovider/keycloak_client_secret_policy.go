package identityprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	baseHarborSecretRotationProfile = "baseharbor-client-secret-rotation"
	baseHarborSecretRotationPolicy  = "baseharbor-client-secret-rotation"
)

type keycloakClientProfilesRepresentation struct {
	Profiles []json.RawMessage `json:"profiles,omitempty"`
}

type keycloakClientPoliciesRepresentation struct {
	Policies []json.RawMessage `json:"policies,omitempty"`
}

func (a *keycloakAdmin) ensureClientSecretRotationPolicy(ctx context.Context, realm string, ownership map[string]string) error {
	profile := map[string]any{
		"name":        baseHarborSecretRotationProfile,
		"description": "BaseHarbor overlap-safe managed client secret rotation",
		"executors": []any{
			map[string]any{
				"executor": "secret-rotation",
				"configuration": map[string]any{
					"expiration-period":         int64(2592000),
					"rotated-expiration-period": int64(86400),
					"remaining-rotation-period": int64(0),
				},
			},
		},
	}
	if err := a.upsertClientPolicyObject(ctx, realm, ownership, "profiles", baseHarborSecretRotationProfile, profile); err != nil {
		return fmt.Errorf("reconcile Keycloak client-secret rotation profile: %w", err)
	}

	policy := map[string]any{
		"name":        baseHarborSecretRotationPolicy,
		"description": "Apply BaseHarbor client secret overlap to confidential clients in this managed realm",
		"enabled":     true,
		"conditions": []any{
			map[string]any{
				"condition": "client-access-type",
				"configuration": map[string]any{
					"type": []string{"confidential"},
				},
			},
		},
		"profiles": []string{baseHarborSecretRotationProfile},
	}
	if err := a.upsertClientPolicyObject(ctx, realm, ownership, "policies", baseHarborSecretRotationPolicy, policy); err != nil {
		return fmt.Errorf("reconcile Keycloak client-secret rotation policy: %w", err)
	}
	return nil
}

func (a *keycloakAdmin) upsertClientPolicyObject(ctx context.Context, realm string, ownership map[string]string, kind, managedName string, desired map[string]any) error {
	if kind != "profiles" && kind != "policies" {
		return fmt.Errorf("unsupported Keycloak client-policy object kind %q", kind)
	}
	desiredJSON, err := json.Marshal(desired)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	realmPath := "/admin/realms/" + url.PathEscape(realm)
	for attempt := 0; ; attempt++ {
		status, body, err := a.do(ctx, http.MethodGet, realmPath, nil)
		if err != nil {
			return err
		}
		var current keycloakRealm
		if status != http.StatusOK || json.Unmarshal([]byte(body), &current) != nil || !current.Enabled || !keycloakRealmOwnedBy(current, ownership) {
			return fmt.Errorf("verify managed Keycloak client-policy realm %q ownership", realm)
		}
		status, err = a.upsertClientPolicyObjectOnce(ctx, realmPath+"/client-policies/"+kind, kind, managedName, desiredJSON)
		// Keycloak can lose the database connection during a PUT. A single
		// fresh ownership and policy read detects an already-applied write and
		// preserves any other entries changed since the first read.
		if err == nil || status != http.StatusInternalServerError || attempt == 1 {
			return err
		}
	}
}

func (a *keycloakAdmin) upsertClientPolicyObjectOnce(ctx context.Context, path, kind, managedName string, desiredJSON []byte) (int, error) {
	status, body, err := a.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return 0, err
	}
	if status != http.StatusOK {
		return 0, fmt.Errorf("read Keycloak client %s: HTTP %d: %s", kind, status, body)
	}

	var existing []json.RawMessage
	switch kind {
	case "profiles":
		var representation keycloakClientProfilesRepresentation
		if err := json.Unmarshal([]byte(body), &representation); err != nil {
			return 0, fmt.Errorf("decode Keycloak client profiles: %w", err)
		}
		existing = representation.Profiles
	case "policies":
		var representation keycloakClientPoliciesRepresentation
		if err := json.Unmarshal([]byte(body), &representation); err != nil {
			return 0, fmt.Errorf("decode Keycloak client policies: %w", err)
		}
		existing = representation.Policies
	}

	out := make([]json.RawMessage, 0, len(existing)+1)
	replaced, changed := false, false
	for _, raw := range existing {
		var identity struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &identity); err != nil {
			return 0, fmt.Errorf("decode Keycloak client %s identity: %w", kind, err)
		}
		if strings.TrimSpace(identity.Name) == managedName {
			var current any
			if err := json.Unmarshal(raw, &current); err != nil {
				return 0, fmt.Errorf("decode managed Keycloak client %s: %w", kind, err)
			}
			currentJSON, err := json.Marshal(current)
			if err != nil {
				return 0, err
			}
			out = append(out, json.RawMessage(desiredJSON))
			replaced = true
			changed = changed || !bytes.Equal(currentJSON, desiredJSON)
			continue
		}
		out = append(out, raw)
	}
	if !replaced {
		out = append(out, json.RawMessage(desiredJSON))
	} else if !changed {
		return 0, nil
	}

	var payload any
	if kind == "profiles" {
		payload = keycloakClientProfilesRepresentation{Profiles: out}
	} else {
		payload = keycloakClientPoliciesRepresentation{Policies: out}
	}
	status, body, err = a.do(ctx, http.MethodPut, path, payload)
	if err != nil {
		return 0, err
	}
	if status != http.StatusOK && status != http.StatusNoContent {
		return status, fmt.Errorf("write Keycloak client %s: HTTP %d: %s", kind, status, body)
	}
	return status, nil
}
