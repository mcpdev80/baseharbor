package main

import (
	"context"
	"io"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/development"
	"github.com/mcpdev80/baseharbor/internal/repositoryinspect"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type machineApplicationCreateInput struct {
	Target      string                   `json:"target,omitempty"`
	Intent      application.Manifest     `json:"intent" jsonschema:"portable Application Intent; BaseHarbor assigns the system-owned application identity"`
	SourceModel *development.SourceModel `json:"source_model,omitempty" jsonschema:"optional portable immutable Git/OCI source selection, no workstation paths"`
}
type machineApplicationAdoptInput struct {
	Target              string                                     `json:"target,omitempty"`
	Repository          string                                     `json:"repository" jsonschema:"existing repository root to adopt; existing manifest is never overwritten"`
	Intent              application.Manifest                       `json:"intent"`
	WorkloadSource      *repositoryinspect.WorkloadSourceCandidate `json:"workload_source,omitempty" jsonschema:"explicit inspected workload source choice when discovery is ambiguous"`
	AttachApplicationID *string                                    `json:"attach_application_id,omitempty" jsonschema:"read the existing application identity and applied revision from the explicit Target without writing the checkout"`
}
type machineApplicationConfigureInput struct {
	Target               string `json:"target,omitempty"`
	Name                 string `json:"name,omitempty"`
	Environment          string `json:"environment,omitempty"`
	Hostname             string `json:"hostname,omitempty"`
	TLSMode              string `json:"tls_mode,omitempty" jsonschema:"acme, existing or local"`
	CertificateDirectory string `json:"certificate_directory,omitempty"`
	SourceSnapshotDigest string `json:"source_snapshot_digest,omitempty"`
}

func registerMCPAdoptionTools(server *mcp.Server, store application.Store) {
	mcp.AddTool(server, machineApplicationAuthoringTool[machineApplicationCreateInput]("app.create", "Create validated target-managed Application Intent and assign its system-owned identity without starting runtime resources."), func(ctx context.Context, req *mcp.CallToolRequest, input machineApplicationCreateInput) (*mcp.CallToolResult, any, error) {
		result, err := createMachineApplicationWithSource(withTargetOverride(ctx, input.Target), input.Intent, input.SourceModel)
		if err != nil {
			return machineMCPFailure(err)
		}
		return nil, result, nil
	})
	mcp.AddTool(server, machineApplicationAuthoringTool[machineApplicationAdoptInput]("app.adopt", "Persist Application Intent or explicitly attach to an existing application on the selected Target."), func(ctx context.Context, req *mcp.CallToolRequest, input machineApplicationAdoptInput) (*mcp.CallToolResult, any, error) {
		if input.AttachApplicationID != nil {
			if input.WorkloadSource != nil {
				return machineMCPFailure(usageError("attachment cannot also select a workload source", "Provide the existing application ID, name, Target, and environment."))
			}
			result, err := attachRepositoryApplication(ctx, input.Repository, input.Target, repositoryAttachment{
				ApplicationID: *input.AttachApplicationID,
				Application:   input.Intent.Name,
				Environment:   input.Intent.Environment,
			})
			if err != nil {
				return machineMCPFailure(err)
			}
			return nil, result, nil
		}
		result, err := persistRepositoryApplication(withTargetOverride(ctx, input.Target), input.Repository, input.Intent, input.WorkloadSource)
		if err != nil {
			return machineMCPFailure(err)
		}
		return nil, result, nil
	})
	mcp.AddTool(server, machineMCPTool("app.configure", "Resolve explicit deployment inputs through the shared noninteractive initialization service.", false), func(ctx context.Context, req *mcp.CallToolRequest, input machineApplicationConfigureInput) (*mcp.CallToolResult, any, error) {
		ctx = machineNoninteractiveContext(withTargetOverride(ctx, input.Target))
		resolved, err := resolveApplication(ctx, store, machineApplicationArgs(input.Name, input.Environment), "init")
		if err != nil {
			return machineMCPFailure(err)
		}
		if !resolved.FromRepository {
			return machineMCPFailure(usageError("application configuration requires repository intent", "Supply a repository application."))
		}
		options := repositoryInitOptions{Hostname: input.Hostname, TLSMode: input.TLSMode, CertDir: input.CertificateDirectory, Yes: true}
		if err := runRepositoryRuntimeInitResolved(ctx, resolved, resolved.repositoryRoot(), options, io.Discard); err != nil {
			return machineMCPFailure(err)
		}
		return nil, map[string]any{"application": resolved.Manifest.Name, "environment": resolved.Manifest.Environment, "configured": true}, nil
	})
}
