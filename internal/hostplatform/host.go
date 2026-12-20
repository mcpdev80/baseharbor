// Package hostplatform provides focused host and observation interfaces for adapters.
//
// It defines minimal shared contracts for platform identity, resource observations,
// trust stores, filesystem operations, ephemeral materials, browser access, terminal
// capabilities and service capabilities.
//
// These interfaces are intentionally narrow to allow adapters to implement
// only the capabilities they need without inheriting full platform stacks.
package hostplatform

// PlatformIdentity represents a unique host platform identifier.
//
// This is used to distinguish between different runtime environments
// and to validate endpoint ownership in multi-tenant scenarios.
type PlatformIdentity interface {
	// PlatformID returns a unique, stable identifier for this platform instance.
	PlatformID() string

	// PlatformType returns the platform kind (e.g., "docker", "podman", "kubernetes").
	PlatformType() string
}

// HostResourceObservations contains host-level resource evidence without VM budget constraints.
//
// This is a generic host property that adapters can use to report available resources
// independent of virtual machine or container budget limits.
type HostResourceObservations interface {
	// AvailableMemoryMB returns available memory in megabytes for the host.
	AvailableMemoryMB() int64

	// AvailableCPUMillis returns available CPU capacity in millicores.
	AvailableCPUMillis() int64

	// DiskAvailableMB returns available disk space in megabytes.
	DiskAvailableMB() int64
}

// TrustStore provides access to trust anchors and certificate validation.
//
// Adapters can use this to verify TLS connections or validate signatures
// without implementing their own trust management.
type TrustStore interface {
	// ValidateCertificate checks if a certificate is trusted by the host.
	ValidateCertificate(certPEM []byte) error

	// GetRootCAs returns the root certificate authorities in PEM format.
	GetRootCAs() [][]byte
}

// Filesystem provides host filesystem operations.
//
// This abstracts file I/O to allow adapters to work with different
// storage backends (local, network, containerized).
type Filesystem interface {
	// ReadFile reads a file from the host filesystem.
	ReadFile(path string) ([]byte, error)

	// WriteFile writes data to a file on the host filesystem.
	WriteFile(path string, data []byte, perm uint32) error

	// Stat returns metadata about a file or directory.
	Stat(path string) (FileInfo, error)

	// MkdirAll creates a directory and all parent directories.
	MkdirAll(path string, perm uint32) error
}

// FileInfo contains metadata about a filesystem entry.
type FileInfo struct {
	Name    string
	Size    int64
	Mode    uint32
	IsDir   bool
	ModTime int64
}

// SecureEphemeralMaterial provides temporary, securely-deleted materials.
//
// This is used for short-lived secrets, tokens or temporary files that must
// not persist after use.
type SecureEphemeralMaterial interface {
	// Create creates a new ephemeral material with the given content.
	Create(content []byte) (EphemeralHandle, error)

	// Revoke immediately invalidates and deletes the material.
	Revoke(handle EphemeralHandle) error
}

// EphemeralHandle is a reference to an ephemeral material.
type EphemeralHandle interface {
	// ID returns the unique identifier of this handle.
	ID() string
}

// BrowserOpen provides browser launch capabilities.
//
// Adapters can use this to open URLs in the host's default browser
// without implementing platform-specific browser detection.
type BrowserOpen interface {
	// OpenURL launches the default browser with the given URL.
	OpenURL(url string) error
}

// TerminalCapabilities describes the terminal environment capabilities.
//
// This allows adapters to detect terminal features like color support,
// interactive mode, or terminal size.
type TerminalCapabilities interface {
	// SupportsColor returns true if the terminal supports color output.
	SupportsColor() bool

	// IsInteractive returns true if running in an interactive terminal.
	IsInteractive() bool

	// Size returns the current terminal width and height.
	Size() (width int, height int)
}

// ServiceCapabilities describes what services a platform can provide.
//
// This is used by adapters to advertise their capabilities and allow
// the orchestrator to select appropriate providers.
type ServiceCapabilities interface {
	// SupportsService returns true if the platform can provide the named service.
	SupportsService(serviceName string) bool

	// ListServices returns all services this platform can provide.
	ListServices() []string
}
