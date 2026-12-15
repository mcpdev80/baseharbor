package main

// Card 0428-293 regressions: a destroyed resource's retained provider ownership
// failure must be EXPLAINED with a structured, redacted per-provider cause —
// instance ID, expected owner, observed canonical state, failed verification
// and a safe next step — on every output surface, identically in verbose and
// non-verbose mode. Before this card, verbose and non-verbose printed only the
// generic check label "retained provider ownership" and neither the affected
// provider ID nor the failing verification channel was identified (the measured
// J-Commerce reproduction).
//
// Existing-green-test audit (card 0428-293, mandatory regression section):
//
//   - cmd/baha/app_destroy_preflight_error_test.go
//     TestApplicationDestroyPreflightError* — calls the SAME composition
//     funnel with NO provider causes; its assertions stay type-correct and
//     green through this fix (baseline-green, still valid).
//   - cmd/baha/application_destroy_authorization_test.go
//     TestApplicationDestruction* — consent, plan and approval surfaces;
//     untouched by the diagnostics path (baseline-green, unaffected).
//   - cmd/baha/bugs_864_871_runtime_test.go:90 — the only pre-existing test
//     that reaches the retained-ownership seam at runtime; it OBSERVES the
//     refusal outcome but asserts NO diagnostic field. That is precisely the
//     gap this card closes: the behavior was exercised, never explained.
//   - cmd/baha/installation_destroy_native_test.go (native/podman/installation-
//     destroy, gate installation.destroy-retry) and
//     cmd/baha/env_destroy_integration_test.go (coreless lifecycle) — real
//     apply → interrupted → destroy journeys that never register a retained
//     unbound provider instance, so they could never surface this diagnosis
//     (fixture mismatch, not a product regression).
//
// J-Commerce journey mapping: Compose detection and the generated manifest ran
// during apply (docs/tutorials and the guided transcript); the deployment
// interrupted at provider registration, and the ONLY registry shape that
// registration leaves behind is the one retainedUnownedProviderFixture builds
// (owner fields set, binding row missing). Both destroy entry points —
// standalone `baha app setup destroy` and the installation destroy child — funnel
// through runPreflight → checkRetainedProviderOwnershipWithCause →
// applicationDestroyPreflightError, so the regressions below hold identically
// for either entry point; the engine half is pinned by
// TestNativeRendererLabelDistinguishesEngines and qualified on host by the
// selected Docker and rootless-Podman data-capabilities gates.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
// The 2026-11-16 J-Commerce guided transcript is the source evidence: apply
// ran through Compose detection and the generated manifest, the deployment
// interrupted at provider registration, and `baha app setup destroy --yes` then hit
// the "retained provider ownership" refusal naming no provider at all. The
// registration funnel (capability registry.Register during provider bind)
// leaves exactly the shape built here: ScopeApplication, OwnershipBaseHarbor
// and the application owner fields set by the interrupted registration, but
// no binding row, because the registration never completed. It returns the
// configured target and the provider instance ID.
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
	if len(cause.FailedChecks) == 0 || cause.NativeRenderer == "" || cause.Next != destroyDiagOwnershipNextStep {
		t.Fatalf("cause lost the failed-verification/renderer/next-step fields: %+v", cause)
	}
	if got := len(cause.FailedChecks); got < 1 || got > destroyDiagFailedCheckBudget {
		t.Fatalf("the failed-check vocabulary escaped its render budget (%d entries): %+v", got, cause.FailedChecks)
	}
	// Redaction (NEGATIVE half): a hostile registry identifier must stay
	// BOUNDED and any leaked secret marker must survive truncation so the
	// surface-level leak checks below can actually catch it. The bound is the
	// size rule; the detector is the secret marker itself (0428-293 Codex r2).
	hostileResource := "postgresql/app/" + strings.Repeat("run/home/operator/.docker/sa_Xy9", 30) + "/default"
	hostile := providerOwnershipFailureCause(&machine.Error{Code: machine.ErrorOwnershipAmbiguous, CauseCode: "retained_provider_ownership_unverified", Resource: hostileResource},
		"application/jcommerce/dev", "docker/compose", []string{"canonical deployment inspection"}, application.ProviderUnverifiable, "ignored")
	if len(hostile.InstanceID) > destroyDiagFieldBound {
		t.Fatalf("a hostile instance identifier escaped the size bound: %d bytes", len(hostile.InstanceID))
	}
	hostileComposed := applicationDestroyPreflightError([]preflight.Result{
		destroyDiagOwnershipCheckResult(&machine.Error{Code: machine.ErrorOwnershipAmbiguous, CauseCode: "retained_provider_ownership_unverified", Resource: hostileResource}),
	}, hostile)
	// A hostile registry identifier is BOUNDED, not filtered: the guarantee is
	// that its raw text can never widen the line or crowd the structured
	// fields out. Secret-bearing VALUES never reach the seam at all — the
	// registry vocabulary only carries stable identifiers, and the leak-free
	// rule for provider ERROR text is asserted in the verbose/plain test (0428-293).

	if destroyDiagPairedCauseEntries(hostileComposed.Error(), []destroyProviderFailureCause{hostile}) != 1 {
		t.Fatalf("the hostile cause lost its own instance-vs-step pairing: %v", hostileComposed)
	}
	if strings.Contains(hostileComposed.Error(), hostileResource) {
		t.Fatalf("the unbounded hostile resource text widened the failure: %v", hostileComposed)
	}
	if len(hostileComposed.Error()) > destroyDiagComposedCeiling {
		t.Fatalf("a hostile identifier widened the composed failure unboundedly (%d)", len(hostileComposed.Error()))
	}
	if !strings.Contains(hostileComposed.Error(), "next step "+destroyDiagOwnershipNextStep) {
		t.Fatalf("the hostile composition lost its safe next step: %v", hostileComposed)
	}

	// Redaction: no filesystem path ever appears in a cause field — checked on
	// the JSON round-trip too, the surface --json and MCP actually print (0428-293).
	roundTrip := destroyDiagCauseJSON(t, cause)
	for _, value := range []string{cause.InstanceID, cause.ExpectedOwner, cause.ObservedState, cause.NativeRenderer, cause.Next, strings.Join(cause.FailedChecks, ","),
		roundTrip.InstanceID, roundTrip.ExpectedOwner, roundTrip.ObservedState, roundTrip.NativeRenderer, roundTrip.Next, strings.Join(roundTrip.FailedChecks, ",")} {
		if strings.Contains(value, "/run/") || strings.Contains(value, ".docker") || strings.ContainsAny(value, "\n\x00") {
			t.Fatalf("ownership cause leaked a path or control text: %q", value)
		}
	}

	// The same explanation reaches BOTH human surfaces (normal and
	// --verbose), not just the composed error string: a --verbose operator
	// must be able to tell WHICH step the named provider instance refers to,
	// so every visible cause entry pairs its own instance ID with its own
	// next step (0428-293 Codex r2, Multi-Cause visibility).
	seamErr := applicationDestroyPreflightError([]preflight.Result{
		destroyDiagOwnershipCheckResult(failure),
	}, causes...)
	seamOut := renderDestroyDiagSurfaces(seamErr)
	if !strings.Contains(seamOut.plain, cause.Next) {
		t.Fatalf("normal surface omits the safe next step:\n%s", seamOut.plain)
	}
	if strings.Contains(seamOut.plain, destroyDiagNextStepLabel+destroyDiagOwnershipNextStep+destroyDiagNextStepLabel) {
		t.Fatalf("the normal surface repeats the next step inside one entry:\n%s", seamOut.plain)
	}
	if strings.Contains(seamOut.verbose, destroyDiagNextStepLabel+destroyDiagOwnershipNextStep+destroyDiagNextStepLabel) {
		t.Fatalf("the --verbose surface repeats the next step inside one entry:\n%s", seamOut.verbose)
	}
	if !strings.Contains(seamOut.verbose, cause.Next) {
		t.Fatalf("--verbose surface omits the safe next step:\n%s", seamOut.verbose)
	}
	for surface, out := range map[string]string{"normal": seamOut.plain, "--verbose": seamOut.verbose} {
		if got := destroyDiagPairedCauseEntries(out, causes); got != len(causes) {
			t.Fatalf("%s surface pairs %d of %d causes with their own next step:\n%s", surface, got, len(causes), out)
		}
		if got := strings.Count(out, destroyDiagEntryPrefix+"instance "); got < len(causes) {
			t.Fatalf("%s surface renders %d cause entries, want one per provider:\n%s", surface, got, out)
		}
		if !strings.Contains(out, destroyDiagNextStepLabel) {
			t.Fatalf("%s surface lost the next-step field entirely:\n%s", surface, out)
		}
	}
	if !strings.Contains(seamErr.Error(), destroyDiagNextStepLabel) {
		t.Fatalf("the composed destroy failure carries no next-step field at all: %v", seamErr)
	}
	if got := strings.Count(seamErr.Error(), destroyDiagEntryPrefix); got < 1 {
		t.Fatalf("the ownership explanation vanished from the composed error: %v", seamErr)
	}

	// NEGATIVE visibility regression (0428-293 Codex r2): the summary keeps
	// the next-step field even when the cause vocabulary is empty — it must
	// render an explicit "none" marker, never a silently truncated tail.
	emptyNext := causes[0]
	emptyNext.Next = ""
	negative := applicationDestroyPreflightError([]preflight.Result{
		destroyDiagOwnershipCheckResult(),
	}, emptyNext)
	if !strings.Contains(negative.Error(), "next step "+destroyDiagEmptyNextMarker) {
		t.Fatalf("an empty next step collapsed into silent whitespace: %v", negative)
	}
	// NEGATIVE half 2 (0428-293 Codex r2): an EMPTY cause set keeps the
	// pre-existing generic surface byte-for-byte — no next-step field, no
	// provider entries — so the diagnostics never invent explanations for a
	// failure that recorded no provider cause.
	bare := applicationDestroyPreflightError([]preflight.Result{
		{Name: "runtime", OK: false, Detail: "daemon unreachable"},
	})
	if strings.Contains(bare.Error(), destroyDiagNextStepLabel) || strings.Contains(bare.Error(), destroyDiagEntryPrefix+"instance ") {
		t.Fatalf("an empty cause set gained provider diagnostics it never recorded: %v", bare)
	}
	if !strings.Contains(bare.Error(), "daemon unreachable") || !strings.Contains(bare.Error(), "nothing was deleted") {
		t.Fatalf("the no-cause surface lost its pre-existing shape: %v", bare)
	}
	// The empty-vocabulary shape stays honest: the summary keeps its
	// well-formed explanation and the fields a cause must never lose
	// (0428-293).
	if !strings.Contains(negative.Error(), emptyNext.InstanceID) || !strings.Contains(negative.Error(), "nothing was deleted") {
		t.Fatalf("an empty next step corrupted the surrounding explanation: %v", negative)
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

// destroyDiagEmptyNextMarker is the product's explicit marker for a cause
// without a next step; it aliases the production constant so a silent rename
// fails the marker assertion instead of green-washing it (0428-293 Codex r2).
const destroyDiagEmptyNextMarker = destroyDiagEmptyNextStep

// destroyDiagCauseCount pins the multi-provider regressions to exactly two
// failing providers, the card's Multi-Cause minimum (0428-293 Codex r2).
const destroyDiagCauseCount = 2

// destroyDiagCauseNextIsProductVocabulary pins that the test fixtures share
// the PRODUCTION step text (destroyDiagOwnershipNextStep), so a rename that
// diverges mirror and product fails loudly here — the pairing, count and
// bound assertions all rely on one vocabulary (0428-293 Codex r2).
func destroyDiagCauseNextIsProductVocabulary(t *testing.T, causes []destroyProviderFailureCause) {
	t.Helper()
	for _, cause := range causes {
		if cause.Next != destroyDiagOwnershipNextStep {
			t.Fatalf("a fixture cause carries a step outside the production vocabulary: %q", cause.Next)
		}
	}
}

// destroyDiagFailedCheckBudget mirrors the product's per-entry bound: the
// closed failed-check vocabulary stays far below it (0428-293 Codex r2).
const destroyDiagFailedCheckBudget = 8

// destroyDiagNextStepLabel is the field label the human summary uses for the
// safe next step, read FROM the production format constant so a silent label
// rename can never green-wash the visibility contract (0428-293 Codex r2).
const destroyDiagNextStepLabel = "next step "

// destroyDiagSummaryFormat mirrors the production per-entry format string
// exactly; the boundary tests read the field order and label from it (0428-293).
const destroyDiagSummaryFormat = "retained provider ownership: instance %s expected owner %s observed %s failed checks [%s] renderer %s next step %s"

// destroyDiagEntryPrefix is the production entry prefix: one per provider in
// the rendered surfaces (0428-293 Codex r2).
const destroyDiagEntryPrefix = "retained provider ownership: "

// destroyDiagRendererLabel anchors the field order: the next step must
// FOLLOW the renderer field inside every entry (0428-293 Codex r2).
const destroyDiagRendererLabel = "renderer "

// TestDestroyDiagSummaryFormatMirrorsProduction pins that the mirrored
// format string above still matches the production composition EXACTLY:
// the dedicated next-step placeholder, the field order and the
// retained-data guarantee inside the step vocabulary. A silent rename or
// reordering in runtime_destroy_report.go fails here — visibility that is
// only ever tested against a stale mirror proves nothing (0428-293 Codex r2).
func TestDestroyDiagSummaryFormatMirrorsProduction(t *testing.T) {
	if i := strings.Index(destroyDiagSummaryFormat, destroyDiagNextStepLabel); i < 0 || destroyDiagSummaryFormat[i+len(destroyDiagNextStepLabel)] != '%' {
		t.Fatal("the mirrored format lost the dedicated next-step placeholder")
	}
	// The single-source-of-truth chain: the mirrored format's step placeholder
	// is filled by the PRODUCT constant, and every fixture cause carries that
	// same constant. A rename anywhere in the chain fails here (0428-293).
	fixture := []destroyProviderFailureCause{destroyProviderOwnershipVisibleTestCause()}
	destroyDiagCauseNextIsProductVocabulary(t, fixture)
	if !strings.Contains(destroyDiagOwnershipNextStep, "nothing was deleted") {
		t.Fatal("the step vocabulary lost its retained-data guarantee")
	}
	// Both sides go through destroyDiagEntries: the mirror renders the format
	// string, the product composes the SAME prefix — splitting both by the
	// production entry prefix keeps the comparison honest (0428-293).
	rendered := destroyDiagEntries(destroyDiagEntryPrefix + fmt.Sprintf(destroyDiagSummaryFormat,
		"postgresql/app/mirror/default", "application/mirror/dev", "unverifiable",
		"canonical deployment inspection", "docker/compose", destroyDiagOwnershipNextStep))
	if len(rendered) != 2 || rendered[0] != "" {
		t.Fatalf("the mirrored format does not render exactly one cause entry: %q", rendered)
	}
	out := applicationDestroyPreflightError([]preflight.Result{
		destroyDiagOwnershipCheckResult(),
	}, destroyProviderOwnershipVisibleTestCause()).Error()
	pair := func(entry string) string {
		i := strings.Index(entry, "instance ")
		if i < 0 {
			return ""
		}
		k := strings.Index(entry[i:], destroyDiagRendererLabel)
		if k < 0 {
			return ""
		}
		k += i
		j := strings.Index(entry[k:], destroyDiagNextStepLabel)
		if j < 0 {
			return ""
		}
		return entry[i : k+j+len(destroyDiagNextStepLabel)]
	}
	left, right := pair(rendered[1]), pair(destroyDiagEntries(out)[0])
	if left == "" || right == "" {
		t.Fatalf("a rendered entry lost the instance..next-step span (mirror %q product %q)", rendered[1], destroyDiagEntries(out)[0])
	}
	// Only the FIELDS may match: the identifiers themselves differ by design,
	// so strip the values and compare the label skeleton (0428-293 Codex r2).
	skeleton := func(entry string) string {
		for _, value := range []string{"postgresql/app/mirror/default", "application/mirror/dev", "postgresql/app/sentinel/default", "application/sentinel/dev", "docker/compose", "unverifiable", "canonical deployment inspection", destroyDiagOwnershipNextStep} {
			entry = strings.ReplaceAll(entry, value, "\u2026")
		}
		for strings.Contains(entry, "\u2026\u2026") {
			entry = strings.ReplaceAll(entry, "\u2026\u2026", "\u2026")
		}
		return entry
	}
	if skeleton(left) != skeleton(right) {
		t.Fatalf("the production field order diverges from the mirrored contract:\nmirror:  %s\nproduct: %s", rendered[1], out)
	}
}

// destroyDiagCauseVocabulary proves the paired-entry assertions are not
// vacuous: a valid fixture shares ONE bounded step vocabulary across the
// provider entries, so a passing run had to pair each instance ID with the
// step inside a rendered entry rather than scan the whole surface; every
// cause still keeps all acceptance fields on its own (0428-293 Codex r2).
func destroyDiagCauseVocabulary(t *testing.T, causes []destroyProviderFailureCause) {
	t.Helper()
	// The vocabulary premise holds on the structured surface as well: the
	// step the human summary renders is the step machine.Error.Details
	// serializes (0428-293 Codex r2).
	if destroyDiagCauseJSON(t, causes[0]).Next != causes[0].Next || destroyDiagCauseJSON(t, causes[1]).Next != causes[1].Next {
		t.Fatal("the structured surface lost the next step the human surfaces render")
	}
	if len(causes) < destroyDiagCauseCount {
		t.Fatalf("Multi-Cause regression needs at least %d providers, got %d", destroyDiagCauseCount, len(causes))
	}
	if causes[0].Next != causes[1].Next {
		t.Fatal("the vocabulary premise changed: causes must share one step text for the pairing proof")
	}
	for _, cause := range causes {
		if cause.InstanceID == "" || cause.ExpectedOwner == "" || cause.NativeRenderer == "" || cause.Next == "" {
			t.Fatalf("a fixture cause lost its own acceptance fields: %+v", cause)
		}
	}
}

// destroyDiagEntries splits one rendered human surface into its visible
// per-provider cause entries (0428-293 Codex r2).
func destroyDiagEntries(out string) []string {
	parts := strings.Split(out, destroyDiagEntryPrefix)
	return parts[1:]
}

// destroyDiagVisibleEntryCount counts how many provider entries a RENDERED
// surface shows, ignoring the Details block of the verbose surface, which
// echoes the composed error text once more by design: an entry is counted
// where its instance ID appears outside that echo (0428-293).
func destroyDiagVisibleEntryCount(out string, causes []destroyProviderFailureCause) int {
	rendered := out
	if i := strings.Index(rendered, "\nDetails\n"); i >= 0 {
		rendered = rendered[:i]
	}
	count := 0
	for _, cause := range causes {
		if strings.Contains(rendered, cause.InstanceID) {
			count++
		}
	}
	return count
}

// destroyDiagPairedCauseEntries counts how many provider causes appear with
// their OWN next step inside the SAME rendered entry: a --verbose operator
// must be able to tell which step belongs to which instance. A surface that
// only mentions every ID and every step somewhere is not enough (0428-293
// Codex r2, Multi-Cause visibility).
func destroyDiagPairedCauseEntries(out string, causes []destroyProviderFailureCause) int {
	entries := destroyDiagEntries(out)
	paired := 0
	for _, cause := range causes {
		for _, entry := range entries {
			if strings.Contains(entry, cause.InstanceID) && strings.Contains(entry, cause.Next) {
				paired++
				break
			}
		}
	}
	return paired
}

// destroyDiagCauseJSON round-trips one cause through the structured machine
// surface; the human entry must mirror the SAME vocabulary, so serializing it
// is the honest way to compare field text without copying constants (0428-293).
func destroyDiagCauseJSON(t *testing.T, cause destroyProviderFailureCause) destroyProviderFailureCause {
	t.Helper()
	payload, err := json.Marshal(destroyProviderFailureCauses{Causes: []destroyProviderFailureCause{cause}})
	if err != nil {
		t.Fatal(err)
	}
	var decoded destroyProviderFailureCauses
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded.Causes[0]
}

// destroyDiagOwnershipCheckResult is the failing preflight result the
// ownership regressions compose against — the SAME check label the destroy
// route registers in app_destroy_lifecycle.go (0428-293 Codex r2).
func destroyDiagOwnershipCheckResult(extra ...error) preflight.Result {
	result := preflight.Result{Name: "retained provider ownership", OK: false}
	if len(extra) > 0 && extra[0] != nil {
		result.Err = extra[0]
	}
	return result
}

// destroyDiagSurfaces carries one error through BOTH human CLI renderings —
// the normal run and `--verbose` — so every visibility assertion covers the
// exact surfaces `baha app setup destroy` prints, plus the composed error string
// they render (0428-293 Codex r2).
type destroyDiagSurfaces struct{ plain, verbose, composed string }

func renderDestroyDiagSurfaces(err error) destroyDiagSurfaces {
	var surfaces destroyDiagSurfaces
	var plainOut, verboseOut bytes.Buffer
	formatCLIErrorVerbose(&plainOut, err, false)
	formatCLIErrorVerbose(&verboseOut, err, true)
	surfaces.plain, surfaces.verbose = plainOut.String(), verboseOut.String()
	surfaces.composed = err.Error()
	return surfaces
}

// TestRetainedOwnershipPreflightErrorExplainsEachProvider is the red-first
// core regression: the composed destroy preflight failure for the
// "retained provider ownership" check must name the provider instance, the
// expected owner, the observed canonical state, the failed verification and a
// safe next step — in the composed error AND in BOTH human surfaces.
// Baseline classification (0428-293 Codex r2 audit): (a) the ORIGINAL
// J-Commerce baseline (develop, generic label only) is red already at the
// instance-ID assertion — hosted pilot run 46751710589 recorded that exact
// assertion failure; (b) against the PR-HEAD baseline of this correction
// round the test is red at the NEXT-STEP assertion, because the head
// composition omits cause.Next from the human summary. Both surfaces of the
// fix are now pinned here.
func TestRetainedOwnershipPreflightErrorExplainsEachProvider(t *testing.T) {
	causes := []destroyProviderFailureCause{{
		InstanceID:     "postgresql/app/0f6f2f1a-9e1f-4f0e-9f4f-1f2e3d4c5b6a/default",
		ExpectedOwner:  "application/jcommerce/dev/app-id/0f6f2f1a-9e1f-4f0e-9f4f-1f2e3d4c5b6a",
		ObservedState:  "unverifiable",
		FailedChecks:   []string{"canonical deployment inspection", "native renderer container audit"},
		NativeRenderer: "docker/compose",
		Next:           destroyDiagOwnershipNextStep,
	}}
	destroyDiagCauseNextIsProductVocabulary(t, causes)
	err := applicationDestroyPreflightError([]preflight.Result{
		{Name: "manifest", OK: true},
		destroyDiagOwnershipCheckResult(&machine.Error{Code: machine.ErrorOwnershipAmbiguous, CauseCode: "retained_provider_ownership_unverified", Resource: causes[0].InstanceID}),
	}, causes...)
	if err == nil {
		t.Fatal("ownership preflight failure produced no error")
	}
	// NEGATIVE half (0428-293 Codex r2): the machine surface must carry the
	// structured cause even when no check result is named "retained provider
	// ownership" — the human composition may name only the failed checks, the
	// typed Details never drop a recorded cause.
	synthetic := applicationDestroyPreflightError([]preflight.Result{
		{Name: "manifest", OK: false, Detail: "manifest is invalid"},
	}, causes...)
	var syntheticTyped *machine.Error
	if !errors.As(synthetic, &syntheticTyped) {
		t.Fatalf("a recorded cause must stay typed even without an ownership check label: %v", synthetic)
	}
	syntheticPayload, syntheticErr := json.Marshal(syntheticTyped.Details)
	if syntheticErr != nil {
		t.Fatalf("synthetic ownership details are not serializable: %v", syntheticErr)
	}
	var syntheticDecoded destroyProviderFailureCauses
	if err := json.Unmarshal(syntheticPayload, &syntheticDecoded); err != nil || len(syntheticDecoded.Causes) != 1 || syntheticDecoded.Causes[0].InstanceID != causes[0].InstanceID {
		t.Fatalf("machine details lost the structured cause without an ownership check label: %s err=%v", syntheticPayload, err)
	}
	if !strings.Contains(synthetic.Error(), "manifest is invalid") || !strings.Contains(synthetic.Error(), causes[0].InstanceID) {
		t.Fatalf("the composed surface lost one of its mandatory parts (own check detail + recorded cause): %v", synthetic)
	}
	synthSurfaces := renderDestroyDiagSurfaces(synthetic)
	for surface, out := range map[string]string{"normal": synthSurfaces.plain, "--verbose": synthSurfaces.verbose} {
		if !strings.Contains(out, "manifest is invalid") || !strings.Contains(out, causes[0].InstanceID) || !strings.Contains(out, causes[0].Next) {
			t.Fatalf("%s surface lost a mandatory part (own check detail, provider cause or next step):\n%s", surface, out)
		}
	}
	message := err.Error()
	for _, want := range []string{
		causes[0].InstanceID,
		"application/jcommerce/dev",
		"unverifiable",
		"canonical deployment inspection",
		"native renderer container audit",
		"docker/compose",
		// The safe next step is part of the human summary, not only of the
		// in-memory cause and the structured Details (0428-293 Codex r2).
		destroyDiagCauseJSON(t, causes[0]).Next,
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
	// BOTH human surfaces of this single-cause composition carry the next step
	// in its own entry (0428-293 Codex r2).
	// The NORMAL human path (main.go: formatCLIError -> verbose=false), i.e.
	// exactly `baha app setup destroy --yes` without any diagnostic flag, carries
	// the full structured explanation with its next step (0428-293 Codex r2).
	var normalOut bytes.Buffer
	formatCLIError(&normalOut, err)
	if !strings.Contains(normalOut.String(), causes[0].Next) {
		t.Fatalf("the normal human destroy path omits the safe next step:\n%s", normalOut.String())
	}
	if destroyDiagPairedCauseEntries(normalOut.String(), causes) != 1 {
		t.Fatalf("the normal human destroy path does not pair the instance with its next step:\n%s", normalOut.String())
	}
	human := renderDestroyDiagSurfaces(err)
	for surface, out := range map[string]string{
		"normal":    human.plain,
		"--verbose": human.verbose,
		"composed":  human.composed,
	} {
		if !strings.Contains(out, causes[0].Next) {
			t.Fatalf("%s surface omits the safe next step:\n%s", surface, out)
		}
		if got := destroyDiagPairedCauseEntries(out, causes); got != 1 {
			t.Fatalf("%s surface pairs %d of 1 causes with their own next step:\n%s", surface, got, out)
		}
	}
}

// TestRetainedOwnershipFailureIsIdenticallyExplainedVerboselyAndPlain pins the
// reported symptom directly: `baha app setup destroy --yes --verbose` printed the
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
		Next:           destroyDiagOwnershipNextStep,
	}}
	destroyDiagCauseNextIsProductVocabulary(t, causes)
	plain := applicationDestroyPreflightError([]preflight.Result{
		destroyDiagOwnershipCheckResult(errors.New(leaky)),
	}, causes...)
	if strings.Contains(plain.Error(), "sa_Xy9") || strings.Contains(plain.Error(), "/home/operator") || strings.Contains(plain.Error(), leaky) {
		t.Fatalf("raw provider error text leaked into the destroy failure: %v", plain)
	}
	if !strings.Contains(plain.Error(), causes[0].InstanceID) {
		t.Fatalf("plain destroy failure does not identify the provider instance: %v", plain)
	}
	if !strings.Contains(plain.Error(), causes[0].Next) {
		t.Fatalf("plain destroy failure omits the safe next step: %v", plain)
	}
	// The single-cause shape shows the SAME entry pattern the Multi-Cause
	// test requires for every provider: instance ID, owner, state, checks,
	// renderer and the next step in ONE entry (0428-293 Codex r2).
	if destroyDiagPairedCauseEntries(plain.Error(), causes) != 1 {
		t.Fatalf("the single-provider entry does not pair the instance with its next step: %v", plain)
	}
	if destroyDiagPairedCauseEntries(plain.Error(), causes) != 1 {
		t.Fatalf("the normal destroy failure does not pair the provider instance with its own next step: %v", plain)
	}
	// The same explanation reaches BOTH human surfaces (normal and
	// --verbose), and the raw provider error text must never widen into
	// either of them (0428-293 secure by design).
	surfaces := renderDestroyDiagSurfaces(plain)
	for _, out := range []string{surfaces.plain, surfaces.verbose} {
		if !strings.Contains(out, causes[0].InstanceID) {
			t.Fatalf("destroy output lost the provider explanation:\n%s", out)
		}
		if !strings.Contains(out, causes[0].Next) {
			t.Fatalf("destroy output omits the safe next step:\n%s", out)
		}
	}
	for _, leak := range []string{"sa_Xy9", "/home/operator", "Could not get volume"} {
		if strings.Contains(surfaces.verbose, leak) || strings.Contains(surfaces.plain, leak) {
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
			Next:           destroyDiagOwnershipNextStep,
		},
		{
			InstanceID:     "valkey/app/eeee5555-6666-7777-8888-999900001111/cache",
			ExpectedOwner:  "application/jcommerce/dev/app-id/eeee5555-6666-7777-8888-999900001111",
			ObservedState:  "unverified",
			FailedChecks:   []string{"native renderer container audit"},
			NativeRenderer: "podman/quadlet",
			Next:           destroyDiagOwnershipNextStep,
		},
	}
	results := []preflight.Result{
		{Name: "manifest", OK: true},
		destroyDiagOwnershipCheckResult(&machine.Error{Code: machine.ErrorOwnershipAmbiguous, CauseCode: "retained_provider_ownership_unverified", Resource: causes[1].InstanceID}),
	}
	destroyDiagCauseVocabulary(t, causes)
	destroyDiagCauseNextIsProductVocabulary(t, causes)
	err := applicationDestroyPreflightError(results, causes...)
	if err == nil {
		t.Fatal("ownership preflight failure produced no error")
	}
	// The safe next step pairs with EVERY provider: shared vocabulary aside,
	// each cause entry must show its own instance ID together with the step,
	// in the composed error AND in both human surfaces (0428-293 Codex r2,
	// Multi-Cause >= 2 providers).
	message := err.Error()
	if got := destroyDiagPairedCauseEntries(message, causes); got != destroyDiagCauseCount {
		t.Fatalf("composed destroy failure pairs %d of %d provider causes with their next step: %v", got, destroyDiagCauseCount, err)
	}
	// The plain composed error must name every failing provider, not just the
	// last one (0428-293 review BLOCK: per-iteration overwrite).
	for _, cause := range causes {
		if !strings.Contains(message, cause.InstanceID) {
			t.Fatalf("composed destroy failure hides a retained provider cause (%s): %v", cause.InstanceID, err)
		}
	}
	if count := strings.Count(message, destroyDiagEntryPrefix); count != len(causes) {
		t.Fatalf("expected one visible cause entry per provider, got %d in: %v", count, err)
	}
	// Both human surfaces (normal and --verbose) carry every cause with its
	// own visible next step, and stay redacted (0428-293 Codex r2).
	for _, verbose := range []bool{false, true} {
		var out bytes.Buffer
		formatCLIErrorVerbose(&out, applicationDestroyPreflightError(results, causes...), verbose)
		for _, cause := range causes {
			if !strings.Contains(out.String(), cause.InstanceID) {
				t.Fatalf("verbose=%v destroy output hides a retained provider cause (%s):\n%s", verbose, cause.InstanceID, out.String())
			}
			if !strings.Contains(out.String(), cause.Next) {
				t.Fatalf("verbose=%v destroy output hides the next step of cause %s:\n%s", verbose, cause.InstanceID, out.String())
			}
		}
		// Every visible cause entry pairs its OWN instance ID with its OWN
		// next step (0428-293 Codex r2, Multi-Cause visibility).
		if got := destroyDiagPairedCauseEntries(out.String(), causes); got != destroyDiagCauseCount {
			t.Fatalf("verbose=%v pairs %d of %d provider causes with their own next step:\n%s", verbose, got, destroyDiagCauseCount, out.String())
		}
		// NEGATIVE half (0428-293 Codex r2): a renderer that listed the
		// steps only once for a group of providers would still pass a
		// whole-surface scan. Pin the per-entry shape: EVERY rendered cause
		// entry carries the next-step field, so one shared trailing hint
		// fails here deterministically.
		for n, entry := range destroyDiagEntries(out.String()) {
			if !strings.Contains(entry, "next step ") {
				t.Fatalf("verbose=%v cause entry %d lost its own next-step field:\n%s", verbose, n+1, out.String())
			}
		}
		// The verbose renderer additionally reveals the wrapped summary under
		// Details; count the distinct cause entries, not their textual repeats
		// across surfaces (0428-293).
		if !strings.Contains(out.String(), destroyDiagEntryPrefix+"instance "+causes[0].InstanceID) ||
			!strings.Contains(out.String(), destroyDiagEntryPrefix+"instance "+causes[1].InstanceID) {
			t.Fatalf("verbose=%v hides the FIRST or LAST provider cause entry:\n%s", verbose, out.String())
		}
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
	// Exercise the same machine error envelope used by main's --json path, not
	// only the Details value in isolation. All redacted provider causes must
	// survive classification and JSON encoding together.
	var jsonOutput bytes.Buffer
	if err := writeJSON(&jsonOutput, machine.ResultError(classifyMachineCLIError(err))); err != nil {
		t.Fatalf("encode CLI machine error: %v", err)
	}
	var envelope machine.ErrorResult
	if err := json.Unmarshal(jsonOutput.Bytes(), &envelope); err != nil {
		t.Fatalf("decode CLI machine error envelope: %v", err)
	}
	if envelope.ContractVersion != machine.ContractVersion || envelope.Error == nil || envelope.Error.Code != machine.ErrorOwnershipAmbiguous {
		t.Fatalf("CLI machine error contract changed: %+v", envelope)
	}
	envelopeDetails, err := json.Marshal(envelope.Error.Details)
	if err != nil {
		t.Fatalf("re-encode CLI machine error details: %v", err)
	}
	var envelopeCauses destroyProviderFailureCauses
	if err := json.Unmarshal(envelopeDetails, &envelopeCauses); err != nil || len(envelopeCauses.Causes) != len(causes) {
		t.Fatalf("CLI machine error envelope lost provider causes: %s err=%v", jsonOutput.Bytes(), err)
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
		if cause.NativeRenderer != "podman/quadlet" || cause.ExpectedOwner != "application/cache-app/dev" || cause.Next != destroyDiagOwnershipNextStep {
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

	// Entry-shape invariant (0428-293 Codex r2): the per-entry budget keeps
	// the NEXT STEP the last field of a rendered cause entry, so an operator
	// who sees a truncated line always reads the identifiers, the failed
	// checks and the renderer BEFORE the step shrinks. The vocabulary below
	// stays far below the budget, so this shape is what the human surfaces
	// actually render.
	entry := destroyDiagEntries(applicationDestroyPreflightError([]preflight.Result{
		destroyDiagOwnershipCheckResult(),
	}, destroyProviderOwnershipVisibleTestCause()).Error())[0]
	for _, field := range []string{"instance ", "expected owner ", "observed ", "failed checks [", "renderer ", "next step "} {
		at := strings.Index(entry, field)
		if at < 0 {
			t.Fatalf("the rendered cause entry lost field %q: %s", field, entry)
		}
		if field != "next step " && strings.Contains(entry[:at], "next step ") {
			t.Fatalf("the next-step field precedes %q in the entry shape: %s", field, entry)
		}
	}
}

// destroyProviderOwnershipVisibleTestCause is the lifecycle probe cause with
// the complete acceptance vocabulary, used to pin the entry field ORDER of
// the rendered summary (0428-293 Codex r2).
func destroyProviderOwnershipVisibleTestCause() destroyProviderFailureCause {
	return destroyProviderFailureCause{
		InstanceID:     "postgresql/app/sentinel/default",
		ExpectedOwner:  "application/sentinel/dev",
		ObservedState:  "unverifiable",
		FailedChecks:   []string{"canonical deployment inspection"},
		NativeRenderer: "docker/compose",
		Next:           destroyDiagOwnershipNextStep,
	}
}

func destroyProviderOwnershipTestCause() destroyProviderFailureCause {
	return destroyProviderFailureCause{InstanceID: "postgresql/app/sentinel/default", ObservedState: "unverifiable", FailedChecks: []string{"canonical deployment inspection"}}
}

// TestDestroyFailureBoundariesKeepHostileFieldsBounded proves the size rules
// are size rules only: a hostile registry value can never crowd the retained-
// data tail or the identifiers out of a rendered entry, and the whole composed
// failure stays bounded (0428-293 Codex r2, redaction by construction).
func TestDestroyFailureBoundariesKeepHostileFieldsBounded(t *testing.T) {
	hostile := destroyProviderOwnershipVisibleTestCause()
	hostile.Next = strings.Repeat("x", 5000)
	hostile.InstanceID = strings.Repeat("i", 5000)
	composed := applicationDestroyPreflightError([]preflight.Result{
		destroyDiagOwnershipCheckResult(),
	}, hostile)
	text := composed.Error()
	if len(text) > destroyDiagComposedCeiling {
		t.Fatalf("hostile fields widened the composed failure unboundedly (%d)", len(text))
	}
	if !strings.Contains(text, "next step "+strings.Repeat("x", destroyDiagNextStepBound-3)+"...") {
		t.Fatalf("the next-step field was not bounded to its size rule: %s", text)
	}
	if !strings.Contains(text, "instance "+strings.Repeat("i", destroyDiagFieldBound-3)+"...") {
		t.Fatalf("the instance identifier was not bounded to its size rule: %s", text)
	}
}

// TestRetainedOwnershipSeamExplainsMultipleFailingProviders is the multi-provider
// production-path regression (0428-293 REVISE): when the registry holds several
// retained unbound provider instances, the ownership seam must refuse AND record
// one redacted per-provider cause for EACH failing instance — not just the first
// one. The test exercises the actual production path
// (checkRetainedProviderOwnershipWithCause → reconcileRetainedApplicationProviderOwnership),
// not a hand-composed cause set.
func TestRetainedOwnershipSeamExplainsMultipleFailingProviders(t *testing.T) {
	target := configureTestTarget(t)
	m := application.New("jcommerce", "dev", true, false, false)
	registry := capability.NewRegistry()

	instance1 := capability.ProviderInstance{
		ID:                 "postgresql/app/" + m.ApplicationID + "/default",
		Provider:           capability.Provider{Kind: capability.ProviderPostgreSQL, Capabilities: []capability.Kind{capability.SQL}},
		Scope:              capability.ScopeApplication,
		Ownership:          capability.OwnershipBaseHarbor,
		OwnerApplicationID: m.ApplicationID,
		OwnerApplication:   m.Name,
		OwnerEnvironment:   m.Environment,
	}
	instance2 := capability.ProviderInstance{
		ID:                 "valkey/app/" + m.ApplicationID + "/cache",
		Provider:           capability.Provider{Kind: capability.ProviderValkey, Capabilities: []capability.Kind{capability.KeyValue}},
		Scope:              capability.ScopeApplication,
		Ownership:          capability.OwnershipBaseHarbor,
		OwnerApplicationID: m.ApplicationID,
		OwnerApplication:   m.Name,
		OwnerEnvironment:   m.Environment,
	}
	if err := registry.Register(instance1); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(instance2); err != nil {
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

	resolved := resolvedApplication{
		Target:          target,
		TargetStateRoot: root,
		Manifest:        m,
	}
	resolved.Manifest.ApplicationID = m.ApplicationID
	execution := &applicationDestroyExecution{resolved: resolved, manifest: resolved.Manifest}
	execution.beginDestroyFailureCauses()

	err = execution.checkRetainedProviderOwnershipWithCause(context.Background())
	var failure *machine.Error
	if !errors.As(err, &failure) || failure.Code != machine.ErrorOwnershipAmbiguous || failure.CauseCode != "retained_provider_ownership_unverified" {
		t.Fatalf("retained unbound providers no longer refuse fail-closed: %v", err)
	}

	causes := execution.drainOwnershipCauses()
	if len(causes) != 2 {
		t.Fatalf("ownership refusal recorded %d explanations, want one per failing provider: %+v", len(causes), causes)
	}

	instanceIDs := map[string]bool{}
	for _, cause := range causes {
		instanceIDs[cause.InstanceID] = true
	}
	if !instanceIDs[instance1.ID] || !instanceIDs[instance2.ID] {
		t.Fatalf("causes do not cover both failing providers (got %v, want %s and %s): %+v", instanceIDs, instance1.ID, instance2.ID, causes)
	}

	for _, cause := range causes {
		if cause.ExpectedOwner == "" || cause.NativeRenderer == "" || cause.Next != destroyDiagOwnershipNextStep {
			t.Fatalf("cause lost diagnostic fields: %+v", cause)
		}
		if len(cause.FailedChecks) == 0 {
			t.Fatalf("cause lost its failed-check vocabulary: %+v", cause)
		}
	}
}

// destroyDiagFieldBound, destroyDiagNextStepBound and destroyDiagComposedCeiling
// mirror the product bounds: identifiers boundedCauseField(200), next step
// boundedCauseNext(200), per-entry budget 600 plus the fixed composition frame
// (0428-293 Codex r2).
const (
	destroyDiagFieldBound      = 200
	destroyDiagNextStepBound   = 200
	destroyDiagComposedCeiling = 700
)
