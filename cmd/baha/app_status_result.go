package main

import (
	"context"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/availability"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/devaccess"
	"github.com/mcpdev80/baseharbor/internal/devgateway"
	"github.com/mcpdev80/baseharbor/internal/identityprovider"
	metricsprovider "github.com/mcpdev80/baseharbor/internal/metrics"
	"github.com/mcpdev80/baseharbor/internal/objectstorage"
	"github.com/mcpdev80/baseharbor/internal/runtimebroker"
)

type runtimeArtifactObservation struct {
	Reference       string `json:"reference,omitempty"`
	ImageID         string `json:"image_id,omitempty"`
	Digest          string `json:"digest,omitempty"`
	ExpectedVersion string `json:"expected_version,omitempty"`
	Detail          string `json:"detail,omitempty"`
}

type applicationStatusResult struct {
	application.StatusResult
	ApplicationID   string                                       `json:"application_id"`
	DeploymentID    string                                       `json:"deployment_id"`
	TLS             *applicationTLSObservation                   `json:"tls,omitempty"`
	ServiceTLS      []application.BackendTLSLifecycleObservation `json:"service_tls,omitempty"`
	RuntimeArtifact *runtimeArtifactObservation                  `json:"runtime_artifact,omitempty"`
	RuntimeDocsURL  string                                       `json:"runtime_docs_url,omitempty"`
	ApplicationURLs []string                                     `json:"application_urls,omitempty"`
	ManagementUI    []application.ManagementUISurface            `json:"management_ui,omitempty"`
	OperatorAuth    operatorAuthObservation                      `json:"operator_auth"`
	Availability    []availability.NegotiationResult             `json:"availability,omitempty"`
	Perses          *capability.PersesStatus                     `json:"perses,omitempty"`
	// IdentityDashboardEligible is derived from a verified Perses surface and
	// the real, target-bound Keycloak metrics witness. Missing or unverified
	// evidence always leaves the identity dashboard unavailable.
	IdentityDashboardEligible bool                                                            `json:"identity_dashboard_eligible"`
	DatabaseDashboards        map[string]metricsprovider.PersesDashboardAvailabilityEntry     `json:"database_dashboards,omitempty"`
	HostContainersDashboards  map[string]metricsprovider.PersesHostDashboardAvailabilityEntry `json:"host_containers_dashboards,omitempty"`
	// PersesBackendWitness carries, per observability backend, the three-state
	// backend-witness (not_configured / configured_unverified / verified — the
	// canonical management-access vocabulary) so the operator sees which source
	// is green or red instead of a blanket "unavailable". It is declaration and
	// provenance truth: a "verified" verdict only ever follows a real, proven
	// backend answer, never a manifest flag. See befund-1.md.
	PersesBackendWitness []persesBackendSignalVerdict `json:"perses_backend_witness,omitempty"`
	// InfrastructureDashboards is the panel-inventory map that the r9 witness
	// commit (67658ef86) dropped from the struct and both setters. Card 0428-142
	// requires BOTH the backend witness above and this panel inventory in the
	// same result: the witness names which source is declared (not_configured /
	// configured_unverified / verified), the inventory names each infra panel
	// (cpu/memory/disk/network) with its verdict. Restoring the field and its
	// json-tag here keeps the contract that
	// TestBahaStatusInfrastructureDashboardsExposesEveryPanel asserts; the
	// producer is set below in both status paths.
	InfrastructureDashboards map[string]metricsprovider.PersesInfraDashboardAvailabilityEntry `json:"infrastructure_dashboards,omitempty"`
	// Versions is the unified version dimension of this deployment (card
	// 0428-062): the separated wanted/applied/observed cells from the delivered
	// read model plus the component rows with their source-model provenance.
	// VersionWarnings names why a dimension or row could not be answered.
	Versions        appStatusVersions `json:"versions"`
	VersionWarnings []string          `json:"version_warnings,omitempty"`

	tlsStatus     *applicationTLSStatus
	tlsErr        error
	serviceTLSErr error
}

// persesBackendSignal is the three-state witness vocabulary: it emits EXACTLY
// the canonical management-access states (docs/spec/management-access-v1.md,
// EN and DE) — not_configured / configured_unverified / verified — so one
// canonical spelling per state holds across every Perses status field. It names
// only what declaration and real provenance can decide: "verified" only ever
// follows a real, proven backend answer, never a manifest flag (a real backend
// probe for Loki/Tempo Verification=none, reference.go:133-134, :147-148, is
// card 0428-143, not this one).
type persesBackendSignal string

const (
	// persesBackendNotConfigured: the observability signal is absent from the manifest.
	persesBackendNotConfigured persesBackendSignal = "not_configured"
	// persesBackendConfiguredUnverified: the observability signal is declared in
	// the manifest (collected / exported), but the backend's own answer has not
	// been observed; reachability stays unverified (fail-closed).
	persesBackendConfiguredUnverified persesBackendSignal = "configured_unverified"
	// persesBackendVerified: declared AND a real backend answer is proven
	// present (reached AND matched). Never claimed from a manifest flag or the
	// static capability catalog alone.
	persesBackendVerified persesBackendSignal = "verified"
)

// persesBackendSignalVerdict is one backend's manifest-only witness.
type persesBackendSignalVerdict struct {
	Backend  string              `json:"backend"`
	SourceID string              `json:"source_id"`
	State    persesBackendSignal `json:"state"`
	Reason   string              `json:"reason,omitempty"`
}

// persesBackendSignalWitnessFromManifest derives the per-backend three-state
// witness from a real resolved backend signal, never from a manifest flag alone.
// Every backend answers from its OWN signal and its OWN reachability:
//   - Prometheus from the resolved host/provider-metrics observability signal
//     (ResolveHostDashboardSignalStatus): "supported" means declared AND the
//     backend's own signal resolved; otherwise the declared backend is
//     "configured_unverified" (declared but the backend's own answer is absent).
//   - Loki from its own logs-collection reachability, Tempo from its own
//     OTLP-traces reachability (metricsprovider.PersesBackendSignalWitness).
//
// The three states are the canonical management-access vocabulary and are
// fail-closed:
//   - "not_configured": the signal is absent from the manifest.
//   - "configured_unverified": the signal is declared but NOT resolved
//     reachable — the backend's own answer is absent. This is the real
//     emission path the card mandates; it is derived from the resolved signal,
//     never from a manifest selection flag.
//   - "verified": the signal is declared AND resolved reachable (reached AND
//     matched); the backend's own answer was observed.
//
// A "verified" verdict NEVER comes from a manifest flag or the static
// capability catalog (Loki/Tempo Verification=none, reference.go:133-134,
// :147-148, is card 0428-143, not this one). This is the single witness shared
// by the human `perses status` face and the machine `app status`
// host-containers JSON so the two faces never drift (card 0428-142).
func persesBackendSignalWitnessFromManifest(m application.Manifest, resolvedHostSignalStatus capability.ObservabilitySupportStatus, witness metricsprovider.PersesBackendSignalWitness) []persesBackendSignalVerdict {
	observabilitySelected := m.Services.ObservabilityManagementUI && m.Services.Perses
	if !observabilitySelected {
		return nil
	}
	var witnessVerdicts []persesBackendSignalVerdict
	// Prometheus (metrics): declared in the manifest, reachable only when the
	// resolved host/provider-metrics observability signal is supported AND a
	// real backend answer is proven. A positive "verified" must never be
	// claimed from the static capability catalog alone: the shipped reference
	// catalog marks metrics Verification=none (card 0428-143 makes no
	// verification assertion for that source), so a supported signal without a
	// non-empty Prometheus provenance is configured_unverified, not verified.
	// This is the (b) boundary CODEX-REVIEW r5 left pending.
	if application.HasMetricsSources(m) {
		if resolvedHostSignalStatus == capability.ObservabilitySupported && witness.PrometheusProven {
			witnessVerdicts = append(witnessVerdicts, persesBackendSignalVerdict{
				Backend:  "prometheus",
				SourceID: "metrics.sources",
				State:    persesBackendVerified,
				Reason:   "Prometheus metrics signal declared (metrics.sources) and a real Prometheus provider-metric answer is proven reachable; the resolved signal being supported with an empty witness is configured_unverified, not verified (card 0428-143 owns the non-empty witness)",
			})
		} else {
			witnessVerdicts = append(witnessVerdicts, persesBackendSignalVerdict{
				Backend:  "prometheus",
				SourceID: "metrics.sources",
				State:    persesBackendConfiguredUnverified,
				Reason:   "Prometheus metrics signal declared (metrics.sources) but the resolved host/provider-metrics observability signal is not proven reachable (no real Prometheus provider-metric answer); reachability stays configured_unverified",
			})
		}
	} else {
		witnessVerdicts = append(witnessVerdicts, persesBackendSignalVerdict{
			Backend:  "prometheus",
			SourceID: "metrics.sources",
			State:    persesBackendNotConfigured,
			Reason:   "no metrics source declared in the manifest; the prometheus/dashboard is not_configured",
		})
	}
	// Loki (logs): declared in the manifest, reachable only when the manifest's
	// own logs collection resolves and its backend answer is present.
	if application.HasLogsCollection(m) {
		if witness.LokiProven {
			witnessVerdicts = append(witnessVerdicts, persesBackendSignalVerdict{
				Backend:  "loki",
				SourceID: "logs.collect",
				State:    persesBackendVerified,
				Reason:   "Loki logs signal declared (logs.collect) and the Loki provider-log stream is reachable; a real health probe is card 0428-143, not a manifest flag",
			})
		} else {
			witnessVerdicts = append(witnessVerdicts, persesBackendSignalVerdict{
				Backend:  "loki",
				SourceID: "logs.collect",
				State:    persesBackendConfiguredUnverified,
				Reason:   "Loki logs signal declared (logs.collect) but no verified Loki provider-log stream signal is present; reachability stays configured_unverified",
			})
		}
	} else {
		witnessVerdicts = append(witnessVerdicts, persesBackendSignalVerdict{
			Backend:  "loki",
			SourceID: "logs.collect",
			State:    persesBackendNotConfigured,
			Reason:   "no logs collection declared in the manifest; the loki/dashboard is not_configured",
		})
	}
	// Tempo (traces): declared in the manifest, reachable only when the
	// manifest's own OTLP traces export resolves and its backend answer is
	// present.
	if application.HasOTLPTelemetry(m) {
		if witness.TempoProven {
			witnessVerdicts = append(witnessVerdicts, persesBackendSignalVerdict{
				Backend:  "tempo",
				SourceID: "telemetry.otlp",
				State:    persesBackendVerified,
				Reason:   "Tempo traces signal declared (telemetry.otlp) and the Tempo provider-trace signal is reachable; a real health probe is card 0428-143, not a manifest flag",
			})
		} else {
			witnessVerdicts = append(witnessVerdicts, persesBackendSignalVerdict{
				Backend:  "tempo",
				SourceID: "telemetry.otlp",
				State:    persesBackendConfiguredUnverified,
				Reason:   "Tempo traces signal declared (telemetry.otlp) but no verified Tempo provider-trace signal is present; reachability stays configured_unverified",
			})
		}
	} else {
		witnessVerdicts = append(witnessVerdicts, persesBackendSignalVerdict{
			Backend:  "tempo",
			SourceID: "telemetry.otlp",
			State:    persesBackendNotConfigured,
			Reason:   "no OTLP traces export declared in the manifest; the tempo/dashboard is not_configured",
		})
	}
	return witnessVerdicts
}

func canonicalDevelopmentManagementSurfaces(resolved resolvedApplication, surfaces []application.ManagementUISurface) []application.ManagementUISurface {
	result := append([]application.ManagementUISurface(nil), surfaces...)
	for i := range result {
		var host string
		var err error
		service := result[i].Service
		if service == "rabbitmq" || strings.HasPrefix(service, "rabbitmq-") || service == "mongodb" || strings.HasPrefix(service, "mongodb-") {
			host, err = devaccess.ApplicationHost(resolved.Target.Name, resolved.Manifest.Name, service)
		} else {
			switch service {
			case "sql":
				placement, placementErr := application.ResolveProviderPlacement(resolved.Manifest, capability.ProviderPostgreSQL)
				if placementErr != nil {
					continue
				}
				if placement.Scope == capability.ScopeShared {
					host, err = devaccess.SharedHost(resolved.Target.Name, "pgadmin")
				} else {
					host, err = devaccess.ApplicationHost(resolved.Target.Name, resolved.Manifest.Name, "pgadmin")
				}
			case "cache", "key-value":
				placement, placementErr := application.ResolveProviderPlacement(resolved.Manifest, capability.ProviderValkey)
				if placementErr != nil {
					continue
				}
				if placement.Scope == capability.ScopeShared {
					host, err = devaccess.SharedHost(resolved.Target.Name, "cache")
				} else {
					host, err = devaccess.ApplicationHost(resolved.Target.Name, resolved.Manifest.Name, "cache")
				}
			case "object-storage":
				placement, placementErr := application.ResolveProviderPlacement(resolved.Manifest, capability.ProviderSeaweedFS)
				if placementErr != nil {
					continue
				}
				if placement.Scope == capability.ScopeShared {
					host, err = devaccess.SharedHost(resolved.Target.Name, "storage")
				} else if placement.Scope == capability.ScopeApplication {
					host, err = devaccess.ApplicationHost(resolved.Target.Name, resolved.Manifest.Name, "storage")
				}
			case "secrets":
				host, err = devaccess.SharedHost(resolved.Target.Name, "openbao")
			case "identity", "identity-login":
				placement, placementErr := application.ResolveProviderPlacement(resolved.Manifest, capability.ProviderKeycloak)
				if placementErr != nil {
					continue
				}
				if placement.Scope == capability.ScopeShared {
					host, err = devaccess.SharedHost(resolved.Target.Name, "identity")
				} else if placement.Scope == capability.ScopeApplication {
					host, err = devaccess.ApplicationHost(resolved.Target.Name, resolved.Manifest.Name, "identity")
				}
			case "identity-admin":
				placement, placementErr := application.ResolveProviderPlacement(resolved.Manifest, capability.ProviderKeycloak)
				if placementErr != nil {
					continue
				}
				if placement.Scope == capability.ScopeShared {
					host, err = devaccess.SharedHost(resolved.Target.Name, "identity-admin")
				} else if placement.Scope == capability.ScopeApplication {
					host, err = devaccess.ApplicationHost(resolved.Target.Name, resolved.Manifest.Name, "identity-admin")
				}
			case "observability":
				placement, placementErr := metricsprovider.PlacementForAt(resolved.TargetStateRoot, resolved.Target.Name, resolved.Manifest)
				if placementErr != nil {
					continue
				}
				if placement.Scope == capability.ScopeShared {
					host, err = devaccess.SharedHost(resolved.Target.Name, "prometheus")
				} else if placement.Scope == capability.ScopeApplication {
					host, err = devaccess.ApplicationHost(resolved.Target.Name, resolved.Manifest.Name, "prometheus")
				}
			default:
				continue
			}
		}
		if err == nil && strings.TrimSpace(host) != "" {
			result[i].URL = devgateway.URLForTarget(resolved.Target.Name, host)
		}
	}
	return result
}

// collectPersesStatusFaces derives BOTH Perses status faces of one status
// render from a SINGLE shared probe execution (card 0428-264).
//
// The Perses three-state contract is manifest-declaration truth, exposed on
// every status JSON — local AND remote-target faces — regardless of the
// applied/stopped/not_applied runtime face: not_configured |
// configured_unverified | verified. Pin validation alone can never map into
// verified — only the real per-target health probe can. This render does NOT
// call that probe itself: metricsprovider.PersesStatusFaces owns the one probe
// execution for the render, so no second probe path exists here and the two
// faces cannot drift.
//
// PersesStatusFaces runs its single per-panel probe exactly once for the
// resolved manifest and derives BOTH perses.status and the
// infrastructure_dashboards availability map from that one result, so a panel
// the status face counts as answered is available in infrastructure_dashboards,
// a missing panel is unavailable there, and a partial panel gap keeps
// perses.status at configured_unverified instead of hiding the gap behind a
// "verified" render. The probe runs against the manifest's selected Perses
// surface and materialized Prometheus sources: a target whose every panel
// answered promotes to verified (so the 0428-078 identity_dashboard_eligible=
// true case becomes reachable), a partial gap or a silent/not-probed target
// fails closed to configured_unverified.
func collectPersesStatusFaces(ctx context.Context, m application.Manifest) (*capability.PersesStatus, map[string]metricsprovider.PersesInfraDashboardAvailabilityEntry) {
	return metricsprovider.PersesStatusFaces(ctx, m)
}

func collectApplicationStatusResult(ctx context.Context, store application.Store, args []string) (applicationStatusResult, error) {
	result, err := collectApplicationStatus(ctx, store, args)
	if err != nil {
		return applicationStatusResult{}, err
	}
	resolved, err := resolveApplication(ctx, store, args, "status")
	if err != nil {
		return applicationStatusResult{}, err
	}
	// The two Perses status faces derive from ONE shared probe execution for this
	// resolved manifest (card 0428-264) — see collectPersesStatusFaces. Computed
	// before the remote-target early return below so remote-status --json also
	// carries both faces.
	persesStatus, infrastructureDashboardStatus := collectPersesStatusFaces(ctx, resolved.Manifest)
	witness := metricsprovider.PersesBackendSignalWitnessFromRuntime(ctx, resolved.Manifest)
	resolvedHostSignalStatus := capability.ResolveHostDashboardSignalStatus(
		resolved.Manifest.Services.ObservabilityManagementUI, resolved.Manifest.Services.Perses)
	// The identity witness carries a live Prometheus query, so this status run
	// resolves it EXACTLY ONCE and evaluates BOTH identity-derived faces — the
	// database_dashboards availability map and the identity_dashboard_eligible
	// gate — from that single instance (review PR #1855 MAJOR): two live queries
	// could observe a state change between them and report the two public
	// fields contradictorily.
	//
	// The witness resolves ONLY for a selected, verified Perses surface under an
	// authenticated operator (review PR #1855 MAJOR 2, card 0428-266): an
	// unselected surface (not_configured), an unverified status
	// (configured_unverified) or a context without a verified operator must
	// never trigger the witness's live Prometheus HTTP query. Every other shape
	// resolves the zero witness without any live HTTP.
	identityWitness := resolveIdentityDashboardWitnessForStatus(ctx, resolved, persesStatus)
	databaseDashboards := metricsprovider.PersesDashboardAvailabilityWithWitness(
		resolved.Manifest,
		resolved.TargetStateRoot,
		resolved.Target.Name,
		persesStatus,
		identityWitness,
	)
	earlyVersions, earlyVersionWarnings := collectAppStatusVersions(resolved)
	// The identity-keycloak dashboard is derived from the SAME verified Perses
	// three-state surface the probe above resolved AND the SAME witness instance
	// the availability map above used: eligible ONLY when Perses is verified AND
	// the real, target-bound Keycloak metric signal is non-forgeably available.
	// A caller-supplied status or a signal for another Target cannot make it
	// eligible (fail-closed). Wired into both the remote and local faces below
	// so remote-status --json and the host face never drift.
	identityDashboardEligible := metricsprovider.IdentityDashboardEligible(
		persesStatus,
		resolved.Manifest,
		identityWitness,
	)
	if hasRemoteApplicationTarget(resolved) {
		return withIdentityDashboardStatus(applicationStatusResult{StatusResult: result, ApplicationID: resolved.Manifest.ApplicationID,
			DeploymentID:       resolved.DeploymentIdentity.DeploymentID,
			OperatorAuth:       collectOperatorAuthObservation(ctx, resolved.Target.Name, resolved.Manifest.Environment),
			Perses:             persesStatus,
			DatabaseDashboards: databaseDashboards,
			HostContainersDashboards: metricsprovider.PersesHostDashboardAvailabilityWitnessed(
				resolvedHostSignalStatus, witness),
			PersesBackendWitness:     persesBackendSignalWitnessFromManifest(resolved.Manifest, resolvedHostSignalStatus, witness),
			InfrastructureDashboards: infrastructureDashboardStatus,
			Versions:                 earlyVersions,
			VersionWarnings:          earlyVersionWarnings}, identityDashboardEligible), nil
	}
	tlsStatus, tlsObservation, tlsErr := collectApplicationTLSObservation(resolved)
	if tlsErr != nil || (tlsObservation != nil && !tlsObservation.Healthy) {
		result.Ready = false
	}

	var serviceTLS []application.BackendTLSLifecycleObservation
	var serviceTLSErr error
	if result.State != "not_applied" {
		if files, filesErr := application.ExistingRuntimeFiles(resolved.Store, resolved.Manifest); filesErr == nil {
			serviceTLS, serviceTLSErr = application.InspectBackendTLSLifecycle(files, resolved.Manifest)
			if serviceTLSErr != nil || !serviceTLSLifecycleHealthy(serviceTLS) {
				result.Ready = false
			}
		}
	}

	var managementUI []application.ManagementUISurface
	if result.State != "not_applied" {
		if files, filesErr := application.ExistingRuntimeFiles(resolved.Store, resolved.Manifest); filesErr == nil {
			managementUI, _, _ = application.ApplicationManagementUISurfaces(resolved.Manifest, files)
		}
		if identityUI, identityErr := identityprovider.KeycloakManagementSurfaces(resolved.Manifest, resolved.TargetStateRoot, resolved.Target.Name); identityErr == nil {
			managementUI = append(managementUI, identityUI...)
		}
		if resolved.Manifest.Services.ObjectStorageManagementUI {
			if surface, surfaceErr := objectstorage.ManagementUISurfaceAt(resolved.TargetStateRoot, resolved.Target.Name); surfaceErr == nil {
				managementUI = append(managementUI, surface)
			}
		}
		if resolved.Manifest.Services.SecretsManagementUI {
			if platformFiles, platformErr := existingTargetRuntimeFiles(ctx); platformErr == nil {
				if surface, surfaceErr := openBaoManagementUISurface(platformFiles); surfaceErr == nil {
					managementUI = append(managementUI, surface)
				}
			}
		}
		if resolved.Manifest.Services.ObservabilityManagementUI {
			if surface, surfaceErr := metricsprovider.ManagementUISurfaceAt(resolved.TargetStateRoot, resolved.Target.Name, resolved.Manifest); surfaceErr == nil {
				managementUI = append(managementUI, surface)
			}
		}
		if devaccess.Enabled(resolved.Manifest.Environment) {
			managementUI = canonicalDevelopmentManagementSurfaces(resolved, managementUI)
		}
	}

	var availabilityResults []availability.NegotiationResult
	if runtimeProvider, runtimeErr := detectRuntimeForTarget(ctx, resolved.Target); runtimeErr == nil {
		resolution, availabilityErr := application.ResolveAvailability(resolved.Manifest, string(runtimeProvider.Kind()), runtimeProvider.Descriptor().Availability)
		availabilityResults = resolution.Results
		if availabilityErr != nil {
			result.Ready = false
		}
	} else if resolved.Manifest.HA {
		result.Ready = false
	}

	var runtimeArtifact *runtimeArtifactObservation
	var runtimeDocsURL string
	if application.RequiresRuntimeBroker(resolved.Manifest) && result.State != "not_applied" {
		if files, filesErr := application.ExistingRuntimeFiles(resolved.Store, resolved.Manifest); filesErr == nil {
			if brokerFiles, brokerErr := runtimebroker.Existing(files); brokerErr == nil {
				runtimeDocsURL = strings.TrimSpace(brokerFiles.DocsURL)
				if requiresDevelopmentGateway(resolved.Manifest) && runtimeDocsURL != "" {
					if host, hostErr := devaccess.ApplicationHost(resolved.Target.Name, resolved.Manifest.Name, "api"); hostErr == nil {
						runtimeDocsURL = devgateway.URLForTarget(resolved.Target.Name, host) + "/swagger/"
					}
				}
				runtimeArtifact = &runtimeArtifactObservation{
					Reference:       strings.TrimSpace(brokerFiles.Image),
					ExpectedVersion: strings.TrimSpace(version),
				}
				if runtimeProvider, runtimeErr := detectRuntimeForTarget(ctx, resolved.Target); runtimeErr == nil {
					identity, identityErr := runtimeProvider.ProjectServiceImageIdentity(ctx, runtimebroker.ProjectNameForRuntime(resolved.Manifest, files), runtimebroker.ServiceName)
					if identityErr != nil {
						runtimeArtifact.Detail = identityErr.Error()
					} else {
						runtimeArtifact.Reference = identity.Reference
						runtimeArtifact.ImageID = identity.ImageID
						runtimeArtifact.Digest = identity.Digest
					}
				} else {
					runtimeArtifact.Detail = runtimeErr.Error()
				}
			}
		}
	}
	versions, versionWarnings := collectAppStatusVersions(resolved)
	return withIdentityDashboardStatus(applicationStatusResult{
		StatusResult:       result,
		ApplicationID:      resolved.Manifest.ApplicationID,
		DeploymentID:       resolved.DeploymentIdentity.DeploymentID,
		OperatorAuth:       collectOperatorAuthObservation(ctx, resolved.Target.Name, resolved.Manifest.Environment),
		Availability:       availabilityResults,
		TLS:                tlsObservation,
		ServiceTLS:         serviceTLS,
		RuntimeArtifact:    runtimeArtifact,
		RuntimeDocsURL:     runtimeDocsURL,
		ApplicationURLs:    applicationAccessURLs(resolved, result.Ready),
		ManagementUI:       managementUI,
		Perses:             persesStatus,
		DatabaseDashboards: databaseDashboards,
		HostContainersDashboards: metricsprovider.PersesHostDashboardAvailabilityWitnessed(
			resolvedHostSignalStatus, witness),
		PersesBackendWitness:     persesBackendSignalWitnessFromManifest(resolved.Manifest, resolvedHostSignalStatus, witness),
		InfrastructureDashboards: infrastructureDashboardStatus,
		Versions:                 versions,
		VersionWarnings:          versionWarnings,
		tlsStatus:                tlsStatus,
		tlsErr:                   tlsErr,
		serviceTLSErr:            serviceTLSErr,
	}, identityDashboardEligible), nil
}

// withIdentityDashboardStatus sets the derived identity-keycloak dashboard
// eligibility on an applicationStatusResult. Eligible is the fail-closed
// predicate produced by metricsprovider.IdentityDashboardEligible from the
// status run's single identity witness: it is true only when the manifest
// declares a verified Perses management UI and the real, target-bound Keycloak
// metric signal is non-forgeably available. A caller-supplied status or a
// signal for another Target leaves it false.
func withIdentityDashboardStatus(result applicationStatusResult, eligible bool) applicationStatusResult {
	result.IdentityDashboardEligible = eligible
	return result
}

// resolveIdentityDashboardWitnessForStatus resolves the status run's single
// identity witness (review PR #1855 MAJOR/MAJOR-2). The witness carries a live
// Prometheus query, so it resolves ONLY when the manifest selects the
// observability management UI and Perses, the resolved Perses three-state
// surface is verified, and the context carries a verified operator principal —
// the same gate PersesStatusFaces applies before its own live probe. Every
// other shape returns the zero witness WITHOUT any live HTTP, so an
// unselected surface, an unverified status or an unauthorized caller never
// triggers the witness's Prometheus round trip.
func resolveIdentityDashboardWitnessForStatus(ctx context.Context, resolved resolvedApplication, persesStatus *capability.PersesStatus) capability.IdentitySelectionWitness {
	if !metricsprovider.IdentityDashboardWitnessAuthorizedForStatus(ctx, resolved.Manifest, persesStatus) {
		return capability.NewIdentitySelectionWitness(false, false, false, false)
	}
	return metricsprovider.IdentityDashboardSelectionWitness(
		ctx,
		resolved.Manifest,
		resolved.TargetStateRoot,
		resolved.Target.Name,
	)
}
