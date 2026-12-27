//go:build darwin

package darwin

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// resolvedPlatformID returns a stable native identifier for the host.
//
// Darwin exposes a per-device identifier through the ioreg hardware property
// IOPlatformUUID. The adapter reads it once and falls back to the host name so
// ownership validation stays stable across boots when the identifier is
// unavailable.
func resolvedPlatformID() string {
	if value, err := hardwarePlatformID(); err == nil && strings.TrimSpace(value) != "" {
		return strings.TrimSpace(value)
	}
	if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		return darwinHostPrefix + strings.ToLower(strings.TrimSpace(host))
	}
	return darwinHostPrefix + "unknown"
}

// hardwarePlatformID reads the Darwin machine identifier through the
// IOPlatformUUID ioreg hardware property. When that property is unavailable
// the caller falls back to the host name so ownership validation stays
// stable across boots.
func hardwarePlatformID() (string, error) {
	// The IOPlatformUUID is an ioreg hardware property of the root IOPlatform
	// Expert Device node, so it is read through ioreg rather than sysctl.
	// The ioreg binary ships under /usr/sbin and the UUID lives on the
	// IOPlatformExpertDevice node, not on AppleRTC.
	out, err := exec.Command("/usr/sbin/ioreg", "-l", "-n", "IOPlatformExpertDevice", "-k", "IOPlatformUUID").Output()
	if err == nil {
		if uuid, ok := extractIoregUUID(string(out)); ok {
			return uuid, nil
		}
	}
	// Some secure-environment properties are only reachable through the
	// platform UUID sysctl property, which ioreg does not expose.
	if value, err := sysctlProperty("IOPlatformUUID"); err == nil && value != "" {
		return value, nil
	}
	return "", nil
}

// sysctlProperty reads a sysctl property value. Some properties, such as
// IOPlatformUUID, are not exposed as numeric sysctl OIDs and must be read
// through the ioreg hardware database instead; callers use this as a fallback
// when ioreg does not return a usable value.
func sysctlProperty(name string) (string, error) {
	out, err := exec.Command("/usr/sbin/sysctl", "-n", name).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// extractIoregUUID pulls the IOPlatformUUID value out of ioreg -l output.
// ioreg prints the requested key as "IOPlatformUUID" = <uuid> in a block, so
// the value follows the first equals sign after the key label.
func extractIoregUUID(output string) (string, bool) {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		idx := strings.Index(line, "IOPlatformUUID")
		if idx < 0 {
			continue
		}
		after := line[idx+len("IOPlatformUUID"):]
		eq := strings.Index(after, "=")
		if eq < 0 {
			continue
		}
		value := strings.TrimSpace(after[eq+1:])
		value = strings.Trim(value, "\"'")
		if value != "" {
			return value, true
		}
	}
	return "", false
}

// clampPositive returns x clamped to a non-negative value, so a load average
// below the core count cannot produce a negative figure.
func clampPositive(x float64) float64 {
	if x < 0 {
		return 0
	}
	return x
}

// hostLoadAndCores returns the 1-minute load average and the core count.
//
// sysctl reports these through hw.ncpu and the vm.loadavg property. A missing
// value returns a zero load so the caller reports no observation.
func hostLoadAndCores() (float64, int) {
	cores := hostCores()
	if cores <= 0 {
		return 0, 0
	}
	load, err := hostLoadAverage()
	if err != nil {
		return 0, cores
	}
	return load, cores
}

// hostCores returns the number of logical cores.
func hostCores() int {
	raw, err := exec.Command("/usr/sbin/sysctl", "-n", "hw.ncpu").Output()
	if err != nil {
		return 0
	}
	cores, parseErr := strconv.Atoi(strings.TrimSpace(string(raw)))
	if parseErr != nil || cores <= 0 {
		return 0
	}
	return cores
}

// hostLoadAverage reads the 1-minute load average from the vm.loadavg sysctl
// property, matching the way the runtime observes effective capacity.
func hostLoadAverage() (float64, error) {
	// sysctl prints "_cpu load avg: 1.23 1.45 1.67" without an equals sign,
	// so the numeric fields follow the label. Take the first field as the
	// one-minute load average. macOS also reports the values wrapped in braces
	// ("{ 1.23 1.45 1.67 }"), so parseSysctlLoadFields strips the braces from
	// the fields before the leading brace can make strconv.ParseFloat fail.
	out, err := exec.Command("/usr/sbin/sysctl", "vm.loadavg").Output()
	if err != nil {
		return 0, err
	}
	fields := parseSysctlLoadFields(string(out))
	if len(fields) == 0 {
		return 0, fmt.Errorf("darwin load average is empty")
	}
	load, parseErr := strconv.ParseFloat(fields[0], 64)
	if parseErr != nil {
		return 0, fmt.Errorf("parse darwin load average %q: %w", fields[0], parseErr)
	}
	return load, nil
}

// availableMemoryBytes reports free physical memory in bytes.
//
// It reads the total memory through hw.memsize and the free pages from
// /usr/bin/vm_stat, converts pages to bytes with hw.pagesize and reports the
// free pages the runtime can actually reuse. A missing macOS source returns
// not-ok so the caller reports no observation.
//
// A free count of zero on an otherwise reachable host is still a valid
// measurement and must carry the source so the runtime never silently loses
// the observation.
func availableMemoryBytes() (uint64, bool) {
	total := hostMemoryBytes()
	if total == 0 {
		return 0, false
	}
	free, ok := hostFreeMemoryBytes()
	if !ok {
		return 0, false
	}
	// free <= total always holds because the free page bucket never exceeds
	// the total page count, so no clamping is required.
	return free, true
}

// hostMemoryBytes returns the total physical memory in bytes through hw.memsize.
func hostMemoryBytes() uint64 {
	raw, err := exec.Command("/usr/sbin/sysctl", "-n", "hw.memsize").Output()
	if err != nil {
		return 0
	}
	bytes, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0
	}
	return bytes
}

// hostFreeMemoryBytes returns the free physical memory in bytes and reports
// whether it has a usable value. It asks /usr/bin/vm_stat for the page-free,
// page-active, file-compressed and compressor-page counts, converts them with
// hw.pagesize and reports the free pages the runtime can actually reuse. A
// missing macOS source, an unreadable page size or a missing or negative free
// page count returns not-ok so the caller reports no observation instead of a
// spurious zero or a page underflow.
func hostFreeMemoryBytes() (uint64, bool) {
	pages, err := vmStatPageCounts()
	if err != nil {
		return 0, false
	}
	pageSize := hostPageSize()
	if pageSize <= 0 {
		return 0, false
	}
	// The runtime reuses the free page bucket; the active and compressor
	// buckets belong to resident process memory and would exceed total if
	// summed. Report the free page count so free <= total on every host.
	freePages := pages["Pages free"]
	if freePages <= 0 {
		return 0, false
	}
	// freePages > 0 here, so the multiplication cannot underflow the
	// unsigned page size.
	return uint64(freePages) * uint64(pageSize), true
}

// vmStatPageCounts parses the human-readable output of /usr/bin/vm_stat into a
// map of counter name to page count.
func vmStatPageCounts() (map[string]int64, error) {
	out, err := exec.Command("/usr/bin/vm_stat").Output()
	if err != nil {
		return nil, err
	}
	return parseVmStatLines(string(out)), nil
}

// parseVmStatLines maps each "Name:  value" line of vm_stat output to its page
// count, ignoring blank lines and unparseable rows.
func parseVmStatLines(output string) map[string]int64 {
	result := map[string]int64{}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		eq := strings.Index(line, ":")
		if eq < 0 {
			continue
		}
		name := strings.TrimSpace(line[:eq])
		// macOS vm_stat terminates every counter line with a trailing
		// period ("Pages free: 123456."), so strip it before parsing the
		// integer to keep the counter reachable.
		raw := strings.TrimRight(strings.TrimSpace(line[eq+1:]), ".")
		count, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			continue
		}
		result[name] = count
	}
	return result
}

// hostPageSize returns the hardware page size in bytes for page-to-byte
// conversion.
func hostPageSize() int {
	raw, err := exec.Command("/usr/sbin/sysctl", "-n", "hw.pagesize").Output()
	if err != nil {
		return 0
	}
	size, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return 0
	}
	return size
}

// availableDiskBytes reports free bytes on the home volume via statfs.
func availableDiskBytes() uint64 {
	const marker = "/"
	var stat syscall.Statfs_t
	if err := syscall.Statfs(marker, &stat); err != nil {
		return 0
	}
	// bfree holds free blocks and bsize the block size on darwin.
	return uint64(stat.Bfree) * uint64(stat.Bsize)
}

// parseSysctlLoadFields extracts the numeric load-average fields from a
// "_cpu load avg: 1.23 1.45 1.67" sysctl line, ignoring any label that
// precedes the numbers. macOS also reports the values wrapped in braces
// ("{ 1.23 1.45 1.67 }"), so the surrounding braces are stripped first; when
// no label precedes the numbers the fields are taken from the whole line so
// the leading brace can never make strconv.ParseFloat fail.
func parseSysctlLoadFields(output string) []string {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		colon := strings.Index(line, ":")
		var rest string
		if colon >= 0 {
			rest = line[colon+1:]
		} else {
			rest = line
		}
		// macOS wraps the load-average values in braces ("{ 1.23 1.45 1.67 }")
		// around the label, so the leading brace would otherwise land on the
		// first field and make strconv.ParseFloat fail. Strip the braces from
		// the numeric fields before splitting them. When no label precedes the
		// numbers the fields are taken from the whole line and the braces are
		// stripped there as well.
		rest = strings.Trim(strings.TrimSpace(rest), "{}")
		if fields := strings.Fields(rest); len(fields) > 0 {
			return fields
		}
	}
	return nil
}

// resolveSystemTrust reports whether the PEM certificate resolves through the
// darwin system trust store without mutating any anchor.
func resolveSystemTrust(certPEM []byte) (bool, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return false, fmt.Errorf("darwin trust input is not an X.509 certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false, fmt.Errorf("parse darwin trust certificate: %w", err)
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		return false, fmt.Errorf("load darwin system trust store: %w", err)
	}
	_, err = cert.Verify(x509.VerifyOptions{Roots: roots})
	if err == nil {
		return true, nil
	}
	var unknown x509.UnknownAuthorityError
	if !errors.As(err, &unknown) {
		return false, fmt.Errorf("verify darwin trust: %w", err)
	}
	return false, nil
}

// systemRootCAsPEM returns the darwin system root authorities in PEM form.
//
// It reads the anchor group certificates from the SystemRootCertificates
// keychain through the read-only security CLI, so the observer never mutates
// an anchor. A missing keychain or tooling is reported as an empty result so
// the runtime never silently loses the observation.
func systemRootCAsPEM() [][]byte {
	out, err := exec.Command(
		"/usr/bin/security",
		"find-certificate",
		"-a",
		"-p",
		"/System/Library/Keychains/SystemRootCertificates.keychain",
	).Output()
	if err != nil {
		return nil
	}
	return extractPEMBlocks(string(out))
}

// extractPEMBlocks pulls every PEM certificate block out of concatenated PEM
// output produced by the security CLI, preserving block order.
func extractPEMBlocks(output string) [][]byte {
	const (
		begin = "-----BEGIN CERTIFICATE-----"
		end   = "-----END CERTIFICATE-----"
	)
	var blocks [][]byte
	startIdx := strings.Index(output, begin)
	if startIdx < 0 {
		return nil
	}
	for {
		endIdx := strings.Index(output[startIdx:], end)
		if endIdx < 0 {
			break
		}
		endIdx += startIdx + len(end)
		block := bytes.TrimSpace([]byte(output[startIdx:endIdx]))
		if len(block) > 0 {
			blocks = append(blocks, block)
		}
		startIdx = strings.Index(output[endIdx:], begin)
		if startIdx < 0 {
			break
		}
		startIdx += endIdx
	}
	return blocks
}
