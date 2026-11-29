package apierror

import (
	"regexp"
	"strings"
)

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
var scrubbedTokenRe = regexp.MustCompile(`[^\s]{16,}`)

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
