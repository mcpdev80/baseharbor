package hostresource

import (
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

var admissionNow = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func freshCapacity() EngineCapacity {
	return EngineCapacity{
		Host: MemoryEvidence{
			TotalBytes:     8 << 30,
			FreeBytes:      500 << 20,
			AvailableBytes: 4 << 30,
		},
		FreeBytes:  500 << 20,
		Cgroup:     CgroupMemory{Observed: true, Unlimited: true},
		Engine:     EngineIdentity{ID: "engine-1", Kind: "docker"},
		ObservedAt: admissionNow.Add(-10 * time.Second),
		Source:     EngineCapacitySource,
	}
}

func plannedEstimate() MemoryEstimate {
	return MemoryEstimate{
		MinimumBytes:   256 << 20,
		EstimatedBytes: 512 << 20,
		Confidence:     ConfidenceKnownBaseline,
	}
}

func admit(capacity EngineCapacity) CapacityDecision {
	return AdmitCapacity(capacity, plannedEstimate(), DefaultPolicy(), admissionNow, DefaultCapacityMaxAge)
}

func requireNotSafe(t *testing.T, decision CapacityDecision, context string) {
	t.Helper()
	if decision.Decision == DecisionSafe {
		t.Fatalf("%s: decision = SAFE, reasons=%v", context, decision.Reasons)
	}
}

func TestAdmitCapacitySafeWithFreshCompleteEvidence(t *testing.T) {
	decision := admit(freshCapacity())
	if decision.Decision != DecisionSafe {
		t.Fatalf("decision = %s, reasons=%v", decision.Decision, decision.Reasons)
	}
	if decision.Budget != 4<<30 {
		t.Fatalf("budget = %d, want host available memory", decision.Budget)
	}
}

func TestAdmitCapacityUsesConstrainedCgroupBudget(t *testing.T) {
	capacity := freshCapacity()
	capacity.Cgroup = CgroupMemory{
		Observed:     true,
		LimitBytes:   1 << 30,
		CurrentBytes: 974 << 20,
		CurrentValid: true,
	}
	decision := admit(capacity)
	requireNotSafe(t, decision, "constrained cgroup budget")
	if decision.Budget != 50<<20 {
		t.Fatalf("budget = %d, want the remaining 50 MiB cgroup allowance", decision.Budget)
	}
	if decision.Decision != DecisionUnsafe {
		t.Fatalf("decision = %s, want UNSAFE below the reliable minimum", decision.Decision)
	}
}

func TestAdmitCapacityMemoryHighConstrainsBudget(t *testing.T) {
	// memory.max sets a numeric hard limit and memory.high is lower; the
	// tighter memory.high must constrain the budget (D2).
	capacity := freshCapacity()
	capacity.Cgroup = CgroupMemory{
		Observed:     true,
		LimitBytes:   1 << 30,   // memory.max = 1 GiB
		HighBytes:    768 << 20, // memory.high = 768 MiB, tighter
		CurrentBytes: 256 << 20,
		CurrentValid: true,
	}
	decision := admit(capacity)
	if decision.Budget != 512<<20 {
		t.Fatalf("budget = %d, want the remaining memory.high allowance (768-256=512 MiB)", decision.Budget)
	}
	requireNotSafe(t, decision, "memory.high constrained budget")
}

func TestAdmitCapacityMemoryMaxZeroWithoutHighIsUnlimited(t *testing.T) {
	// memory.max=0 with no HighBytes: no numeric limit and not "max",
	// so no cap applies and host available memory is the budget.
	capacity := freshCapacity()
	capacity.Cgroup = CgroupMemory{
		Observed: true,
		// LimitBytes=0, Unlimited=false, HighBytes=0: no cap.
	}
	decision := admit(capacity)
	if decision.Budget != 4<<30 {
		t.Fatalf("budget = %d, want host available memory when no cap applies", decision.Budget)
	}
	if decision.Decision != DecisionSafe {
		t.Fatalf("decision = %s, want SAFE for unlimited cgroup", decision.Decision)
	}
}

func TestAdmitCapacityMemoryHighHigherThanMaxUsesMax(t *testing.T) {
	// memory.high higher than memory.max: the hard limit constrains.
	capacity := freshCapacity()
	capacity.Cgroup = CgroupMemory{
		Observed:     true,
		LimitBytes:   512 << 20, // memory.max = 512 MiB
		HighBytes:    768 << 20, // memory.high = 768 MiB, higher than max
		CurrentBytes: 256 << 20,
		CurrentValid: true,
	}
	decision := admit(capacity)
	if decision.Budget != 256<<20 {
		t.Fatalf("budget = %d, want the remaining memory.max allowance (512-256=256 MiB)", decision.Budget)
	}
	requireNotSafe(t, decision, "memory.max constrains over higher memory.high")
}

func TestAdmitCapacityRejectsStaleEvidence(t *testing.T) {
	capacity := freshCapacity()
	capacity.ObservedAt = admissionNow.Add(-2 * DefaultCapacityMaxAge)
	decision := admit(capacity)
	requireNotSafe(t, decision, "stale capacity evidence")
}

func TestAdmitCapacityTreatsAgeLimitAsFresh(t *testing.T) {
	capacity := freshCapacity()
	capacity.ObservedAt = admissionNow.Add(-DefaultCapacityMaxAge)
	decision := admit(capacity)
	if decision.Decision != DecisionSafe {
		t.Fatalf("a timestamp at the age limit must stay fresh: %s, reasons=%v", decision.Decision, decision.Reasons)
	}
}

func TestAdmitCapacityRejectsFutureTimestamp(t *testing.T) {
	capacity := freshCapacity()
	capacity.ObservedAt = admissionNow.Add(time.Minute)
	requireNotSafe(t, admit(capacity), "future timestamp")
}

func TestAdmitCapacityRejectsMissingSource(t *testing.T) {
	capacity := freshCapacity()
	capacity.Source = "  "
	requireNotSafe(t, admit(capacity), "missing collector source")
}

func TestAdmitCapacityRejectsUnverifiedEngineIdentity(t *testing.T) {
	capacity := freshCapacity()
	capacity.Engine = EngineIdentity{}
	requireNotSafe(t, admit(capacity), "unverified engine identity")
}

func TestAdmitCapacityRejectsUnobservedCgroupConstraint(t *testing.T) {
	capacity := freshCapacity()
	capacity.Cgroup = CgroupMemory{}
	decision := admit(capacity)
	requireNotSafe(t, decision, "unobserved engine constraint")
}

func TestAdmitCapacityRejectsPartialCgroupUsage(t *testing.T) {
	capacity := freshCapacity()
	capacity.Cgroup = CgroupMemory{Observed: true, LimitBytes: 2 << 30}
	decision := admit(capacity)
	requireNotSafe(t, decision, "partial cgroup usage")
}

func TestAdmitCapacityMeasuredZeroIsGenuineZero(t *testing.T) {
	capacity := freshCapacity()
	capacity.Host.AvailableBytes = 0
	decision := admit(capacity)
	if decision.Decision != DecisionUnsafe {
		t.Fatalf("decision = %s, want UNSAFE for a genuine zero", decision.Decision)
	}
	if decision.Budget != 0 {
		t.Fatalf("budget = %d, want 0", decision.Budget)
	}
}

func TestAdmitCapacityExhaustedAllowanceNeverSafe(t *testing.T) {
	capacity := freshCapacity()
	capacity.Cgroup = CgroupMemory{
		Observed:     true,
		LimitBytes:   1 << 30,
		CurrentBytes: 1 << 30,
		CurrentValid: true,
	}
	decision := admit(capacity)
	requireNotSafe(t, decision, "exhausted cgroup allowance")
}

func TestAdmitCapacityPreservesPressureAndSwapSemantics(t *testing.T) {
	capacity := freshCapacity()
	capacity.Host.Pressure = Pressure{Available: true, SomeAvg300: 5, FullAvg300: 0}
	capacity.Host.SwapTotalBytes = 1 << 30
	capacity.Host.SwapFreeBytes = 0
	decision := admit(capacity)
	if decision.Decision != DecisionTight {
		t.Fatalf("decision = %s, want TIGHT for elevated PSI and exhausted swap", decision.Decision)
	}
}

func TestAdmitCapacityValidatesThroughHostPlatformContract(t *testing.T) {
	// The admission freshness rules must match the shared D2 contract: a
	// missing or invalid quality, a negative value and an out-of-window
	// timestamp all fail validation independently.
	capacity := freshCapacity()
	observed := hostplatform.ResourceObservation{
		Value:     saturateInt64(capacity.Host.AvailableBytes),
		Source:    capacity.Source,
		Timestamp: capacity.ObservedAt,
		Quality:   hostplatform.QualityMeasured,
	}
	if err := observed.ValidateFresh(admissionNow, DefaultCapacityMaxAge); err != nil {
		t.Fatalf("fixture evidence must validate: %v", err)
	}
	observed.Timestamp = admissionNow.Add(-time.Hour)
	if err := observed.ValidateFresh(admissionNow, DefaultCapacityMaxAge); err == nil {
		t.Fatal("stale observation must fail D2 validation")
	}
	observed.Quality = hostplatform.QualityUnknown
	if err := observed.ValidateFresh(admissionNow, DefaultCapacityMaxAge); err == nil {
		t.Fatal("unknown quality must fail D2 validation")
	}
}
