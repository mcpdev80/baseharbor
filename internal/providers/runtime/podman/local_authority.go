package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/hostplatform"
)

// Observe the same native CLI selection and environment used by this provider,
// rather than proving an alternate --remote=false engine. Podman documents
// host.serviceIsRemote and host.security.rootless in its info JSON contract:
// https://docs.podman.io/en/latest/markdown/podman-info.1.html
//
// After the engine authority is verified, the machine endpoint acceptance
// point below validates every machine the selected engine reports: a machine
// endpoint is accepted only when the machine is attributable, running, owned
// by the verified local user and exposes a safe endpoint and socket. Engines
// without machines keep the native engine authority as their acceptance
// basis.
func (p Provider) VerifyLocalRuntimeAuthority(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	path, err := exec.LookPath("podman")
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path, "info", "--format", "json")
	cmd.Env = runtimeCommandEnv(path)
	data, err := cmd.Output()
	if err != nil {
		return errors.New("selected Podman engine authority could not be observed")
	}
	if err := verifyLocalAuthorityInfo(data); err != nil {
		return err
	}
	return verifyLocalMachineEndpointAuthority(ctx)
}

func verifyLocalAuthorityInfo(data []byte) error {
	var info struct {
		Host struct {
			OS       string `json:"os"`
			Remote   *bool  `json:"serviceIsRemote"`
			Security struct {
				Rootless *bool `json:"rootless"`
			} `json:"security"`
		} `json:"host"`
	}
	if len(data) > 1<<20 || json.Unmarshal(data, &info) != nil || info.Host.OS != "linux" || info.Host.Remote == nil || *info.Host.Remote || info.Host.Security.Rootless == nil || !*info.Host.Security.Rootless {
		return errors.New("selected Podman engine is not a verified native rootless Linux authority")
	}
	return nil
}

// MachineState represents the observed state of a Podman machine, as reported
// by the machine observation contract of the selected engine (the JSON
// documents of `podman machine list`/`podman machine inspect`).
type MachineState struct {
	Name     string `json:"Name"`
	Running  bool   `json:"Running"`
	Owner    string `json:"Owner"`
	Endpoint string `json:"Endpoint"`
	Socket   string `json:"Socket"`
	Rootful  bool   `json:"Rootful"`
	Shared   bool   `json:"Shared"`
}

// MachineEndpointBinding is the expected machine endpoint of the selected
// Podman machine. The Podman provider accepts a machine endpoint only when
// the observed machine matches this binding: the selected machine identity,
// its ownership, its connection endpoint and its API socket.
type MachineEndpointBinding struct {
	MachineName string
	Owner       string
	Endpoint    string
	Socket      string
}

// machineEndpointCapability names the typed capability that every machine
// endpoint rejection reports.
const machineEndpointCapability = "machine.endpoint.validate"

func machineEndpointUnsupported(cause, remediation, nextAction string) error {
	return hostplatform.NewUnsupported(machineEndpointCapability, cause, remediation, nextAction)
}

// ValidateMachineEndpoint checks an observed machine state against the
// expected endpoint binding. It is the acceptance point of the provider
// machine endpoint check: a missing or divergent machine identity, endpoint
// or socket, an unknown or mismatched owner, a stopped machine and unsafe
// rootful or shared machines all fail with typed *hostplatform.Unsupported
// diagnostics that carry a remediation and a next action.
func ValidateMachineEndpoint(state *MachineState, expected MachineEndpointBinding) error {
	if state == nil {
		return machineEndpointUnsupported(
			"machine state is nil",
			"observe the machine states of the selected engine before validating its endpoint",
			"run the machine observation again and inspect the engine output",
		)
	}
	name := strings.TrimSpace(state.Name)
	if name == "" {
		return machineEndpointUnsupported(
			"machine state has no name",
			"observe a machine state that identifies the selected machine",
			"run the machine observation again and inspect the engine output",
		)
	}
	expectedName := strings.TrimSpace(expected.MachineName)
	if expectedName == "" {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q has no selected binding", name),
			"select the machine endpoint before validating it",
			"bind the Podman Target to one machine and retry",
		)
	}
	if name != expectedName {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q does not match the selected machine %q", name, expectedName),
			"observe the machine the selected binding names",
			"verify the selected machine and retry",
		)
	}
	if !state.Running {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q is not running", name),
			"run podman machine start, then retry the endpoint validation",
			"run podman machine start; then verify the machine status",
		)
	}
	actualOwner := strings.TrimSpace(state.Owner)
	expectedOwner := strings.TrimSpace(expected.Owner)
	if actualOwner == "" {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q has unknown ownership", name),
			"observe a machine state that reports its owner",
			"verify the machine was created by the selected local user",
		)
	}
	if expectedOwner == "" {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q has no selected ownership", name),
			"select the machine owner before validating its endpoint",
			"bind the Podman Target to the owning user and retry",
		)
	}
	if !strings.EqualFold(actualOwner, expectedOwner) {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q is owned by %q instead of the selected owner %q", name, actualOwner, expectedOwner),
			"verify the machine belongs to the selected local user",
			"remove the foreign machine or select the machine owned by this user",
		)
	}
	actualEndpoint := strings.TrimSpace(state.Endpoint)
	expectedEndpoint := strings.TrimSpace(expected.Endpoint)
	if actualEndpoint == "" {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q has no endpoint", name),
			"observe a machine state that reports its connection endpoint",
			"inspect the machine with podman machine inspect and retry",
		)
	}
	if expectedEndpoint == "" {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q has no selected endpoint", name),
			"select the machine endpoint before validating it",
			"bind the Podman Target to the machine endpoint and retry",
		)
	}
	if actualEndpoint != expectedEndpoint {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q endpoint %q does not match the selected endpoint %q", name, actualEndpoint, expectedEndpoint),
			"verify the connection endpoint of the selected Target",
			"rebind the Podman Target to the machine endpoint and retry",
		)
	}
	actualSocket := strings.TrimSpace(state.Socket)
	expectedSocket := strings.TrimSpace(expected.Socket)
	if actualSocket == "" {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q has no socket", name),
			"observe a machine state that reports its API socket",
			"inspect the machine with podman machine inspect and retry",
		)
	}
	if expectedSocket == "" {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q has no selected socket", name),
			"select the machine socket before validating its endpoint",
			"bind the Podman Target to the machine socket and retry",
		)
	}
	if actualSocket != expectedSocket {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q socket %q does not match the selected socket %q", name, actualSocket, expectedSocket),
			"verify the API socket of the selected Target",
			"rebind the Podman Target to the machine socket and retry",
		)
	}
	if state.Rootful {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q runs a rootful engine", name),
			"do not accept a privileged machine endpoint as the local runtime authority",
			"select a rootless machine or recreate the machine without root access",
		)
	}
	if state.Shared {
		return machineEndpointUnsupported(
			fmt.Sprintf("machine %q shares its socket", name),
			"do not accept a shared machine socket as the local runtime authority",
			"select a private machine or disable socket sharing and retry",
		)
	}
	return nil
}

// ParseMachineStates parses the JSON document of the selected engine's machine
// observation contract (`podman machine list --format json` or
// `podman machine inspect`). It accepts a JSON array of machine objects and a
// single inspected machine object. An empty array is a valid observation of
// an engine without machines.
func ParseMachineStates(data []byte) ([]MachineState, error) {
	var states []MachineState
	// Try to unmarshal as a single object first (podman machine inspect single)
	if err := json.Unmarshal(data, &states); err == nil {
		return states, nil
	}

	// Try as a single object
	var single MachineState
	if err := json.Unmarshal(data, &single); err != nil {
		return nil, fmt.Errorf("failed to parse machine state JSON: %w", err)
	}
	return []MachineState{single}, nil
}

// machineStateObserver observes the machine states of the selected engine.
// The production observer runs the engine machine observation contract;
// conformance fixtures inject recorded states so the real machine endpoint
// validation runs without a live VM.
type machineStateObserver func(ctx context.Context) ([]MachineState, error)

// observeMachineStates runs the selected engine's machine observation command
// with the same native CLI selection and environment as the engine authority
// check, and parses its document with ParseMachineStates.
func observeMachineStates(ctx context.Context) ([]MachineState, error) {
	path, err := exec.LookPath("podman")
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, path, "machine", "list", "--format", "json")
	cmd.Env = runtimeCommandEnv(path)
	data, err := cmd.Output()
	if err != nil {
		return nil, errors.New("selected Podman engine machine list could not be observed")
	}
	return ParseMachineStates(data)
}

// localMachineOwner derives the expected machine owner from the local user
// home, mirroring the owner the engine authority check already trusts.
func localMachineOwner() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Base(home), nil
}

// verifyLocalMachineEndpointAuthority is the machine endpoint acceptance
// point of the provider authority path.
func verifyLocalMachineEndpointAuthority(ctx context.Context) error {
	return verifyObservedMachineEndpoints(ctx, observeMachineStates, localMachineOwner)
}

// verifyObservedMachineEndpoints validates every machine the selected engine
// reports against the verified local user: each machine must be attributable,
// running, owned by that user and expose a safe, present endpoint and socket.
// An engine without machines is accepted on the native engine authority
// alone. Every rejection is a typed *hostplatform.Unsupported diagnostic.
func verifyObservedMachineEndpoints(ctx context.Context, observe machineStateObserver, owner func() (string, error)) error {
	states, err := observe(ctx)
	if err != nil {
		return machineEndpointUnsupported(
			"machine observation failed: "+err.Error(),
			"observe the machine states of the selected engine before validating its endpoint",
			"verify the selected Target's engine and its machine support, then retry",
		)
	}
	expectedOwner, err := owner()
	if err != nil {
		return machineEndpointUnsupported(
			"machine owner could not be determined: "+err.Error(),
			"determine the local user that owns the selected engine before validating its endpoint",
			"verify the local account and retry",
		)
	}
	for i := range states {
		binding := MachineEndpointBinding{
			MachineName: states[i].Name,
			Owner:       expectedOwner,
			Endpoint:    states[i].Endpoint,
			Socket:      states[i].Socket,
		}
		if err := ValidateMachineEndpoint(&states[i], binding); err != nil {
			return err
		}
	}
	return nil
}
