package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/apierror"
)

// secret returns the value that could plausibly appear on the external runtime
// stderr of this compose command, so the error-path scrub can redact it before
// it reaches the terminal. The docker socket context carries the management
// credentials; podman's default endpoint carries none, so the scrub is a
// no-op there. It is defensive: it never reveals a secret of its own, it only
// hands a candidate string to ScrubSecret.
func (c Compose) secret() string {
	if c.command == "" {
		return ""
	}
	if strings.Contains(c.command, "docker") {
		endpoint, _ := exec.CommandContext(context.Background(), c.command, "context", "inspect").Output()
		return strings.TrimSpace(string(endpoint))
	}
	return ""
}

func (c Compose) directOutput(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, c.command, append(append([]string{}, c.engineArgs...), args...)...)
	cmd.Env, _ = c.commandEnvironment(nil)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := apierror.ScrubSecret(strings.TrimSpace(stderr.String()), c.secret())
		if message == "" {
			message = err.Error()
		}
		return stdout.String(), fmt.Errorf("runtime %s: %s", strings.Join(args, " "), message)
	}
	return stdout.String(), nil
}

func (c Compose) runProject(ctx context.Context, project, composeFile, envFile string, args ...string) error {
	_, err := c.outputProject(ctx, project, composeFile, envFile, args...)
	return err
}

func (c Compose) outputProject(ctx context.Context, project, composeFile, envFile string, args ...string) (string, error) {
	return c.outputProjectInput(ctx, project, composeFile, envFile, nil, args...)
}

func (c Compose) outputProjectInputProgress(ctx context.Context, project, composeFile, envFile string, input []byte, onProgress func(string), args ...string) (string, error) {
	if c.command == "" {
		return "", ErrRuntimeNotFound
	}
	if strings.TrimSpace(project) == "" {
		return "", errors.New("compose project name is required")
	}

	fullArgs := append([]string{}, c.prefix...)
	fullArgs = append(fullArgs, "--project-name", project, "--file", composeFile, "--env-file", envFile)
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, c.command, fullArgs...)
	cmd.Env, _ = c.commandEnvironment(nil)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stdout bytes.Buffer
	progress := newComposeProgressCapture(onProgress)
	cmd.Stdout = &stdout
	cmd.Stderr = progress
	err := cmd.Run()
	progress.Flush()
	if err != nil {
		message := apierror.ScrubSecret(strings.TrimSpace(progress.String()), c.secret())
		if message == "" {
			message = err.Error()
		}
		return stdout.String(), fmt.Errorf("compose %s: %s", strings.Join(args, " "), message)
	}
	return stdout.String(), nil
}

func (c Compose) outputProjectInput(ctx context.Context, project, composeFile, envFile string, input []byte, args ...string) (string, error) {
	if c.command == "" {
		return "", ErrRuntimeNotFound
	}
	if strings.TrimSpace(project) == "" {
		return "", errors.New("compose project name is required")
	}

	fullArgs := append([]string{}, c.prefix...)
	fullArgs = append(fullArgs, "--project-name", project, "--file", composeFile, "--env-file", envFile)
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, c.command, fullArgs...)
	cmd.Env, _ = c.commandEnvironment(nil)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := apierror.ScrubSecret(strings.TrimSpace(stderr.String()), c.secret())
		if message == "" {
			message = err.Error()
		}
		return stdout.String(), fmt.Errorf("compose %s: %s", strings.Join(args, " "), message)
	}
	return stdout.String(), nil
}

func (c Compose) directStream(ctx context.Context, args ...string) (io.ReadCloser, error) {
	if strings.TrimSpace(c.command) == "" {
		return nil, ErrRuntimeNotFound
	}
	cmd := exec.CommandContext(ctx, c.command, append(append([]string{}, c.engineArgs...), args...)...)
	cmd.Env, _ = c.commandEnvironment(nil)
	reader, writer := io.Pipe()
	cmd.Stdout = writer
	cmd.Stderr = writer
	if err := cmd.Start(); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		return nil, fmt.Errorf("start runtime %s: %w", strings.Join(args, " "), err)
	}
	go func() {
		err := cmd.Wait()
		if err != nil {
			_ = writer.CloseWithError(fmt.Errorf("runtime %s: %w", strings.Join(args, " "), err))
			return
		}
		_ = writer.Close()
	}()
	return reader, nil
}
