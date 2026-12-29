package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/devaccess"
	"github.com/mcpdev80/baseharbor/internal/exposure"
)

// TestDevelopmentExposureRoutesExcludeInternalVisibility exercises the real
// canonical development gateway selection for HTTP exposures
// (applicationApplyExecution.addDevelopmentExposureRoutes -> exposure.Load).
//
// The shared gateway receives exactly the routes whose managed exposure state
// is published for public visibility. A route that the managed exposure owner
// published as internal stays out of the shared gateway selection, while its
// route definition and its published port stay owned by the exposure provider
// state that the selection read. Removing the internal-visibility filter in
// addDevelopmentExposureRoutes therefore fails this test: the internal route
// would appear as a canonical gateway route.
//
// The assertion stays limited to that selection boundary: it does not claim an
// HTTP-level isolation property that this unit path cannot observe.
func TestDevelopmentExposureRoutesExcludeInternalVisibility(t *testing.T) {
	const (
		target       = "docker-dev"
		appName      = "protected-exclusion"
		publicRoute  = "api"
		internalName = "metrics"
	)

	root := t.TempDir()
	store := application.Store{Root: filepath.Join(root, "apps"), Namespace: "local"}
	// The declared exposure intent is what makes this application require the
	// development gateway; the route source itself is the managed exposure state
	// written below, which the selection reads through exposure.Load.
	manifest := application.WithWorkloadComponents(
		application.WithHTTPExposure(application.New(appName, "dev", false, false, false),
			"api", "api", 8080, "http"), "api")
	manifest.Services.SQL = false
	files := application.RuntimeFilesFor(store, manifest)
	if err := os.MkdirAll(files.Dir, 0o700); err != nil {
		t.Fatal(err)
	}

	network := application.ApplicationExposureNetworkNameForProject(files.ResourceProject)
	if network == "" {
		t.Fatal("managed exposure network must be a concrete name")
	}
	providerFiles := exposure.FilesFor(files)
	if err := os.MkdirAll(providerFiles.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	routes := []exposure.Route{
		{Name: publicRoute, Service: "api", TargetPort: 8080, Protocol: "http",
			Visibility: "public", PublishedPort: 18080},
		{Name: internalName, Service: "metrics", TargetPort: 9090, Protocol: "http",
			Visibility: "internal", PublishedPort: 19090},
	}
	state := exposure.State{
		Version: 1, Project: exposure.ProjectNameForRuntime(manifest, files),
		Network: network, Host: "exposure-owner.baha.localhost", Routes: routes,
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(providerFiles.State, data, 0o600); err != nil {
		t.Fatal(err)
	}

	execution := applicationApplyExecution{manifest: manifest, files: files}
	plan := developmentRoutePlan{target: target, appOwner: "app/" + appName + "/dev"}
	if err := execution.addDevelopmentExposureRoutes(context.Background(), &plan); err != nil {
		t.Fatal(err)
	}

	publicHost, err := devaccess.ApplicationHost(target, appName, "api")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.appRoutes) != 1 {
		t.Fatalf("selected canonical routes = %#v, want exactly one public exposure route", plan.appRoutes)
	}
	route := plan.appRoutes[0]
	if route.Key != plan.appOwner+"/exposure/"+publicRoute {
		t.Errorf("route key = %q, want %q", route.Key, plan.appOwner+"/exposure/"+publicRoute)
	}
	if route.Host != publicHost {
		t.Errorf("route host = %q, want %q", route.Host, publicHost)
	}
	wantUpstream := developmentExposureUpstream(state.Project, publicRoute, "http", 8080)
	if route.Upstream != wantUpstream {
		t.Errorf("route upstream = %q, want %q", route.Upstream, wantUpstream)
	}
	if route.Network != network {
		t.Errorf("route network = %q, want %q", route.Network, network)
	}
	if route.TrustFile != "" || route.ServerName != "" {
		t.Errorf("HTTP route unexpectedly configured TLS trust: %#v", route)
	}
	for _, selected := range plan.appRoutes {
		if selected.Host != publicHost {
			t.Errorf("internal visibility route %q reached the shared gateway selection: %#v",
				internalName, selected)
		}
	}

	reloaded, reloadedFiles, err := exposure.Load(files)
	if err != nil {
		t.Fatal(err)
	}
	if reloadedFiles.State != providerFiles.State {
		t.Fatalf("selection read a different exposure state: %q != %q", reloadedFiles.State, providerFiles.State)
	}
	if len(reloaded.Routes) != len(routes) {
		t.Fatalf("managed exposure routes after selection = %#v, want the unchanged provider state", reloaded.Routes)
	}
	var internal *exposure.Route
	for i := range reloaded.Routes {
		if reloaded.Routes[i].Name == internalName {
			internal = &reloaded.Routes[i]
		}
	}
	if internal == nil {
		t.Fatalf("internal exposure route %q was lost from the provider state: %#v", internalName, reloaded.Routes)
	}
	if internal.Visibility != "internal" || internal.PublishedPort != 19090 ||
		internal.Service != "metrics" || internal.TargetPort != 9090 {
		t.Errorf("internal exposure route definition changed: %#v", *internal)
	}
	if reloaded.Network != network || reloaded.Project != state.Project {
		t.Errorf("managed exposure owner identity changed: project=%q network=%q", reloaded.Project, reloaded.Network)
	}
	// The gateway selection is a read: it must not rewrite the retained owner.
	current, err := os.ReadFile(providerFiles.State)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(current), `"visibility":"internal"`) {
		t.Errorf("selection rewrote the managed exposure state: %s", current)
	}
}
