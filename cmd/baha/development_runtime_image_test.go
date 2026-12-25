package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	controlplaneassets "github.com/mcpdev80/baseharbor/deploy/control-plane"
)

type developmentImageRuntime struct {
	registryPullRecordingCompose
	built          int
	binary, recipe []byte
	fail           error
}

func (r *developmentImageRuntime) DirectOutput(_ context.Context, args ...string) (string, error) {
	if len(args) != 6 || args[0] != "build" || args[1] != "--file" || args[3] != "--tag" || !filepath.IsAbs(args[2]) {
		return "", errors.New("unexpected native image build arguments")
	}
	if filepath.Dir(args[2]) != args[5] || !strings.HasPrefix(args[4], "localhost/baseharbor-runtime:dev-") {
		return "", errors.New("native build did not bind the exact context and candidate tag")
	}
	return "", r.BuildProjectFilesSelectedProgress(context.Background(), "", args[5], nil, nil, nil)
}

func (r *developmentImageRuntime) BuildProjectFilesSelectedProgress(_ context.Context, _, dir string, _ map[string]string, _ []string, _ func(string), _ ...string) error {
	r.built++
	r.binary, _ = os.ReadFile(filepath.Join(dir, "baha"))
	r.recipe, _ = os.ReadFile(filepath.Join(dir, "Dockerfile"))
	return r.fail
}
func TestDevelopmentRuntimeImageUsesInstalledBinaryAndPreservesOverrides(t *testing.T) {
	previousVersion, previousCommit, previousExecutable := version, commit, developmentRuntimeExecutable
	t.Cleanup(func() {
		version, commit, developmentRuntimeExecutable = previousVersion, previousCommit, previousExecutable
	})
	version, commit = "dev", strings.Repeat("a", 40)
	binary := filepath.Join(t.TempDir(), "baha")
	if err := os.WriteFile(binary, []byte("candidate runtime binary"), 0700); err != nil {
		t.Fatal(err)
	}
	developmentRuntimeExecutable = func() (string, error) { return binary, nil }
	for _, tc := range []struct {
		name, image string
		fail        bool
		builds      int
	}{
		{"fresh default", "", false, 1},
		{"previous generated image", "localhost/baseharbor-runtime:dev-" + strings.Repeat("b", 64), false, 1},
		{"explicit candidate", "localhost/baseharbor-runtime:pre-release", false, 0},
		{"explicit registry", "registry.example/runtime@sha256:" + strings.Repeat("b", 64), false, 0},
		{"failed build", "", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASEHARBOR_RUNTIME_IMAGE", tc.image)
			r := &developmentImageRuntime{}
			if tc.fail {
				r.fail = errors.New("build refused")
			}
			handled, err := ensureMatchingDevelopmentRuntimeImage(context.Background(), r, io.Discard)
			if r.built != tc.builds || handled != (tc.builds > 0) || (err != nil) != tc.fail {
				t.Fatalf("build selection: %t %v %d", handled, err, r.built)
			}
			if tc.fail || tc.builds == 0 {
				if os.Getenv("BASEHARBOR_RUNTIME_IMAGE") != tc.image {
					t.Fatal("failed build or explicit override changed image")
				}
				return
			}
			if string(r.binary) != "candidate runtime binary" || string(r.recipe) != controlplaneassets.BinaryDockerfile {
				t.Fatal("runtime did not use the exact installed binary/canonical recipe")
			}
			if !strings.HasPrefix(os.Getenv("BASEHARBOR_RUNTIME_IMAGE"), "localhost/baseharbor-runtime:dev-") {
				t.Fatal("generated runtime not selected")
			}
		})
	}
}

// TestDevelopmentRuntimeImagePreservesExactCandidateSelection proves an exact
// CI candidate image is never rebuilt over: even on a stamped development
// build that would otherwise package a fresh dev image, the candidate
// selection stays untouched and unhandled, so the pull path verifies the
// trusted candidate receipt against the selected engine instead of any
// registry lookup.
func TestDevelopmentRuntimeImagePreservesExactCandidateSelection(t *testing.T) {
	previousVersion, previousCommit, previousExecutable := version, commit, developmentRuntimeExecutable
	t.Cleanup(func() {
		version, commit, developmentRuntimeExecutable = previousVersion, previousCommit, previousExecutable
	})
	version, commit = "dev", strings.Repeat("a", 40)
	binary := filepath.Join(t.TempDir(), "baha")
	if err := os.WriteFile(binary, []byte("candidate runtime binary"), 0700); err != nil {
		t.Fatal(err)
	}
	developmentRuntimeExecutable = func() (string, error) { return binary, nil }
	for _, image := range []string{
		"localhost/baseharbor-runtime:docker-" + strings.Repeat("a", 40),
		"localhost/baseharbor-runtime:ci-native-docker-" + strings.Repeat("b", 40),
		"localhost/baseharbor-runtime:ci-native-podman-" + strings.Repeat("c", 40),
		"localhost/baseharbor-runtime:mcp-" + strings.Repeat("d", 40),
	} {
		t.Setenv("BASEHARBOR_RUNTIME_IMAGE", image)
		engine := &developmentImageRuntime{}
		handled, err := ensureMatchingDevelopmentRuntimeImage(context.Background(), engine, io.Discard)
		if handled || err != nil || engine.built != 0 {
			t.Fatalf("candidate %q: handled=%t err=%v builds=%d", image, handled, err, engine.built)
		}
		if os.Getenv("BASEHARBOR_RUNTIME_IMAGE") != image {
			t.Fatalf("candidate %q was replaced by %q", image, os.Getenv("BASEHARBOR_RUNTIME_IMAGE"))
		}
	}
}

func TestDevelopmentRuntimeImageSupportsDynamicallyLinkedDeveloperBuilds(t *testing.T) {
	for _, required := range []string{
		"FROM debian:trixie-slim@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2",
		"apt-get install -y --no-install-recommends ca-certificates curl",
		"COPY baha /usr/local/bin/baha",
		"ENTRYPOINT [\"/usr/local/bin/baha\"]",
	} {
		if !strings.Contains(controlplaneassets.BinaryDockerfile, required) {
			t.Fatalf("runtime image recipe does not support the installed developer CLI: missing %q", required)
		}
	}
}

func TestStampedDevelopmentRuntimeImageIdentity(t *testing.T) {
	previousVersion, previousCommit, previousExecutable := version, commit, developmentRuntimeExecutable
	t.Cleanup(func() {
		version, commit, developmentRuntimeExecutable = previousVersion, previousCommit, previousExecutable
	})
	binary := filepath.Join(t.TempDir(), "baha")
	if err := os.WriteFile(binary, []byte("stamped runtime binary"), 0700); err != nil {
		t.Fatal(err)
	}
	developmentRuntimeExecutable = func() (string, error) { return binary, nil }
	for _, tt := range []struct {
		version, commit, image string
		build, wantErr         bool
	}{
		{version: "0.4.28.1-hf01+cbd5b9d", commit: "cbd5b9d97ff896bad76eb4797d1b20519b3982f6", build: true},
		{version: "v0.4.28-dev+cbd5b9d", commit: "cbd5b9d97ff896bad76eb4797d1b20519b3982f6", build: true},
		{version: "0.4.28.1-hf01+cbd5b9d", commit: strings.Repeat("a", 40), wantErr: true},
		{version: "0.4.28.1-hf01+cbd5b9d", commit: "cbd5b9d", wantErr: true},
		{version: "0.4.28.1-hf01+bad/value", wantErr: true},
		{version: "0.4.28.1-hf01+cbd5b9d", image: "registry.example/runtime@sha256:" + strings.Repeat("a", 64)},
	} {
		version, commit = tt.version, tt.commit
		t.Setenv("BASEHARBOR_RUNTIME_IMAGE", tt.image)
		engine := &developmentImageRuntime{}
		handled, err := ensureMatchingDevelopmentRuntimeImage(t.Context(), engine, io.Discard)
		if handled != (tt.build || tt.wantErr) || (err != nil) != tt.wantErr || (engine.built == 1) != tt.build {
			t.Errorf("%q: handled %t, %d builds, error %v", version, handled, engine.built, err)
		}
		if tt.build && (string(engine.binary) != "stamped runtime binary" || string(engine.recipe) != controlplaneassets.BinaryDockerfile) {
			t.Errorf("%q: wrong binary or build recipe", version)
		}
		if !tt.build && os.Getenv("BASEHARBOR_RUNTIME_IMAGE") != tt.image {
			t.Errorf("%q: changed image without a candidate build", version)
		}
	}
}
