// Package shared holds error types and helpers that are referenced by several
// otherwise-isolated internal packages. It intentionally depends on nothing
// inside baseharbor so every lower-level package can import it without forming
// a cycle: internal/deployment, internal/capability, internal/hosttrust,
// internal/externalprovider, internal/runtime, internal/application,
// internal/serviceaccess, internal/devgateway and internal/exposure all live at
// different layers and must not import one another to raise a common typed
// version-mismatch verdict.
package shared

import (
	"errors"
	"fmt"
)

// VersionMismatch is the owner's fail-closed verdict on a retained state file
// that carries a state version other than the one this binary supports. It is
// the owner's decision to neither migrate nor discard the state, only to
// report exactly which direction the mismatch goes, so the CLI can tell the
// user what to do next instead of printing a directionless "unsupported
// version". Found is the version the file actually carried; Expected is the
// version this binary supports.
//
// Callers raise it with NewVersionMismatch, which carries the concrete state
// kind (for example "BaseHarbor config") so the message stays human-readable.
// The CLI recognises the family with IsVersionMismatch and routes it to the
// version error surface; anything that is not a VersionMismatch still falls
// through to the ordinary internal_error path.
type VersionMismatch struct {
	Kind     string
	Found    int
	Expected int
}

// NewVersionMismatch builds a VersionMismatch for the named state kind. found is
// the version the state file actually carried and expected is the version this
// binary supports. It panics on a negative version so a coding mistake that
// swaps the comparison direction fails loudly in tests instead of emitting a
// nonsense message.
func NewVersionMismatch(kind string, found, expected int) *VersionMismatch {
	if found < 0 || expected < 0 {
		panic("version mismatch carries a negative version")
	}
	return &VersionMismatch{Kind: kind, Found: found, Expected: expected}
}

// Error reports the direction of the mismatch and what to do next. It prints
// one of two messages: a state written by an older BaseHarbor points at the
// upgrade notes, a state written by a newer BaseHarbor points at running the
// newer release. Rollback is never presented as supported.
func (e *VersionMismatch) Error() string {
	if e == nil {
		return "state version mismatch"
	}
	kind := e.Kind
	if kind == "" {
		kind = "state"
	}
	if e.Found < e.Expected {
		return fmt.Sprintf(
			"%s version %d was written by an older BaseHarbor and is not supported by this release; the supported version is %d. See the upgrade notes for migrating this %s to version %d",
			kind, e.Found, e.Expected, kind, e.Expected)
	}
	return fmt.Sprintf(
		"%s version %d was written by a newer BaseHarbor and is not supported by this release; the supported version is %d. Run the newer BaseHarbor release that wrote version %d (rollback is unsupported).",
		kind, e.Found, e.Expected, e.Found)
}

// NextAction is the human-facing next step the CLI prints under the error. It
// mirrors the direction chosen in Error so callers need not branch on the
// found/expected comparison themselves.
func (e *VersionMismatch) NextAction() string {
	if e == nil {
		return ""
	}
	if e.Found < e.Expected {
		return fmt.Sprintf("Upgrade the %s to a release that writes version %d, or migrate the state using the upgrade notes, then retry.", e.Kind, e.Expected)
	}
	return fmt.Sprintf("Run the newer BaseHarbor release that wrote version %d to manage this %s (rollback is unsupported).", e.Found, e.Kind)
}

// VersionMismatchNextAction returns the next-action string for err when it (or
// any error in its chain) is a VersionMismatch, and "" otherwise. The classify
// layer uses it to thread the direction-aware next-action through to the CLI
// without importing the higher-level error type directly.
func VersionMismatchNextAction(err error) string {
	if err == nil {
		return ""
	}
	var mismatch *VersionMismatch
	if errors.As(err, &mismatch) {
		return mismatch.NextAction()
	}
	return ""
}

// IsVersionMismatch reports whether err (or any error in its chain) is the
// authoritative unsupported-state-version verdict, so callers can route the
// direction-aware message instead of a generic internal error.
func IsVersionMismatch(err error) bool {
	if err == nil {
		return false
	}
	var mismatch *VersionMismatch
	return errors.As(err, &mismatch)
}
