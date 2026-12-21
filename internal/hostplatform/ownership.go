package hostplatform

import "strings"

// ValidatePlatformIdentity compares an observed platform identity with the
// expected binding. Callers must establish provenance before supplying the
// observed identity.
func ValidatePlatformIdentity(observed PlatformIdentity, expectedID string) error {
	var actualID string
	if observed != nil {
		actualID = observed.PlatformID()
	}

	var cause string
	switch {
	case strings.TrimSpace(expectedID) == "" || strings.TrimSpace(actualID) == "":
		cause = "platform ownership is unknown"
	case actualID != expectedID:
		cause = "platform identity mismatch"
	default:
		return nil
	}

	return NewUnsupported("endpoint.validate", cause,
		"verify the target binding and endpoint ownership",
		"reselect the intended endpoint and verify its provenance before retrying")
}
