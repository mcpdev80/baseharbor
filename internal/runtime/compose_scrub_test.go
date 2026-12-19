package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const composeScrubTestSecretKey = "BHA_TEST_PASSWORD"

func failingComposeWithEnvSecret(t *testing.T) Compose {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-compose")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"synthetic compose context ${" + composeScrubTestSecretKey + "} after credential\" >&2\n" +
		"exit 3\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return Compose{command: path}
}

func assertComposeErrorScrubbed(t *testing.T, err error, secret, operation string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected synthetic runtime failure")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("runtime error leaked the child-environment secret: %q", err)
	}
	for _, context := range []string{"synthetic compose context", "after credential", operation, "***"} {
		if !strings.Contains(err.Error(), context) {
			t.Errorf("runtime error lost %q: %q", context, err)
		}
	}
}

func TestComposeDirectOutputScrubsActualChildEnvSecret(t *testing.T) {
	const secret = "synthetic-compose-password"
	t.Setenv(composeScrubTestSecretKey, secret)
	compose := failingComposeWithEnvSecret(t)

	_, err := compose.directOutput(context.Background(), "version")
	assertComposeErrorScrubbed(t, err, secret, "runtime version")
}

func TestComposeOutputProjectInputScrubsActualChildEnvSecret(t *testing.T) {
	const secret = "synthetic-compose-password"
	t.Setenv(composeScrubTestSecretKey, secret)
	compose := failingComposeWithEnvSecret(t)

	_, err := compose.outputProjectInput(context.Background(), "demo", "compose.yml", "", nil, "up", "-d")
	assertComposeErrorScrubbed(t, err, secret, "compose up -d")
}

func TestComposeOutputProjectInputProgressScrubsActualChildEnvSecret(t *testing.T) {
	const secret = "synthetic-compose-password"
	t.Setenv(composeScrubTestSecretKey, secret)
	compose := failingComposeWithEnvSecret(t)

	_, err := compose.outputProjectInputProgress(context.Background(), "demo", "compose.yml", "", nil, func(string) {}, "up", "-d")
	assertComposeErrorScrubbed(t, err, secret, "compose up -d")
}

func TestComposeOutputProjectFilesInputEnvScrubsActualChildEnvSecret(t *testing.T) {
	const secret = "synthetic-compose-password"
	compose := failingComposeWithEnvSecret(t)
	environment := map[string]string{composeScrubTestSecretKey: secret}

	_, err := compose.outputProjectFilesInputEnv(context.Background(), "demo", "", environment, []string{"compose.yml"}, nil, "config")
	assertComposeErrorScrubbed(t, err, secret, "compose config")
}

func TestComposeOutputProjectFilesEnvProgressScrubsActualChildEnvSecret(t *testing.T) {
	const secret = "synthetic-compose-password"
	compose := failingComposeWithEnvSecret(t)
	environment := map[string]string{composeScrubTestSecretKey: secret}

	_, err := compose.outputProjectFilesEnvProgress(context.Background(), "demo", "", environment, nil, []string{"compose.yml"}, func(string) {}, "build")
	assertComposeErrorScrubbed(t, err, secret, "compose build")
}

func TestComposeScrubNoOpWhenSecretEmpty(t *testing.T) {
	t.Setenv(composeScrubTestSecretKey, "")
	path := filepath.Join(t.TempDir(), "fake-compose")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s\\n' 'synthetic compose context stays visible' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	compose := Compose{command: path}

	_, err := compose.directOutput(context.Background(), "version")
	if err == nil {
		t.Fatal("expected synthetic runtime failure")
	}
	if !strings.Contains(err.Error(), "synthetic compose context stays visible") {
		t.Fatalf("empty-secret positive control changed useful context: %q", err)
	}
}
