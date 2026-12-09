package metrics

import (
	"context"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
)

// Round-4 producer cells (card 0428-265). These prove the witness producer
// derives each backend's provenance from an injectable resolver seam, exactly
// as persesBackendAnswersStatusWithProbe drives its probe seam, and that it
// fails closed in both directions: a positive source proves the backend, an
// absent or denied source (or any error) leaves every backend unproven.

// TestPersesBackendWitnessProducerPositiveSourceProvesProven drives the producer
// with an injectable resolver that reports a materialized, authorized source for
// every backend and asserts each backend's OWN field becomes true — and only its
// own, never inferred from another backend.
func TestPersesBackendWitnessProducerPositiveSourceProvesProven(t *testing.T) {
	m := persesPrometheusDatasourceManifest()
	for _, cell := range []struct {
		backend    string
		proven     bool
		wantProven bool
	}{
		{"prometheus", true, true},
		{"prometheus", false, false},
		{"loki", true, true},
		{"loki", false, false},
		{"tempo", true, true},
		{"tempo", false, false},
	} {
		t.Run(cell.backend, func(t *testing.T) {
			resolver := func(_ context.Context, _ application.Manifest) (bool, bool, bool, error) {
				switch cell.backend {
				case "prometheus":
					return cell.proven, false, false, nil
				case "loki":
					return false, cell.proven, false, nil
				case "tempo":
					return false, false, cell.proven, nil
				}
				return false, false, false, nil
			}
			witness := persesBackendSignalWitnessFromRuntimeWithResolver(t.Context(), m, resolver)
			switch cell.backend {
			case "prometheus":
				if witness.PrometheusProven != cell.proven {
					t.Fatalf("prometheus proven = %v, want %v", witness.PrometheusProven, cell.proven)
				}
			case "loki":
				if witness.LokiProven != cell.proven {
					t.Fatalf("loki proven = %v, want %v", witness.LokiProven, cell.proven)
				}
			case "tempo":
				if witness.TempoProven != cell.proven {
					t.Fatalf("tempo proven = %v, want %v", witness.TempoProven, cell.proven)
				}
			}
			// No backend inherits another backend's verdict.
			if witness.PrometheusProven && witness.LokiProven && witness.TempoProven && (cell.backend != "prometheus" || !cell.proven) {
				t.Fatalf("witness over-claims: all fields set from a single %s resolver", cell.backend)
			}
		})
	}
}

// TestPersesBackendWitnessProducerFailClosedOnResolverError proves any resolver
// error leaves the witness fail-closed to the zero witness (every backend
// unproven), never a partial or fabricated provenance.
func TestPersesBackendWitnessProducerFailClosedOnResolverError(t *testing.T) {
	m := persesPrometheusDatasourceManifest()
	resolver := func(_ context.Context, _ application.Manifest) (bool, bool, bool, error) {
		return false, false, false, context.DeadlineExceeded
	}
	witness := persesBackendSignalWitnessFromRuntimeWithResolver(t.Context(), m, resolver)
	if witness != (PersesBackendSignalWitness{}) {
		t.Fatalf("a resolver error must fail closed to the zero witness, got %+v", witness)
	}
}

// TestPersesBackendWitnessProducerNilResolverIsZeroWitness proves a nil resolver
// is treated as no authoritative input and returns the zero witness unchanged.
func TestPersesBackendWitnessProducerNilResolverIsZeroWitness(t *testing.T) {
	m := persesPrometheusDatasourceManifest()
	witness := persesBackendSignalWitnessFromRuntimeWithResolver(t.Context(), m, nil)
	if witness != (PersesBackendSignalWitness{}) {
		t.Fatalf("a nil resolver must return the zero witness, got %+v", witness)
	}
}

// TestPersesBackendWitnessProducerUnselectedSurfaceIsZero proves an unselected
// Perses surface exposes neither witness: the production resolver returns the
// zero witness before any backend source is read.
func TestPersesBackendWitnessProducerUnselectedSurfaceIsZero(t *testing.T) {
	m := persesPrometheusDatasourceManifest()
	m.Services.Perses = false
	m.Services.ObservabilityManagementUI = false
	// The production resolver owns the unselected-surface gate, so exercise it
	// through the public entry point rather than a bypassing injected resolver.
	witness := PersesBackendSignalWitnessFromRuntime(t.Context(), m)
	if witness != (PersesBackendSignalWitness{}) {
		t.Fatalf("an unselected Perses surface must expose no witness, got %+v", witness)
	}
}

// TestPersesBackendWitnessProducerFromRuntimeReachesProductionResolver proves the
// public entry point PersesBackendSignalWitnessFromRuntime routes through the
// production resolver on a selected surface with no materialized provider: a
// fail-closed zero witness, never a partial or fabricated provenance. It also
// asserts the pinned release the production resolver guards on stays valid.
func TestPersesBackendWitnessProducerFromRuntimeReachesProductionResolver(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	m := persesPrometheusDatasourceManifest()
	// A selected surface with no materialized provider fails closed: the
	// production resolver reads each backend's source, finds none, and returns
	// the zero witness. Any backend claimed proven here would be fabricated.
	witness := PersesBackendSignalWitnessFromRuntime(t.Context(), m)
	if witness != (PersesBackendSignalWitness{}) {
		t.Fatalf("a selected surface with no materialized provider must fail closed to the zero witness, got %+v", witness)
	}
	// Sanity: the pinned release the production resolver guards on stays valid,
	// so the guard cannot be the reason a selected surface fails closed — the
	// zero witness is the absence of a materialized source, not a release gate.
	if err := capability.ValidatePersesRelease(capability.PersesDefaultRelease); err != nil {
		t.Fatalf("the pinned release must stay valid while the producer guard is live: %v", err)
	}
}
