package main

import (
	"context"
	"errors"
	"sort"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/machine"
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

// destroyFailureCauseCollectorFrom reads the collector carried by a destroy
// context; a nil context records nothing (read-only surfaces, unit seams) and
// never panics (0428-293).
func destroyFailureCauseCollectorFrom(ctx context.Context) *destroyFailureCauseCollector {
	if ctx == nil {
		return nil
	}
	collector, _ := ctx.Value(destroyFailureCauseContextKey{}).(*destroyFailureCauseCollector)
	return collector
}

// recordProviderOwnershipFailure stores one redacted cause for the running
// destroy. Without a collector (read-only plan surfaces, MCP and HTTP routes)
// it is a no-op, so their behavior stays unchanged.
func recordProviderOwnershipFailure(ctx context.Context, cause destroyProviderFailureCause) {
	if collector := destroyFailureCauseCollectorFrom(ctx); collector != nil {
		collector.record(cause)
	}
}

// record stores one redacted cause in the collector.
func (c *destroyFailureCauseCollector) record(cause destroyProviderFailureCause) {
	if c != nil {
		c.causes = append(c.causes, cause)
	}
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
		Next:           "Inspect the named provider instance through its own status surface, then rerun this command; runtime and data ownership remain available and nothing was deleted.",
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

// beginDestroyFailureCauses opens the per-execution failure-cause collector.
// Without an active collector (for example the read-only plan surfaces) the
// record helpers below stay no-ops, so their previous shape stays unchanged
// (0428-293).
func (e *applicationDestroyExecution) beginDestroyFailureCauses() {
	e.ownershipCauses = &destroyFailureCauseCollector{}
}

// drainOwnershipCauses takes the collected explanations out of the execution,
// falling back to the preflight context collector of the base route so no
// cause is lost on either path (0428-293).
func (e *applicationDestroyExecution) drainOwnershipCauses() []destroyProviderFailureCause {
	if e.ownershipCauses == nil {
		return nil
	}
	causes := e.ownershipCauses.drain()
	if len(causes) == 0 {
		if collector := destroyFailureCauseCollectorFrom(e.destroyContext); collector != nil {
			causes = collector.drain()
		}
	}
	return causes
}

// recordProviderOwnershipCause stores one redacted cause on the active
// collectors: the context-bound collector of the destroy route and, when the
// execution opened one, the execution collector too. Drain routes keep each
// cause exactly once (0428-293).
func (e *applicationDestroyExecution) recordProviderOwnershipCause(ctx context.Context, cause destroyProviderFailureCause) {
	recordProviderOwnershipFailure(ctx, cause)
	if e.ownershipCauses != nil {
		e.ownershipCauses.record(cause)
	}
}
