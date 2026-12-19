package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/apierror"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
)

// Error-surface regressions for card 0428-323 (hunt H-V45 F2/F4/F7/F8):
// one canonical remediation vocabulary per authentication denial, a concrete
// Next on every partial-completion and ownership-conflict error, a central
// sentinel classification seam, and a remediation class restricted to the
// enum declared in docs/reference/errors.md.

func TestErrorSurfaceClassifiesEveryMachineSurfaceSentinel(t *testing.T) {
	// F4 completeness floor, part 1: every declared machine-surface sentinel
	// classifies through the real CLI boundary chain to a concrete,
	// non-internal code with an actionable Next and a declared remediation
	// class — for the bare sentinel and for the exact production
	// construction form of every reachability site.
	sites := machineSurfaceSentinelSites()
	assertMachineSurfaceSentinelSiteTable(t)
	for name, site := range sites {
		site := site
		t.Run(name, func(t *testing.T) {
			classified := machine.Classify(classifyMachineCLIError(site()))
			if classified == nil {
				t.Fatalf("%s classified to nil", name)
			}
			if classified.Code == machine.ErrorInternal || classified.Code == "" {
				t.Fatalf("%s reaches the internal_error fallthrough: %#v", name, classified)
			}
			if classified.Next == "" {
				t.Fatalf("%s classified without an actionable Next: %#v", name, classified)
			}
			if !declaredRemediationClass(classified.Remediation) {
				t.Fatalf("%s remediation %q is outside the declared enum", name, classified.Remediation)
			}
			if classified.Code == machine.ErrorAuthenticationFailed && !strings.Contains(classified.Next, "baha access login -e") {
				t.Fatalf("%s authentication denial lost the canonical command: %#v", name, classified)
			}
		})
	}
	assertMachineSurfaceSentinelClassifications(t)
}

func TestErrorSurfaceRegistryDefaultRemainsNonRetryablePolicyDenial(t *testing.T) {
	// Exercise the exact production construction: the public-default rejection
	// wraps both ErrSourceUnavailable and the more specific policy sentinel.
	classified := machine.Classify(classifyMachineCLIError(
		machineSurfaceSentinelSites()["orgconfig.ErrOrgSourceRegistryDefault"](),
	))
	if classified.Code != machine.ErrorPolicyDenied || classified.Retryable {
		t.Fatalf("public organization registry default classified as %#v; want non-retryable policy_denied", classified)
	}
}

// assertMachineSurfaceSentinelClassifications proves the registry table for
// every declared sentinel in both construction shapes (bare and
// production-wrapped), plus the JSON-envelope identity through
// machine.ResultError.
func assertMachineSurfaceSentinelSiteTable(t *testing.T) {
	// The site table and the registry declaration must cover exactly the
	// same sentinels, by name and by identity.
	sites := machineSurfaceSentinelSites()
	declared := machineSurfaceSentinels()
	if len(sites) != len(declared) {
		t.Fatalf("reachability sites %d diverge from declared sentinels %d", len(sites), len(declared))
	}
	for name := range declared {
		if _, ok := sites[name]; !ok {
			t.Fatalf("declared machine-surface sentinel %s has no reachability site", name)
		}
	}
	for name, site := range sites {
		sentinel, ok := declared[name]
		if !ok {
			t.Fatalf("reachability site %s is not a declared machine-surface sentinel", name)
		}
		reached := site()
		var typed *machine.Error
		if errors.As(reached, &typed) && typed.Code == machine.ErrorAuthenticationFailed {
			// Authentication denials are centralized F2 rejections: the
			// production site constructs the canonical machine error for the
			// sentinel condition instead of leaking the raw sentinel.
			continue
		}
		if !errors.Is(reached, sentinel) {
			t.Fatalf("reachability site %s does not carry its declared sentinel: %v", name, reached)
		}
	}
}

func assertMachineSurfaceSentinelClassifications(t *testing.T) {
	for name, sentinel := range machineSurfaceSentinels() {
		for _, candidate := range []error{sentinel, fmt.Errorf("operation context: %w", sentinel)} {
			classified := machine.Classify(classifyMachineCLIError(candidate))
			if classified == nil {
				t.Fatalf("%s classified to nil", name)
			}
			if classified.Code == machine.ErrorInternal || classified.Code == "" {
				t.Fatalf("%s reaches the internal_error fallthrough: %#v", name, classified)
			}
			if classified.Next == "" {
				t.Fatalf("%s classified without an actionable Next: %#v", name, classified)
			}
			if classified.Remediation == "" {
				t.Fatalf("%s carries no declared remediation class: %#v", name, classified)
			}
			if !declaredRemediationClass(classified.Remediation) {
				t.Fatalf("%s remediation %q is outside the declared enum", name, classified.Remediation)
			}
			if classified.Code == machine.ErrorAuthenticationFailed && !strings.Contains(classified.Next, "baha access login -e") {
				t.Fatalf("%s authentication denial lost the canonical command: %#v", name, classified)
			}
			// The CLI JSON branch and machinehttp render the error through
			// machine.ResultError; the envelope must stay identical to the
			// boundary classification.
			envelope := machine.ResultError(classified).Error
			if envelope == nil || envelope.Code != classified.Code || envelope.Next != classified.Next || envelope.Remediation != classified.Remediation {
				t.Fatalf("%s JSON envelope diverged from the boundary classification: %#v vs %#v", name, envelope, classified)
			}
		}
	}
}

func TestErrorSurfaceMachineSurfaceSentinelMapMatchesRegistry(t *testing.T) {
	// The declaration must be complete in both directions: every registered
	// sentinel is declared, every declared sentinel is registered, and every
	// declared sentinel has a reachability site. A new exported internal
	// sentinel reaching the machine surface without a registration fails
	// here before it can fall through to internal_error.
	registered := machine.RegisteredSentinelClassifications()
	declared := machineSurfaceSentinels()
	assertMachineSurfaceSentinelSiteTable(t)
	for name, sentinel := range declared {
		if _, ok := registered[sentinel]; !ok {
			t.Fatalf("declared machine-surface sentinel %s has no registry classification", name)
		}
	}
	for sentinel := range registered {
		found := false
		for _, declaredSentinel := range declared {
			if declaredSentinel == sentinel {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("registry carries an undeclared machine-surface sentinel: %v", sentinel)
		}
	}
}

func TestErrorSurfaceAuthenticationSitesShareOneCanonicalVocabulary(t *testing.T) {
	assertCanonicalAuthenticationVocabulary(t)
	canonical := machine.CanonicalAuthenticationNext()
	if !strings.Contains(canonical, "baha access login -e") {
		t.Fatalf("the canonical remediation must name the concrete command with its environment argument: %q", canonical)
	}
	for _, obsolete := range []string{
		"Authenticate and retry.",
		"Authenticate with the configured OIDC provider.",
		"Log in to the registered Core Target/environment.",
		"Run the Core's first-owner onboarding or baha access login, then retry.",
		"Authenticate the operator for the selected Target and environment, then retry the same operation.",
	} {
		if strings.Contains(canonical, obsolete) {
			t.Fatalf("the canonical vocabulary still embeds the obsolete variant %q", obsolete)
		}
	}
	// Every authentication_failed site reachable from the machine surface
	// carries the canonical vocabulary (possibly with an extra precondition
	// clause), never a divergent phrasing of the same class.
	for name, site := range machineSurfaceAuthenticationSites() {
		site := site
		t.Run(name, func(t *testing.T) {
			siteErr := site()
			var typed *machine.Error
			if !errors.As(siteErr, &typed) {
				t.Fatalf("%s is not a typed machine error: %v", name, siteErr)
			}
			if typed.Code != machine.ErrorAuthenticationFailed {
				t.Fatalf("%s code = %q, want authentication_failed", name, typed.Code)
			}
			if !strings.Contains(typed.Next, "baha access login -e") {
				t.Fatalf("%s lost the canonical command: %q", name, typed.Next)
			}
		})
	}
	for _, obsolete := range []string{
		"Authenticate and retry.",
		"Authenticate with the configured OIDC provider.",
		"Log in to the registered Core Target/environment.",
		"Run the Core's first-owner onboarding or baha access login, then retry.",
		"Authenticate the operator for the selected Target and environment, then retry the same operation.",
	} {
		for name, site := range machineSurfaceAuthenticationSites() {
			siteErr := site()
			var typed *machine.Error
			if errors.As(siteErr, &typed) && strings.Contains(typed.Next, obsolete) {
				t.Fatalf("%s still uses the obsolete variant %q", name, obsolete)
			}
		}
	}
	// Pure denial sites are byte-identical to the canonical string.
	pure := machine.NewAuthenticationDenied("x")
	if pure.Next != machine.CanonicalAuthenticationNext() {
		t.Fatalf("pure denials must carry the canonical vocabulary verbatim: %q", pure.Next)
	}
}

func TestErrorSurfaceCanonicalizesMCPAuthenticationAtBoundary(t *testing.T) {
	denial := &machine.Error{
		Code:      machine.ErrorAuthenticationFailed,
		CauseCode: "operator_authentication_required",
		Message:   "MCP operator authentication is required.",
		Next:      "Configure operator OIDC if required, run 'baha access login' for the selected Target/environment, then retry.",
	}
	classified, ok := classifyMachineCLIError(denial).(*machine.Error)
	if !ok || classified.Next != machine.CanonicalAuthenticationNext() {
		t.Fatalf("MCP boundary did not canonicalize authentication guidance: %#v", classified)
	}
	providerDenial := &machine.Error{
		Code:      machine.ErrorAuthenticationFailed,
		CauseCode: "authentication_failed",
		Message:   "Provider credentials were rejected.",
		Next:      "Verify the configured provider credentials and retry.",
	}
	providerClassified, ok := classifyMachineCLIError(providerDenial).(*machine.Error)
	if !ok || providerClassified.Next != providerDenial.Next {
		t.Fatalf("provider authentication guidance was rewritten as operator login: %#v", providerClassified)
	}
}

func TestErrorSurfacePartialCompletionSitesCarryConcreteNext(t *testing.T) {
	// The akte-F7 table (nine literals plus the node-disconnect CauseCode):
	// each reachable constructor seam is asserted directly, and EVERY
	// machine.Error literal of the canonicalized surface — including the
	// guard-branch literals that sit behind live runtime state — is scanned
	// at its source of record by assertNoNextLessMachineErrorLiterals, so a
	// regression that drops a Next anywhere in cmd/baha fails, not just in
	// the three directly callable seams.
	direct := map[string]func() error{
		"target_definition_change_partial":         func() error { return targetDefinitionChangePartial(targetMutationResult{}, nil) },
		"runtime_explorer_owner":                   func() error { return runtimeMutationOwnerError() },
		"node_disconnect_plan":                     func() error { return nodeDisconnectPlanError(nodeDisconnectPlan{}, deployment.ErrRegistryConflict) },
		"provider_consumer_authority_unverifiable": providerExternalRemovalConsumerAuthorityError,
	}
	for name, site := range direct {
		site := site
		t.Run(name, func(t *testing.T) {
			err := site()
			var typed *machine.Error
			if !errors.As(err, &typed) {
				t.Fatalf("%s is not a typed machine error: %v", name, err)
			}
			if typed.Next == "" {
				t.Fatalf("%s carries no concrete Next: %#v", name, typed)
			}
		})
	}
	assertNoNextLessMachineErrorLiterals(t)
}

func TestErrorSurfaceRemediationVocabularyIsRestrictedToTheEnum(t *testing.T) {
	for _, historical := range []string{
		"manual/admin action required", "manual action required", "operator_review",
		"authenticate the BaseHarbor operator",
		"retire the duplicate application_id registrations on the Target",
		"initialize the application workspace source model",
		"map the existing local repository/worktree for the declared source identity",
		"requires developer input", "requires operator approval",
		"requires operator action", "requires host capacity",
		"runtime provider implementation required",
	} {
		classified := machine.Classify(&machine.Error{Code: machine.ErrorConflict, Remediation: historical})
		if !declaredRemediationClass(classified.Remediation) {
			t.Fatalf("historical remediation %q escaped the enum: %q", historical, classified.Remediation)
		}
	}
	for _, enum := range []string{
		string(machine.RemediationRequiresDeveloperInput),
		string(machine.RemediationRequiresOperatorAction),
		string(machine.RemediationRequiresOperatorApproval),
		string(machine.RemediationRequiresHostCapacity),
		string(machine.RemediationRequiresRuntimeProviderWork),
		string(machine.RemediationOperatorReview),
	} {
		classified := machine.Classify(&machine.Error{Code: machine.ErrorConflict, Remediation: enum})
		if classified.Remediation != enum {
			t.Fatalf("declared class %q must round-trip, got %q", enum, classified.Remediation)
		}
	}
}

func TestErrorSurfaceMachineJSONEnvelopeUnchanged(t *testing.T) {
	// The registry seam and enum normalization must not change the JSON
	// envelope contract that machine consumers already parse.
	data, err := json.Marshal(machine.ResultError(operatorauth.ErrAuthenticationRequired))
	if err != nil {
		t.Fatal(err)
	}
	var envelope machine.ErrorResult
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.ContractVersion != machine.ContractVersion || envelope.Error == nil {
		t.Fatalf("error envelope shape changed: %s", data)
	}
	if envelope.Error.Code != machine.ErrorAuthenticationFailed || !strings.Contains(envelope.Error.Next, "baha access login -e") {
		t.Fatalf("machine JSON surface lost the canonical authentication remediation: %s", data)
	}
	var out, errOut bytes.Buffer
	if err := runWithIO(t.Context(), []string{"app", "status", "error-surface-unregistered-app", "-o", "json"}, &out, &errOut); err == nil {
		t.Fatal("status for an unregistered application must fail")
	}
	if body := out.String() + errOut.String(); strings.Contains(body, `"remediation_class":""`) {
		t.Fatal("machine envelope serialized an empty remediation class")
	}
}

func TestErrorSurfaceUnauthorizedAPIErrorKeepsCanonicalNext(t *testing.T) {
	classified := machine.Classify(classifyMachineCLIError(apierror.New(apierror.CodeUnauthorized, "challenge required", 401)))
	if classified.Code != machine.ErrorAuthenticationFailed {
		t.Fatalf("code = %q", classified.Code)
	}
	if classified.Next != machine.CanonicalAuthenticationNext() {
		t.Fatalf("the HTTP-unauthorized mapping diverged from the canonical vocabulary: %q", classified.Next)
	}
}

func declaredRemediationClass(value string) bool {
	switch value {
	case string(machine.RemediationRequiresDeveloperInput),
		string(machine.RemediationRequiresOperatorAction),
		string(machine.RemediationRequiresOperatorApproval),
		string(machine.RemediationRequiresHostCapacity),
		string(machine.RemediationRequiresRuntimeProviderWork),
		string(machine.RemediationOperatorReview):
		return true
	}
	return false
}

var _ = io.Discard
