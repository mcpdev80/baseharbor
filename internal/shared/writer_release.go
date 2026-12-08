package shared

import (
	"fmt"
	"regexp"
	"strings"
)

// State writer-release stamping (0428-347): every retained versioned state
// file records the BaseHarbor release that wrote it, so a version-mismatch
// verdict can name the release an operator needs instead of only naming the
// mismatch direction. The running process registers its build version once at
// start; each store stamps it into the file it writes and each version gate
// reads the stamp back. Files written before the stamp existed, or by a build
// without a usable version, stay readable and are reported as "unrecorded" —
// a missing stamp never turns a gate into a rejection.

var (
	stateWriterRelease string
	stateWriterTag     = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)
)

// SetWriterRelease registers the binary's build version at process start.
// Values that are not a release tag (for example an unset development build)
// normalize to the empty string, and writers then omit the stamp instead of
// recording a misleading one.
func SetWriterRelease(buildVersion string) {
	stateWriterRelease = NormalizeWriterRelease(buildVersion)
}

// WriterRelease returns the normalized release stamp that state files written
// by this process record; it is empty when the build carries no usable
// version.
func WriterRelease() string {
	return stateWriterRelease
}

// NormalizeWriterRelease accepts a release tag with an optional leading "v"
// and returns it in "vX.Y.Z" form, or "" when the value is not a usable
// release tag.
func NormalizeWriterRelease(value string) string {
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, "v") {
		value = "v" + value
	}
	if len(value) > 80 || !stateWriterTag.MatchString(value) {
		return ""
	}
	return value
}

// StateWriterRelease names the release that wrote a retained state file: the
// normalized stamp the file carries, or "unrecorded" when it carries none or
// an unusable one.
func StateWriterRelease(storedWriter string) string {
	writer := NormalizeWriterRelease(storedWriter)
	if writer == "" {
		return "unrecorded"
	}
	return writer
}

// WithStateWriterRelease annotates a version-mismatch verdict with the
// release that wrote the state file. The wrapped error keeps its typed
// VersionMismatch identity for IsVersionMismatch and the classify layer; only
// the human-facing message gains the writer-release suffix.
func WithStateWriterRelease(err error, storedWriter string) error {
	return fmt.Errorf("%w (writer release: %s)", err, StateWriterRelease(storedWriter))
}
