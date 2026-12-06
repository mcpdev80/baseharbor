package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/preflight"
)

type ownedDestroyResource struct {
	Target  string `json:"target"`
	Project string `json:"project"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
}

// destroyProviderFailureCause is the structured, redacted explanation of WHY a
// provider's ownership could not be verified while its resources were selected
// for destruction (0428-293). It carries only stable identifiers and a closed
// classification vocabulary: never a raw provider error string, filesystem
// path, token or credential value.
type destroyProviderFailureCause struct {
	InstanceID     string   `json:"instance_id"`
	ExpectedOwner  string   `json:"expected_owner"`
	ObservedState  string   `json:"observed_state"`
	FailedChecks   []string `json:"failed_checks"`
	NativeRenderer string   `json:"native_renderer"`
	Next           string   `json:"next"`
}

// destroyProviderFailureCauses groups the per-provider ownership failures
// observed during one destroy. It is attached to the destroy preflight failure
// error (machine.Error.Details) so the SAME structured, redacted explanation
// reaches every output surface — human, verbose and --json — of both the
// standalone app destroy and the installation destroy child (0428-293).
type destroyProviderFailureCauses struct {
	Causes []destroyProviderFailureCause `json:"provider_failure_causes"`
}

// destroyFailureCauseContextKey carries the collector of redacted per-provider
// ownership failures through one destroy execution. The collector is created
// by runPreflight (the single funnel of the destroy and retirement routes) and
// drained there after the checks ran, so the human, verbose and --json surfaces
// all compose the SAME cause set (0428-293).
type destroyFailureCauseContextKey struct{}

type destroyFailureCauseCollector struct {
	causes []destroyProviderFailureCause
}

func withDestroyFailureCauseCollector(ctx context.Context) (context.Context, *destroyFailureCauseCollector) {
	collector := &destroyFailureCauseCollector{}
	return context.WithValue(ctx, destroyFailureCauseContextKey{}, collector), collector
}

// record stores one redacted cause in the collector.
func (c *destroyFailureCauseCollector) record(cause destroyProviderFailureCause) {
	if c != nil {
		c.causes = append(c.causes, cause)
	}
}

// boundedCauseNext keeps a hostile or over-long next step inside the size
// bound the summary applies to its whole entry: without it, the entry bound
// would truncate the rendered step mid-word (0428-293).
func boundedCauseNext(value string) string {
	if len(value) > 200 {
		return value[:197] + "..."
	}
	return value
}

// destroyDiagOwnershipNextStep is the safe next step a retained-ownership
// cause offers: stable, actionable and free of paths or secrets (0428-293).
// The summary bound keeps the whole entry readable, so the step stays within
// the per-entry budget.
const destroyDiagOwnershipNextStep = "Inspect the named provider instance through its own status surface, then rerun this command; runtime and data ownership remain available and nothing was deleted."

// destroyDiagEmptyNextStep is the product's explicit marker for a cause
// without a next step: the human summary must never collapse the field into
// silent whitespace (0428-293 Codex r2 visibility).
const destroyDiagEmptyNextStep = "none recorded; inspect the provider instance's own status surface"

// destroyDiagEntryBudget bounds ONE rendered cause entry in the human
// summary. It is sized for the full vocabulary — identifiers plus the
// complete next step — so the step's last words ("... nothing was deleted")
// never truncate (0428-293 Codex r2).
const destroyDiagEntryBudget = 600

// visibleCauseNext renders one cause's safe next step in the human summary.
// A missing step never collapses into silent whitespace: the operator sees an
// explicit marker instead (0428-293 Codex r2 visibility).
func visibleCauseNext(value string) string {
	if strings.TrimSpace(value) == "" {
		return destroyDiagEmptyNextStep
	}
	return boundedCauseNext(value)
}

// (*destroyFailureCauseCollector).drain takes the collected causes out of the
// collector; a second drain returns nothing, so a rerun never duplicates an
// explanation across two plan surfaces.
func (c *destroyFailureCauseCollector) drain() []destroyProviderFailureCause {
	if c == nil {
		return nil
	}
	causes := c.causes
	c.causes = nil
	return causes
}

// providerOwnershipFailureCause classifies one retained provider-ownership
// observation failure. The instance ID and the machine cause code are stable
// identifiers the typed error already carries; the observed state and the
// failed-verifier list come from the closed observation vocabulary below. The
// underlying error text is never echoed.
func providerOwnershipFailureCause(err error, expectedOwner, nativeRenderer string, failedChecks []string, observed application.ProviderState, instanceID string) destroyProviderFailureCause {
	// Bounded field sizes: identifiers reaching here are already stable, but a
	// hostile registry value must never widen the surfaced diagnostic.
	cause := destroyProviderFailureCause{
		InstanceID:     boundCauseField(instanceID),
		ExpectedOwner:  expectedOwner,
		ObservedState:  "unverified",
		FailedChecks:   sortedUnique(failedChecks),
		NativeRenderer: nativeRenderer,
		Next:           boundedCauseNext(destroyDiagOwnershipNextStep),
	}
	if err != nil {
		var failure *machine.Error
		if errors.As(err, &failure) {
			if failure.Resource != "" {
				cause.InstanceID = boundCauseField(failure.Resource)
			}
			if failure.CauseCode == "retained_provider_ownership_unverified" {
				cause.ObservedState = "observation-incomplete"
			}
		}
	}
	switch observed {
	case application.ProviderRunning, application.ProviderStoppedOwned:
		cause.ObservedState = string(observed)
	case application.ProviderUnverifiable:
		cause.ObservedState = "unverifiable"
	case application.ProviderForeign:
		cause.ObservedState = "foreign"
	}
	return cause
}

// boundCauseField keeps a hostile identifier from widening the surfaced
// diagnostic; it is a size bound only, never a content transformation.
func boundCauseField(value string) string {
	if len(value) > 200 {
		return value[:197] + "..."
	}
	return value
}

func sortedUnique(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}

type destroyReport struct {
	ProviderChangeResult              *application.ProviderImpactScopeResult `json:"provider_change_result,omitempty"`
	Impact                            *runtimeDestroyImpact                  `json:"provider_change_plan,omitempty"`
	AdditionalPlans                   []runtimeDestroyImpact                 `json:"additional_provider_change_plans,omitempty"`
	Destroyed                         bool                                   `json:"destroyed"`
	Preview                           bool                                   `json:"preview"`
	All                               bool                                   `json:"all"`
	ApplicationSourceAndDataPreserved bool                                   `json:"application_source_and_data_preserved"`
	Resources                         []ownedDestroyResource                 `json:"resources"`
	Preserved                         []fullDestroyResult                    `json:"preserved"`
	Results                           []fullDestroyResult                    `json:"results"`
}

type destroyReportContextKey struct{}

func withDestroyReport(ctx context.Context, all bool) (context.Context, *destroyReport) {
	report := &destroyReport{Preview: true, All: all, ApplicationSourceAndDataPreserved: true, Resources: []ownedDestroyResource{}, Preserved: []fullDestroyResult{}, Results: []fullDestroyResult{}}
	return context.WithValue(ctx, destroyReportContextKey{}, report), report
}

func recordDestroyPlan(ctx context.Context, plans []targetDestroyInventory, preserved []fullDestroyResult) {
	report, _ := ctx.Value(destroyReportContextKey{}).(*destroyReport)
	if report == nil {
		return
	}
	for _, plan := range plans {
		for _, project := range plan.projectNames() {
			for _, resource := range plan.Projects[project] {
				report.Resources = append(report.Resources, ownedDestroyResource{Target: plan.Target.Name, Project: project, Kind: resource.Kind, Name: resource.Name})
			}
			for _, volume := range plan.Volumes[project] {
				if volume.Removable {
					report.Resources = append(report.Resources, ownedDestroyResource{Target: plan.Target.Name, Project: project, Kind: "anonymous-volume", Name: volume.Name})
				} else {
					report.Preserved = append(report.Preserved, fullDestroyResult{Status: "PRESERVED", Target: plan.Target.Name, Resource: "mounted volume " + volume.Name, Detail: volume.Reason})
				}
			}
		}
	}
	for _, item := range preserved {
		if item.Status == "PRESERVED" {
			report.Preserved = append(report.Preserved, item)
		}
	}
}

func recordDestroyResults(ctx context.Context, results []fullDestroyResult, complete bool) {
	report, _ := ctx.Value(destroyReportContextKey{}).(*destroyReport)
	if report == nil {
		return
	}
	report.Results = append(report.Results, results...)
	report.Preview = false
	report.Destroyed = complete
}

func applicationDestroyPreflightError(results []preflight.Result, causes ...destroyProviderFailureCause) error {
	failed := make([]string, 0)
	for _, result := range results {
		if result.OK {
			continue
		}
		if len(causes) > 0 && result.Name == "retained provider ownership" {
			// Never echo the raw provider error of the ownership check here:
			// the per-provider summary below replaces it verbatim, which is
			// what keeps verbose and non-verbose output equal and redacted
			// (0428-293).
			failed = append(failed, result.Name)
			continue
		}
		detail := strings.TrimSpace(result.Detail)
		if len(detail) > 200 {
			detail = detail[:197] + "..."
		}
		if detail == "" {
			failed = append(failed, result.Name)
		} else {
			failed = append(failed, result.Name+": "+detail)
		}
	}
	// Explain a destroyed resource's owner failure per provider, not just with
	// the generic check label (0428-293). The redacted instance summary uses
	// stable identifiers only and is identical in verbose and non-verbose
	// output; the structured set rides in machine.Error.Details so the JSON,
	// MCP and HTTP surfaces carry the same facts. The projection path bounds
	// every field; a hand-built or leaked cause gets the SAME bound here, at
	// render time, so no hostile value ever widens a surfaced line (0428-293
	// Codex r2, redaction by construction).
	bounded := make([]destroyProviderFailureCause, len(causes))
	copy(bounded, causes)
	// Bound a COPY, never the caller's slice: an already-collected or retried
	// destroy composes the identical diagnosis because the caller's causes
	// stay exactly as recorded (0428-293 forward fix, retry purity).
	for n := range bounded {
		bounded[n].InstanceID = boundCauseField(bounded[n].InstanceID)
		bounded[n].ExpectedOwner = boundCauseField(bounded[n].ExpectedOwner)
		bounded[n].ObservedState = boundCauseField(bounded[n].ObservedState)
		bounded[n].NativeRenderer = boundCauseField(bounded[n].NativeRenderer)
		bounded[n].Next = boundedCauseNext(bounded[n].Next)
	}
	explained := false
	for _, result := range results {
		if !result.OK && result.Name == "retained provider ownership" {
			explained = true
		}
	}
	for i, cause := range bounded {
		// The human summary carries EVERY field of the acceptance, the safe
		// next step included (0428-293 Codex r2): what the operator reads in
		// plain and --verbose output is what the structured cause holds. A
		// single per-entry budget governs the whole entry — identifiers and
		// step alike — so a hostile field can never widen the line for the
		// others (the boundCauseField rule, applied at render time). The
		// budget constant and the field order come from the source itself,
		// so a silent budget shrink can never truncate the step invisibly.
		summary := fmt.Sprintf("retained provider ownership: instance %s expected owner %s observed %s failed checks [%s] renderer %s next step %s",
			cause.InstanceID, cause.ExpectedOwner, cause.ObservedState, strings.Join(sortedUnique(cause.FailedChecks), ","), cause.NativeRenderer, visibleCauseNext(cause.Next))
		if len(summary) > destroyDiagEntryBudget {
			summary = summary[:destroyDiagEntryBudget-3] + "..."
		}
		if explained && i == 0 {
			// Replace the generic label with the FIRST explanation; the raw
			// provider error text stays out of the composed summary (redaction).
			// Every later provider APPENDS its own entry, so a multi-provider
			// failure never collapses to the last provider (0428-293 review).
			replaced := false
			for j, entry := range failed {
				if strings.HasPrefix(entry, "retained provider ownership") {
					failed[j] = summary
					replaced = true
					break
				}
			}
			if !replaced {
				failed = append(failed, summary)
			}
		} else {
			failed = append(failed, summary)
		}
	}
	if len(failed) == 0 {
		return errors.New("application destroy preflight failed; nothing was deleted")
	}
	err := fmt.Errorf("application destroy preflight failed; nothing was deleted (%s)", strings.Join(failed, "; "))
	if len(bounded) > 0 {
		typed := machine.Wrap(machine.ErrorOwnershipAmbiguous, err, destroyDiagOwnershipNextStep, false)
		typed.Details = destroyProviderFailureCauses{Causes: bounded}
		return typed
	}
	return err
}

// destroyFailureCauseCollectorFrom reads the collector carried by a destroy
// context; a nil context resolves to no collector (read-only surfaces, unit
// seams) (0428-293).
func destroyFailureCauseCollectorFrom(ctx context.Context) *destroyFailureCauseCollector {
	if ctx == nil {
		return nil
	}
	collector, _ := ctx.Value(destroyFailureCauseContextKey{}).(*destroyFailureCauseCollector)
	return collector
}

// recordProviderOwnershipFailure stores one redacted cause in the collector
// bound to the running destroy context. Without a collector it is a no-op, so
// the read-only and remote surfaces keep their previous shape (0428-293).
func recordProviderOwnershipFailure(ctx context.Context, cause destroyProviderFailureCause) {
	if collector := destroyFailureCauseCollectorFrom(ctx); collector != nil {
		collector.record(cause)
	}
}
