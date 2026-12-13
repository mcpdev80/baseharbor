package observability

import (
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
)

// TestUpdateSignalReplacementIsProviderScoped witnesses card 0428-193: the
// replacement key of UpdateSignal is the full identity ID, Provider and Kind,
// so updating one provider's signal never removes another provider's same-ID,
// same-kind registration. Registry IDs are only unique per provider (the
// PruneProviderSignals and ReconcileProviderSignals contracts say so
// explicitly), and the update entry points must honour the same scoping as
// their siblings.
//
// Both public entry points are driven with the identical mutation:
// UpdateSignal directly for logs/traces, and the Update adapter (which
// delegates to UpdateSignal) for metrics. The same-ID, same-kind rows of the
// two providers are seeded independently of the replacement path, then each
// entry point updates the (id, provider-a, kind) registration. Assertions read
// the registry back through the public surface: the updated provider's row is
// replaced exactly once, and the other provider's row survives verbatim.
//
// The test lives in its own file because registry_test.go is owned by other
// work in the 0428-189-194 sequence.
func TestUpdateSignalReplacementIsProviderScoped(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())

	const (
		id      = "shared:collector"
		mutated = "provider-scoped-replacement"
	)
	updated := capability.ProviderKind("provider-a")
	foreign := capability.ProviderKind("provider-b")

	// The seeded rows of both providers are laid down first, independently of
	// the replacement under test. Each kind runs in its own subtest with a
	// fresh state directory, so the seeds never interact with the replacement.
	kinds := []struct {
		kind     SignalKind
		protocol string
	}{
		{SignalMetrics, "openmetrics"},
		{SignalLogs, "otlp"},
		{SignalTraces, "otlp"},
	}
	for _, entry := range kinds {
		t.Run(string(entry.kind), func(t *testing.T) {
			t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())

			seed := func(provider capability.ProviderKind, target string) SignalSource {
				source := SignalSource{
					ID: id, Kind: entry.kind, Provider: provider,
					Class: SourcePlatformProvider, Scope: capability.ScopeShared,
					Target: target, Protocol: entry.protocol,
				}
				if entry.kind == SignalMetrics {
					source.Network = "shared-net"
					source.Path = "/metrics"
					source.Scheme = "http"
				}
				if err := UpdateSignal(source); err != nil {
					t.Fatalf("seeding %s signal: %v", provider, err)
				}
				return source
			}
			updatedSeed := seed(updated, "seed-updated-target")
			foreignSeed := seed(foreign, "seed-foreign-target")
			if updatedSeed.ID != id || updatedSeed.Provider != updated || updatedSeed.Kind != entry.kind {
				t.Fatalf("seed identity drifted: %+v", updatedSeed)
			}
			if foreignSeed.ID != id || foreignSeed.Provider != foreign || foreignSeed.Kind != entry.kind {
				t.Fatalf("foreign seed identity drifted: %+v", foreignSeed)
			}

			// Drive both public entry points with the identical mutation of
			// the updated provider's registration.
			replacement := updatedSeed
			replacement.Target = mutated
			if entry.kind == SignalMetrics {
				// The Update adapter is the second public entry point; it
				// delegates to UpdateSignal, so the same provider-scoped key
				// must hold on this path too.
				if err := Update(MetricsSource{
					ID: id, Provider: updated, Class: SourcePlatformProvider,
					Scope: capability.ScopeShared, Network: "shared-net",
					Target: mutated, Path: "/metrics", Scheme: "http",
				}); err != nil {
					t.Fatalf("Update entry point: %v", err)
				}
			} else {
				if err := UpdateSignal(replacement); err != nil {
					t.Fatalf("UpdateSignal entry point: %v", err)
				}
			}

			rows := registeredSignals(t)

			// The updated provider's registration is replaced exactly once:
			// exactly one row of (id, provider-a, kind) remains and it carries
			// the mutation, not the seed.
			var matches int
			for _, source := range rows {
				if source.ID == id && source.Provider == updated && source.Kind == entry.kind {
					matches++
					if source.Target != mutated {
						t.Fatalf("updated provider row target = %q, want %q", source.Target, mutated)
					}
				}
			}
			if matches != 1 {
				t.Fatalf("registry carries %d rows of (%s, %s, %s), want exactly 1", matches, id, updated, entry.kind)
			}

			// The other provider's same-ID, same-kind row survived verbatim:
			// still present, still carrying its seeded target.
			var foreignRows int
			for _, source := range rows {
				if source.ID == id && source.Provider == foreign && source.Kind == entry.kind {
					foreignRows++
					if source.Target != foreignSeed.Target {
						t.Fatalf("foreign provider row changed: target = %q, want %q", source.Target, foreignSeed.Target)
					}
				}
			}
			if foreignRows != 1 {
				t.Fatalf("registry carries %d rows of (%s, %s, %s), want exactly 1", foreignRows, id, foreign, entry.kind)
			}
		})
	}
}

// registeredSignals reads the registry back through the public surface for the
// regression assertions, rather than through an internal helper.
func registeredSignals(t *testing.T) []SignalSource {
	t.Helper()
	sources, err := ListAll()
	if err != nil {
		t.Fatal(err)
	}
	return sources
}
