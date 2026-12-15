package machine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/apierror"
	"github.com/mcpdev80/baseharbor/internal/extension"
	"github.com/mcpdev80/baseharbor/internal/shared"
)

const ContractVersion = "v1"

type SafetyClass string

const (
	SafetyReadOnly    SafetyClass = "read_only"
	SafetyMutating    SafetyClass = "mutating"
	SafetyDestructive SafetyClass = "destructive"
)

type Operation struct {
	ID                   string      `json:"id"`
	Description          string      `json:"description"`
	Safety               SafetyClass `json:"safety"`
	ConfirmationRequired bool        `json:"confirmation_required"`
	PolicyRequired       bool        `json:"policy_required"`
	ContractVersion      string      `json:"contract_version"`
	MCPTool              string      `json:"mcp_tool,omitempty"`
}

// PublicOperationID is the name accepted by Machine HTTP and shown by JSON
// discovery. Internal operation IDs remain ownership and authorization keys.
func PublicOperationID(id string) string {
	if operation, found := OperationByID(id); found {
		return operation.publicID()
	}
	return id
}

func (operation Operation) publicID() string {
	if operation.MCPTool == "" {
		return operation.ID
	}
	return strings.TrimPrefix(operation.MCPTool, "baseharbor.")
}

func PublicOperations() []Operation {
	operations := Operations()
	for i := range operations {
		operations[i].ID = operations[i].publicID()
	}
	return operations
}

type ErrorCode string

const (
	ErrorValidationFailed         ErrorCode = "validation_failed"
	ErrorNotFound                 ErrorCode = "not_found"
	ErrorPortConflict             ErrorCode = "port_conflict"
	ErrorRequiredSecretMissing    ErrorCode = "required_secret_missing"
	ErrorSourceMissing            ErrorCode = "source_missing"
	ErrorApprovalRequired         ErrorCode = "approval_required"
	ErrorWorkloadStartFailed      ErrorCode = "workload_start_failed"
	ErrorImagePullFailed          ErrorCode = "image_pull_failed"
	ErrorAuthenticationFailed     ErrorCode = "authentication_failed"
	ErrorInvalidWorkload          ErrorCode = "invalid_workload"
	ErrorCapabilityMissing        ErrorCode = "capability_missing"
	ErrorPolicyDenied             ErrorCode = "policy_denied"
	ErrorConflict                 ErrorCode = "conflict"
	ErrorOwnershipAmbiguous       ErrorCode = "ownership_ambiguous"
	ErrorProviderUnavailable      ErrorCode = "provider_unavailable"
	ErrorRuntimeUnavailable       ErrorCode = "runtime_unavailable"
	ErrorHostResourceInsufficient ErrorCode = "host_resource_insufficient"
	ErrorTimeout                  ErrorCode = "timeout"
	ErrorVerificationFailed       ErrorCode = "verification_failed"
	ErrorUnsupported              ErrorCode = "unsupported_operation"
	ErrorInternal                 ErrorCode = "internal_error"
)

// RemediationClass is the declared vocabulary of the machine error
// remediation_class field. Every machine.Error Remediation value in the
// product resolves to one of these six classes; free-sentence guidance belongs
// in Next, not in the class. docs/reference/errors.md declares the enum and
// the class each ErrorCode selects.
type RemediationClass string

const (
	RemediationRequiresDeveloperInput      RemediationClass = "requires_developer_input"
	RemediationRequiresOperatorAction      RemediationClass = "requires_operator_action"
	RemediationRequiresOperatorApproval    RemediationClass = "requires_operator_approval"
	RemediationRequiresHostCapacity        RemediationClass = "requires_host_capacity"
	RemediationRequiresRuntimeProviderWork RemediationClass = "requires_runtime_provider_work"
	RemediationOperatorReview              RemediationClass = "operator_review"
)

// canonicalAuthenticationNext is the single remediation vocabulary for the
// authentication_failed ErrorCode on every CLI/JSON/MCP denial site
// (0428-323 F2). Sites that carry an extra precondition phrase keep it, but
// the command they name is always this exact `baha access login -e ENV` shape.
const canonicalAuthenticationNext = "Run 'baha access login -e ENV' for the selected Target/environment and retry."

// CanonicalAuthenticationNext returns the one canonical remediation for an
// operator authentication denial on the machine error surface.
func CanonicalAuthenticationNext() string { return canonicalAuthenticationNext }

// normalizeRemediation maps every historical remediation spelling onto the
// declared RemediationClass enum; an unknown value is a defect, so normalization
// fails closed to operator_review rather than shipping free sentences.
func normalizeRemediation(value string) string {
	switch value {
	case "":
		return ""
	case string(RemediationRequiresDeveloperInput), "requires developer input":
		return string(RemediationRequiresDeveloperInput)
	case string(RemediationRequiresOperatorAction), "requires operator action":
		return string(RemediationRequiresOperatorAction)
	case string(RemediationRequiresOperatorApproval), "requires operator approval":
		return string(RemediationRequiresOperatorApproval)
	case string(RemediationRequiresHostCapacity), "requires host capacity":
		return string(RemediationRequiresHostCapacity)
	case string(RemediationRequiresRuntimeProviderWork), "runtime provider implementation required":
		return string(RemediationRequiresRuntimeProviderWork)
	case string(RemediationOperatorReview), "manual/admin action required", "manual action required":
		return string(RemediationOperatorReview)
	default:
		return string(RemediationOperatorReview)
	}
}

type Error struct {
	Code        ErrorCode `json:"code"`
	Message     string    `json:"message"`
	CauseCode   string    `json:"cause,omitempty"`
	Retryable   bool      `json:"retryable,omitempty"`
	Next        string    `json:"next,omitempty"`
	Resource    string    `json:"resource,omitempty"`
	Remediation string    `json:"remediation_class,omitempty"`
	Details     any       `json:"details,omitempty"`
	Cause       error     `json:"-"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func NewError(code ErrorCode, message, next string, retryable bool) *Error {
	if message == "" {
		message = string(code)
	}
	return &Error{Code: code, Message: message, Next: next, Retryable: retryable, Remediation: string(remediationClassForCode(code))}
}

func Wrap(code ErrorCode, err error, next string, retryable bool) *Error {
	if err == nil {
		return nil
	}
	return &Error{Code: code, Message: err.Error(), Next: next, Retryable: retryable, Remediation: string(remediationClassForCode(code)), Cause: err}
}

// NewAuthenticationDenied returns the typed operator authentication denial with
// the one canonical Next vocabulary for the authentication_failed class
// (0428-323 F2). The Message stays site-specific so the concrete boundary that
// refused remains inspectable; the remediation never diverges per site.
func NewAuthenticationDenied(message string) *Error {
	return NewError(ErrorAuthenticationFailed, message, canonicalAuthenticationNext, false)
}

func Classify(err error) *Error {
	if err == nil {
		return nil
	}
	classified := classifyError(err)
	// The declared remediation class accompanies every machine error; a
	// site-specific class set at construction wins, an empty or historical one
	// normalizes onto the enum for the resolved code (0428-323 F8).
	if classified.Remediation == "" {
		classified.Remediation = string(remediationClassForCode(classified.Code))
	} else {
		classified.Remediation = normalizeRemediation(classified.Remediation)
	}
	return classified
}

func classifyError(err error) *Error {
	if err == nil {
		return nil
	}
	var typed *Error
	if errors.As(err, &typed) {
		return typed
	}
	var apiErr *apierror.Error
	var trustErr *extension.TrustError
	if errors.As(err, &trustErr) {
		code := ErrorVerificationFailed
		if trustErr.Code == "publisher_denied" {
			code = ErrorPolicyDenied
		}
		if trustErr.Code == "invalid_metadata" || trustErr.Code == "trust_metadata_required" {
			code = ErrorValidationFailed
		}
		return &Error{Code: code, Message: trustErr.Error(), CauseCode: trustErr.Code, Next: trustErr.Next, Cause: err}
	}
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case apierror.CodeBadRequest:
			classified := Wrap(ErrorValidationFailed, err, "Correct the request and retry.", false)
			classified.Remediation = string(remediationClassForCode(ErrorValidationFailed))
			return classified
		case apierror.CodeNotFound:
			classified := Wrap(ErrorNotFound, err, "Verify the referenced resource exists and retry.", false)
			classified.Remediation = string(remediationClassForCode(ErrorNotFound))
			return classified
		case apierror.CodeConflict:
			classified := Wrap(ErrorConflict, err, "Resolve the conflicting state and retry.", false)
			classified.Remediation = string(remediationClassForCode(ErrorConflict))
			return classified
		case apierror.CodeUnauthorized:
			classified := Wrap(ErrorAuthenticationFailed, err, canonicalAuthenticationNext, false)
			classified.Remediation = string(remediationClassForCode(ErrorAuthenticationFailed))
			return classified
		case apierror.CodeForbidden:
			classified := Wrap(ErrorPolicyDenied, err, "Review permissions or policy and retry.", false)
			classified.Remediation = string(remediationClassForCode(ErrorPolicyDenied))
			return classified
		}
	}
	// A configured BaseHarbor config root whose authoritative config.yaml is
	// missing or empty is a concrete, actionable misconfiguration the user must
	// fix — never the generic internal_error fallthrough. Route it to
	// ErrorSourceMissing while keeping the human-readable message.
	if errors.Is(err, apierror.ErrConfigMissing) || errors.Is(err, apierror.ErrConfigEmpty) {
		return Wrap(ErrorSourceMissing, err, "Configure or repair the BaseHarbor config.yaml at the populated config root and retry.", false)
	}
	// An exact-equality state version mismatch is the owner's fail-closed verdict
	// on a state file written by an older or newer BaseHarbor. Route it to the
	// validation surface with the direction-aware next-action from the typed
	// mismatch so the CLI prints the version problem instead of a generic
	// internal error.
	if shared.IsVersionMismatch(err) {
		return Wrap(ErrorValidationFailed, err, shared.VersionMismatchNextAction(err), false)
	}
	// Central sentinel registry (0428-323 F4): an internal package sentinel
	// reachable from the CLI/JSON/MCP error surface classifies through the
	// registration seam instead of the generic internal_error fallthrough.
	// It runs before the ActionableError arm so a typed registry code always
	// wins over the internal_error actionable wrap.
	if classified, ok := classifyRegisteredSentinel(err); ok {
		return classified
	}
	var actionable interface{ NextAction() string }
	if errors.As(err, &actionable) {
		return Wrap(ErrorInternal, err, actionable.NextAction(), false)
	}

	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return Wrap(ErrorTimeout, err, "Retry after confirming the local runtime and providers are responsive.", true)
	case errors.Is(err, context.Canceled):
		return Wrap(ErrorInternal, err, "Retry the operation if it was cancelled unintentionally.", true)
	case errors.Is(err, os.ErrNotExist):
		return Wrap(ErrorNotFound, err, "Verify the referenced file or resource exists and retry.", false)
	default:
		return Wrap(ErrorInternal, fmt.Errorf("%w", err), "", false)
	}
}

type ErrorResult struct {
	ContractVersion string `json:"contract_version"`
	Error           *Error `json:"error"`
}

func ResultError(err error) ErrorResult {
	return ErrorResult{ContractVersion: ContractVersion, Error: Classify(err)}
}

func Operations() []Operation {
	const environmentCLIBoundary = " Host CLI authorization is outside the MCP tool boundary by design."

	return []Operation{
		{ID: "installation.destroy", MCPTool: "baseharbor.platform.destroy", Description: "Destroy all owned installation state after approval and authorization of every deployment.", Safety: SafetyDestructive, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "release.check", MCPTool: "baseharbor.system.release.check", Description: "Inspect published release without host binary replacement.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "control-plane.status", MCPTool: "baseharbor.platform.local.status", Description: "Inspect selected target readiness and HA satisfaction.", Safety: SafetyReadOnly, ConfirmationRequired: false, ContractVersion: ContractVersion},
		{ID: "control-plane.doctor", MCPTool: "baseharbor.platform.local.doctor", Description: "Inspect control-plane prerequisites.", Safety: SafetyReadOnly, ConfirmationRequired: false, ContractVersion: ContractVersion},
		{ID: "control-plane.up", MCPTool: "baseharbor.platform.local.up", Description: "Initialize or converge selected owned control plane.", Safety: SafetyMutating, ConfirmationRequired: false, ContractVersion: ContractVersion},
		{ID: "control-plane.stop", MCPTool: "baseharbor.platform.local.down", Description: "Stop owned control plane and preserve data.", Safety: SafetyMutating, ConfirmationRequired: false, ContractVersion: ContractVersion},
		{ID: "control-plane.repair", MCPTool: "baseharbor.platform.local.repair", Description: "Reconverge existing owned control-plane configuration.", Safety: SafetyMutating, ConfirmationRequired: false, ContractVersion: ContractVersion},
		{ID: "control-plane.destroy", MCPTool: "baseharbor.platform.local.destroy", Description: "Destroy owned control plane after approval and ownership preflight.", Safety: SafetyDestructive, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "openbao.status", MCPTool: "baseharbor.platform.secrets.status", Description: "Inspect secret-safe managed trust-plane state.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "openbao.bootstrap", MCPTool: "baseharbor.platform.secrets.bootstrap", Description: "Initialize managed trust plane with protected recovery material.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "openbao.unseal", MCPTool: "baseharbor.platform.secrets.unseal", Description: "Unseal managed trust plane with protected recovery material.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "openbao.rotate", MCPTool: "baseharbor.platform.secrets.rotate", Description: "Rotate and verify managed trust-plane credentials and certificates.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "dev.domain", MCPTool: "baseharbor.system.domain", Description: "Ensure or configure target development domain.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "dev.credentials", MCPTool: "baseharbor.system.credentials", Description: "Ensure or rotate development access without returning credentials.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "app.environment", MCPTool: "baseharbor.app.data.env", Description: "Inspect masked application environment contract.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "env.new", Description: "Create a shared environment identity on the selected Target." + environmentCLIBoundary, Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "env.edit", Description: "Rename a shared environment identity on the selected Target." + environmentCLIBoundary, Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "env.destroy", MCPTool: "baseharbor.env.destroy", Description: "Remove a shared environment identity after authorized, confirmed retirement of its scoped deployments.", Safety: SafetyDestructive, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "app.environment.attach", Description: "Associate an application with a shared environment on the selected Target." + environmentCLIBoundary, Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "app.environment.detach", Description: "Remove an application association from a shared environment on the selected Target." + environmentCLIBoundary, Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "app.connection", MCPTool: "baseharbor.app.data.services", Description: "Inspect service connection metadata without credentials.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "app.logs", MCPTool: "", Description: "Read bounded application workload log output through the host CLI. Raw and follow streams can carry application secrets and require a streaming transport, so this category is intentionally excluded from the MCP tool boundary by design; status, doctor and evidence provide the bounded secret-safe machine observation.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "app.exec", MCPTool: "", Description: "Execute one command or a shell inside an owned application workload service through the host CLI. The id exists so the CLI operation category has a registered, fail-closed authorization identity; generic process execution is intentionally excluded from the MCP tool boundary by design (#787).", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "app.urls", MCPTool: "", Description: "List verified application and bound-service GUI URLs through the status read view. Human presentation seam; machine clients use the status read model instead, so it is intentionally excluded from the MCP tool boundary by design.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "connectivity.list", MCPTool: "baseharbor.app.connection.list", Description: "List directional connectivity exceptions.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "connectivity.connect", MCPTool: "baseharbor.app.connection.add", Description: "Converge one verified directional connectivity exception.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "connectivity.disconnect", MCPTool: "baseharbor.app.connection.remove", Description: "Remove one exact directional connectivity exception.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "operator.identity", MCPTool: "baseharbor.access.whoami", Description: "Inspect verified operator identity without session credentials.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "provider.init", MCPTool: "baseharbor.platform.provider.author.init", Description: "Create a provider authoring scaffold.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "provider.test", MCPTool: "baseharbor.platform.provider.author.test", Description: "Check provider descriptor conformance without mutation.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "workspace.show", MCPTool: "baseharbor.app.source.list", Description: "Inspect canonical source identities and application-local checkout mappings.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "app.versions", MCPTool: "baseharbor.app.versions", Description: "Render readable wanted/applied/observed release and component versions for recorded deployments.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "app.show", MCPTool: "baseharbor.app.show", Description: "Inspect secret-safe application overview and recorded recovery metadata.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "app.create", MCPTool: "baseharbor.app.setup.register", Description: "Persist target-managed Application Intent without starting runtime resources.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "app.adopt", MCPTool: "baseharbor.app.setup.init", Description: "Adopt an existing repository from explicit portable Application Intent and source selection.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "app.attach.inspect", Description: "Resolve an explicit checkout attachment to the owning Core's application identity and applied revision. The authenticated Core HTTP lookup is outside the MCP tool boundary by design.", Safety: SafetyReadOnly, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "app.configure", MCPTool: "baseharbor.app.setup.configure", Description: "Configure deployment inputs through shared application initialization.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "runtime-identity.rotate", MCPTool: "baseharbor.app.data.secrets.identity.rotate", Description: "Rotate app-scoped runtime credentials without exposing secret material.", Safety: SafetyMutating, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "runtime-identity.revoke", MCPTool: "baseharbor.app.data.secrets.identity.revoke", Description: "Revoke app-scoped runtime credentials without exposing secret material.", Safety: SafetyDestructive, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "tls.update", MCPTool: "baseharbor.app.data.tls.update", Description: "Check or install newer existing TLS certificate material through the shared lifecycle.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "trust.status", MCPTool: "baseharbor.system.trust.status", Description: "Inspect public CA trust on the execution host.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "trust.export", MCPTool: "baseharbor.system.trust.export", Description: "Export public managed CA material without private keys.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "trust.install", MCPTool: "baseharbor.system.trust.install", Description: "Install public managed CA on the execution host after explicit approval.", Safety: SafetyMutating, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "trust.uninstall", MCPTool: "baseharbor.system.trust.uninstall", Description: "Remove only matching BaseHarbor-owned host trust anchors after explicit approval.", Safety: SafetyMutating, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "app.stop", MCPTool: "baseharbor.app.down", Description: "Stop owned application runtime while preserving persistent data.", Safety: SafetyMutating, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "app.preflight", MCPTool: "baseharbor.app.preflight", Description: "Validate application preflight without mutation.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "app.perses.status", MCPTool: "baseharbor.app.perses.status", Description: "Report the optional Perses management surface three-state contract without mutation or a health probe.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "app.perses.enable", MCPTool: "baseharbor.app.perses.enable", Description: "Select the optional Perses realization of the observability management-ui surface in the repository manifest.", Safety: SafetyMutating, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "app.perses.disable", MCPTool: "baseharbor.app.perses.disable", Description: "Deselect the optional Perses management surface, preserving the backend observability owner.", Safety: SafetyMutating, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "app.perses.remove", MCPTool: "baseharbor.app.perses.remove", Description: "Retire only BaseHarbor-owned Perses runtime resources and disable the surface; backends are never removed.", Safety: SafetyDestructive, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "secret.list", MCPTool: "baseharbor.app.data.secrets.list", Description: "List configured secret names without values.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "secret.set", MCPTool: "baseharbor.app.data.secrets.set", Description: "Set one application secret from protected input.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "secret.delete", MCPTool: "baseharbor.app.data.secrets.delete", Description: "Permanently delete one application secret and all managed versions.", Safety: SafetyDestructive, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "secret.tls-set", MCPTool: "baseharbor.app.data.secrets.tls-set", Description: "Validate and store application TLS secret material.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "secret.reveal", MCPTool: "", Description: "Human-only authorization seam for managed-secret reveal via a verified operator. Workload/runtime identity never satisfies this; the CLI --reveal paths (app env/creds) route through it and it is excluded from the MCP tool boundary by design.", Safety: SafetyReadOnly, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "node.add", MCPTool: "baseharbor.platform.node.add", Description: "Create a remote node Target and write a protected one-use enrollment bundle without returning credential material.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "node.connect", MCPTool: "baseharbor.platform.node.connect", Description: "Consume a protected local enrollment bundle and install the rootless Node Connector service.", Safety: SafetyMutating, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "node.list", MCPTool: "baseharbor.platform.node.list", Description: "List configured remote connector nodes without credential material.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "node.status", MCPTool: "baseharbor.platform.node.status", Description: "Inspect persisted Core enrollment status for one remote node.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "node.disconnect", MCPTool: "baseharbor.platform.node.disconnect", Description: "Revoke remote node access after concrete impact acknowledgement and preserve registration/recovery owners.", Safety: SafetyDestructive, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "target.create", MCPTool: "baseharbor.target.new", Description: "Create explicit runtime/access Target configuration, or restore protected original references with current impact acknowledgement.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "target.delete", MCPTool: "baseharbor.target.remove", Description: "Detach Target configuration with two current-plan acknowledgements, preserving original-definition recovery and runtime/data owners.", Safety: SafetyMutating, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "stack.list", MCPTool: "baseharbor.platform.stack.list", Description: "List reusable development Stack Profiles.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "stack.show", MCPTool: "baseharbor.platform.stack.show", Description: "Resolve one reusable development Stack Profile.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "stack.create", MCPTool: "baseharbor.platform.stack.new", Description: "Validate and persist a reusable development Stack Profile.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "workspace.init", MCPTool: "baseharbor.app.source.init", Description: "Configure canonical application component/source identities.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "workspace.map", MCPTool: "baseharbor.app.source.map", Description: "Map canonical repository identity to a developer-local checkout.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "target", MCPTool: "baseharbor.target.current", Description: "Inspect the effective BaseHarbor deployment target and repository-resolved identity.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "target.list", MCPTool: "baseharbor.target.list", Description: "List configured BaseHarbor deployment targets using secret-safe target metadata.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "runtime.capabilities", MCPTool: "baseharbor.platform.runtime.capabilities", Description: "Inspect Runtime Explorer capabilities for the effective Target runtime provider.", Safety: SafetyReadOnly, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "runtime.list", MCPTool: "baseharbor.platform.runtime.list", Description: "List provider-neutral runtime resources with authoritative ownership and BaseHarbor relationships.", Safety: SafetyReadOnly, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "runtime.inspect", MCPTool: "baseharbor.platform.runtime.inspect", Description: "Inspect one stable runtime resource reference without mutation.", Safety: SafetyReadOnly, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "runtime.metrics", MCPTool: "baseharbor.platform.runtime.metrics", Description: "Resolve the provider-neutral metrics handle for one stable runtime resource.", Safety: SafetyReadOnly, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "runtime.start", MCPTool: "baseharbor.platform.runtime.start", Description: "Start one authorized concrete runtime resource through Runtime Explorer.", Safety: SafetyMutating, PolicyRequired: true, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "runtime.stop", MCPTool: "baseharbor.platform.runtime.stop", Description: "Stop one authorized concrete runtime resource through Runtime Explorer.", Safety: SafetyMutating, PolicyRequired: true, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "runtime.restart", MCPTool: "baseharbor.platform.runtime.restart", Description: "Restart one authorized concrete runtime resource through Runtime Explorer.", Safety: SafetyMutating, PolicyRequired: true, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "app.list", MCPTool: "baseharbor.app.list", Description: "List registered application deployments using stable identity and secret-safe observed state.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "app.prune", MCPTool: "baseharbor.app.setup.prune", Description: "Remove a single dangling deployment record whose source repository is gone (refuses when source is present or multiple records match).", Safety: SafetyDestructive, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "inspect", MCPTool: "baseharbor.app.setup.inspect", Description: "Inspect repository evidence without mutation.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "workspace.list", MCPTool: "baseharbor.app.source.inventory", Description: "List developer-local workspace mappings without mutating source or runtime state.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "workspace.resolve", MCPTool: "baseharbor.app.source.resolve", Description: "Resolve canonical component/source identity to developer-local worktrees without mutation.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "workspace.status", MCPTool: "baseharbor.app.source.status", Description: "Inspect Git state for mapped repository sources without changing checked-out revisions.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "workspace.update", MCPTool: "baseharbor.app.source.update", Description: "Safely fetch and fast-forward mapped repository sources when Git state is unambiguous.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "app.pull", MCPTool: "baseharbor.app.pull", Description: "Pull selected repository sources as a strict fast-forward to their upstream, inspecting working tree, branch, upstream and divergence first; with --up converges the application via apply.", Safety: SafetyMutating, PolicyRequired: true, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "app.edit", MCPTool: "baseharbor.app.setup.edit", Description: "Preview/apply reviewed application needs with exact explicit consent.", Safety: SafetyMutating, PolicyRequired: true, ConfirmationRequired: true, ContractVersion: ContractVersion},
		{ID: "app.footprint.show", MCPTool: "baseharbor.app.footprint.show", Description: "Read the Target-bound authoritative footprint.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "app.new", MCPTool: "baseharbor.app.setup.new", Description: "Create and validate a new ecosystem-native application from portable capability intent.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "plan", MCPTool: "baseharbor.app.plan", Description: "Build the deterministic desired-state plan without mutation.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "apply", MCPTool: "baseharbor.app.up", Description: "Converge and verify the selected application.", Safety: SafetyMutating, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "status", MCPTool: "baseharbor.app.status", Description: "Observe application runtime and readiness state.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "doctor", MCPTool: "baseharbor.app.doctor", Description: "Run diagnostic verification without mutation.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "observe", MCPTool: "baseharbor.app.observe", Description: "Return secret-safe application diagnostics and observability state.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "evidence", MCPTool: "baseharbor.app.evidence", Description: "Export deterministic secret-safe lifecycle, policy, verification and recovery evidence.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "update", MCPTool: "baseharbor.app.update", Description: "Safely update repository source and reconverge the application.", Safety: SafetyMutating, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "repair", MCPTool: "baseharbor.app.repair", Description: "Repair safely reconcilable BaseHarbor-owned application drift and verify the result.", Safety: SafetyMutating, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "backup", MCPTool: "baseharbor.app.data.backup", Description: "Create and verify the currently supported encrypted application recovery unit.", Safety: SafetyMutating, ContractVersion: ContractVersion},
		{ID: "restore", MCPTool: "baseharbor.app.data.restore", Description: "Restore and verify the currently supported encrypted application recovery unit.", Safety: SafetyMutating, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "destroy", MCPTool: "baseharbor.app.setup.destroy", Description: "Permanently remove BaseHarbor-owned application runtime resources and state.", Safety: SafetyDestructive, ConfirmationRequired: true, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "policy.check", MCPTool: "baseharbor.app.policy.check", Description: "Evaluate effective environment policy without mutation.", Safety: SafetyReadOnly, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "provider.list", MCPTool: "baseharbor.platform.provider.list", Description: "List registered externally owned capability providers.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "provider.inspect", MCPTool: "baseharbor.platform.provider.show", Description: "Inspect one registered external capability provider.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "provider.verify", MCPTool: "baseharbor.platform.provider.verify", Description: "Verify external provider reachability and configured trust without mutation.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "provider.add", MCPTool: "baseharbor.platform.provider.add", Description: "Register externally owned provider deployment state and references.", Safety: SafetyMutating, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "provider.remove", MCPTool: "baseharbor.platform.provider.remove", Description: "Remove BaseHarbor external-provider registration without mutating foreign infrastructure.", Safety: SafetyDestructive, ConfirmationRequired: true, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "organization.inspect", MCPTool: "baseharbor.platform.organization.inspect", Description: "Inspect active organization/platform configuration and effective defaults.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "organization.check", MCPTool: "baseharbor.platform.organization.check", Description: "Resolve the configured organization source without changing active configuration.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
		{ID: "organization.set", MCPTool: "baseharbor.platform.organization.set", Description: "Resolve and activate an organization/platform configuration source.", Safety: SafetyMutating, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "organization.update", MCPTool: "baseharbor.platform.organization.update", Description: "Explicitly activate the configured organization source at its newly resolved immutable version.", Safety: SafetyMutating, ConfirmationRequired: true, PolicyRequired: true, ContractVersion: ContractVersion},
		{ID: "policy.explain", MCPTool: "baseharbor.app.policy.explain", Description: "Explain effective policy defaults and bounded overrides.", Safety: SafetyReadOnly, ContractVersion: ContractVersion},
	}
}

func MCPTools() []string {
	operations := Operations()
	tools := make([]string, 0, len(operations))
	for _, operation := range operations {
		if operation.MCPTool != "" {
			tools = append(tools, operation.MCPTool)
		}
	}
	return tools
}

func OperationByID(id string) (Operation, bool) {
	for _, operation := range Operations() {
		if operation.ID == id {
			return operation, true
		}
	}
	return Operation{}, false
}

func CapabilitySpecifications() []string {
	return []string{
		"cache.key-value/v1",
		"database.document/v1",
		"database.key-value/v1",
		"database.sql/v1",
		"exposure.http/v1",
		"identity.oidc/v1",
		"logs/v1",
		"messaging.pubsub/v1",
		"messaging.queue/v1",
		"messaging.stream/v1",
		"metrics/v1",
		"object-storage.s3/v1",
		"secrets/v1",
		"secure-binding/v1",
		"telemetry.otlp/v1",
		"traces/v1",
	}
}
