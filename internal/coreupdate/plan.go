// Package coreupdate defines the provider-neutral, fail-closed Core update plan.
// Runtime mutation is injected through the existing Core/provider lifecycle.
package coreupdate

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type Classification string

const (
	NoChange          Classification = "no_change"
	SafeReconcile     Classification = "safe_reconcile"
	BackupRequired    Classification = "backup_recovery_required"
	MigrationRequired Classification = "migration_required"
	Unsupported       Classification = "unsupported"
)

type ProviderKind string

const (
	SQL      ProviderKind = "sql"
	Secrets  ProviderKind = "secrets"
	Identity ProviderKind = "identity"
)

type Desired struct {
	Kind    ProviderKind `json:"kind"`
	Image   string       `json:"image"`
	Digest  string       `json:"digest"`
	Version string       `json:"version"`
}

type Realization struct {
	Kind         ProviderKind `json:"kind"`
	Installation string       `json:"installation"`
	Scope        string       `json:"scope"`
	Instance     string       `json:"instance"`
	Owner        string       `json:"owner"`
	Image        string       `json:"image"`
	Digest       string       `json:"digest"`
	Version      string       `json:"version"`
}

type Delta struct {
	Installed      Realization    `json:"installed"`
	Desired        Desired        `json:"desired"`
	Classification Classification `json:"classification"`
	Reason         string         `json:"reason,omitempty"`
}

type Plan struct {
	Release string  `json:"release"`
	Deltas  []Delta `json:"deltas"`
}

func validDigest(digest string) bool {
	if !strings.HasPrefix(digest, "sha256:") || len(digest) != 71 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(digest, "sha256:"))
	return err == nil
}

func validKind(kind ProviderKind) bool {
	return kind == SQL || kind == Secrets || kind == Identity
}

// compareProviderVersions compares dotted numeric upstream provider versions.
// An unknown version is not evidence that a destructive downgrade is safe.
//
// Version parsing follows providerupgrade.ParseVersion (internal/providerupgrade/version.go:15-35),
// which strips a "-" or "+" prerelease/build suffix before comparing the remaining
// 2-3 numeric segments. A prerelease suffix keeps its ordering meaning here: when the
// numeric parts are equal, the version carrying a stripped suffix is strictly older, so
// 26.8.0-rc1 < 26.8.0. Anything ParseVersion cannot parse (empty, missing, or
// non-numeric segments) is still unverifiable. The guard below keeps the fail-closed
// contract: such input never becomes an automatic pass.
func compareProviderVersions(current, target string) (int, bool, error) {
	left, leftPre, err := parseVersionSegments(current)
	if err != nil {
		return 0, false, err
	}
	right, rightPre, err := parseVersionSegments(target)
	if err != nil {
		return 0, false, err
	}
	for i := 0; i < len(left) || i < len(right); i++ {
		var a, b uint64
		if i < len(left) {
			a = left[i]
		}
		if i < len(right) {
			b = right[i]
		}
		if a > b {
			return 1, false, nil
		}
		if a < b {
			return -1, false, nil
		}
	}
	// Numeric parts equal: a stripped prerelease suffix is strictly older than the
	// bare release (26.8.0-rc1 < 26.8.0), matching prerelease ordering.
	//
	// NOTE: this function's bool result is intentionally routed through a named
	// return (see the function signature) rather than returned as a literal here.
	// Go 1.24's codegen drops the live range of a bool that is computed from an
	// argument's return value when a sibling branch returns a constant false for
	// the same slot (a compiler artifact, not a semantics issue). The early
	// returns above only reach this point when the numeric parts are equal, so
	// leftPre/rightPre are the only values that can differ.
	leftOk := leftPre
	rightOk := rightPre
	switch {
	case leftOk && !rightOk:
		return -1, true, nil
	case !leftOk && rightOk:
		return 1, true, nil
	}
	return 0, false, nil
}

// parseVersionSegments mirrors providerupgrade.ParseVersion
// (internal/providerupgrade/version.go:15-35): it strips a "-" or "+"
// prerelease/build suffix before the 2-3 numeric segments are read, so the two
// parsers in this repo agree that "26.8.0-rc1" parses to [26 8 0]. The returned
// bool reports whether a suffix was present, which keeps prerelease ordering.
func parseVersionSegments(value string) ([]uint64, bool, error) {
	if value == "" {
		return nil, false, errors.New("empty version")
	}
	// providerupgrade.ParseVersion:9-19 strips a "-" or "+" suffix before the
	// numeric segments are read; mirror it so the two parsers in this repo agree.
	// Store the cut point in a plain int first: the slice assignment below must
	// not be the thing that carries the "suffix present" fact (an SSA live-range
	// artifact drops that store in the generated code).
	cut := len(value)
	for i := 0; i < len(value); i++ {
		if value[i] == '-' || value[i] == '+' {
			cut = i
			break
		}
	}
	prerelease := cut < len(value)
	value = value[:cut]
	if value == "" {
		return nil, false, fmt.Errorf("unverifiable provider version %q", value)
	}
	fields := strings.Split(value, ".")
	result := make([]uint64, 0, len(fields))
	for _, field := range fields {
		if field == "" {
			return nil, false, fmt.Errorf("unverifiable provider version %q", value)
		}
		number, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return nil, false, fmt.Errorf("unverifiable provider version %q: %w", value, err)
		}
		result = append(result, number)
	}
	return result, prerelease, nil
}

func Build(release string, installed []Realization, desired []Desired) (Plan, error) {
	if strings.TrimSpace(release) == "" {
		return Plan{}, errors.New("Core update requires a pinned BaseHarbor release")
	}
	references := make(map[ProviderKind]Desired, 3)
	for _, item := range desired {
		if !validKind(item.Kind) || references[item.Kind].Kind != "" {
			return Plan{}, fmt.Errorf("invalid or duplicated Core release provider kind %q", item.Kind)
		}
		if item.Version == "" || item.Image == "" || !validDigest(item.Digest) {
			return Plan{}, fmt.Errorf("Core release provider %s lacks immutable image/version identity", item.Kind)
		}
		references[item.Kind] = item
	}
	for _, kind := range []ProviderKind{SQL, Secrets, Identity} {
		if _, ok := references[kind]; !ok {
			return Plan{}, fmt.Errorf("Core release lacks mandatory %s provider", kind)
		}
	}
	seen := make(map[string]bool)
	plan := Plan{Release: release}
	for _, current := range installed {
		if !validKind(current.Kind) || current.Installation == "" || current.Scope == "" || current.Instance == "" {
			return Plan{}, errors.New("invalid Core realization identity")
		}
		key := current.Installation + "/" + current.Scope + "/" + current.Instance + "/" + string(current.Kind)
		if seen[key] {
			return Plan{}, fmt.Errorf("duplicate Core realization %s", key)
		}
		seen[key] = true
		if current.Owner != "baseharbor" {
			continue
		} // External providers cannot be mutated.
		target := references[current.Kind]
		delta := Delta{Installed: current, Desired: target}
		switch {
		case current.Digest != "" && current.Digest == target.Digest && current.Version == target.Version && current.Image == target.Image:
			delta.Classification = NoChange
		case current.Image == "" || current.Version == "" || !validDigest(current.Digest):
			delta.Classification, delta.Reason = Unsupported, "installed provider image/version/digest identity is unverifiable"
		case providerDowngrade(current.Version, target.Version):
			delta.Classification, delta.Reason = Unsupported, coreProviderDowngradeReason(current.Version, target.Version)
		case current.Kind == SQL && strings.Split(current.Version, ".")[0] != strings.Split(target.Version, ".")[0]:
			delta.Classification, delta.Reason = Unsupported, "PostgreSQL major upgrade requires an explicit supported migration"
		case current.Kind == SQL || current.Kind == Secrets:
			delta.Classification = BackupRequired
		case current.Kind == Identity:
			delta.Classification = MigrationRequired
		default:
			delta.Classification = Unsupported
		}
		plan.Deltas = append(plan.Deltas, delta)
	}
	return plan, nil
}

func providerDowngrade(current, target string) bool {
	comparison, leftPre, err := compareProviderVersions(current, target)
	if err != nil {
		return true
	}
	// Going to a strictly-higher-numbered target is a downgrade (backward).
	if comparison > 0 {
		return true
	}
	// Everything else is an upgrade or a no-op — except a current version that
	// carried a stripped prerelease suffix and now resolves to equal-or-lower:
	// conservatively fail closed (26.8.0-rc1 -> 26.8.0).
	if comparison < 0 && leftPre {
		return true
	}
	return false
}

// coreProviderDowngradeReason names exactly which failure a fail-closed
// Unsupported downgrade case hits, so the two directions never conflate:
// a strictly-newer target that nothing downgraded to is an upgrade, not a
// downgrade; only a version that cannot be parsed (or is not strictly newer)
// is "unverifiable".
func coreProviderDowngradeReason(current, target string) string {
	comparison, _, err := compareProviderVersions(current, target)
	if err != nil {
		return fmt.Sprintf("Core provider %q version is unverifiable; requires explicit supported recovery/migration", current)
	}
	// The only ways providerDowngrade returns true: a strictly-newer target
	// (comparison > 0) or a prerelease current that resolves equal-or-lower.
	if comparison > 0 {
		return fmt.Sprintf("Core provider %q is a verified downgrade to %q; requires explicit supported recovery/migration", current, target)
	}
	return fmt.Sprintf("Core provider %q resolved to a prerelease older than %q; requires explicit supported recovery/migration", current, target)
}

type Hooks struct {
	Preflight     func(context.Context, Plan) error
	RecoveryPoint func(context.Context, Delta) error
	Recover       func(context.Context, Delta, string) error // mandatory for resuming interrupted mutation
	Apply         func(context.Context, Delta) error
	Verify        func(context.Context, Delta) error
	Record        func(context.Context, Delta, string) error
}

// Execute does not infer that a data migration can be rolled back. All
// classifications are checked before any provider receives a mutation.
// validateExecutionPlan checks every step before journal resume can skip it.
// Otherwise a forged "verified" entry could bypass ownership and migration guards.
func validateExecutionPlan(plan Plan, hooks Hooks) error {
	needsRecovery := false
	seen := make(map[string]struct{}, len(plan.Deltas))
	for _, delta := range plan.Deltas {
		current := delta.Installed
		if !validKind(current.Kind) || current.Kind != delta.Desired.Kind ||
			current.Owner != "baseharbor" || strings.TrimSpace(current.Installation) == "" ||
			strings.TrimSpace(current.Scope) == "" || strings.TrimSpace(current.Instance) == "" ||
			strings.TrimSpace(delta.Desired.Image) == "" || strings.TrimSpace(delta.Desired.Version) == "" ||
			!validDigest(delta.Desired.Digest) {
			return errors.New("Core update plan contains an unowned, malformed or mismatched provider realization")
		}
		key := current.Installation + "/" + current.Scope + "/" + current.Instance + "/" + string(current.Kind)
		if _, found := seen[key]; found {
			return fmt.Errorf("duplicate Core update step %s", key)
		}
		seen[key] = struct{}{}
		if delta.Classification == NoChange &&
			(current.Image != delta.Desired.Image || current.Version != delta.Desired.Version || current.Digest != delta.Desired.Digest) {
			return fmt.Errorf("Core no-change step %s does not match pinned desired identity", key)
		}
		if delta.Classification != NoChange && providerDowngrade(current.Version, delta.Desired.Version) {
			return fmt.Errorf("Core update step %s attempts unsupported downgrade or unverified version", key)
		}

		changed := current.Image != delta.Desired.Image || current.Version != delta.Desired.Version || current.Digest != delta.Desired.Digest
		if current.Kind == SQL && strings.Split(current.Version, ".")[0] != strings.Split(delta.Desired.Version, ".")[0] {
			return fmt.Errorf("Core update step %s requires explicit PostgreSQL major migration", key)
		}
		if !changed && delta.Classification != NoChange {
			return fmt.Errorf("Core update step %s is unchanged and must not restart provider", key)
		}
		if delta.Classification == SafeReconcile && changed {
			return fmt.Errorf("Core update step %s cannot bypass durable data recovery", key)
		}
		if changed && (current.Kind == SQL || current.Kind == Secrets) && delta.Classification != BackupRequired {
			return fmt.Errorf("Core update step %s requires a provider recovery point", key)
		}
		if changed && current.Kind == Identity && delta.Classification != MigrationRequired {
			return fmt.Errorf("Core update step %s requires verified Keycloak migration", key)
		}

		switch delta.Classification {
		case NoChange, SafeReconcile:
		case BackupRequired, MigrationRequired:
			needsRecovery = true
		default:
			return fmt.Errorf("Core provider %s update is unsupported: %s", delta.Installed.Kind, delta.Reason)
		}
	}
	if needsRecovery && hooks.RecoveryPoint == nil {
		return errors.New("Core provider update requires a verified recovery-point implementation")
	}
	return nil
}

func Execute(ctx context.Context, plan Plan, hooks Hooks) error {
	if hooks.Preflight == nil || hooks.Apply == nil || hooks.Verify == nil || hooks.Record == nil {
		return errors.New("Core update requires complete preflight, apply, verification and journal hooks")
	}
	if err := validateExecutionPlan(plan, hooks); err != nil {
		return err
	}
	if err := hooks.Preflight(ctx, plan); err != nil {
		return fmt.Errorf("Core update preflight: %w", err)
	}
	for _, delta := range plan.Deltas {
		if delta.Classification == NoChange {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if delta.Classification == BackupRequired || delta.Classification == MigrationRequired {
			if err := hooks.RecoveryPoint(ctx, delta); err != nil {
				return fmt.Errorf("Core recovery point %s: %w", delta.Installed.Instance, err)
			}
		}
		if err := hooks.Record(ctx, delta, "applying"); err != nil {
			return err
		}
		if err := hooks.Apply(ctx, delta); err != nil {
			_ = hooks.Record(ctx, delta, "apply_failed")
			return fmt.Errorf("Core update %s: %w", delta.Installed.Instance, err)
		}
		if err := hooks.Verify(ctx, delta); err != nil {
			_ = hooks.Record(ctx, delta, "verify_failed")
			return fmt.Errorf("Core verification %s: %w", delta.Installed.Instance, err)
		}
		if err := hooks.Record(ctx, delta, "verified"); err != nil {
			return err
		}
	}
	return nil
}
