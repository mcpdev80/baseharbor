// Package darwin provides the native macOS host adapter behind the
// internal/hostplatform shared contract.
//
// This file is the portable, host-independent core of the package. It keeps the
// package discoverable on every non-darwin host, so the shared contract and its
// unit tests can run on Linux and CI runners that have no macOS runtime. The
// macOS-specific realizations live in the build-tagged darwin sources and are
// exercised on a real macOS runner through the scoped darwin_host_tests job.
//
// The helpers here are free of any system dependency, so they compile on every
// host alongside the build-tagged darwin realizations without conflict.
package darwin

// darwinHostPrefix is the stable label prefix the darwin adapter attaches to a
// resolved identity when the native hardware platform identifier is
// unavailable. It is defined here, on every host, so the portable unit tests
// and the darwin sources agree on the provenance label without duplicating it.
const darwinHostPrefix = "darwin-host:"

// darwinHostSourceLabel returns the darwin observation source label for the
// given resource category. The darwin adapters qualify every measured
// observation with this label so callers can trace each value back to the
// macOS source that produced it.
func darwinHostSourceLabel(category string) string {
	return "darwin." + category
}

// darwinIdentityKind classifies a candidate darwin host identity.
type darwinIdentityKind int

const (
	// darwinIdentityNone means the candidate is empty or not a darwin identity.
	darwinIdentityNone darwinIdentityKind = iota
	// darwinIdentityHardware means the candidate is a hardware platform UUID.
	darwinIdentityHardware
	// darwinIdentityHostname means the candidate is the hostname-provenance
	// label the darwin adapter emits.
	darwinIdentityHostname
)

// classifyDarwinIdentity reports whether the supplied string is a plausible
// darwin host identity and, if so, which provenance it carries. It is a pure
// decision with no system dependency, so it validates resolved identities on
// every host without touching macOS.
func classifyDarwinIdentity(value string) darwinIdentityKind {
	if isDarwinHardwareIdentity(value) {
		return darwinIdentityHardware
	}
	if isDarwinHostnameIdentity(value) {
		return darwinIdentityHostname
	}
	return darwinIdentityNone
}

// isDarwinHardwareIdentity reports whether the candidate is a hardware platform
// UUID: 32 hex digits separated by four dashes in the 4-4-4-4-12 layout.
func isDarwinHardwareIdentity(value string) bool {
	limits := splitDarwinIdentityLengths("8-4-4-4-12")
	if len(limits) != 5 {
		return false
	}
	return matchesDarwinIdentityLengths(value, limits)
}

// isDarwinHostnameIdentity reports whether the candidate is the
// hostname-provenance label the darwin adapter emits: the fixed
// "darwin-host:" prefix followed by a lowercase, dash-and-digit hostname.
func isDarwinHostnameIdentity(value string) bool {
	const prefix = darwinHostPrefix
	if len(value) <= len(prefix) {
		return false
	}
	if value[:len(prefix)] != prefix {
		return false
	}
	host := value[len(prefix):]
	if !isDarwinHostnameSuffix(host) {
		return false
	}
	return true
}

// isDarwinHostnameSuffix reports whether the hostname suffix holds only the
// characters a lowercased host name is allowed to carry.
func isDarwinHostnameSuffix(host string) bool {
	if host == "" {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '-' || c == '_' || c == '.':
		default:
			return false
		}
	}
	return true
}

// splitDarwinIdentityLengths parses the "8-4-4-4-12" layout into the length of
// each dash-separated part without any platform import. Each part is a decimal
// digit count, so the layout "8-4-4-4-12" yields [8, 4, 4, 4, 12].
func splitDarwinIdentityLengths(layout string) []int {
	var limits []int
	cursor := 0
	for i := 0; i <= len(layout); i++ {
		if i == len(layout) || layout[i] == '-' {
			part := layout[cursor:i]
			limit := 0
			for j := 0; j < len(part); j++ {
				d := part[j] - '0'
				if d < 0 || d > 9 {
					return nil
				}
				limit = limit*10 + int(d)
			}
			limits = append(limits, limit)
			cursor = i + 1
		}
	}
	return limits
}

// matchesDarwinIdentityLengths reports whether the candidate has exactly the
// length for every part in the layout, with a hex digit in each part and a
// dash between neighbouring parts.
func matchesDarwinIdentityLengths(value string, limits []int) bool {
	// A nil result from the splitter means the layout was malformed.
	if limits == nil {
		return false
	}
	pos := 0
	for index, part := range limits {
		// Every part after the first is preceded by a dash in the UUID.
		if index > 0 {
			if pos >= len(value) || value[pos] != '-' {
				return false
			}
			pos++
		}
		if pos+part > len(value) {
			return false
		}
		for i := pos; i < pos+part; i++ {
			if !isHexDigit(value[i]) {
				return false
			}
		}
		pos += part
	}
	return pos == len(value)
}

// isHexDigit reports whether the byte is a lowercase hexadecimal digit. The
// hardware platform UUID is emitted in lowercase, so this mirrors the native
// source without uppercasing.
func isHexDigit(byte byte) bool {
	return (byte >= '0' && byte <= '9') || (byte >= 'a' && byte <= 'f')
}
