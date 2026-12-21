package hostplatform

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"time"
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
}

// WSL2Detector provides WSL2 detection and validation.
type WSL2Detector struct {
	env *WSL2Environment
}

// NewWSL2Detector creates a new WSL2 detector.
func NewWSL2Detector() *WSL2Detector {
	return &WSL2Detector{
		env: &WSL2Environment{},
	}
}

// Detect performs WSL2 detection and returns the environment information.
func (d *WSL2Detector) Detect() (*WSL2Environment, error) {
	// Check for WSL2 via /proc/version
	procVersion, err := os.ReadFile("/proc/version")
	if err != nil {
		// If we can't read /proc/version, we're not in WSL2
		d.env.IsWSL2 = false
		return d.env, nil
	}

	versionStr := string(procVersion)
	d.env.IsWSL2 = strings.Contains(strings.ToLower(versionStr), "microsoft") ||
		strings.Contains(strings.ToLower(versionStr), "wsl2")

	if d.env.IsWSL2 {
		// Extract kernel version
		parts := strings.Fields(versionStr)
		if len(parts) > 2 {
			d.env.KernelVersion = parts[2]
		}

		// Check for WSL2 distribution name
		distroPath := "/etc/os-release"
		if data, err := os.ReadFile(distroPath); err == nil {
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

// checkSystemd checks if systemd is available and running.
func (d *WSL2Detector) checkSystemd() bool {
	// Check if systemd is running by checking /run/systemd/system
	if _, err := os.Stat("/run/systemd/system"); err == nil {
		return true
	}

	// Alternative: check if systemd is PID 1
	// This is more reliable in containers
	if data, err := os.ReadFile("/proc/1/comm"); err == nil {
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
		if _, err := os.Stat(socket); err == nil {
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

	// Get disk capacity
	if err := d.getDiskCapacity(capacity); err != nil {
		return nil, err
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
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return NewUnsupported("wsl2.memory",
			"cannot read /proc/meminfo: "+err.Error(),
			"verify WSL2 kernel is accessible",
			"restart WSL2 or check kernel configuration")
	}

	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				var memKB int64
				if _, err := fmt.Sscanf(fields[1], "%d", &memKB); err == nil {
					capacity.MemoryMB = ResourceObservation{
						Value:     memKB / 1024, // Convert KB to MB
						Source:    "wsl2-proc-meminfo",
						Timestamp: time.Now(),
						Quality:   QualityMeasured,
					}
					return nil
				}
			}
		}
	}

	return NewUnsupported("wsl2.memory",
		"cannot parse memory information from /proc/meminfo",
		"verify /proc/meminfo is readable and contains MemTotal",
		"check WSL2 kernel configuration")
}

// getCPUCapacity extracts WSL2 CPU capacity from /proc/cpuinfo.
func (d *WSL2Detector) getCPUCapacity(capacity *WSL2Capacity) error {
	data, err := os.ReadFile("/proc/cpuinfo")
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

// getDiskCapacity extracts WSL2 disk capacity.
func (d *WSL2Detector) getDiskCapacity(capacity *WSL2Capacity) error {
	// Try to read disk usage from /proc/mounts or use stat on a known path
	// Since we can't use syscall, we'll use a simpler approach with os.Stat
	// and estimate based on available information

	// Check if we can access the WSL2 filesystem
	wslPath := os.Getenv("WSL_ROOT")
	if wslPath == "" {
		wslPath = "/"
	}

	info, err := os.Stat(wslPath)
	if err != nil {
		return NewUnsupported("wsl2.disk",
			"cannot access WSL2 filesystem: "+err.Error(),
			"verify WSL2 filesystem is mounted and accessible",
			"check WSL2 configuration and restart if needed")
	}

	if !info.IsDir() {
		return NewUnsupported("wsl2.disk",
			"WSL2 path is not a directory",
			"verify WSL2 root path configuration",
			"set WSL_ROOT environment variable or use default")
	}

	// For now, we'll use a conservative estimate
	// In a real implementation, this would use proper disk space detection
	// but we're constrained by the no-syscall requirement
	capacity.DiskMB = ResourceObservation{
		Value:     0, // Will be determined by actual implementation
		Source:    "wsl2-filesystem-check",
		Timestamp: time.Now(),
		Quality:   QualityEstimated,
	}

	return nil
}
