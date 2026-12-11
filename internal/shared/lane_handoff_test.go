package shared

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const laneHandoffTestCard = "0428-354"
const laneHandoffTestBranch = "refs/heads/work/0428-354"
const laneHandoffTestSession = "orca_session_id:4ba8cbd0-e34f-40a7-94b5-5036a8c9c8ca"

func laneHandoffValidEnd(t *testing.T, sha string) []byte {
	t.Helper()
	end := LaneHandoffEnd{
		Schema: LaneHandoffEndSchema, JobID: "task_a4d5e7a6d9de", CardID: laneHandoffTestCard,
		Branch: laneHandoffTestBranch, CandidateSHA: sha, SessionID: laneHandoffTestSession,
		Followup: LaneHandoffFollowup{PullRequest: 2001, Evidence: "ci run 42", Monitor: "reviewer"},
	}
	raw, err := canonicalLaneHandoffJSON(end)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestParseLaneHandoffEndRejectsIncompleteAndMalformedPackets(t *testing.T) {
	const sha = "950760540005ab4a6e2faf8a87dacb608d9fa87e"
	valid := laneHandoffValidEnd(t, sha)
	if _, err := ParseLaneHandoffEnd(valid); err != nil {
		t.Fatalf("valid packet rejected: %v", err)
	}
	cases := map[string]string{
		"missing schema":       strings.Replace(string(valid), `"`+LaneHandoffEndSchema+`"`, `"wrong"`, 1),
		"missing job":          strings.Replace(string(valid), `"job_id":"task_a4d5e7a6d9de",`, "", 1),
		"short card":           strings.Replace(string(valid), `"card_id":"0428-354"`, `"card_id":"354"`, 1),
		"branch not full ref":  strings.Replace(string(valid), `"branch":"`+laneHandoffTestBranch+`"`, `"branch":"work/0428-354"`, 1),
		"branch ref traversal": strings.Replace(string(valid), `"branch":"`+laneHandoffTestBranch+`"`, `"branch":"refs/heads/../etc"`, 1),
		"uppercase sha":        strings.Replace(string(valid), sha, strings.ToUpper(sha), 1),
		"short sha":            strings.Replace(string(valid), sha, sha[:39], 1),
		"missing session":      strings.Replace(string(valid), `,"session_id":"`+laneHandoffTestSession+`"`, "", 1),
		"blank session":        strings.Replace(string(valid), `"session_id":"`+laneHandoffTestSession+`"`, `"session_id":" "`, 1),
		"missing evidence":     strings.Replace(string(valid), `"evidence":"ci run 42",`, "", 1),
		"missing monitor":      strings.Replace(string(valid), `"monitor":"reviewer"`, `"monitor":""`, 1),
		"no pr and no reason":  strings.Replace(string(valid), `,"pull_request":2001`, "", 1),
		"negative pr":          strings.Replace(string(valid), `"pull_request":2001`, `"pull_request":-1`, 1),
		"unknown field":        strings.Replace(string(valid), `"schema":`, `"smuggled":1,"schema":`, 1),
		"trailing content":     string(valid) + "{}",
		"not json":             "{not json",
		"empty":                "",
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseLaneHandoffEnd([]byte(data)); err == nil {
				t.Fatal("invalid packet accepted")
			}
		})
	}
	reason := LaneHandoffFollowup{PullRequest: 0, Reason: "candidate withdrawn", Evidence: "e", Monitor: "m"}
	if reason.validate() != nil {
		t.Fatal("reason-only followup must be valid")
	}
}

func TestPresentLaneHandoffEndRetainsFollowupOfInvalidPacket(t *testing.T) {
	data := []byte(`{"schema":"baseharbor.lane-handoff-end/v1","card_id":"0428-354",` +
		`"candidate_sha":"XYZ","session_id":"","followup":{"reason":"r","evidence":"ev-1","monitor":"mon-1"}}`)
	presented := PresentLaneHandoffEnd(data)
	if presented.CardID != laneHandoffTestCard || presented.CandidateSHA != "XYZ" {
		t.Fatalf("presented identity lost: %+v", presented)
	}
	if presented.Followup == nil || presented.Followup.Evidence != "ev-1" ||
		presented.Followup.Monitor != "mon-1" || presented.Followup.Reason != "r" {
		t.Fatalf("follow-up data of the rejected packet was lost: %+v", presented.Followup)
	}
}

func TestLaneHandoffStoreReleasesSlotExactlyOnce(t *testing.T) {
	root := t.TempDir()
	store, err := NewLaneHandoffStore(root)
	if err != nil {
		t.Fatal(err)
	}
	provisionLaneHandoffSlot(t, store, "slot-a", laneHandoffTestCard, laneHandoffTestSession)
	const sha = "950760540005ab4a6e2faf8a87dacb608d9fa87e"
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	updated, released, err := store.ReleaseSlot("slot-a", sha, ReceiptPath(laneHandoffTestCard, sha), now)
	if err != nil || !released {
		t.Fatalf("first release failed: released=%v err=%v", released, err)
	}
	if updated.State != laneHandoffStateReleased || updated.CandidateSHA != sha || updated.ReleasedAt == "" {
		t.Fatalf("released slot record incomplete: %+v", updated)
	}
	again, released, err := store.ReleaseSlot("slot-a", sha, ReceiptPath(laneHandoffTestCard, sha), now.Add(time.Hour))
	if err != nil || released {
		t.Fatalf("second release must not transition again: released=%v err=%v", released, err)
	}
	if again.ReleasedAt != updated.ReleasedAt {
		t.Fatalf("release evidence changed on a repeat: %s vs %s", again.ReleasedAt, updated.ReleasedAt)
	}
}

func TestLaneHandoffStoreRefusesMalformedSlotRecords(t *testing.T) {
	root := t.TempDir()
	store, err := NewLaneHandoffStore(root)
	if err != nil {
		t.Fatal(err)
	}
	slotDir := filepath.Join(root, laneHandoffSlotsDir)
	for name, raw := range map[string]string{
		"held with release evidence": `{"schema":"` + LaneHandoffSlotSchema + `","card_id":"0428-354","session_id":"` + laneHandoffTestSession + `","state":"held","candidate_sha":"` + strings.Repeat("a", 40) + `"}`,
		"released without evidence":  `{"schema":"` + LaneHandoffSlotSchema + `","card_id":"0428-354","session_id":"` + laneHandoffTestSession + `","state":"released"}`,
		"unknown state":              `{"schema":"` + LaneHandoffSlotSchema + `","card_id":"0428-354","session_id":"` + laneHandoffTestSession + `","state":"pending"}`,
		"trailing content":           `{"schema":"` + LaneHandoffSlotSchema + `","card_id":"0428-354","session_id":"` + laneHandoffTestSession + `","state":"held"}` + " {}",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(slotDir, "bad.json"), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Slots(); err == nil {
				t.Fatal("malformed slot accepted")
			}
			if err := os.Remove(filepath.Join(slotDir, "bad.json")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRunLaneHandoffCompletesRepeatAndInjectedReaderIsFailClosed(t *testing.T) {
	repo, sha := laneHandoffTestRepo(t)
	stateDir := t.TempDir()
	store, err := NewLaneHandoffStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	provisionLaneHandoffSlot(t, store, "slot-a", laneHandoffTestCard, laneHandoffTestSession)
	end := laneHandoffValidEnd(t, sha)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

	result, err := RunLaneHandoff(context.Background(), LaneHandoffOptions{Repository: repo, StateDir: stateDir, Now: now}, end)
	if err != nil || !result.ReleasedNow || result.Idempotent {
		t.Fatalf("first handoff must release: result=%+v err=%v", result, err)
	}
	var receipt LaneHandoffReceipt
	if err := json.Unmarshal(result.ReceiptJSON, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.JobID != "task_a4d5e7a6d9de" || receipt.CardID != laneHandoffTestCard ||
		receipt.Branch != laneHandoffTestBranch || receipt.CandidateSHA != sha ||
		receipt.SessionID != laneHandoffTestSession || receipt.SlotID != "slot-a" {
		t.Fatalf("receipt lost identity: %+v", receipt)
	}
	diskReceipt, err := store.ReadReceipt(laneHandoffTestCard, sha)
	if err != nil || string(diskReceipt) != string(result.ReceiptJSON) {
		t.Fatalf("durable receipt differs from stdout receipt: %v", err)
	}

	repeat, err := RunLaneHandoff(context.Background(), LaneHandoffOptions{Repository: repo, StateDir: stateDir, Now: now.Add(time.Hour)}, end)
	if err != nil || !repeat.Idempotent || repeat.ReleasedNow {
		t.Fatalf("repeat handoff must be idempotent: result=%+v err=%v", repeat, err)
	}
	if string(repeat.ReceiptJSON) != string(result.ReceiptJSON) {
		t.Fatal("repeat handoff changed the receipt")
	}
	records, err := store.Slots()
	if err != nil || len(records) != 1 || records[0].Slot.State != laneHandoffStateReleased ||
		records[0].Slot.ReleasedAt != receipt.CompletedAt.Format(laneHandoffRFC3339) {
		t.Fatalf("slot released more than once or evidence changed: %+v err=%v", records, err)
	}
}

func TestRunLaneHandoffFailsClosedAndRetainsWorkAndSlot(t *testing.T) {
	cases := map[string]struct {
		mutate   func(t *testing.T, repo, stateDir string)
		wantCode string
	}{
		"dirty work": {
			mutate: func(t *testing.T, repo, _ string) {
				if err := os.WriteFile(filepath.Join(repo, "uncommitted.txt"), []byte("wip"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantCode: LaneHandoffCodeDirtyWorktree,
		},
		"branch mismatch": {
			mutate:   func(t *testing.T, _, _ string) {},
			wantCode: LaneHandoffCodeBranchMismatch,
		},
		"sha mismatch": {
			mutate:   func(t *testing.T, _, _ string) {},
			wantCode: LaneHandoffCodeCandidateMismatch,
		},
		"missing slot": {
			mutate: func(t *testing.T, _, stateDir string) {
				if err := os.RemoveAll(filepath.Join(stateDir, laneHandoffSlotsDir)); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(stateDir, laneHandoffSlotsDir), 0o700); err != nil {
					t.Fatal(err)
				}
			},
			wantCode: LaneHandoffCodeSlotUnresolved,
		},
		"ambiguous session": {
			mutate: func(t *testing.T, _, stateDir string) {
				store, err := NewLaneHandoffStore(stateDir)
				if err != nil {
					t.Fatal(err)
				}
				provisionLaneHandoffSlot(t, store, "slot-b", laneHandoffTestCard, laneHandoffTestSession)
			},
			wantCode: LaneHandoffCodeSessionAmbiguous,
		},
		"foreign session": {
			mutate: func(t *testing.T, _, stateDir string) {
				slotDir := filepath.Join(stateDir, laneHandoffSlotsDir)
				entries, err := os.ReadDir(slotDir)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if err := os.Remove(filepath.Join(slotDir, entry.Name())); err != nil {
						t.Fatal(err)
					}
				}
				foreign := LaneHandoffSlot{Schema: LaneHandoffSlotSchema, CardID: laneHandoffTestCard,
					SessionID: "orca_session_id:00000000-0000-0000-0000-000000000000", State: laneHandoffStateHeld}
				raw, err := canonicalLaneHandoffJSON(foreign)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(slotDir, "slot-foreign.json"), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantCode: LaneHandoffCodeSlotUnresolved,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			repo, sha := laneHandoffTestRepo(t)
			stateDir := t.TempDir()
			store, err := NewLaneHandoffStore(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			provisionLaneHandoffSlot(t, store, "slot-a", laneHandoffTestCard, laneHandoffTestSession)
			tc.mutate(t, repo, stateDir)
			end := laneHandoffValidEnd(t, sha)
			if name == "branch mismatch" {
				end = []byte(strings.Replace(string(end), laneHandoffTestBranch, "refs/heads/other", 1))
			}
			if name == "sha mismatch" {
				end = []byte(strings.Replace(string(end), sha, strings.Repeat("b", 40), 1))
			}
			_, err = RunLaneHandoff(context.Background(), LaneHandoffOptions{Repository: repo, StateDir: stateDir}, end)
			var rejection *LaneHandoffRejected
			if !errors.As(err, &rejection) || rejection.Code != tc.wantCode {
				t.Fatalf("want %s rejection, got %v", tc.wantCode, err)
			}
			if !rejection.Recorded {
				t.Fatal("rejection record was not written")
			}
			if _, err := store.ReadReceipt(laneHandoffTestCard, sha); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("rejected handoff must not leave a receipt: %v", err)
			}
			records, err := store.Slots()
			if err != nil {
				t.Fatal(err)
			}
			for _, record := range records {
				if record.Slot.CardID == laneHandoffTestCard && record.Slot.State == laneHandoffStateReleased {
					t.Fatal("rejected handoff released the slot")
				}
			}
			rejected, err := filepath.Glob(filepath.Join(stateDir, laneHandoffRejectedDir, "*.json"))
			if err != nil || len(rejected) == 0 {
				t.Fatalf("no rejection record identified the handoff: %v", err)
			}
			var record LaneHandoffRejection
			raw, err := os.ReadFile(rejected[0])
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &record); err != nil {
				t.Fatal(err)
			}
			if record.Code != tc.wantCode || record.Presented.Followup == nil ||
				record.Presented.Followup.Evidence != "ci run 42" {
				t.Fatalf("rejection record lost identity or follow-up: %+v", record)
			}
		})
	}
}

func TestRunLaneHandoffInjectedStateFailurePreservesWorkAndSlotForRetry(t *testing.T) {
	repo, sha := laneHandoffTestRepo(t)
	stateDir := t.TempDir()
	store, err := NewLaneHandoffStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	provisionLaneHandoffSlot(t, store, "slot-a", laneHandoffTestCard, laneHandoffTestSession)
	end := laneHandoffValidEnd(t, sha)
	slotDir := filepath.Join(stateDir, laneHandoffSlotsDir)

	// Inject the failure after the receipt is durable: the slots directory is
	// temporarily read-only, so the release cannot commit.
	if err := os.Chmod(slotDir, 0o500); err != nil {
		t.Fatal(err)
	}
	_, err = RunLaneHandoff(context.Background(), LaneHandoffOptions{Repository: repo, StateDir: stateDir}, end)
	var rejection *LaneHandoffRejected
	if !errors.As(err, &rejection) || rejection.Code != LaneHandoffCodeStateFailure {
		t.Fatalf("injected failure must fail closed as state_failure, got %v", err)
	}
	if _, err := store.ReadReceipt(laneHandoffTestCard, sha); err != nil {
		t.Fatalf("receipt must remain durable for the retry: %v", err)
	}
	if err := os.Chmod(slotDir, 0o700); err != nil {
		t.Fatal(err)
	}
	result, err := RunLaneHandoff(context.Background(), LaneHandoffOptions{Repository: repo, StateDir: stateDir}, end)
	if err != nil || !result.ReleasedNow || result.Idempotent {
		t.Fatalf("retry must complete the retained handoff with the release: result=%+v err=%v", result, err)
	}
	records, err := store.Slots()
	if err != nil || len(records) != 1 || records[0].Slot.State != laneHandoffStateReleased {
		t.Fatalf("retry must release the retained slot exactly once: %+v err=%v", records, err)
	}
}

func provisionLaneHandoffSlot(t *testing.T, store *LaneHandoffStore, slotID, cardID, sessionID string) {
	t.Helper()
	slot := LaneHandoffSlot{Schema: LaneHandoffSlotSchema, CardID: cardID, SessionID: sessionID, State: laneHandoffStateHeld}
	raw, err := canonicalLaneHandoffJSON(slot)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Root(), laneHandoffSlotsDir, slotID+".json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// laneHandoffTestRepo builds an isolated Git worktree with one committed
// candidate on refs/heads/work/0428-354 and returns its directory and HEAD.
func laneHandoffTestRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("config", "user.email", "lane-handoff@test.local")
	run("config", "user.name", "Lane Handoff Test")
	run("checkout", "-q", "-b", "work/0428-354")
	if err := os.WriteFile(filepath.Join(dir, "candidate.txt"), []byte("candidate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "candidate.txt")
	run("commit", "-q", "-m", "candidate")
	return dir, run("rev-parse", "HEAD")
}
