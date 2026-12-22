package hostplatform_test

import (
	"runtime"
	"testing"
)

// skipNativeWindows skips a fixture-driven WSL2 detection test on a native
// Windows host. WSL2 always presents a Linux kernel to Go, so the fixture
// detection path is only reachable when runtime.GOOS != "windows"; on native
// Windows, WSL2Detector.Detect reports the native Windows environment by
// design and never evaluates the injected /proc fixtures. The fixture
// detection path stays covered by the Linux package runs and the macOS
// conformance lane, and native Windows behavior keeps its dedicated
// coverage in wsl2_windows_test.go. Card 0429-026 introduced the native
// Windows conformance lane, which surfaced these platform-bound tests.
func skipNativeWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("WSL2 fixture detection requires a non-Windows host; native Windows behavior is covered by wsl2_windows_test.go")
	}
}
