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
// Darwin exposes a per-device identifier through the ioreg hardware
// property. The adapter reads it once and falls back to the host name so
// ownership validation stays stable across boots when the identifier is
// unavailable.
func resolvedPlatformID() string {
	if value, err := hardwarePlatformID(); err == nil && strings.TrimSpace(value) != "" {
		return strings.TrimSpace(value)
	}
	if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		return "darwin-host:" + strings.ToLower(strings.TrimSpace(host))
	}
	return "darwin-host:unknown"
}

// hardwarePlatformID reads the Darwin machine identifier via sysctl.
func hardwarePlatformID() (string, error) {
	out, err := exec.Command("/usr/sbin/sysctl", "-n", "hw.machine").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// hostLoadAndCores returns the 1-minute load average and the core count.
//
// sysctl reports these through hw.ncpu and load-average strings. A missing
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

// hostLoadAverage reads the 1-minute load average from uptime.
func hostLoadAverage() (float64, error) {
	data, err := os.ReadFile("/var/run/dyn//loadavg")
	if err != nil {
		// Fall back to the classic /var/run/loadavg location.
		data, err = os.ReadFile("/var/run/loadavg.0")
		if err != nil {
			return 0, err
		}
	}
	fields := strings.Fields(strings.TrimSpace(string(data)))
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
// It reads vm.totalpagecount and vm.pagingfree from sysctl and converts pages
// to bytes, matching the way the runtime observes effective capacity.
func availableMemoryBytes() uint64 {
	pageSize := uint64(syscallpagesize())
	total, pagingFree, ok := vmPageCounts()
	if !ok || total == 0 || pagingFree == 0 {
		return 0
	}
	return total * pageSize
}

// vmPageCounts returns total and paging-free page counts from sysctl.
func vmPageCounts() (total uint64, pagingFree uint64, ok bool) {
	raw, err := exec.Command("/usr/sbin/sysctl", "vm.totalpagecount", "vm.pagingfree").Output()
	if err != nil {
		return 0, 0, false
	}
	values := parseSysctlLines(string(raw))
	total, totalErr := strconv.ParseUint(values["vm.totalpagecount"], 10, 64)
	pagingFree, pagingErr := strconv.ParseUint(values["vm.pagingfree"], 10, 64)
	if totalErr != nil || pagingErr != nil {
		return 0, 0, false
	}
	return total, pagingFree, true
}

// syscallpagesize returns the hardware page size for byte conversion.
func syscallpagesize() int {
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
func systemRootCAsPEM() [][]byte {
	pools := map[string][]byte{}
	raw, err := exec.Command("/usr/sbin/sysctl", "kern.security.root_ca").Output()
	if err == nil {
		if pemBytes := pemFromSysctl(string(raw)); len(pemBytes) > 0 {
			pools["kern.security.root_ca"] = pemBytes
		}
	}
	result := make([][]byte, 0, len(pools))
	for _, block := range pools {
		result = append(result, block)
	}
	return result
}

// pemFromSysctl extracts PEM certificate blocks from sysctl output.
func pemFromSysctl(output string) []byte {
	indices := findPEMBlocks(output)
	if len(indices) == 0 {
		return nil
	}
	begin := indices[0].startFrom
	end := indices[len(indices)-1].endTo
	return bytes.TrimSpace([]byte(output[begin:end]))
}

type pemBlockRange struct {
	startFrom int
	endTo     int
}

func findPEMBlocks(output string) []pemBlockRange {
	const (
		begin = "-----BEGIN CERTIFICATE-----"
		end   = "-----END CERTIFICATE-----"
	)
	var ranges []pemBlockRange
	startIdx := strings.Index(output, begin)
	if startIdx < 0 {
		return nil
	}
	endIdx := strings.Index(output, end)
	if endIdx < 0 || endIdx < startIdx {
		return nil
	}
	endIdx += len(end)
	ranges = append(ranges, pemBlockRange{startFrom: startIdx, endTo: endIdx})
	return ranges
}
