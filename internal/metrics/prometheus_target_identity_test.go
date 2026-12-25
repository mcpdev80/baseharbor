package metrics

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// This file pins the canonical disjoint application target-file identity
// (card 0429-066 / plan PR #632): exactly one application--<app>--<env>--<source>.json
// per exact application/environment/source, written by registration and by
// registry projection through the same derivation, selected by exactly the
// baseharbor-applications file_sd job, pruned only inside the owned rooms, and
// migrated from the legacy unprefixed duplicate only when proven owned.

func bindTargetForIdentityResult(t *testing.T, m application.Manifest, sourceName, service string, port int, path, scheme string) error {
	t.Helper()
	driver := NewDriver(nil, m, serviceissuer.New(t))
	resource := capability.Resource{
		Application: m.Name,
		Kind:        capability.Metrics,
		Name:        sourceName,
		Provider:    capability.ProviderPrometheus,
	}
	binding := capability.Binding{
		Resource: resource,
		Workload: "service/" + service,
		Metrics: &capability.MetricsBinding{
			Direction: "provide",
			Format:    "openmetrics",
			Service:   service,
			Scheme:    scheme,
			Port:      port,
			Path:      path,
		},
	}
	return driver.Bind(context.Background(), resource, binding)
}

func bindTargetForIdentity(t *testing.T, m application.Manifest, sourceName, service string, port int, path, scheme string) {
	t.Helper()
	if err := bindTargetForIdentityResult(t, m, sourceName, service, port, path, scheme); err != nil {
		t.Fatalf("bind %s/%s: %v", m.Name, sourceName, err)
	}
}

func registeredApplicationSourceFor(m application.Manifest, sourceName, service string, port int, path, scheme string) observability.MetricsSource {
	return observability.MetricsSource{
		ID:               observability.ApplicationMetricsSourceID(m.Name, m.Environment, sourceName),
		Provider:         capability.ProviderPrometheus,
		Class:            observability.SourceApplication,
		Scope:            capability.ScopeApplication,
		OwnerApplication: m.Name,
		Network:          application.MetricsProviderNetworkNameForNamespace(m, ""),
		Target:           net.JoinHostPort(application.MetricsTargetAliasFor(m.Name, m.Environment, service), strconv.Itoa(port)),
		Path:             path,
		Scheme:           scheme,
		Verification:     capability.ObservabilityVerifyBackend,
	}
}

func legacyTargetPayloadFor(applicationName, environment, sourceName, service string, port int, path, scheme string) []byte {
	group := []targetGroup{{
		Targets: []string{net.JoinHostPort(application.MetricsTargetAliasFor(applicationName, environment, service), strconv.Itoa(port))},
		Labels: map[string]string{
			"job":                       "baseharbor-applications",
			"baseharbor_application":    applicationName,
			"baseharbor_environment":    environment,
			"baseharbor_service":        service,
			"baseharbor_source":         sourceName,
			"baseharbor_source_class":   string(observability.SourceApplication),
			"baseharbor_metrics_path":   path,
			"baseharbor_metrics_scheme": scheme,
		},
	}}
	data, err := json.MarshalIndent(group, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(data, '\n')
}

func setupTargetIdentityProvider(t *testing.T) {
	t.Helper()
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv(application.MetricsEnabledEnv, "true")
	if _, err := EnsureProviderFiles(context.Background(), serviceissuer.New(t), application.Manifest{Name: "demo", Environment: "dev"}); err != nil {
		t.Fatal(err)
	}
}

func seedTargetFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func targetIdentityManifest(name, environment string) application.Manifest {
	m := application.New(name, environment, false, false, false)
	m.Services.SQL = false
	return application.WithWorkloadComponents(m, "api")
}

// TestTargetIdentityRegistrationAndProjectionConvergeToOneCanonicalFile proves
// that registration (realization.RegisterTarget) and registry projection
// (syncProviderTargets) write byte-identical canonical targets in both writer
// orders, that repeated registration/projection converge, and that the exact
// canonical labels, address, path and scheme are emitted with no legacy
// duplicate and no stray baseharbor_service label.
func TestTargetIdentityRegistrationAndProjectionConvergeToOneCanonicalFile(t *testing.T) {
	setupTargetIdentityProvider(t)
	alpha := targetIdentityManifest("alpha", "dev")
	alpha = application.WithMetricsSource(alpha, "application", "api", 8080, "/metrics")
	bindTargetForIdentity(t, alpha, "application", "api", 8080, "/metrics", "https")

	files, err := ExistingProviderFiles(alpha)
	if err != nil {
		t.Fatal(err)
	}
	canonicalName := targetFileName(alpha, "application")
	canonicalPath := filepath.Join(files.TargetsDir, canonicalName)
	if _, err := os.Stat(canonicalPath); err != nil {
		t.Fatalf("canonical target missing after registration: %v", err)
	}
	if _, err := os.Stat(filepath.Join(files.TargetsDir, targetFileNameFor("alpha", "dev", "application"))); !os.IsNotExist(err) {
		t.Fatalf("registration wrote a legacy duplicate target file: %v", err)
	}
	afterBind := fileDigest(t, canonicalPath)

	group := readSingleTargetGroup(t, files.TargetsDir, canonicalName)
	if len(group.Targets) != 1 || group.Targets[0] != application.MetricsTargetAlias(alpha, "api")+":8080" {
		t.Fatalf("canonical targets = %#v", group.Targets)
	}
	if group.Labels["job"] != "baseharbor-applications" ||
		group.Labels["baseharbor_application"] != "alpha" ||
		group.Labels["baseharbor_environment"] != "dev" ||
		group.Labels["baseharbor_source"] != "application" ||
		group.Labels["baseharbor_source_class"] != "application" ||
		group.Labels["baseharbor_metrics_path"] != "/metrics" ||
		group.Labels["baseharbor_metrics_scheme"] != "https" ||
		len(group.Labels) != 7 {
		t.Fatalf("canonical labels = %#v", group.Labels)
	}

	// Registration-then-projection: the same identity projected from the
	// registry must leave the canonical file byte-identical.
	alphaSource := registeredApplicationSourceFor(alpha, "application", "api", 8080, "/metrics", "https")
	if err := syncProviderTargets(files.TargetsDir, []observability.MetricsSource{alphaSource}); err != nil {
		t.Fatal(err)
	}
	if d := fileDigest(t, canonicalPath); d != afterBind {
		t.Fatalf("projection rewrote the registered canonical target (digest %q, want %q)", d, afterBind)
	}

	// Projection-then-registration: the reverse writer order converges onto the
	// same canonical file byte-identically and leaves no legacy duplicate.
	beta := targetIdentityManifest("beta", "dev")
	beta = application.WithMetricsSource(beta, "application", "api", 8081, "/metrics")
	betaSource := registeredApplicationSourceFor(beta, "application", "api", 8081, "/metrics", "https")
	if err := syncProviderTargets(files.TargetsDir, []observability.MetricsSource{betaSource}); err != nil {
		t.Fatal(err)
	}
	betaCanonical := filepath.Join(files.TargetsDir, targetFileName(beta, "application"))
	afterProjection := fileDigest(t, betaCanonical)
	bindTargetForIdentity(t, beta, "application", "api", 8081, "/metrics", "https")
	if d := fileDigest(t, betaCanonical); d != afterProjection {
		t.Fatalf("registration rewrote the projected canonical target (digest %q, want %q)", d, afterProjection)
	}
	if _, err := os.Stat(filepath.Join(files.TargetsDir, targetFileNameFor("beta", "dev", "application"))); !os.IsNotExist(err) {
		t.Fatalf("registration created a legacy duplicate for the projected identity: %v", err)
	}

	// Repeated registration/projection converge: digests stay stable and exactly
	// one canonical file exists per identity.
	for i := 0; i < 2; i++ {
		bindTargetForIdentity(t, alpha, "application", "api", 8080, "/metrics", "https")
		if err := syncProviderTargets(files.TargetsDir, []observability.MetricsSource{alphaSource, betaSource}); err != nil {
			t.Fatal(err)
		}
	}
	if d := fileDigest(t, canonicalPath); d != afterBind {
		t.Fatalf("repeated convergence changed the canonical target (digest %q, want %q)", d, afterBind)
	}
	if d := fileDigest(t, betaCanonical); d != afterProjection {
		t.Fatalf("repeated convergence changed the projected canonical target (digest %q, want %q)", d, afterProjection)
	}
	alphaCanonicalCount := 0
	for _, name := range listTargetJSONFiles(t, files.TargetsDir) {
		if name == canonicalName {
			alphaCanonicalCount++
		}
	}
	if alphaCanonicalCount != 1 {
		t.Fatalf("identity %q has %d canonical target files, want exactly 1", canonicalName, alphaCanonicalCount)
	}
}

// TestTargetIdentityLegacyDuplicateMigrationIsSafeAndIdempotent proves that a
// proven owned legacy duplicate is atomically migrated (canonical projected,
// legacy retired), that the migration is idempotent, and that a sibling
// application/environment plus every foreign-writer file survive untouched.
func TestTargetIdentityLegacyDuplicateMigrationIsSafeAndIdempotent(t *testing.T) {
	setupTargetIdentityProvider(t)
	alpha := targetIdentityManifest("alpha", "dev")
	alpha = application.WithMetricsSource(alpha, "application", "api", 8080, "/metrics")
	files, err := ExistingProviderFiles(alpha)
	if err != nil {
		t.Fatal(err)
	}
	legacyName := targetFileNameFor("alpha", "dev", "application")
	legacyPath := filepath.Join(files.TargetsDir, legacyName)
	seedTargetFile(t, files.TargetsDir, legacyName, legacyTargetPayloadFor("alpha", "dev", "application", "api", 8080, "/metrics", "https"))

	// Sibling application/environment and foreign writers own files that must
	// survive any migration.
	beta := targetIdentityManifest("beta", "dev")
	beta = application.WithMetricsSource(beta, "application", "api", 8081, "/metrics")
	betaSource := registeredApplicationSourceFor(beta, "application", "api", 8081, "/metrics", "https")
	if err := syncProviderTargets(files.TargetsDir, []observability.MetricsSource{betaSource}); err != nil {
		t.Fatal(err)
	}
	stageLegacyName := targetFileNameFor("alpha", "stage", "application")
	seedTargetFile(t, files.TargetsDir, stageLegacyName, legacyTargetPayloadFor("alpha", "stage", "application", "api", 8082, "/metrics", "https"))
	providerSource := observability.MetricsSource{
		ID:       "prometheus:demo-provider",
		Provider: capability.ProviderPrometheus,
		Class:    observability.SourceApplicationProvider,
		Target:   "demo-provider:9090",
		Path:     "/metrics",
	}
	if err := syncProviderTargets(files.TargetsDir, []observability.MetricsSource{providerSource}); err != nil {
		t.Fatal(err)
	}
	providerFileName := providerTargetFileName(providerSource)
	secureFileName := "provider-secure--" + providerSourceToken("prometheus:demo-secure") + ".json"
	seedTargetFile(t, files.TargetsDir, secureFileName, []byte("[{\"Targets\":[\"demo-secure:9091\"],\"Labels\":{\"job\":\"baseharbor-providers\"}}]\n"))
	seedTargetFile(t, files.TargetsDir, "runtime-owned.json", []byte("[{\"Targets\":[\"runtime:1\"],\"Labels\":{\"job\":\"runtime\"}}]\n"))
	seedTargetFile(t, files.TargetsDir, "foreign-notes.txt", []byte("not a target file\n"))

	betaCanonicalName := targetFileName(beta, "application")
	protected := map[string]string{
		betaCanonicalName: fileDigest(t, filepath.Join(files.TargetsDir, betaCanonicalName)),
		providerFileName:  fileDigest(t, filepath.Join(files.TargetsDir, providerFileName)),
		secureFileName:    fileDigest(t, filepath.Join(files.TargetsDir, secureFileName)),
	}
	stageLegacyDigest := fileDigest(t, filepath.Join(files.TargetsDir, stageLegacyName))

	bindTargetForIdentity(t, alpha, "application", "api", 8080, "/metrics", "https")

	canonicalName := targetFileName(alpha, "application")
	if _, err := os.Stat(filepath.Join(files.TargetsDir, canonicalName)); err != nil {
		t.Fatalf("canonical target missing after migration: %v", err)
	}
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("proven owned legacy duplicate survived migration: %v", err)
	}
	if d := fileDigest(t, filepath.Join(files.TargetsDir, stageLegacyName)); d != stageLegacyDigest {
		t.Fatalf("sibling environment legacy target was modified")
	}
	for name, want := range protected {
		if d := fileDigest(t, filepath.Join(files.TargetsDir, name)); d != want {
			t.Fatalf("foreign-writer file %s was modified (digest %q, want %q)", name, d, want)
		}
	}
	if _, err := os.Stat(filepath.Join(files.TargetsDir, "runtime-owned.json")); err != nil {
		t.Fatalf("runtime-owned file was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(files.TargetsDir, "foreign-notes.txt")); err != nil {
		t.Fatalf("foreign non-target file was removed: %v", err)
	}

	// Idempotent: a second registration of the same identity changes nothing.
	canonicalDigest := fileDigest(t, filepath.Join(files.TargetsDir, canonicalName))
	bindTargetForIdentity(t, alpha, "application", "api", 8080, "/metrics", "https")
	if d := fileDigest(t, filepath.Join(files.TargetsDir, canonicalName)); d != canonicalDigest {
		t.Fatalf("repeat registration changed the canonical target (digest %q, want %q)", d, canonicalDigest)
	}
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("repeat registration resurrected a legacy duplicate: %v", err)
	}
}

// TestTargetIdentityAmbiguousLegacySlotFailsClosed proves that an ambiguous,
// malformed, conflicting or symlinked file at the legacy slot fails the
// registration closed without modifying or removing anything, and that a
// legacy file owned by a different source identity is never touched.
func TestTargetIdentityAmbiguousLegacySlotFailsClosed(t *testing.T) {
	legacyName := targetFileNameFor("alpha", "dev", "application")
	cases := []struct {
		name string
		seed func(t *testing.T, dir string)
	}{
		{
			name: "malformed JSON",
			seed: func(t *testing.T, dir string) {
				seedTargetFile(t, dir, legacyName, []byte("{not valid json"))
			},
		},
		{
			name: "conflicting application label",
			seed: func(t *testing.T, dir string) {
				group := []targetGroup{{
					Targets: []string{application.MetricsTargetAliasFor("alpha", "dev", "api") + ":8080"},
					Labels: map[string]string{
						"job": "baseharbor-applications", "baseharbor_application": "other",
						"baseharbor_environment": "dev", "baseharbor_service": "api",
						"baseharbor_source": "application", "baseharbor_source_class": "application",
						"baseharbor_metrics_path": "/metrics", "baseharbor_metrics_scheme": "https",
					},
				}}
				data, err := json.MarshalIndent(group, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				seedTargetFile(t, dir, legacyName, append(data, '\n'))
			},
		},
		{
			name: "conflicting target address",
			seed: func(t *testing.T, dir string) {
				seedTargetFile(t, dir, legacyName, []byte("[{\"Targets\":[\"other-host:9999\"],\"Labels\":{\"baseharbor_application\":\"alpha\"}}]\n"))
			},
		},
		{
			name: "symlink at legacy slot",
			seed: func(t *testing.T, dir string) {
				seedTargetFile(t, dir, "elsewhere.json", []byte("[]\n"))
				if err := os.Symlink(filepath.Join(dir, "elsewhere.json"), filepath.Join(dir, legacyName)); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupTargetIdentityProvider(t)
			alpha := targetIdentityManifest("alpha", "dev")
			alpha = application.WithMetricsSource(alpha, "application", "api", 8080, "/metrics")
			files, err := ExistingProviderFiles(alpha)
			if err != nil {
				t.Fatal(err)
			}
			tc.seed(t, files.TargetsDir)
			before := fileDigest(t, filepath.Join(files.TargetsDir, legacyName))

			if err := bindTargetForIdentityResult(t, alpha, "application", "api", 8080, "/metrics", "https"); err == nil {
				t.Fatal("registration succeeded despite an ambiguous legacy slot")
			}
			if d := fileDigest(t, filepath.Join(files.TargetsDir, legacyName)); d != before {
				t.Fatalf("ambiguous legacy file was modified (digest %q, want %q)", d, before)
			}
			if _, err := os.Stat(filepath.Join(files.TargetsDir, targetFileName(alpha, "application"))); !os.IsNotExist(err) {
				t.Fatalf("canonical target was written despite the ambiguous legacy slot: %v", err)
			}
		})
	}

	// A legacy file owned by a different source identity is not this identity's
	// slot: registration succeeds and leaves it untouched.
	t.Run("unrelated legacy identity is preserved", func(t *testing.T) {
		setupTargetIdentityProvider(t)
		alpha := targetIdentityManifest("alpha", "dev")
		alpha = application.WithMetricsSource(alpha, "application", "api", 8080, "/metrics")
		files, err := ExistingProviderFiles(alpha)
		if err != nil {
			t.Fatal(err)
		}
		otherLegacy := targetFileNameFor("alpha", "dev", "other")
		seedTargetFile(t, files.TargetsDir, otherLegacy, legacyTargetPayloadFor("alpha", "dev", "other", "api", 8080, "/metrics", "https"))
		otherDigest := fileDigest(t, filepath.Join(files.TargetsDir, otherLegacy))

		bindTargetForIdentity(t, alpha, "application", "api", 8080, "/metrics", "https")

		if d := fileDigest(t, filepath.Join(files.TargetsDir, otherLegacy)); d != otherDigest {
			t.Fatalf("unrelated legacy target was modified (digest %q, want %q)", d, otherDigest)
		}
		if _, err := os.Stat(filepath.Join(files.TargetsDir, targetFileName(alpha, "application"))); err != nil {
			t.Fatalf("canonical target missing: %v", err)
		}
	})
}

// TestTargetIdentityReservedApplicationNamesStayDisjoint proves that valid
// application slugs that look like the provider family ("provider",
// "provider-secure", "application") land exactly in the application-- room,
// are selected exactly once by the baseharbor-applications job and never by a
// provider job, and that a real provider file keeps its own exclusive job.
func TestTargetIdentityReservedApplicationNamesStayDisjoint(t *testing.T) {
	setupTargetIdentityProvider(t)
	cfg := prometheusConfig(nil, false)
	for _, slug := range []string{"provider", "provider-secure", "application"} {
		m := targetIdentityManifest(slug, "dev")
		m = application.WithMetricsSource(m, "application", "api", 8080, "/metrics")
		bindTargetForIdentity(t, m, "application", "api", 8080, "/metrics", "https")

		files, err := ExistingProviderFiles(m)
		if err != nil {
			t.Fatal(err)
		}
		canonicalName := targetFileName(m, "application")
		if _, err := os.Stat(filepath.Join(files.TargetsDir, canonicalName)); err != nil {
			t.Fatalf("slug %q produced no canonical target: %v", slug, err)
		}
		if _, err := os.Stat(filepath.Join(files.TargetsDir, targetFileNameFor(slug, "dev", "application"))); !os.IsNotExist(err) {
			t.Fatalf("slug %q produced a legacy-form target file: %v", slug, err)
		}
		if !globSelects(t, cfg, "baseharbor-applications", canonicalName) {
			t.Fatalf("slug %q canonical target %q not selected by baseharbor-applications job", slug, canonicalName)
		}
		if globSelects(t, cfg, "baseharbor-providers", canonicalName) {
			t.Fatalf("slug %q canonical target %q selected by baseharbor-providers job (not disjoint)", slug, canonicalName)
		}
	}

	// A real provider file stays exclusively in the provider room.
	providerSource := observability.MetricsSource{
		ID:       "prometheus:reserved",
		Provider: capability.ProviderPrometheus,
		Class:    observability.SourceApplicationProvider,
		Target:   "reserved-api:9090",
		Path:     "/metrics",
	}
	providerFileName := providerTargetFileName(providerSource)
	if !globSelects(t, cfg, "baseharbor-providers", providerFileName) {
		t.Fatalf("provider file %q not selected by baseharbor-providers job", providerFileName)
	}
	if globSelects(t, cfg, "baseharbor-applications", providerFileName) {
		t.Fatalf("provider file %q selected by baseharbor-applications job (not disjoint)", providerFileName)
	}
}

// TestTargetIdentityTwoIsolatedApplicationsYieldExactlyTwoCanonicalTargets is
// the unit-level witness of the integration acceptance: two isolated
// applications registered and projected yield exactly two canonical target
// files — the count the real Docker run must observe.
func TestTargetIdentityTwoIsolatedApplicationsYieldExactlyTwoCanonicalTargets(t *testing.T) {
	setupTargetIdentityProvider(t)
	metricsAlpha := targetIdentityManifest("metrics-alpha", "test")
	metricsAlpha = application.WithMetricsSource(metricsAlpha, "application", "api", 8080, "/metrics")
	metricsBeta := targetIdentityManifest("metrics-beta", "test")
	metricsBeta = application.WithMetricsSource(metricsBeta, "application", "api", 8081, "/metrics")

	bindTargetForIdentity(t, metricsAlpha, "application", "api", 8080, "/metrics", "http")
	bindTargetForIdentity(t, metricsBeta, "application", "api", 8081, "/metrics", "http")

	files, err := ExistingProviderFiles(metricsAlpha)
	if err != nil {
		t.Fatal(err)
	}
	alphaSource := registeredApplicationSourceFor(metricsAlpha, "application", "api", 8080, "/metrics", "http")
	betaSource := registeredApplicationSourceFor(metricsBeta, "application", "api", 8081, "/metrics", "http")
	if err := syncProviderTargets(files.TargetsDir, []observability.MetricsSource{alphaSource, betaSource}); err != nil {
		t.Fatal(err)
	}

	want := map[string]bool{
		targetFileName(metricsAlpha, "application"): true,
		targetFileName(metricsBeta, "application"):  true,
	}
	names := listTargetJSONFiles(t, files.TargetsDir)
	if len(names) != 2 {
		t.Fatalf("target files = %v, want exactly two canonical targets", names)
	}
	for _, name := range names {
		if !want[name] {
			t.Fatalf("unexpected target file %q (exact disjoint identity violated)", name)
		}
	}
}

// TestTargetIdentityPruneRemovesOnlyOwnedTargets proves that desired-set
// retirement removes only files inside the two owned rooms of the pruned
// identity and never a sibling environment, a provider/provider-secure file,
// a runtime-owned file or the registry entry of another environment.
func TestTargetIdentityPruneRemovesOnlyOwnedTargets(t *testing.T) {
	setupTargetIdentityProvider(t)
	alphaDev := targetIdentityManifest("alpha", "dev")
	alphaDev = application.WithMetricsSource(alphaDev, "application", "api", 8080, "/metrics")
	alphaStage := targetIdentityManifest("alpha", "stage")
	alphaStage = application.WithMetricsSource(alphaStage, "application", "api", 8082, "/metrics")
	betaDev := targetIdentityManifest("beta", "dev")
	betaDev = application.WithMetricsSource(betaDev, "application", "api", 8081, "/metrics")

	bindTargetForIdentity(t, alphaDev, "application", "api", 8080, "/metrics", "https")
	bindTargetForIdentity(t, alphaStage, "application", "api", 8082, "/metrics", "https")
	bindTargetForIdentity(t, betaDev, "application", "api", 8081, "/metrics", "https")

	files, err := ExistingProviderFiles(alphaDev)
	if err != nil {
		t.Fatal(err)
	}
	// A proven owned legacy duplicate of the pruned identity converges away.
	legacyName := targetFileNameFor("alpha", "dev", "application")
	seedTargetFile(t, files.TargetsDir, legacyName, legacyTargetPayloadFor("alpha", "dev", "application", "api", 8080, "/metrics", "https"))

	// Foreign writers own files in the same directory.
	providerSource := observability.MetricsSource{
		ID:       "prometheus:prune-provider",
		Provider: capability.ProviderPrometheus,
		Class:    observability.SourceApplicationProvider,
		Target:   "prune-provider:9090",
		Path:     "/metrics",
	}
	if err := syncProviderTargets(files.TargetsDir, []observability.MetricsSource{providerSource}); err != nil {
		t.Fatal(err)
	}
	providerFileName := providerTargetFileName(providerSource)
	secureFileName := "provider-secure--" + providerSourceToken("prometheus:prune-secure") + ".json"
	seedTargetFile(t, files.TargetsDir, secureFileName, []byte("[{\"Targets\":[\"prune-secure:9091\"],\"Labels\":{\"job\":\"baseharbor-providers\"}}]\n"))
	seedTargetFile(t, files.TargetsDir, "runtime-owned.json", []byte("[{\"Targets\":[\"runtime:1\"],\"Labels\":{\"job\":\"runtime\"}}]\n"))

	alphaDevCanonical := targetFileName(alphaDev, "application")
	alphaStageCanonicalName := targetFileName(alphaStage, "application")
	betaCanonicalName := targetFileName(betaDev, "application")
	protected := map[string]string{
		alphaStageCanonicalName: fileDigest(t, filepath.Join(files.TargetsDir, alphaStageCanonicalName)),
		betaCanonicalName:       fileDigest(t, filepath.Join(files.TargetsDir, betaCanonicalName)),
		providerFileName:        fileDigest(t, filepath.Join(files.TargetsDir, providerFileName)),
		secureFileName:          fileDigest(t, filepath.Join(files.TargetsDir, secureFileName)),
	}

	if err := PruneApplicationTargets(alphaDev, nil); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(files.TargetsDir, alphaDevCanonical)); !os.IsNotExist(err) {
		t.Fatalf("pruned identity's canonical target survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(files.TargetsDir, legacyName)); !os.IsNotExist(err) {
		t.Fatalf("pruned identity's legacy duplicate survived retirement: %v", err)
	}
	for name, want := range protected {
		if d := fileDigest(t, filepath.Join(files.TargetsDir, name)); d != want {
			t.Fatalf("pruning alpha/dev modified unrelated file %s (digest %q, want %q)", name, d, want)
		}
	}
	if _, err := os.Stat(filepath.Join(files.TargetsDir, "runtime-owned.json")); err != nil {
		t.Fatalf("runtime-owned file was removed by prune: %v", err)
	}

	alphaSources, err := observability.ListApplicationMetrics(capability.ProviderPlacement{Scope: capability.ScopeApplication}, []string{"alpha"}, "dev")
	if err != nil || len(alphaSources) != 0 {
		t.Fatalf("alpha/dev registry entries after prune = %#v, err=%v", alphaSources, err)
	}
	stageSources, err := observability.ListApplicationMetrics(capability.ProviderPlacement{Scope: capability.ScopeApplication}, []string{"alpha"}, "stage")
	if err != nil || len(stageSources) != 1 {
		t.Fatalf("alpha/stage registry entries after prune = %#v, err=%v", stageSources, err)
	}
	betaSources, err := observability.ListApplicationMetrics(capability.ProviderPlacement{Scope: capability.ScopeApplication}, []string{"beta"}, "dev")
	if err != nil || len(betaSources) != 1 {
		t.Fatalf("beta/dev registry entries after prune = %#v, err=%v", betaSources, err)
	}
}
