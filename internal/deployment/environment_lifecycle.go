package deployment

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/environment"
)

// Environment lifecycle operations for the wizard commands (0428-066).
//
// These are thin, brownfield-safe wrappers over the existing identity
// primitives (GetEnvironment, RenameEnvironment, EnvironmentStateExists).
// They add only the lifecycle semantics the CLI wizards need:
//
//   - CreateEnvironment: create-if-needed / brownfield-open (idempotent)
//   - EditEnvironment:   rename preserving the stable identity
//   - EnvironmentExists: presence check for the wizard's context resolution
//
// The destructive delete path is NOT re-implemented here. `baha env destroy`
// reuses the already-merged env destroy lifecycle (CollectEnvironmentDestroyScope
// + applyAndRemoveEnvironmentIdentity) directly from the CLI layer, so there
// is exactly one destroy implementation and one audit seam.

// ErrEnvironmentNameUnchanged is returned by EditEnvironment when the requested
// rename is a no-op (the new name equals the current name). Callers treat this
// as success-without-change, not an error condition.
var ErrEnvironmentNameUnchanged = errors.New("environment name is unchanged")

// ReadEnvironment loads and validates an existing environment identity without
// creating state when the requested identity does not exist.
func ReadEnvironment(target, name string) (EnvironmentRecord, error) {
	_, path, err := environmentStateRoot(target, name)
	if err != nil {
		return EnvironmentRecord{}, err
	}
	return readEnvironmentRecord(path, target, name)
}

// ListEnvironmentNames lists durable environment identities for the selected Target.
func ListEnvironmentNames(target string) ([]string, error) {
	root, err := environmentRegistryRoot(target)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() || environment.ValidateName(entry.Name()) != nil {
			continue
		}
		record, err := ReadEnvironment(target, entry.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		names = append(names, record.Name)
	}
	return names, nil
}

// CreateEnvironment creates a new environment identity if it does not exist,
// or returns the existing identity if the (Target, environment) pair already
// has one. It is idempotent and never overwrites an existing identity: a
// brownfield open reuses the historical UUID. This is the safe "create if
// needed" primitive the `baha env new` and `baha app setup env --create`
// wizards call.
func CreateEnvironment(target, name string) (EnvironmentRecord, error) {
	// GetEnvironment is idempotent by design: it allocates on first call and
	// returns the existing record on every subsequent call, converging on one
	// identity even under concurrent first-registration.
	return GetEnvironment(target, name)
}

// EditEnvironment renames an environment while preserving its stable identity.
// The environment ID is byte-identical before and after; only the mutable
// human-readable Name changes. If newName is empty or equals the current name,
// EditEnvironment returns the current record unchanged (ErrEnvironmentNameUnchanged
// is NOT returned for the empty case; it returns the current record).
//
// A rename is a metadata update on the single source of truth, never a
// recreate: the durable UUID is preserved (ADR 0017 durable-identity guarantee).
func EditEnvironment(target, name, newName string) (EnvironmentRecord, error) {
	current, err := ReadEnvironment(target, name)
	if err != nil {
		return EnvironmentRecord{}, err
	}
	newName = strings.TrimSpace(newName)
	if newName == "" {
		// Empty new name: no-op, return current identity.
		return current, nil
	}
	if newName == current.Name {
		return current, nil
	}
	// Validate the new name before mutating anything.
	if err := environment.ValidateName(newName); err != nil {
		return EnvironmentRecord{}, err
	}
	// RenameEnvironment moves the record and preserves the identity.
	renamed, err := renameEnvironment(target, name, newName, current.Identity)
	if err != nil {
		return EnvironmentRecord{}, err
	}
	// Guard: the identity must be byte-identical after rename. If it ever
	// differs, the rename invariant is broken and we must not report success.
	if renamed.Identity != current.Identity {
		return EnvironmentRecord{}, fmt.Errorf(
			"environment rename changed identity %s -> %s; rename must preserve identity",
			current.Identity, renamed.Identity,
		)
	}
	return renamed, nil
}

// EditEnvironmentWithOperatorAuth binds a rename to the observed identity and
// configuration owner. The former name's protection is retained for workloads
// still using that selector. A conflicting policy at the new name is preserved
// by refusing the rename.
func EditEnvironmentWithOperatorAuth(current EnvironmentRecord, newName string, expectedConfig []byte) (EnvironmentRecord, error) {
	if current.Identity == "" || strings.TrimSpace(current.Name) != current.Name || strings.TrimSpace(current.Target) != current.Target {
		return EnvironmentRecord{}, ErrEnvironmentBindingMismatch
	}
	newName = strings.TrimSpace(newName)
	return renameEnvironmentWithPreparation(current.Target, current.Name, newName, current.Identity, func() error {
		cfg, actual, err := LoadConfigForMutation()
		if err != nil {
			return err
		}
		if (actual == nil) != (expectedConfig == nil) || !bytes.Equal(actual, expectedConfig) {
			return ErrConfigurationChanged
		}
		target := cfg.Targets[current.Target]
		source, protected := target.OperatorAuth[current.Name]
		if !protected {
			return nil
		}
		if destination, exists := target.OperatorAuth[newName]; exists {
			if source.Provider != destination.Provider || source.Issuer != destination.Issuer ||
				source.ClientID != destination.ClientID || source.CallbackPort != destination.CallbackPort ||
				!slices.Equal(source.Scopes, destination.Scopes) {
				return fmt.Errorf("operator authentication settings differ for %q and %q", current.Name, newName)
			}
			return nil
		}
		target.OperatorAuth[newName] = source
		cfg.Targets[current.Target] = target
		return cfg.SaveExpected(expectedConfig)
	})
}

// EnvironmentExists reports whether a (Target, environment) pair has a durable
// identity record. It is the presence check the wizards use for context
// resolution (associate an existing environment vs. create a new one).
func EnvironmentExists(target, name string) (bool, error) {
	return EnvironmentStateExists(target, name)
}
