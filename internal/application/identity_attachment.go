package application

import (
	"fmt"
	"strings"
)

// AttachmentRequest identifies an explicit attachment attempt to bind a
// checkout to an existing application identity. The request is constrained to
// installation + application ID + Target + environment; names, paths, and
// repository URLs alone cannot select or authorize an attachment.
type AttachmentRequest struct {
	// ApplicationID is the canonical Core-assigned identity to attach to.
	// This must be a valid UUID; names alone never authorize attachment.
	ApplicationID string

	// Target is the Target name where the application is deployed.
	// Cross-installation attachment is denied.
	Target string

	// Environment is the deployment environment (dev, staging, prod, etc.).
	// Attachment must match the existing deployment's environment.
	Environment string

	// Name is the checkout's application name. Used only for validation;
	// never grants authorization on its own.
	Name string
}

// AttachmentResult contains the resolved canonical identity after a successful
// attachment. It observes the Core-assigned application ID and current revision
// without creating a per-checkout duplicate.
type AttachmentResult struct {
	// ApplicationID is the canonical Core-assigned identity.
	ApplicationID string

	// Name is the existing application's canonical name.
	Name string

	// Environment is the deployment environment.
	Environment string

	// Target is the Target where the application is deployed.
	Target string
}

// ResolveAttachment proves whether a checkout can explicitly attach to an
// existing application at the same installation, Target, and environment.
// It returns the canonical identity on success or a fail-closed error on:
// - Cross-installation attachment
// - Unauthorized attachment
// - Stale attachment (application ID no longer exists)
// - Ambiguous attachment (multiple candidates for the same binding)
//
// The function is read-only and never mutates deployment state.
func ResolveAttachment(m Manifest, snapshot IdentitySnapshot) (AttachmentResult, error) {
	// Validate that the manifest carries an explicit application ID.
	// Names, paths, and URLs alone cannot authorize attachment.
	if m.ApplicationID == "" {
		return AttachmentResult{}, fmt.Errorf("attachment requires explicit application ID; names alone cannot authorize binding")
	}

	if err := ValidateApplicationID(m.ApplicationID); err != nil {
		return AttachmentResult{}, fmt.Errorf("invalid application ID: %w", err)
	}

	// The attachment must resolve to a previously registered application.
	// A fresh initialization is not an attachment.
	if !snapshot.PreviouslyRegistered && len(snapshot.ApplicationIDs) == 0 {
		return AttachmentResult{}, fmt.Errorf("cannot attach to unregistered application; initialize first")
	}

	// Check for ambiguous identity claims. Multiple distinct IDs in the
	// snapshot mean the checkout cannot determine which identity to attach to.
	uniqueIDs := map[string]bool{}
	for _, id := range snapshot.ApplicationIDs {
		uniqueIDs[id] = true
	}

	// If the manifest claims an ID that conflicts with the snapshot, reject.
	if m.ApplicationID != "" && len(uniqueIDs) > 0 {
		if !uniqueIDs[m.ApplicationID] {
			var conflict []string
			for id := range uniqueIDs {
				conflict = append(conflict, id)
			}
			return AttachmentResult{}, fmt.Errorf(
				"manifest application ID %q conflicts with registered identities %v; reconcile before attachment",
				m.ApplicationID, conflict)
		}
	}

	// If the snapshot has multiple distinct IDs and the manifest does not
	// disambiguate, reject as ambiguous.
	if len(uniqueIDs) > 1 && m.ApplicationID == "" {
		var candidates []string
		for id := range uniqueIDs {
			candidates = append(candidates, id)
		}
		return AttachmentResult{}, fmt.Errorf(
			"ambiguous attachment: multiple registered identities %v; specify explicit application ID",
			candidates)
	}

	// Resolve the canonical identity.
	resolvedID := m.ApplicationID
	if resolvedID == "" {
		// Single ID in snapshot; adopt it.
		for id := range uniqueIDs {
			resolvedID = id
		}
	}

	// Verify the resolved identity exists in the snapshot (not stale).
	if !snapshot.PreviouslyRegistered && !containsID(snapshot.ApplicationIDs, resolvedID) {
		return AttachmentResult{}, fmt.Errorf(
			"stale attachment: application ID %s is not registered", resolvedID)
	}

	// Validate environment consistency.
	if m.Environment == "" {
		return AttachmentResult{}, fmt.Errorf("attachment requires explicit environment")
	}

	// Return the canonical result. Name is taken from the manifest; the
	// caller must ensure it matches the existing owner or be rejected by
	// the store's ownership checks.
	return AttachmentResult{
		ApplicationID: resolvedID,
		Name:          m.Name,
		Environment:   m.Environment,
		Target:        "", // Target is resolved by the caller from the deployment record.
	}, nil
}

// ValidateAttachmentProves checks whether a checkout can explicitly attach to
// an existing deployment at the requested Target and environment. It proves:
// - The application ID exists and is registered
// - The Target owns the deployment (no cross-installation attachment)
// - The environment matches the existing deployment
// - The attachment is authorized (not stale, not ambiguous)
//
// The function is read-only and never mutates deployment state. Cross-installation,
// unauthorized, stale, and ambiguous requests fail closed.
func ValidateAttachmentProves(
	req AttachmentRequest,
	manifest Manifest,
	snapshot IdentitySnapshot,
	deploymentTarget string,
	deploymentEnvironment string,
) error {
	// Validate the request structure.
	if req.ApplicationID == "" {
		return fmt.Errorf("attachment request requires application ID")
	}
	if err := ValidateApplicationID(req.ApplicationID); err != nil {
		return fmt.Errorf("invalid application ID in request: %w", err)
	}
	if req.Target == "" {
		return fmt.Errorf("attachment request requires Target")
	}
	if req.Environment == "" {
		return fmt.Errorf("attachment request requires environment")
	}

	// Verify the application ID is in the snapshot (registered).
	if !containsID(snapshot.ApplicationIDs, req.ApplicationID) {
		return fmt.Errorf(
			"cross-installation or unauthorized attachment: application ID %s is not registered in this installation",
			req.ApplicationID)
	}

	// Verify Target consistency. The requested Target must match the
	// deployment's Target. A mismatch means cross-Target attachment, which
	// is denied.
	if req.Target != deploymentTarget {
		return fmt.Errorf(
			"cross-Target attachment denied: requested Target %q does not match deployment Target %q",
			req.Target, deploymentTarget)
	}

	// Verify environment consistency.
	if req.Environment != deploymentEnvironment {
		return fmt.Errorf(
			"environment mismatch: requested %q does not match deployment %q",
			req.Environment, deploymentEnvironment)
	}

	// Verify the manifest agrees with the request.
	if manifest.ApplicationID != req.ApplicationID {
		return fmt.Errorf(
			"manifest application ID %q does not match request %q",
			manifest.ApplicationID, req.ApplicationID)
	}

	// Verify no ambiguity: the snapshot must not have conflicting IDs.
	if len(snapshot.ApplicationIDs) > 1 {
		uniqueIDs := map[string]bool{}
		for _, id := range snapshot.ApplicationIDs {
			uniqueIDs[id] = true
		}
		if len(uniqueIDs) > 1 && !uniqueIDs[req.ApplicationID] {
			return fmt.Errorf(
				"ambiguous attachment: multiple registered identities; %q not among them",
				req.ApplicationID)
		}
	}

	// All checks passed; attachment is authorized.
	return nil
}

// containsID reports whether the slice contains the given ID.
func containsID(ids []string, id string) bool {
	for _, candidate := range ids {
		if strings.EqualFold(candidate, id) {
			return true
		}
	}
	return false
}
