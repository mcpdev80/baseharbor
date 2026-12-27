package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

const dockerMemoryProbeLabel = "io.baseharbor.runtime.memory-probe"

// LinuxMemoryProbe samples the Linux VM behind a verified native Docker
// Desktop socket. Docker's info API reports the VM ceiling, not used RAM.
func (c Compose) LinuxMemoryProbe(ctx context.Context) (sample []byte, err error) {
	engine := c.DockerEngine()
	if engine == nil || !engine.VerifiedMacOSDesktopWorkstation() {
		return nil, errors.New("native Docker Desktop VM binding is unavailable")
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	current, err := ResolveDockerEngine(WithDockerEngineSelection(probeCtx, DockerEngineSelection{Endpoint: engine.Endpoint}), c.command)
	if err != nil {
		return nil, err
	}
	if !current.VerifiedMacOSDesktopWorkstation() || current.DaemonID != engine.DaemonID {
		return nil, errors.New("Docker Desktop VM binding changed before memory sampling")
	}
	if err := c.ensureMemoryProbeImage(probeCtx, current); err != nil {
		return nil, err
	}
	if err := c.verifyMemoryProbeDaemon(probeCtx, engine.DaemonID); err != nil {
		return nil, err
	}

	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, fmt.Errorf("generate memory probe identity: %w", err)
	}
	name := "baha-memory-" + hex.EncodeToString(nonce[:])
	defer func() {
		cleanupCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer stop()
		if cleanupErr := c.removeMemoryProbe(cleanupCtx, engine.DaemonID, name); cleanupErr != nil {
			sample = nil
			err = errors.Join(err, fmt.Errorf("remove transient Docker memory probe %s: %w", name, cleanupErr))
		}
	}()

	// Use the runtime's existing digest-pinned helper image without inheriting
	// mounts, networking, elevated privileges or credentials in the container.
	id, err := c.directOutput(probeCtx, "container", "create", "--pull=never",
		"--name", name, "--label", dockerMemoryProbeLabel+"="+name, "--network", "none",
		"--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true",
		"--user", "65534:65534", "--pids-limit", "16", "--memory", "32m",
		"--entrypoint", "/bin/sh", recoveryHelperImage, "-c", hostplatform.LinuxGuestMemoryProbeScript)
	if err != nil {
		return nil, err
	}
	owned, err := c.memoryProbeID(probeCtx, engine.DaemonID, name)
	if err != nil {
		return nil, err
	}
	if owned == "" || owned != strings.TrimSpace(id) {
		return nil, errors.New("Docker memory probe container ownership could not be verified")
	}
	output, err := c.directOutput(probeCtx, "container", "start", "--attach", owned)
	return []byte(output), err
}

func (c Compose) ensureMemoryProbeImage(ctx context.Context, engine DockerEngineObservation) error {
	if _, err := c.directOutput(ctx, "image", "inspect", "--format", "{{.Id}}", recoveryHelperImage); err == nil {
		return nil
	}
	// Only the explicit digest pull can use the native client's credential
	// configuration and helper search path. Container commands keep the
	// existing restricted subprocess environment and never pull implicitly.
	args := []string{"--host", engine.Endpoint, "image", "pull", "--quiet", recoveryHelperImage}
	if _, err := dockerEngineOutput(ctx, c.command, args, dockerMemoryPullEnvironment(os.Environ(), engine)); err != nil {
		return fmt.Errorf("fetch immutable Docker Desktop memory probe image: %w", err)
	}
	return nil
}

func dockerMemoryPullEnvironment(ambient []string, engine DockerEngineObservation) []string {
	env := make([]string, 0, 4)
	for _, entry := range ambient {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "HOME", "DOCKER_CONFIG":
			env = append(env, entry)
		}
	}
	return engine.boundCommandEnvironment(env)
}

func (c Compose) verifyMemoryProbeDaemon(ctx context.Context, daemonID string) error {
	currentID, err := c.directOutput(ctx, "info", "--format", "{{.ID}}")
	if err != nil {
		return err
	}
	if strings.TrimSpace(currentID) != daemonID {
		return errors.New("Docker Desktop daemon changed during memory sampling")
	}
	return nil
}

func (c Compose) memoryProbeID(ctx context.Context, daemonID, name string) (string, error) {
	if err := c.verifyMemoryProbeDaemon(ctx, daemonID); err != nil {
		return "", err
	}
	output, err := c.directOutput(ctx, "container", "ls", "--all", "--no-trunc",
		"--filter", "name=^/"+name+"$", "--filter", "label="+dockerMemoryProbeLabel+"="+name,
		"--format", "{{.ID}}")
	if err != nil || strings.TrimSpace(output) == "" {
		return "", err
	}
	id := strings.TrimSpace(output)
	if decoded, err := hex.DecodeString(id); err != nil || len(decoded) != 32 {
		return "", errors.New("Docker returned an invalid memory probe container identity")
	}
	return id, nil
}

func (c Compose) removeMemoryProbe(ctx context.Context, daemonID, name string) error {
	id, err := c.memoryProbeID(ctx, daemonID, name)
	if err != nil || id == "" {
		return err
	}
	if _, err := c.directOutput(ctx, "container", "rm", "--force", id); err != nil {
		return err
	}
	remaining, err := c.memoryProbeID(ctx, daemonID, name)
	if err != nil {
		return err
	}
	if remaining != "" {
		return errors.New("Docker memory probe container remains after cleanup")
	}
	return nil
}
