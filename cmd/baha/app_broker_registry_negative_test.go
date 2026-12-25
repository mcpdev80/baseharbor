package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// callerRecordingCompose records every PullImage reference the production
// caller performs; the negative cells assert this record stays NULL.
type callerRecordingCompose struct {
	bhruntime.RuntimeProvider
	pulled       []string
	inspected    []string
	imageID      string
	revision     string
	binarySHA256 string
	runtime      bhruntime.ProviderKind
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
	receipt := writeCandidateRuntimeReceipt(t, image, strings.Repeat("a", 40), strings.Repeat("b", 64), "sha256:"+strings.Repeat("c", 64), "docker")
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
	t.Setenv(candidateRuntimeReceiptEnv, receipt)
	installFailingNativeResolve(t, "registry is unavailable")

	compose := &callerRecordingCompose{imageID: "sha256:" + strings.Repeat("c", 64), revision: strings.Repeat("a", 40), binarySHA256: strings.Repeat("b", 64)}
	if err := pullResolvedRuntimeImage(context.Background(), compose, image, ""); err != nil {
		t.Fatalf("verified candidate receipt must avoid registry pull: %v", err)
	}
	if len(compose.pulled) != 0 {
		t.Fatalf("verified candidate must not pull localhost registry: %v", compose.pulled)
	}
	if len(compose.inspected) != 1 || !strings.Contains(compose.inspected[0], image) {
		t.Fatalf("candidate receipt did not inspect exact engine image: %v", compose.inspected)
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
	receipt := writeCandidateRuntimeReceipt(t, image, strings.Repeat("a", 40), strings.Repeat("b", 64), "sha256:"+strings.Repeat("c", 64), "podman")
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
	t.Setenv(candidateRuntimeReceiptEnv, receipt)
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
	receipt := writeCandidateRuntimeReceipt(t, image, strings.Repeat("b", 40), strings.Repeat("c", 64), "sha256:"+strings.Repeat("d", 64), "docker")
	t.Setenv(envAllowMutableDevelopmentRuntimeImage, "")
	t.Setenv(candidateRuntimeReceiptEnv, receipt)
	installFailingNativeResolve(t, "registry is unavailable")

	compose := &callerRecordingCompose{imageID: "sha256:" + strings.Repeat("d", 64), revision: strings.Repeat("a", 40), binarySHA256: strings.Repeat("c", 64)}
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

func writeCandidateRuntimeReceipt(t *testing.T, image, source, binary, imageID, runtime string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "candidate-runtime-receipt.json")
	content := `{
  "source_sha": "` + source + `",
  "binary_sha256": "` + binary + `",
  "image_ref": "` + image + `",
  "image_id": "` + imageID + `",
  "runtime": "` + runtime + `",
  "context": "unix:///candidate.sock"
}
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
