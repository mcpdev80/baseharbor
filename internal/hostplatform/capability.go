package hostplatform

import (
	"fmt"
)

// Capability represents a single capability that may be supported or unsupported.
//
// Each capability has a name, support status, and optional cause/remediation
// information when unsupported.
type Capability struct {
	// Name uniquely identifies this capability (e.g., "browser.open", "truststore.validate").
	Name string

	// Supported indicates whether this capability is available.
	Supported bool

	// Cause explains why the capability is unsupported (when Supported is false).
	Cause string

	// Remediation provides guidance on how to enable the capability.
	Remediation string

	// NextAction suggests what the caller should do next.
	NextAction string
}

// Unsupported is a typed result indicating a capability is not available.
//
// It carries structured information about why something failed and what
// can be done about it.
type Unsupported struct {
	// CapabilityName is the name of the unsupported capability.
	CapabilityName string

	// Cause explains the root cause of the failure.
	Cause string

	// Remediation provides actionable steps to resolve the issue.
	Remediation string

	// NextAction suggests an immediate next step for the caller.
	NextAction string
}

// Error implements the error interface for Unsupported.
func (u *Unsupported) Error() string {
	return fmt.Sprintf("capability %s unsupported: %s", u.CapabilityName, u.Cause)
}

// ToCapability converts an Unsupported result to a Capability struct.
func (u *Unsupported) ToCapability() Capability {
	return Capability{
		Name:        u.CapabilityName,
		Supported:   false,
		Cause:       u.Cause,
		Remediation: u.Remediation,
		NextAction:  u.NextAction,
	}
}

// NewUnsupported creates a new Unsupported result with the given details.
func NewUnsupported(capabilityName, cause, remediation, nextAction string) *Unsupported {
	return &Unsupported{
		CapabilityName: capabilityName,
		Cause:          cause,
		Remediation:    remediation,
		NextAction:     nextAction,
	}
}
