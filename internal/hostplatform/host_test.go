package hostplatform_test

import (
	"testing"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

func TestFakePlatformIdentity(t *testing.T) {
	fake := &hostplatform.FakePlatformIdentity{
		PlatformIDValue:   "test-platform-123",
		PlatformTypeValue: "docker",
	}

	if got := fake.PlatformID(); got != "test-platform-123" {
		t.Errorf("PlatformID() = %v, want %v", got, "test-platform-123")
	}

	if got := fake.PlatformType(); got != "docker" {
		t.Errorf("PlatformType() = %v, want %v", got, "docker")
	}
}

func TestFakeHostResourceObservations(t *testing.T) {
	fake := &hostplatform.FakeHostResourceObservations{
		AvailableMemoryMBValue:  hostplatform.ResourceObservation{Value: 8192},
		AvailableCPUMillisValue: hostplatform.ResourceObservation{Value: 4000},
		DiskAvailableMBValue:    hostplatform.ResourceObservation{Value: 50000},
	}

	if got := fake.AvailableMemoryMB().Value; got != 8192 {
		t.Errorf("AvailableMemoryMB() = %v, want %v", got, int64(8192))
	}

	if got := fake.AvailableCPUMillis().Value; got != 4000 {
		t.Errorf("AvailableCPUMillis() = %v, want %v", got, int64(4000))
	}

	if got := fake.DiskAvailableMB().Value; got != 50000 {
		t.Errorf("DiskAvailableMB() = %v, want %v", got, int64(50000))
	}
}

func TestFakeTrustStore(t *testing.T) {
	fake := &hostplatform.FakeTrustStore{
		ValidateCertificateFunc: func(certPEM []byte) error {
			if len(certPEM) == 0 {
				return nil
			}
			return nil
		},
		GetRootCAsFunc: func() [][]byte {
			return [][]byte{[]byte("root-ca-1"), []byte("root-ca-2")}
		},
	}

	if err := fake.ValidateCertificate([]byte("cert-data")); err != nil {
		t.Errorf("ValidateCertificate() error = %v, want nil", err)
	}

	cas := fake.GetRootCAs()
	if len(cas) != 2 {
		t.Errorf("GetRootCAs() returned %d CAs, want 2", len(cas))
	}
}

func TestFakeFilesystem(t *testing.T) {
	fake := hostplatform.NewFakeFilesystem()

	// Test WriteFile and ReadFile
	testData := []byte("test content")
	if err := fake.WriteFile("/test/file.txt", testData, 0644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	readData, err := fake.ReadFile("/test/file.txt")
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}

	if string(readData) != string(testData) {
		t.Errorf("ReadFile() = %v, want %v", string(readData), string(testData))
	}

	// Test MkdirAll and Stat
	if err := fake.MkdirAll("/test/dir", 0755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	info, err := fake.Stat("/test/dir")
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}

	if !info.IsDir {
		t.Errorf("Stat() IsDir = %v, want true", info.IsDir)
	}

	// Test file not found
	_, err = fake.ReadFile("/nonexistent")
	if err == nil {
		t.Error("ReadFile() for nonexistent file should return error")
	}
}

func TestFakeSecureEphemeralMaterial(t *testing.T) {
	fake := &hostplatform.FakeSecureEphemeralMaterial{}

	content := []byte("secret-data")
	handle, err := fake.Create(content)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if handle.ID() == "" {
		t.Error("Create() returned handle with empty ID")
	}

	if len(fake.Created) != 1 {
		t.Errorf("Create() tracked %d handles, want 1", len(fake.Created))
	}

	if err := fake.Revoke(handle); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}

	if len(fake.Revoked) != 1 {
		t.Errorf("Revoke() tracked %d revocations, want 1", len(fake.Revoked))
	}
}

func TestFakeBrowserOpen(t *testing.T) {
	fake := &hostplatform.FakeBrowserOpen{}

	testURL := "https://example.com"
	if err := fake.OpenURL(testURL); err != nil {
		t.Fatalf("OpenURL() error = %v", err)
	}

	if len(fake.OpenedURLs) != 1 {
		t.Errorf("OpenURL() tracked %d URLs, want 1", len(fake.OpenedURLs))
	}

	if fake.OpenedURLs[0] != testURL {
		t.Errorf("OpenURL() tracked URL = %v, want %v", fake.OpenedURLs[0], testURL)
	}
}

func TestFakeTerminalCapabilities(t *testing.T) {
	fake := &hostplatform.FakeTerminalCapabilities{
		SupportsColorValue: true,
		IsInteractiveValue: true,
		WidthValue:         120,
		HeightValue:        40,
	}

	if !fake.SupportsColor() {
		t.Error("SupportsColor() = false, want true")
	}

	if !fake.IsInteractive() {
		t.Error("IsInteractive() = false, want true")
	}

	width, height := fake.Size()
	if width != 120 || height != 40 {
		t.Errorf("Size() = (%d, %d), want (120, 40)", width, height)
	}
}

func TestFakeServiceCapabilities(t *testing.T) {
	fake := &hostplatform.FakeServiceCapabilities{
		SupportsServiceFunc: func(serviceName string) bool {
			return serviceName == "database" || serviceName == "cache"
		},
		ListServicesFunc: func() []string {
			return []string{"database", "cache", "queue"}
		},
	}

	if !fake.SupportsService("database") {
		t.Error("SupportsService('database') = false, want true")
	}

	if !fake.SupportsService("cache") {
		t.Error("SupportsService('cache') = false, want true")
	}

	if fake.SupportsService("unknown") {
		t.Error("SupportsService('unknown') = true, want false")
	}

	services := fake.ListServices()
	if len(services) != 3 {
		t.Errorf("ListServices() returned %d services, want 3", len(services))
	}
}
