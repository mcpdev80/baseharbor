package operatorauth

import (
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/environment"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/stableid"
)

// A local operation grant binds one successful runtime check to one policy
// decision. It prevents accidental internal reuse or substitution. It is not a
// security boundary against the local OS user, who controls this process; the
// OS user is the actual trust boundary for local runtime operations.
type localOperationGrant struct {
	operation     machine.Operation
	environmentID string
	applicationID string
	nonce         uint64
	used          atomic.Bool
}

// LocalOperationGrant is an opaque handle. Its unexported method prevents
// other packages from implementing or forging a grant value.
type LocalOperationGrant interface{ isLocalOperationGrant() }

func (*localOperationGrant) isLocalOperationGrant() {}

type localScopedGrant struct {
	request AuthorizationRequest
	used    atomic.Bool
}

func (*localScopedGrant) isLocalOperationGrant() {}

var localOperationNonce atomic.Uint64

// CheckLocalRuntimeGrant runs the local runtime check and, only on success,
// returns an opaque grant for one operation on one application/environment.
// The private grant type and fields prevent accidental construction or edits
// by callers. This deliberately does not attempt to defend against the local
// OS user, who can modify or replace this process.
func CheckLocalRuntimeGrant(operation machine.Operation, environmentID, applicationID string, check func() error) (LocalOperationGrant, error) {
	if environment.Validate(environmentID) != nil || check == nil {
		return nil, errors.New("local runtime grant requires canonical identities and a runtime check")
	}
	return CheckLocalRuntimeGrantWithEnvironment(operation, applicationID, check, func() (string, error) { return environmentID, nil })
}

// CheckLocalRuntimeGrantWithEnvironment proves the engine before resolving an
// environment ID that may need durable first registration on that engine.
func CheckLocalRuntimeGrantWithEnvironment(operation machine.Operation, applicationID string, check func() error, resolveEnvironment func() (string, error)) (LocalOperationGrant, error) {
	registered, ok := machine.OperationByID(operation.ID)
	if !ok || registered != operation || !LocalWorkloadOperation(operation.ID) {
		return nil, errors.New("local runtime grant requires a registered operation")
	}
	if application.ValidateApplicationID(applicationID) != nil || check == nil || resolveEnvironment == nil {
		return nil, errors.New("local runtime grant requires canonical identities and a runtime check")
	}
	if err := check(); err != nil {
		return nil, err
	}
	environmentID, err := resolveEnvironment()
	if err != nil {
		return nil, err
	}
	if err := environment.Validate(environmentID); err != nil {
		return nil, err
	}
	return &localOperationGrant{
		operation: operation, environmentID: environmentID,
		applicationID: applicationID, nonce: localOperationNonce.Add(1),
	}, nil
}

func LocalWorkloadOperation(operation string) bool {
	switch operation {
	case "app.create", "app.adopt", "app.configure", "app.new", "app.show", "app.environment", "app.connection", "app.preflight", "app.stop", "app.footprint.show", "plan", "apply", "status", "doctor", "observe", "evidence", "update", "repair", "backup", "restore", "destroy", "workspace.show", "workspace.init", "workspace.map", "workspace.resolve", "workspace.status", "workspace.update":
		return true
	default:
		return false
	}
}

func localRuntimeGrantMatches(opaque LocalOperationGrant, request AuthorizationRequest) bool {
	if grant, ok := opaque.(*localScopedGrant); ok {
		return grant != nil && grant.request == request && grant.used.CompareAndSwap(false, true)
	}
	grant, ok := opaque.(*localOperationGrant)
	if !ok || grant == nil || grant.nonce == 0 || grant.used.Load() {
		return false
	}
	return grant.operation == request.Operation &&
		grant.environmentID == request.EnvironmentID &&
		grant.environmentID == request.TargetEnvironmentID &&
		grant.applicationID != "" && grant.applicationID == request.ApplicationID &&
		grant.used.CompareAndSwap(false, true)
}

// CheckLocalEnvironmentGrant binds a host-local proof to the exact registry
// mutation. Creation can be authorized before the environment has an ID.
func CheckLocalEnvironmentGrant(request AuthorizationRequest, check func() error) (LocalOperationGrant, error) {
	registered, ok := machine.OperationByID(request.Operation.ID)
	if !ok || registered != request.Operation || check == nil || request.Context.Target == "" ||
		strings.TrimSpace(request.Context.Target) != request.Context.Target || environment.ValidateName(request.Context.Environment) != nil ||
		request.Context.Application != request.ApplicationID || request.TargetTenantID != "" ||
		request.EnvironmentID != "" || request.TargetEnvironmentID != "" {
		return nil, errors.New("local environment grant requires a registered operation, its exact scope, and a runtime check")
	}
	switch request.Operation.ID {
	case "env.new":
		if request.ApplicationID != "" || request.Context.Resource != "" {
			return nil, errors.New("environment creation cannot carry an application or destination scope")
		}
	case "env.edit":
		if request.ApplicationID != "" || environment.ValidateName(request.Context.Resource) != nil {
			return nil, errors.New("environment edit requires the other environment name and no application scope")
		}
	case "env.destroy":
		if request.ApplicationID != "" || stableid.ValidateUUIDv4("environment ID", request.Context.Resource) != nil {
			return nil, errors.New("environment destroy requires the exact environment ID and no application scope")
		}
	case "app.environment.attach", "app.environment.detach":
		if application.ValidateApplicationID(request.ApplicationID) != nil || request.Context.Resource != "" {
			return nil, errors.New("environment association requires a canonical application ID")
		}
	default:
		return nil, errors.New("local environment grant requires an environment registry operation")
	}
	if err := check(); err != nil {
		return nil, err
	}
	return &localScopedGrant{request: request}, nil
}

// CheckLocalCoreBootstrapGrant authorizes a single explicit installation
// operation after its caller verifies the local runtime and installation root.
func CheckLocalCoreBootstrapGrant(request AuthorizationRequest, check func() error) (LocalOperationGrant, error) {
	return checkLocalInstallationGrant("control-plane.up", request, check)
}

// CheckFirstLocalTargetGrant binds initial registration to its configuration
// path and requested Target after the caller verifies the local runtime.
func CheckFirstLocalTargetGrant(request AuthorizationRequest, check func() error) (LocalOperationGrant, error) {
	return checkLocalInstallationGrant("target.create", request, check)
}

func checkLocalInstallationGrant(operation string, request AuthorizationRequest, check func() error) (LocalOperationGrant, error) {
	registered, ok := machine.OperationByID(operation)
	scope := request.Context
	if !ok || request.Operation != registered || check == nil || scope.Target == "" ||
		strings.TrimSpace(scope.Target) != scope.Target || !filepath.IsAbs(scope.Resource) ||
		filepath.Clean(scope.Resource) != scope.Resource || scope.Environment != "" ||
		scope.Application != "" || scope.Workspace != "" || request.TargetTenantID != "" ||
		request.ApplicationID != "" || request.EnvironmentID != "" || request.TargetEnvironmentID != "" {
		return nil, errors.New("local Core bootstrap grant requires an exact local installation scope")
	}
	if err := check(); err != nil {
		return nil, err
	}
	return &localScopedGrant{request: request}, nil
}
