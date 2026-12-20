package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	"github.com/mcpdev80/baseharbor/internal/coreupdate"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func TestParseSelfUpdateOptionsDefaultsToStable(t *testing.T) {
	opts, err := parseSelfUpdateOptions([]string{"--check"})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.Check || opts.Yes || opts.Channel != "stable" || opts.Version != "" {
		t.Fatalf("unexpected options: %#v", opts)
	}
	if _, err := parseSelfUpdateOptions([]string{"--check", "--version", "0.3.0", "--channel", "rc"}); err == nil {
		t.Fatal("expected exact version and channel to be mutually exclusive")
	}
	if _, err := parseSelfUpdateOptions([]string{"--check", "--yes"}); err == nil {
		t.Fatal("expected --check and --yes to be mutually exclusive")
	}

	mutation, err := parseSelfUpdateOptions([]string{"--yes", "--version", "0.3.0"})
	if err != nil {
		t.Fatal(err)
	}
	if mutation.Check || !mutation.Yes || mutation.Version != "0.3.0" {
		t.Fatalf("unexpected mutation options: %#v", mutation)
	}
}

func TestResolveSelfUpdateReleaseStableUsesLatestEndpoint(t *testing.T) {
	server := newReleaseTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/releases/latest" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		writeReleaseTestJSON(t, w, testRelease("v0.3.0", false))
	})
	defer server.Close()
	withReleaseTestServer(t, server)

	release, err := resolveSelfUpdateRelease(context.Background(), selfUpdateOptions{Check: true, Channel: "stable"})
	if err != nil {
		t.Fatal(err)
	}
	if release.TagName != "v0.3.0" || release.Prerelease {
		t.Fatalf("unexpected stable release: %#v", release)
	}
}

func TestResolveSelfUpdateReleaseRCRequiresExplicitChannel(t *testing.T) {
	server := newReleaseTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/releases" || r.URL.Query().Get("per_page") != "30" {
			t.Fatalf("unexpected request: %s", r.URL.String())
		}
		writeReleaseTestJSON(t, w, []baseHarborRelease{
			testRelease("v0.3.0", false),
			testRelease("v0.4.0-rc.2", true),
			testRelease("v0.4.0-rc.1", true),
		})
	})
	defer server.Close()
	withReleaseTestServer(t, server)

	release, err := resolveSelfUpdateRelease(context.Background(), selfUpdateOptions{Check: true, Channel: "rc"})
	if err != nil {
		t.Fatal(err)
	}
	if release.TagName != "v0.4.0-rc.2" || !release.Prerelease {
		t.Fatalf("unexpected rc release: %#v", release)
	}
}

func TestResolveSelfUpdateReleaseExactVersion(t *testing.T) {
	server := newReleaseTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/releases/tags/v0.3.0-rc.1" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		writeReleaseTestJSON(t, w, testRelease("v0.3.0-rc.1", true))
	})
	defer server.Close()
	withReleaseTestServer(t, server)

	release, err := resolveSelfUpdateRelease(context.Background(), selfUpdateOptions{Check: true, Channel: "stable", Version: "0.3.0-rc.1"})
	if err != nil {
		t.Fatal(err)
	}
	if release.TagName != "v0.3.0-rc.1" || !release.Prerelease {
		t.Fatalf("unexpected exact release: %#v", release)
	}
}

func TestInspectSelfUpdateReportsAssetAndRelation(t *testing.T) {
	server := newReleaseTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeReleaseTestJSON(t, w, testRelease("v0.3.0", false))
	})
	defer server.Close()
	withReleaseTestServer(t, server)

	check, err := inspectSelfUpdate(context.Background(), "0.2.0", selfUpdateOptions{Check: true, Channel: "stable"})
	if err != nil {
		t.Fatal(err)
	}
	wantAsset := fmt.Sprintf("baseharbor_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	if check.Target != "0.3.0" || check.Relation != "update-available" || check.AssetName != wantAsset || check.ChecksumsURL == "" {
		t.Fatalf("unexpected self-update check: %#v", check)
	}
}

func TestCompareReleaseVersions(t *testing.T) {
	cases := []struct {
		left  string
		right string
		want  int
	}{
		{"0.2.0", "0.3.0", -1},
		{"0.3.0", "0.3.0", 0},
		{"0.3.1", "0.3.0", 1},
		{"0.3.0-rc.1", "0.3.0", -1},
		{"0.3.0-rc.1", "0.3.0-rc.2", -1},
	}
	for _, tc := range cases {
		got, ok := compareReleaseVersions(tc.left, tc.right)
		if !ok || got != tc.want {
			t.Fatalf("compareReleaseVersions(%q, %q) = %d, %v; want %d, true", tc.left, tc.right, got, ok, tc.want)
		}
	}
}

func TestSelfUpdateSupportsLinuxAndDarwinPlatforms(t *testing.T) {
	// Test the extracted production code that validates platform support.
	// This exercises the actual isSelfUpdatePlatformSupported function used
	// by inspectSelfUpdate, not a simulated inline condition.
	testCases := []struct {
		goos   string
		goarch string
		wantOK bool
	}{
		{"linux", "amd64", true},
		{"linux", "arm64", true},
		{"darwin", "amd64", true},
		{"darwin", "arm64", true},
		{"windows", "amd64", false},
		{"linux", "386", false},
		{"darwin", "386", false},
	}

	for _, tc := range testCases {
		t.Run(fmt.Sprintf("%s/%s", tc.goos, tc.goarch), func(t *testing.T) {
			// Call the actual production function, not a simulated condition.
			isSupported := isSelfUpdatePlatformSupported(tc.goos, tc.goarch)
			if isSupported != tc.wantOK {
				t.Fatalf("platform %s/%s: got supported=%v, want %v", tc.goos, tc.goarch, isSupported, tc.wantOK)
			}
		})
	}
}

func TestSelfUpdateAssetNameForPlatform(t *testing.T) {
	// Verify asset name construction for all supported platforms.
	testCases := []struct {
		goos   string
		goarch string
		want   string
	}{
		{"linux", "amd64", "baseharbor_linux_amd64.tar.gz"},
		{"linux", "arm64", "baseharbor_linux_arm64.tar.gz"},
		{"darwin", "amd64", "baseharbor_darwin_amd64.tar.gz"},
		{"darwin", "arm64", "baseharbor_darwin_arm64.tar.gz"},
	}

	for _, tc := range testCases {
		t.Run(fmt.Sprintf("%s/%s", tc.goos, tc.goarch), func(t *testing.T) {
			got := selfUpdateAssetName(tc.goos, tc.goarch)
			if got != tc.want {
				t.Fatalf("selfUpdateAssetName(%q, %q) = %q, want %q", tc.goos, tc.goarch, got, tc.want)
			}
		})
	}
}

func TestResolveSelfUpdateAssetForPlatform(t *testing.T) {
	// Test asset resolution against a release containing multiple platform assets.
	release := baseHarborRelease{
		TagName: "v0.3.0",
		Assets: []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
			Digest             string `json:"digest"`
		}{
			{Name: "baseharbor_linux_amd64.tar.gz", BrowserDownloadURL: "https://example.invalid/linux-amd64.tar.gz", Digest: "sha256:linux-amd64"},
			{Name: "baseharbor_linux_arm64.tar.gz", BrowserDownloadURL: "https://example.invalid/linux-arm64.tar.gz", Digest: "sha256:linux-arm64"},
			{Name: "baseharbor_darwin_amd64.tar.gz", BrowserDownloadURL: "https://example.invalid/darwin-amd64.tar.gz", Digest: "sha256:darwin-amd64"},
			{Name: "baseharbor_darwin_arm64.tar.gz", BrowserDownloadURL: "https://example.invalid/darwin-arm64.tar.gz", Digest: "sha256:darwin-arm64"},
			{Name: "checksums.txt", BrowserDownloadURL: "https://example.invalid/checksums.txt", Digest: "sha256:checksums"},
		},
	}

	testCases := []struct {
		goos, goarch        string
		wantURL, wantDigest string
	}{
		{"linux", "amd64", "https://example.invalid/linux-amd64.tar.gz", "sha256:linux-amd64"},
		{"linux", "arm64", "https://example.invalid/linux-arm64.tar.gz", "sha256:linux-arm64"},
		{"darwin", "amd64", "https://example.invalid/darwin-amd64.tar.gz", "sha256:darwin-amd64"},
		{"darwin", "arm64", "https://example.invalid/darwin-arm64.tar.gz", "sha256:darwin-arm64"},
	}

	for _, tc := range testCases {
		t.Run(fmt.Sprintf("%s/%s", tc.goos, tc.goarch), func(t *testing.T) {
			assetURL, assetDigest, checksumsURL := resolveSelfUpdateAssetForPlatform(release, tc.goos, tc.goarch)
			if assetURL != tc.wantURL {
				t.Fatalf("assetURL = %q, want %q", assetURL, tc.wantURL)
			}
			if assetDigest != tc.wantDigest {
				t.Fatalf("assetDigest = %q, want %q", assetDigest, tc.wantDigest)
			}
			if checksumsURL != "https://example.invalid/checksums.txt" {
				t.Fatalf("checksumsURL = %q, want checksums.txt URL", checksumsURL)
			}
		})
	}

	// Test missing asset returns empty strings.
	assetURL, assetDigest, checksumsURL := resolveSelfUpdateAssetForPlatform(release, "windows", "amd64")
	if assetURL != "" || assetDigest != "" {
		t.Fatalf("unsupported platform should return empty asset info, got url=%q digest=%q", assetURL, assetDigest)
	}
	if checksumsURL == "" {
		t.Fatal("checksums.txt should still be resolved even for unsupported platform")
	}
}

func TestSelfUpdateCommandIsDiscoverableAndMutationRequiresConfirmation(t *testing.T) {
	child := registeredCLICommand(rootCommand(), []string{"system", "update"})
	if child == nil || child.Run == nil {
		t.Fatal("canonical system update command not discoverable")
	}
	if child.Usage != "baha system update [--check] [--yes] [--channel stable|rc | --version VERSION] [--recover]" {
		t.Fatalf("unexpected update usage: %s", child.Usage)
	}

	server := newReleaseTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeReleaseTestJSON(t, w, testRelease("v0.3.0", false))
	})
	defer server.Close()
	withReleaseTestServer(t, server)
	oldVersion := version
	version = "0.2.0"
	t.Cleanup(func() { version = oldVersion })

	var out strings.Builder
	err := child.Run(context.Background(), nil, &out, &out)
	if err == nil || !strings.Contains(err.Error(), "requires explicit confirmation") {
		t.Fatalf("expected explicit confirmation error, got %v", err)
	}
	if !strings.Contains(out.String(), "Available version: 0.3.0") || !strings.Contains(out.String(), "No changes were made.") {
		t.Fatalf("expected mutation preflight output, got %q", out.String())
	}
}

func newReleaseTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	return httptest.NewServer(handler)
}

func withReleaseTestServer(t *testing.T, server *httptest.Server) {
	t.Helper()
	oldBase := releaseAPIBase
	oldClient := releaseHTTPClient
	releaseAPIBase = server.URL
	releaseHTTPClient = server.Client()
	t.Cleanup(func() {
		releaseAPIBase = oldBase
		releaseHTTPClient = oldClient
	})
}

func writeReleaseTestJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Fatal(err)
	}
}

func testRelease(tag string, prerelease bool) baseHarborRelease {
	assetName := fmt.Sprintf("baseharbor_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	return baseHarborRelease{
		TagName:    tag,
		Name:       "BaseHarbor " + tag,
		Prerelease: prerelease,
		HTMLURL:    "https://example.invalid/releases/" + tag,
		Assets: []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
			Digest             string `json:"digest"`
		}{
			{Name: assetName, BrowserDownloadURL: "https://example.invalid/" + assetName, Digest: "sha256:abc"},
			{Name: "checksums.txt", BrowserDownloadURL: "https://example.invalid/checksums.txt", Digest: "sha256:def"},
		},
	}
}

func TestUpdateCheckCoreCatalogHasImmutableReferenceVersions(t *testing.T) {
	manifest, err := coreupdate.LoadRelease("0.4.24")
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Providers) != 3 || len(manifest.Backing) != 3 {
		t.Fatalf("release must declare three Core providers, both Keycloak SQL placements and Core HA Spilo backing: %+v", manifest)
	}
	check := selfUpdateCheck{CoreReconciliation: "unavailable", CoreExpected: manifest.Providers, CoreBacking: manifest.Backing}
	encoded, err := json.Marshal(check)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"core_expected"`) || !strings.Contains(string(encoded), `"core_backing"`) ||
		!strings.Contains(string(encoded), `"core_reconciliation":"unavailable"`) {
		t.Fatalf("structured update check omits immutable Core metadata: %s", encoded)
	}
}

type updateInventoryRuntime struct {
	bhruntime.RuntimeProvider
	images map[string]bhruntime.ImageIdentity
}

func (r updateInventoryRuntime) ProjectServiceImageIdentity(_ context.Context, project, service string) (bhruntime.ImageIdentity, error) {
	v, ok := r.images[project+"/"+service]
	if !ok {
		return bhruntime.ImageIdentity{}, fmt.Errorf("missing %s/%s", project, service)
	}
	return v, nil
}

func TestCoreUpdateCheckInspectsOwnedRunningProviderImages(t *testing.T) {
	namespace := "test-core-update"
	project := bhruntime.SharedProjectName(namespace)
	idProject := bhruntime.SharedProjectName(namespace + "-core")
	images := map[string]bhruntime.ImageIdentity{
		project + "/postgres-member-1": {Reference: "docker.io/library/postgres:18-alpine", Digest: "docker.io/library/postgres@sha256:" + strings.Repeat("a", 64)},
		project + "/openbao-member-1":  {Reference: "docker.io/openbao/openbao:2.7.0", Digest: "docker.io/openbao/openbao@sha256:" + strings.Repeat("b", 64)},
		idProject + "/keycloak-1":      {Reference: "quay.io/keycloak/keycloak:26.8.0", Digest: "quay.io/keycloak/keycloak@sha256:" + strings.Repeat("c", 64)},
	}
	images[idProject+"/keycloak-db"] = bhruntime.ImageIdentity{Reference: "docker.io/library/postgres:18-alpine", Digest: "sha256:" + strings.Repeat("d", 64)}
	state := coreinstallation.State{ID: "owned-core", Ready: true, Spec: coreinstallation.Spec{Target: namespace}}
	images[project+"/postgres-member-2"] = images[project+"/postgres-member-1"]
	images[project+"/postgres-member-3"] = images[project+"/postgres-member-1"]
	plan, err := inspectCoreRuntimePlan(context.Background(), "0.4.24", state, updateInventoryRuntime{images: images})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Deltas) != 4 {
		t.Fatalf("expected 4 Core and backing realizations, got %d", len(plan.Deltas))
	}
	for _, d := range plan.Deltas {
		if d.Installed.Owner != "baseharbor" || (d.Installed.Scope != "shared" && d.Installed.Scope != "backing") || !strings.HasPrefix(d.Installed.Digest, "sha256:") {
			t.Fatalf("unverified provider inventory %+v", d)
		}
	}
	assertPinnedKeycloakBackingNoChangeIdentity(t, state, images, plan)
	delete(images, idProject+"/keycloak-1")
	if _, err := inspectCoreRuntimePlan(context.Background(), "0.4.24", state, updateInventoryRuntime{images: images}); err == nil {
		t.Fatal("accepted incomplete Identity runtime inventory")
	}
}

func TestCoreHAUpdateCheckReportsSeparatePinnedSpiloBacking(t *testing.T) {
	state := coreinstallation.State{ID: "owned-ha", Ready: true, Spec: coreinstallation.Spec{Target: "test-core-update", HA: true}}
	project := bhruntime.SharedProjectName("test-core-update")
	identityProject := bhruntime.SharedProjectName("test-core-update-core")
	images := map[string]bhruntime.ImageIdentity{
		project + "/postgres-member-1":  {Reference: "ghcr.io/zalando/spilo-18:4.1-p2", Digest: "ghcr.io/zalando/spilo-18@sha256:" + strings.Repeat("a", 64)},
		project + "/openbao-member-1":   {Reference: "docker.io/openbao/openbao:2.7.0", Digest: "sha256:" + strings.Repeat("b", 64)},
		identityProject + "/keycloak-1": {Reference: "quay.io/keycloak/keycloak:26.8.0", Digest: "sha256:" + strings.Repeat("c", 64)},
	}
	images[project+"/postgres-member-2"] = images[project+"/postgres-member-1"]
	images[project+"/postgres-member-3"] = images[project+"/postgres-member-1"]
	images[project+"/openbao-member-2"] = images[project+"/openbao-member-1"]
	images[project+"/openbao-member-3"] = images[project+"/openbao-member-1"]
	images[identityProject+"/keycloak-2"] = images[identityProject+"/keycloak-1"]
	images[identityProject+"/keycloak-3"] = images[identityProject+"/keycloak-1"]
	images[identityProject+"/keycloak-db-member-1"] = bhruntime.ImageIdentity{Reference: "ghcr.io/zalando/spilo-18:4.1-p2", Digest: "sha256:" + strings.Repeat("a", 64)}
	images[identityProject+"/keycloak-db-member-2"] = images[identityProject+"/keycloak-db-member-1"]
	images[identityProject+"/keycloak-db-member-3"] = images[identityProject+"/keycloak-db-member-1"]
	plan, err := inspectCoreRuntimePlan(context.Background(), "0.4.24", state, updateInventoryRuntime{images: images})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Deltas) != 4 {
		t.Fatalf("expected Core SQL, OpenBao, Identity and Keycloak backing, got %d", len(plan.Deltas))
	}
	found := false
	for _, delta := range plan.Deltas {
		if delta.Installed.Scope != "backing" {
			continue
		}
		found = true
		if delta.Installed.Image != "ghcr.io/zalando/spilo-18:4.1-p2" || delta.Desired.Version != "18-spilo-4.1-p2" || delta.Classification != coreupdate.Unsupported {
			t.Fatalf("HA backing delta must fail closed on unverified pin: %+v", delta)
		}
	}
	if !found {
		t.Fatal("missing Spilo backing delta")
	}
	assertPinnedKeycloakBackingNoChangeIdentity(t, state, images, plan)
}

func assertPinnedKeycloakBackingNoChangeIdentity(t *testing.T, state coreinstallation.State, images map[string]bhruntime.ImageIdentity, plan coreupdate.Plan) {
	t.Helper()
	for _, delta := range plan.Deltas {
		if delta.Installed.Scope != "backing" {
			continue
		}
		project := bhruntime.SharedProjectName(state.Spec.Target + "-core")
		services := []string{delta.Installed.Instance}
		if state.Spec.HA {
			services = []string{"keycloak-db-member-1", "keycloak-db-member-2", "keycloak-db-member-3"}
		}
		for _, service := range services {
			images[project+"/"+service] = bhruntime.ImageIdentity{Reference: delta.Desired.Image, Digest: delta.Desired.Digest}
		}
	}
	pinned, err := inspectCoreRuntimePlan(t.Context(), "0.4.24", state, updateInventoryRuntime{images: images})
	if err != nil {
		t.Fatal(err)
	}
	for _, delta := range pinned.Deltas {
		if delta.Installed.Scope == "backing" && (delta.Classification != coreupdate.NoChange || delta.Installed.Image != delta.Desired.Image || delta.Installed.Digest != delta.Desired.Digest || delta.Installed.Version != delta.Desired.Version) {
			t.Fatalf("unchanged immutable Keycloak backing cannot satisfy native transaction invariant: %+v", delta)
		}
	}
}

func TestCoreInventoryRejectsIncompleteOwnedState(t *testing.T) {
	state := coreinstallation.State{ID: "owned", Ready: true, Spec: coreinstallation.Spec{Target: "core-test"}}
	project := bhruntime.SharedProjectName("core-test")
	runtime := updateInventoryRuntime{images: map[string]bhruntime.ImageIdentity{
		project + "/postgres-member-1": {Reference: "docker.io/library/postgres:18-alpine", Digest: "sha256:" + strings.Repeat("a", 64)},
		project + "/openbao-member-1":  {Reference: "docker.io/openbao/openbao:2.7.0", Digest: "sha256:" + strings.Repeat("b", 64)},
	}}
	if _, err := inspectCoreRuntimePlan(context.Background(), "0.4.24", state, runtime); err == nil {
		t.Fatal("accepted missing Identity image")
	}
	state.Spec.Target = ""
	if _, err := inspectCoreRuntimePlan(context.Background(), "0.4.24", state, runtime); err == nil {
		t.Fatal("accepted empty owning Target")
	}
}

func TestCoreHAInventoryRejectsImageDriftAndMissingPeers(t *testing.T) {
	state := coreinstallation.State{ID: "owned-ha", Ready: true, Spec: coreinstallation.Spec{Target: "test-core-update", HA: true}}
	project := bhruntime.SharedProjectName(state.Spec.Target)
	primary := bhruntime.ImageIdentity{Reference: "ghcr.io/zalando/spilo-18:4.1-p2", Digest: "sha256:" + strings.Repeat("a", 64)}
	images := map[string]bhruntime.ImageIdentity{project + "/postgres-member-1": primary, project + "/postgres-member-2": primary}
	if _, err := inspectCoreRuntimePlan(context.Background(), "0.4.24", state, updateInventoryRuntime{images: images}); err == nil || !strings.Contains(err.Error(), "postgres-member-3") {
		t.Fatalf("missing HA peer accepted: %v", err)
	}
	images[project+"/postgres-member-3"] = bhruntime.ImageIdentity{Reference: primary.Reference, Digest: "sha256:" + strings.Repeat("b", 64)}
	if _, err := inspectCoreRuntimePlan(context.Background(), "0.4.24", state, updateInventoryRuntime{images: images}); err == nil || !strings.Contains(err.Error(), "disagrees") {
		t.Fatalf("HA image drift accepted: %v", err)
	}
}
