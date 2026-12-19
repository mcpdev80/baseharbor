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

// credentialEnvironmentKey reports whether an environment key names a
// workload-only credential that must stay out of the image-build environment
// (card 0429-032, runtime secret isolation). It accepts the documented
// secret-name markers plus the concrete workload credential keys the stack
// projects (DATABASE_URL/REDIS_URL/VALKEY_URL passwords, telemetry
// authentication headers) and any key that references secrets.required/
// secrets.optional. The build scrubber and the build child filter share this
// one vocabulary so the primary control and the defense-in-depth scrub stay in
// step. Explicitly configured build credentials remain a separate mechanism and
// are not matched here.
func credentialEnvironmentKey(key string) bool {
	upper := strings.ToUpper(key)
	for _, marker := range []string{
		"PASSWORD", "PASSWD", "SECRET", "SECRET_KEY", "TOKEN", "CREDENTIAL",
		"AUTHORIZATION", "API_KEY", "ACCESS_KEY", "PRIVATE_KEY",
		"DATABASE_URL", "REDIS_URL", "VALKEY_URL",
		"OTEL_EXPORTER_OTLP_HEADERS", "OTEL_EXPORTER_OTLP_AUTH_HEADERS",
	} {
		if strings.Contains(upper, marker) {
			return true
		}
	}
	return false
}

// secretsReferenceKey reports whether an environment key is a rendered
// secrets.required/secrets.optional reference (e.g. ${SECRET_DB_PASSWORD}).
func secretsReferenceKey(key string) bool {
	upper := strings.ToUpper(key)
	return strings.Contains(upper, "SECRETS.REQUIRED.") || strings.Contains(upper, "SECRETS.OPTIONAL.")
}

func scrubRuntimeStderr(message string, environment []string) string {
	secrets := make([]string, 0)
	for _, entry := range environment {
		key, value, ok := strings.Cut(entry, "=")
		if ok && value != "" && (credentialEnvironmentKey(key) || secretsReferenceKey(key)) {
			secrets = append(secrets, value)
		}
	}
	return apierror.ScrubSecrets(message, secrets...)
}

// credentialEnvironmentEntries returns the KEY=VALUE entries of the given
// environment whose keys are credential-named. The image-build path uses them
// so error scrubbing keeps redacting workload-only credential values as defense
// in depth, even after those credentials were kept out of the build child
// environment itself (card 0429-032, runtime secret isolation).
func credentialEnvironmentEntries(environment map[string]string) []string {
	entries := make([]string, 0, len(environment))
	for key, value := range environment {
		if value != "" && (credentialEnvironmentKey(key) || secretsReferenceKey(key)) {
			entries = append(entries, key+"="+value)
		}
	}
	return entries
}

func (c Compose) directOutput(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, c.command, append(append([]string{}, c.engineArgs...), args...)...)
	cmd.Env, _ = c.commandEnvironment(nil)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := scrubRuntimeStderr(strings.TrimSpace(stderr.String()), cmd.Env)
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
		message := scrubRuntimeStderr(strings.TrimSpace(progress.String()), cmd.Env)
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
		message := scrubRuntimeStderr(strings.TrimSpace(stderr.String()), cmd.Env)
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
