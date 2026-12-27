package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

type recoveringOpenBaoStateRuntime struct {
	bhruntime.RuntimeProvider
	calls int
	ready bool
}

func (r *recoveringOpenBaoStateRuntime) ExecProject(context.Context, string, string, string, string, ...string) (string, error) {
	r.calls++
	if r.ready && r.calls > 1 {
		return `{"initialized":false,"sealed":true,"version":"2.7.0"}`, nil
	}
	return "", errors.New("SQL connection is restarting")
}

func TestOpenBaoReadinessReturnsObservedStateAfterTransientSQLStartup(t *testing.T) {
	runtime := &recoveringOpenBaoStateRuntime{ready: true}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	state, err := waitForOpenBaoStateReady(ctx, runtime, bhruntime.Files{})
	if err != nil || runtime.calls != 2 || state.Initialized || !state.Sealed || state.Version != "2.7.0" {
		t.Fatalf("readiness lost actual seal/bootstrap state: %+v calls=%d err=%v", state, runtime.calls, err)
	}
}

func TestOpenBaoReadinessCannotOutliveCallerDeadline(t *testing.T) {
	runtime := &recoveringOpenBaoStateRuntime{}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := waitForOpenBaoStateReady(ctx, runtime, bhruntime.Files{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unready SQL/OpenBao was accepted or deadline lost: %v", err)
	}
}

// slowPodmanOpenBaoRuntime simulates a rootless Podman host whose member status
// probe fails fast on the first inner unseal (member-1 still rolling) and then
// answers with a valid unsealed status once the caller retries. It records the
// inner deadline it was handed so the test can prove the bounded fix:
// waitForOpenBaoUnsealAfterCredentialRotation must give each inner unseal a
// budget that spans the remaining outer deadline, not a fixed 8s probe window.
type slowPodmanOpenBaoRuntime struct {
	bhruntime.RuntimeProvider
	deadlineObserved time.Time
	haveDeadline     bool
	failOnce         bool
	alwaysFail       bool
	innerCalls       int
}

func (r *slowPodmanOpenBaoRuntime) ExecProject(ctx context.Context, _, _, _, _ string, _ ...string) (string, error) {
	r.innerCalls++
	deadline, hasDeadline := ctx.Deadline()
	if !r.haveDeadline {
		r.haveDeadline = hasDeadline
		r.deadlineObserved = deadline
	}
	if r.failOnce && r.innerCalls == 1 {
		return "", errors.New("podman exec: context deadline exceeded while rolling member-1 status probe")
	}
	if r.alwaysFail {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "", errors.New("podman exec: context deadline exceeded while rolling member-1 status probe")
	}
	// A healthy member answers with a valid status payload the caller can
	// unmarshal into an unsealed HA member.
	return `{"initialized":true,"sealed":false,"version":"2.7.0"}`, nil
}

func (r *slowPodmanOpenBaoRuntime) ExecProjectInput(_ context.Context, _, _, _ string, _ []byte, _ string, _ ...string) (string, error) {
	return "", nil
}

// TestUnsealAfterCredentialRotationSpansRemainingOuterBudget proves the bounded
// fix: the first inner unseal must be allowed to outlive the old 8s probe
// window so a slow Podman member-1 rollout can finish its 30s per-member
// budget. With a 60s caller deadline the observed inner unseal budget must be
// comfortably above 8s while still staying under the 60s outer deadline.
func TestUnsealAfterCredentialRotationSpansRemainingOuterBudget(t *testing.T) {
	dir := t.TempDir()
	runtime := &slowPodmanOpenBaoRuntime{failOnce: true}
	files := bhruntime.Files{HA: true, Compose: filepath.Join(dir, "compose.yaml"), Env: filepath.Join(dir, "runtime.env")}
	recovery := filepath.Join(dir, "openbao-recovery.json")
	if err := os.WriteFile(recovery, []byte(`{"version":1,"key_shares":1,"key_threshold":1,"unseal_keys":["unseal-secret"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	start := time.Now()
	if err := waitForOpenBaoUnsealAfterCredentialRotation(ctx, runtime, files, recovery); err != nil {
		t.Fatalf("unseal after credential rotation failed: %v", err)
	}
	if !runtime.haveDeadline {
		t.Fatalf("inner unseal received no deadline from caller context")
	}
	got := runtime.deadlineObserved.Sub(start)
	if got <= 10*time.Second {
		t.Fatalf("inner unseal budget %v does not span remaining outer budget (>10s expected, proving the old 8s cap is gone)", got)
	}
	if got > 62*time.Second {
		t.Fatalf("inner unseal budget %v is not bounded by the 60s outer deadline", got)
	}
}

// TestUnsealAfterCredentialRotationStillFailsOutsideDeadline proves the outer
// deadline is preserved: once the caller deadline is exhausted the failing
// unseal stops promptly and reports the OpenBao HA unseal failure, it does not
// run its full 60s window.
func TestUnsealAfterCredentialRotationStillFailsOutsideDeadline(t *testing.T) {
	dir := t.TempDir()
	runtime := &slowPodmanOpenBaoRuntime{alwaysFail: true}
	files := bhruntime.Files{HA: true, Compose: filepath.Join(dir, "compose.yaml"), Env: filepath.Join(dir, "runtime.env")}
	recovery := filepath.Join(dir, "openbao-recovery.json")

	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
	defer cancel()

	start := time.Now()
	err := waitForOpenBaoUnsealAfterCredentialRotation(ctx, runtime, files, recovery)
	if err == nil {
		t.Fatal("unseal should fail once outer deadline is exhausted")
	}
	if !strings.Contains(err.Error(), "did not become unsealed") {
		t.Fatalf("unseal error = %v, want the OpenBao HA unseal failure", err)
	}
	if elapsed := time.Since(start); elapsed > 30*time.Second {
		t.Fatalf("unseal ran %v instead of stopping near the 9s caller deadline", elapsed)
	}
}

// blockingOpenBaoRuntime simulates a slow rootless Podman member whose status
// probe only answers when its inner unseal context fires. It records the
// deadline it was handed so a test can prove an attempt is strictly bounded by
// the actual remaining window and never extended by a fixed minimum floor.
type blockingOpenBaoRuntime struct {
	bhruntime.RuntimeProvider
	deadlineObserved time.Time
	haveDeadline     bool
}

func (r *blockingOpenBaoRuntime) ExecProject(ctx context.Context, _, _, _, _ string, _ ...string) (string, error) {
	deadline, hasDeadline := ctx.Deadline()
	if !r.haveDeadline {
		r.haveDeadline = hasDeadline
		r.deadlineObserved = deadline
	}
	<-ctx.Done()
	return "", ctx.Err()
}

func (r *blockingOpenBaoRuntime) ExecProjectInput(ctx context.Context, _, _, _ string, _ []byte, _ string, _ ...string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// TestUnsealAfterCredentialRotationDoesNotOvershootShortRemainingDeadline
// proves the removed 6s minimum cannot overshoot a short remaining window:
// with less than 6s of caller deadline left, the unseal attempt is strictly
// bounded by the actual remaining deadline (never extended to a 6s floor) and
// the loop returns immediately after it instead of sleeping through the
// cancellation.
func TestUnsealAfterCredentialRotationDoesNotOvershootShortRemainingDeadline(t *testing.T) {
	dir := t.TempDir()
	runtime := &blockingOpenBaoRuntime{}
	files := bhruntime.Files{HA: true, Compose: filepath.Join(dir, "compose.yaml"), Env: filepath.Join(dir, "runtime.env")}
	recovery := filepath.Join(dir, "openbao-recovery.json")
	if err := os.WriteFile(recovery, []byte(`{"version":1,"key_shares":1,"key_threshold":1,"unseal_keys":["unseal-secret"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Less than 6s of caller deadline left: the former 6s innerBudget minimum
	// would have handed the attempt a window past this remaining deadline.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	start := time.Now()
	err := waitForOpenBaoUnsealAfterCredentialRotation(ctx, runtime, files, recovery)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "did not become unsealed") {
		t.Fatalf("unseal error = %v, want the OpenBao HA unseal failure", err)
	}
	if !runtime.haveDeadline {
		t.Fatal("inner unseal received no deadline from caller context")
	}
	if got := runtime.deadlineObserved.Sub(start); got > 2250*time.Millisecond {
		t.Fatalf("inner unseal deadline %v extends past the 2s remaining window; no fixed minimum may overshoot it", got)
	}
	if elapsed > 2750*time.Millisecond {
		t.Fatalf("recovery ran %v, overshooting the 2s remaining deadline; the retry sleep must honor ctx", elapsed)
	}
}
