package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/mcpdev80/baseharbor/internal/application"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/runtimebroker"
)

func retireUnneededApplicationBroker(ctx context.Context, resolved resolvedApplication, provider bhruntime.RuntimeProvider, plan application.ProviderPlan, out io.Writer) error {
	prior, err := retainedApplicationBackendIntent(resolved)
	if err != nil {
		return err
	}
	if !application.RequiresRuntimeBroker(prior) || application.RequiresRuntimeBroker(resolved.Manifest) {
		return nil
	}
	if plan.Version != application.ProviderPlanVersion || plan.Target != resolved.Target.Name || !plan.Complete {
		return invalidProviderConsumerInventory(fmt.Errorf("broker retirement requires complete consumer inventory"))
	}
	instance := application.RuntimeBrokerDependency(resolved.Target.Name, prior)
	selected := false
	for _, change := range plan.Changes {
		if change.InstanceID == instance.ID && (change.Action == "stop" || change.Action == "remove-runtime") && len(change.Consumers) == 0 {
			selected = true
		}
	}
	if !selected {
		return invalidProviderConsumerInventory(fmt.Errorf("broker removal is absent from the acknowledged consumer plan"))
	}
	result, err := runtimebroker.RetireContainer(ctx, provider, prior, application.RuntimeFilesFor(resolved.Store, prior))
	for _, resource := range result.Removed {
		fmt.Fprintf(out, "Removed %s %s after owned runtime inspection\n", resource.Kind, resource.Name)
	}
	for _, item := range result.Retained {
		fmt.Fprintf(out, "Retained %s %s: %s\n", item.Resource.Kind, item.Resource.Name, item.Reason)
	}
	return err
}

func (e *applicationDestroyExecution) inventoryBrokerObservabilityNetwork(ctx context.Context) error {
	broker, err := runtimebroker.Existing(e.files)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	resources, err := runtimebroker.OwnedRuntimeResources(e.manifest, e.files)
	if err != nil {
		return err
	}
	network := bhruntime.ProjectResource{Kind: "network", Name: runtimebroker.ObservabilityNetworkNameForRuntime(e.manifest, e.files)}
	if !slices.Contains(resources, network) {
		return nil
	}
	owned, err := application.VerifyRuntimeFileOwner(broker.Compose)
	if err != nil {
		return err
	}
	if !owned {
		return errors.New("broker observability network requires an owned runtime definition")
	}
	if e.compose == nil {
		return bhruntime.ErrRuntimeNotFound
	}
	project := runtimebroker.ProjectNameForRuntime(e.manifest, e.files)
	e.brokerNetworks, err = e.compose.InspectProjectResources(ctx, project, []bhruntime.ProjectResource{network})
	return err
}

func (e *applicationDestroyExecution) removeBrokerObservabilityNetwork(ctx context.Context) error {
	if len(e.brokerNetworks) == 0 {
		return nil
	}
	project := runtimebroker.ProjectNameForRuntime(e.manifest, e.files)
	if err := e.compose.DestroyOwnedProjectResources(ctx, project, e.brokerNetworks); err != nil {
		return fmt.Errorf("remove application broker observability network: %w", err)
	}
	remaining, err := e.compose.InspectProjectResources(ctx, project, e.brokerNetworks)
	if err != nil {
		return fmt.Errorf("verify application broker observability network removal: %w", err)
	}
	if len(remaining) != 0 {
		return errors.New("application broker observability network remains attached; application state retained for retry")
	}
	return nil
}
