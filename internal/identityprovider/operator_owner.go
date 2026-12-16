package identityprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

const InitialOperatorGroup = "editor"

// EnsureInitialOperatorGroup binds the exact managed realm subject to the
// group that represents its already-persisted first tenant membership.
func EnsureInitialOperatorGroup(ctx context.Context, issuer serviceaccess.Issuer, dataDir, target, environment, verifiedIssuer, subject string) error {
	app := application.Manifest{
		Version: application.CurrentVersion, Name: "operator-access", Environment: environment,
		Services: application.Services{Identity: true},
	}
	files, err := EnsureKeycloakFilesAt(ctx, app, issuer, dataDir, target)
	if err != nil {
		return err
	}
	admin, err := operatorKeycloakAdmin(ctx, files)
	if err != nil {
		return err
	}
	realm := operatorRealm(environment)
	realmPath := "/admin/realms/" + url.PathEscape(realm)
	var current keycloakRealm
	if err := readInitialOperatorResource(ctx, admin, realmPath, &current); err != nil {
		return err
	}
	if !keycloakRealmOwnedBy(current, map[string]string{
		"baseharbor.owner": "baseharbor", "baseharbor.scope": "operator",
		"baseharbor.target": target, "baseharbor.environment": environment,
	}) || strings.TrimRight(current.Attributes["frontendUrl"], "/")+"/realms/"+realm != verifiedIssuer {
		return errors.New("initial operator issuer does not match the owned managed realm")
	}

	subjectPath := realmPath + "/users/" + url.PathEscape(subject)
	var user keycloakUser
	if err := readInitialOperatorResource(ctx, admin, subjectPath, &user); err != nil {
		return err
	}
	if subject == "" || user.ID != subject || !user.Enabled {
		return errors.New("verified initial operator is unavailable in the owned managed realm")
	}
	if err := ensureInitialOperatorGroupMapper(ctx, admin, realmPath, target, environment); err != nil {
		return err
	}
	groupID, err := initialOperatorGroupID(ctx, admin, realmPath)
	if err != nil {
		return err
	}
	status, _, err := admin.do(ctx, http.MethodPut, subjectPath+"/groups/"+url.PathEscape(groupID), nil)
	if err != nil || status != http.StatusNoContent {
		return fmt.Errorf("assign initial operator group: HTTP %d", status)
	}
	return nil
}

func readInitialOperatorResource(ctx context.Context, admin *keycloakAdmin, path string, result any) error {
	status, body, err := admin.do(ctx, http.MethodGet, path, nil)
	if err != nil || status != http.StatusOK {
		return fmt.Errorf("read managed operator realm resource: HTTP %d", status)
	}
	if err := json.Unmarshal([]byte(body), result); err != nil {
		return errors.New("invalid managed operator realm response")
	}
	return nil
}

func ensureInitialOperatorGroupMapper(ctx context.Context, admin *keycloakAdmin, realmPath, target, environment string) error {
	clientID := operatorClientID(environment)
	var clients []keycloakClient
	if err := readInitialOperatorResource(ctx, admin, realmPath+"/clients?clientId="+url.QueryEscape(clientID), &clients); err != nil {
		return err
	}
	if len(clients) != 1 || clients[0].ID == "" || clients[0].ClientID != clientID ||
		clients[0].Attributes["baseharbor.scope"] != "operator" ||
		clients[0].Attributes["baseharbor.target"] != target ||
		clients[0].Attributes["baseharbor.environment"] != environment {
		return errors.New("managed operator claim mapper requires the owned CLI client")
	}
	var mappers []keycloakProtocolMapper
	mappersPath := realmPath + "/clients/" + url.PathEscape(clients[0].ID) + "/protocol-mappers/models"
	if err := readInitialOperatorResource(ctx, admin, mappersPath, &mappers); err != nil {
		return err
	}
	desired := keycloakProtocolMapper{
		Name: "baseharbor-operator-groups", Protocol: "openid-connect", ProtocolMapper: "oidc-group-membership-mapper",
		Config: map[string]string{"claim.name": "groups", "full.path": "false", "id.token.claim": "true"},
	}
	for _, existing := range mappers {
		if existing.Name != desired.Name {
			continue
		}
		if existing.Protocol != desired.Protocol || existing.ProtocolMapper != desired.ProtocolMapper {
			return errors.New("managed operator group mapper has an unexpected provider")
		}
		for key, value := range desired.Config {
			if existing.Config[key] != value {
				return errors.New("managed operator group mapper has unexpected configuration")
			}
		}
		return nil
	}
	status, _, err := admin.do(ctx, http.MethodPost, mappersPath, desired)
	if err != nil || status != http.StatusCreated {
		return fmt.Errorf("create managed operator group mapper: HTTP %d", status)
	}
	return nil
}

func initialOperatorGroupID(ctx context.Context, admin *keycloakAdmin, realmPath string) (string, error) {
	type group struct {
		ID   string `json:"id,omitempty"`
		Name string `json:"name"`
		Path string `json:"path,omitempty"`
	}
	path := realmPath + "/groups"
	query := path + "?search=" + url.QueryEscape(InitialOperatorGroup) + "&exact=true"
	var groups []group
	if err := readInitialOperatorResource(ctx, admin, query, &groups); err != nil {
		return "", err
	}
	if len(groups) == 0 {
		status, _, err := admin.do(ctx, http.MethodPost, path, group{Name: InitialOperatorGroup})
		if err != nil || (status != http.StatusCreated && status != http.StatusConflict) {
			return "", fmt.Errorf("create managed operator group: HTTP %d", status)
		}
		if err := readInitialOperatorResource(ctx, admin, query, &groups); err != nil {
			return "", err
		}
	}
	if len(groups) != 1 || groups[0].ID == "" || groups[0].Name != InitialOperatorGroup || groups[0].Path != "/"+InitialOperatorGroup {
		return "", errors.New("could not resolve the unique root managed operator group")
	}
	return groups[0].ID, nil
}
