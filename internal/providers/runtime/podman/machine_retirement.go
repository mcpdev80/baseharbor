package podman

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Run every ownership observation in the selected Linux runtime. Read only a
// bounded, regular owner definition and verify the actual open file through
// its descriptor. Return the parent and inode identity plus the exact bytes.
const machineQuadletFileWitness = `
unit=$1; dir=${unit%/*}
[ ! -L "$unit" ] || exit 45
[ -e "$unit" ] || exit 44
[ ! -L "$dir" ] && [ -d "$dir" ] && [ -f "$unit" ] || exit 45
uid=$(id -u)
[ "$(stat -c %u -- "$dir")" = "$uid" ] && [ "$(stat -c %u -- "$unit")" = "$uid" ] || exit 45
[ -z "$(find "$dir" -maxdepth 0 -perm /022 -print)" ] && [ -z "$(find "$unit" -maxdepth 0 -perm /022 -print)" ] || exit 45
[ "$(stat -c %h -- "$unit")" = 1 ] && [ "$(stat -c %s -- "$unit")" -le 1048576 ] || exit 45
dir_id=$(stat -c %d:%i -- "$dir")
identity=$(stat -c %d:%i -- "$unit")
exec 3< "$unit"
[ "$(stat -Lc %d:%i -- /proc/$$/fd/3)" = "$identity" ] || exit 45
verify_witness() {
	[ ! -L "$dir" ] && [ ! -L "$unit" ] &&
	[ "$(stat -c %d:%i -- "$dir")" = "$dir_id" ] &&
	[ "$(stat -c %d:%i -- "$unit")" = "$identity" ]
}
`

type machineQuadletDefinition struct {
	path, witness string
	digest        [32]byte
}

func (p Provider) retireMachineQuadletContainers(ctx context.Context, project string, resources []ProjectResource) error {
	dir, err := p.executor.UnitDir()
	if err != nil {
		return err
	}
	for _, resource := range resources {
		if _, _, err := quadletRetirementPath(dir, project, resource); err != nil {
			return err
		}
	}
	definitions, err := p.ownedQuadletDefinitions(ctx, project)
	if err != nil {
		return err
	}
	selected, err := selectMachineResourceDefinitions(project, definitions, resources)
	if err != nil {
		return err
	}
	if err := p.removeOwnedProjectResources(ctx, project, resources, false); err != nil {
		return err
	}
	var units []string
	for _, resource := range resources {
		if definition, ok := selected[resource]; ok {
			units = append(units, quadletUnitForFile(filepath.Base(definition.unit.path)))
		}
	}
	if len(units) > 0 {
		// Stop known units even when a previous apply already removed their
		// containers. Leave every associated file if systemd rejects stop.
		if _, err := quadletSystemctlBlocking(ctx, nil, append([]string{"stop"}, units...)...); err != nil {
			return err
		}
	}
	return p.removeSelectedMachineDefinitions(ctx, project, resources, selected, len(resources) > 0)
}

func (p Provider) removeMachineQuadletDefinition(ctx context.Context, definition machineQuadletDefinition) error {
	const remove = machineQuadletFileWitness + `
[ "$dir_id/$identity" = "$2" ] || exit 45
digest=$(sha256sum <&3)
[ "${digest%% *}" = "$3" ] && verify_witness || exit 45
rm -- "$unit"
`
	_, err := quadletExecutor(p.quadletContext(ctx)).RunCommand(ctx, "/bin/sh", []string{"-ec", remove, "baha-retire-unit-owner", definition.path, definition.witness, fmt.Sprintf("%x", definition.digest)}, nil, nil)
	if err != nil {
		var command *CommandError
		if errors.As(err, &command) && (command.ExitCode == machineUnitMissingExitCode || command.ExitCode == 45) {
			return fmt.Errorf("Podman Quadlet unit owner changed before removal: %w", ErrResourceOwnership)
		}
		return fmt.Errorf("retire owned Podman Quadlet unit: %w", err)
	}
	return nil
}

// machineResourceDefinition is a primary Quadlet unit and its ancillary files.
// The ancillary files can be removed only through the verified primary unit.
type machineResourceDefinition struct {
	resource   ProjectResource
	service    string
	unit       machineQuadletDefinition
	dependents []machineQuadletDefinition
}

func (d machineResourceDefinition) unitResource() ProjectResource {
	return ProjectResource{Kind: quadletUnitResourceKind, Name: filepath.Base(d.unit.path)}
}

type machineQuadletSnapshot struct {
	definition machineQuadletDefinition
	content    string
}

// machineQuadletSnapshots observes a directory in batches so an installation
// destroy can complete its read-only inventory inside the existing timeout.
func (p Provider) machineQuadletSnapshots(ctx context.Context, dir string, filenames []string) (map[string]machineQuadletSnapshot, error) {
	const readOne = machineQuadletFileWitness + `
printf '%s/%s\t' "$dir_id" "$identity"
head -c 1048577 <&3 | base64 -w0
verify_witness
`
	const readBatch = `reader=$1; shift
for unit do
	if output=$(/bin/sh -ec "$reader" baha-observe-unit "$unit"); then
		printf '%s\n' "$output"
	else
		status=$?
		[ "$status" = 44 ] || exit "$status"
		printf '%s\n' -
	fi
done
`
	out := make(map[string]machineQuadletSnapshot, len(filenames))
	for batch := range slices.Chunk(filenames, 16) {
		args := []string{"-ec", readBatch, "baha-observe-unit-files", readOne}
		for _, name := range batch {
			if name != filepath.Base(name) || name == "." || name == ".." {
				return nil, ErrResourceOwnership
			}
			args = append(args, filepath.Join(dir, name))
		}
		response, err := quadletExecutor(p.quadletContext(ctx)).RunCommand(ctx, "/bin/sh", args, nil, nil)
		if err != nil {
			return nil, fmt.Errorf("observe Podman Quadlet unit files: %w", err)
		}
		rows := strings.Split(strings.TrimSuffix(response, "\n"), "\n")
		if len(rows) != len(batch) {
			return nil, ErrResourceOwnership
		}
		for i, row := range rows {
			if row == "-" {
				continue
			}
			witness, encoded, ok := strings.Cut(row, "\t")
			data, err := base64.StdEncoding.DecodeString(encoded)
			if !ok || witness == "" || err != nil || len(data) > 1<<20 {
				return nil, ErrResourceOwnership
			}
			name := batch[i]
			out[name] = machineQuadletSnapshot{
				definition: machineQuadletDefinition{path: filepath.Join(dir, name), witness: witness, digest: sha256.Sum256(data)},
				content:    string(data),
			}
		}
	}
	return out, nil
}

func (p Provider) ownedQuadletDefinitions(ctx context.Context, project string) ([]machineResourceDefinition, error) {
	if project == "" || sanitizeQuadletName(project) != project {
		return nil, ErrResourceOwnership
	}
	dir, err := quadletExecutor(ctx).UnitDir()
	if err != nil {
		return nil, err
	}
	files, err := quadletInstalledProjectFiles(ctx, dir, project)
	if err != nil {
		return nil, err
	}
	var primary []string
	for _, name := range files {
		switch filepath.Ext(name) {
		case ".container", ".network", ".volume":
			primary = append(primary, name)
		}
	}
	snapshots, err := p.machineQuadletSnapshots(ctx, dir, primary)
	if err != nil {
		return nil, err
	}
	var definitions []machineResourceDefinition
	for _, name := range primary {
		snapshot, found := snapshots[name]
		if !found {
			continue
		}
		owner, err := machineResourceOwner(project, name, snapshot.content)
		if err != nil {
			return nil, err
		}
		if owner.resource.Kind == "" {
			continue
		}
		owner.unit = snapshot.definition
		definitions = append(definitions, owner)
	}
	var ancillary []string
	for _, definition := range definitions {
		if definition.service == "" {
			continue
		}
		name := filepath.Base(definition.unit.path)
		base := strings.TrimSuffix(name, ".container")
		content := snapshots[name].content
		if machineQuadletReferencesBuild(content, base) {
			ancillary = append(ancillary, base+".build")
		}
		if quadletDirectiveValue(content, "EnvironmentFile") == "./"+base+".env" {
			ancillary = append(ancillary, base+".env")
		}
	}
	dependents, err := p.machineQuadletSnapshots(ctx, dir, ancillary)
	if err != nil {
		return nil, err
	}
	for i := range definitions {
		definition := &definitions[i]
		if definition.service == "" {
			continue
		}
		base := strings.TrimSuffix(filepath.Base(definition.unit.path), ".container")
		for _, name := range []string{base + ".build", base + ".env"} {
			snapshot, found := dependents[name]
			if !found {
				continue
			}
			if strings.HasSuffix(name, ".build") &&
				(!machineQuadletDirectiveMatches(snapshot.content, "Description", "BaseHarbor Quadlet build for "+project+"/"+definition.service) ||
					!machineQuadletDirectiveMatches(snapshot.content, "ImageTag", "localhost/"+base+":quadlet")) {
				return nil, ErrResourceOwnership
			}
			definition.dependents = append(definition.dependents, snapshot.definition)
		}
	}
	return definitions, nil
}

// Starting a built service replaces Image=unit.build with the exact local
// image tag and Pull=never. Its original companion build unit remains owned
// by the same service through that stable image reference.
func machineQuadletReferencesBuild(content, base string) bool {
	return machineQuadletDirectiveMatches(content, "Image", base+".build") ||
		machineQuadletDirectiveMatches(content, "Image", "localhost/"+base+":quadlet") &&
			machineQuadletDirectiveMatches(content, "Pull", "never")
}

func machineQuadletDirectiveMatches(content, key, value string) bool {
	return quadletDirectiveValue(content, key) == value && strings.Count("\n"+content, "\n"+key+"=") == 1
}

func machineResourceOwner(project, filename, content string) (machineResourceDefinition, error) {
	ext := filepath.Ext(filename)
	kind, directive := "", ""
	switch ext {
	case ".container":
		kind, directive = "container", "ContainerName"
	case ".network":
		kind, directive = "network", "NetworkName"
	case ".volume":
		kind, directive = "volume", "VolumeName"
	default:
		return machineResourceDefinition{}, nil
	}
	lines := "\n" + content
	dockerLabel, podmanLabel := "\nLabel=com.docker.compose.project=", "\nLabel=io.podman.compose.project="
	if !strings.Contains(lines, dockerLabel+project+"\n") || !strings.Contains(lines, podmanLabel+project+"\n") {
		return machineResourceDefinition{}, nil
	}
	name := quadletDirectiveValue(content, directive)
	if name == "" || strings.Count(lines, "\n"+directive+"=") != 1 ||
		strings.Count(lines, dockerLabel) != 1 || strings.Count(lines, podmanLabel) != 1 {
		return machineResourceDefinition{}, ErrResourceOwnership
	}
	definition := machineResourceDefinition{resource: ProjectResource{Kind: kind, Name: name}}
	if kind == "container" {
		service, ok := strings.CutPrefix(quadletDirectiveValue(content, "Description"), "BaseHarbor Quadlet service "+project+"/")
		if !ok || service == "" || !machineIdentifier.MatchString(service) ||
			filename != project+"-"+sanitizeQuadletName(service)+ext {
			return machineResourceDefinition{}, ErrResourceOwnership
		}
		if err := verifyQuadletDefinitionOwnerWithName([]byte(content), project, service, name); err != nil {
			return machineResourceDefinition{}, err
		}
		definition.service = service
	} else if consolidatedProject(project) && filename != quadletResourceUnitBase(project, "", name)+ext {
		return machineResourceDefinition{}, ErrResourceOwnership
	}
	return definition, nil
}

func selectMachineResourceDefinitions(project string, definitions []machineResourceDefinition, wanted []ProjectResource) (map[ProjectResource]machineResourceDefinition, error) {
	selected := make(map[ProjectResource]machineResourceDefinition, len(wanted))
	for _, resource := range wanted {
		for _, definition := range definitions {
			ordinal := definition.service != "" && resource.Kind == "container" && resource.Name == project+"-"+definition.service+"-1"
			if resource != definition.resource && resource != definition.unitResource() && !ordinal {
				continue
			}
			if previous, found := selected[resource]; found && previous.unit != definition.unit {
				return nil, ErrResourceOwnership
			}
			selected[resource] = definition
		}
	}
	return selected, nil
}

func (p Provider) destroyOwnedQuadletProjectResources(ctx context.Context, project string, resources []ProjectResource) error {
	definitions, err := p.ownedQuadletDefinitions(ctx, project)
	if err != nil {
		return err
	}
	selected, err := selectMachineResourceDefinitions(project, definitions, resources)
	if err != nil {
		return err
	}
	units := make(map[string]string, len(selected))
	var native []ProjectResource
	var unitOnly []ProjectResource
	for _, resource := range resources {
		if resource.Kind != quadletUnitResourceKind {
			native = append(native, resource)
		} else if definition, ok := selected[resource]; ok {
			unitOnly = append(unitOnly, definition.resource)
		}
	}
	live, err := p.InspectProjectResources(ctx, project, unitOnly)
	if err != nil {
		return err
	}
	if len(live) != 0 {
		return fmt.Errorf("selected Podman boot definition now has a native resource: %w", ErrResourceOwnership)
	}
	for resource, definition := range selected {
		if resource.Kind == "container" {
			if p.machine == nil {
				if _, err := verifyLocalQuadletUnitOwner(ctx, definition.unit.path); err != nil {
					return err
				}
			}
			units[resource.Name] = quadletUnitForFile(filepath.Base(definition.unit.path))
		}
	}
	if err := p.removeOwnedProjectResourcesWithUnits(ctx, project, native, true, units); err != nil {
		return err
	}
	remaining, err := p.InspectProjectResources(ctx, project, native)
	if err != nil {
		return err
	}
	for _, resource := range remaining {
		if resource.Kind != "network" {
			return fmt.Errorf("verify destroyed Podman resource %s %s: %w", resource.Kind, resource.Name, ErrResourceOwnership)
		}
		delete(selected, resource)
	}
	return p.removeSelectedMachineDefinitions(ctx, project, resources, selected, len(resources) != 0)
}

func (p Provider) removeSelectedMachineDefinitions(ctx context.Context, project string, resources []ProjectResource, selected map[ProjectResource]machineResourceDefinition, reload bool) error {
	removed := map[string]bool{}
	for _, resource := range resources {
		definition, ok := selected[resource]
		if !ok || removed[definition.unit.path] {
			continue
		}
		if resource.Kind == quadletUnitResourceKind {
			live, err := p.InspectProjectResources(ctx, project, []ProjectResource{definition.resource})
			if err != nil {
				return err
			}
			if len(live) != 0 {
				return fmt.Errorf("selected Podman boot definition now has a native resource: %w", ErrResourceOwnership)
			}
		}
		if err := p.removeMachineResourceDefinition(ctx, definition); err != nil {
			return err
		}
		removed[definition.unit.path] = true
	}
	if reload {
		_, err := quadletSystemctlBlocking(ctx, nil, "daemon-reload")
		return err
	}
	return nil
}

func (p Provider) removeMachineResourceDefinition(ctx context.Context, definition machineResourceDefinition) error {
	// Verify all owner receipts before any file is lost. Keep the primary
	// receipt available for retry until every ancillary file is gone.
	files := append(slices.Clone(definition.dependents), definition.unit)
	names := make([]string, 0, len(files))
	for _, file := range files {
		names = append(names, filepath.Base(file.path))
	}
	current, err := p.machineQuadletSnapshots(ctx, filepath.Dir(definition.unit.path), names)
	if err != nil {
		return err
	}
	for i, file := range files {
		if current[names[i]].definition != file {
			return ErrResourceOwnership
		}
	}
	if p.machine == nil && definition.resource.Kind == "container" {
		if err := stopLocalQuadletOwner(ctx, definition.unit.path); err != nil {
			return err
		}
	}
	for _, file := range files {
		if err := p.removeMachineQuadletDefinition(ctx, file); err != nil {
			return err
		}
	}
	return nil
}

func stopLocalQuadletOwner(ctx context.Context, path string) error {
	loaded, err := verifyLocalQuadletUnitOwner(ctx, path)
	if err != nil || !loaded {
		return err
	}
	_, err = quadletSystemctlBlocking(ctx, nil, "stop", quadletUnitForFile(filepath.Base(path)))
	return err
}

func verifyLocalQuadletUnitOwner(ctx context.Context, path string) (bool, error) {
	unit := quadletUnitForFile(filepath.Base(path))
	properties, err := quadletSystemctlBlocking(ctx, nil, "show", "--property=LoadState", "--property=SourcePath", unit)
	if err != nil {
		return false, err
	}
	load := quadletDirectiveValue(properties, "LoadState")
	if load == "not-found" {
		return false, nil
	}
	if load != "loaded" || quadletDirectiveValue(properties, "SourcePath") != path {
		return false, fmt.Errorf("selected Podman service has a different boot definition: %w", ErrResourceOwnership)
	}
	return true, nil
}

// RemoveAbsentOwnedProjectUnitFiles closes a destroy attempt after all
// application modules have detached. A live resource or a foreign collision
// cannot be removed by this file-only sweep.
func (p Provider) RemoveAbsentOwnedProjectUnitFiles(ctx context.Context, project string) error {
	ctx = p.quadletContext(ctx)
	definitions, err := p.ownedQuadletDefinitions(ctx, project)
	if err != nil || len(definitions) == 0 {
		return err
	}
	resources := make([]ProjectResource, 0, len(definitions))
	for _, definition := range definitions {
		resources = append(resources, definition.resource)
	}
	selected, err := selectMachineResourceDefinitions(project, definitions, resources)
	if err != nil {
		return err
	}
	live, err := p.InspectProjectResources(ctx, project, resources)
	if err != nil {
		return err
	}
	for _, resource := range live {
		delete(selected, resource)
	}
	return p.removeSelectedMachineDefinitions(ctx, project, resources, selected, len(selected) != 0)
}
