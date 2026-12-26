package runtime

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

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

// dockerDesktopVMProbes is the injectable Docker Desktop discovery/observation probe surface behind the host-platform boundary.
type dockerDesktopVMProbes struct {
	// desktopVMHostPaths resolves the Docker Desktop settings locations and the Desktop VM socket candidates, each in probe order.
	desktopVMHostPaths func() (settings, sockets []string, err error)
	// readFile reads a Docker Desktop settings file.
	readFile func(path string) ([]byte, error)
	// stat probes a host filesystem path, e.g. the Desktop VM's run socket.
	stat func(path string) (hostplatform.FileInfo, error)
	// evalSymlinks resolves the symlinks of a host filesystem path.
	evalSymlinks func(path string) (string, error)
	// runCLI probes the Docker CLI bound to the verified endpoint.
	runCLI func(ctx context.Context, endpoint string, args []string) ([]byte, error)
	// hostUser reports the host user whose Docker Desktop installation owns the Desktop sockets.
	hostUser func() (string, error)
	// now is the capacity freshness clock.
	now func() time.Time
}

// DockerDesktopVMDiscovery is the Docker Desktop discovery/observation adapter: it discovers a Desktop VM behind the verified endpoint and yields the proof, or fails closed on any evidence gap.
type DockerDesktopVMDiscovery struct {
	probes                     dockerDesktopVMProbes
	macOSWorkstationSocket     func() string
	macOSWorkstationSharesSafe func(string, []string) bool
}

// NewDockerDesktopVMDiscovery wires the production probes: real filesystem access, the endpoint-bound CLI and the host user.
func NewDockerDesktopVMDiscovery(command string) *DockerDesktopVMDiscovery {
	probes := dockerDesktopVMProbes{
		desktopVMHostPaths: desktopVMHostPaths,
		readFile:           os.ReadFile,
		stat:               hostplatform.NewOSFilesystem().Stat,
		evalSymlinks:       filepath.EvalSymlinks,
		hostUser:           hostDesktopVMUser,
		now:                time.Now,
	}
	probes.runCLI = func(ctx context.Context, endpoint string, args []string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, command, args...)
		// Bound to exactly one endpoint: an ambient DOCKER_HOST/DOCKER_CONTEXT must never drift it to another daemon.
		cmd.Env = dockerBoundEnvironment(os.Environ(), endpoint)
		return cmd.Output()
	}
	return &DockerDesktopVMDiscovery{
		probes:                     probes,
		macOSWorkstationSocket:     macOSDockerDesktopWorkstationSocket,
		macOSWorkstationSharesSafe: macOSDockerDesktopSharesSafe,
	}
}

func (d *DockerDesktopVMDiscovery) filesharingConfined(engine DockerEngineObservation, dirs []string) bool {
	if !filesharingConfined(dirs) {
		return false
	}
	return engine.macOSDesktopEndpoint == "" ||
		(d.macOSWorkstationSharesSafe != nil && d.macOSWorkstationSharesSafe(engine.macOSDesktopEndpoint, dirs))
}

func macOSDockerDesktopSharesSafe(endpoint string, dirs []string) bool {
	socket := dockerEndpointSocketPath(endpoint)
	if socket == "" {
		return false
	}
	authorityDir := filepath.Dir(socket)
	for _, path := range dirs {
		if !filepath.IsAbs(path) {
			return false
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || directoryContains(resolved, authorityDir) || directoryContains(authorityDir, resolved) {
			return false
		}
	}
	return true
}

// Match native file identities so case and Unicode aliases cannot hide the
// authority directory behind a different spelling. An inaccessible path cannot prove isolation.
func directoryContains(parent, child string) bool {
	parentInfo, err := os.Stat(parent)
	if err != nil {
		return true
	}
	for {
		childInfo, err := os.Stat(child)
		if err != nil || os.SameFile(parentInfo, childInfo) {
			return true
		}
		ancestor := filepath.Dir(child)
		if ancestor == child {
			return false
		}
		child = ancestor
	}
}

// dockerDesktopCredentialPath resolves the selected native CLI to its signed
// Docker.app bundle. Never inherit registry helper search paths from callers.
func dockerDesktopCredentialPath(ctx context.Context, command string) string {
	executable, err := filepath.EvalSymlinks(command)
	if err != nil || !filepath.IsAbs(executable) || filepath.Base(executable) != "docker" {
		return ""
	}
	dir := filepath.Dir(executable)
	const bundleBin = "/Docker.app/Contents/Resources/bin"
	if !strings.HasSuffix(dir, bundleBin) || strings.ContainsRune(dir, os.PathListSeparator) {
		return ""
	}
	for path := dir; ; path = filepath.Dir(path) {
		if !trustedDockerBundlePath(path, true) {
			return ""
		}
		if filepath.Base(path) == "Docker.app" {
			break
		}
	}
	const helper = "docker-credential-desktop"
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, name := range []string{"docker", helper} {
		path := filepath.Join(dir, name)
		if !trustedDockerBundlePath(path, false) {
			return ""
		}
		const signer = `anchor apple generic and certificate leaf[subject.OU] = "9BNSXJN65R"`
		requirement := signer + ` and identifier "` + name + `"`
		cmd := exec.CommandContext(probeCtx, "/usr/bin/codesign", "--verify", "--strict", "-R="+requirement, path)
		cmd.Env = []string{}
		if err := cmd.Run(); err != nil {
			return ""
		}
	}
	return dir
}

func trustedDockerBundlePath(path string, directory bool) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm()&0o022 != 0 || info.IsDir() != directory {
		return false
	}
	if !directory && (!info.Mode().IsRegular() || info.Mode().Perm()&0o100 == 0) {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && (stat.Uid == 0 || stat.Uid == uint32(os.Geteuid()))
}
