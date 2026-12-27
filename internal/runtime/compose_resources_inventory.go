package runtime

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

const (
	dockerComposeProjectLabel = "com.docker.compose.project"
	podmanComposeProjectLabel = "io.podman.compose.project"
)

// errProjectResourceMissingAfterList is issued only when every requested
// object is accounted for by a verified inspection row or an exact native
// missing-object diagnostic.
type errProjectResourceMissingAfterList struct {
	kind      string
	resources map[string]scopedProjectResource
}

func (e *errProjectResourceMissingAfterList) Error() string {
	names := make([]string, 0, len(e.resources))
	for name := range e.resources {
		names = append(names, name)
	}
	sort.Strings(names)
	return fmt.Sprintf("runtime %s resources disappeared after project-scoped listing: %s", e.kind, strings.Join(names, ", "))
}

func (e *errProjectResourceMissingAfterList) confirmAbsent(scoped []scopedProjectResource) error {
	ids := make(map[string]bool, len(e.resources))
	for _, resource := range e.resources {
		if resource.id != "" {
			ids[resource.id] = true
		}
	}
	for _, resource := range scoped {
		if _, sameName := e.resources[resource.name]; sameName || ids[resource.id] {
			return fmt.Errorf("%s reappeared with ID %q: %w", resource.name, resource.id, e)
		}
	}
	return nil
}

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
			listBaseArgs:    []string{"container", "ls", "-a", "--no-trunc"},
			listTemplate:    "{{.ID}}|{{.Names}}",
			listHasID:       true,
			inspectTemplate: `{{.Id}}|{{.Name}}|{{ index .Config.Labels "com.docker.compose.project" }}|{{ index .Config.Labels "io.podman.compose.project" }}`,
		},
		{
			kind:            "network",
			listBaseArgs:    []string{"network", "ls", "--no-trunc"},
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

// A volume has no runtime identity beyond its name. For containers and
// networks the full ID also has to agree between listing and inspection.
type scopedProjectResource struct {
	id      string
	name    string
	filters uint8
}

// ListOwnedProjectResources inventories containers, networks and volumes using
// both exact Compose label filters and a batched inspection per resource kind.
// An exact native missing-object result allows one complete read-only resample.
func (c Compose) ListOwnedProjectResources(ctx context.Context, project string) ([]ProjectResource, error) {
	if c.command == "" {
		return nil, ErrRuntimeNotFound
	}
	project = strings.TrimSpace(project)
	if project == "" {
		return nil, errors.New("project is required")
	}

	resources, err := c.collectOwnedProjectResources(ctx, project, nil)
	var missing *errProjectResourceMissingAfterList
	if errors.As(err, &missing) {
		return c.collectOwnedProjectResources(ctx, project, missing)
	}
	return resources, err
}

func (c Compose) collectOwnedProjectResources(ctx context.Context, project string, missing *errProjectResourceMissingAfterList) ([]ProjectResource, error) {
	var resources []ProjectResource
	for _, spec := range projectResourceInventorySpecs() {
		scoped, err := c.listScopedProjectResources(ctx, spec, project)
		if err != nil {
			return nil, fmt.Errorf("list %s resources for project %s: %w", spec.kind, project, err)
		}

		if missing != nil && spec.kind == missing.kind {
			if err := missing.confirmAbsent(scoped); err != nil {
				return nil, fmt.Errorf("resample %s resources for project %s: %w", spec.kind, project, err)
			}
		}

		owned, err := c.inspectScopedProjectResources(ctx, spec, project, scoped)
		if err != nil {
			return nil, fmt.Errorf("inspect %s resources for project %s: %w", spec.kind, project, err)
		}
		resources = append(resources, owned...)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sort.Slice(resources, func(i, j int) bool {
		if resources[i].Kind != resources[j].Kind {
			return resources[i].Kind < resources[j].Kind
		}
		return resources[i].Name < resources[j].Name
	})
	return resources, nil
}

func (c Compose) listScopedProjectResources(ctx context.Context, spec projectResourceInventorySpec, project string) ([]scopedProjectResource, error) {
	byName := map[string]scopedProjectResource{}
	namesByID := map[string]string{}
	for i, label := range []string{dockerComposeProjectLabel, podmanComposeProjectLabel} {
		filter := uint8(1 << i)
		args := append([]string{}, spec.listBaseArgs...)
		args = append(args, "--filter", "label="+label+"="+project, "--format", spec.listTemplate)
		listed, err := c.directOutput(ctx, args...)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, fmt.Errorf("filter %s: %w", label, err)
		}
		for _, line := range inventoryLines(listed) {
			resource, err := parseScopedProjectResourceListLine(spec, line)
			if err != nil {
				return nil, fmt.Errorf("filter %s: %w", label, err)
			}
			if previous, ok := byName[resource.name]; ok {
				if previous.id != resource.id {
					return nil, fmt.Errorf("conflicting listing IDs for %s", resource.name)
				}
				if previous.filters&filter != 0 {
					return nil, fmt.Errorf("duplicate listing for %s under %s", resource.name, label)
				}
				resource.filters = previous.filters
			}
			if spec.listHasID {
				if previous, ok := namesByID[resource.id]; ok && previous != resource.name {
					return nil, fmt.Errorf("conflicting listing names for ID %s", resource.id)
				}
				namesByID[resource.id] = resource.name
			}
			resource.filters |= filter
			byName[resource.name] = resource
		}
	}
	scoped := make([]scopedProjectResource, 0, len(byName))
	for _, resource := range byName {
		scoped = append(scoped, resource)
	}
	sort.Slice(scoped, func(i, j int) bool { return scoped[i].name < scoped[j].name })
	return scoped, nil
}

func inventoryLines(output string) []string {
	output = strings.TrimSuffix(output, "\n")
	if output == "" {
		return nil
	}
	return strings.Split(output, "\n")
}

func parseScopedProjectResourceListLine(spec projectResourceInventorySpec, line string) (scopedProjectResource, error) {
	var resource scopedProjectResource
	resource.name = line
	if spec.listHasID {
		id, name, ok := strings.Cut(line, "|")
		if !ok || !validScopedResourceID(id) {
			return scopedProjectResource{}, fmt.Errorf("malformed listing identity %q", line)
		}
		resource.id, resource.name = id, name
	}
	if spec.kind == "container" {
		var err error
		resource.name, err = scopedContainerListName(resource.name)
		if err != nil {
			return scopedProjectResource{}, err
		}
	}
	if !validScopedResourceName(resource.name) {
		return scopedProjectResource{}, fmt.Errorf("malformed listing name %q", line)
	}
	return resource, nil
}

// With --no-trunc, Docker includes legacy link paths alongside the primary
// name. A link path is not a container name and must not enter the inspect.
func scopedContainerListName(names string) (string, error) {
	var primary string
	for _, name := range strings.Split(names, ",") {
		parts := strings.Split(name, "/")
		for _, part := range parts {
			if !validScopedResourceName(part) {
				return "", fmt.Errorf("malformed container listing names %q", names)
			}
		}
		if len(parts) == 1 {
			if primary != "" {
				return "", fmt.Errorf("multiple primary container listing names %q", names)
			}
			primary = name
		}
	}
	if primary == "" {
		return "", fmt.Errorf("missing primary container listing name in %q", names)
	}
	return primary, nil
}

func validScopedResourceID(id string) bool {
	return len(id) == 64 && strings.IndexFunc(id, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) < 0
}

func validScopedResourceName(name string) bool {
	return name != "" && !strings.HasPrefix(name, "-") &&
		strings.IndexFunc(name, func(r rune) bool {
			return r == '|' || unicode.IsSpace(r) || unicode.IsControl(r)
		}) < 0
}

func (c Compose) inspectScopedProjectResources(ctx context.Context, spec projectResourceInventorySpec, project string, scoped []scopedProjectResource) ([]ProjectResource, error) {
	if len(scoped) == 0 {
		return nil, nil
	}
	remaining := make(map[string]scopedProjectResource, len(scoped))
	args := []string{spec.kind, "inspect", "--format", spec.inspectTemplate}
	for _, resource := range scoped {
		remaining[resource.name] = resource
		args = append(args, resource.name)
	}

	output, inspectErr := c.directOutput(ctx, args...)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	owned := make([]ProjectResource, 0, len(scoped))
	seen := make(map[string]bool, len(scoped))
	for _, line := range inventoryLines(output) {
		resource, dockerOwner, podmanOwner, err := parseProjectResourceInspection(spec, line)
		if err != nil {
			return nil, err
		}
		if seen[resource.name] {
			return nil, fmt.Errorf("duplicate lines for %s", resource.name)
		}
		listed, found := remaining[resource.name]
		if !found {
			return nil, fmt.Errorf("unexpected resources: %s", resource.name)
		}
		if listed.id != resource.id {
			return nil, fmt.Errorf("%s identity %s replaced %s between listing and inspection", resource.name, resource.id, listed.id)
		}
		if err := validateProjectResourceOwner(project, listed, dockerOwner, podmanOwner); err != nil {
			return nil, err
		}
		seen[resource.name] = true
		delete(remaining, resource.name)
		owned = append(owned, ProjectResource{Kind: spec.kind, Name: resource.name})
	}

	if inspectErr != nil {
		// directOutput prefixes the scrubbed stderr with the original command.
		// Classify the diagnostic alone so an argument can never match it.
		diagnostic, ok := strings.CutPrefix(inspectErr.Error(), "runtime "+strings.Join(args, " ")+": ")
		if ok && coversMissingProjectResources(spec.kind, diagnostic, remaining) {
			return nil, &errProjectResourceMissingAfterList{kind: spec.kind, resources: remaining}
		}
		return nil, inspectErr
	}
	if len(remaining) != 0 {
		return nil, fmt.Errorf("incomplete ownership inspection: received %d of %d requested rows", len(owned), len(scoped))
	}
	return owned, nil
}

func parseProjectResourceInspection(spec projectResourceInventorySpec, line string) (scopedProjectResource, string, string, error) {
	fields := strings.Split(line, "|")
	count := 3
	var resource scopedProjectResource
	if spec.listHasID {
		count++
	}
	if len(fields) != count {
		return scopedProjectResource{}, "", "", fmt.Errorf("malformed ownership line %q", line)
	}
	if spec.listHasID {
		resource.id, fields = fields[0], fields[1:]
		if !validScopedResourceID(resource.id) {
			return scopedProjectResource{}, "", "", fmt.Errorf("malformed inspection identity %q", resource.id)
		}
	}
	resource.name = fields[0]
	if spec.kind == "container" {
		resource.name = strings.TrimPrefix(resource.name, "/")
	}
	if !validScopedResourceName(resource.name) {
		return scopedProjectResource{}, "", "", fmt.Errorf("malformed inspection name %q", resource.name)
	}
	return resource, fields[1], fields[2], nil
}

func validateProjectResourceOwner(project string, listed scopedProjectResource, dockerOwner, podmanOwner string) error {
	var matched uint8
	for i, owner := range []string{dockerOwner, podmanOwner} {
		switch owner {
		case "", "<no value>":
		case project:
			matched |= 1 << i
		default:
			if dockerOwner == project || podmanOwner == project {
				return fmt.Errorf("%w: %s carries conflicting project labels", ErrResourceOwnership, listed.name)
			}
			return fmt.Errorf("%w: %s is not owned by project %s", ErrResourceOwnership, listed.name, project)
		}
	}
	if matched == 0 {
		return fmt.Errorf("%w: %s is not owned by project %s", ErrResourceOwnership, listed.name, project)
	}
	if matched != listed.filters {
		return fmt.Errorf("%w: %s project labels disagree with scoped listing filters", ErrResourceOwnership, listed.name)
	}
	return nil
}

// Match complete engine diagnostics to the exact names still missing from
// stdout. A missing row on success, unmatched diagnostic or additional error
// never establishes disappearance.
func coversMissingProjectResources(kind, diagnostic string, remaining map[string]scopedProjectResource) bool {
	lines := strings.Split(diagnostic, "\n")
	if len(remaining) == 0 || len(lines) != len(remaining) {
		return false
	}

	expected := make(map[string]string, 3*len(remaining))
	for name := range remaining {
		var docker, podman string
		switch kind {
		case "container":
			docker = "No such container: " + name
			podman = fmt.Sprintf("no such container %q", name)
		case "network":
			docker = "network " + name + " not found"
			podman = fmt.Sprintf("network %s: unable to find network with name or ID %s: network not found", name, name)
		case "volume":
			docker = "get " + name + ": no such volume"
			podman = "no such volume " + name
		default:
			return false
		}
		expected["Error response from daemon: "+docker] = name
		expected["Error: "+podman] = name
		expected[podman] = name // Podman prints subsidiary errors without the prefix.
	}
	seen := make(map[string]bool, len(remaining))
	for _, line := range lines {
		name, found := expected[line]
		if !found || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}
