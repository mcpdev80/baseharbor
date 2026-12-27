package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/delivery"
)

func TestAppDoctorRejectsMutationInJSONMode(t *testing.T) {
	var out bytes.Buffer
	err := executeApplicationRepairLifecycle(context.Background(), application.DefaultStore(), []string{"--json", "--fix", "--yes"}, &out, &out)
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("JSON repair not refused: %v", err)
	}
}
func TestAppDoctorHelpRequiresConsent(t *testing.T) {
	cmd := appDoctorRepairCommand(application.DefaultStore())
	if !strings.Contains(cmd.Usage, "--fix --yes") {
		t.Fatalf("consent missing in app doctor usage: %s", cmd.Usage)
	}
}

func TestAppDoctorYesRequiresFix(t *testing.T) {
	var out bytes.Buffer
	err := executeApplicationRepairLifecycle(context.Background(), application.DefaultStore(), []string{"--yes"}, &out, &out)
	if err == nil || !strings.Contains(err.Error(), "requires --fix") {
		t.Fatalf("expected typed consent-only error: %v", err)
	}
}

// TestAppDoctorRepairCandidateConsentGate proves the repair consent gate binds
// the exact owned repository candidate before any repair mutation: absent
// confirmation is the typed usage challenge carrying the current candidate
// digest, a wrong digest is refused as stale, and the exact digest is accepted.
func TestAppDoctorRepairCandidateConsentGate(t *testing.T) {
	r := repoCandidateFixture(t)
	ctx := context.Background()
	submission, _ := candidateSubmissionForResolvedApp(ctx, r)
	want := delivery.CandidateConsentDigest(submission)
	if want == "" {
		t.Fatal("computed candidate digest is empty")
	}

	err := requireApplicationRepairCandidateConsent(ctx, r)
	if !errors.Is(err, errConsentRequiredForCandidateSubmission) {
		t.Fatalf("absent repair consent not refused as candidate challenge: %v", err)
	}
	if got := candidateConsentDigestFromError(err); got != want {
		t.Fatalf("challenge digest %q != exact candidate digest %q", got, want)
	}

	err = requireApplicationRepairCandidateConsent(withCandidateConsentDigest(ctx, strings.Repeat("0", 64)), r)
	if !errors.Is(err, errCandidateConsentDigestMismatch) {
		t.Fatalf("wrong repair digest not refused as stale: %v", err)
	}

	if err := requireApplicationRepairCandidateConsent(withCandidateConsentDigest(ctx, want), r); err != nil {
		t.Fatalf("exact candidate confirmation rejected: %v", err)
	}
}

// TestAppDoctorRepairConsentSkipsNonRepositorySubmission proves the gate leaves
// a submission without a repository source revision unaffected, exactly like
// the apply choke point, which only enforces repository-owned candidates.
func TestAppDoctorRepairConsentSkipsNonRepositorySubmission(t *testing.T) {
	if err := requireApplicationRepairCandidateConsent(context.Background(), resolvedApplication{}); err != nil {
		t.Fatalf("non-repository submission refused: %v", err)
	}
}
