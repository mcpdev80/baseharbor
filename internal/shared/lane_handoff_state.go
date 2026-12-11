package shared

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Lane handoff state store. The lane state directory is owned by the
// coordinator, outside every handed-off worktree: writing receipts or slot
// records inside the checked worktree would dirty the very work the handoff
// verifies. Three subdirectories keep the record kinds separate:
//
//	slots/     coordinator-provisioned execution slots (held or released)
//	receipts/  one durable receipt per handed-off card+candidate identity
//	rejected/  one record per fail-closed rejected handoff attempt
//
// Every write is a same-directory temp file plus atomic rename, so a
// reader never observes a partial record and an interrupted write leaves the
// previous state intact for retry.
const (
	laneHandoffSlotsDir    = "slots"
	laneHandoffReceiptsDir = "receipts"
	laneHandoffRejectedDir = "rejected"

	laneHandoffStateHeld     = "held"
	laneHandoffStateReleased = "released"
)

var (
	laneHandoffSlotIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	laneHandoffRFC3339  = time.RFC3339Nano
)

// LaneHandoffSlot is one coordinator-provisioned execution slot. The handoff
// resolves the slot by card and session identity, never by a name chosen at
// handoff time, and moves it from held to released exactly once.
type LaneHandoffSlot struct {
	Schema       string `json:"schema"`
	CardID       string `json:"card_id"`
	SessionID    string `json:"session_id"`
	State        string `json:"state"`
	CandidateSHA string `json:"candidate_sha,omitempty"`
	ReleasedAt   string `json:"released_at,omitempty"`
	Receipt      string `json:"receipt,omitempty"`
}

// LaneHandoffSlotRecord pairs a slot record with its coordinator-assigned
// slot id (the slots/ file stem).
type LaneHandoffSlotRecord struct {
	SlotID string
	Slot   LaneHandoffSlot
}

// LaneHandoffRejection identifies one rejected handoff attempt. It carries
// the rejection code and reason plus the presented identity and follow-up
// data, so a rejected handoff stays traceable without losing its follow-up.
type LaneHandoffRejection struct {
	Schema     string               `json:"schema"`
	Code       string               `json:"code"`
	Reason     string               `json:"reason"`
	RejectedAt time.Time            `json:"rejected_at"`
	Presented  LaneHandoffPresented `json:"presented"`
}

// LaneHandoffStore reads and writes the lane state directory.
type LaneHandoffStore struct {
	root string
}

// NewLaneHandoffStore opens the lane state directory and ensures the three
// record subdirectories exist. A missing or foreign (non-directory) state
// root is refused; the store never creates state inside a handed-off
// worktree because the caller passes the coordinator-owned directory.
func NewLaneHandoffStore(root string) (*LaneHandoffStore, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("lane state directory is required")
	}
	resolved, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("lane state directory %q is not usable: %w", root, err)
	}
	info, err := os.Lstat(resolved)
	if err == nil && !info.IsDir() {
		return nil, fmt.Errorf("lane state path %q is not a directory", resolved)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("lane state directory %q is not usable: %w", resolved, err)
	}
	store := &LaneHandoffStore{root: resolved}
	for _, name := range []string{laneHandoffSlotsDir, laneHandoffReceiptsDir, laneHandoffRejectedDir} {
		dir := filepath.Join(resolved, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create lane state directory %q: %w", dir, err)
		}
	}
	return store, nil
}

// Root returns the resolved lane state directory.
func (s *LaneHandoffStore) Root() string { return s.root }

// Slots returns every readable slot record, sorted by slot id. A malformed or
// schema-invalid slot file fails closed: the handoff cannot resolve identity
// against unreadable slot state.
func (s *LaneHandoffStore) Slots() ([]LaneHandoffSlotRecord, error) {
	dir := filepath.Join(s.root, laneHandoffSlotsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read lane slots directory: %w", err)
	}
	var records []LaneHandoffSlotRecord
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		slotID := strings.TrimSuffix(name, ".json")
		if !laneHandoffSlotIDRE.MatchString(slotID) {
			return nil, fmt.Errorf("lane slot file %q has an invalid slot id", name)
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read lane slot %q: %w", name, err)
		}
		slot, err := ParseLaneHandoffSlot(raw)
		if err != nil {
			return nil, fmt.Errorf("lane slot %q: %w", name, err)
		}
		records = append(records, LaneHandoffSlotRecord{SlotID: slotID, Slot: slot})
	}
	sort.Slice(records, func(i, j int) bool { return records[i].SlotID < records[j].SlotID })
	return records, nil
}

// ParseLaneHandoffSlot strictly validates one slot record. A released slot
// must carry its release evidence (candidate SHA, release time and receipt
// path); a held slot must not claim any.
func ParseLaneHandoffSlot(raw []byte) (LaneHandoffSlot, error) {
	var slot LaneHandoffSlot
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&slot); err != nil {
		return LaneHandoffSlot{}, fmt.Errorf("slot record is not valid: %v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return LaneHandoffSlot{}, errors.New("slot record contains trailing content")
	}
	if slot.Schema != LaneHandoffSlotSchema {
		return LaneHandoffSlot{}, fmt.Errorf("slot schema must be %q", LaneHandoffSlotSchema)
	}
	if !laneHandoffCardRE.MatchString(slot.CardID) {
		return LaneHandoffSlot{}, fmt.Errorf("slot card_id %q is malformed", slot.CardID)
	}
	if !laneHandoffSessionRE.MatchString(slot.SessionID) {
		return LaneHandoffSlot{}, fmt.Errorf("slot session_id is missing or malformed")
	}
	switch slot.State {
	case laneHandoffStateHeld:
		if slot.CandidateSHA != "" || slot.ReleasedAt != "" || slot.Receipt != "" {
			return LaneHandoffSlot{}, errors.New("held slot must not carry release evidence")
		}
	case laneHandoffStateReleased:
		if !laneHandoffCommitRE.MatchString(slot.CandidateSHA) ||
			slot.ReleasedAt == "" || slot.Receipt == "" {
			return LaneHandoffSlot{}, errors.New("released slot requires candidate SHA, release time and receipt path")
		}
		if _, err := time.Parse(laneHandoffRFC3339, slot.ReleasedAt); err != nil {
			return LaneHandoffSlot{}, errors.New("released slot carries an invalid release time")
		}
	default:
		return LaneHandoffSlot{}, fmt.Errorf("slot state %q must be held or released", slot.State)
	}
	return slot, nil
}

// ReceiptPath is the deterministic state-relative path of the receipt for one
// card+candidate identity. Deterministic naming is what makes a repeated
// handoff idempotent: the same identity always resolves the same receipt.
func ReceiptPath(cardID, candidateSHA string) string {
	return laneHandoffReceiptsDir + "/" + cardID + "--" + candidateSHA + ".json"
}

// ReadReceipt returns the raw canonical receipt bytes for the identity, or
// os.ErrNotExist when no receipt exists yet.
func (s *LaneHandoffStore) ReadReceipt(cardID, candidateSHA string) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(s.root, ReceiptPath(cardID, candidateSHA)))
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// WriteReceiptIfAbsent atomically writes the canonical receipt when none
// exists for the identity. An existing identical receipt is retained
// byte-for-byte (created=false); a conflicting receipt is never overwritten
// and is reported as an error so the caller fails closed.
func (s *LaneHandoffStore) WriteReceiptIfAbsent(cardID, candidateSHA string, raw []byte) (created bool, err error) {
	path := filepath.Join(s.root, ReceiptPath(cardID, candidateSHA))
	existing, err := os.ReadFile(path)
	if err == nil {
		if !bytesEqual(existing, raw) {
			return false, &laneHandoffReceiptConflict{
				reason: fmt.Sprintf("an existing handoff receipt for %s/%s differs; refusing to overwrite", cardID, candidateSHA)}
		}
		return false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("read existing receipt: %w", err)
	}
	if err := writeLaneHandoffAtomic(path, raw); err != nil {
		return false, err
	}
	return true, nil
}

// ReleaseSlot moves the named slot from held to released exactly once,
// recording the candidate SHA, release time and receipt path. The compare is
// a read of the current slot state followed by an atomic replacement; a slot
// that is no longer held is reported with released=false and its current
// record, never transitioned a second time.
func (s *LaneHandoffStore) ReleaseSlot(slotID string, candidateSHA string, receiptRelPath string, now time.Time) (updated LaneHandoffSlot, released bool, err error) {
	path := filepath.Join(s.root, laneHandoffSlotsDir, slotID+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return LaneHandoffSlot{}, false, fmt.Errorf("read lane slot %q: %w", slotID, err)
	}
	slot, err := ParseLaneHandoffSlot(raw)
	if err != nil {
		return LaneHandoffSlot{}, false, fmt.Errorf("lane slot %q: %w", slotID, err)
	}
	if slot.State == laneHandoffStateReleased {
		return slot, false, nil
	}
	if slot.State != laneHandoffStateHeld {
		return slot, false, fmt.Errorf("lane slot %q is in unexpected state %q", slotID, slot.State)
	}
	updated = LaneHandoffSlot{
		Schema:       LaneHandoffSlotSchema,
		CardID:       slot.CardID,
		SessionID:    slot.SessionID,
		State:        laneHandoffStateReleased,
		CandidateSHA: candidateSHA,
		ReleasedAt:   now.Format(laneHandoffRFC3339),
		Receipt:      receiptRelPath,
	}
	raw, err = canonicalLaneHandoffJSON(updated)
	if err != nil {
		return LaneHandoffSlot{}, false, err
	}
	if err := writeLaneHandoffAtomic(path, raw); err != nil {
		return LaneHandoffSlot{}, false, err
	}
	return updated, true, nil
}

// WriteRejection atomically records one rejected handoff attempt. The record
// name is unique per attempt (code plus nanosecond time) so repeated
// rejections never overwrite each other and every attempt stays traceable.
func (s *LaneHandoffStore) WriteRejection(rejection LaneHandoffRejection) error {
	rejection.Schema = LaneHandoffRejectionSchema
	raw, err := canonicalLaneHandoffJSON(rejection)
	if err != nil {
		return err
	}
	base := presentedRejectionBase(rejection.Presented)
	name := fmt.Sprintf("%s--%s--%s--%d.json", base.card, base.sha, rejection.Code, rejection.RejectedAt.UnixNano())
	return writeLaneHandoffAtomic(filepath.Join(s.root, laneHandoffRejectedDir, name), raw)
}

type rejectionBase struct {
	card string
	sha  string
}

// presentedRejectionBase derives a path-safe record prefix from the presented
// identity. Absent or malformed values collapse to a fixed placeholder so the
// record name can never carry path content from the rejected packet.
func presentedRejectionBase(presented LaneHandoffPresented) rejectionBase {
	card := presented.CardID
	if !laneHandoffCardRE.MatchString(card) {
		card = "unknown-card"
	}
	sha := presented.CandidateSHA
	if !laneHandoffCommitRE.MatchString(sha) {
		sha = "unknown-sha"
	}
	return rejectionBase{card: card, sha: sha}
}

// writeLaneHandoffAtomic writes raw to path via a same-directory temp file
// with owner-only permissions and an atomic rename.
func writeLaneHandoffAtomic(path string, raw []byte) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".lane-handoff-*")
	if err != nil {
		return fmt.Errorf("create temporary lane state file in %q: %w", dir, err)
	}
	tempName := temp.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tempName)
		}
	}()
	if _, err := temp.Write(raw); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write temporary lane state file: %w", err)
	}
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return fmt.Errorf("set lane state file permissions: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close temporary lane state file: %w", err)
	}
	if err := os.Rename(tempName, path); err != nil {
		_ = os.Remove(tempName)
		return fmt.Errorf("commit lane state file %q: %w", path, err)
	}
	return nil
}

// canonicalLaneHandoffJSON renders a record as canonical JSON: sorted object
// keys at every level, compact separators and one trailing newline. Canonical
// form makes receipts and slot records byte-comparable for idempotency.
func canonicalLaneHandoffJSON(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode lane handoff record: %w", err)
	}
	var generic any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&generic); err != nil {
		return nil, fmt.Errorf("decode lane handoff record: %w", err)
	}
	canonical, err := json.Marshal(generic)
	if err != nil {
		return nil, fmt.Errorf("re-encode lane handoff record: %w", err)
	}
	return append(canonical, '\n'), nil
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
