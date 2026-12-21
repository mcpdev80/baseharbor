package hostresource

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFixture(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadCgroupMemoryNumericLimit(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "memory.max", "1073741824\n")
	writeFixture(t, dir, "memory.high", "805306368\n")
	writeFixture(t, dir, "memory.current", "939524096\n")
	got, err := ReadCgroupMemory(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Observed || got.Unlimited || got.LimitBytes != 1<<30 || got.HighBytes != 768<<20 {
		t.Fatalf("unexpected cgroup constraint: %#v", got)
	}
	if !got.CurrentValid || got.CurrentBytes != 939524096 {
		t.Fatalf("unexpected cgroup usage: %#v", got)
	}
	if got.Source != filepath.Join(dir, "memory.max") {
		t.Fatalf("cgroup source = %q", got.Source)
	}
}

func TestReadCgroupMemoryUnlimitedWithoutUsage(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "memory.max", "max\n")
	got, err := ReadCgroupMemory(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Observed || !got.Unlimited || got.LimitBytes != 0 {
		t.Fatalf("unexpected unlimited constraint: %#v", got)
	}
	if got.CurrentValid {
		t.Fatalf("missing memory.current must stay unobserved: %#v", got)
	}
}

func TestReadCgroupMemoryRejectsMissingAndMalformed(t *testing.T) {
	missing := t.TempDir()
	if _, err := ReadCgroupMemory(missing); err == nil {
		t.Fatal("missing memory.max must fail the constraint read")
	}
	if _, err := ReadCgroupMemory("  "); err == nil {
		t.Fatal("empty cgroup directory must fail")
	}
	malformed := t.TempDir()
	writeFixture(t, malformed, "memory.max", "not-a-number\n")
	if _, err := ReadCgroupMemory(malformed); err == nil {
		t.Fatal("malformed memory.max must fail the constraint read")
	}
}

func TestReadCgroupMemoryRejectsCorruptedHigh(t *testing.T) {
	// memory.max is valid, but memory.high is corrupted. The read must fail
	// rather than silently ignoring the corruption and reporting a
	// potentially unlimited constraint.
	dir := t.TempDir()
	writeFixture(t, dir, "memory.max", "max\n")
	writeFixture(t, dir, "memory.high", "not-a-number\n")
	if _, err := ReadCgroupMemory(dir); err == nil {
		t.Fatal("corrupted memory.high must fail the constraint read")
	}
}

func TestReadCgroupMemoryRejectsCorruptedCurrent(t *testing.T) {
	// memory.max and memory.high are valid, but memory.current is corrupted.
	// The read must fail rather than reporting an incomplete constraint.
	dir := t.TempDir()
	writeFixture(t, dir, "memory.max", "max\n")
	writeFixture(t, dir, "memory.high", "805306368\n")
	writeFixture(t, dir, "memory.current", "bad\n")
	if _, err := ReadCgroupMemory(dir); err == nil {
		t.Fatal("corrupted memory.current must fail the constraint read")
	}
}

func TestReadCgroupMemoryNumericLimitWithLowerHigh(t *testing.T) {
	// The existing fixture already covers memory.max + lower memory.high.
	// This test additionally verifies the effective cap through
	// CgroupMemory.effectiveCapBytes() for a numeric max with a lower high.
	dir := t.TempDir()
	writeFixture(t, dir, "memory.max", "1073741824\n") // 1 GiB
	writeFixture(t, dir, "memory.high", "805306368\n") // 768 MiB
	writeFixture(t, dir, "memory.current", "939524096\n")
	got, err := ReadCgroupMemory(dir)
	if err != nil {
		t.Fatal(err)
	}
	capBytes, limited := got.effectiveCapBytes()
	if !limited || capBytes != 768<<20 {
		t.Fatalf("effectiveCapBytes = (%d, %t), want (768 MiB, true): %#v", capBytes, limited, got)
	}
}

func TestReadCgroupMemoryMaxZeroWithoutHigh(t *testing.T) {
	// memory.max=0 with no memory.high: no cap applies.
	dir := t.TempDir()
	writeFixture(t, dir, "memory.max", "0\n")
	got, err := ReadCgroupMemory(dir)
	if err != nil {
		t.Fatal(err)
	}
	capBytes, limited := got.effectiveCapBytes()
	if limited || capBytes != 0 {
		t.Fatalf("effectiveCapBytes = (%d, %t), want (0, false) for memory.max=0 without high", capBytes, limited)
	}
}

func TestReadEngineCapacityDistinguishesTotalFreeAvailable(t *testing.T) {
	root := t.TempDir()
	meminfo := writeFixture(t, root, "meminfo",
		"MemTotal: 8388608 kB\nMemFree: 512000 kB\nMemAvailable: 4194304 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n")
	pressure := writeFixture(t, root, "pressure",
		"some avg10=0.00 avg60=0.00 avg300=0.00 total=0\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n")
	cgroup := t.TempDir()
	writeFixture(t, cgroup, "memory.max", "max\n")

	got, err := ReadEngineCapacity(meminfo, pressure, cgroup)
	if err != nil {
		t.Fatal(err)
	}
	if got.Host.TotalBytes != 8<<30 || got.FreeBytes != 500<<20 || got.Host.AvailableBytes != 4<<30 {
		t.Fatalf("capacity evidence conflates total/free/available: %#v", got)
	}
	if got.FreeBytes == got.Host.AvailableBytes {
		t.Fatal("MemFree must not be mistaken for MemAvailable")
	}
	if !got.Cgroup.Observed || !got.Cgroup.Unlimited {
		t.Fatalf("engine cgroup constraint missing: %#v", got.Cgroup)
	}
	if got.Source != EngineCapacitySource || got.ObservedAt.IsZero() {
		t.Fatalf("capacity provenance missing: %#v", got)
	}
}

func TestReadEngineCapacityRejectsMemFreeWithoutMemAvailable(t *testing.T) {
	root := t.TempDir()
	meminfo := writeFixture(t, root, "meminfo",
		"MemTotal: 8388608 kB\nMemFree: 4194304 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n")
	pressure := writeFixture(t, root, "pressure", "")
	if _, err := ReadEngineCapacity(meminfo, pressure, ""); err == nil {
		t.Fatal("MemFree alone must not establish available memory evidence")
	}
}
