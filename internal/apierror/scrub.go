package apierror

import "strings"

// ScrubSecret redacts a leaked secret value from an external command message so
// it can never become a user-facing error string. It replaces every
// non-overlapping occurrence of secret with the sentinel and trims the result.
//
// The compose runtime captures external stderr verbatim and embeds it into the
// Go error returned to the CLI. A dev-management password or provider token in
// that stream must not reach the terminal. This is a defensive scrub on the
// error path; it never touches the deliberate reveal seams (app connect
// masking, the dev credentials stdout reveal) which remain the F5 positive
// controls.
func ScrubSecret(message, secret string) string {
	if message == "" || secret == "" {
		return message
	}
	scrubbed := strings.ReplaceAll(message, secret, "***")
	return strings.TrimSpace(scrubbed)
}
