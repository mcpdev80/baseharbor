package machine

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/apierror"
)

func TestClassifyExpectedMachinePreconditions(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		code        ErrorCode
		remediation string
	}{
		{"os not exist", os.ErrNotExist, ErrorNotFound, ""},
		{"api not found", apierror.New(apierror.CodeNotFound, "missing", 0), ErrorNotFound, ""},
		{"api bad request", apierror.New(apierror.CodeBadRequest, "bad", 0), ErrorValidationFailed, ""},
		{"api conflict", apierror.New(apierror.CodeConflict, "conflict", 0), ErrorConflict, ""},
		{"unexpected remains internal", errors.New("unexpected"), ErrorInternal, ""},
		{"config missing classifies to source_missing", fmt.Errorf("%w: /root/config/config.yaml", apierror.ErrConfigMissing), ErrorSourceMissing, ""},
		{"config empty classifies to source_missing", fmt.Errorf("%w: /root/config/config.yaml", apierror.ErrConfigEmpty), ErrorSourceMissing, ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.err)
			if got == nil || got.Code != tc.code {
				t.Fatalf("Classify(%v) = %#v, want code %q", tc.err, got, tc.code)
			}
			if tc.remediation != "" && got.Remediation != tc.remediation {
				t.Fatalf("Classify(%v) remediation = %q, want %q", tc.err, got.Remediation, tc.remediation)
			}
			if !validRemediationClass(got.Remediation) {
				t.Fatalf("Classify(%v) remediation %q is outside the declared enum", tc.err, got.Remediation)
			}
		})
	}
}

func validRemediationClass(value string) bool {
	switch value {
	case "",
		string(RemediationRequiresDeveloperInput),
		string(RemediationRequiresOperatorAction),
		string(RemediationRequiresOperatorApproval),
		string(RemediationRequiresHostCapacity),
		string(RemediationRequiresRuntimeProviderWork),
		string(RemediationOperatorReview):
		return true
	}
	return false
}

// TestClassifyKeepsConfigMessage ensures the concrete config-error mapping does
// not throw away the human-readable line that LoadConfig already produced: the
// classified message must still contain the original config error text.
func TestClassifyKeepsConfigMessage(t *testing.T) {
	cause := fmt.Errorf("%w: /root/config/config.yaml", apierror.ErrConfigMissing)
	got := Classify(cause)
	if got == nil {
		t.Fatal("Classify(config missing) = nil")
	}
	if got.Code != ErrorSourceMissing {
		t.Fatalf("Classify(config missing) code = %q, want %q", got.Code, ErrorSourceMissing)
	}
	if !strings.Contains(got.Message, "config.yaml is missing") {
		t.Fatalf("Classify(config missing) message = %q, want it to keep the human-readable text", got.Message)
	}
}
