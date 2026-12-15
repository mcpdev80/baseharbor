package logs_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/logs"
	"github.com/mcpdev80/baseharbor/internal/observability"
)

// The cells below are real assertions over the fail-closed view contract: the
// view layer never fabricates a Perses log view document for an unselected,
// unvalidated, or externally-owned Loki datasource, and its view carries a
// meaningful no-data replacement and a fail-closed "unverified" reachability.

// persesLogViewManifest returns a selected, pinned-surface manifest
// (observability management UI + Perses selected) with a Loki logs provider.
// Each test is isolated into its own temp state dir so fixtures never touch the
// shared filesystem (avoids the CI /tmp disk-quota contention).
func persesLogViewManifest(t *testing.T) application.Manifest {
	t.Helper()
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	m := application.New("perses-loki-demo", "dev", false, false, false)
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	m.Logs.Collect = []string{"application"}
	return m
}

// persesLogViewTestLogSource is a materialized, application-owned Loki log
// source.
func persesLogViewTestLogSource(id, owner, service string) observability.SignalSource {
	return observability.SignalSource{
		ID:                 id,
		Kind:               observability.SignalLogs,
		Provider:           capability.ProviderLoki,
		Class:              observability.SourceApplicationProvider,
		Scope:              capability.ScopeApplication,
		OwnerApplication:   owner,
		Network:            "bh-local-loki_default",
		Target:             observability.RuntimeTarget("bh-local-perses-loki-demo-dev", service),
		Protocol:           "syslog-rfc5424",
		SemanticConvention: service,
	}
}

// TestPersesLogViewNotSelectedFailsClosed asserts the fail-closed rule: without
// a selected Perses surface the view is not built, never fabricated.
func TestPersesLogViewNotSelectedFailsClosed(t *testing.T) {
	m := persesLogViewManifest(t)
	m.Services.Perses = false
	lokiMaterializeProvider(t, m, persesLogViewTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"))
	if _, err := logs.PersesLogViewNow(m); err == nil {
		t.Fatal("unselected Perses surface must fail closed, not fabricate a view")
	}
}

// TestPersesLogViewRejectsUnprovisionedLoki asserts that a selected Perses path
// with no provisioned Loki provider fails closed.
func TestPersesLogViewRejectsUnprovisionedLoki(t *testing.T) {
	m := persesLogViewManifest(t) // no provider materialized
	if _, err := logs.PersesLogViewNow(m); err == nil {
		t.Fatal("unprovisioned Loki path must fail closed, not fabricate a view")
	}
}

// TestPersesLogViewBuiltWhenSelected asserts the "configured" state when Perses
// is selected and the pinned release validates: a native Perses log view with
// exactly one scoped Log panel, a meaningful no-data replacement and a
// fail-closed "unverified" reachability.
func TestPersesLogViewBuiltWhenSelected(t *testing.T) {
	m := persesLogViewManifest(t)
	lokiMaterializeProvider(t, m, persesLogViewTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"))
	res, err := logs.PersesLogViewNow(m)
	if err != nil {
		t.Fatalf("selected Loki datasource should build a view: %v", err)
	}
	v := res.View
	if v.Kind != "view" {
		t.Fatalf("Perses log view kind = %q, want %q", v.Kind, "view")
	}
	if v.Owner != string(capability.ProviderLoki) {
		t.Fatalf("Perses log view owner = %q, want %q (real owner reference)", v.Owner, capability.ProviderLoki)
	}
	if v.DatasourceName != "loki" {
		t.Fatalf("Perses log view datasource = %q, want %q", v.DatasourceName, "loki")
	}
	if v.Reachability != logs.PersesLogViewUnverified {
		t.Fatalf("Perses log view reachability = %q, want %q (no real Loki query probe here)", v.Reachability, logs.PersesLogViewUnverified)
	}
	if len(v.Panels) != 1 {
		t.Fatalf("Perses log view panel count = %d, want exactly 1 scoped Log panel", len(v.Panels))
	}
	panel := v.Panels[0]
	if panel.Kind != logs.PersesLogPanelKind {
		t.Fatalf("Perses log panel kind = %q, want %q (native plugin, never a Grafana UI API)", panel.Kind, logs.PersesLogPanelKind)
	}
	if panel.DatasourceName != "loki" {
		t.Fatalf("Perses log panel datasource = %q, want %q", panel.DatasourceName, "loki")
	}
	if strings.TrimSpace(panel.Query) == "" {
		t.Fatal("Perses log panel must carry a scoped LogQL matcher")
	}
	if !strings.Contains(panel.Query, "perses-loki-demo") {
		t.Fatalf("Perses log panel matcher must be scoped by the owning application, got %q", panel.Query)
	}
	if strings.TrimSpace(panel.NoData) == "" {
		t.Fatal("Perses log panel must carry a meaningful no-data replacement, never a bare placeholder")
	}
}

// TestPersesLogViewNoDataIsMeaningful asserts the no-data replacement is a real
// human message, not an empty or placeholder string.
func TestPersesLogViewNoDataIsMeaningful(t *testing.T) {
	m := persesLogViewManifest(t)
	lokiMaterializeProvider(t, m, persesLogViewTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"))
	res, err := logs.PersesLogViewNow(m)
	if err != nil {
		t.Fatalf("selected Loki datasource should build a view: %v", err)
	}
	noData := res.View.Panels[0].NoData
	if !strings.Contains(strings.ToLower(noData), "no logs") {
		t.Fatalf("Perses log panel no-data = %q, want a meaningful 'no logs' message", noData)
	}
}

// TestPersesLogViewJSONDeterministic asserts the deterministic marshalling
// witness: two marshalling calls over the same view produce identical bytes.
func TestPersesLogViewJSONDeterministic(t *testing.T) {
	m := persesLogViewManifest(t)
	lokiMaterializeProvider(t, m, persesLogViewTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"))
	res, err := logs.PersesLogViewNow(m)
	if err != nil {
		t.Fatalf("selected Loki datasource should build a view: %v", err)
	}
	a, err := logs.PersesLogViewJSON(res.View)
	if err != nil {
		t.Fatal(err)
	}
	b, err := logs.PersesLogViewJSON(res.View)
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatal("Perses log view JSON marshalling is not deterministic")
	}
	if a[len(a)-1] != '\n' {
		t.Fatal("Perses log view JSON must end with a trailing newline")
	}
}

// TestPersesLogViewFailClosedErrorNamesDetail asserts the fail-closed error
// carries a concrete reason and the view is never fabricated.
func TestPersesLogViewFailClosedErrorNamesDetail(t *testing.T) {
	m := persesLogViewManifest(t)
	m.Services.Perses = false
	_, err := logs.PersesLogViewNow(m)
	var viewErr *logs.PersesLogViewError
	if !errors.As(err, &viewErr) {
		t.Fatalf("expected PersesLogViewError, got %T", err)
	}
	if strings.TrimSpace(viewErr.Detail) == "" {
		t.Fatal("PersesLogViewError must name the concrete fail-closed reason")
	}
}

// TestPersesLogViewKindIsNativeLogsPanel asserts the panel kind is the native
// logsPanel, never a Grafana UI API kind.
func TestPersesLogViewKindIsNativeLogsPanel(t *testing.T) {
	if logs.PersesLogPanelKind != "logsPanel" {
		t.Fatalf("perses log panel kind = %q, want the native logsPanel (never a Grafana UI API)", logs.PersesLogPanelKind)
	}
}

// TestPersesLogViewNamesLokiOwner names the real owner, not a capability claim:
// the view names the Loki provider kind as owner, never asserts a Logs
// capability of its own (Perses only visualises the backend data owner).
func TestPersesLogViewNamesLokiOwner(t *testing.T) {
	m := persesLogViewManifest(t)
	lokiMaterializeProvider(t, m, persesLogViewTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"))
	res, err := logs.PersesLogViewNow(m)
	if err != nil {
		t.Fatalf("selected Loki datasource should build a view: %v", err)
	}
	if res.View.Owner != string(capability.ProviderLoki) {
		t.Fatalf("perses log view owner = %q, want %q (the real observability owner, as an owner reference)", res.View.Owner, capability.ProviderLoki)
	}
}
