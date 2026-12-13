package observability

import (
	"reflect"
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
// The two valid same-ID, same-kind provider rows are seeded independently of
// UpdateSignal through ReconcileProviderSignals, never through the writer
// under test. For every signal kind, both public entry points then apply the
// identical logical mutation of the updated provider's registration, each in
// its own isolated state directory: each call must succeed, the registry must
// carry exactly two records, the replaced target record and the unchanged
// foreign-provider record must each match as complete structs, and for
// metrics the complete stored record sets of both entry points must be equal.
// The test lives in its own file because registry_test.go is owned by other
// work in the 0428-189-194 sequence.
func TestUpdateSignalReplacementIsProviderScoped(t *testing.T) {
	const id = "shared:collector"
	const mutated = "provider-scoped-replacement"
	updated := capability.ProviderKind("provider-a")
	foreign := capability.ProviderKind("provider-b")
	owned := map[capability.ProviderKind]struct{}{updated: {}, foreign: {}}

	entries := []struct {
		kind SignalKind
		// apply drives one public entry point with the identical mutation of
		// the updated provider's registration.
		apply func(t *testing.T, seed, replacement SignalSource)
		// expected returns the complete registry the entry point must have
		// produced from the seed: the replacement record plus the untouched
		// foreign record.
		expected func(replacement, foreignRecord SignalSource) []SignalSource
	}{
		{
			kind: SignalMetrics,
			apply: func(t *testing.T, seed, replacement SignalSource) {
				// The Update adapter is one public entry point; it delegates
				// to UpdateSignal, so the provider-scoped replacement key
				// must hold on this path too.
				if err := Update(MetricsSource{
					ID: seed.ID, Provider: seed.Provider, Class: seed.Class,
					Scope: seed.Scope, Network: seed.Network, Target: replacement.Target,
					Path: seed.Path, Scheme: seed.Scheme, Security: seed.Security,
				}); err != nil {
					t.Fatalf("Update entry point: %v", err)
				}
			},
			expected: func(replacement, foreignRecord SignalSource) []SignalSource {
				// MetricsSource.signal() normalises the metrics scheme,
				// exactly like the seeded UpdateSignal path does, so both
				// entry points store the same complete record.
				stored := replacement
				stored.Scheme = "http"
				return []SignalSource{stored, foreignRecord}
			},
		},
		{
			kind: SignalLogs,
			apply: func(t *testing.T, seed, replacement SignalSource) {
				if err := UpdateSignal(replacement); err != nil {
					t.Fatalf("UpdateSignal entry point: %v", err)
				}
			},
			expected: func(replacement, foreignRecord SignalSource) []SignalSource {
				return []SignalSource{replacement, foreignRecord}
			},
		},
		{
			kind: SignalTraces,
			apply: func(t *testing.T, seed, replacement SignalSource) {
				if err := UpdateSignal(replacement); err != nil {
					t.Fatalf("UpdateSignal entry point: %v", err)
				}
			},
			expected: func(replacement, foreignRecord SignalSource) []SignalSource {
				return []SignalSource{replacement, foreignRecord}
			},
		},
	}

	for _, entry := range entries {
		t.Run(string(entry.kind), func(t *testing.T) {
			// seedRegistry lays down the two valid provider rows in a fresh
			// state directory, independently of the update writer under test,
			// and proves the seeded state before any mutation.
			seedRegistry := func(t *testing.T) (updatedSeed, foreignSeed SignalSource) {
				t.Helper()
				t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
				updatedSeed = providerScopedSeed(t, entry.kind, id, updated, "seed-updated-target")
				foreignSeed = providerScopedSeed(t, entry.kind, id, foreign, "seed-foreign-target")
				if err := ReconcileProviderSignals(id, owned, []SignalSource{updatedSeed, foreignSeed}); err != nil {
					t.Fatalf("seeding the two provider rows: %v", err)
				}
				rows := registeredSignals(t)
				if len(rows) != 2 {
					t.Fatalf("seeded registry carries %d rows, want exactly 2: %+v", len(rows), rows)
				}
				// Both rows share the id, and the canonical registry sort has no
				// provider tiebreak, so the seeded records are matched by their
				// full identity instead of by position.
				if !deepEqualRow(rows, updatedSeed) || !deepEqualRow(rows, foreignSeed) {
					t.Fatalf("seeded registry records drifted: %+v", rows)
				}
				return updatedSeed, foreignSeed
			}

			// runEntry applies the identical mutation of the updated
			// provider's registration through one public entry point in an
			// isolated state directory and returns the stored registry.
			runEntry := func(t *testing.T, apply func(t *testing.T, seed, replacement SignalSource)) []SignalSource {
				t.Helper()
				t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
				updatedSeed, foreignSeed := seedRegistry(t)
				replacement := updatedSeed
				replacement.Target = mutated
				apply(t, updatedSeed, replacement)

				rows := registeredSignals(t)
				if len(rows) != 2 {
					t.Fatalf("registry after mutation carries %d rows, want exactly 2: %+v", len(rows), rows)
				}
				want := entry.expected(replacement, foreignSeed)
				// The replaced target record and the unchanged foreign-provider
				// record must each survive as complete structs; the canonical
				// registry sort has no provider tiebreak for the shared id, so
				// they are matched by their full identity, not by position.
				if !deepEqualRow(rows, want[0]) {
					t.Fatalf("replaced target record drifted:\n got %+v\nwant %+v", rows, want[0])
				}
				if !deepEqualRow(rows, want[1]) {
					t.Fatalf("foreign-provider record changed:\n got %+v\nwant %+v", rows, want[1])
				}
				return rows
			}

			if entry.kind == SignalMetrics {
				// Metrics drives both public entry points with the identical
				// mutation and compares the complete stored record sets.
				adapterRows := runEntry(t, entry.apply)
				signalRows := runEntry(t, func(t *testing.T, seed, replacement SignalSource) {
					if err := UpdateSignal(replacement); err != nil {
						t.Fatalf("UpdateSignal entry point: %v", err)
					}
				})
				if !reflect.DeepEqual(adapterRows, signalRows) {
					t.Fatalf("Update and UpdateSignal stored different record sets:\n Update       %+v\n UpdateSignal %+v", adapterRows, signalRows)
				}
				return
			}
			runEntry(t, entry.apply)
		})
	}
}

// providerScopedSeed builds one valid same-ID, same-kind registration of one
// provider.
func providerScopedSeed(t *testing.T, kind SignalKind, id string, provider capability.ProviderKind, target string) SignalSource {
	t.Helper()
	source := SignalSource{
		ID: id, Kind: kind, Provider: provider,
		Class: SourcePlatformProvider, Scope: capability.ScopeShared,
		Target: target, Protocol: protocolForKind(kind),
	}
	if kind == SignalMetrics {
		source.Network = "shared-net"
		source.Path = "/metrics"
		source.Scheme = "http"
	}
	if err := source.Validate(); err != nil {
		t.Fatalf("seed source is invalid: %v", err)
	}
	return source
}

func protocolForKind(kind SignalKind) string {
	if kind == SignalMetrics {
		return "openmetrics"
	}
	return "otlp"
}

// deepEqualRow reports whether rows carries one record that is deeply equal
// to want. The registry's canonical sort orders by kind then id with no
// provider tiebreak, so records sharing an id are matched by identity rather
// than by position.
func deepEqualRow(rows []SignalSource, want SignalSource) bool {
	for _, row := range rows {
		if reflect.DeepEqual(row, want) {
			return true
		}
	}
	return false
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
