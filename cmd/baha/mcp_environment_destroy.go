package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/environment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type machineEnvironmentDestroyInput struct {
	Target            string `json:"target" jsonschema:"exact owning Target"`
	Environment       string `json:"environment" jsonschema:"environment name"`
	DataChoice        string `json:"data_choice,omitempty" jsonschema:"keep-data (default) or delete-data"`
	ConfirmPlan       string `json:"confirm_plan,omitempty" jsonschema:"exact plan digest returned by preview, supplied after reviewing the impact"`
	ConfirmDeleteData bool   `json:"confirm_delete_data,omitempty" jsonschema:"separate explicit approval to permanently delete scoped data"`
}

type machineEnvironmentDestroyPlan struct {
	envDestroyPlanResult
	PlanDigest string `json:"plan_digest"`
}

func registerMCPEnvironmentDestroy(server *mcp.Server) {
	mcp.AddTool(server, machineMCPTool("env.destroy", "Preview environment retirement and submit the exact confirmed plan. Keep data is the default; permanent data deletion also requires separate explicit consent.", false),
		func(ctx context.Context, _ *mcp.CallToolRequest, input machineEnvironmentDestroyInput) (*mcp.CallToolResult, any, error) {
			result, err := machineEnvironmentDestroy(ctx, input)
			if err != nil {
				return machineMCPFailure(err)
			}
			return nil, result, nil
		})
}

func machineEnvironmentDestroy(ctx context.Context, input machineEnvironmentDestroyInput) (any, error) {
	if input.Target != strings.TrimSpace(input.Target) || input.Environment != strings.TrimSpace(input.Environment) ||
		deployment.ValidateTargetName(input.Target) != nil || environment.ValidateName(input.Environment) != nil {
		return nil, machine.NewError(machine.ErrorValidationFailed, "Environment retirement requires a valid explicit Target and environment.", "Supply the exact Target and environment names.", false)
	}
	choice := deployment.EnvironmentDestroyDataChoice(input.DataChoice)
	if choice == "" {
		choice = deployment.EnvironmentDestroyKeepData
	}
	if _, err := choice.Validate(); err != nil {
		return nil, machine.NewError(machine.ErrorValidationFailed, err.Error(), "Choose keep-data or delete-data.", false)
	}
	if input.ConfirmDeleteData && (choice != deployment.EnvironmentDestroyDeleteData || input.ConfirmPlan == "") {
		return nil, machine.NewError(machine.ErrorValidationFailed, "Data deletion consent requires a confirmed delete-data plan.", "Preview the delete-data plan and confirm it separately.", false)
	}
	ctx = machineNoninteractiveContext(withoutLocalInvocation(withTargetOverride(ctx, input.Target)))
	target, err := effectiveTarget(ctx)
	if err != nil {
		return nil, err
	}
	if target.Name != input.Target {
		return nil, machine.NewError(machine.ErrorPolicyDenied, "The resolved Target differs from the requested environment owner.", "Select the exact owning Target.", false)
	}
	scope, err := deployment.CollectEnvironmentDestroyScope(target.Name, input.Environment, choice)
	if err != nil {
		return nil, err
	}
	ctx = withEnvironmentRegistryAuthorization(ctx)
	if err := authorizeEnvironmentRegistryChangeWithResource(ctx, "env.destroy", target.Name, scope.Environment, "", scope.EnvironmentID); err != nil {
		recordEnvironmentRegistryAudit(ctx, io.Discard, target.Name, "env.destroy", scope.Environment, scope.EnvironmentID, "denial", "machine environment destroy authorization failed")
		return nil, err
	}
	if scope.IsFailClosed() {
		recordEnvironmentRegistryAudit(ctx, io.Discard, target.Name, "env.destroy", scope.Environment, scope.EnvironmentID, "denial", "ownership or impact unknown")
		return nil, machine.NewError(machine.ErrorOwnershipAmbiguous, "Environment retirement requires verified ownership and impact.", "Resolve the environment's deployment ownership before retrying.", false)
	}
	if scope.EnvironmentID == "" {
		return nil, machine.NewError(machine.ErrorNotFound, "The selected environment has no identity.", "Select an existing environment.", false)
	}
	planDigest, err := environmentDestroyPlanDigest(target, scope)
	if err != nil {
		return nil, err
	}
	if input.ConfirmPlan == "" {
		return machineEnvironmentDestroyPlan{envDestroyPlanResult: environmentDestroyPlan(scope), PlanDigest: planDigest}, nil
	}
	if input.ConfirmPlan != planDigest {
		return nil, machine.NewError(machine.ErrorApprovalRequired, "Environment retirement requires confirmation of the current plan.", "Preview the current impact and review it before confirming.", false)
	}
	if scope.IsDestructive() && !input.ConfirmDeleteData {
		return nil, machine.NewError(machine.ErrorApprovalRequired, "Permanent deletion requires separate data consent.", "Confirm the exact delete-data plan and provide confirm_delete_data.", false)
	}
	ctx, cancel := machineLifecycleContext(ctx)
	defer cancel()
	return confirmEnvironmentDestroy(ctx, scope, func(applyCtx context.Context, member deployment.EnvironmentDestroyDeployment, selected deployment.EnvironmentDestroyDataChoice) error {
		return executeEnvironmentScopedDestroy(applyCtx, member, selected, io.Discard, io.Discard)
	}, io.Discard)
}

func environmentDestroyPlanDigest(target deployment.ResolvedTarget, scope deployment.EnvironmentDestroyScope) (string, error) {
	data, err := json.Marshal(struct {
		TargetUID     string                             `json:"target_uid"`
		TenantID      string                             `json:"tenant_id"`
		EnvironmentID string                             `json:"environment_id"`
		Scope         deployment.EnvironmentDestroyScope `json:"scope"`
	}{target.UID, target.TenantID, scope.EnvironmentID, scope})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data)), nil
}
