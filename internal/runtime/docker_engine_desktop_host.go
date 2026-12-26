package runtime

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

func macOSDockerDesktopWorkstationSocket() string {
	uid := os.Geteuid()
	if !hostplatform.IsDarwin() || uid <= 0 || os.Getuid() != uid {
		return ""
	}
	account, err := user.LookupId(strconv.Itoa(uid))
	if err != nil || !filepath.IsAbs(account.HomeDir) {
		return ""
	}
	socket := filepath.Join(account.HomeDir, ".docker", "run", "docker.sock")
	resolved, err := filepath.EvalSymlinks(socket)
	if err != nil || resolved != socket {
		return ""
	}
	info, err := os.Lstat(socket)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return ""
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(uid) {
		return ""
	}
	return "unix://" + socket
}

// hostDesktopVMUser reports the host user whose Docker Desktop installation owns the Desktop VM sockets.
func hostDesktopVMUser() (string, error) {
	account, err := user.Current()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(account.Username), nil
}

// desktopVMHostPaths resolves the Docker Desktop settings locations and the Desktop VM socket candidates the discovery probes, each in probe order; socket symlinks are resolved on both sides at match time.
func desktopVMHostPaths() (settings, sockets []string, err error) {
	home, err := os.UserHomeDir()
	if hostplatform.IsDarwin() {
		var account *user.User
		account, err = user.LookupId(strconv.Itoa(os.Geteuid()))
		if err == nil {
			home = account.HomeDir
		}
	}
	if err != nil {
		return nil, nil, err
	}
	macSettings := filepath.Join(home, "Library", "Group Containers", "group.com.docker")
	settings = []string{
		filepath.Join(home, ".docker", "desktop", "settings-store.json"),
		filepath.Join(macSettings, "settings.json"),
	}
	if hostplatform.IsDarwin() {
		settings = []string{
			filepath.Join(macSettings, "settings-store.json"),
			filepath.Join(macSettings, "settings.json"),
		}
	}
	sockets = []string{
		filepath.Join(home, ".docker", "desktop", "docker.sock"),
		filepath.Join(home, ".docker", "run", "docker.sock"),
		filepath.Join(home, "Library", "Containers", "com.docker.docker", "Data", "docker.sock"),
	}
	return settings, sockets, nil
}
