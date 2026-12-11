package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Integrated lane-handoff runner (0428-354). These tests build the real baha
// CLI exactly as the release path does and drive the hidden lane-handoff
// machine entry as an external child process, so the qualification covers the
// actual binary: successful full handoff, receipt identity, single slot
// release, review/Hosted-CI independence, every fail-closed case, idempotent
// repeats and injected failures with work and slot retained for retry.
const (
	laneHandoffTestCard    = "0428-354"
	laneHandoffTestBranch  = "refs/heads/work/0428-354"
	laneHandoffTestSession = "orca_session_id:4ba8cbd0-e34f-40a7-94b5-5036a8c9c8ca"
	laneHandoffTestJob     = "task_a4d5e7a6d9de"
	laneHandoffTestSlot    = "slot-0428-354"
)

var (
	laneHandoffBinaryOnce sync.Once
	laneHandoffBinPath    string
	laneHandoffBinErr     error
)

// laneHandoffBinary compiles the real baha CLI once per test binary and
// returns its absolute path. The integrated runner must execute the production
// entry, never an in-process stand-in.
func laneHandoffBinary(t *testing.T) string {
	t.Helper()
	laneHandoffBinaryOnce.Do(func() {
		dir, err := os.MkdirTemp("", "baha-lane-handoff-bin-")
		if err != nil {
			laneHandoffBinErr = err
			return
		}
		laneHandoffBinPath = filepath.Join(dir, "baha")
		cmd := exec.Command("go", "build", "-o", laneHandoffBinPath, "./cmd/baha")
		cmd.Dir = moduleRoot(t)
		out, err := cmd.CombinedOutput()
		if err != nil {
			laneHandoffBinErr = fmt.Errorf("go build ./cmd/baha failed: %v\n%s", err, out)
		}
	})
	if laneHandoffBinErr != nil {
		t.Fatal(laneHandoffBinErr)
	}
	if _, err := os.Stat(laneHandoffBinPath); err != nil {
		t.Fatalf("the compiled baha binary must exist: %v", err)
	}
	return laneHandoffBinPath
}

type laneHandoffFixture struct {
	repo     string
	sha      string
	stateDir string
	endFile  string
}

// newLaneHandoffFixture builds an isolated worker worktree with one committed
// candidate on refs/heads/work/0428-354 plus a coordinator-owned lane state
// directory holding exactly one held execution slot for the session.
func newLaneHandoffFixture(t *testing.T) laneHandoffFixture {
	t.Helper()
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("config", "user.email", "lane-handoff@test.local")
	git("config", "user.name", "Lane Handoff Test")
	git("checkout", "-q", "-b", "work/0428-354")
	if err := os.WriteFile(filepath.Join(repo, "candidate.txt"), []byte("candidate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "candidate.txt")
	git("commit", "-q", "-m", "candidate")
	sha := git("rev-parse", "HEAD")

	stateDir := t.TempDir()
	for _, dir := range []string{"slots", "receipts", "rejected"} {
		if err := os.MkdirAll(filepath.Join(stateDir, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	slot := fmt.Sprintf(`{"schema":"baseharbor.lane-handoff-slot/v1","card_id":%q,`+
		`"session_id":%q,"state":"held"}`+"\n", laneHandoffTestCard, laneHandoffTestSession)
	if err := os.WriteFile(filepath.Join(stateDir, "slots", laneHandoffTestSlot+".json"),
		[]byte(slot), 0o600); err != nil {
		t.Fatal(err)
	}
	endFile := filepath.Join(t.TempDir(), "end.json")
	if err := os.WriteFile(endFile, laneHandoffEndPacket(t, sha), 0o600); err != nil {
		t.Fatal(err)
	}
	return laneHandoffFixture{repo: repo, sha: sha, stateDir: stateDir, endFile: endFile}
}

func laneHandoffEndPacket(t *testing.T, sha string) []byte {
	t.Helper()
	end := map[string]any{
		"schema":        "baseharbor.lane-handoff-end/v1",
		"job_id":        laneHandoffTestJob,
		"card_id":       laneHandoffTestCard,
		"branch":        laneHandoffTestBranch,
		"candidate_sha": sha,
		"session_id":    laneHandoffTestSession,
		"followup": map[string]any{
			"pull_request": 2001,
			"evidence":     "hosted CI run 48637235974",
			"monitor":      "Professor X · Entscheidungen",
		},
	}
	raw, err := json.Marshal(end)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// runLaneHandoffChild executes the real baha CLI as a child process through
// one lane-handoff invocation. endFile empty selects stdin delivery.
func runLaneHandoffChild(t *testing.T, fx laneHandoffFixture, endFile string, stdin []byte) (string, string, int) {
	t.Helper()
	args := []string{"--baseharbor-lane-handoff"}
	if endFile != "" {
		args = append(args, endFile)
	}
	cmd := exec.Command(laneHandoffBinary(t), args...)
	cmd.Dir = fx.repo
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"BASEHARBOR_LANE_STATE_DIR=" + fx.stateDir,
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		code = exitErr.ExitCode()
	default:
		t.Fatalf("lane-handoff child could not run: %v", err)
	}
	return stdout.String(), stderr.String(), code
}

func laneHandoffReadSlot(t *testing.T, fx laneHandoffFixture) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fx.stateDir, "slots", laneHandoffTestSlot+".json"))
	if err != nil {
		t.Fatalf("slot record unreadable: %v", err)
	}
	var slot map[string]any
	if err := json.Unmarshal(raw, &slot); err != nil {
		t.Fatalf("slot record invalid: %v", err)
	}
	return slot
}

func laneHandoffReceipts(t *testing.T, fx laneHandoffFixture) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(fx.stateDir, "receipts"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func laneHandoffRejections(t *testing.T, fx laneHandoffFixture) []map[string]any {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(fx.stateDir, "rejected"))
	if err != nil {
		t.Fatal(err)
	}
	var records []map[string]any
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(fx.stateDir, "rejected", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var record map[string]any
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatalf("rejection record invalid: %v", err)
		}
		records = append(records, record)
	}
	return records
}

// laneHandoffAssertWorkRetained proves the child run never mutated the
// worker worktree: the committed candidate and its exact SHA survive.
func laneHandoffAssertWorkRetained(t *testing.T, fx laneHandoffFixture) {
	t.Helper()
	out, err := exec.Command("git", "-C", fx.repo, "rev-parse", "HEAD").CombinedOutput()
	if err != nil {
		t.Fatalf("worktree HEAD unreadable after handoff: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != fx.sha {
		t.Fatalf("worktree HEAD changed: %s", out)
	}
}

func TestLaneHandoffSubprocessFullHandoffReleasesSlotOnceAndPreservesIdentity(t *testing.T) {
	fx := newLaneHandoffFixture(t)
	stdout, stderr, code := runLaneHandoffChild(t, fx, fx.endFile, nil)
	if code != 0 {
		t.Fatalf("full handoff must succeed, got exit %d: %s", code, stderr)
	}
	var receipt map[string]any
	if err := json.Unmarshal([]byte(stdout), &receipt); err != nil {
		t.Fatalf("receipt on stdout is not valid JSON: %v\n%s", err, stdout)
	}
	if receipt["schema"] != "baseharbor.lane-handoff-receipt/v1" ||
		receipt["job_id"] != laneHandoffTestJob || receipt["card_id"] != laneHandoffTestCard ||
		receipt["branch"] != laneHandoffTestBranch || receipt["candidate_sha"] != fx.sha ||
		receipt["session_id"] != laneHandoffTestSession || receipt["slot_id"] != laneHandoffTestSlot {
		t.Fatalf("receipt lost the handoff identity: %s", stdout)
	}
	followup, _ := receipt["followup"].(map[string]any)
	if followup == nil || followup["pull_request"] != float64(2001) ||
		followup["evidence"] != "hosted CI run 48637235974" {
		t.Fatalf("receipt did not preserve the follow-up data: %s", stdout)
	}
	receipts := laneHandoffReceipts(t, fx)
	if len(receipts) != 1 || receipts[0] != laneHandoffTestCard+"--"+fx.sha+".json" {
		t.Fatalf("unexpected receipt records: %v", receipts)
	}
	durable, err := os.ReadFile(filepath.Join(fx.stateDir, "receipts", receipts[0]))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(durable, []byte(stdout)) {
		t.Fatal("durable receipt differs from the child process receipt")
	}
	slot := laneHandoffReadSlot(t, fx)
	if slot["state"] != "released" || slot["candidate_sha"] != fx.sha ||
		slot["receipt"] != "receipts/"+receipts[0] || slot["released_at"] == "" {
		t.Fatalf("slot was not released exactly once with the exact evidence: %v", slot)
	}
	if _, err := time.Parse(time.RFC3339Nano, slot["released_at"].(string)); err != nil {
		t.Fatalf("slot release time invalid: %v", slot["released_at"])
	}
	if rejections := laneHandoffRejections(t, fx); len(rejections) != 0 {
		t.Fatalf("successful handoff recorded rejections: %v", rejections)
	}
	laneHandoffAssertWorkRetained(t, fx)

	// The product surface is untouched by the hidden entry.
	versionOut, err := exec.Command(laneHandoffBinary(t), "version").CombinedOutput()
	if err != nil {
		t.Fatalf("the real baha CLI must still serve its product surface: %v\n%s", err, versionOut)
	}
	if !strings.Contains(string(versionOut), "baha") {
		t.Fatalf("unexpected baha version output: %s", versionOut)
	}
}

func TestLaneHandoffSubprocessRepeatHandoffIsIdempotent(t *testing.T) {
	fx := newLaneHandoffFixture(t)
	firstOut, _, code := runLaneHandoffChild(t, fx, fx.endFile, nil)
	if code != 0 {
		t.Fatalf("first handoff failed: exit %d", code)
	}
	releasedAt := laneHandoffReadSlot(t, fx)["released_at"]
	durableBefore, err := os.ReadFile(filepath.Join(fx.stateDir, "receipts",
		laneHandoffTestCard+"--"+fx.sha+".json"))
	if err != nil {
		t.Fatal(err)
	}
	secondOut, stderr, code := runLaneHandoffChild(t, fx, fx.endFile, nil)
	if code != 0 {
		t.Fatalf("repeated valid handoff must succeed: exit %d: %s", code, stderr)
	}
	if secondOut != firstOut {
		t.Fatal("repeat handoff changed the receipt identity")
	}
	durableAfter, err := os.ReadFile(filepath.Join(fx.stateDir, "receipts",
		laneHandoffTestCard+"--"+fx.sha+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(durableBefore, durableAfter) {
		t.Fatal("repeat handoff rewrote the durable receipt")
	}
	if after := laneHandoffReadSlot(t, fx); after["released_at"] != releasedAt || after["state"] != "released" {
		t.Fatalf("repeat handoff released the slot again: %v", after)
	}
	if receipts := laneHandoffReceipts(t, fx); len(receipts) != 1 {
		t.Fatalf("repeat handoff multiplied receipts: %v", receipts)
	}
}

func TestLaneHandoffSubprocessReviewAndHostedCIContinueIndependently(t *testing.T) {
	fx := newLaneHandoffFixture(t)
	stdout, _, code := runLaneHandoffChild(t, fx, fx.endFile, nil)
	if code != 0 {
		t.Fatalf("handoff failed: exit %d", code)
	}
	slotAfterHandoff := laneHandoffReadSlot(t, fx)
	// The handoff boundary must not have waited for or invented review/CI
	// state: only slot, receipt and rejection namespaces may exist.
	for _, entry := range mustReadDir(t, fx.stateDir) {
		if entry != "slots" && entry != "receipts" && entry != "rejected" {
			t.Fatalf("handoff touched unexpected lane state: %s", entry)
		}
	}

	// Review and Hosted CI continue on their own after the slot was released.
	reviewDir := filepath.Join(fx.stateDir, "review")
	ciDir := filepath.Join(fx.stateDir, "ci")
	for _, dir := range []string{reviewDir, ciDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	reviewMarker := []byte(`{"card_id":"` + laneHandoffTestCard + `","result":"approved"}`)
	ciMarker := []byte(`{"card_id":"` + laneHandoffTestCard + `","run":"https://example.invalid/run/1","result":"success"}`)
	if err := os.WriteFile(filepath.Join(reviewDir, laneHandoffTestCard+".json"), reviewMarker, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ciDir, laneHandoffTestCard+".json"), ciMarker, 0o600); err != nil {
		t.Fatal(err)
	}

	// A repeated handoff after review/CI completed must stay idempotent and
	// must never modify the downstream evidence or the released slot.
	againOut, stderr, code := runLaneHandoffChild(t, fx, fx.endFile, nil)
	if code != 0 {
		t.Fatalf("post-review handoff must stay idempotent: exit %d: %s", code, stderr)
	}
	if againOut != stdout {
		t.Fatal("post-review handoff changed the receipt")
	}
	if after := laneHandoffReadSlot(t, fx); after["released_at"] != slotAfterHandoff["released_at"] ||
		after["state"] != "released" {
		t.Fatalf("review/CI progress changed the slot release: %v", after)
	}
	for path, want := range map[string][]byte{
		filepath.Join(reviewDir, laneHandoffTestCard+".json"): reviewMarker,
		filepath.Join(ciDir, laneHandoffTestCard+".json"):     ciMarker,
	} {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("handoff disturbed review/Hosted CI evidence: %v", err)
		}
	}
}

func TestLaneHandoffSubprocessInvalidEndDataFailsClosed(t *testing.T) {
	var badSHA = strings.Repeat("b", 39)
	cases := map[string]struct {
		end       func(t *testing.T, sha string) []byte
		delivery  string // "file" or "stdin"
		wantCode  int
		wantLabel string
		record    bool
	}{
		"missing file": {
			delivery: "file", wantCode: 2,
			end: func(t *testing.T, sha string) []byte { return nil },
		},
		"empty stdin": {
			delivery: "stdin", wantCode: 2,
			end: func(t *testing.T, sha string) []byte { return nil },
		},
		"invalid json": {
			delivery: "file", wantCode: 1, wantLabel: "invalid_end", record: true,
			end: func(t *testing.T, sha string) []byte { return []byte("{not json") },
		},
		"missing session identity": {
			delivery: "file", wantCode: 1, wantLabel: "invalid_end", record: true,
			end: func(t *testing.T, sha string) []byte {
				return bytes.Replace(laneHandoffEndPacket(t, sha),
					[]byte(`,"session_id":"`+laneHandoffTestSession+`"`), []byte(""), 1)
			},
		},
		"branch not full ref": {
			delivery: "file", wantCode: 1, wantLabel: "invalid_end", record: true,
			end: func(t *testing.T, sha string) []byte {
				return bytes.Replace(laneHandoffEndPacket(t, sha),
					[]byte(`"branch":"`+laneHandoffTestBranch+`"`), []byte(`"branch":"work/0428-354"`), 1)
			},
		},
		"malformed candidate sha": {
			delivery: "file", wantCode: 1, wantLabel: "invalid_end", record: true,
			end: func(t *testing.T, sha string) []byte {
				return bytes.Replace(laneHandoffEndPacket(t, sha), []byte(sha), []byte(badSHA), 1)
			},
		},
		"unknown field": {
			delivery: "file", wantCode: 1, wantLabel: "invalid_end", record: true,
			end: func(t *testing.T, sha string) []byte {
				return bytes.Replace(laneHandoffEndPacket(t, sha), []byte(`"schema":`), []byte(`"smuggled":true,"schema":`), 1)
			},
		},
		"missing follow-up evidence": {
			delivery: "file", wantCode: 1, wantLabel: "invalid_end", record: true,
			end: func(t *testing.T, sha string) []byte {
				return bytes.Replace(laneHandoffEndPacket(t, sha),
					[]byte(`"evidence":"hosted CI run 48637235974",`), []byte(""), 1)
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newLaneHandoffFixture(t)
			var stdout, stderr string
			var code int
			if tc.delivery == "stdin" {
				stdout, stderr, code = runLaneHandoffChild(t, fx, "", tc.end(t, fx.sha))
			} else {
				endFile := fx.endFile
				if tc.end(t, fx.sha) == nil {
					endFile = filepath.Join(t.TempDir(), "does-not-exist.json")
				} else {
					if err := os.WriteFile(fx.endFile, tc.end(t, fx.sha), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				stdout, stderr, code = runLaneHandoffChild(t, fx, endFile, nil)
			}
			if code != tc.wantCode {
				t.Fatalf("want exit %d, got %d (stderr: %s)", tc.wantCode, code, stderr)
			}
			if code == 0 || stdout != "" {
				t.Fatalf("invalid END data must fail closed without a receipt: %s", stdout)
			}
			if tc.record {
				if !strings.Contains(stderr, "["+tc.wantLabel+"]") {
					t.Fatalf("stderr must identify the rejection: %s", stderr)
				}
				rejections := laneHandoffRejections(t, fx)
				if len(rejections) == 0 {
					t.Fatal("the rejected handoff was not identified by a durable record")
				}
				found := false
				for _, record := range rejections {
					if record["code"] == tc.wantLabel {
						found = true
					}
				}
				if !found {
					t.Fatalf("no rejection record with code %s: %v", tc.wantLabel, rejections)
				}
				// The follow-up data of the rejected packet must be retained.
				// Only a syntactically unparsable packet can carry nothing.
				if name != "invalid json" {
					retained := false
					for _, record := range rejections {
						presented, _ := record["presented"].(map[string]any)
						if presented == nil {
							continue
						}
						followup, _ := presented["followup"].(map[string]any)
						if followup != nil && followup["monitor"] == "Professor X · Entscheidungen" {
							retained = true
						}
					}
					if !retained {
						t.Fatal("the rejected handoff lost its follow-up data")
					}
				}
			}
			slot := laneHandoffReadSlot(t, fx)
			if slot["state"] != "held" {
				t.Fatalf("invalid END data must retain the execution slot: %v", slot)
			}
			if receipts := laneHandoffReceipts(t, fx); len(receipts) != 0 {
				t.Fatalf("invalid END data produced a receipt: %v", receipts)
			}
			laneHandoffAssertWorkRetained(t, fx)
		})
	}
}

func TestLaneHandoffSubprocessDirtyWorkFailsClosed(t *testing.T) {
	fx := newLaneHandoffFixture(t)
	if err := os.WriteFile(filepath.Join(fx.repo, "uncommitted.txt"), []byte("work in progress\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runLaneHandoffChild(t, fx, fx.endFile, nil)
	if code != 1 || !strings.Contains(stderr, "[dirty_worktree]") {
		t.Fatalf("dirty work must fail closed, got exit %d: %s", code, stderr)
	}
	if slot := laneHandoffReadSlot(t, fx); slot["state"] != "held" {
		t.Fatalf("dirty handoff must retain the slot: %v", slot)
	}
	if receipts := laneHandoffReceipts(t, fx); len(receipts) != 0 {
		t.Fatalf("dirty handoff produced a receipt: %v", receipts)
	}
	rejections := laneHandoffRejections(t, fx)
	if len(rejections) == 0 {
		t.Fatal("dirty handoff was not recorded")
	}
	presented, _ := rejections[0]["presented"].(map[string]any)
	followup, _ := presented["followup"].(map[string]any)
	if followup == nil || followup["evidence"] != "hosted CI run 48637235974" {
		t.Fatalf("dirty handoff lost its follow-up data: %v", rejections[0])
	}
	// The uncommitted work itself is untouched.
	content, err := os.ReadFile(filepath.Join(fx.repo, "uncommitted.txt"))
	if err != nil || string(content) != "work in progress\n" {
		t.Fatalf("the dirty handoff disturbed the retained work: %v", err)
	}
	laneHandoffAssertWorkRetained(t, fx)
}

func TestLaneHandoffSubprocessBranchAndShaMismatchFailClosed(t *testing.T) {
	t.Run("branch mismatch", func(t *testing.T) {
		fx := newLaneHandoffFixture(t)
		end := bytes.Replace(laneHandoffEndPacket(t, fx.sha),
			[]byte(`"branch":"`+laneHandoffTestBranch+`"`), []byte(`"branch":"refs/heads/other"`), 1)
		endFile := filepath.Join(t.TempDir(), "end.json")
		if err := os.WriteFile(endFile, end, 0o600); err != nil {
			t.Fatal(err)
		}
		_, stderr, code := runLaneHandoffChild(t, fx, endFile, nil)
		if code != 1 || !strings.Contains(stderr, "[branch_mismatch]") {
			t.Fatalf("branch mismatch must fail closed, got exit %d: %s", code, stderr)
		}
		if slot := laneHandoffReadSlot(t, fx); slot["state"] != "held" {
			t.Fatalf("branch mismatch must retain the slot: %v", slot)
		}
		if rejections := laneHandoffRejections(t, fx); len(rejections) == 0 {
			t.Fatal("branch mismatch was not recorded")
		}
		laneHandoffAssertWorkRetained(t, fx)
	})
	t.Run("sha mismatch", func(t *testing.T) {
		fx := newLaneHandoffFixture(t)
		end := bytes.Replace(laneHandoffEndPacket(t, fx.sha), []byte(fx.sha),
			[]byte(strings.Repeat("c", 40)), 1)
		endFile := filepath.Join(t.TempDir(), "end.json")
		if err := os.WriteFile(endFile, end, 0o600); err != nil {
			t.Fatal(err)
		}
		_, stderr, code := runLaneHandoffChild(t, fx, endFile, nil)
		if code != 1 || !strings.Contains(stderr, "[candidate_mismatch]") {
			t.Fatalf("SHA mismatch must fail closed, got exit %d: %s", code, stderr)
		}
		if slot := laneHandoffReadSlot(t, fx); slot["state"] != "held" {
			t.Fatalf("SHA mismatch must retain the slot: %v", slot)
		}
		laneHandoffAssertWorkRetained(t, fx)
	})
	t.Run("detached head", func(t *testing.T) {
		fx := newLaneHandoffFixture(t)
		out, err := exec.Command("git", "-C", fx.repo, "checkout", "-q", "--detach", fx.sha).CombinedOutput()
		if err != nil {
			t.Fatalf("fixture cannot detach: %v\n%s", err, out)
		}
		_, stderr, code := runLaneHandoffChild(t, fx, fx.endFile, nil)
		if code != 1 || !strings.Contains(stderr, "[detached_head]") {
			t.Fatalf("detached HEAD must fail closed, got exit %d: %s", code, stderr)
		}
		if slot := laneHandoffReadSlot(t, fx); slot["state"] != "held" {
			t.Fatalf("detached HEAD must retain the slot: %v", slot)
		}
	})
}

func TestLaneHandoffSubprocessSessionIdentityFailsClosed(t *testing.T) {
	t.Run("missing slot for the presented session", func(t *testing.T) {
		fx := newLaneHandoffFixture(t)
		slotPath := filepath.Join(fx.stateDir, "slots", laneHandoffTestSlot+".json")
		foreign := fmt.Sprintf(`{"schema":"baseharbor.lane-handoff-slot/v1","card_id":%q,`+
			`"session_id":"orca_session_id:11111111-1111-1111-1111-111111111111","state":"held"}`+"\n",
			laneHandoffTestCard)
		if err := os.WriteFile(slotPath, []byte(foreign), 0o600); err != nil {
			t.Fatal(err)
		}
		_, stderr, code := runLaneHandoffChild(t, fx, fx.endFile, nil)
		if code != 1 || !strings.Contains(stderr, "[slot_unresolved]") {
			t.Fatalf("a foreign session must fail closed, got exit %d: %s", code, stderr)
		}
		slot, err := os.ReadFile(slotPath)
		if err != nil || !strings.Contains(string(slot), `"state":"held"`) {
			t.Fatalf("the foreign slot must stay held and untouched: %v %s", err, slot)
		}
		if receipts := laneHandoffReceipts(t, fx); len(receipts) != 0 {
			t.Fatalf("unresolved session produced a receipt: %v", receipts)
		}
		laneHandoffAssertWorkRetained(t, fx)
	})
	t.Run("ambiguous session identity", func(t *testing.T) {
		fx := newLaneHandoffFixture(t)
		duplicate := fmt.Sprintf(`{"schema":"baseharbor.lane-handoff-slot/v1","card_id":%q,`+
			`"session_id":%q,"state":"held"}`+"\n", laneHandoffTestCard, laneHandoffTestSession)
		if err := os.WriteFile(filepath.Join(fx.stateDir, "slots", "slot-duplicate.json"),
			[]byte(duplicate), 0o600); err != nil {
			t.Fatal(err)
		}
		_, stderr, code := runLaneHandoffChild(t, fx, fx.endFile, nil)
		if code != 1 || !strings.Contains(stderr, "[session_ambiguous]") {
			t.Fatalf("ambiguous session identity must fail closed, got exit %d: %s", code, stderr)
		}
		for _, name := range []string{laneHandoffTestSlot, "slot-duplicate"} {
			slot := laneHandoffReadSlotNamed(t, fx, name)
			if slot["state"] != "held" {
				t.Fatalf("ambiguous handoff must retain every slot: %s=%v", name, slot)
			}
		}
		if receipts := laneHandoffReceipts(t, fx); len(receipts) != 0 {
			t.Fatalf("ambiguous handoff produced a receipt: %v", receipts)
		}
		laneHandoffAssertWorkRetained(t, fx)
	})
}

func laneHandoffReadSlotNamed(t *testing.T, fx laneHandoffFixture, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fx.stateDir, "slots", name+".json"))
	if err != nil {
		t.Fatalf("slot record unreadable: %v", err)
	}
	var slot map[string]any
	if err := json.Unmarshal(raw, &slot); err != nil {
		t.Fatal(err)
	}
	return slot
}

func TestLaneHandoffSubprocessInjectedFailurePreservesWorkAndSlotForRetry(t *testing.T) {
	fx := newLaneHandoffFixture(t)

	// Phase 1: the receipt cannot be recorded. Nothing becomes durable and
	// the handoff fails closed with work and slot retained.
	receiptsDir := filepath.Join(fx.stateDir, "receipts")
	if err := os.Chmod(receiptsDir, 0o500); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runLaneHandoffChild(t, fx, fx.endFile, nil)
	if err := os.Chmod(receiptsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if code != 1 || !strings.Contains(stderr, "[state_failure]") {
		t.Fatalf("receipt failure must fail closed, got exit %d: %s", code, stderr)
	}
	if slot := laneHandoffReadSlot(t, fx); slot["state"] != "held" {
		t.Fatalf("receipt failure must retain the slot: %v", slot)
	}
	if receipts := laneHandoffReceipts(t, fx); len(receipts) != 0 {
		t.Fatalf("receipt failure produced a receipt: %v", receipts)
	}
	laneHandoffAssertWorkRetained(t, fx)

	// Phase 2: the receipt is durable but the slot release cannot commit. The
	// completed receipt is retained and the slot stays held for the retry.
	slotsDir := filepath.Join(fx.stateDir, "slots")
	if err := os.Chmod(slotsDir, 0o500); err != nil {
		t.Fatal(err)
	}
	_, stderr, code = runLaneHandoffChild(t, fx, fx.endFile, nil)
	if code != 1 || !strings.Contains(stderr, "[state_failure]") {
		t.Fatalf("release failure must fail closed, got exit %d: %s", code, stderr)
	}
	receiptPath := filepath.Join(receiptsDir, laneHandoffTestCard+"--"+fx.sha+".json")
	durable, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatalf("the durable receipt must survive the injected release failure: %v", err)
	}
	if slot := laneHandoffReadSlot(t, fx); slot["state"] != "held" {
		t.Fatalf("release failure must retain the held slot: %v", slot)
	}
	laneHandoffAssertWorkRetained(t, fx)
	if err := os.Chmod(slotsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Retry: the retained handoff completes without rewriting the receipt and
	// releases the slot exactly once.
	stdout, stderr, code := runLaneHandoffChild(t, fx, fx.endFile, nil)
	if code != 0 {
		t.Fatalf("retry must complete the retained handoff: exit %d: %s", code, stderr)
	}
	if stdout != string(durable) {
		t.Fatal("the retry changed the retained receipt")
	}
	slot := laneHandoffReadSlot(t, fx)
	if slot["state"] != "released" || slot["candidate_sha"] != fx.sha {
		t.Fatalf("retry must release the retained slot exactly once: %v", slot)
	}
	releasedAt := slot["released_at"]
	if _, err := time.Parse(time.RFC3339Nano, releasedAt.(string)); err != nil {
		t.Fatalf("retry release time invalid: %v", releasedAt)
	}
	againOut, _, code := runLaneHandoffChild(t, fx, fx.endFile, nil)
	if code != 0 || againOut != stdout {
		t.Fatalf("post-retry handoff must stay idempotent: exit %d", code)
	}
	if after := laneHandoffReadSlot(t, fx); after["released_at"] != releasedAt {
		t.Fatalf("the slot released again after the retry: %v", after)
	}
	laneHandoffAssertWorkRetained(t, fx)
}

func mustReadDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}
