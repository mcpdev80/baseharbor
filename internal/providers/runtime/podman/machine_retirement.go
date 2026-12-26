package podman

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Run every ownership observation on the selected Linux guest. Read only a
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

func (p Provider) machineQuadletDefinition(ctx context.Context, path string) (machineQuadletDefinition, []byte, error) {
	const read = machineQuadletFileWitness + `
printf '%s/%s\n' "$dir_id" "$identity"
head -c 1048577 <&3
verify_witness
`
	out, err := p.executor.RunCommand(ctx, "/bin/sh", []string{"-ec", read, "baha-read-unit-owner", path}, nil, nil)
	if err != nil {
		var command *CommandError
		if errors.As(err, &command) && command.ExitCode == machineUnitMissingExitCode {
			return machineQuadletDefinition{}, nil, nil
		}
		return machineQuadletDefinition{}, nil, fmt.Errorf("observe Podman Machine unit owner: %w", err)
	}
	witness, data, ok := strings.Cut(out, "\n")
	if !ok || witness == "" || len(data) > 1<<20 {
		return machineQuadletDefinition{}, nil, ErrResourceOwnership
	}
	return machineQuadletDefinition{path: path, witness: witness, digest: sha256.Sum256([]byte(data))}, []byte(data), nil
}

func (p Provider) retireMachineQuadletContainers(ctx context.Context, project string, resources []ProjectResource) error {
	dir, err := p.executor.UnitDir()
	if err != nil {
		return err
	}
	definitions := make([]machineQuadletDefinition, 0, len(resources))
	units := []string{"stop"}
	for _, resource := range resources {
		path, service, err := quadletRetirementPath(dir, project, resource)
		if err != nil {
			return err
		}
		definition, data, err := p.machineQuadletDefinition(ctx, path)
		if err != nil {
			return err
		}
		if data == nil {
			continue
		}
		if err := verifyQuadletDefinitionOwner(data, project, service); err != nil {
			return err
		}
		definitions = append(definitions, definition)
		units = append(units, quadletUnitForFile(filepath.Base(path)))
	}
	if err := p.removeOwnedProjectResources(ctx, project, resources, false); err != nil {
		return err
	}
	for _, definition := range definitions {
		current, _, err := p.machineQuadletDefinition(ctx, definition.path)
		if err != nil || current != definition {
			return ErrResourceOwnership
		}
	}
	if len(definitions) > 0 {
		// Stop the known units even when the previous apply already removed
		// their containers. Keep files intact if systemd rejects the stop.
		if _, err := quadletSystemctlBlocking(ctx, nil, units...); err != nil {
			return err
		}
	}
	const remove = machineQuadletFileWitness + `
[ "$dir_id/$identity" = "$2" ] || exit 45
digest=$(sha256sum <&3)
[ "${digest%% *}" = "$3" ] && verify_witness || exit 45
rm -- "$unit"
`
	for _, definition := range definitions {
		_, err := p.executor.RunCommand(ctx, "/bin/sh", []string{"-ec", remove, "baha-retire-unit-owner", definition.path, definition.witness, fmt.Sprintf("%x", definition.digest)}, nil, nil)
		if err != nil {
			return fmt.Errorf("retire owned Podman Machine unit: %w", err)
		}
	}
	if len(resources) > 0 {
		_, err := quadletSystemctlBlocking(ctx, nil, "daemon-reload")
		return err
	}
	return nil
}
