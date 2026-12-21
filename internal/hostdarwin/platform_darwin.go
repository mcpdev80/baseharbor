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
// IOPlatformUUID sysctl property. When the ioreg property is unavailable the
// caller falls back to the host name so ownership validation stays stable.
func hardwarePlatformID() (string, error) {
	out, err := exec.Command("/usr/sbin/sysctl", "-n", "IOPlatformUUID").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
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
	out, err := exec.Command("/usr/sbin/sysctl", "vm.loadavg").Output()
	if err != nil {
		return 0, err
	}
	values := parseSysctlLines(string(out))
	raw, ok := values["vm.loadavg"]
	if !ok {
		return 0, fmt.Errorf("darwin vm.loadavg is missing from sysctl output")
	}
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return 0, fmt.Errorf("darwin load average is empty")
	}
	load, parseErr := strconv.ParseFloat(fields[0], 64)
	if parseErr != nil {
		return 0, fmt.Errorf("parse darwin load average %q: %w", fields[0], parseErr)
	}
	return load, nil
}

// availableMemoryBytes reports usable physical memory in bytes.
//
// It reads the total memory through hw.memsize and the free pages from
// /usr/bin/vm_stat, converts pages to bytes with hw.pagesize and subtracts to
// match the way the runtime observes effective capacity. A missing value
// returns zero so the caller reports no observation.
// availableMemoryBytes reports free physical bytes and whether the macOS
// sources were actually reachable. A free count of zero on an otherwise
// reachable host is still a valid measurement and must carry the source so
// the runtime never silently loses the observation.
func availableMemoryBytes() (uint64, bool) {
	total := hostMemoryBytes()
	if total == 0 {
		return 0, false
	}
	free := hostFreeMemoryBytes()
	if free == 0 || free > total {
		return 0, true
	}
	return total - free, true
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

// hostFreeMemoryBytes returns the free physical memory in bytes. It asks
// /usr/bin/vm_stat for the page-free, page-active, file-compressed and
// compressor-page counts, converts them with hw.pagesize and reports the free
// pages the runtime can actually reuse.
func hostFreeMemoryBytes() uint64 {
	pages, err := vmStatPageCounts()
	if err != nil {
		return 0
	}
	pageSize := hostPageSize()
	if pageSize <= 0 {
		return 0
	}
	// The runtime reuses the free page bucket; the active and compressor
	// buckets belong to resident process memory and would exceed total if
	// summed. Report the free page count so free <= total on every host.
	freePages := pages["Page free"]
	return uint64(freePages) * uint64(pageSize)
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
		count, err := strconv.ParseInt(strings.TrimSpace(line[eq+1:]), 10, 64)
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

// parseSysctlLines parses "key = value" lines from sysctl output.
func parseSysctlLines(output string) map[string]string {
	result := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		eq := strings.Index(line, "=")
		if eq < 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		value := strings.TrimSpace(line[eq+1:])
		if key == "" {
			continue
		}
		result[key] = value
	}
	return result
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
// It shells out to the macOS `security` CLI to extract the anchor group
// certificates through the system trust path. A missing security tooling is
// reported as an empty result so the read-only observer never mutates an anchor.
func systemRootCAsPEM() [][]byte {
	raw, err := exec.Command("/usr/bin/security", "-v", "ShowCertChain", "-p", "anchor").Output()
	if err != nil {
		return nil
	}
	pemBlocks := extractPEMFromSecurityOutput(string(raw))
	if len(pemBlocks) == 0 {
		return nil
	}
	// The security CLI prints the leaf first; the trust anchor is the last PEM
	// block, which the caller resolves through the system store.
	return pemBlocks
}

// extractPEMFromSecurityOutput pulls every PEM certificate block out of the
// concatenated output of `security ShowCertChain`.
func extractPEMFromSecurityOutput(output string) [][]byte {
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
