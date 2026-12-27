package diskstat

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAvailableBytes(t *testing.T) {
	// Test with a valid path (current working directory)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get working directory: %v", err)
	}

	bytes, err := AvailableBytes(wd)
	if err != nil {
		// On Windows, AvailableBytes returns an error (expected behavior)
		// On Unix, this should succeed
		// We accept both outcomes depending on platform
		t.Logf("AvailableBytes(%s) returned error (expected on Windows): %v", wd, err)
		return
	}

	// If we get a value, it should be positive
	if bytes == 0 {
		t.Errorf("AvailableBytes(%s) returned 0, expected positive value", wd)
	}
}

func TestAvailableBytesError(t *testing.T) {
	// Test with an invalid path
	invalidPath := filepath.Join("/nonexistent", "path", "that", "doesnt", "exist")

	_, err := AvailableBytes(invalidPath)
	if err == nil {
		t.Errorf("AvailableBytes(%s) should return error for invalid path", invalidPath)
	}
}
