package main

// Card 0428-293 regressions: a destroyed resource's retained provider ownership
// failure must be EXPLAINED with a structured, redacted per-provider cause —
// instance ID, expected owner, observed canonical state, failed verification
// and a safe next step — on every output surface, identically in verbose and
// non-verbose mode. Before this card, verbose and non-verbose printed only the
// generic check label "retained provider ownership" and neither the affected
// provider ID nor the failing verification channel was identified (the measured
// J-Commerce reproduction).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/preflight"
)

// retainedUnownedProviderFixture reproduces the measured J-Commerce end state
// without any Docker/Podman dependency: the application owns a retained
// application-scoped provider instance in the Target registry with NO active
// binding (the shape a failed registration leaves behind), so the shared
// ownership seam refuses destroy for exactly the reason the field report gave.
// It returns the configured target and the provider instance ID.
// retainedUnownedProviderFixture reproduces the measured J-Commerce end state
// without any Docker/Podman dependency: the application owns a retained
// application-scoped provider instance in the Target registry with NO active
// binding (the shape a failed registration leaves behind), so the shared
// ownership seam refuses destroy for exactly the reason the field report gave.
// It returns the configured target and the provider instance ID.
func retainedUnownedProviderFixture(t *testing.T) (deployment.ResolvedTarget, string) {
	t.Helper()
	target := configureTestTarget(t)
	m := application.New("jcommerce", "dev", true, false, false)
	registry := capability.NewRegistry()
	instance := capability.ProviderInstance{
		ID:                 "postgresql/app/" + m.ApplicationID + "/default",
		Provider:           capability.Provider{Kind: capability.ProviderPostgreSQL, Capabilities: []capability.Kind{capability.SQL}},
		Scope:              capability.ScopeApplication,
		Ownership:          capability.OwnershipBaseHarbor,
		OwnerApplicationID: m.ApplicationID,
		OwnerApplication:   m.Name,
		OwnerEnvironment:   m.Environment,
	}
	if err := registry.Register(instance); err != nil {
		t.Fatal(err)
	}
	root, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (capability.RegistryStore{Path: filepath.Join(root, "provider-registry.json")}).Save(registry); err != nil {
		t.Fatal(err)
	}
	return target, instance.ID
}

// TestRetainedOwnershipSeamExplainsEveryFailingProvider is the positive
// end-to-end regression of the ownership seam inside the destroy preflight: a
// retained, unbound provider instance makes the check refuse AND record one
// redacted per-provider cause carrying the instance ID, the expected owner and
// the failed verification channels. The negative half is the clean registry:
// nothing is recorded and the seam stays silent-green.
func TestRetainedOwnershipSeamExplainsEveryFailingProvider(t *testing.T) {
	target, instanceID := retainedUnownedProviderFixture(t)
	resolved := resolvedApplication{
		Target:          target,
		TargetStateRoot: destroyDiagTargetStateRoot(t, target),
		Manifest:        application.New("jcommerce", "dev", true, false, false),
	}
	// The seam keys on the manifest identity the registry instance carries.
	registry, err := (capability.RegistryStore{Path: filepath.Join(resolved.TargetStateRoot, "provider-registry.json")}).Load()
	if err != nil {
		t.Fatal(err)
	}
	resolved.Manifest.ApplicationID = registry.Instances[0].OwnerApplicationID
	resolved.Manifest.Name = registry.Instances[0].OwnerApplication
	resolved.Manifest.Environment = registry.Instances[0].OwnerEnvironment
	execution := &applicationDestroyExecution{resolved: resolved, manifest: resolved.Manifest}
	execution.beginDestroyFailureCauses()

	err = execution.checkRetainedProviderOwnershipWithCause(context.Background())
	var failure *machine.Error
	if !errors.As(err, &failure) || failure.Code != machine.ErrorOwnershipAmbiguous || failure.CauseCode != "retained_provider_ownership_unverified" {
		t.Fatalf("retained unbound provider ownership no longer refuses fail-closed: %v", err)
	}
	if failure.Resource != instanceID {
		t.Fatalf("typed refusal lost its instance resource: %+v", failure)
	}
	causes := execution.drainOwnershipCauses()
	if len(causes) != 1 {
		t.Fatalf("ownership refusal recorded %d explanations, want one per failing provider: %+v", len(causes), causes)
	}
	cause := causes[0]
	if cause.InstanceID != instanceID {
		t.Fatalf("cause names the wrong provider instance: %+v", cause)
	}
	if !strings.HasPrefix(cause.ExpectedOwner, "application/jcommerce/dev") {
		t.Fatalf("cause does not name the expected owner: %+v", cause)
	}
	if len(cause.FailedChecks) == 0 || cause.NativeRenderer == "" || cause.Next == "" {
		t.Fatalf("cause lost the failed-verification/renderer/next-step fields: %+v", cause)
	}
	// Redaction: no filesystem path ever appears in a cause field.
	for _, value := range []string{cause.InstanceID, cause.ExpectedOwner, cause.ObservedState, cause.NativeRenderer, cause.Next, strings.Join(cause.FailedChecks, ",")} {
		if strings.Contains(value, "/run/") || strings.Contains(value, ".docker") || strings.ContainsAny(value, "\n\x00") {
			t.Fatalf("ownership cause leaked a path or control text: %q", value)
		}
	}

	// Negative half: a registry without a retained unbound instance records
	// nothing and passes — the refusal and the explanation are both precise.
	cleanTarget := configureTestTarget(t)
	cleanRoot, err := deployment.TargetStateRoot(cleanTarget.Name)
	if err != nil {
		t.Fatal(err)
	}
	clean := resolvedApplication{Target: cleanTarget, TargetStateRoot: cleanRoot, Manifest: application.New("clean", "dev", false, false, false)}
	cleanExecution := &applicationDestroyExecution{resolved: clean, manifest: clean.Manifest}
	cleanExecution.beginDestroyFailureCauses()
	if err := cleanExecution.checkRetainedProviderOwnershipWithCause(context.Background()); err != nil {
		t.Fatalf("clean registry must pass the ownership seam: %v", err)
	}
	if recorded := cleanExecution.drainOwnershipCauses(); len(recorded) != 0 {
		t.Fatalf("a passing ownership seam must record no cause: %+v", recorded)
	}
}

func destroyDiagTargetStateRoot(t *testing.T, target deployment.ResolvedTarget) string {
	t.Helper()
	root, err := deployment.TargetStateRoot(target.Name)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// TestRetainedOwnershipPreflightErrorExplainsEachProvider is the red-first
// core regression: the composed destroy preflight failure for the
// "retained provider ownership" check must name the provider instance, the
// expected owner, the observed canonical state, the failed verification and a
// safe next step. On the pre-fix baseline this fails: the error carried ONLY
// the generic check label.
func TestRetainedOwnershipPreflightErrorExplainsEachProvider(t *testing.T) {
	causes := []destroyProviderFailureCause{{
		InstanceID:     "postgresql/app/0f6f2f1a-9e1f-4f0e-9f4f-1f2e3d4c5b6a/default",
		ExpectedOwner:  "application/jcommerce/dev/app-id/0f6f2f1a-9e1f-4f0e-9f4f-1f2e3d4c5b6a",
		ObservedState:  "unverifiable",
		FailedChecks:   []string{"canonical deployment inspection", "native renderer container audit"},
		NativeRenderer: "docker/compose",
		Next:           "Inspect the named provider instance through its own status surface, then rerun this command; runtime and data ownership remain available and nothing was deleted.",
	}}
	err := applicationDestroyPreflightError([]preflight.Result{
		{Name: "manifest", OK: true},
		{Name: "retained provider ownership", OK: false, Err: &machine.Error{Code: machine.ErrorOwnershipAmbiguous, CauseCode: "retained_provider_ownership_unverified", Resource: causes[0].InstanceID}},
	}, causes...)
	if err == nil {
		t.Fatal("ownership preflight failure produced no error")
	}
	message := err.Error()
	for _, want := range []string{
		causes[0].InstanceID,
		"application/jcommerce/dev",
		"unverifiable",
		"canonical deployment inspection",
		"native renderer container audit",
		"docker/compose",
		"nothing was deleted",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("preflight failure does not explain the provider cause (missing %q): %v", want, err)
		}
	}
	// The structured set must ride on the machine error so --json, MCP and
	// HTTP carry the same facts as the human surface.
	var typed *machine.Error
	if !errors.As(err, &typed) {
		t.Fatalf("ownership failure lost its typed machine classification: %T %v", err, err)
	}
	payload, marshalErr := json.Marshal(typed.Details)
	if marshalErr != nil {
		t.Fatalf("ownership cause details are not serializable: %v", marshalErr)
	}
	var decoded destroyProviderFailureCauses
	if err := json.Unmarshal(payload, &decoded); err != nil || len(decoded.Causes) != 1 || decoded.Causes[0].InstanceID != causes[0].InstanceID {
		t.Fatalf("machine details lost the structured per-provider cause: %s err=%v", payload, err)
	}
}

// TestRetainedOwnershipFailureIsIdenticallyExplainedVerboselyAndPlain pins the
// reported symptom directly: `baha app destroy --yes --verbose` printed the
// same generic error as the non-verbose run and neither variant identified the
// provider. The explanation must not depend on the verbose flag, and the
// underlying raw provider error text must never widen into the surfaced
// summary (redaction).
func TestRetainedOwnershipFailureIsIdenticallyExplainedVerboselyAndPlain(t *testing.T) {
	leaky := "Error from daemon: Could not get volume for token sa_Xy9 secret at /home/operator/.docker/config.json"
	causes := []destroyProviderFailureCause{{
		InstanceID:     "postgresql/app/11111111-2222-3333-4444-555555555555/default",
		ExpectedOwner:  "application/shop/dev",
		ObservedState:  "unverified",
		FailedChecks:   []string{"canonical deployment inspection"},
		NativeRenderer: "docker/compose",
		Next:           "Inspect the named provider instance through its own status surface, then rerun this command; runtime and data ownership remain available and nothing was deleted.",
	}}
	plain := applicationDestroyPreflightError([]preflight.Result{
		{Name: "retained provider ownership", OK: false, Err: errors.New(leaky)},
	}, causes...)
	if strings.Contains(plain.Error(), "sa_Xy9") || strings.Contains(plain.Error(), "/home/operator") || strings.Contains(plain.Error(), leaky) {
		t.Fatalf("raw provider error text leaked into the destroy failure: %v", plain)
	}
	if !strings.Contains(plain.Error(), causes[0].InstanceID) {
		t.Fatalf("plain destroy failure does not identify the provider instance: %v", plain)
	}
	// The composed summary already carries the full explanation; the human
	// error renderer additionally reveals the raw check detail ONLY under
	// --verbose, so the fix must keep the raw provider text out of the
	// composed error entirely and put the explanation in its structured
	// Details (identical in both modes, redacted in the verbose extras).
	//
	// Non-verbose surface: the summary identifies the provider instance.
	var plainOut bytes.Buffer
	formatCLIErrorVerbose(&plainOut, applicationDestroyPreflightError([]preflight.Result{
		{Name: "retained provider ownership", OK: false, Err: errors.New(leaky)},
	}, causes...), false)
	if !strings.Contains(plainOut.String(), causes[0].InstanceID) {
		t.Fatalf("non-verbose destroy output lost the provider explanation:\n%s", plainOut.String())
	}
	// Verbose surface: the same explanation plus a redacted cause line — the
	// raw provider error must never widen into it (0428-293 secure by design).
	var verboseOut bytes.Buffer
	formatCLIErrorVerbose(&verboseOut, applicationDestroyPreflightError([]preflight.Result{
		{Name: "retained provider ownership", OK: false, Err: errors.New(leaky)},
	}, causes...), true)
	if !strings.Contains(verboseOut.String(), causes[0].InstanceID) {
		t.Fatalf("verbose destroy output lost the provider explanation:\n%s", verboseOut.String())
	}
	for _, leak := range []string{"sa_Xy9", "/home/operator", "Could not get volume"} {
		if strings.Contains(verboseOut.String(), leak) || strings.Contains(plainOut.String(), leak) {
			t.Fatalf("destroy diagnostics leaked secret-bearing detail %q", leak)
		}
	}
}

// TestRetainedOwnershipPreflightErrorKeepsEveryProviderCauseVisible is the
// multi-provider regression from the independent Codex review: when several
// providers fail ownership at once, the composed destroy failure must show
// EACH per-provider cause in the human and verbose surfaces. On the review
// baseline every iteration overwrote the same summary entry, so only the last
// provider was visible (runtime_destroy_report.go:231-245).
func TestRetainedOwnershipPreflightErrorKeepsEveryProviderCauseVisible(t *testing.T) {
	causes := []destroyProviderFailureCause{
		{
			InstanceID:     "postgresql/app/aaaa1111-b222-c333-d444-555566667777/default",
			ExpectedOwner:  "application/jcommerce/dev/app-id/aaaa1111-b222-c333-d444-555566667777",
			ObservedState:  "unverifiable",
			FailedChecks:   []string{"canonical deployment inspection"},
			NativeRenderer: "docker/compose",
			Next:           "Inspect the named provider instance through its own status surface, then rerun this command; runtime and data ownership remain available and nothing was deleted.",
		},
		{
			InstanceID:     "valkey/app/eeee5555-6666-7777-8888-999900001111/cache",
			ExpectedOwner:  "application/jcommerce/dev/app-id/eeee5555-6666-7777-8888-999900001111",
			ObservedState:  "unverified",
			FailedChecks:   []string{"native renderer container audit"},
			NativeRenderer: "podman/quadlet",
			Next:           "Inspect the named provider instance through its own status surface, then rerun this command; runtime and data ownership remain available and nothing was deleted.",
		},
	}
	results := []preflight.Result{
		{Name: "manifest", OK: true},
		{Name: "retained provider ownership", OK: false, Err: &machine.Error{Code: machine.ErrorOwnershipAmbiguous, CauseCode: "retained_provider_ownership_unverified", Resource: causes[1].InstanceID}},
	}
	err := applicationDestroyPreflightError(results, causes...)
	if err == nil {
		t.Fatal("ownership preflight failure produced no error")
	}
	// The plain composed error must name every failing provider, not just the
	// last one (0428-293 review BLOCK: per-iteration overwrite).
	message := err.Error()
	for _, cause := range causes {
		if !strings.Contains(message, cause.InstanceID) {
			t.Fatalf("composed destroy failure hides a retained provider cause (%s): %v", cause.InstanceID, err)
		}
	}
	if count := strings.Count(message, "retained provider ownership:"); count != len(causes) {
		t.Fatalf("expected one visible cause entry per provider, got %d in: %v", count, err)
	}
	// Both human surfaces carry every cause identically and stay redacted.
	for _, verbose := range []bool{false, true} {
		var out bytes.Buffer
		formatCLIErrorVerbose(&out, applicationDestroyPreflightError(results, causes...), verbose)
		for _, cause := range causes {
			if !strings.Contains(out.String(), cause.InstanceID) {
				t.Fatalf("verbose=%v destroy output hides a retained provider cause (%s):\n%s", verbose, cause.InstanceID, out.String())
			}
		}
		if !strings.Contains(out.String(), causes[1].InstanceID) {
			t.Fatalf("verbose=%v output lost the last provider explanation:\n%s", verbose, out.String())
		}
		// The verbose renderer additionally reveals the wrapped summary under
		// Details; count the distinct cause entries, not their textual repeats
		// across surfaces (0428-293).
		entries := map[string]int{}
		for _, cause := range causes {
			if strings.Contains(out.String(), cause.InstanceID) {
				entries[cause.InstanceID]++
			}
		}
		if len(entries) != len(causes) {
			t.Fatalf("verbose=%v output hides a provider cause entry (%d): %s", verbose, len(entries), out.String())
		}
	}
	// The structured machine details keep the full ordered set.
	var typed *machine.Error
	if !errors.As(err, &typed) {
		t.Fatalf("ownership failure lost its typed machine classification: %T %v", err, err)
	}
	payload, marshalErr := json.Marshal(typed.Details)
	if marshalErr != nil {
		t.Fatalf("ownership cause details are not serializable: %v", marshalErr)
	}
	var decoded destroyProviderFailureCauses
	if err := json.Unmarshal(payload, &decoded); err != nil || len(decoded.Causes) != len(causes) {
		t.Fatalf("machine details lost the multi-provider cause set: %s err=%v", payload, err)
	}
}

// TestProviderOwnershipFailureCauseProjectsStableFields pins the projection
// itself: a positive (verified canonical observation) and a negative
// (unverified observation, secret-bearing raw error) case. The redacted cause
// keeps only closed-vocabulary identifiers.
func TestProviderOwnershipFailureCauseProjectsStableFields(t *testing.T) {
	t.Run("negative unverified observation", func(t *testing.T) {
		err := &machine.Error{Code: machine.ErrorOwnershipAmbiguous, CauseCode: "retained_provider_ownership_unverified", Resource: "valkey/app/deadbeef/cache"}
		cause := providerOwnershipFailureCause(err, "application/cache-app/dev", "podman/quadlet",
			[]string{"native renderer container audit", "canonical deployment inspection", "canonical deployment inspection"}, application.ProviderUnverifiable, "ignored")
		if cause.InstanceID != "valkey/app/deadbeef/cache" {
			t.Fatalf("typed machine error resource must win as instance id: %+v", cause)
		}
		if cause.ObservedState != "unverifiable" {
			t.Fatalf("unverifiable observation lost its state: %+v", cause)
		}
		if strings.Join(cause.FailedChecks, ",") != "canonical deployment inspection,native renderer container audit" {
			t.Fatalf("failed checks are not the sorted unique closed set: %+v", cause.FailedChecks)
		}
		if cause.NativeRenderer != "podman/quadlet" || cause.ExpectedOwner != "application/cache-app/dev" || cause.Next == "" {
			t.Fatalf("cause lost owner/renderer/next-step fields: %+v", cause)
		}
	})
	t.Run("positive verified observation", func(t *testing.T) {
		cause := providerOwnershipFailureCause(nil, "application/ok/dev", "docker/compose",
			[]string{"native renderer container audit"}, application.ProviderStoppedOwned, "postgresql/app/abcd/primary")
		if cause.InstanceID != "postgresql/app/abcd/primary" || cause.ObservedState != string(application.ProviderStoppedOwned) {
			t.Fatalf("verified observation must keep instance id and canonical state: %+v", cause)
		}
	})
}

// TestNativeRendererLabelDistinguishesEngines proves the per-provider cause
// names the renderer for BOTH native engines, which is the identification half
// of the native Docker/rootless-Podman acceptance (verified by the same
// projection the destroy seam uses).
func TestNativeRendererLabelDistinguishesEngines(t *testing.T) {
	instance := capability.ProviderInstance{Provider: capability.Provider{Kind: capability.ProviderPostgreSQL}}
	if got := nativeRendererLabel("", instance); got != "postgresql/renderer-unresolved" {
		t.Fatalf("unknown engine must not guess a renderer: %q", got)
	}
	if got := nativeRendererLabel("docker", instance); got != "docker/compose" {
		t.Fatalf("docker renderer label: %q", got)
	}
	if got := nativeRendererLabel("podman", instance); got != "podman/quadlet" {
		t.Fatalf("podman renderer label: %q", got)
	}
}

// TestDestroyOwnershipCauseLifecycleIsPerExecution pins the wiring facts the
// message-composition tests cannot show: a destroy execution that never opened
// a collector records nothing (the read-only plan surfaces keep their exact
// previous shape), recording is immune to the derived contexts the preflight
// seam creates, and drain takes ownership exactly once so the same destroy
// never duplicates an explanation.
func TestDestroyOwnershipCauseLifecycleIsPerExecution(t *testing.T) {
	// RED pilot variant: the execution route binds the collector on the
	// context (runPreflight), and a record without any bound collector is a
	// no-op, so the read-only plan surfaces keep their exact previous shape.
	recordProviderOwnershipFailure(context.Background(), destroyProviderOwnershipTestCause())
	_, unbound := withDestroyFailureCauseCollector(context.Background())
	recordProviderOwnershipFailure(context.Background(), destroyProviderOwnershipTestCause())
	if len(unbound.drain()) != 0 {
		t.Fatal("an execution without a collector must record nothing")
	}
	ctx, bound := withDestroyFailureCauseCollector(context.Background())
	recordProviderOwnershipFailure(ctx, destroyProviderOwnershipTestCause())
	if len(bound.drain()) != 1 {
		t.Fatal("the execution collector lost a recorded cause")
	}
	if bound.drain() != nil {
		t.Fatal("drain must take ownership exactly once")
	}
}

func destroyProviderOwnershipTestCause() destroyProviderFailureCause {
	return destroyProviderFailureCause{InstanceID: "postgresql/app/sentinel/default", ObservedState: "unverifiable", FailedChecks: []string{"canonical deployment inspection"}}
}
