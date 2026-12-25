package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
var candidateRuntimeImage = regexp.MustCompile(`^localhost/baseharbor-runtime:(?:docker|ci-native-(?:docker|podman)|mcp)-[0-9a-f]{40}$`)

const candidateRuntimeReceiptEnv = "BASEHARBOR_CANDIDATE_RUNTIME_RECEIPT"

// candidateRuntimeReceipt is the narrow internal handoff for an exact image
// already built and verified by a trusted candidate CI job. The producer and
// the Go consumer bind the same source, binary and local image identity. A tag
// alone is never evidence, and this type does not enable registry fallback.
type candidateRuntimeReceipt struct {
	SourceSHA    string `json:"source_sha"`
	BinarySHA256 string `json:"binary_sha256"`
	ImageRef     string `json:"image_ref"`
	ImageID      string `json:"image_id"`
	Runtime      string `json:"runtime"`
	Context      string `json:"context"`
}

func (r candidateRuntimeReceipt) valid() bool {
	return fullRuntimeCommit.MatchString(r.SourceSHA) &&
		regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(r.BinarySHA256) &&
		candidateRuntimeImage.MatchString(r.ImageRef) &&
		candidateImageID.MatchString(r.ImageID) &&
		(r.Runtime == "docker" || r.Runtime == "podman") &&
		r.Context != ""
}

// candidateImageID accepts the OCI image digest with or without its sha256:
// prefix. Docker reports the prefixed digest; Podman reports the bare hex
// digest. Both name the same image identity, so the receipt binds either form
// and every comparison normalizes the prefix away.
var candidateImageID = regexp.MustCompile(`^(?:sha256:)?[0-9a-f]{64}$`)

func normalizeCandidateImageID(value string) string {
	return strings.TrimPrefix(strings.TrimSpace(value), "sha256:")
}

// candidateRuntimeSelectedContext derives the context the selected engine
// actually serves, so a receipt produced for a different engine or endpoint
// fails closed instead of naming an image of another daemon. A Docker
// provider carries its verified engine observation; Podman has no engine
// object, so its trusted context is the same derivation the native gate
// producer uses: an explicit DOCKER_HOST, an explicit test context, or the
// local sentinel. Without a derivable context the receipt cannot be verified.
func candidateRuntimeSelectedContext(provider bhruntime.RuntimeProvider, runtime string) (string, bool) {
	if engine := bhruntime.DockerEngineForProvider(provider); engine != nil {
		if endpoint := strings.TrimSpace(engine.Endpoint); endpoint != "" {
			return endpoint, true
		}
	}
	if runtime == "podman" {
		if endpoint := strings.TrimSpace(os.Getenv("DOCKER_HOST")); endpoint != "" {
			return endpoint, true
		}
		if context := strings.TrimSpace(os.Getenv("BASEHARBOR_TEST_RUNTIME_CONTEXT")); context != "" {
			return context, true
		}
		return "podman-local", true
	}
	return "", false
}

func loadCandidateRuntimeReceipt() (candidateRuntimeReceipt, error) {
	var receipt candidateRuntimeReceipt
	path := strings.TrimSpace(os.Getenv(candidateRuntimeReceiptEnv))
	if path == "" {
		return receipt, errors.New("candidate runtime receipt is not configured")
	}
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return receipt, fmt.Errorf("read candidate runtime receipt: %w", err)
	}
	if err := json.Unmarshal(data, &receipt); err != nil {
		return receipt, errors.New("candidate runtime receipt is invalid")
	}
	if !receipt.valid() {
		return candidateRuntimeReceipt{}, errors.New("candidate runtime receipt is invalid")
	}
	return receipt, nil
}

// verifyCandidateRuntimeReceipt checks the exact receipt against the selected
// engine. It deliberately performs no registry resolution and never mutates
// the image reference; callers use it only after an unavailable resolve and
// before returning without pulling a nonexistent localhost registry.
// verifyCandidateRuntimeImagePull resolves and fails-closed on the trusted
// candidate receipt for an exact CI candidate image. It is the narrow helper
// the broker entry point calls so app_broker.go stays under its line budget.
// The image is only verified, never pulled from a registry: a verified local
// identity satisfies the receipt, and any unavailable resolve fails closed.
func verifyCandidateRuntimeImagePull(ctx context.Context, provider bhruntime.RuntimeProvider, image string) error {
	return pullResolvedRuntimeImage(ctx, provider, image, "")
}

func verifyCandidateRuntimeReceipt(ctx context.Context, provider bhruntime.RuntimeProvider, receipt candidateRuntimeReceipt, image string) error {
	if !candidateRuntimeImage.MatchString(image) || image != receipt.ImageRef {
		return errors.New("candidate runtime image does not match its receipt")
	}
	native, ok := provider.(interface {
		Kind() bhruntime.ProviderKind
		DirectOutput(context.Context, ...string) (string, error)
	})
	if !ok || bhruntime.ProviderKind(receipt.Runtime) != native.Kind() {
		return errors.New("candidate runtime receipt does not match the selected runtime")
	}
	selectedContext, derivable := candidateRuntimeSelectedContext(provider, receipt.Runtime)
	if !derivable || selectedContext != strings.TrimSpace(receipt.Context) {
		return errors.New("candidate runtime receipt context does not match the selected engine")
	}
	args := []string{"image", "inspect", "--format", "{{.Id}} {{index .Config.Labels \"org.opencontainers.image.revision\"}}", image}
	output, err := native.DirectOutput(ctx, args...)
	if err != nil {
		return fmt.Errorf("inspect candidate runtime image: %w", err)
	}
	fields := strings.Fields(output)
	if len(fields) != 2 || normalizeCandidateImageID(fields[0]) != normalizeCandidateImageID(receipt.ImageID) || fields[1] != receipt.SourceSHA {
		return errors.New("candidate runtime image identity does not match its receipt")
	}
	binaryOutput, err := native.DirectOutput(ctx, "run", "--rm", "--pull=never", "--network", "none",
		"--entrypoint", "sha256sum", image, "/usr/local/bin/baha")
	if err != nil {
		return fmt.Errorf("inspect candidate runtime binary: %w", err)
	}
	binaryFields := strings.Fields(binaryOutput)
	if len(binaryFields) != 2 || binaryFields[0] != receipt.BinarySHA256 || binaryFields[1] != "/usr/local/bin/baha" {
		return errors.New("candidate runtime binary does not match its receipt")
	}
	return nil
}

// Development CLIs cannot consume an unrelated moving edge build. Package the
// installed binary with the canonical glibc-compatible runtime recipe on the
// owning runtime; local Go builds may use CGO. Explicit image overrides and
// release images retain their existing behavior.
func ensureMatchingDevelopmentRuntimeImage(ctx context.Context, provider bhruntime.RuntimeProvider, out io.Writer) (bool, error) {
	requested := strings.TrimSpace(os.Getenv("BASEHARBOR_RUNTIME_IMAGE"))
	defaultImage := defaultRuntimeImage(version)
	stamp := stampedRuntimeDevelopment.FindStringSubmatch(strings.TrimSpace(version))
	if requested != "" && candidateRuntimeImage.MatchString(requested) {
		// An exact CI candidate image is an explicit, receipt-bound selection.
		// Preserve it: never rebuild a different development image over it.
		// The pull path verifies the trusted candidate receipt against the
		// selected engine instead of any registry lookup.
		return false, nil
	}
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
