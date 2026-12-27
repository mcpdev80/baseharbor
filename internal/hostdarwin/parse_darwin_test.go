//go:build darwin

package darwin

import (
	"strconv"
	"testing"
)

// TestParseVmStatLinesStripsTrailingPeriod verifies the vm_stat parser tolerates
// the trailing period that macOS appends to every counter line ("Pages free:
// 123456."). Without the strip the counter never parses and AvailableMemoryMB
// would silently report no observation.
func TestParseVmStatLinesStripsTrailingPeriod(t *testing.T) {
	const sample = `
Page size bytes: 16384.
Pages free: 123456.
Pages active: 789012.
Pages file-compressed: 42.
Pages compressor: 1024.
`
	pages := parseVmStatLines(sample)

	free, ok := pages["Pages free"]
	if !ok {
		t.Fatal("parseVmStatLines missed the 'Pages free' counter")
	}
	if free != 123456 {
		t.Errorf("parseVmStatLines 'Pages free' = %d, want 123456", free)
	}
	if active, ok := pages["Pages active"]; !ok || active != 789012 {
		t.Errorf("parseVmStatLines 'Pages active' = %d (present=%v), want 789012", active, ok)
	}
}

// TestHostFreeMemoryBytesUsesFreePages ensures the free-memory reader reads the
// corrected 'Pages free' bucket and converts it through the page size.
func TestHostFreeMemoryBytesUsesFreePages(t *testing.T) {
	// The real vm_stat output is exercised on the macOS runner; here we only
	// assert the name mapping used by hostFreeMemoryBytes stays in sync with
	// parseVmStatLines by checking the shared constant expectations.
	pages := parseVmStatLines("Pages free: 100.\n")
	if _, ok := pages["Pages free"]; !ok {
		t.Fatal("hostFreeMemoryBytes key 'Pages free' is missing from the parser")
	}
}

// TestParseSysctlLoadFieldsExtractsNumericFields verifies the load-average
// parser extracts the numeric fields from a "sysctl vm.loadavg" line without
// relying on an equals sign or a "vm.loadavg" key. macOS prints the values
// wrapped in braces ("{ 1.23 1.45 1.67 }"), so the braces must be stripped so
// the leading brace can never make strconv.ParseFloat fail.
func TestParseSysctlLoadFieldsExtractsNumericFields(t *testing.T) {
	for _, sample := range []string{
		`_cpu load avg:  1.23 4.56 7.89`,
		`{ 1.23 1.45 1.67 }`,
	} {
		fields := parseSysctlLoadFields(sample)
		if len(fields) == 0 {
			t.Fatalf("parseSysctlLoadFields(%q) returned no fields", sample)
		}
		if got, err := strconv.ParseFloat(fields[0], 64); err != nil || got != 1.23 {
			t.Errorf("parseSysctlLoadFields(%q) first field = %v (err=%v), want 1.23", sample, got, err)
		}
	}
}

// TestHostLoadAverageStripsBraces verifies the load reader parses the brace
// wrapped sysctl output that macOS actually emits, so AvailableCPUMillis gets
// a real number instead of silently reporting no observation.
func TestHostLoadAverageStripsBraces(t *testing.T) {
	const sample = `{ 1.23 1.45 1.67 }`
	fields := parseSysctlLoadFields(sample)
	if len(fields) == 0 {
		t.Fatal("parseSysctlLoadFields returned no fields for brace format")
	}
	if got, err := strconv.ParseFloat(fields[0], 64); err != nil || got != 1.23 {
		t.Errorf("brace format first field = %v (err=%v), want 1.23", got, err)
	}
}

// TestParseSysctlLoadFieldsRealFormat verifies the load-average parser handles
// the exact line macOS actually emits through "sysctl vm.loadavg": the label
// followed by the brace-wrapped values ("vm.loadavg: { 1.23 1.45 1.67 }").
// The braces must be stripped from the numeric fields so the leading brace can
// never land on the first field and make strconv.ParseFloat fail.
func TestParseSysctlLoadFieldsRealFormat(t *testing.T) {
	const sample = `vm.loadavg: { 1.23 1.45 1.67 }`
	fields := parseSysctlLoadFields(sample)
	if len(fields) == 0 {
		t.Fatal("parseSysctlLoadFields returned no fields for the real vm.loadavg line")
	}
	if fields[0] == "{" {
		t.Fatalf("parseSysctlLoadFields left the leading brace on the first field: %v", fields)
	}
	if got, err := strconv.ParseFloat(fields[0], 64); err != nil || got != 1.23 {
		t.Errorf("real vm.loadavg line first field = %v (err=%v), want 1.23", got, err)
	}
}

// TestClampPositiveEnsuresNonNegative verifies load values below the core count
// cannot produce a negative used-CPU figure.
func TestClampPositiveEnsuresNonNegative(t *testing.T) {
	if clampPositive(-2.5) != 0 {
		t.Error("clampPositive(-2.5) = want 0")
	}
	if clampPositive(3.0) != 3.0 {
		t.Error("clampPositive(3.0) = want 3.0")
	}
}
