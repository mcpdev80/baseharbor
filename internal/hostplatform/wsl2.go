package hostplatform

import (
	"bufio"
	"fmt"
	"os"
	"runtime"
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
}

// NewWSL2Detector creates a new WSL2 detector using the real OS filesystem.
func NewWSL2Detector() *WSL2Detector {
	return &WSL2Detector{
		env: &WSL2Environment{},
		fs:  NewOSFilesystem(),
	}
}

// NewWSL2DetectorWithFilesystem creates a new WSL2 detector with a custom filesystem.
func NewWSL2DetectorWithFilesystem(fs Filesystem) *WSL2Detector {
	return &WSL2Detector{
		env: &WSL2Environment{},
		fs:  fs,
	}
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
func (d *WSL2Detector) PlatformID() string {
	if d.env.IsWSL2 && d.env.DistroName != "" {
		return "wsl2-" + d.env.DistroName
	}
	return "wsl2-unknown"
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

	// Check DOCKER_HOST environment variable
	if dockerHost := os.Getenv("DOCKER_HOST"); dockerHost != "" {
		return strings.Contains(dockerHost, "desktop") ||
			strings.Contains(dockerHost, "docker-desktop")
	}

	return false
}

// detectWindowsMounts detects Windows mount points in WSL2.
func (d *WSL2Detector) detectWindowsMounts() []string {
	mounts := []string{}

	// Common Windows drive mount points in WSL2
	windowsMounts := []string{
		"/mnt/c",
		"/mnt/d",
		"/mnt/e",
		"/mnt/f",
	}

	for _, mount := range windowsMounts {
		if info, err := d.fs.Stat(mount); err == nil && info.IsDir {
			mounts = append(mounts, mount)
		}
	}

	return mounts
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

	// Check for local Docker in user space
	if _, err := d.fs.Stat(os.Getenv("HOME") + "/.docker/run/docker.sock"); err == nil {
		return "docker-engine"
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
		// Disk errors are logged but don't prevent capacity retrieval
		// The disk observation will have QualityUnknown
		capacity.DiskMB = ResourceObservation{
			Value:     0,
			Source:    "wsl2-disk-unsupported",
			Timestamp: time.Now(),
			Quality:   QualityUnknown,
		}
	}

	return capacity, nil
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

// getDiskCapacity extracts WSL2 disk capacity using the filesystem interface.
func (d *WSL2Detector) getDiskCapacity(capacity *WSL2Capacity) error {
	// Get WSL2 root path
	wslPath := GetEnv("WSL_ROOT", "/")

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

	// Try to get actual disk capacity using platform-specific method
	// This will fail gracefully if the filesystem doesn't support it (e.g., fake filesystem in tests)
	availableBytes, err := diskstat.AvailableBytes(wslPath)
	if err != nil {
		// Fallback: provide a conservative estimate
		// In production with real filesystem, this would be measured
		capacity.DiskMB = ResourceObservation{
			Value:     0,
			Source:    "wsl2-filesystem-check",
			Timestamp: time.Now(),
			Quality:   QualityEstimated,
		}
		return nil
	}

	// Calculate available disk space in MB
	availableMB := availableBytes / (1024 * 1024)

	capacity.DiskMB = ResourceObservation{
		Value:     int64(availableMB),
		Source:    "wsl2-disk-available",
		Timestamp: time.Now(),
		Quality:   QualityMeasured,
	}

	return nil
}
