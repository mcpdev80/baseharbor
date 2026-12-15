package apierror

import (
	"sort"
	"strings"
)

// ScrubSecret redacts a leaked secret value from an external command message.
// It replaces every non-overlapping occurrence with the sentinel and trims the
// result when a nonempty secret was supplied.
//
// The compose runtime captures external stderr verbatim and embeds it into the
// Go error returned to the CLI. This defensive scrub is limited to that error
// path and does not change deliberate reveal output.
func ScrubSecret(message, secret string) string {
	return ScrubSecrets(message, secret)
}

// ScrubSecrets redacts each known secret value from an external command
// message. Empty values are ignored; when no nonempty value is supplied the
// original message is returned unchanged.
func ScrubSecrets(message string, secrets ...string) string {
	if message == "" {
		return message
	}
	ordered := append([]string(nil), secrets...)
	sort.SliceStable(ordered, func(i, j int) bool { return len(ordered[i]) > len(ordered[j]) })
	matched := false
	for _, secret := range ordered {
		if secret == "" {
			continue
		}
		matched = true
		message = strings.ReplaceAll(message, secret, "***")
	}
	if !matched {
		return message
	}
	return strings.TrimSpace(message)
}
