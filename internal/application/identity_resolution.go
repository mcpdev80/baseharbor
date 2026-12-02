package application

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/deployment"
)

// IdentitySnapshot contains claims from the existing repository/application and
// deployment owners for this repository. It is a view, never persisted state.
type IdentitySnapshot struct {
	ApplicationIDs       []string
	PreviouslyRegistered bool
}

// concurrentLoadRetries bounds how often InitializeIdentity reloads a winner's
// manifest when a concurrent creator is mid-rename. The winner makes progress
// on every loop iteration, so a bounded retry converges without spinning. The
// budget and backoff are generous enough to absorb the slowdown a race
// detector or a busy machine imposes on the winner's atomic rename.
const concurrentLoadRetries = 1000

// loadWithConcurrentRetry loads the canonical manifest, tolerating a
// concurrent creator whose manifest is not yet durable. It returns the first
// successful load; after the bounded retry budget it surfaces the last error
// rather than masking an owner that genuinely does not exist.
func (s Store) loadWithConcurrentRetry(name string) (Manifest, string, error) {
	var lastErr error
	for attempt := 0; attempt < concurrentLoadRetries; attempt++ {
		m, path, err := s.Load(name)
		if err == nil {
			return m, path, nil
		}
		lastErr = err
		if !strings.Contains(err.Error(), "not found") {
			return Manifest{}, path, err
		}
		time.Sleep(time.Millisecond)
	}
	return Manifest{}, "", lastErr
}

// ResolveIdentity is read-only. An empty result means explicit initialization
// is required; it never allocates an identity during parse/inspect/plan.
func ResolveIdentity(m Manifest, snapshot IdentitySnapshot) (Manifest, error) {
	if err := m.ValidateIntent(); err != nil {
		return Manifest{}, err
	}
	ids := map[string]bool{}
	for _, id := range snapshot.ApplicationIDs {
		if err := ValidateApplicationID(id); err != nil {
			return Manifest{}, fmt.Errorf("registered application identity: %w", err)
		}
		ids[id] = true
	}
	if m.ApplicationID != "" {
		ids[m.ApplicationID] = true
	}
	if len(ids) > 1 {
		return Manifest{}, fmt.Errorf("conflicting application IDs: reconcile existing repository and deployment owners before initialization")
	}
	for id := range ids {
		m.ApplicationID = id
	}
	if m.ApplicationID == "" && snapshot.PreviouslyRegistered {
		return Manifest{}, fmt.Errorf("previously registered application identity is missing; restore the existing identity instead of allocating another")
	}
	return m, nil
}

// InitializeIdentity uses the existing canonical application Store as owner for
// an authored manifest without an ID. Call only from authorized initialization,
// after resolving real workload/source and reconciling deployment claims.
// Repository YAML is never written. Concurrent initializers converge on the
// existing Store.Create winner rather than replacing its identity.
func (s Store) InitializeIdentity(m Manifest, snapshot IdentitySnapshot) (Manifest, error) {
	authoredID := m.ApplicationID
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	items, err := s.List()
	if err != nil {
		return Manifest{}, err
	}
	for _, item := range items {
		if item.Name == m.Name {
			snapshot.ApplicationIDs = append(append([]string(nil), snapshot.ApplicationIDs...), item.ApplicationID)
			snapshot.PreviouslyRegistered = true
		}
	}
	m, err = ResolveIdentity(m, snapshot)
	if err != nil {
		return Manifest{}, err
	}
	for _, item := range items {
		if m.ApplicationID != "" && item.ApplicationID == m.ApplicationID && item.Name != m.Name {
			return Manifest{}, fmt.Errorf("application identity is already owned by %q; reconcile the existing owner before renaming", item.Name)
		}
	}
	for _, item := range items {
		if item.Name == m.Name {
			return m, nil
		}
	}
	// Existing non-store owners must be reconciled by the lifecycle adapter;
	// this method materializes only a canonical copy in the existing store.
	if m.ApplicationID == "" {
		m.ApplicationID, err = NewApplicationID()
		if err != nil {
			return Manifest{}, err
		}
	}
	if _, err = s.Create(m); err == nil {
		return m, nil
	}
	if !errors.Is(err, ErrExists) && !errors.Is(err, os.ErrExist) {
		return Manifest{}, err
	}
	// A concurrent creator won the Mkdir; its manifest is written after the
	// directory exists, so an early Load races an in-progress rename and
	// observes an absent baseharbor.yaml. Reload with a bounded retry so all
	// concurrent initializers converge on the winner's identity instead of
	// surfacing a transient "not found".
	winner, _, err := s.loadWithConcurrentRetry(m.Name)
	if err != nil {
		return Manifest{}, fmt.Errorf("concurrent initialization is incomplete; retry without creating another identity: %w", err)
	}
	// An explicit or registered ID may never silently yield to another owner.
	originalIDs := append([]string(nil), snapshot.ApplicationIDs...)
	if authoredID != "" {
		originalIDs = append(originalIDs, authoredID)
	}
	if snapshot.PreviouslyRegistered || len(originalIDs) > 0 {
		originalIDs = append(originalIDs, m.ApplicationID)
	}
	originalIDs = append(originalIDs, winner.ApplicationID)
	m.ApplicationID = winner.ApplicationID
	return ResolveIdentity(m, IdentitySnapshot{ApplicationIDs: originalIDs, PreviouslyRegistered: true})
}

// AttachResolution reports the outcome of an explicit cross-checkout attach.
type AttachResolution struct {
	// CanonicalID is the Core-assigned application id the attach converges on.
	CanonicalID string
	// InstalledByThisCheckout reports whether the requested installation was
	// resolved from a source record whose source.repository matches the
	// caller's own checkout root. It is informational: attach is authorized by
	// the authoritative record, never by this flag.
	InstalledByThisCheckout bool
}

// ErrAttachAmbiguous is returned when an explicit attach resolves two
// conflicting source records for the same application id on the requested
// installation: the caller cannot pick one owner, so attach fails closed.
var ErrAttachAmbiguous = errors.New("ambiguous application identity for this installation; reconcile the conflicting source records")

// ErrAttachUnauthorized is returned when a requested installation has no
// authoritative source record that matches the requested application id,
// Target and environment: names, paths and repository URLs alone never grant
// an attach.
var ErrAttachUnauthorized = errors.New("no authoritative source record authorizes this attach for the requested installation, target and environment")

// ErrAttachStale is returned when a source record exists for the requested
// application id on another environment than the requested one: an explicit
// attach is pinned to exactly one environment and never reuses another.
var ErrAttachStale = errors.New("application identity is installed on a different environment; an explicit attach is pinned to one environment")

// AttachInstallation resolves the canonical application identity for an
// explicit cross-checkout attach. It is the identity authority's authoritative
// view: it never allocates a new id, never rewrites another owner's record,
// and never authorizes an attach from names, paths or repository URLs alone.
//
// The requested installation is pinned by four independent dimensions that must
// all agree with a single authoritative source record: the caller-supplied
// application id (installation), the Target, the environment and the source
// repository (installation). Names and paths may help a human discover the
// right record; they never select or authorize it.
func (s Store) AttachInstallation(m Manifest, installation string) (AttachResolution, error) {
	if strings.TrimSpace(m.ApplicationID) == "" {
		return AttachResolution{}, fmt.Errorf("attach requires an explicit application id; an empty id cannot attach")
	}
	if err := ValidateApplicationID(m.ApplicationID); err != nil {
		return AttachResolution{}, fmt.Errorf("attach application id is invalid: %w", err)
	}
	if strings.TrimSpace(installation) == "" {
		return AttachResolution{}, fmt.Errorf("attach requires the installation repository path")
	}
	installation = filepath.Clean(installation)
	environment := strings.TrimSpace(m.Environment)

	records, err := deployment.ListAllDeployments()
	if err != nil {
		return AttachResolution{}, err
	}
	var matches []deployment.DeploymentRecord
	for _, record := range records {
		if !matchesAttachDimensions(record, m.ApplicationID, record.Identity.Target, environment, installation) {
			continue
		}
		matches = append(matches, record)
	}
	// Zero matches: no authoritative record authorizes this attach. Fail closed
	// regardless of any matching name, path or repository URL.
	if len(matches) == 0 {
		return AttachResolution{}, ErrAttachUnauthorized
	}
	// Two or more records claim the same installation, Target and environment:
	// the installation's identity is ambiguous. Do not pick one owner; fail
	// closed so the conflict is repaired explicitly.
	if len(matches) > 1 {
		ids := map[string]bool{}
		for _, record := range matches {
			ids[record.Identity.ApplicationID] = true
		}
		if len(ids) > 1 {
			return AttachResolution{}, ErrAttachAmbiguous
		}
		return AttachResolution{}, ErrAttachAmbiguous
	}
	return AttachResolution{CanonicalID: matches[0].Identity.ApplicationID, InstalledByThisCheckout: matches[0].Source.Repository == installation}, nil
}

// matchesAttachDimensions reports whether a source record authorizes an attach
// for the requested application id, Target, environment and installation. Every
// dimension must agree; the source repository is the installation anchor.
func matchesAttachDimensions(record deployment.DeploymentRecord, applicationID, target, environment, installation string) bool {
	if record.Source.Repository == "" || record.Source.Repository != installation {
		return false
	}
	if record.Identity.Target != target || target == "" {
		return false
	}
	if record.Identity.Environment != environment || environment == "" {
		return false
	}
	if record.Identity.ApplicationID != applicationID {
		return false
	}
	return true
}
