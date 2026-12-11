package shared

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"
)

// Lane handoff END contract (0428-354). The END packet is the worker's
// end-of-session handoff declaration: it names the job and card, the full
// refs/heads branch, the exact candidate SHA and the session that produced the
// work, plus the follow-up data review and Hosted CI need. It is consumed by
// the hidden baha machine entry and never by the interactive product surface.
// Every field is required and strictly typed; a packet that cannot be fully
// validated is rejected fail-closed and never partially applied.
const (
	// LaneHandoffEndSchema is the only accepted END schema.
	LaneHandoffEndSchema = "baseharbor.lane-handoff-end/v1"
	// LaneHandoffReceiptSchema versions the durable handoff receipt.
	LaneHandoffReceiptSchema = "baseharbor.lane-handoff-receipt/v1"
	// LaneHandoffSlotSchema versions the coordinator-provisioned slot record.
	LaneHandoffSlotSchema = "baseharbor.lane-handoff-slot/v1"
	// LaneHandoffRejectionSchema versions the rejected-handoff record.
	LaneHandoffRejectionSchema = "baseharbor.lane-handoff-rejection/v1"
)

// maxLaneHandoffText bounds every free-text field so a packet cannot smuggle
// unbounded content into the durable records.
const maxLaneHandoffText = 8192

var (
	laneHandoffCardRE     = regexp.MustCompile(`^[0-9]{4}-[0-9]{3}$`)
	laneHandoffCommitRE   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	laneHandoffSessionRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:.-]{7,127}$`)
	laneHandoffBranchTail = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)
)

// LaneHandoffFollowup is the follow-up data a rejected or completed handoff
// must retain: the candidate PR when one exists, otherwise the explicit
// reason, plus the evidence and monitor references review and Hosted CI
// consume. It is preserved verbatim; the handoff never rewrites it.
type LaneHandoffFollowup struct {
	PullRequest int    `json:"pull_request,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Evidence    string `json:"evidence"`
	Monitor     string `json:"monitor"`
}

// LaneHandoffEnd is one validated END packet.
type LaneHandoffEnd struct {
	Schema       string              `json:"schema"`
	JobID        string              `json:"job_id"`
	CardID       string              `json:"card_id"`
	Branch       string              `json:"branch"`
	CandidateSHA string              `json:"candidate_sha"`
	SessionID    string              `json:"session_id"`
	Followup     LaneHandoffFollowup `json:"followup"`
}

// ParseLaneHandoffEnd strictly decodes and validates one END packet. Unknown
// fields, trailing data and any malformed or missing required value are
// rejected; the packet is either fully valid or not applied at all.
func ParseLaneHandoffEnd(data []byte) (LaneHandoffEnd, error) {
	var end LaneHandoffEnd
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&end); err != nil {
		if errors.Is(err, io.EOF) {
			return LaneHandoffEnd{}, errors.New("END data is missing")
		}
		return LaneHandoffEnd{}, fmt.Errorf("END data is not valid JSON: %w", sanitizeJSONError(err))
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return LaneHandoffEnd{}, errors.New("END data contains trailing content")
	}
	if err := end.Validate(); err != nil {
		return LaneHandoffEnd{}, err
	}
	return end, nil
}

// Validate enforces the complete END contract: exact schema, bounded
// whitespace-free job identity, the published card-id shape, a full
// refs/heads branch, an exact lowercase candidate SHA, one bounded session
// identity and complete follow-up data.
func (e LaneHandoffEnd) Validate() error {
	if e.Schema != LaneHandoffEndSchema {
		return fmt.Errorf("END schema must be %q, got %q", LaneHandoffEndSchema, e.Schema)
	}
	if err := validateLaneHandoffToken("job_id", e.JobID, 128); err != nil {
		return err
	}
	if !laneHandoffCardRE.MatchString(e.CardID) {
		return fmt.Errorf("END card_id %q must match the published card shape NNNN-NNN", e.CardID)
	}
	if err := validateLaneHandoffBranch(e.Branch); err != nil {
		return err
	}
	if !laneHandoffCommitRE.MatchString(e.CandidateSHA) {
		return fmt.Errorf("END candidate_sha %q must be the exact 40-character lowercase commit SHA", e.CandidateSHA)
	}
	if !laneHandoffSessionRE.MatchString(e.SessionID) {
		return fmt.Errorf("END session_id %q is missing or malformed: a session identity is required (8-128 characters, letters, digits, underscore, colon, dot or hyphen)", e.SessionID)
	}
	return e.Followup.validate()
}

func (f LaneHandoffFollowup) validate() error {
	if f.PullRequest < 0 {
		return fmt.Errorf("END followup.pull_request must be a positive PR number or be omitted")
	}
	if f.PullRequest == 0 && strings.TrimSpace(f.Reason) == "" {
		return errors.New("END followup requires pull_request or an explicit reason")
	}
	if err := validateLaneHandoffText("followup.evidence", f.Evidence); err != nil {
		return err
	}
	return validateLaneHandoffText("followup.monitor", f.Monitor)
}

func validateLaneHandoffToken(field, value string, max int) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("END %s is required", field)
	}
	if len(value) > max {
		return fmt.Errorf("END %s exceeds %d characters", field, max)
	}
	for _, r := range value {
		if unicode.IsSpace(r) || !unicode.IsPrint(r) {
			return fmt.Errorf("END %s must not contain whitespace or control characters", field)
		}
	}
	return nil
}

func validateLaneHandoffText(field, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("END %s is required", field)
	}
	if len(value) > maxLaneHandoffText {
		return fmt.Errorf("END %s exceeds %d bytes", field, maxLaneHandoffText)
	}
	return nil
}

// validateLaneHandoffBranch requires the full refs/heads form with a
// conservative ref tail. The actual worktree branch is still compared against
// the packet by the handoff run, so a syntactically valid but wrong branch
// fails closed there.
func validateLaneHandoffBranch(branch string) error {
	const prefix = "refs/heads/"
	if !strings.HasPrefix(branch, prefix) {
		return fmt.Errorf("END branch %q must be the full refs/heads/... branch", branch)
	}
	tail := strings.TrimPrefix(branch, prefix)
	if !laneHandoffBranchTail.MatchString(tail) || strings.Contains(tail, "..") ||
		strings.HasSuffix(tail, "/") || strings.HasSuffix(tail, ".") ||
		strings.HasSuffix(tail, ".lock") || strings.Contains(tail, "@{") {
		return fmt.Errorf("END branch %q is not a valid full branch ref", branch)
	}
	return nil
}

// sanitizeJSONError keeps decoder messages free of raw payload content; the
// packet may carry operator data that must not enter logs or records.
func sanitizeJSONError(err error) error {
	message := err.Error()
	if idx := strings.Index(message, "invalid character"); idx >= 0 {
		return errors.New(message[:idx] + "invalid character in JSON input")
	}
	return errors.New("invalid JSON input")
}

// LaneHandoffPresented is the best-effort view of an END packet that could
// not be fully validated. It retains whatever identity and follow-up data the
// packet presented so a rejected handoff stays identifiable and its follow-up
// data is never lost, even when other fields are missing or malformed.
type LaneHandoffPresented struct {
	JobID        string             `json:"job_id,omitempty"`
	CardID       string             `json:"card_id,omitempty"`
	Branch       string             `json:"branch,omitempty"`
	CandidateSHA string             `json:"candidate_sha,omitempty"`
	SessionID    string             `json:"session_id,omitempty"`
	Followup     *presentedFollowup `json:"followup,omitempty"`
}

type presentedFollowup struct {
	PullRequest json.RawMessage `json:"pull_request,omitempty"`
	Reason      string          `json:"reason,omitempty"`
	Evidence    string          `json:"evidence,omitempty"`
	Monitor     string          `json:"monitor,omitempty"`
}

// PresentLaneHandoffEnd extracts the presented identity and follow-up fields
// from raw END data without requiring a valid packet. Fields that are absent
// or of the wrong JSON type stay empty; nothing in the raw packet is echoed
// beyond the bounded known fields.
func PresentLaneHandoffEnd(data []byte) LaneHandoffPresented {
	var presented LaneHandoffPresented
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return presented
	}
	presented.JobID = presentedString(raw, "job_id")
	presented.CardID = presentedString(raw, "card_id")
	presented.Branch = presentedString(raw, "branch")
	presented.CandidateSHA = presentedString(raw, "candidate_sha")
	presented.SessionID = presentedString(raw, "session_id")
	var followupRaw map[string]json.RawMessage
	if err := json.Unmarshal(raw["followup"], &followupRaw); err == nil {
		followup := &presentedFollowup{
			PullRequest: followupRaw["pull_request"],
			Reason:      presentedString(followupRaw, "reason"),
			Evidence:    presentedString(followupRaw, "evidence"),
			Monitor:     presentedString(followupRaw, "monitor"),
		}
		presented.Followup = followup
	}
	return presented
}

func presentedString(raw map[string]json.RawMessage, key string) string {
	value, ok := raw[key]
	if !ok {
		return ""
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		return ""
	}
	if len(text) > maxLaneHandoffText {
		return ""
	}
	return text
}
