package podman

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/apierror"
)

func quadletSystemctl(ctx context.Context, input []byte, args ...string) (string, error) {
	return quadletSystemctlMode(ctx, input, true, nil, args...)
}

func quadletSystemctlBlocking(ctx context.Context, input []byte, args ...string) (string, error) {
	return quadletSystemctlMode(ctx, input, false, nil, args...)
}

func quadletSystemctlMode(ctx context.Context, input []byte, noBlock bool, credentialValues []string, args ...string) (string, error) {
	path, err := exec.LookPath("systemctl")
	if err != nil {
		return "", err
	}
	full := append([]string{"--user"}, args...)
	if noBlock && len(args) > 0 && (args[0] == "start" || args[0] == "restart") {
		full = append([]string{"--user", "--no-block"}, args...)
	}
	cmd := exec.CommandContext(ctx, path, full...)
	cmd.Env = quadletUserRuntimeEnv()
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(scrubQuadletStderr(stderr.String(), credentialValues...))
		if message == "" {
			message = err.Error()
		}
		return stdout.String(), fmt.Errorf("systemctl --user %s: %s", strings.Join(args, " "), message)
	}
	return stdout.String(), nil
}

// scrubQuadletStderr redacts rendered workload-only credential values that a
// systemd journal or unit diagnostic may echo back verbatim in stderr (for
// example the [Environment] or [EnvironmentFile] of a leaked build unit). The
// build unit itself never receives the workload-only credentials (card
// 0429-032), so this only guards the error path against defense-in-depth
// leakage; it does not change the intended runtime delivery. The ambient user
// runtime environment is always scrubbed, and callers may pass additional
// workload-only credential values (for example the image-build environment)
// so the redaction covers named-instance connection URLs and arbitrary
// secrets.required/secrets.optional names whose keys carry no detectable
// credential marker.
func scrubQuadletStderr(message string, credentialValues ...string) string {
	secrets := make([]string, 0)
	for _, entry := range quadletUserRuntimeEnv() {
		key, value, ok := strings.Cut(entry, "=")
		if ok && value != "" && credentialsReferenceValue(key) {
			secrets = append(secrets, value)
		}
	}
	secrets = append(secrets, credentialValues...)
	return apierror.ScrubSecrets(message, secrets...)
}

// credentialsReferenceValue reports whether a runtime environment key names a
// workload-only credential whose rendered value must not appear in captured
// systemd output. It matches the same vocabulary the build scrubber applies so
// the primary control and the defense-in-depth scrub stay in step (card
// 0429-032).
func credentialsReferenceValue(key string) bool {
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
	// DATABASE_ORDERS_URL or VALKEY_HISTORY_URL.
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
