package hostplatform

import (
	"fmt"
)

// FakePlatformIdentity is a deterministic fake implementation of PlatformIdentity for testing.
type FakePlatformIdentity struct {
	PlatformIDValue   string
	PlatformTypeValue string
}

// PlatformID returns the configured platform ID.
func (f *FakePlatformIdentity) PlatformID() string {
	return f.PlatformIDValue
}

// PlatformType returns the configured platform type.
func (f *FakePlatformIdentity) PlatformType() string {
	return f.PlatformTypeValue
}

// FakeHostResourceObservations is a deterministic fake implementation of HostResourceObservations.
type FakeHostResourceObservations struct {
	AvailableMemoryMBValue  ResourceObservation
	AvailableCPUMillisValue ResourceObservation
	DiskAvailableMBValue    ResourceObservation
}

// AvailableMemoryMB returns the configured available memory.
func (f *FakeHostResourceObservations) AvailableMemoryMB() ResourceObservation {
	return f.AvailableMemoryMBValue
}

// AvailableCPUMillis returns the configured available CPU.
func (f *FakeHostResourceObservations) AvailableCPUMillis() ResourceObservation {
	return f.AvailableCPUMillisValue
}

// DiskAvailableMB returns the configured available disk space.
func (f *FakeHostResourceObservations) DiskAvailableMB() ResourceObservation {
	return f.DiskAvailableMBValue
}

// FakeTrustStore is a deterministic fake implementation of TrustStore for testing.
type FakeTrustStore struct {
	ValidateCertificateFunc func(certPEM []byte) error
	GetRootCAsFunc          func() [][]byte
}

// ValidateCertificate validates a certificate using the configured function.
func (f *FakeTrustStore) ValidateCertificate(certPEM []byte) error {
	if f.ValidateCertificateFunc != nil {
		return f.ValidateCertificateFunc(certPEM)
	}
	return nil
}

// GetRootCAs returns root CAs using the configured function.
func (f *FakeTrustStore) GetRootCAs() [][]byte {
	if f.GetRootCAsFunc != nil {
		return f.GetRootCAsFunc()
	}
	return [][]byte{}
}

// FakeFilesystem is a deterministic fake implementation of Filesystem for testing.
type FakeFilesystem struct {
	// Storage maps paths to file contents.
	Storage map[string][]byte
	// Modes maps paths to file permissions.
	Modes map[string]uint32
	// IsDir tracks which paths are directories.
	IsDir map[string]bool

	ReadFileFunc  func(path string) ([]byte, error)
	WriteFileFunc func(path string, data []byte, perm uint32) error
	StatFunc      func(path string) (FileInfo, error)
	MkdirAllFunc  func(path string, perm uint32) error
}

// NewFakeFilesystem creates a new fake filesystem with empty storage.
func NewFakeFilesystem() *FakeFilesystem {
	return &FakeFilesystem{
		Storage: make(map[string][]byte),
		Modes:   make(map[string]uint32),
		IsDir:   make(map[string]bool),
	}
}

// ReadFile reads a file using the configured function or from storage.
func (f *FakeFilesystem) ReadFile(path string) ([]byte, error) {
	if f.ReadFileFunc != nil {
		return f.ReadFileFunc(path)
	}
	data, ok := f.Storage[path]
	if !ok {
		return nil, fmt.Errorf("file not found: %s", path)
	}
	return data, nil
}

// WriteFile writes a file using the configured function or to storage.
func (f *FakeFilesystem) WriteFile(path string, data []byte, perm uint32) error {
	if f.WriteFileFunc != nil {
		return f.WriteFileFunc(path, data, perm)
	}
	f.Storage[path] = data
	f.Modes[path] = perm
	return nil
}

// Stat returns file metadata using the configured function or from storage.
func (f *FakeFilesystem) Stat(path string) (FileInfo, error) {
	if f.StatFunc != nil {
		return f.StatFunc(path)
	}
	data, exists := f.Storage[path]
	isDir, isDirExists := f.IsDir[path]

	if !exists && !isDirExists {
		return FileInfo{}, fmt.Errorf("file not found: %s", path)
	}

	mode, _ := f.Modes[path]
	return FileInfo{
		Name:  path,
		Size:  int64(len(data)),
		Mode:  mode,
		IsDir: isDir,
	}, nil
}

// MkdirAll creates directories using the configured function or in storage.
func (f *FakeFilesystem) MkdirAll(path string, perm uint32) error {
	if f.MkdirAllFunc != nil {
		return f.MkdirAllFunc(path, perm)
	}
	f.IsDir[path] = true
	f.Modes[path] = perm
	return nil
}

// FakeSecureEphemeralMaterial is a deterministic fake implementation of SecureEphemeralMaterial.
type FakeSecureEphemeralMaterial struct {
	CreateFunc func(content []byte) (EphemeralHandle, error)
	RevokeFunc func(handle EphemeralHandle) error

	// Created tracks created handles for testing.
	Created []EphemeralHandle
	// Revoked tracks revoked handles for testing.
	Revoked []EphemeralHandle
}

// Create creates ephemeral material using the configured function.
func (f *FakeSecureEphemeralMaterial) Create(content []byte) (EphemeralHandle, error) {
	if f.CreateFunc != nil {
		return f.CreateFunc(content)
	}
	handle := &fakeEphemeralHandle{IDValue: fmt.Sprintf("ephemeral-%d", len(f.Created)+1)}
	f.Created = append(f.Created, handle)
	return handle, nil
}

// Revoke revokes ephemeral material using the configured function.
func (f *FakeSecureEphemeralMaterial) Revoke(handle EphemeralHandle) error {
	if f.RevokeFunc != nil {
		return f.RevokeFunc(handle)
	}
	f.Revoked = append(f.Revoked, handle)
	return nil
}

// fakeEphemeralHandle is a simple implementation of EphemeralHandle for testing.
type fakeEphemeralHandle struct {
	IDValue string
}

// ID returns the handle identifier.
func (f *fakeEphemeralHandle) ID() string {
	return f.IDValue
}

// FakeBrowserOpen is a deterministic fake implementation of BrowserOpen for testing.
type FakeBrowserOpen struct {
	OpenURLFunc func(url string) error

	// OpenedURLs tracks URLs that were opened for testing.
	OpenedURLs []string
}

// OpenURL opens a URL using the configured function or records it.
func (f *FakeBrowserOpen) OpenURL(url string) error {
	if f.OpenURLFunc != nil {
		return f.OpenURLFunc(url)
	}
	f.OpenedURLs = append(f.OpenedURLs, url)
	return nil
}

// FakeTerminalCapabilities is a deterministic fake implementation of TerminalCapabilities.
type FakeTerminalCapabilities struct {
	SupportsColorValue bool
	IsInteractiveValue bool
	WidthValue         int
	HeightValue        int
}

// SupportsColor returns the configured color support.
func (f *FakeTerminalCapabilities) SupportsColor() bool {
	return f.SupportsColorValue
}

// IsInteractive returns the configured interactive mode.
func (f *FakeTerminalCapabilities) IsInteractive() bool {
	return f.IsInteractiveValue
}

// Size returns the configured terminal size.
func (f *FakeTerminalCapabilities) Size() (int, int) {
	return f.WidthValue, f.HeightValue
}

// FakeServiceCapabilities is a deterministic fake implementation of ServiceCapabilities.
type FakeServiceCapabilities struct {
	SupportsServiceFunc func(serviceName string) bool
	ListServicesFunc    func() []string
}

// SupportsService returns true if the service is supported using the configured function.
func (f *FakeServiceCapabilities) SupportsService(serviceName string) bool {
	if f.SupportsServiceFunc != nil {
		return f.SupportsServiceFunc(serviceName)
	}
	return false
}

// ListServices returns all services using the configured function.
func (f *FakeServiceCapabilities) ListServices() []string {
	if f.ListServicesFunc != nil {
		return f.ListServicesFunc()
	}
	return []string{}
}
