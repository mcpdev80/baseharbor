package identityprovider

// keycloak_legacy_owner_state.go — the pre-scoping legacy Keycloak owner->
// project resolution the registration migration consults (card 0428-168,
// re-scoped by the 0428-078 review findings). The owner-state scan runs ONLY
// when the registry carries an application-scoped legacy entry, and the
// multi-environment ambiguity fail-closed rule is scoped to the affected
// legacy owner(s): a clean multi-environment deployment must never strand a
// registration (0428-078 review finding).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// legacyOwnersAmong keeps exactly the names the registry carries an
// application-scoped legacy Keycloak source for: the ambiguity fail-closed
// rule is scoped to the affected legacy owner(s), never to a clean
// multi-environment deployment (0428-078 review finding).
func (r *localKeycloakRealization) legacyOwnersAmong(names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	sources, err := observability.ListAll()
	if err != nil {
		return nil, err
	}
	legacy := map[string]struct{}{}
	for _, source := range sources {
		if source.ID == observability.LegacyKeycloakMetricsID && source.Provider == capability.ProviderKeycloak &&
			source.Scope == capability.ScopeApplication && strings.TrimSpace(source.OwnerApplication) != "" {
			legacy[source.OwnerApplication] = struct{}{}
		}
	}
	var owners []string
	for _, name := range names {
		owner := strings.TrimSpace(strings.SplitN(name, " ", 2)[0])
		if _, ok := legacy[owner]; ok {
			owners = append(owners, name)
		}
	}
	return owners, nil
}

// registryCarriesLegacyKeycloakEntry reports whether the registry carries an
// APPLICATION-SCOPED legacy Keycloak metrics entry - the state the
// pre-scoping migration is the ONLY consumer of. A plain registry read (no
// mutation): an unreadable registry is NOT "no legacy entry", so the state
// scan stays fail-closed rather than silently skipped.
func registryCarriesLegacyKeycloakEntry() bool {
	sources, err := observability.ListAll()
	if err != nil {
		return true
	}
	for _, source := range sources {
		if source.ID == observability.LegacyKeycloakMetricsID && source.Provider == capability.ProviderKeycloak &&
			source.Scope == capability.ScopeApplication {
			return true
		}
	}
	return false
}

// unresolvedLegacyOwners lists the applications that hold the unscoped legacy
// Keycloak source of record but resolve to NO project: not through the
// owner->project maps the migration consults, and not through their own
// record's anchor-bearing ID or runtime:// target (the ProjectFor routes that
// need no caller knowledge).
func (r *localKeycloakRealization) unresolvedLegacyOwners(maps []map[string]string) ([]string, error) {
	sources, err := observability.ListAll()
	if err != nil {
		return nil, err
	}
	var unresolved []string
	for _, source := range sources {
		if source.ID != observability.LegacyKeycloakMetricsID || source.Provider != capability.ProviderKeycloak {
			continue
		}
		if source.Scope != capability.ScopeApplication || strings.TrimSpace(source.OwnerApplication) == "" {
			continue
		}
		resolved := false
		for _, ownerProject := range maps {
			if project, ok := ownerProject[source.OwnerApplication]; ok && strings.TrimSpace(project) != "" {
				resolved = true
				break
			}
		}
		if !resolved && !legacyRecordAnchorsOwnProject(source, r.files.Project) {
			unresolved = append(unresolved, source.OwnerApplication)
		}
	}
	return unresolved, nil
}

// legacyRecordAnchorsOwnProject reports whether a legacy record carries its
// own anchor-bearing project — the route ProjectFor walks WITHOUT any
// owner->project map, reproduced here so the abort is deterministic and never
// depends on the caller's project.
func legacyRecordAnchorsOwnProject(source observability.SignalSource, callerProject string) bool {
	if project, ok := observability.ScopedIDProject(source.ID); ok && legacyProjectCarriesAnchor(project, source.OwnerApplication) {
		return true
	}
	target := strings.TrimPrefix(source.Target, "runtime://")
	if idx := strings.Index(target, "/"); idx >= 0 {
		target = target[:idx]
	}
	return legacyProjectCarriesAnchor(target, source.OwnerApplication)
}

func legacyProjectCarriesAnchor(project, application string) bool {
	if strings.TrimSpace(project) == "" {
		return false
	}
	return strings.Contains("-"+strings.ToLower(project)+"-", "-"+strings.ToLower(application)+"-")
}

// legacyLiteralOwners collects owner->canonical identity project for every
// application holding the unscoped legacy Keycloak source whose own record
// anchors its environment: a scoped ID "keycloak:<project>:<service>" or a
// runtime:// Target whose project grammar carries the owner anchor, with the
// environment as the trailing token after the anchor. This is the ONLY safe
// environment source; an anchorless record is NOT mapped here so the
// fail-closed check in unresolvedLegacyOwners aborts (card 0428-078).
func legacyLiteralOwners(namespace string) (map[string]string, error) {
	sources, err := observability.ListAll()
	if err != nil {
		return nil, err
	}
	owners := map[string]string{}
	for _, source := range sources {
		if source.ID != observability.LegacyKeycloakMetricsID || source.Provider != capability.ProviderKeycloak {
			continue
		}
		if source.Scope != capability.ScopeApplication || strings.TrimSpace(source.OwnerApplication) == "" {
			continue
		}
		environment, ok := legacyRecordEnvironment(source)
		if !ok {
			continue // no derivable environment: leave unresolved, fail closed below
		}
		owners[source.OwnerApplication] = bhruntime.ApplicationProjectName(namespace, source.OwnerApplication+"-identity", environment)
	}
	if len(owners) == 0 {
		return nil, nil
	}
	return owners, nil
}

// legacyRecordEnvironment derives the deployment environment of a legacy
// Keycloak source from the record's OWN data only (scoped ID or runtime://
// Target project grammar, anchored on the owner token); false when no anchor
// exists, so the caller leaves the owner unresolved instead of guessing.
func legacyRecordEnvironment(source observability.SignalSource) (string, bool) {
	application := strings.ToLower(strings.TrimSpace(source.OwnerApplication))
	if application == "" {
		return "", false
	}
	if project, ok := observability.ScopedIDProject(source.ID); ok {
		if env, ok := legacyProjectEnvironment(project, application); ok {
			return env, true
		}
	}
	if target, _, ok := observability.ParseRuntimeTarget(source.Target); ok {
		if env, ok := legacyProjectEnvironment(target, application); ok {
			return env, true
		}
	}
	return "", false
}

// legacyProjectEnvironment isolates the deployment environment of a canonical
// project name anchored on the owner token: the environment is the remainder
// after the owner anchor. An anchorless name or a non-plain remainder fails
// closed.
func legacyProjectEnvironment(project, application string) (string, bool) {
	project = strings.ToLower(strings.TrimSpace(project))
	anchor := "-" + strings.ToLower(application) + "-"
	idx := strings.Index(project, anchor)
	if idx < 0 {
		return "", false
	}
	rest := strings.Trim(project[idx+len(anchor):], "-")
	// A remainder carrying a further hyphen is the identity-token segment of
	// "bh-<target>-<app>-identity-<env>", not a plain environment: fail closed.
	if rest == "" || strings.Contains(rest, "-") {
		return "", false
	}
	return rest, true
}

// legacyMigrationProject names the canonical compose project an application
// placement's identity resource carries.
func legacyMigrationProject(namespace string, app application.Manifest, placement capability.ProviderPlacement, callerProject string) string {
	if placement.Scope != capability.ScopeApplication {
		return callerProject
	}
	// The canonical compose project of an app placement is the identity
	// project keycloakStateIdentity computes ("bh-<target>-<app>-identity
	// -<environment>").
	return bhruntime.ApplicationProjectName(namespace, app.Name+"-identity", app.Environment)
}

// ListKeycloakOwnerProjects recovers the owner->project map from the Keycloak
// state directories under dataDir: each application placement stores its
// manifest identity in "applications/<name>/<environment>", yielding the
// owner token and the EXACT environment of that placement. A directory the
// scan cannot read at all is no state (nil, nil); an application directory
// whose environment listing fails or carries no environment entry is a
// PARTIAL scan and errors (card 0428-168, r2 review blocker). An owner under
// MORE THAN ONE environment is NOT collapsed onto the last directory
// (envs[len-1] was the bug, card 0428-078), but it is no longer a whole-scan
// failure either: the ambiguous owner is reported through
// AmbiguousOwnerProjects, and the migration fails closed ONLY for an owner
// that actually holds the legacy source of record (0428-078 review finding):
// a multi-environment owner with no legacy record is a clean multi-
// environment deployment the scan must not strand.
func ListKeycloakOwnerProjects(dataDir, namespace string) (projects map[string]string, ambiguous []string, err error) {
	root := filepath.Join(filepath.Clean(dataDir), "providers", "keycloak", "applications")
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	projects = map[string]string{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		envs, err := os.ReadDir(filepath.Join(root, name))
		if err != nil {
			return nil, nil, fmt.Errorf("keycloak owner state scan %s: %w", name, err)
		}
		if len(envs) == 0 {
			return nil, nil, fmt.Errorf("keycloak owner state scan %s: no environment directory under %s", name, root)
		}
		if len(envs) > 1 {
			names := make([]string, 0, len(envs))
			for _, entry := range envs {
				names = append(names, entry.Name())
			}
			ambiguous = append(ambiguous, fmt.Sprintf("%s (%d environments %q)", name, len(envs), strings.Join(names, ", ")))
			continue
		}
		environment := envs[0].Name()
		projects[name] = bhruntime.ApplicationProjectName(namespace, name+"-identity", environment)
	}
	return projects, ambiguous, nil
}
