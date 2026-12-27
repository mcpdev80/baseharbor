package hostplatform

import (
	"context"
	"runtime"
)

// LaunchFunc executes a host command with the given argv. It injects the
// platform-specific process creation into the caller so the host platform
// boundary never imports os/exec itself.
type LaunchFunc func(ctx context.Context, command string, args []string) error

// DefaultBrowserOpen launches URLs through the host's default browser using the
// platform command selection centralised by the host platform boundary.
//
// Launch runs the resolved command; callers keep full control over process
// creation and error semantics.
type DefaultBrowserOpen struct {
	// Launch executes the resolved launcher command for the current platform.
	Launch LaunchFunc
}

// NewDefaultBrowserOpen returns a DefaultBrowserOpen that selects the platform
// launcher command and delegates execution to launch.
func NewDefaultBrowserOpen(launch LaunchFunc) *DefaultBrowserOpen {
	return &DefaultBrowserOpen{Launch: launch}
}

// launcherFor returns the host launcher command and its arguments for the given
// URL on the current platform. The selection is the single shared decision for
// browser handoff; it preserves the historical Linux, macOS and Windows
// outcomes so callers observe the same behaviour as before the boundary.
func launcherFor(url string) (string, []string) {
	switch runtime.GOOS {
	case "darwin":
		return "open", []string{url}
	case "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", url}
	default:
		return "xdg-open", []string{url}
	}
}

// OpenURL launches the default browser with the given URL.
func (b *DefaultBrowserOpen) OpenURL(url string) error {
	command, args := launcherFor(url)
	return b.Launch(context.Background(), command, args)
}
