package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	controlplaneassets "github.com/mcpdev80/baseharbor/deploy/control-plane"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/machine"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

var developmentRuntimeExecutable = os.Executable

var stampedRuntimeDevelopment = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(?:\.[0-9]+)?-(?:dev|hf[0-9]+)\+([0-9a-f]{7,40})$`)
var fullRuntimeCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
var managedDevelopmentImage = regexp.MustCompile(`^localhost/baseharbor-runtime:dev-[0-9a-f]{64}$`)

// Development CLIs cannot consume an unrelated moving edge build. Package the
// installed binary with the canonical glibc-compatible runtime recipe on the
// owning runtime; local Go builds may use CGO. Explicit image overrides and
// release images retain their existing behavior.
func ensureMatchingDevelopmentRuntimeImage(ctx context.Context, provider bhruntime.RuntimeProvider, out io.Writer) (bool, error) {
	requested := strings.TrimSpace(os.Getenv("BASEHARBOR_RUNTIME_IMAGE"))
	defaultImage := defaultRuntimeImage(version)
	stamp := stampedRuntimeDevelopment.FindStringSubmatch(strings.TrimSpace(version))
	if requested != "" && requested != defaultImage && !managedDevelopmentImage.MatchString(requested) {
		return false, nil
	}
	if defaultImage == "" {
		if len(stamp) != 2 || !fullRuntimeCommit.MatchString(commit) || !strings.HasPrefix(commit, stamp[1]) {
			return true, machine.NewError(machine.ErrorInvalidWorkload,
				"This BaseHarbor build cannot determine a matching runtime image.",
				"Build the CLI with its full source commit or set BASEHARBOR_RUNTIME_IMAGE to an exact compatible image reference.", false)
		}
	} else if defaultImage != "ghcr.io/mcpdev80/baseharbor-runtime:edge" || !fullRuntimeCommit.MatchString(commit) {
		return false, nil
	}
	if runtime.GOOS != "linux" {
		return true, errors.New("a development Core requires a matching Linux runtime image; set BASEHARBOR_RUNTIME_IMAGE to the exact candidate image")
	}
	path, err := developmentRuntimeExecutable()
	if err != nil {
		return true, err
	}
	binary, err := os.ReadFile(path)
	if err != nil {
		return true, fmt.Errorf("read installed runtime binary: %w", err)
	}
	sum := sha256.Sum256(binary)
	image := "localhost/baseharbor-runtime:dev-" + hex.EncodeToString(sum[:])
	buildDir, err := os.MkdirTemp("", "baseharbor-runtime-image-")
	if err != nil {
		return true, err
	}
	defer os.RemoveAll(buildDir)
	if err := os.WriteFile(filepath.Join(buildDir, "baha"), binary, 0700); err != nil {
		return true, err
	}
	dockerfile := filepath.Join(buildDir, "Dockerfile")
	if err := os.WriteFile(dockerfile, []byte(controlplaneassets.BinaryDockerfile), 0600); err != nil {
		return true, err
	}
	// This requires an exact image tag. A Podman workload build installs a
	// Quadlet unit and tags the image for that service.
	engine, ok := provider.(interface {
		DirectOutput(context.Context, ...string) (string, error)
	})
	if !ok {
		return true, errors.New("the selected runtime has no native image build operation")
	}
	cli.ReportActivityDetail(out, "Preparing runtime image from the installed Core binary (cached build)")
	if _, err := engine.DirectOutput(ctx, "build", "--file", dockerfile, "--tag", image, buildDir); err != nil {
		return true, fmt.Errorf("build runtime image matching the installed Core: %w", err)
	}
	// Change selection only after a successful build. No registry tag is rewritten.
	if err := os.Setenv("BASEHARBOR_RUNTIME_IMAGE", image); err != nil {
		return true, err
	}
	return true, nil
}
