package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// callerRecordingCompose records every PullImage reference the production
// caller performs; the negative cells assert this record stays NULL.
type callerRecordingCompose struct {
	bhruntime.RuntimeProvider
	pulled         []string
	inspected      []string
	imageID        string
	revision       string
	binarySHA256   string
	runtime        bhruntime.ProviderKind
	engineEndpoint string
}

// DockerEngine binds the verified engine observation the way the Docker
// provider does, so the candidate receipt context check compares against the
// exact selected endpoint instead of an ambient value.
func (c *callerRecordingCompose) DockerEngine() *bhruntime.DockerEngineObservation {
	if c.engineEndpoint == "" {
		return nil
	}
	return &bhruntime.DockerEngineObservation{Endpoint: c.engineEndpoint, Verified: true}
}

func (c *callerRecordingCompose) Kind() bhruntime.ProviderKind {
	if c.runtime == "" {
		return bhruntime.ProviderDocker
	}
	return c.runtime
}

func (c *callerRecordingCompose) PullImage(_ context.Context, image string) error {
	c.pulled = append(c.pulled, image)
	return nil
}

func (c *callerRecordingCompose) DirectOutput(_ context.Context, args ...string) (string, error) {
	c.inspected = append(c.inspected, strings.Join(args, " "))
	if len(args) >= 2 && args[0] == "run" {
		if c.binarySHA256 == "" {
			return "", errors.New("candidate binary is not present")
		}
		return c.binarySHA256 + "  /usr/local/bin/baha\n", nil
	}
	if c.imageID == "" {
		return "", errors.New("candidate image is not present")
	}
	return c.imageID + " " + c.revision, nil
}

// installFailingNativeResolve replaces the native artifact-tool seam for the
// duration of the test and returns the error the real adapter surfaces when
// the tool itself fails (the wrapped ErrRegistrySourceUnavailable form that
// resolve produces for a denied/unreachable endpoint).
func installFailingNativeResolve(t *testing.T, reason string) {
	t.Helper()
	prev := registrySourceExec
	registrySourceExec = func(context.Context, string, ...string) (string, error) {
		return "", fmt.Errorf("oras: %s", reason)
	}
	t.Cleanup(func() { registrySourceExec = prev })
}

// TestFailedResolvePropagatesWithZeroPulls proves the resolution failure
// (unavailable tooling: no native binary / unreachable host) propagates out of
// pullResolvedRuntimeImage and the caller performs NULL pulls.
func TestFailedResolvePropagatesWithZeroPulls(t *testing.T) {
	installFailingNativeResolve(t, "oras: command failed")

	compose := &callerRecordingCompose{}
	err := pullResolvedRuntimeImage(context.Background(), compose, "registry.example.invalid/org/app:edge", "edge")
	if err == nil {
		t.Fatal("failed resolve must propagate, got nil error")
	}
	if !errors.Is(err, ErrRegistrySourceUnavailable) {
		t.Fatalf("failed resolve must propagate as ErrRegistrySourceUnavailable, got %v", err)
	}
	if len(compose.pulled) != 0 {
		t.Fatalf("failed resolve must cause NULL pulls, got %d (%v)", len(compose.pulled), compose.pulled)
	}
}

// TestDeniedEndpointResolveCausesNoPull proves that an endpoint refusal (HTTP
// denial from the configured enterprise registry) propagates fail-closed with
// NULL pulls: no mutable reference is pulled behind a denied endpoint.
func TestDeniedEndpointResolveCausesNoPull(t *testing.T) {
	// Opt-in ON: a denial must fail closed regardless of the fallback setting.
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "true")
	installFailingNativeResolve(t, "denied: access forbidden")

	compose := &callerRecordingCompose{}
	err := pullResolvedRuntimeImage(context.Background(), compose, "registry.example.invalid/org/app:edge", "edge")
	if err == nil {
		t.Fatal("denied endpoint must fail closed, got nil error")
	}
	if !errors.Is(err, ErrRegistrySourceUnavailable) {
		t.Fatalf("denied endpoint must propagate ErrRegistrySourceUnavailable, got %v", err)
	}
	if len(compose.pulled) != 0 {
		t.Fatalf("denied endpoint must cause NULL pulls, got %d (%v)", len(compose.pulled), compose.pulled)
	}
}

// TestMissingDigestResolveCausesNoPull proves a resolve that returns no
// immutable sha256 digest fails closed with NULL pulls.
func TestMissingDigestResolveCausesNoPull(t *testing.T) {
	prev := registrySourceExec
	registrySourceExec = func(context.Context, string, ...string) (string, error) {
		return "Resolved registry.example.invalid/org/app:edge", nil
	}
	t.Cleanup(func() { registrySourceExec = prev })

	compose := &callerRecordingCompose{}
	err := pullResolvedRuntimeImage(context.Background(), compose, "registry.example.invalid/org/app:edge", "edge")
	if err == nil {
		t.Fatal("missing-digest resolve must fail closed, got nil error")
	}
	if !errors.Is(err, ErrRegistrySourceUnavailable) {
		t.Fatalf("missing-digest must propagate ErrRegistrySourceUnavailable, got %v", err)
	}
	if len(compose.pulled) != 0 {
		t.Fatalf("missing-digest must cause NULL pulls, got %d (%v)", len(compose.pulled), compose.pulled)
	}
}

// TestPublicDefaultDockerHubResolveCausesNoPull proves the public-default
// rejection (docker.io) survives the legacy development opt-in: the pull count
// stays NULL even with the opt-in ON. The rejection must be independent of the
// native tool: the tool seam is NEVER stubbed here, so the fail-closure is the
// adapter's own classification, not a fake's behavior.
func TestPublicDefaultDockerHubResolveCausesNoPull(t *testing.T) {
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "true")

	compose := &callerRecordingCompose{}
	err := pullResolvedRuntimeImage(context.Background(), compose, "docker.io/library/app:edge", "edge")
	if err == nil {
		t.Fatal("public-default docker.io endpoint must fail closed, got nil error")
	}
	if !errors.Is(err, ErrRegistrySourcePublicDefault) {
		t.Fatalf("public-default must propagate the ErrRegistrySourcePublicDefault hard-rejection identity, got %v", err)
	}
	if len(compose.pulled) != 0 {
		t.Fatalf("public-default must cause NULL pulls, got %d (%v)", len(compose.pulled), compose.pulled)
	}
}

// TestPublicDefaultRejectedBeforeNativeTool proves the docker.io rejection
// happens before any native tool invocation: a tool that answers anything
// (which would otherwise "resolve" the location) must never be reached, with
// the opt-in ON.
func TestPublicDefaultRejectedBeforeNativeTool(t *testing.T) {
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "true")
	prev := registrySourceExec
	registrySourceExec = func(context.Context, string, ...string) (string, error) {
		t.Error("public-default location must be rejected before the native tool runs")
		return "Resolved docker.io/library/app@sha256:" + strings.Repeat("c", 64), nil
	}
	t.Cleanup(func() { registrySourceExec = prev })

	compose := &callerRecordingCompose{}
	err := pullResolvedRuntimeImage(context.Background(), compose, "docker.io/library/app:edge", "edge")
	if !errors.Is(err, ErrRegistrySourcePublicDefault) {
		t.Fatalf("public-default must propagate ErrRegistrySourcePublicDefault, got %v", err)
	}
	if len(compose.pulled) != 0 {
		t.Fatalf("public-default must cause NULL pulls, got %d (%v)", len(compose.pulled), compose.pulled)
	}
}

// TestUnavailableResolveWithOptInPullsMutableTag proves the legacy development
// opt-in is the ONLY path that pulls a mutable reference, and only when the
// endpoint merely could not be resolved (not rejected as public-default):
// exactly one pull of the original location happens.
func TestUnavailableResolveWithOptInPullsMutableTag(t *testing.T) {
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "true")
	installFailingNativeResolve(t, "oras: command failed")

	compose := &callerRecordingCompose{}
	if err := pullResolvedRuntimeImage(context.Background(), compose, "registry.example.invalid/org/app:edge", "edge"); err != nil {
		t.Fatalf("opt-in unavailable path must pull, got %v", err)
	}
	if len(compose.pulled) != 1 || compose.pulled[0] != "registry.example.invalid/org/app:edge" {
		t.Fatalf("opt-in must pull exactly the original mutable reference, got %v", compose.pulled)
	}
}

// TestUnavailableResolveWithoutOptInFailsClosed proves that without the
// opt-in the same unavailable endpoint fails closed with NULL pulls.
func TestUnavailableResolveWithoutOptInFailsClosed(t *testing.T) {
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
	installFailingNativeResolve(t, "oras: command failed")

	compose := &callerRecordingCompose{}
	err := pullResolvedRuntimeImage(context.Background(), compose, "registry.example.invalid/org/app:edge", "edge")
	if err == nil {
		t.Fatal("without opt-in an unavailable endpoint must fail closed")
	}
	if !errors.Is(err, ErrRegistrySourceUnavailable) {
		t.Fatalf("expected ErrRegistrySourceUnavailable, got %v", err)
	}
	if len(compose.pulled) != 0 {
		t.Fatalf("without opt-in must cause NULL pulls, got %d (%v)", len(compose.pulled), compose.pulled)
	}
}

func TestCandidateRuntimeImageUsesVerifiedLocalReceiptWithoutPull(t *testing.T) {
	image := "localhost/baseharbor-runtime:ci-native-docker-" + strings.Repeat("a", 40)
	receipt := writeCandidateRuntimeReceipt(t, image, strings.Repeat("a", 40), strings.Repeat("b", 64), "sha256:"+strings.Repeat("c", 64), "docker", "unix:///candidate.sock")
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
	t.Setenv(candidateRuntimeReceiptEnv, receipt)
	installFailingNativeResolve(t, "registry is unavailable")

	compose := &callerRecordingCompose{imageID: "sha256:" + strings.Repeat("c", 64), revision: strings.Repeat("a", 40), binarySHA256: strings.Repeat("b", 64), engineEndpoint: "unix:///candidate.sock"}
	if err := pullResolvedRuntimeImage(context.Background(), compose, image, ""); err != nil {
		t.Fatalf("verified candidate receipt must avoid registry pull: %v", err)
	}
	if len(compose.pulled) != 0 {
		t.Fatalf("verified candidate must not pull localhost registry: %v", compose.pulled)
	}
	// Exactly the two receipt bindings run: the image identity inspect and the
	// binary hash check, both against the exact engine image.
	if len(compose.inspected) != 2 || !strings.Contains(compose.inspected[0], image) || !strings.HasPrefix(compose.inspected[1], "run ") {
		t.Fatalf("candidate receipt did not inspect exact engine image: %v", compose.inspected)
	}
}

// TestCandidateRuntimeImageUsesReceiptWithoutNativeTool proves that an exact,
// receipt-bound CI candidate image is verified against the selected engine
// without requiring a registry resolve tool on the host. Native acceptance
// hosts that only need the local candidate must therefore not install ORAS
// merely because the production registry resolver would otherwise use it.
func TestCandidateRuntimeImageUsesReceiptWithoutNativeTool(t *testing.T) {
	image := "localhost/baseharbor-runtime:ci-native-podman-" + strings.Repeat("a", 40)
	receipt := writeCandidateRuntimeReceipt(t, image, strings.Repeat("a", 40), strings.Repeat("b", 64), strings.Repeat("c", 64), "podman", "podman-local")
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
	t.Setenv(candidateRuntimeReceiptEnv, receipt)
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("BASEHARBOR_TEST_RUNTIME_CONTEXT", "")
	t.Setenv("PATH", t.TempDir())

	compose := &callerRecordingCompose{imageID: strings.Repeat("c", 64), revision: strings.Repeat("a", 40), binarySHA256: strings.Repeat("b", 64), runtime: bhruntime.ProviderPodman}
	if err := pullResolvedRuntimeImage(context.Background(), compose, image, ""); err != nil {
		t.Fatalf("receipt-bound local candidate must verify without native resolve tool: %v", err)
	}
	if len(compose.pulled) != 0 || len(compose.inspected) != 2 {
		t.Fatalf("receipt-bound candidate must inspect local engine without pulling: pulls=%v inspected=%v", compose.pulled, compose.inspected)
	}
}

// TestCandidateRuntimeReceiptAcceptsPodmanImageIDWithoutPrefix proves the
// receipt contract accepts the bare hex digest Podman reports (no sha256:
// prefix), both in the receipt itself and in the engine answer, and that the
// prefix stays optional rather than mandatory.
func TestCandidateRuntimeReceiptAcceptsPodmanImageIDWithoutPrefix(t *testing.T) {
	image := "localhost/baseharbor-runtime:ci-native-podman-" + strings.Repeat("a", 40)
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
	t.Setenv("DOCKER_HOST", "unix:///candidate.sock")
	installFailingNativeResolve(t, "registry is unavailable")

	t.Run("bare receipt and engine id", func(t *testing.T) {
		receipt := writeCandidateRuntimeReceipt(t, image, strings.Repeat("a", 40), strings.Repeat("b", 64), strings.Repeat("c", 64), "podman", "unix:///candidate.sock")
		t.Setenv(candidateRuntimeReceiptEnv, receipt)
		compose := &callerRecordingCompose{imageID: strings.Repeat("c", 64), revision: strings.Repeat("a", 40), binarySHA256: strings.Repeat("b", 64), runtime: bhruntime.ProviderPodman}
		if err := pullResolvedRuntimeImage(context.Background(), compose, image, ""); err != nil {
			t.Fatalf("podman receipt without sha256 prefix must verify: %v", err)
		}
		if len(compose.pulled) != 0 {
			t.Fatalf("verified podman candidate must not pull: %v", compose.pulled)
		}
	})
	t.Run("prefixed engine id against bare receipt", func(t *testing.T) {
		receipt := writeCandidateRuntimeReceipt(t, image, strings.Repeat("a", 40), strings.Repeat("b", 64), strings.Repeat("c", 64), "podman", "unix:///candidate.sock")
		t.Setenv(candidateRuntimeReceiptEnv, receipt)
		compose := &callerRecordingCompose{imageID: "sha256:" + strings.Repeat("c", 64), revision: strings.Repeat("a", 40), binarySHA256: strings.Repeat("b", 64), runtime: bhruntime.ProviderPodman}
		if err := pullResolvedRuntimeImage(context.Background(), compose, image, ""); err != nil {
			t.Fatalf("normalized image id comparison must accept both digest forms: %v", err)
		}
	})
	t.Run("malformed ids stay invalid", func(t *testing.T) {
		for _, imageID := range []string{
			strings.Repeat("c", 63),                    // too short
			strings.Repeat("c", 65),                    // too long
			"sha256:" + strings.Repeat("c", 63),        // prefixed but truncated
			strings.Repeat("z", 64),                    // not hex
			"sha256:sha256:" + strings.Repeat("c", 64), // doubled prefix
			"", // empty
		} {
			receipt := writeCandidateRuntimeReceipt(t, image, strings.Repeat("a", 40), strings.Repeat("b", 64), imageID, "podman", "unix:///candidate.sock")
			t.Setenv(candidateRuntimeReceiptEnv, receipt)
			if _, err := loadCandidateRuntimeReceipt(); err == nil || !strings.Contains(err.Error(), "candidate runtime receipt is invalid") {
				t.Fatalf("image id %q must be rejected by the receipt contract, got %v", imageID, err)
			}
		}
	})
}

// TestCandidateRuntimeReceiptRejectsOtherContext proves a receipt produced for
// a different engine context fails closed before any image inspection and
// without pulling: the selected Docker endpoint and the Podman context
// derivation each reject a foreign receipt context.
func TestCandidateRuntimeReceiptRejectsOtherContext(t *testing.T) {
	image := "localhost/baseharbor-runtime:ci-native-docker-" + strings.Repeat("a", 40)
	installFailingNativeResolve(t, "registry is unavailable")

	t.Run("foreign docker endpoint", func(t *testing.T) {
		receipt := writeCandidateRuntimeReceipt(t, image, strings.Repeat("a", 40), strings.Repeat("b", 64), "sha256:"+strings.Repeat("c", 64), "docker", "unix:///other.sock")
		t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
		t.Setenv(candidateRuntimeReceiptEnv, receipt)
		compose := &callerRecordingCompose{imageID: "sha256:" + strings.Repeat("c", 64), revision: strings.Repeat("a", 40), binarySHA256: strings.Repeat("b", 64), engineEndpoint: "unix:///candidate.sock"}
		err := pullResolvedRuntimeImage(context.Background(), compose, image, "")
		if err == nil || !strings.Contains(err.Error(), "context does not match the selected engine") {
			t.Fatalf("foreign docker context must fail closed, got %v", err)
		}
		if len(compose.pulled) != 0 || len(compose.inspected) != 0 {
			t.Fatalf("foreign context must fail before pull/inspection: pulls=%v inspected=%v", compose.pulled, compose.inspected)
		}
	})

	t.Run("foreign podman context", func(t *testing.T) {
		podmanImage := "localhost/baseharbor-runtime:ci-native-podman-" + strings.Repeat("a", 40)
		receipt := writeCandidateRuntimeReceipt(t, podmanImage, strings.Repeat("a", 40), strings.Repeat("b", 64), strings.Repeat("c", 64), "podman", "unix:///elsewhere.sock")
		t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
		t.Setenv(candidateRuntimeReceiptEnv, receipt)
		t.Setenv("DOCKER_HOST", "")
		t.Setenv("BASEHARBOR_TEST_RUNTIME_CONTEXT", "")
		compose := &callerRecordingCompose{imageID: strings.Repeat("c", 64), revision: strings.Repeat("a", 40), binarySHA256: strings.Repeat("b", 64), runtime: bhruntime.ProviderPodman}
		err := pullResolvedRuntimeImage(context.Background(), compose, podmanImage, "")
		if err == nil || !strings.Contains(err.Error(), "context does not match the selected engine") {
			t.Fatalf("foreign podman context must fail closed, got %v", err)
		}
		if len(compose.pulled) != 0 || len(compose.inspected) != 0 {
			t.Fatalf("foreign context must fail before pull/inspection: pulls=%v inspected=%v", compose.pulled, compose.inspected)
		}
	})
}

// TestCandidateRuntimeReceiptRejectsBinaryHashMismatch proves the receipt
// binary hash is verified against the exact image content: a mismatched
// binary fails closed without pulling.
func TestCandidateRuntimeReceiptRejectsBinaryHashMismatch(t *testing.T) {
	image := "localhost/baseharbor-runtime:docker-" + strings.Repeat("a", 40)
	receipt := writeCandidateRuntimeReceipt(t, image, strings.Repeat("a", 40), strings.Repeat("b", 64), "sha256:"+strings.Repeat("c", 64), "docker", "unix:///candidate.sock")
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
	t.Setenv(candidateRuntimeReceiptEnv, receipt)
	installFailingNativeResolve(t, "registry is unavailable")

	compose := &callerRecordingCompose{imageID: "sha256:" + strings.Repeat("c", 64), revision: strings.Repeat("a", 40), binarySHA256: strings.Repeat("0", 64), engineEndpoint: "unix:///candidate.sock"}
	err := pullResolvedRuntimeImage(context.Background(), compose, image, "")
	if err == nil || !strings.Contains(err.Error(), "binary does not match its receipt") {
		t.Fatalf("mismatched candidate binary must fail closed, got %v", err)
	}
	if len(compose.pulled) != 0 {
		t.Fatalf("mismatched binary must not pull: %v", compose.pulled)
	}
}

func TestCandidateRuntimeImageWithoutReceiptFailsClosedWithoutPull(t *testing.T) {
	image := "localhost/baseharbor-runtime:docker-" + strings.Repeat("d", 40)
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "true")
	t.Setenv(candidateRuntimeReceiptEnv, "")
	installFailingNativeResolve(t, "registry is unavailable")

	compose := &callerRecordingCompose{imageID: "sha256:" + strings.Repeat("e", 64), revision: strings.Repeat("d", 40)}
	err := pullResolvedRuntimeImage(context.Background(), compose, image, "")
	if err == nil || !strings.Contains(err.Error(), "candidate runtime receipt is not configured") {
		t.Fatalf("missing receipt must report the receipt contract, got %v", err)
	}
	if len(compose.pulled) != 0 || len(compose.inspected) != 0 {
		t.Fatalf("missing receipt must fail before pull/inspection: pulls=%v inspected=%v", compose.pulled, compose.inspected)
	}
}

func TestCandidateRuntimeImageWithMismatchedReceiptDoesNotPull(t *testing.T) {
	image := "localhost/baseharbor-runtime:mcp-" + strings.Repeat("f", 40)
	receipt := writeCandidateRuntimeReceipt(t, image, strings.Repeat("a", 40), strings.Repeat("b", 64), "sha256:"+strings.Repeat("c", 64), "podman", "unix:///candidate.sock")
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
	t.Setenv(candidateRuntimeReceiptEnv, receipt)
	t.Setenv("DOCKER_HOST", "unix:///candidate.sock")
	installFailingNativeResolve(t, "registry is unavailable")

	compose := &callerRecordingCompose{imageID: "sha256:" + strings.Repeat("9", 64), revision: strings.Repeat("f", 40), binarySHA256: strings.Repeat("b", 64), runtime: bhruntime.ProviderPodman}
	if err := pullResolvedRuntimeImage(context.Background(), compose, image, ""); err == nil {
		t.Fatal("mismatched candidate image ID must fail closed")
	}
	if len(compose.pulled) != 0 {
		t.Fatalf("mismatched candidate must not pull: %v", compose.pulled)
	}
}

func TestCandidateRuntimeImageWithWrongSourceReceiptDoesNotPull(t *testing.T) {
	image := "localhost/baseharbor-runtime:docker-" + strings.Repeat("a", 40)
	receipt := writeCandidateRuntimeReceipt(t, image, strings.Repeat("b", 40), strings.Repeat("c", 64), "sha256:"+strings.Repeat("d", 64), "docker", "unix:///candidate.sock")
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
	t.Setenv(candidateRuntimeReceiptEnv, receipt)
	installFailingNativeResolve(t, "registry is unavailable")

	compose := &callerRecordingCompose{imageID: "sha256:" + strings.Repeat("d", 64), revision: strings.Repeat("a", 40), binarySHA256: strings.Repeat("c", 64), engineEndpoint: "unix:///candidate.sock"}
	if err := pullResolvedRuntimeImage(context.Background(), compose, image, ""); err == nil || !strings.Contains(err.Error(), "image identity does not match") {
		t.Fatalf("wrong receipt source must fail closed on image identity, got %v", err)
	}
	if len(compose.pulled) != 0 {
		t.Fatalf("wrong receipt source must not pull: %v", compose.pulled)
	}
}

func TestCandidateRuntimeImageDoesNotUseLegacyOptInWithoutReceipt(t *testing.T) {
	image := "localhost/baseharbor-runtime:docker-" + strings.Repeat("e", 40)
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "true")
	t.Setenv(candidateRuntimeReceiptEnv, "")
	installFailingNativeResolve(t, "registry is unavailable")

	compose := &callerRecordingCompose{imageID: "sha256:" + strings.Repeat("f", 64), revision: strings.Repeat("e", 40)}
	if err := pullResolvedRuntimeImage(context.Background(), compose, image, ""); err == nil || !strings.Contains(err.Error(), "candidate runtime receipt is not configured") {
		t.Fatalf("legacy opt-in must not replace candidate receipt, got %v", err)
	}
	if len(compose.pulled) != 0 || len(compose.inspected) != 0 {
		t.Fatalf("candidate without receipt must not pull or inspect: pulls=%v inspected=%v", compose.pulled, compose.inspected)
	}
}

func writeCandidateRuntimeReceipt(t *testing.T, image, source, binary, imageID, runtime, context string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "candidate-runtime-receipt.json")
	content := `{
  "source_sha": "` + source + `",
  "binary_sha256": "` + binary + `",
  "image_ref": "` + image + `",
  "image_id": "` + imageID + `",
  "runtime": "` + runtime + `",
  "context": "` + context + `"
}
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestCandidateRuntimeImageInBrokerCallsPullResolved drives the real broker
// initialization entry point (ensureAndStartRuntimeBrokerWithCoreReport) with
// an exact CI candidate image and no receipt. The production caller must reach
// the fail-closed verifyCandidateRuntimeImagePull path and fail before any
// registry pull, proving the candidate image is verified through the trusted
// runtime-image handoff rather than skipped on IsMutableDevelopmentImage.
func TestCandidateRuntimeImageInBrokerCallsPullResolved(t *testing.T) {
	image := "localhost/baseharbor-runtime:docker-" + strings.Repeat("a", 40)
	t.Setenv("BASEHARBOR_RUNTIME_IMAGE", image)
	// No receipt configured: the candidate pull path must fail closed.
	t.Setenv(candidateRuntimeReceiptEnv, "")
	// A non-mutable candidate so IsMutableDevelopmentImage stays false and the
	// mutable refresh pull does not run; only the candidate verify path applies.
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
	installFailingNativeResolve(t, "registry unavailable")

	compose := &callerRecordingCompose{
		imageID:        "sha256:" + strings.Repeat("b", 64),
		revision:       strings.Repeat("a", 40),
		runtime:        bhruntime.ProviderDocker,
		engineEndpoint: "unix:///candidate.sock",
	}
	m := application.New("candidate-broker-discriminator", "dev", false, false, true)
	if !application.RequiresRuntimeBroker(m) {
		t.Fatal("fixture needs a runtime broker")
	}

	err := ensureAndStartRuntimeBrokerWithCoreReport(
		context.Background(), io.Discard, compose, compose, bhruntime.Files{}, m, application.RuntimeFiles{}, nil,
	)
	if err == nil {
		t.Fatal("broker path must fail closed on a candidate image without a receipt")
	}
	if !strings.Contains(err.Error(), "candidate runtime receipt is not configured") &&
		!strings.Contains(err.Error(), "read candidate runtime receipt") {
		t.Fatalf("broker must route the candidate image through the fail-closed verify path, got %v", err)
	}
	// The fail-closed receipt failure blocks before any registry download:
	// zero pulls prove the candidate image never falls back to a registry.
	if len(compose.pulled) != 0 {
		t.Fatalf("candidate image without receipt must perform no registry pulls, got %v", compose.pulled)
	}
}

// TestCandidateRuntimeImageUsesReceiptWithoutNativeToolInBroker drives the
// production broker path with an exact local candidate image and an empty PATH.
// The full broker lifecycle is not exercised, but the exact candidate is
// verified through the trusted receipt before the unrelated OpenBao
// configuration check; this proves the local candidate path itself does not
// depend on the registry tool merely because the ordinary resolver does.
func TestCandidateRuntimeImageUsesReceiptWithoutNativeToolInBroker(t *testing.T) {
	image := "localhost/baseharbor-runtime:ci-native-docker-" + strings.Repeat("a", 40)
	receipt := writeCandidateRuntimeReceipt(t, image, strings.Repeat("a", 40), strings.Repeat("b", 64), "sha256:"+strings.Repeat("c", 64), "docker", "unix:///candidate.sock")
	t.Setenv("BASEHARBOR_RUNTIME_IMAGE", image)
	t.Setenv(candidateRuntimeReceiptEnv, receipt)
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("BASEHARBOR_TEST_RUNTIME_CONTEXT", "")
	t.Setenv("PATH", t.TempDir())

	compose := &callerRecordingCompose{
		imageID:        "sha256:" + strings.Repeat("c", 64),
		revision:       strings.Repeat("a", 40),
		binarySHA256:   strings.Repeat("b", 64),
		runtime:        bhruntime.ProviderDocker,
		engineEndpoint: "unix:///candidate.sock",
	}
	m := application.New("candidate-broker-no-native-tool", "dev", false, false, true)
	if !application.RequiresRuntimeBroker(m) {
		t.Fatal("fixture needs a runtime broker")
	}
	err := ensureAndStartRuntimeBrokerWithCoreReport(
		context.Background(), io.Discard, compose, compose, bhruntime.Files{}, m, application.RuntimeFiles{}, nil,
	)
	if err == nil || !strings.Contains(err.Error(), "OpenBao manager credentials are not configured") {
		t.Fatalf("narrow broker fixture must reach unrelated OpenBao configuration after exact image verification, got %v", err)
	}
	if len(compose.pulled) != 0 || len(compose.inspected) != 2 {
		t.Fatalf("broker candidate must inspect the exact local image without pulling: pulls=%v inspected=%v", compose.pulled, compose.inspected)
	}
}
