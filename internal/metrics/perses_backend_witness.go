package metrics

import (
	"context"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/logs"
)

// PersesBackendSignalWitnessProducer derives a PersesBackendSignalWitness from
// each backend's own materialized source of truth. It is the producer the CLI
// call sites (cmd/baha/app_status_result.go, cmd/baha/perses_lifecycle.go) pass
// instead of the empty literal PersesBackendSignalWitness{}: every CLI witness
// the surfaces consume is now derived, never fabricated.
//
// The producer derives ONE true field per backend from that backend's OWN
// materialized runtime owner — never from another backend's health, and never
// from the manifest selection flag alone:
//
//   - PrometheusProven: an authorized Prometheus metric source is registered in
//     the retained, owner-protected runtime-sources.json snapshot of the
//     materialized provider (the per-signal probe path already consumes it).
//   - LokiProven: an authorized Loki log source is materialized in the retained
//     baseharbor.loki-runtime-sources/v1 snapshot of the materialized provider.
//   - TempoProven: an authorized OTLP trace source carrying the baseharbor
//     .provider span attribute is registered on the materialized Tempo path.
//
// Fail-closed contract: any absent, denied, unmaterialized, or invalid state
// for a backend leaves that backend's field false (unproven). A positive
// "proven" therefore names a real, authorized source that was materialized, not
// a manifest declaration. The zero witness (all fields false) remains the
// correct answer whenever no authoritative input is supplied, so a producer
// that observes no source at all returns the zero witness unchanged.
//
// This is the producer side of card 0428-265; the per-backend shape and the
// fail-closed witness contract it feeds are owned by
// internal/metrics/perses_dashboards_hosts.go (0428-142).
type PersesBackendSignalWitnessProducer func(ctx context.Context, m application.Manifest) PersesBackendSignalWitness

// PersesBackendSignalWitnessFromRuntime derives the per-backend witness from the
// resolved manifest's real, materialized runtime owners. Production passes the
// real resolver; tests inject a scripted resolver so an answering target and a
// silent target both exercise this exact entry point and its fail-closed
// mapping. It never returns a backend as proven from a source that cannot
// assert one.
func PersesBackendSignalWitnessFromRuntime(ctx context.Context, m application.Manifest) PersesBackendSignalWitness {
	return persesBackendSignalWitnessFromRuntimeWithResolver(ctx, m, defaultPersesBackendWitnessResolver)
}

// persesBackendSignalWitnessFromRuntimeWithResolver is the resolver-injectable
// core of PersesBackendSignalWitnessFromRuntime. It reads each backend's OWN
// source of truth in isolation, so a backend whose source is missing, denied,
// or invalid stays unproven without shadowing another backend's verdict.
func persesBackendSignalWitnessFromRuntimeWithResolver(ctx context.Context, m application.Manifest, resolver persesBackendWitnessResolver) PersesBackendSignalWitness {
	witness := PersesBackendSignalWitness{}
	if resolver == nil {
		return witness
	}
	prometheusProven, lokiProven, tempoProven, err := resolver(ctx, m)
	if err != nil {
		return witness
	}
	witness.PrometheusProven = prometheusProven
	witness.LokiProven = lokiProven
	witness.TempoProven = tempoProven
	return witness
}

// persesBackendWitnessResolver reads each backend's own materialized source of
// truth and reports whether that backend has an authorized, proven source. A
// nil resolver or any error leaves every backend unproven (fail-closed); the
// three booleans are ANDed by the caller against the zero witness.
type persesBackendWitnessResolver func(ctx context.Context, m application.Manifest) (prometheusProven, lokiProven, tempoProven bool, err error)

// defaultPersesBackendWitnessResolver is the production resolver: it reads the
// retained, owner-protected runtime snapshots of the materialized provider for
// each backend. A missing, denied, or invalid snapshot for one backend is
// isolated to that backend's flag and never promoted to another backend.
func defaultPersesBackendWitnessResolver(_ context.Context, m application.Manifest) (bool, bool, bool, error) {
	if err := capability.ValidatePersesRelease(capability.PersesDefaultRelease); err != nil {
		return false, false, false, err
	}
	// Unselected surface exposes neither witness: the manifest gate of the
	// per-signal three-state contract.
	if !m.Services.ObservabilityManagementUI || !m.Services.Perses {
		return false, false, false, nil
	}
	return resolvePersesPrometheusSourceProven(m), resolvePersesLokiSourceProven(m), resolvePersesTempoSourceProven(m), nil
}

// resolvePersesPrometheusSourceProven reports whether the materialized
// Prometheus provider has at least one authorized metric source in its
// retained runtime-sources.json snapshot. Missing, denied, or invalid state
// fails closed to false.
func resolvePersesPrometheusSourceProven(m application.Manifest) bool {
	files, _, err := persesPrometheusDatasourceEndpoint(m)
	if err != nil {
		return false
	}
	policy, err := application.MetricsPolicy(m)
	if err != nil {
		return false
	}
	sources, err := persesPrometheusDatasourceSources(files, m, policy)
	if err != nil {
		return false
	}
	return len(sources) > 0
}

// resolvePersesLokiSourceProven reports whether the materialized Loki provider
// has at least one authorized log source in its retained
// baseharbor.loki-runtime-sources/v1 snapshot. Missing, denied, or invalid
// state fails closed to false.
func resolvePersesLokiSourceProven(m application.Manifest) bool {
	res, err := logs.BuildPersesLokiDatasource(m)
	if err != nil {
		return false
	}
	return res.SourceCount > 0
}

// resolvePersesTempoSourceProven reports whether the materialized Tempo path
// has at least one authorized OTLP trace source emitting the baseharbor
// .provider span attribute. Absent, externally-owned, unmaterialized, or
// denied state fails closed to false.
func resolvePersesTempoSourceProven(m application.Manifest) bool {
	_, _, err := persesTempoDatasourceSource(m)
	return err == nil
}
