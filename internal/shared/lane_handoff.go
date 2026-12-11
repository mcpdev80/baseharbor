package shared

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Lane handoff run (0428-354). One run hands over one completed candidate:
// it verifies the END packet against the real worktree, resolves exactly one
// held execution slot for the presented card+session identity, records the
// durable receipt and releases the slot exactly once. Review and Hosted CI
// are independent downstream consumers: the run neither waits for nor writes
// any review or CI state, so the slot is released at the handoff boundary
// while review and CI continue on their own.
//
// Every failure path is fail-closed: the worktree is never mutated by a
// handoff run, a rejected or incomplete handoff retains its slot for retry,
// and a rejected handoff is identified by a durable rejection record that
// preserves its follow-up data.
const (
	LaneHandoffCodeInvalidEnd        = "invalid_end"
	LaneHandoffCodeStateUnavailable  = "state_unavailable"
	LaneHandoffCodeRepositoryMissing = "repository_unreadable"
	LaneHandoffCodeDetachedHead      = "detached_head"
	LaneHandoffCodeBranchMismatch    = "branch_mismatch"
	LaneHandoffCodeDirtyWorktree     = "dirty_worktree"
	LaneHandoffCodeCandidateMismatch = "candidate_mismatch"
	LaneHandoffCodeSlotUnresolved    = "slot_unresolved"
	LaneHandoffCodeSessionAmbiguous  = "session_ambiguous"
	LaneHandoffCodeReceiptConflict   = "receipt_conflict"
	LaneHandoffCodeStateFailure      = "state_failure"
)

// LaneHandoffReceipt is the durable handoff record. It preserves the job and
// card identity, the full refs/heads branch, the exact candidate SHA, the
// session identity, the released slot and the follow-up data, verbatim.
type LaneHandoffReceipt struct {
	Schema       string              `json:"schema"`
	JobID        string              `json:"job_id"`
	CardID       string              `json:"card_id"`
	Branch       string              `json:"branch"`
	CandidateSHA string              `json:"candidate_sha"`
	SessionID    string              `json:"session_id"`
	SlotID       string              `json:"slot_id"`
	Followup     LaneHandoffFollowup `json:"followup"`
	CompletedAt  time.Time           `json:"completed_at"`
}

// LaneHandoffOptions locates the handoff inputs: the worker worktree, the
// coordinator-owned lane state directory and the timestamp for this run.
type LaneHandoffOptions struct {
	Repository string
	StateDir   string
	Now        time.Time
}

// LaneHandoffResult reports what one run did. ReceiptJSON is the canonical
// receipt bytes (also the machine entry's stdout payload); Idempotent marks a
// run that completed an already-recorded handoff without changing state;
// ReleasedNow marks the run that performed the held-to-released transition.
type LaneHandoffResult struct {
	ReceiptJSON []byte
	SlotID      string
	Idempotent  bool
	ReleasedNow bool
}

// LaneHandoffRejected is the fail-closed verdict on one handoff attempt. The
// rejection is identified by a stable code and reason; Recorded reports
// whether the durable rejection record could be written (a broken state
// directory cannot record, but still fails closed).
type LaneHandoffRejected struct {
	Code     string
	Reason   string
	Recorded bool
}

func (e *LaneHandoffRejected) Error() string {
	return fmt.Sprintf("lane handoff rejected [%s]: %s", e.Code, e.Reason)
}

// RunLaneHandoff executes one handoff against the real worktree. endData is
// the raw END packet; it is validated, never partially applied. The function
// returns *LaneHandoffRejected for every fail-closed outcome.
func RunLaneHandoff(ctx context.Context, opts LaneHandoffOptions, endData []byte) (LaneHandoffResult, error) {
	end, err := ParseLaneHandoffEnd(endData)
	if err != nil {
		return LaneHandoffResult{}, rejectLaneHandoff(opts, LaneHandoffCodeInvalidEnd,
			err.Error(), PresentLaneHandoffEnd(endData))
	}
	store, err := NewLaneHandoffStore(opts.StateDir)
	if err != nil {
		return LaneHandoffResult{}, &LaneHandoffRejected{
			Code: LaneHandoffCodeStateUnavailable, Reason: err.Error()}
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	if err := verifyLaneHandoffWorktree(ctx, opts.Repository, end); err != nil {
		return LaneHandoffResult{}, rejectLaneHandoff(opts, errCode(err), err.Error(),
			PresentLaneHandoffEnd(endData))
	}
	records, err := store.Slots()
	if err != nil {
		return LaneHandoffResult{}, &LaneHandoffRejected{
			Code: LaneHandoffCodeStateUnavailable, Reason: err.Error()}
	}
	slot, receiptJSON, result, err := resolveLaneHandoffSlot(records, end, store, now)
	if err != nil {
		if rejection, ok := err.(*LaneHandoffRejected); ok {
			return LaneHandoffResult{}, rejectLaneHandoffRecorded(opts, rejection, endData)
		}
		return LaneHandoffResult{}, err
	}
	if result != nil {
		return *result, nil
	}
	receipt := LaneHandoffReceipt{
		Schema:       LaneHandoffReceiptSchema,
		JobID:        end.JobID,
		CardID:       end.CardID,
		Branch:       end.Branch,
		CandidateSHA: end.CandidateSHA,
		SessionID:    end.SessionID,
		SlotID:       slot.SlotID,
		Followup:     end.Followup,
		CompletedAt:  now,
	}
	receiptJSON, err = retainLaneHandoffReceipt(store, end, receipt)
	if err != nil {
		var conflict *laneHandoffReceiptConflict
		if errors.As(err, &conflict) {
			return LaneHandoffResult{}, rejectLaneHandoffRecorded(opts,
				&LaneHandoffRejected{Code: LaneHandoffCodeReceiptConflict, Reason: conflict.reason}, endData)
		}
		return LaneHandoffResult{}, &LaneHandoffRejected{
			Code:   LaneHandoffCodeStateFailure,
			Reason: fmt.Sprintf("record the handoff receipt: %v", err)}
	}
	updated, released, err := store.ReleaseSlot(slot.SlotID, end.CandidateSHA,
		ReceiptPath(end.CardID, end.CandidateSHA), now)
	if err != nil {
		// The receipt may already be durable; the slot is still held, so a
		// retry completes the release without losing work or state.
		return LaneHandoffResult{}, &LaneHandoffRejected{
			Code:   LaneHandoffCodeStateFailure,
			Reason: fmt.Sprintf("release execution slot %q: %v", slot.SlotID, err)}
	}
	if !released {
		if err := verifyIdempotentRelease(store, updated, end); err != nil {
			return LaneHandoffResult{}, rejectLaneHandoffRecorded(opts,
				&LaneHandoffRejected{Code: LaneHandoffCodeReceiptConflict, Reason: err.Error()}, endData)
		}
		return LaneHandoffResult{ReceiptJSON: receiptJSON, SlotID: slot.SlotID, Idempotent: true}, nil
	}
	return LaneHandoffResult{ReceiptJSON: receiptJSON, SlotID: slot.SlotID, ReleasedNow: true}, nil
}

// resolveLaneHandoffSlot resolves exactly one slot for the presented card and
// session identity. A held slot continues the handoff; an already released
// slot only completes idempotently when its receipt matches this packet.
// result is non-nil when the run finished without a new release.
func resolveLaneHandoffSlot(records []LaneHandoffSlotRecord, end LaneHandoffEnd,
	store *LaneHandoffStore, now time.Time) (slot LaneHandoffSlotRecord, receiptJSON []byte,
	result *LaneHandoffResult, err error) {
	var held, released []LaneHandoffSlotRecord
	for _, record := range records {
		if record.Slot.CardID != end.CardID || record.Slot.SessionID != end.SessionID {
			continue
		}
		switch record.Slot.State {
		case laneHandoffStateHeld:
			held = append(held, record)
		case laneHandoffStateReleased:
			released = append(released, record)
		}
	}
	switch {
	case len(held) > 1:
		return slot, nil, nil, &LaneHandoffRejected{Code: LaneHandoffCodeSessionAmbiguous,
			Reason: fmt.Sprintf("session identity resolves to %d held execution slots; a handoff releases exactly one", len(held))}
	case len(held) == 1:
		return held[0], nil, nil, nil
	case len(released) == 0:
		return slot, nil, nil, &LaneHandoffRejected{Code: LaneHandoffCodeSlotUnresolved,
			Reason: fmt.Sprintf("no held execution slot matches card %s with the presented session identity", end.CardID)}
	case len(released) > 1:
		return slot, nil, nil, &LaneHandoffRejected{Code: LaneHandoffCodeSessionAmbiguous,
			Reason: fmt.Sprintf("session identity resolves to %d released execution slots; the handoff history is ambiguous", len(released))}
	}
	previous := released[0]
	receiptJSON, err = store.ReadReceipt(end.CardID, end.CandidateSHA)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return slot, nil, nil, &LaneHandoffRejected{Code: LaneHandoffCodeReceiptConflict,
				Reason: fmt.Sprintf("slot %q is released but no receipt exists for %s/%s",
					previous.SlotID, end.CardID, end.CandidateSHA)}
		}
		return slot, nil, nil, &LaneHandoffRejected{Code: LaneHandoffCodeStateUnavailable,
			Reason: err.Error()}
	}
	var existing LaneHandoffReceipt
	if err := json.Unmarshal(receiptJSON, &existing); err != nil {
		return slot, nil, nil, &LaneHandoffRejected{Code: LaneHandoffCodeReceiptConflict,
			Reason: fmt.Sprintf("existing receipt for %s/%s is not readable", end.CardID, end.CandidateSHA)}
	}
	candidate := LaneHandoffReceipt{
		Schema: LaneHandoffReceiptSchema, JobID: end.JobID, CardID: end.CardID,
		Branch: end.Branch, CandidateSHA: end.CandidateSHA, SessionID: end.SessionID,
		SlotID: previous.SlotID, Followup: end.Followup,
	}
	if existing.Schema != LaneHandoffReceiptSchema ||
		!laneHandoffReceiptIdentityEqual(existing, candidate) ||
		previous.Slot.CandidateSHA != end.CandidateSHA ||
		previous.Slot.Receipt != ReceiptPath(end.CardID, end.CandidateSHA) ||
		previous.Slot.ReleasedAt == "" {
		return slot, nil, nil, &LaneHandoffRejected{Code: LaneHandoffCodeReceiptConflict,
			Reason: fmt.Sprintf("released slot %q does not match this handoff identity; refusing to re-release", previous.SlotID)}
	}
	return slot, receiptJSON, &LaneHandoffResult{ReceiptJSON: receiptJSON, SlotID: previous.SlotID, Idempotent: true}, nil
}

// laneHandoffReceiptConflict marks a receipt that exists for the same card
// and candidate but carries a different handoff identity. It is never
// overwritten; the handoff fails closed and the existing receipt is retained.
type laneHandoffReceiptConflict struct {
	reason string
}

func (e *laneHandoffReceiptConflict) Error() string { return e.reason }

// retainLaneHandoffReceipt writes the canonical receipt unless an identical
// one is already durable; an existing different receipt is a conflict and is
// never overwritten.
func retainLaneHandoffReceipt(store *LaneHandoffStore, end LaneHandoffEnd, receipt LaneHandoffReceipt) ([]byte, error) {
	canonical, err := canonicalLaneHandoffJSON(receipt)
	if err != nil {
		return nil, err
	}
	existing, err := store.ReadReceipt(end.CardID, end.CandidateSHA)
	if err == nil {
		var stored LaneHandoffReceipt
		if jsonErr := json.Unmarshal(existing, &stored); jsonErr != nil {
			return nil, &laneHandoffReceiptConflict{
				reason: fmt.Sprintf("existing receipt for %s/%s is not readable", end.CardID, end.CandidateSHA)}
		}
		if !laneHandoffReceiptIdentityEqual(stored, receipt) {
			return nil, &laneHandoffReceiptConflict{
				reason: fmt.Sprintf("an existing receipt for %s/%s carries a different handoff identity", end.CardID, end.CandidateSHA)}
		}
		return existing, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if _, err := store.WriteReceiptIfAbsent(end.CardID, end.CandidateSHA, canonical); err != nil {
		var conflict *laneHandoffReceiptConflict
		if errors.As(err, &conflict) {
			return nil, conflict
		}
		return nil, err
	}
	return canonical, nil
}

// verifyIdempotentRelease checks that a slot which was already released while
// this run held it was released for exactly this identity.
func verifyIdempotentRelease(store *LaneHandoffStore, updated LaneHandoffSlot, end LaneHandoffEnd) error {
	if updated.State != laneHandoffStateReleased ||
		updated.CandidateSHA != end.CandidateSHA ||
		updated.Receipt != ReceiptPath(end.CardID, end.CandidateSHA) ||
		updated.ReleasedAt == "" {
		return fmt.Errorf("slot %q was released for a different identity", updated.CardID)
	}
	return nil
}

func laneHandoffReceiptIdentityEqual(a, b LaneHandoffReceipt) bool {
	return a.JobID == b.JobID && a.CardID == b.CardID && a.Branch == b.Branch &&
		a.CandidateSHA == b.CandidateSHA && a.SessionID == b.SessionID &&
		a.SlotID == b.SlotID && a.Followup == b.Followup
}

// verifyLaneHandoffWorktree checks the real worktree against the END packet:
// a clean repository on the presented full branch whose exact HEAD and branch
// tip are the presented candidate SHA. A handoff run never mutates the
// worktree; every check is read-only.
func verifyLaneHandoffWorktree(ctx context.Context, repository string, end LaneHandoffEnd) error {
	inside, err := laneHandoffGit(ctx, repository, "rev-parse", "--is-inside-work-tree")
	if err != nil || inside != "true" {
		return &laneHandoffVerdict{code: LaneHandoffCodeRepositoryMissing,
			reason: fmt.Sprintf("%q is not a readable Git worktree", repository)}
	}
	branch, err := laneHandoffGit(ctx, repository, "symbolic-ref", "HEAD")
	if err != nil {
		return &laneHandoffVerdict{code: LaneHandoffCodeDetachedHead,
			reason: "the worktree HEAD does not point to a branch; a handoff requires the candidate branch"}
	}
	if branch != end.Branch {
		return &laneHandoffVerdict{code: LaneHandoffCodeBranchMismatch,
			reason: fmt.Sprintf("END branch %s does not match the worktree branch %s", end.Branch, branch)}
	}
	status, err := laneHandoffGit(ctx, repository, "status", "--porcelain")
	if err != nil {
		return &laneHandoffVerdict{code: LaneHandoffCodeRepositoryMissing,
			reason: fmt.Sprintf("worktree status cannot be read: %v", err)}
	}
	if strings.TrimSpace(status) != "" {
		return &laneHandoffVerdict{code: LaneHandoffCodeDirtyWorktree,
			reason: "the worktree carries uncommitted or untracked work; hand off only a clean candidate tree"}
	}
	head, err := laneHandoffGit(ctx, repository, "rev-parse", "HEAD")
	if err != nil {
		return &laneHandoffVerdict{code: LaneHandoffCodeRepositoryMissing,
			reason: fmt.Sprintf("worktree HEAD cannot be resolved: %v", err)}
	}
	tip, err := laneHandoffGit(ctx, repository, "rev-parse", "refs/heads/"+strings.TrimPrefix(end.Branch, "refs/heads/"))
	if err != nil {
		return &laneHandoffVerdict{code: LaneHandoffCodeCandidateMismatch,
			reason: fmt.Sprintf("branch tip %s cannot be resolved: %v", end.Branch, err)}
	}
	if head != end.CandidateSHA || tip != end.CandidateSHA {
		return &laneHandoffVerdict{code: LaneHandoffCodeCandidateMismatch,
			reason: fmt.Sprintf("END candidate SHA %s does not match worktree HEAD %s or branch tip %s",
				end.CandidateSHA, head, tip)}
	}
	return nil
}

// laneHandoffVerdict carries the fail-closed code of a worktree check.
type laneHandoffVerdict struct {
	code   string
	reason string
}

func (v *laneHandoffVerdict) Error() string { return v.reason }

func errCode(err error) string {
	var verdict *laneHandoffVerdict
	if errors.As(err, &verdict) {
		return verdict.code
	}
	return LaneHandoffCodeRepositoryMissing
}

// laneHandoffGit runs one read-only Git command against the worktree with a
// bounded, non-interactive environment.
func laneHandoffGit(ctx context.Context, repository string, args ...string) (string, error) {
	command := append([]string{"-C", repository}, args...)
	cmd := exec.CommandContext(ctx, "git", command...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_PAGER=cat")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if len(message) > 512 {
			message = message[:512]
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), message)
	}
	return strings.TrimSpace(stdout.String()), nil
}

// rejectLaneHandoff records the rejection (best effort) and returns the
// fail-closed verdict. The worktree and slot are untouched by construction:
// no run reaches a mutation before every check has passed.
func rejectLaneHandoff(opts LaneHandoffOptions, code, reason string, presented LaneHandoffPresented) error {
	rejection := &LaneHandoffRejected{Code: code, Reason: reason}
	if store, err := NewLaneHandoffStore(opts.StateDir); err == nil {
		record := LaneHandoffRejection{
			Code: code, Reason: reason, RejectedAt: time.Now().UTC(), Presented: presented}
		if err := store.WriteRejection(record); err == nil {
			rejection.Recorded = true
		}
	}
	return rejection
}

func rejectLaneHandoffRecorded(opts LaneHandoffOptions, rejection *LaneHandoffRejected, endData []byte) error {
	if rejection.Code == LaneHandoffCodeStateUnavailable || rejection.Code == LaneHandoffCodeStateFailure {
		return rejection
	}
	presented := PresentLaneHandoffEnd(endData)
	if store, err := NewLaneHandoffStore(opts.StateDir); err == nil {
		record := LaneHandoffRejection{
			Code: rejection.Code, Reason: rejection.Reason,
			RejectedAt: time.Now().UTC(), Presented: presented}
		if err := store.WriteRejection(record); err == nil {
			rejection.Recorded = true
		}
	}
	return rejection
}
