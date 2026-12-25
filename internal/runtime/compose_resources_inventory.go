package runtime

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// This file holds the project-scoped runtime inventory: the label-filtered
// listing, batched ownership inspection, typed missing-after-list race and the
// bounded single resample behind Compose.ListOwnedProjectResources. It is kept
// separate from compose_resources.go, which owns realization, destruction and
// the broader runtime container views.

const (
	dockerComposeProjectLabel = "com.docker.compose.project"
	podmanComposeProjectLabel = "io.podman.compose.project"
)

// errProjectResourceMissingAfterList reports that a resource returned by the
// project-scoped listing disappeared before its ownership inspection
// completed. It is the only inventory inconsistency that permits a bounded,
// read-only resample of the complete inventory; every other inconsistency
// fails closed immediately.
type errProjectResourceMissingAfterList struct {
	kind string
	id   string
	name string
}

func (e *errProjectResourceMissingAfterList) Error() string {
	name := strings.TrimSpace(e.name)
	id := strings.TrimSpace(e.id)
	if name == "" && id == "" {
		return fmt.Sprintf("runtime %s resource disappeared after project-scoped listing", e.kind)
	}
	if name == "" {
		name = id
		id = ""
	}
	if id == "" || id == name {
		return fmt.Sprintf("runtime %s %s disappeared after project-scoped listing", e.kind, name)
	}
	return fmt.Sprintf("runtime %s %s (%s) disappeared after project-scoped listing", e.kind, name, id)
}

// projectResourceInventorySpec describes the project-scoped listing and the
// batched ownership inspection of one resource kind. The list template yields
// the native identity (container/network ID+Name; a volume's native identity
// is its name) and the inspect template appends both Compose project labels.
type projectResourceInventorySpec struct {
	kind            string
	listBaseArgs    []string
	listTemplate    string
	listHasID       bool
	inspectTemplate string
}

func projectResourceInventorySpecs() []projectResourceInventorySpec {
	return []projectResourceInventorySpec{
		{
			kind:            "container",
			listBaseArgs:    []string{"container", "ls", "-a"},
			listTemplate:    "{{.ID}}|{{.Names}}",
			listHasID:       true,
			inspectTemplate: `{{.Id}}|{{.Name}}|{{ index .Config.Labels "com.docker.compose.project" }}|{{ index .Config.Labels "io.podman.compose.project" }}`,
		},
		{
			kind:            "network",
			listBaseArgs:    []string{"network", "ls"},
			listTemplate:    "{{.ID}}|{{.Name}}",
			listHasID:       true,
			inspectTemplate: `{{.Id}}|{{.Name}}|{{ index .Labels "com.docker.compose.project" }}|{{ index .Labels "io.podman.compose.project" }}`,
		},
		{
			kind:            "volume",
			listBaseArgs:    []string{"volume", "ls"},
			listTemplate:    "{{.Name}}",
			inspectTemplate: `{{.Name}}|{{ index .Labels "com.docker.compose.project" }}|{{ index .Labels "io.podman.compose.project" }}`,
		},
	}
}

// scopedProjectResource is one native identity returned by the project-scoped
// listing. Volumes carry no runtime identity beyond their name.
type scopedProjectResource struct {
	id   string
	name string
}

// projectResourceInspection is one parsed ownership inspection line.
type projectResourceInspection struct {
	id          string
	name        string
	dockerOwner string
	podmanOwner string
	consumed    bool
}

// ListOwnedProjectResources inventories exactly the runtime resources owned
// by one Compose project. The listing is scoped to the project with separate
// label-filtered calls for both Compose ownership labels, unioned and
// deduplicated by native identity, so unrelated project churn can never enter
// the inventory. Only the scoped set is batch-inspected, and every extra,
// malformed, duplicate or replaced line, conflicting or foreign owner label,
// incomplete listing, context cancellation and runtime error fails closed.
// A typed missing-after-list race earns at most one bounded, read-only
// resample of the complete inventory with the same context. The race covers
// both detection channels: an inspected line that no longer appears in a
// successful batched inspection, and a non-zero batched inspection whose
// engine error reports that a scoped object is gone (verified against the
// real Docker and Podman CLIs; see scopedResourceMissingFromInspectError).
func (c Compose) ListOwnedProjectResources(ctx context.Context, project string) ([]ProjectResource, error) {
	if c.command == "" {
		return nil, ErrRuntimeNotFound
	}
	project = strings.TrimSpace(project)
	if project == "" {
		return nil, errors.New("project is required")
	}

	// One initial inventory plus at most one bounded resample. The resample
	// reruns the complete scoped listing and identity verification from
	// scratch; it is never a partial patch of the failed attempt.
	const maxInventoryAttempts = 2
	var lastErr error
	for attempt := 0; attempt < maxInventoryAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		resources, err := c.collectOwnedProjectResources(ctx, project)
		if err == nil {
			return resources, nil
		}
		var missing *errProjectResourceMissingAfterList
		if !errors.As(err, &missing) {
			return nil, err
		}
		lastErr = err
	}
	return nil, lastErr
}

func (c Compose) collectOwnedProjectResources(ctx context.Context, project string) ([]ProjectResource, error) {
	var resources []ProjectResource
	for _, spec := range projectResourceInventorySpecs() {
		scoped, err := c.listScopedProjectResources(ctx, spec, project)
		if err != nil {
			return nil, err
		}
		owned, err := c.inspectScopedProjectResources(ctx, spec, project, scoped)
		if err != nil {
			return nil, err
		}
		resources = append(resources, owned...)
	}
	sort.SliceStable(resources, func(i, j int) bool {
		if resources[i].Kind != resources[j].Kind {
			return resources[i].Kind < resources[j].Kind
		}
		return resources[i].Name < resources[j].Name
	})
	return resources, nil
}

// listScopedProjectResources lists exactly one resource kind scoped to the
// project with separate label-filtered calls for both Compose ownership
// labels and unions the results. A resource carrying both labels appears in
// both listings and collapses into one native identity. Unrelated resources
// are never listed; malformed or incomplete listings fail closed.
func (c Compose) listScopedProjectResources(ctx context.Context, spec projectResourceInventorySpec, project string) ([]scopedProjectResource, error) {
	seen := map[string]struct{}{}
	var scoped []scopedProjectResource
	for _, label := range []string{dockerComposeProjectLabel, podmanComposeProjectLabel} {
		args := append([]string{}, spec.listBaseArgs...)
		args = append(args, "--filter", "label="+label+"="+project, "--format", spec.listTemplate)
		listed, err := c.directOutput(ctx, args...)
		if err != nil {
			return nil, fmt.Errorf("list %s resources for project %s (%s): %w", spec.kind, project, label, err)
		}
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("list %s resources for project %s (%s): %w", spec.kind, project, label, err)
		}
		for _, line := range strings.Split(listed, "\n") {
			identity, err := parseScopedProjectResourceListLine(spec, line)
			if err != nil {
				return nil, fmt.Errorf("list %s resources for project %s (%s): %w", spec.kind, project, label, err)
			}
			if identity.name == "" {
				continue
			}
			key := identity.id + "\x00" + identity.name
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			scoped = append(scoped, identity)
		}
	}
	sort.Slice(scoped, func(i, j int) bool {
		if scoped[i].name != scoped[j].name {
			return scoped[i].name < scoped[j].name
		}
		return scoped[i].id < scoped[j].id
	})
	return scoped, nil
}

func parseScopedProjectResourceListLine(spec projectResourceInventorySpec, line string) (scopedProjectResource, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return scopedProjectResource{}, nil
	}
	if spec.listHasID {
		parts := strings.Split(trimmed, "|")
		if len(parts) != 2 {
			return scopedProjectResource{}, fmt.Errorf("malformed listing line %q", trimmed)
		}
		id := strings.TrimSpace(parts[0])
		name := strings.TrimSpace(parts[1])
		if !validScopedIdentityField(id) || !validScopedIdentityField(name) {
			return scopedProjectResource{}, fmt.Errorf("malformed listing line %q", trimmed)
		}
		return scopedProjectResource{id: id, name: name}, nil
	}
	if !validScopedIdentityField(trimmed) {
		return scopedProjectResource{}, fmt.Errorf("malformed listing line %q", trimmed)
	}
	return scopedProjectResource{name: trimmed}, nil
}

func validScopedIdentityField(value string) bool {
	return value != "" && value != "<no value>" && !strings.Contains(value, "|")
}

// inspectScopedProjectResources batch-inspects exactly the project-scoped set
// and verifies ownership fail-closed. A missing line, or a failed inspection
// whose engine error reports a gone scoped object, is reported as the typed
// missing-after-list race; extra, duplicate, malformed or replaced lines and
// conflicting or foreign owner labels fail closed without a resample.
func (c Compose) inspectScopedProjectResources(ctx context.Context, spec projectResourceInventorySpec, project string, scoped []scopedProjectResource) ([]ProjectResource, error) {
	if len(scoped) == 0 {
		return nil, nil
	}
	args := []string{spec.kind, "inspect", "--format", spec.inspectTemplate}
	for _, resource := range scoped {
		args = append(args, resource.name)
	}
	inspected, err := c.directOutput(ctx, args...)
	if err != nil {
		if missing := scopedResourceMissingFromInspectError(spec, err, scoped); missing != nil {
			return nil, missing
		}
		return nil, fmt.Errorf("inspect %s resources for project %s: %w", spec.kind, project, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("inspect %s resources for project %s: %w", spec.kind, project, err)
	}

	inspectedBy := map[string][]projectResourceInspection{}
	for _, line := range strings.Split(inspected, "\n") {
		inspection, err := parseProjectResourceInspection(spec, line)
		if err != nil {
			return nil, fmt.Errorf("inspect %s resources for project %s: %w", spec.kind, project, err)
		}
		if inspection == nil {
			continue
		}
		inspectedBy[inspection.name] = append(inspectedBy[inspection.name], *inspection)
	}

	owned := make([]ProjectResource, 0, len(scoped))
	for _, resource := range scoped {
		candidates := inspectedBy[resource.name]
		if len(candidates) == 0 {
			return nil, &errProjectResourceMissingAfterList{kind: spec.kind, id: resource.id, name: resource.name}
		}
		if len(candidates) > 1 {
			return nil, fmt.Errorf("inspect %s ownership for project %s returned duplicate lines for %s", spec.kind, project, resource.name)
		}
		inspection := &candidates[0]
		if inspection.consumed {
			return nil, fmt.Errorf("inspect %s ownership for project %s returned duplicate lines for %s", spec.kind, project, resource.name)
		}
		if spec.listHasID {
			if !validScopedIdentityField(inspection.id) {
				return nil, fmt.Errorf("inspect %s ownership for project %s returned a malformed identity for %s", spec.kind, project, resource.name)
			}
			if !strings.HasPrefix(inspection.id, resource.id) {
				return nil, fmt.Errorf("inspect %s ownership for project %s: %s identity %s replaced %s between listing and inspection", spec.kind, project, resource.name, inspection.id, resource.id)
			}
		}
		owner, conflicting := projectResourceOwner(inspection.dockerOwner, inspection.podmanOwner)
		if conflicting {
			return nil, fmt.Errorf("inspect %s ownership for project %s: %s carries conflicting project labels (%s=%q, %s=%q)", spec.kind, project, resource.name, dockerComposeProjectLabel, inspection.dockerOwner, podmanComposeProjectLabel, inspection.podmanOwner)
		}
		if owner != project {
			return nil, fmt.Errorf("%w: %s %s is not owned by project %s", ErrResourceOwnership, spec.kind, resource.name, project)
		}
		inspection.consumed = true
		owned = append(owned, ProjectResource{Kind: spec.kind, Name: resource.name})
	}
	var extra []string
	for name, candidates := range inspectedBy {
		for i := range candidates {
			if !candidates[i].consumed {
				extra = append(extra, name)
				break
			}
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		return nil, fmt.Errorf("inspect %s ownership for project %s returned unexpected resources: %s", spec.kind, project, strings.Join(extra, ", "))
	}
	return owned, nil
}

// scopedResourceMissingFromInspectError classifies a failed batched
// ownership inspection as the typed missing-after-list race. Verified against
// the real Docker and Podman CLIs: when a listed object disappears between
// the scoped listing and the batched inspection, Docker exits non-zero with
// "No such container: <name>", "network <name> not found" or
// "get <name>: no such volume"; Podman exits non-zero with
// `no such container "<name>"`, "no such volume <name>" or
// "network <name>: unable to find network ... network not found". Only these
// engine missing-object indicators for the inspected kind earn the bounded
// resample; permission, daemon, cancellation and unknown failures stay hard
// errors. The named resource is a best-effort diagnostic: the engine error
// normally quotes the missing name, and the longest matching scoped name wins
// so a prefix cannot shadow the actually missing resource.
func scopedResourceMissingFromInspectError(spec projectResourceInventorySpec, err error, scoped []scopedProjectResource) *errProjectResourceMissingAfterList {
	if err == nil {
		return nil
	}
	message := strings.ToLower(err.Error())
	if !inspectErrorIndicatesMissingKind(spec.kind, message) {
		return nil
	}
	bestName := ""
	bestID := ""
	for _, resource := range scoped {
		name := strings.ToLower(resource.name)
		if name == "" || !strings.Contains(message, name) {
			continue
		}
		if len(name) >= len(bestName) {
			bestName = resource.name
			bestID = resource.id
		}
	}
	return &errProjectResourceMissingAfterList{kind: spec.kind, id: bestID, name: bestName}
}

func inspectErrorIndicatesMissingKind(kind, lowerMessage string) bool {
	switch kind {
	case "container":
		return strings.Contains(lowerMessage, "no such container")
	case "network":
		// Docker: "network <name> not found". Podman: "network <name>: unable to
		// find network with name or ID <name>: network not found". Require the
		// word "network" so an unrelated "... not found" cannot earn a resample.
		return strings.Contains(lowerMessage, "network") &&
			(strings.Contains(lowerMessage, "not found") ||
				strings.Contains(lowerMessage, "no such network") ||
				strings.Contains(lowerMessage, "unable to find network"))
	case "volume":
		return strings.Contains(lowerMessage, "no such volume")
	}
	return false
}

func parseProjectResourceInspection(spec projectResourceInventorySpec, line string) (*projectResourceInspection, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, "|")
	var inspection projectResourceInspection
	if spec.listHasID {
		if len(parts) != 4 {
			return nil, fmt.Errorf("malformed ownership line %q", trimmed)
		}
		inspection.id = strings.TrimSpace(parts[0])
		inspection.name = strings.TrimPrefix(strings.TrimSpace(parts[1]), "/")
		inspection.dockerOwner = normalizeRuntimeOwnerLabel(parts[2])
		inspection.podmanOwner = normalizeRuntimeOwnerLabel(parts[3])
	} else {
		if len(parts) != 3 {
			return nil, fmt.Errorf("malformed ownership line %q", trimmed)
		}
		inspection.name = strings.TrimPrefix(strings.TrimSpace(parts[0]), "/")
		inspection.dockerOwner = normalizeRuntimeOwnerLabel(parts[1])
		inspection.podmanOwner = normalizeRuntimeOwnerLabel(parts[2])
	}
	if !validScopedIdentityField(inspection.name) || (spec.listHasID && !validScopedIdentityField(inspection.id)) {
		return nil, fmt.Errorf("malformed ownership line %q", trimmed)
	}
	return &inspection, nil
}

func normalizeRuntimeOwnerLabel(value string) string {
	value = strings.TrimSpace(value)
	if value == "<no value>" {
		return ""
	}
	return value
}

func projectResourceOwner(dockerOwner, podmanOwner string) (owner string, conflicting bool) {
	if dockerOwner != "" && podmanOwner != "" {
		if dockerOwner != podmanOwner {
			return "", true
		}
		return dockerOwner, false
	}
	if dockerOwner != "" {
		return dockerOwner, false
	}
	return podmanOwner, false
}
