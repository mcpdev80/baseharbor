package deployment

import (
	"errors"
	"fmt"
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
// The destructive delete path is NOT re-implemented here. `baha env delete`
// reuses the already-merged env destroy lifecycle (CollectEnvironmentDestroyScope
// + applyAndRemoveEnvironmentIdentity) directly from the CLI layer, so there
// is exactly one destroy implementation and one audit seam.

// ErrEnvironmentNameUnchanged is returned by EditEnvironment when the requested
// rename is a no-op (the new name equals the current name). Callers treat this
// as success-without-change, not an error condition.
var ErrEnvironmentNameUnchanged = errors.New("environment name is unchanged")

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
	current, err := GetEnvironment(target, name)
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
	renamed, err := RenameEnvironment(target, name, newName)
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

// EnvironmentExists reports whether a (Target, environment) pair has a durable
// identity record. It is the presence check the wizards use for context
// resolution (associate an existing environment vs. create a new one).
func EnvironmentExists(target, name string) (bool, error) {
	return EnvironmentStateExists(target, name)
}
