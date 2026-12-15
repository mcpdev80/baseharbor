package main

import (
	"context"
	"errors"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/machine"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// checkRetainedProviderOwnershipWithCause keeps the fail-closed refusal of the
// shared ownership seam (0428-286) and explains it: for every retained provider
// instance whose ownership could not be verified it records one redacted
// per-provider cause — instance ID, expected owner, observed canonical state,
// the failed verification channels and a safe next step — on the destroy
// failure-cause collector (0428-293). The cause arrives identically for verbose
// and non-verbose runs and through JSON and human output; raw provider error
// text never leaves this function. When multiple providers fail at once, every
// one gets its own explanation (0428-293 REVISE).
func (e *applicationDestroyExecution) checkRetainedProviderOwnershipWithCause(ctx context.Context) error {
	err := retainedProviderOwnershipCheck(ctx, e.resolved)
	if err == nil {
		return nil
	}
	var failure *machine.Error
	if !errors.As(err, &failure) || failure.CauseCode != "retained_provider_ownership_unverified" {
		return err
	}
	// The typed refusal carries the shared seam's exact identity (0428-286).
	// Project one redacted explanation per unverified instance so the
	// diagnostic names every affected provider while the refusal itself stays
	// byte-compatible (0428-293 REVISE).
	var aggregate *retainedOwnershipFailures
	if errors.As(err, &aggregate) && len(aggregate.Failures) > 0 {
		for _, f := range aggregate.Failures {
			if e.ownershipCauses != nil {
				e.ownershipCauses.record(redactedProviderOwnershipCause(e.resolved, f.Instance, f.Fact, f.Observed))
			}
		}
	} else if e.ownershipCauses != nil {
		e.ownershipCauses.record(redactedProviderOwnershipCause(e.resolved, capability.ProviderInstance{ID: failure.Resource}, application.ProviderFact{}, false))
	}
	return err
}

// redactedProviderOwnershipCause projects ONE unverified retained instance
// into the stable diagnostic fields. Everything here is a bounded identifier
// from the registry or the closed observation vocabulary: instance ID,
// application owner (the destroyed application's own identity), canonical
// state, and which verification channels failed. No filesystem path, provider
// command output, error text or credential value is included (0428-293).
func redactedProviderOwnershipCause(resolved resolvedApplication, instance capability.ProviderInstance, fact application.ProviderFact, observed bool) destroyProviderFailureCause {
	failed := []string{}
	if !observed {
		failed = append(failed, "canonical deployment inspection")
	} else {
		switch fact.State {
		case application.ProviderRunning, application.ProviderStoppedOwned:
		default:
			failed = append(failed, "canonical deployment inspection")
		}
	}
	if fact.Containers.Value == nil {
		failed = append(failed, "native renderer container audit")
	}
	// The renderer follows the provider implementation selected for this
	// Target, so the cause states WHICH native renderer should have owned the
	// canonical resources. An unknown engine gets no renderer claim at all
	// rather than a guessed one.
	return providerOwnershipFailureCause(nil, expectedDestroyOwnerLabel(resolved), nativeRendererLabel(bhruntime.ProviderKind(strings.TrimSpace(resolved.Target.RuntimeProvider)), instance), failed, fact.State, instance.ID)
}

// expectedDestroyOwnerLabel names the owner the retained resource was expected
// to have, using only the application identity fields the destroy plan already
// displays.
func expectedDestroyOwnerLabel(resolved resolvedApplication) string {
	owner := "application/" + resolved.Manifest.Name + "/" + resolved.Manifest.Environment
	if resolved.Manifest.ApplicationID != "" {
		owner += "/app-id/" + resolved.Manifest.ApplicationID
	}
	return owner
}

// nativeRendererLabel reports the provider renderer that should own the
// canonical resources, from the engine and provider kind identifiers only:
// e.g. "docker/compose" or "podman/quadlet". No command output is included.
func nativeRendererLabel(runtimeKind bhruntime.ProviderKind, instance capability.ProviderInstance) string {
	switch runtimeKind {
	case bhruntime.ProviderPodman:
		return "podman/quadlet"
	case bhruntime.ProviderDocker:
		return "docker/compose"
	default:
		// Never guess an engine: report the provider family and mark the
		// renderer as not resolvable instead of claiming a wrong one.
		return string(instance.Provider.Kind) + "/renderer-unresolved"
	}
}

// beginDestroyFailureCauses opens the per-execution failure-cause collector on
// the execution itself (not the context), so the explanation survives whatever
// derived contexts the preflight seam and its checks create, and exactly one
// drain happens per destroy or retirement route (0428-293).
func (e *applicationDestroyExecution) beginDestroyFailureCauses() {
	e.ownershipCauses = &destroyFailureCauseCollector{}
}

// drainOwnershipCauses takes the collected explanations out of the execution.
// Without an active collector (for example the read-only plan surfaces) it
// returns nothing, so their previous shape stays unchanged.
func (e *applicationDestroyExecution) drainOwnershipCauses() []destroyProviderFailureCause {
	if e.ownershipCauses == nil {
		return nil
	}
	return e.ownershipCauses.drain()
}
