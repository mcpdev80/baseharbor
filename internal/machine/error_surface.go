package machine

// Central sentinel classification seam (0428-323 F4).
//
// Before this seam existed, cmd/baha/main.go classifyMachineCLIError
// hand-enumerated a few internal sentinels and every other internal error
// reached the generic internal_error fallthrough in Classify with an empty
// Next. The registry below gives each internal sentinel reachable from the
// CLI/JSON/MCP machine surface exactly one canonical code, remediation class
// and Next, declared once and asserted completely by
// TestEveryRegisteredSentinelClassifiesNonInternally.
//
// The seam is registration-based on purpose: internal/machine must not import
// the higher-level packages that own their sentinels (that would invert the
// dependency direction), so cmd/baha registers them at init time from the
// single CLI composition root. Classify consults the registry after the typed
// *Error, TrustError, apierror and config-sentinel arms and before the
// actionable/context switches, so every explicit mapping keeps precedence.

import (
	"errors"
	"fmt"
	"sync"
)

type sentinelRule struct {
	sentinel  error
	code      ErrorCode
	next      string
	retryable bool
}

var (
	sentinelRulesMu sync.Mutex
	sentinelRules   []sentinelRule
)

// RegisterSentinelClassification declares how one internal sentinel classifies
// on the machine error surface. It is called once per sentinel from the CLI
// composition root; re-registering the same sentinel replaces its rule so the
// last registration wins deterministically.
func RegisterSentinelClassification(sentinel error, code ErrorCode, next string, retryable bool) {
	if sentinel == nil {
		panic("machine: RegisterSentinelClassification requires a non-nil sentinel")
	}
	if next == "" {
		panic(fmt.Sprintf("machine: RegisterSentinelClassification(%v) requires a concrete Next", sentinel))
	}
	sentinelRulesMu.Lock()
	defer sentinelRulesMu.Unlock()
	for i, rule := range sentinelRules {
		if rule.sentinel == sentinel {
			sentinelRules[i] = sentinelRule{sentinel: sentinel, code: code, next: next, retryable: retryable}
			return
		}
	}
	sentinelRules = append(sentinelRules, sentinelRule{sentinel: sentinel, code: code, next: next, retryable: retryable})
}

// RegisteredSentinelClassifications reports the current registry keyed by
// sentinel identity. The CLI surface regression uses it to prove the
// machineSurfaceSentinels declaration and the registry stay in sync.
func RegisteredSentinelClassifications() map[error]ErrorCode {
	sentinelRulesMu.Lock()
	defer sentinelRulesMu.Unlock()
	result := make(map[error]ErrorCode, len(sentinelRules))
	for _, rule := range sentinelRules {
		result[rule.sentinel] = rule.code
	}
	return result
}

func classifyRegisteredSentinel(err error) (*Error, bool) {
	// Precedence: an explicit machine.Error anywhere in the chain is already a
	// classification; Classify handles that arm before this seam is reached.
	var typed *Error
	if errors.As(err, &typed) {
		return nil, false
	}
	sentinelRulesMu.Lock()
	rules := append([]sentinelRule(nil), sentinelRules...)
	sentinelRulesMu.Unlock()
	for _, rule := range rules {
		if errors.Is(err, rule.sentinel) {
			code := rule.code
			remediation := string(remediationClassForCode(code))
			if code == ErrorInternal {
				// A deliberate internal_error rule keeps the code classless,
				// matching the historical fallthrough shape.
				remediation = ""
			}
			return &Error{Code: code, Message: err.Error(), Next: rule.next, Retryable: rule.retryable, Remediation: remediation, Cause: err}, true
		}
	}
	return nil, false
}

// remediationClassForCode returns the declared remediation class documented in
// docs/reference/errors.md for the ErrorCode a sentinel registers with.
func remediationClassForCode(code ErrorCode) RemediationClass {
	switch code {
	case ErrorValidationFailed, ErrorRequiredSecretMissing, ErrorInvalidWorkload, ErrorUnsupported, ErrorPortConflict, ErrorWorkloadStartFailed, ErrorImagePullFailed:
		return RemediationRequiresDeveloperInput
	case ErrorAuthenticationFailed, ErrorRuntimeUnavailable, ErrorProviderUnavailable, ErrorHostResourceInsufficient, ErrorTimeout, ErrorVerificationFailed:
		return RemediationRequiresOperatorAction
	case ErrorApprovalRequired:
		return RemediationRequiresOperatorApproval
	case ErrorNotFound, ErrorSourceMissing, ErrorConflict, ErrorPolicyDenied, ErrorOwnershipAmbiguous, ErrorCapabilityMissing:
		return RemediationOperatorReview
	default:
		return RemediationOperatorReview
	}
}
