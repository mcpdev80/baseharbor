package hostresource

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// EngineCapacitySource identifies the Linux collector that supplies engine
// capacity evidence. It names the collector without credentials or other
// sensitive data.
const EngineCapacitySource = "hostresource/linux-engine-capacity"

// DefaultCapacityMaxAge bounds how old capacity evidence may be before
// admission rejects it as stale.
const DefaultCapacityMaxAge = 30 * time.Second

// CgroupMemory is the memory constraint observed for the cgroup that
// realizes the selected engine. Observed distinguishes a verified constraint
// state from an unobserved one. Unlimited mirrors the cgroup v2 "max" memory
// limit. CurrentBytes is meaningful only when CurrentValid is true.
type CgroupMemory struct {
	Observed     bool   `json:"observed"`
	Unlimited    bool   `json:"unlimited,omitempty"`
	LimitBytes   uint64 `json:"limit_bytes,omitempty"`
	HighBytes    uint64 `json:"high_bytes,omitempty"`
	CurrentBytes uint64 `json:"current_bytes,omitempty"`
	CurrentValid bool   `json:"current_valid,omitempty"`
	Source       string `json:"source,omitempty"`
}

// EngineIdentity ties capacity evidence to the selected engine. Admission
// rejects evidence without a verified engine binding (D1/D2).
type EngineIdentity struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// EngineCapacity is the effective Linux runtime capacity evidence for
// admission (D2). Host carries the meminfo and PSI evidence; FreeBytes is
// MemFree and remains context only, because MemFree alone cannot establish
// MemAvailable. Cgroup carries the memory constraint observed for the
// selected engine. ObservedAt and Source describe the collection; missing or
// stale evidence rejects admission instead of producing SAFE.
type EngineCapacity struct {
	Host       MemoryEvidence `json:"host"`
	FreeBytes  uint64         `json:"free_bytes,omitempty"`
	Cgroup     CgroupMemory   `json:"cgroup"`
	Engine     EngineIdentity `json:"engine"`
	ObservedAt time.Time      `json:"observed_at"`
	Source     string         `json:"source"`
}

// CapacityDecision is the admission outcome for engine capacity. Budget is
// the constraining budget the decision used: host available memory limited by
// the engine's observed cgroup constraint. Physical host RAM alone never
// establishes the effective runtime budget.
type CapacityDecision struct {
	Decision Decision `json:"decision"`
	Budget   uint64   `json:"budget"`
	Reasons  []string `json:"reasons,omitempty"`
}

// ReadCgroupMemory reads the cgroup v2 memory constraint of dir. memory.max
// must exist: "max" records an observed unlimited constraint and a numeric
// value records the hard limit. memory.high and memory.current are optional
// and stay visible through HighBytes and CurrentValid when absent.
func ReadCgroupMemory(dir string) (CgroupMemory, error) {
	if strings.TrimSpace(dir) == "" {
		return CgroupMemory{}, errors.New("cgroup directory is empty")
	}
	maxPath := filepath.Join(dir, "memory.max")
	raw, err := os.ReadFile(maxPath)
	if err != nil {
		return CgroupMemory{}, fmt.Errorf("read cgroup memory limit: %w", err)
	}
	result := CgroupMemory{Observed: true, Source: maxPath}
	switch limit := strings.TrimSpace(string(raw)); limit {
	case "max":
		result.Unlimited = true
	default:
		value, parseErr := strconv.ParseUint(limit, 10, 64)
		if parseErr != nil {
			return CgroupMemory{}, fmt.Errorf("parse cgroup memory.max %q: %w", limit, parseErr)
		}
		result.LimitBytes = value
	}
	high, highOK, highErr := readCgroupUint(filepath.Join(dir, "memory.high"))
	if highErr != nil {
		return CgroupMemory{}, fmt.Errorf("read cgroup memory.high: %w", highErr)
	}
	if highOK {
		result.HighBytes = high
	}
	current, currentOK, currentErr := readCgroupUint(filepath.Join(dir, "memory.current"))
	if currentErr != nil {
		return CgroupMemory{}, fmt.Errorf("read cgroup memory.current: %w", currentErr)
	}
	if currentOK {
		result.CurrentBytes = current
		result.CurrentValid = true
	}
	return result, nil
}

// readCgroupUint reads one optional numeric cgroup v2 file. "max", empty
// content and missing files report ok=false; malformed numeric content is an
// error so callers never mistake corruption for absence.
func readCgroupUint(path string) (uint64, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false, nil
	}
	value := strings.TrimSpace(string(raw))
	if value == "max" || value == "" {
		return 0, false, nil
	}
	parsed, parseErr := strconv.ParseUint(value, 10, 64)
	if parseErr != nil {
		return 0, false, fmt.Errorf("parse %s: %w", path, parseErr)
	}
	return parsed, true, nil
}

// ReadEngineCapacity collects Linux host memory evidence, MemFree context and
// the cgroup v2 memory constraint of the current execution context. Empty path
// arguments select the Linux reference paths; tests inject fixture paths. PSI
// pressure remains optional evidence exactly as in ReadLinux. A host memory
// read failure fails the collection; an unobservable cgroup constraint stays
// visible as CgroupMemory.Observed=false so admission can reject it instead
// of trusting physical host RAM alone.
func ReadEngineCapacity(meminfoPath, pressurePath, cgroupDir string) (EngineCapacity, error) {
	if meminfoPath == "" {
		meminfoPath = linuxMeminfoPath
	}
	if pressurePath == "" {
		pressurePath = linuxPressurePath
	}
	evidence, err := readLinuxFiles(meminfoPath, pressurePath)
	if err != nil {
		return EngineCapacity{}, err
	}
	if cgroupDir == "" {
		cgroupDir = defaultCgroupV2Dir()
	}
	capacity := EngineCapacity{
		Host:       evidence,
		FreeBytes:  evidence.FreeBytes,
		ObservedAt: time.Now().UTC(),
		Source:     EngineCapacitySource,
	}
	if cgroupDir != "" {
		if constraint, readErr := ReadCgroupMemory(cgroupDir); readErr == nil {
			capacity.Cgroup = constraint
		}
	}
	return capacity, nil
}

// effectiveCapBytes returns the hard memory cap of the observed cgroup
// constraint and whether any cap applies. memory.high throttles reclaim and
// constrains admission when it is lower than the hard limit; a memory.max of
// zero (no numeric limit and not "max") also carries no cap.
func (c CgroupMemory) effectiveCapBytes() (capBytes uint64, limited bool) {
	if !c.Observed {
		return 0, false
	}
	// Determine the hard limit: "max" means unlimited (LimitBytes=0,
	// Unlimited=true); a numeric value gives LimitBytes>0; an explicit
	// memory.max=0 without HighBytes means no cap.
	var hardCap uint64
	if !c.Unlimited && c.LimitBytes > 0 {
		hardCap = c.LimitBytes
	}
	// memory.high throttles reclaim and constrains admission when it is
	// lower than the hard limit. Both being zero means unlimited.
	if c.HighBytes > 0 {
		if hardCap == 0 || c.HighBytes < hardCap {
			return c.HighBytes, true
		}
	}
	if hardCap > 0 {
		return hardCap, true
	}
	return 0, false
}

// ConstrainedBudget returns the constraining budget for admission: host
// available memory limited by the remaining allowance of the observed engine
// cgroup constraint. established reports whether the budget rests on complete
// evidence. blocked lists reasons that must prevent a SAFE decision. Physical
// host RAM alone never establishes the effective runtime budget (D2).
func (c EngineCapacity) ConstrainedBudget() (budget uint64, established bool, blocked []string) {
	budget = c.Host.AvailableBytes
	if !c.Cgroup.Observed {
		return budget, false, []string{
			"engine memory constraint is unobserved; physical host memory alone cannot establish effective runtime capacity",
		}
	}
	capBytes, limited := c.Cgroup.effectiveCapBytes()
	if !limited {
		// The engine cgroup was observed and declares no cap; host available
		// memory is the effective budget.
		return budget, true, nil
	}
	if !c.Cgroup.CurrentValid {
		return budget, false, []string{
			"engine cgroup memory usage is unobserved; the constraining budget is incomplete",
		}
	}
	remaining := uint64(0)
	if capBytes > c.Cgroup.CurrentBytes {
		remaining = capBytes - c.Cgroup.CurrentBytes
	}
	if remaining < budget {
		budget = remaining
	}
	if remaining == 0 {
		return budget, true, []string{"engine cgroup memory allowance is exhausted"}
	}
	return budget, true, nil
}

// AdmitCapacity decides whether the selected engine can admit the planned
// workloads. It uses the constraining budget and never reports SAFE with
// stale, missing or partial required evidence (D2). A measured zero with
// valid provenance is a genuine zero and is evaluated as such.
func AdmitCapacity(capacity EngineCapacity, estimate MemoryEstimate, policy Policy, now time.Time, maxAge time.Duration) CapacityDecision {
	budget, established, blocked := capacity.ConstrainedBudget()

	observed := hostplatform.ResourceObservation{
		Value:     saturateInt64(capacity.Host.AvailableBytes),
		Source:    capacity.Source,
		Timestamp: capacity.ObservedAt,
		Quality:   hostplatform.QualityMeasured,
	}
	if err := observed.ValidateFresh(now, maxAge); err != nil {
		established = false
		blocked = append(blocked, "host memory evidence is unusable: "+err.Error())
	}
	if strings.TrimSpace(capacity.Engine.ID) == "" || strings.TrimSpace(capacity.Engine.Kind) == "" {
		established = false
		blocked = append(blocked, "selected engine identity is unverified")
	}

	// Evaluate the plan against the constraining budget while preserving the
	// established swap and PSI admission semantics.
	limited := capacity.Host
	limited.AvailableBytes = budget
	result := Evaluate(limited, estimate, policy)

	decision := CapacityDecision{Decision: result.Decision, Budget: budget}
	decision.Reasons = append(decision.Reasons, result.Reasons...)
	if !established || len(blocked) > 0 {
		decision.Reasons = append(decision.Reasons, blocked...)
		if decision.Decision == DecisionSafe {
			decision.Decision = DecisionTight
		}
	}
	return decision
}

func saturateInt64(value uint64) int64 {
	const maxInt64 = int64(^uint64(0) >> 1)
	if value > uint64(maxInt64) {
		return maxInt64
	}
	return int64(value)
}
