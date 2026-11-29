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
	// The machine.ResultError envelope is the public machine surface for
	// every sentinel (machinehttp writes it directly, the CLI JSON branch
	// renders it); classifyMachineCLIError additionally proves the CLI seam
	// keeps the identical code.
	for name, sentinel := range machineSurfaceSentinels() {
		for _, candidate := range []error{sentinel, wrapSentinelForTest(sentinel)} {
			envelope := machine.ResultError(candidate).Error
			classified := machine.Classify(classifyMachineCLIError(candidate))
			if envelope == nil {
				t.Fatalf("%s classified to nil", name)
			}
			if envelope.Code == machine.ErrorInternal || envelope.Code == "" {
				t.Fatalf("%s reaches the internal_error fallthrough: %#v", name, envelope)
			}
			if classified == nil || classified.Code != envelope.Code {
				t.Fatalf("%s CLI seam diverged from the machine surface: %#v vs %#v", name, classified, envelope)
			}
			if envelope.Next == "" {
				t.Fatalf("%s classified without an actionable Next: %#v", name, envelope)
			}
			// The declared class rides the machine surface envelope
			// (machine.ResultError); Classify itself intentionally leaves a
			// site-specific literal class untouched until it is rendered or
			// serialized as an envelope.
			if envelope.Remediation == "" {
				t.Fatalf("%s machine surface carries no declared remediation class: %#v", name, envelope)
			}
			if !declaredRemediationClass(envelope.Remediation) {
				t.Fatalf("%s remediation %q is outside the declared enum", name, envelope.Remediation)
			}
			if !declaredRemediationClass(classified.Remediation) {
				t.Fatalf("%s Classify remediation %q is outside the declared enum", name, classified.Remediation)
			}
			if envelope.Code == machine.ErrorAuthenticationFailed && !strings.Contains(envelope.Next, "baha login -e") {
				t.Fatalf("%s authentication denial lost the canonical command: %#v", name, envelope)
			}
		}
	}
}

func wrapSentinelForTest(sentinel error) error { return fmt.Errorf("operation context: %w", sentinel) }

func TestErrorSurfaceMachineSurfaceSentinelMapMatchesRegistry(t *testing.T) {
	// The declaration must be complete in both directions: every registered
	// sentinel is declared, and every declared sentinel is registered. A new
	// exported internal sentinel reaching the machine surface without a
	// registration fails here before it can fall through to internal_error.
	registered := machine.RegisteredSentinelClassifications()
	declared := machineSurfaceSentinels()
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
	if !strings.Contains(canonical, "baha login -e") {
		t.Fatalf("the canonical remediation must name the concrete command with its environment argument: %q", canonical)
	}
	for _, obsolete := range []string{
		"Authenticate and retry.",
		"Authenticate with the configured OIDC provider.",
		"Log in to the registered Core Target/environment.",
		"Run the Core's first-owner onboarding or baha login, then retry.",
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
			if !strings.Contains(typed.Next, "baha login -e") {
				t.Fatalf("%s lost the canonical command: %q", name, typed.Next)
			}
		})
	}
	for _, obsolete := range []string{
		"Authenticate and retry.",
		"Authenticate with the configured OIDC provider.",
		"Log in to the registered Core Target/environment.",
		"Run the Core's first-owner onboarding or baha login, then retry.",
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

func TestErrorSurfacePartialCompletionSitesCarryConcreteNext(t *testing.T) {
	// The akte-F7 table (nine literals plus the node-disconnect CauseCode):
	// each site is exercised through its reachable constructor seam.
	sites := map[string]func() error{
		"target_definition_change_partial": func() error { return targetDefinitionChangePartial(targetMutationResult{}, nil) },
		"runtime_explorer_owner":           func() error { return runtimeMutationOwnerError() },
		"node_disconnect_plan":             func() error { return nodeDisconnectPlanError(nodeDisconnectPlan{}, deployment.ErrRegistryConflict) },
	}
	for name, site := range sites {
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
			envelope := machine.ResultError(err)
			if !declaredRemediationClass(envelope.Error.Remediation) {
				t.Fatalf("%s remediation %q is outside the declared enum", name, envelope.Error.Remediation)
			}
		})
	}
	// The remaining literals are guard branches behind live runtime state;
	// their exact contract is pinned by the source-of-record literal scan.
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
	if envelope.Error.Code != machine.ErrorAuthenticationFailed || !strings.Contains(envelope.Error.Next, "baha login -e") {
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
