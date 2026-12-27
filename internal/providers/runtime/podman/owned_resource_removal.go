package podman

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

func (p PodmanProvider) DestroyOwnedProjectResources(ctx context.Context, project string, resources []ProjectResource) error {
	if len(resources) == 0 {
		return nil
	}
	return p.destroyOwnedQuadletProjectResources(p.quadletContext(ctx), project, resources)
}

const quadletUnitResourceKind = "quadlet-unit"

// ListProjectResourcesForDestroy includes verified boot owners even
// when their native objects are absent. On Linux, report a definition-only
// owner as a unit so consumers of the native inventory can inspect its objects.
func (p PodmanProvider) ListProjectResourcesForDestroy(ctx context.Context, project string) ([]ProjectResource, error) {
	resources, err := p.ListOwnedProjectResources(ctx, project)
	if err != nil {
		return resources, err
	}
	definitions, err := p.ownedQuadletDefinitions(p.quadletContext(ctx), project)
	if err != nil {
		return nil, err
	}
	if p.machine == nil {
		selected, err := selectMachineResourceDefinitions(project, definitions, resources)
		if err != nil {
			return nil, err
		}
		nativeUnits := make(map[string]bool, len(selected))
		for _, definition := range selected {
			nativeUnits[definition.unit.path] = true
		}
		for _, definition := range definitions {
			if !nativeUnits[definition.unit.path] {
				resources = append(resources, definition.unitResource())
			}
		}
		return resources, nil
	}
	inventory := make(map[ProjectResource]bool, len(resources))
	for _, resource := range resources {
		inventory[resource] = true
	}
	for _, definition := range definitions {
		if !inventory[definition.resource] {
			inventory[definition.resource] = true
			resources = append(resources, definition.resource)
		}
	}
	return resources, nil
}

// RetireOwnedProjectContainers stops owned Quadlet units and preserves all
// anonymous and named data volumes. It never passes a volume removal request.
func (p PodmanProvider) RetireOwnedProjectContainers(ctx context.Context, project string, resources []ProjectResource) error {
	ctx = p.quadletContext(ctx)
	if p.machine != nil {
		return p.retireMachineQuadletContainers(ctx, project, resources)
	}
	for _, resource := range resources {
		if resource.Kind != "container" {
			return errors.New("runtime retirement accepts only containers")
		}
	}
	dir, err := quadletUserUnitDir()
	if err != nil {
		return err
	}
	definitions, err := plannedQuadletRetirement(dir, project, resources)
	if err != nil {
		return err
	}
	for _, definition := range definitions {
		if err := verifyRetiredQuadletDefinition(definition); err != nil {
			return err
		}
	}
	if err := p.removeOwnedProjectResources(ctx, project, resources, false); err != nil {
		return err
	}
	if err := removeRetiredQuadletDefinitions(ctx, definitions); err != nil {
		return err
	}
	// Retry must clear an earlier generator cache even if the container and
	// its definition were already removed before daemon-reload failed.
	if len(resources) > 0 && len(definitions) == 0 {
		_, err = quadletSystemctlBlocking(ctx, nil, "daemon-reload")
		return err
	}
	return nil
}

func (p PodmanProvider) removeOwnedProjectResources(ctx context.Context, project string, resources []ProjectResource, deleteAnonymousVolumes bool) error {
	return p.removeOwnedProjectResourcesWithUnits(ctx, project, resources, deleteAnonymousVolumes, nil)
}

func (p PodmanProvider) removeOwnedProjectResourcesWithUnits(ctx context.Context, project string, resources []ProjectResource, deleteAnonymousVolumes bool, expectedUnits map[string]string) error {
	ctx = p.quadletContext(ctx)
	existing, err := p.InspectProjectResources(ctx, project, resources)
	if err != nil {
		return err
	}

	var containerUnits []string
	seenUnits := map[string]struct{}{}
	for _, resource := range existing {
		if resource.Kind != "container" {
			continue
		}
		actualName, exists, resolveErr := p.resolveOwnedContainerResourceName(ctx, project, resource.Name)
		if resolveErr != nil {
			return resolveErr
		}
		if !exists {
			continue
		}
		unitOut, inspectErr := p.DirectOutput(ctx,
			"container", "inspect", "--format",
			`{{ index .Config.Labels "PODMAN_SYSTEMD_UNIT" }}`,
			actualName,
		)
		if inspectErr != nil {
			return fmt.Errorf("inspect Quadlet unit for owned container %s: %w", resource.Name, inspectErr)
		}
		unit := podmanSystemdUnitLabel(unitOut)
		if unit == "" {
			continue
		}
		if expectedUnits != nil && expectedUnits[resource.Name] != unit {
			return errors.New("selected container claims an unverified Podman Quadlet service unit")
		}
		if !deleteAnonymousVolumes {
			expected := strings.TrimSuffix(resource.Name, "-1") + ".service"
			if unit != expected {
				return errors.New("selected container claims a foreign Quadlet service unit")
			}
		}
		if _, seen := seenUnits[unit]; seen {
			continue
		}
		seenUnits[unit] = struct{}{}
		containerUnits = append(containerUnits, unit)
	}
	sort.Strings(containerUnits)
	if len(containerUnits) > 0 {
		if _, stopErr := quadletSystemctlCombined(ctx, append([]string{"stop"}, containerUnits...)...); stopErr != nil {
			return fmt.Errorf("stop owned Quadlet services before resource removal for project %s: %w", project, stopErr)
		}
	}

	for _, kind := range []string{"container", "network", "volume"} {
		for _, resource := range existing {
			if resource.Kind != kind {
				continue
			}
			actualName := resource.Name
			if kind == "container" {
				resolvedName, exists, resolveErr := p.resolveOwnedContainerResourceName(ctx, project, resource.Name)
				if resolveErr != nil {
					return resolveErr
				}
				if !exists {
					continue
				}
				actualName = resolvedName
			}
			args := []string{kind, "rm", actualName}
			if kind == "container" {
				args = []string{"container", "rm", "-f"}
				if deleteAnonymousVolumes {
					args = append(args, "-v")
				}
				args = append(args, actualName)
			}
			if _, err := p.DirectOutput(ctx, args...); err != nil {
				if kind == "network" && podmanNetworkHasActiveConsumers(err) {
					continue
				}
				remaining, inspectErr := p.InspectProjectResources(ctx, project, []ProjectResource{resource})
				if inspectErr == nil && len(remaining) == 0 {
					continue
				}
				if inspectErr != nil {
					return fmt.Errorf("remove owned %s %s: %w (post-remove verification failed: %v)", kind, resource.Name, err, inspectErr)
				}
				return fmt.Errorf("remove owned %s %s: %w", kind, resource.Name, err)
			}
		}
	}
	return nil
}
