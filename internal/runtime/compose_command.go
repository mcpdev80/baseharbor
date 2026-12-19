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
// projects: the three documented connection URLs and their named-instance
// variants (DATABASE_<INSTANCE>_URL, REDIS_<INSTANCE>_URL,
// VALKEY_<INSTANCE>_URL), telemetry authentication headers, and any key that
// carries a workload secret marker. The build scrubber and the build child
// filter share this one vocabulary so the primary control and the
// defense-in-depth scrub stay in step. Explicitly configured build credentials
// remain a separate mechanism and are not matched here.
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
	// Named-instance connection URLs project the same workload credential as the
	// bare DATABASE_URL/REDIS_URL/VALKEY_URL keys, for example
	// DATABASE_ORDERS_URL or VALKEY_HISTORY_URL. Match any key that ends with
	// one of those URL markers and starts with the same database/redis/valkey
	// prefix so the named-instance variant is filtered exactly like the base.
	for _, prefix := range []string{"DATABASE_", "REDIS_", "VALKEY_"} {
		if !strings.HasPrefix(upper, prefix) {
			continue
		}
		rest := strings.TrimPrefix(upper, prefix)
		if strings.HasSuffix(rest, "_URL") {
			return true
		}
	}
	return false
}

// scrubRuntimeStderr redacts the given credential values from the message.
// Callers pass the actual workload-only credential values they want hidden so
// the scrub covers values whose keys carry no detectable credential marker,
// such as arbitrary secrets.required/secrets.optional names (APP_KEY,
// JWT_KEY, DB_DSN) and named-instance connection URLs.
func scrubRuntimeStderr(message string, credentialValues ...string) string {
	return apierror.ScrubSecrets(message, credentialValues...)
}

// credentialValuesFromEnv extracts the values of credential-named entries from
// an ambient KEY=VALUE environment slice. Ambient children can echo a
// workload credential value back on stderr, so the scrub redacts those values
// as defense in depth (card 0429-032, runtime secret isolation).
func credentialValuesFromEnv(entries []string) []string {
	values := make([]string, 0, len(entries))
	for _, entry := range entries {
		key, value, ok := strings.Cut(entry, "=")
		if ok && value != "" && credentialEnvironmentKey(key) {
			values = append(values, value)
		}
	}
	return values
}

// allEnvironmentValues returns every non-empty value of the given workload
// environment. The build-error scrub is defense in depth, so it redacts these
// values as well: credential keys with no detectable marker, such as arbitrary
// secrets.required/secrets.optional names (APP_KEY, JWT_KEY, DB_DSN), otherwise
// escape the key-pattern scrub. Over-redacting a benign workload value in a
// scrubbed error is safe, and scrubbing strictly wider never leaks a secret.
func allEnvironmentValues(environment map[string]string) []string {
	values := make([]string, 0, len(environment))
	for _, value := range environment {
		if value != "" {
			values = append(values, value)
		}
	}
	return values
}

func (c Compose) directOutput(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, c.command, append(append([]string{}, c.engineArgs...), args...)...)
	cmd.Env, _ = c.commandEnvironment(nil)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := scrubRuntimeStderr(strings.TrimSpace(stderr.String()), credentialValuesFromEnv(cmd.Env)...)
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
		message := scrubRuntimeStderr(strings.TrimSpace(progress.String()), credentialValuesFromEnv(cmd.Env)...)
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
		message := scrubRuntimeStderr(strings.TrimSpace(stderr.String()), credentialValuesFromEnv(cmd.Env)...)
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
