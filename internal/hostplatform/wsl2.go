package hostplatform

import (
	"bufio"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/diskstat"
)

// WSL2Environment represents a detected WSL2 environment.
type WSL2Environment struct {
	// IsWSL2 indicates whether this is a WSL2 environment.
	IsWSL2 bool

	// IsWindows indicates whether this is native Windows (not WSL2).
	IsWindows bool

	// DistroName is the WSL2 distribution name (e.g., "Ubuntu", "Debian").
	DistroName string

	// KernelVersion is the WSL2 kernel version.
	KernelVersion string

	// HasSystemd indicates whether systemd is available and running.
	HasSystemd bool

	// DockerDesktop indicates whether Docker Desktop integration is active.
	DockerDesktop bool

	// WindowsMounts contains detected Windows mount points (e.g., /mnt/c).
	WindowsMounts []string

	// RuntimeType describes the container runtime (docker-desktop, docker-engine, podman, none).
	RuntimeType string
}

// WSL2Detector provides WSL2 detection and validation.
type WSL2Detector struct {
	env *WSL2Environment
	fs  Filesystem
	// getenv resolves environment variables. It is injected so tests never
	// depend on the process environment; nil falls back to os.Getenv.
	getenv func(key string) string
	// diskStat observes available disk bytes for a path. It is injected so
	// fixture tests observe the fixture instead of the real host disk;
	// nil falls back to diskstat.AvailableBytes.
	diskStat func(path string) (uint64, error)
}

// NewWSL2Detector creates a new WSL2 detector using the real OS filesystem.
func NewWSL2Detector() *WSL2Detector {
	return NewWSL2DetectorWithDependencies(NewOSFilesystem(), nil, nil)
}

// NewWSL2DetectorWithFilesystem creates a new WSL2 detector with a custom filesystem.
func NewWSL2DetectorWithFilesystem(fs Filesystem) *WSL2Detector {
	return NewWSL2DetectorWithDependencies(fs, nil, nil)
}

// NewWSL2DetectorWithDependencies creates a new WSL2 detector with injected
// environment and disk observation sources so detection stays deterministic
// and fixture tests observe the injected filesystem. A nil getenv falls back
// to os.Getenv; a nil diskStat falls back to diskstat.AvailableBytes.
func NewWSL2DetectorWithDependencies(fs Filesystem, getenv func(key string) string, diskStat func(path string) (uint64, error)) *WSL2Detector {
	if getenv == nil {
		getenv = os.Getenv
	}
	if diskStat == nil {
		diskStat = diskstat.AvailableBytes
	}
	return &WSL2Detector{
		env:      &WSL2Environment{},
		fs:       fs,
		getenv:   getenv,
		diskStat: diskStat,
	}
}

// envOrDefault resolves an environment variable through the injected lookup
// and falls back to the default when the variable is unset or empty.
func (d *WSL2Detector) envOrDefault(key, defaultValue string) string {
	if value := d.getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// Detect performs WSL2 detection and returns the environment information.
func (d *WSL2Detector) Detect() (*WSL2Environment, error) {
	// Detect native Windows first
	if runtime.GOOS == "windows" {
		d.env.IsWindows = true
		d.env.IsWSL2 = false
		return d.env, nil
	}

	// Check for WSL2 via /proc/version
	procVersion, err := d.fs.ReadFile("/proc/version")
	if err != nil {
		// If we can't read /proc/version, we're not in WSL2
		d.env.IsWSL2 = false
		return d.env, nil
	}

	versionStr := strings.ToLower(string(procVersion))

	// Check for actual WSL2 (not just any Microsoft kernel)
	// WSL2 kernels contain "microsoft-standard" or explicitly "wsl2"
	// WSL1 kernels contain "microsoft" but not "wsl2" and not "microsoft-standard"
	isWSL2 := strings.Contains(versionStr, "wsl2") ||
		strings.Contains(versionStr, "microsoft-standard")

	d.env.IsWSL2 = isWSL2

	if d.env.IsWSL2 {
		// Extract kernel version
		parts := strings.Fields(versionStr)
		if len(parts) > 2 {
			d.env.KernelVersion = parts[2]
		}

		// Check for WSL2 distribution name
		distroPath := "/etc/os-release"
		if data, err := d.fs.ReadFile(distroPath); err == nil {
			scanner := bufio.NewScanner(strings.NewReader(string(data)))
			for scanner.Scan() {
				line := scanner.Text()
				if strings.HasPrefix(line, "NAME=") {
					name := strings.Trim(strings.TrimPrefix(line, "NAME="), `"`)
					d.env.DistroName = name
					break
				}
			}
		}

		// Check if systemd is available
		d.env.HasSystemd = d.checkSystemd()

		// Check for Docker Desktop integration
		d.env.DockerDesktop = d.checkDockerDesktop()

		// Detect Windows mount points
		d.env.WindowsMounts = d.detectWindowsMounts()

		// Detect runtime type
		d.env.RuntimeType = d.detectRuntimeType()
	}

	return d.env, nil
}

// IsWSL2 returns true if running in WSL2.
func (d *WSL2Detector) IsWSL2() bool {
	return d.env.IsWSL2
}

// IsNativeWindows returns true if running on native Windows (not WSL2).
func (d *WSL2Detector) IsNativeWindows() bool {
	return d.env.IsWindows
}

// GetEnvironment returns the detected environment.
func (d *WSL2Detector) GetEnvironment() *WSL2Environment {
	return d.env
}

// PlatformID returns a unique identifier for this WSL2 environment.
// Outside WSL2, or without a registered distribution, there is no stable
// platform identity, so the detector reports an empty ID. ValidatePlatformIdentity
// rejects empty IDs as unknown ownership instead of accepting a fabricated one.
func (d *WSL2Detector) PlatformID() string {
	if d.env.IsWSL2 && strings.TrimSpace(d.env.DistroName) != "" {
		return "wsl2-" + d.env.DistroName
	}
	return ""
}

// PlatformType returns the platform kind.
func (d *WSL2Detector) PlatformType() string {
	if d.env.IsWSL2 {
		return "wsl2"
	}
	if d.env.IsWindows {
		return "windows"
	}
	return "linux"
}

// AvailableMemoryMB observes available WSL2 memory in megabytes.
func (d *WSL2Detector) AvailableMemoryMB() ResourceObservation {
	capacity, err := d.GetWSL2Capacity()
	if err != nil {
		return ResourceObservation{
			Quality:   QualityUnknown,
			Source:    "wsl2-unsupported",
			Timestamp: time.Now(),
		}
	}
	return capacity.MemoryMB
}

// AvailableCPUMillis observes available WSL2 CPU capacity in millicores.
func (d *WSL2Detector) AvailableCPUMillis() ResourceObservation {
	capacity, err := d.GetWSL2Capacity()
	if err != nil {
		return ResourceObservation{
			Quality:   QualityUnknown,
			Source:    "wsl2-unsupported",
			Timestamp: time.Now(),
		}
	}
	return capacity.CPUMillis
}

// DiskAvailableMB observes available WSL2 disk space in megabytes.
func (d *WSL2Detector) DiskAvailableMB() ResourceObservation {
	capacity, err := d.GetWSL2Capacity()
	if err != nil {
		return ResourceObservation{
			Quality:   QualityUnknown,
			Source:    "wsl2-unsupported",
			Timestamp: time.Now(),
		}
	}
	return capacity.DiskMB
}

// checkSystemd checks if systemd is available and running.
func (d *WSL2Detector) checkSystemd() bool {
	// Check if systemd is running by checking /run/systemd/system
	if info, err := d.fs.Stat("/run/systemd/system"); err == nil && info.IsDir {
		return true
	}

	// Alternative: check if systemd is PID 1
	// This is more reliable in containers
	if data, err := d.fs.ReadFile("/proc/1/comm"); err == nil {
		return strings.TrimSpace(string(data)) == "systemd"
	}

	return false
}

// checkDockerDesktop checks if Docker Desktop integration is active.
func (d *WSL2Detector) checkDockerDesktop() bool {
	// Check for Docker Desktop socket
	sockets := []string{
		"/var/run/docker/desktop.sock",
		"/run/docker/desktop.sock",
	}

	for _, socket := range sockets {
		if _, err := d.fs.Stat(socket); err == nil {
			return true
		}
	}

	// Check DOCKER_HOST environment variable through the injected lookup
	if dockerHost := d.getenv("DOCKER_HOST"); dockerHost != "" {
		return strings.Contains(dockerHost, "desktop") ||
			strings.Contains(dockerHost, "docker-desktop")
	}

	return false
}

// detectWindowsMounts detects Windows mount points in WSL2. It prefers
// /proc/mounts evidence and verifies each mount point as an existing
// directory. When /proc/mounts is unavailable it falls back to the
// conventional /mnt/<drive> directory layout.
func (d *WSL2Detector) detectWindowsMounts() []string {
	if data, err := d.fs.ReadFile("/proc/mounts"); err == nil {
		return d.windowsMountsFromProcMounts(data)
	}

	// Fallback: conventional WSL2 drive layout.
	mounts := []string{}
	for _, letter := range []string{"c", "d", "e", "f"} {
		mount := "/mnt/" + letter
		if info, err := d.fs.Stat(mount); err == nil && info.IsDir {
			mounts = append(mounts, mount)
		}
	}

	return mounts
}

// windowsMountsFromProcMounts parses /proc/mounts content for Windows drive
// mounts and verifies each mount point exists as a directory.
func (d *WSL2Detector) windowsMountsFromProcMounts(data []byte) []string {
	seen := map[string]bool{}
	mounts := []string{}

	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		// /proc/mounts lines: device mountpoint fstype options dump pass.
		fields := strings.Fields(scanner.Text())
		if len(fields) < 3 {
			continue
		}
		device, mountPoint, fsType := fields[0], fields[1], fields[2]
		if !strings.HasPrefix(mountPoint, "/mnt/") || !isWindowsDriveMount(device, fsType) {
			continue
		}
		if seen[mountPoint] {
			continue
		}
		// Path check: only report mount points that exist as directories.
		info, err := d.fs.Stat(mountPoint)
		if err != nil || !info.IsDir {
			continue
		}
		seen[mountPoint] = true
		mounts = append(mounts, mountPoint)
	}

	sort.Strings(mounts)
	return mounts
}

// isWindowsDriveMount reports whether a /proc/mounts entry describes a
// Windows drive mount: a 9p/drvfs/plan9 filesystem or a drive-letter source
// such as "C:\" or "C:/".
func isWindowsDriveMount(device, fsType string) bool {
	switch strings.ToLower(fsType) {
	case "9p", "drvfs", "plan9":
		return true
	}
	if len(device) >= 3 && device[1] == ':' && (device[2] == '\\' || device[2] == '/') {
		c := device[0]
		return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
	}
	return false
}

// detectRuntimeType detects the container runtime type in WSL2.
func (d *WSL2Detector) detectRuntimeType() string {
	// Check for Docker Desktop first
	if d.checkDockerDesktop() {
		return "docker-desktop"
	}

	// Check for standard Docker
	if _, err := d.fs.Stat("/var/run/docker.sock"); err == nil {
		return "docker-engine"
	}

	// Check for Podman
	if _, err := d.fs.Stat("/run/podman/podman.sock"); err == nil {
		return "podman"
	}

	// Check for local Docker in user space through the injected lookup
	if home := d.getenv("HOME"); home != "" {
		if _, err := d.fs.Stat(home + "/.docker/run/docker.sock"); err == nil {
			return "docker-engine"
		}
	}

	return "none"
}

// GetWSL2Capacity calculates the effective WSL2 capacity.
// This ensures that host RAM never overrides the WSL2 budget.
func (d *WSL2Detector) GetWSL2Capacity() (*WSL2Capacity, error) {
	if !d.env.IsWSL2 {
		return nil, NewUnsupported("wsl2.capacity",
			"not running in WSL2 environment",
			"verify WSL2 is installed and configured",
			"install WSL2 or use a native Linux environment")
	}

	capacity := &WSL2Capacity{}

	// Get WSL2 memory limit from /proc/meminfo
	if err := d.getMemoryCapacity(capacity); err != nil {
		return nil, err
	}

	// Get WSL2 CPU limit from /proc/cpuinfo
	if err := d.getCPUCapacity(capacity); err != nil {
		return nil, err
	}

	// Get disk capacity - but don't fail the whole operation if disk is unavailable
	// Disk is often less critical than memory and CPU for WSL2 capacity decisions
	if err := d.getDiskCapacity(capacity); err != nil {
		// Disk failures carry a typed Unsupported diagnosis (returned by
		// getDiskCapacity). The capacity result keeps the memory and CPU
		// evidence and marks disk as unknown, so ValidateFresh rejects the
		// disk observation instead of accepting a fabricated zero estimate.
		capacity.DiskMB = ResourceObservation{
			Value:     0,
			Source:    "wsl2-disk-unsupported",
			Timestamp: time.Now(),
			Quality:   QualityUnknown,
		}
	}

	return capacity, nil
}

// WSL2CapacityRequirement describes the minimum effective WSL2 capacity a
// workload needs. Zero fields are not required.
type WSL2CapacityRequirement struct {
	// MemoryMB is the required available memory in megabytes.
	MemoryMB int64
	// CPUMillis is the required available CPU in millicores.
	CPUMillis int64
	// DiskMB is the required available disk space in megabytes.
	DiskMB int64
}

// ValidateEnvironment reports typed Unsupported diagnoses for gaps between
// the detected WSL2 environment and the BaseHarbor expectations: a registered
// distribution, running systemd and a usable container runtime. Each diagnosis
// names a safe next action instead of degrading silently.
func (d *WSL2Detector) ValidateEnvironment() error {
	if !d.env.IsWSL2 {
		return NewUnsupported("wsl2.environment",
			"not running in a WSL2 environment",
			"verify WSL2 is installed and configured",
			"install WSL2 or use a native Linux environment")
	}
	if strings.TrimSpace(d.env.DistroName) == "" {
		return NewUnsupported("wsl2.distro",
			"WSL2 distribution is not registered or /etc/os-release is unreadable",
			"register a distribution with 'wsl --install <Distro>'",
			"install or register a WSL2 distribution and retry detection")
	}
	if !d.env.HasSystemd {
		return NewUnsupported("wsl2.systemd",
			"systemd is not running inside WSL2",
			"enable systemd in /etc/wsl.conf with '[boot] systemd=true'",
			"enable systemd in /etc/wsl.conf and restart WSL2 with 'wsl --shutdown'")
	}
	if d.env.RuntimeType == "" || d.env.RuntimeType == "none" {
		return NewUnsupported("wsl2.runtime",
			"no container runtime detected inside WSL2",
			"install Docker or Podman inside WSL2 or enable Docker Desktop integration",
			"install a supported container runtime and retry detection")
	}
	return nil
}

// CheckCapacity verifies the observed WSL2 capacity against a required budget.
// Only WSL2-observed evidence counts; host resources never substitute for the
// WSL2 budget. Unavailable observations (QualityUnknown) and insufficient
// capacity both return typed Unsupported diagnoses with safe next actions.
func (d *WSL2Detector) CheckCapacity(required WSL2CapacityRequirement) error {
	capacity, err := d.GetWSL2Capacity()
	if err != nil {
		return err
	}

	checks := []struct {
		metric     string
		unit       string
		observed   ResourceObservation
		requiredMB int64
	}{
		{"memory", "MB", capacity.MemoryMB, required.MemoryMB},
		{"CPU", "millicores", capacity.CPUMillis, required.CPUMillis},
		{"disk", "MB", capacity.DiskMB, required.DiskMB},
	}
	for _, check := range checks {
		metric := strings.ToLower(check.metric)
		if check.observed.Quality == QualityUnknown {
			return NewUnsupported("wsl2.capacity."+metric,
				fmt.Sprintf("%s capacity evidence is unavailable", check.metric),
				"verify the WSL2 resource source for "+check.metric+" is readable",
				"restart WSL2 (wsl --shutdown) and retry capacity detection")
		}
		if check.requiredMB > 0 && check.observed.Value < check.requiredMB {
			return NewUnsupported("wsl2.capacity."+metric+".insufficient",
				fmt.Sprintf("available %s capacity is %d %s, below the required %d %s",
					check.metric, check.observed.Value, check.unit, check.requiredMB, check.unit),
				"free "+check.metric+" resources inside WSL2 or raise the WSL2 budget",
				"adjust the WSL2 resource limits or reduce the workload and retry")
		}
	}

	return nil
}

// WSL2Capacity represents the effective WSL2 resource capacity.
type WSL2Capacity struct {
	// MemoryMB is the available memory in WSL2 (MB).
	MemoryMB ResourceObservation

	// CPUMillis is the available CPU in WSL2 (millicores).
	CPUMillis ResourceObservation

	// DiskMB is the available disk space in WSL2 (MB).
	DiskMB ResourceObservation
}

// getMemoryCapacity extracts WSL2 memory capacity from /proc/meminfo.
func (d *WSL2Detector) getMemoryCapacity(capacity *WSL2Capacity) error {
	data, err := d.fs.ReadFile("/proc/meminfo")
	if err != nil {
		return NewUnsupported("wsl2.memory",
			"cannot read /proc/meminfo: "+err.Error(),
			"verify WSL2 kernel is accessible",
			"restart WSL2 or check kernel configuration")
	}

	var memAvailableKB int64
	var memTotalKB int64

	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if _, err := fmt.Sscanf(fields[1], "%d", &memAvailableKB); err == nil {
					// Found MemAvailable, use it
					capacity.MemoryMB = ResourceObservation{
						Value:     memAvailableKB / 1024, // Convert KB to MB
						Source:    "wsl2-proc-meminfo-available",
						Timestamp: time.Now(),
						Quality:   QualityMeasured,
					}
					return nil
				}
			}
		}
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if _, err := fmt.Sscanf(fields[1], "%d", &memTotalKB); err == nil {
					// Store as fallback
					continue
				}
			}
		}
	}

	// Fallback to MemTotal if MemAvailable not found
	if memTotalKB > 0 {
		capacity.MemoryMB = ResourceObservation{
			Value:     memTotalKB / 1024, // Convert KB to MB
			Source:    "wsl2-proc-meminfo-total",
			Timestamp: time.Now(),
			Quality:   QualityEstimated,
		}
		return nil
	}

	return NewUnsupported("wsl2.memory",
		"cannot parse memory information from /proc/meminfo",
		"verify /proc/meminfo is readable and contains MemAvailable or MemTotal",
		"check WSL2 kernel configuration")
}

// getCPUCapacity extracts WSL2 CPU capacity from /proc/cpuinfo.
func (d *WSL2Detector) getCPUCapacity(capacity *WSL2Capacity) error {
	data, err := d.fs.ReadFile("/proc/cpuinfo")
	if err != nil {
		return NewUnsupported("wsl2.cpu",
			"cannot read /proc/cpuinfo: "+err.Error(),
			"verify WSL2 kernel is accessible",
			"restart WSL2 or check kernel configuration")
	}

	// Count CPU cores
	cpuCount := 0
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "processor") {
			cpuCount++
		}
	}

	if cpuCount > 0 {
		capacity.CPUMillis = ResourceObservation{
			Value:     int64(cpuCount) * 1000, // Each core = 1000 millicores
			Source:    "wsl2-proc-cpuinfo",
			Timestamp: time.Now(),
			Quality:   QualityMeasured,
		}
		return nil
	}

	return NewUnsupported("wsl2.cpu",
		"cannot detect CPU information from /proc/cpuinfo",
		"verify /proc/cpuinfo is readable and contains processor entries",
		"check WSL2 kernel configuration")
}

// getDiskCapacity extracts WSL2 disk capacity through the injected disk
// observation source. Failures return a typed Unsupported error so the
// caller can mark the disk observation unknown instead of fabricating an
// estimate.
func (d *WSL2Detector) getDiskCapacity(capacity *WSL2Capacity) error {
	// Get WSL2 root path
	wslPath := d.envOrDefault("WSL_ROOT", "/")

	// Verify filesystem is accessible
	info, err := d.fs.Stat(wslPath)
	if err != nil {
		return NewUnsupported("wsl2.disk",
			"cannot access WSL2 filesystem: "+err.Error(),
			"verify WSL2 filesystem is mounted and accessible",
			"check WSL2 configuration and restart if needed")
	}

	if !info.IsDir {
		return NewUnsupported("wsl2.disk",
			"WSL2 path is not a directory",
			"verify WSL2 root path configuration",
			"set WSL_ROOT environment variable or use default")
	}

	// Observe available disk space through the injected disk source so
	// fixture tests never touch the real host disk.
	availableBytes, err := d.diskStat(wslPath)
	if err != nil {
		return NewUnsupported("wsl2.disk",
			"cannot observe available disk space: "+err.Error(),
			"verify the WSL2 filesystem supports capacity observation",
			"restart WSL2 (wsl --shutdown) and retry capacity detection")
	}

	// Calculate available disk space in MB
	availableMB := int64(availableBytes / (1024 * 1024))

	capacity.DiskMB = ResourceObservation{
		Value:     availableMB,
		Source:    "wsl2-disk-available",
		Timestamp: time.Now(),
		Quality:   QualityMeasured,
	}

	return nil
}
