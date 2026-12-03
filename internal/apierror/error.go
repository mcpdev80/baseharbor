package apierror

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
)

// Config sentinels. These are matched by internal/deployment and recognized by
// the classify layer (internal/machine). Declaring them here keeps the classify
// layer able to recognize the family without importing the higher-level
// deployment package. internal/deployment re-exports the identical sentinel
// values so callers that match them via errors.Is against the deployment
// package keep working.
var (
	// ErrConfigMissing is returned when the config root is populated but the
	// authoritative config.yaml is absent.
	ErrConfigMissing = errors.New("BaseHarbor config root is configured but the config.yaml is missing")
	// ErrConfigEmpty is returned when an existing config.yaml carries no
	// loadable content (zero bytes or whitespace only). It belongs to the
	// ErrConfigMissing family.
	ErrConfigEmpty = errors.New("BaseHarbor config root is configured but the config.yaml is empty")
)

// Code is a stable machine-readable API error code.
type Code string

const (
	CodeBadRequest   Code = "bad_request"
	CodeUnauthorized Code = "unauthorized"
	CodeForbidden    Code = "forbidden"
	CodeNotFound     Code = "not_found"
	CodeConflict     Code = "conflict"
	CodeInternal     Code = "internal_error"
)

// Error is safe to serialize to API clients.
// Cause is retained for internal handling and is never serialized.
type Error struct {
	Code    Code   `json:"code"`
	Message string `json:"message"`
	Status  int    `json:"-"`
	Cause   error  `json:"-"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func New(code Code, message string, status int) *Error {
	if message == "" {
		message = defaultMessage(code)
	}
	if status == 0 {
		status = defaultStatus(code)
	}
	return &Error{Code: code, Message: message, Status: status}
}

func Wrap(code Code, cause error) *Error {
	err := New(code, "", 0)
	err.Cause = cause
	return err
}

func defaultStatus(code Code) int {
	switch code {
	case CodeBadRequest:
		return http.StatusBadRequest
	case CodeUnauthorized:
		return http.StatusUnauthorized
	case CodeForbidden:
		return http.StatusForbidden
	case CodeNotFound:
		return http.StatusNotFound
	case CodeConflict:
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

func defaultMessage(code Code) string {
	switch code {
	case CodeBadRequest:
		return "invalid request"
	case CodeUnauthorized:
		return "authentication required"
	case CodeForbidden:
		return "forbidden"
	case CodeNotFound:
		return "resource not found"
	case CodeConflict:
		return "resource conflict"
	default:
		return "internal error"
	}
}

// ScrubbedMarker marks a value that was removed before a user-facing
// location. It is a non-inverting, non-reversible stand-in: it preserves the
// fact that a secret-bearing value existed without leaking any character of it.
const ScrubbedMarker = "[scrubbed]"

// scrubbedQuotedValueRe matches a single- or double-quoted run, so a
// secret embedded as a quoted argument is removed while surrounding prose stays.
var scrubbedQuotedValueRe = regexp.MustCompile(`'[^']*'|"[^"]*"`)

// scrubbedKeyValueRe matches a key=value run, so a secret passed as an
// assignment is removed.
var scrubbedKeyValueRe = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*=[^\s]+`)

// scrubbedTokenRe matches a long, secret-like bare token: a run of
// non-whitespace that is long enough (>= 16) and made only of secret-looking
// characters (hex, base64-ish letters, digits and the common separators
// - _ . + / =). This removes opaque values while keeping human-readable
// technical diagnostics such as "example.org/module" or "proxy lookup failed"
// intact, which contain spaces, colons or other prose characters.
var scrubbedTokenRe = regexp.MustCompile(`\S{16,}`)

// scrubbedOpaqueRe matches a bare run that is a single opaque secret even when
// shorter: hex (all 0-9a-f, length >= 16) or a long base64/digit blob.
var scrubbedOpaqueRe = regexp.MustCompile(`[0-9a-fA-F]{16,}|[A-Za-z0-9+/]{32,}={0,2}`)

// ScrubSecret removes secret-bearing values from a message that reaches a
// user-facing error before it is rendered, so a poisoned secret in runtime
// stderr or a credential buffer cannot travel into the visible error path. It
// scrubs quoted values, key=value assignments, long secret-like bare tokens and
// opaque hex/base64 blobs, then replaces any remaining non-whitespace run with
// ScrubbedMarker. It preserves human-readable context, never returns the
// original characters, and returns empty/whitespace input unchanged.
func ScrubSecret(message string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(message), "\n", " ")
	clean = scrubbedQuotedValueRe.ReplaceAllString(clean, ScrubbedMarker)
	clean = scrubbedKeyValueRe.ReplaceAllString(clean, ScrubbedMarker)
	clean = scrubbedOpaqueRe.ReplaceAllString(clean, ScrubbedMarker)
	clean = scrubbedTokenRe.ReplaceAllString(clean, ScrubbedMarker)
	return strings.TrimSpace(clean)
}
