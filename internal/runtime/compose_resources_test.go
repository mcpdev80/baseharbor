package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestNetworkHasActiveConsumers(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "docker active endpoints", err: errors.New("error while removing network: network demo has active endpoints"), want: true},
		{name: "podman in use", err: errors.New("network is being used by container 123"), want: true},
		{name: "connected containers", err: errors.New("network has connected containers"), want: true},
		{name: "unrelated runtime error", err: errors.New("permission denied"), want: false},
		{name: "nil", err: nil, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := networkHasActiveConsumers(tc.err); got != tc.want {
				t.Fatalf("networkHasActiveConsumers(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// scopedInventoryProject is the fixed Compose project name used by the scoped
// inventory fakes below.
const scopedInventoryProject = "bh-card-0429-test"

// fakeRuntimeEngine models the observable CLI differences between the real
// Docker and Podman runtimes that the scoped project inventory must tolerate.
// The missing-label rendering and the missing-object inspection errors mirror
// the verified behaviour of Docker 29.1.3 and rootless Podman 5.7.0: a missing
// label renders as "<no value>" under Docker and as an empty string under
// Podman, and a disappeared object makes the batched inspection exit non-zero
// with an engine-specific "no such ..." message.
type fakeRuntimeEngine struct {
	name         string
	missingLabel string
	exitCode     string
}

func dockerFakeEngine() fakeRuntimeEngine {
	return fakeRuntimeEngine{name: "docker", missingLabel: "<no value>", exitCode: "1"}
}

func podmanFakeEngine() fakeRuntimeEngine {
	return fakeRuntimeEngine{name: "podman", missingLabel: "", exitCode: "125"}
}

// missingInspectError returns the stderr text a real engine writes when a
// listed object disappears before the batched ownership inspection.
func (e fakeRuntimeEngine) missingInspectError(kind, name string) string {
	switch e.name {
	case "docker":
		switch kind {
		case "container":
			return fmt.Sprintf("Error response from daemon: No such container: %s", name)
		case "network":
			return fmt.Sprintf("Error response from daemon: network %s not found", name)
		case "volume":
			return fmt.Sprintf("Error response from daemon: get %s: no such volume", name)
		}
	case "podman":
		switch kind {
		case "container":
			return fmt.Sprintf("Error: no such container %q", name)
		case "network":
			return fmt.Sprintf("Error: network %s: unable to find network with name or ID %s: network not found", name, name)
		case "volume":
			return fmt.Sprintf("Error: no such volume %s", name)
		}
	}
	return "unexpected fake engine"
}

// newScopedInventoryFake installs a fake runtime command plus STATE_DIR and
// CALL_LOG and returns the Compose backend and the call log path.
func newScopedInventoryFake(t *testing.T, script string) (Compose, string) {
	t.Helper()
	dir := t.TempDir()
	runtimePath := filepath.Join(dir, "runtime")
	if err := os.WriteFile(runtimePath, []byte(scopedFixtureIDs(script)), 0o755); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "calls.log")
	t.Setenv("STATE_DIR", stateDir)
	t.Setenv("CALL_LOG", logPath)
	return Compose{command: runtimePath}, logPath
}

func scopedFixtureIDs(script string) string {
	return strings.NewReplacer(
		"%aID%", strings.Repeat("a", 64),
		"%bID%", strings.Repeat("b", 64),
		"%cID%", strings.Repeat("c", 64),
		"%dID%", strings.Repeat("d", 64),
		"%nearID%", strings.Repeat("a", 63)+"b",
	).Replace(script)
}

func scopedInventoryCalls(t *testing.T, logPath string) []string {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func countScopedInventoryCalls(calls []string, prefix string) int {
	count := 0
	for _, call := range calls {
		if strings.HasPrefix(call, prefix) {
			count++
		}
	}
	return count
}

func requireScopedInventoryCallCount(t *testing.T, calls []string, prefix string, want int) {
	t.Helper()
	if got := countScopedInventoryCalls(calls, prefix); got != want {
		t.Fatalf("runtime calls with prefix %q = %d, want %d; calls=%q", prefix, got, want, calls)
	}
}

// The scoped listing calls one label-filtered list per ownership label per
// kind plus one batched inspection per non-empty kind.
const scopedInventoryContainerInspectPrefix = "container inspect --format {{.Id}}|{{.Name}}|"
const scopedInventoryNetworkInspectPrefix = "network inspect --format {{.Id}}|{{.Name}}|"
const scopedInventoryVolumeInspectPrefix = "volume inspect --format {{.Name}}|"

// Both filters contribute unique rows and shared rows in a different order
// from the expected inventory. %MISSING% matches the engine's absent label.
const scopedInventoryUnionScript = `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$CALL_LOG"

sub="$1 $2"
filter=""
if [ "$2" = "ls" ]; then
  shift 2
  while [ $# -gt 0 ]; do
    case "$1" in
      --filter) filter="$2"; shift 2 ;;
      *) shift ;;
    esac
  done
fi

case "$sub" in
  "container ls")
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test") printf '%s\n' '%dID%|zeta' '%aID%|%ALPHA_NAMES%' ;;
      "label=io.podman.compose.project=bh-card-0429-test") printf '%s\n' '%bID%|beta' '%aID%|%ALPHA_NAMES%' ;;
    esac
    exit 0
    ;;
  "network ls")
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test") printf '%s\n' '%aID%|net-one' ;;
    esac
    exit 0
    ;;
  "volume ls")
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test") printf '%s\n' 'vol-one' ;;
      "label=io.podman.compose.project=bh-card-0429-test") printf '%s\n' 'vol-two' 'vol-one' ;;
    esac
    exit 0
    ;;
  "container inspect")
    printf '%s\n' \
      '%aID%|/alpha|bh-card-0429-test|bh-card-0429-test' \
      '%bID%|/beta|%MISSING%|bh-card-0429-test' \
      '%dID%|/zeta|bh-card-0429-test|%MISSING%'
    exit 0
    ;;
  "network inspect")
    printf '%s\n' '%aID%|net-one|bh-card-0429-test|%MISSING%'
    exit 0
    ;;
  "volume inspect")
    printf '%s\n' \
      'vol-one|bh-card-0429-test|bh-card-0429-test' \
      'vol-two|%MISSING%|bh-card-0429-test'
    exit 0
    ;;
esac

printf 'unexpected arguments: %s\n' "$*" >&2
exit 2
`

func TestListOwnedProjectResourcesUnionsDeduplicatesAndSorts(t *testing.T) {
	for _, engine := range []fakeRuntimeEngine{dockerFakeEngine(), podmanFakeEngine()} {
		t.Run(engine.name, func(t *testing.T) {
			alphaNames := "alpha"
			if engine.name == "docker" {
				alphaNames = "linked-parent/alpha,alpha"
			}
			script := strings.NewReplacer("%MISSING%", engine.missingLabel, "%ALPHA_NAMES%", alphaNames).Replace(scopedInventoryUnionScript)
			compose, logPath := newScopedInventoryFake(t, script)

			resources, err := compose.ListOwnedProjectResources(context.Background(), scopedInventoryProject)
			if err != nil {
				t.Fatalf("ListOwnedProjectResources: %v", err)
			}
			want := []ProjectResource{
				{Kind: "container", Name: "alpha"},
				{Kind: "container", Name: "beta"},
				{Kind: "container", Name: "zeta"},
				{Kind: "network", Name: "net-one"},
				{Kind: "volume", Name: "vol-one"},
				{Kind: "volume", Name: "vol-two"},
			}
			if !reflect.DeepEqual(resources, want) {
				t.Fatalf("resources = %#v, want %#v", resources, want)
			}

			calls := scopedInventoryCalls(t, logPath)
			requireScopedInventoryCallCount(t, calls, "container ls", 2)
			requireScopedInventoryCallCount(t, calls, "network ls", 2)
			requireScopedInventoryCallCount(t, calls, "volume ls", 2)
			for _, prefix := range []string{"container ls -a --no-trunc", "network ls --no-trunc", "volume ls"} {
				for _, label := range []string{"com.docker.compose.project", "io.podman.compose.project"} {
					requireScopedInventoryCallCount(t, calls, prefix+" --filter label="+label+"="+scopedInventoryProject+" --format ", 1)
				}
			}
			// Each batched inspection receives exactly the deduplicated,
			// name-sorted scoped set of its kind.
			requireScopedInventoryCallCount(t, calls, scopedInventoryContainerInspectPrefix, 1)
			requireScopedInventoryCallCount(t, calls, scopedInventoryNetworkInspectPrefix, 1)
			requireScopedInventoryCallCount(t, calls, scopedInventoryVolumeInspectPrefix, 1)
			for _, want := range []string{
				scopedInventoryContainerInspectPrefix + `{{ index .Config.Labels "com.docker.compose.project" }}|{{ index .Config.Labels "io.podman.compose.project" }} alpha beta zeta`,
				scopedInventoryNetworkInspectPrefix + `{{ index .Labels "com.docker.compose.project" }}|{{ index .Labels "io.podman.compose.project" }} net-one`,
				scopedInventoryVolumeInspectPrefix + `{{ index .Labels "com.docker.compose.project" }}|{{ index .Labels "io.podman.compose.project" }} vol-one vol-two`,
			} {
				found := false
				for _, call := range calls {
					if call == want {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("missing expected inspection call %q; calls=%q", want, calls)
				}
			}
		})
	}
}

func TestListOwnedProjectResourcesForeignSiblingChurnStaysInvisible(t *testing.T) {
	// The fake models engine state with a foreign sibling that appears and
	// disappears between runs. Only label-filtered listings are part of the
	// scoped inventory contract; the unfiltered branch exists so a regression
	// that lists unfiltered would leak the foreign resource or fail loudly.
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$CALL_LOG"

sub="$1 $2"
filter=""
if [ "$2" = "ls" ]; then
  shift 2
  while [ $# -gt 0 ]; do
    case "$1" in
      --filter) filter="$2"; shift 2 ;;
      *) shift ;;
    esac
  done
fi

case "$sub" in
  "container ls")
    if [ -z "$filter" ]; then
      printf '%s\n' '%aID%|proj-c'
      if [ ! -f "$STATE_DIR/foreign-gone" ]; then
        printf '%s\n' '%bID%|foreign-c'
      fi
      exit 0
    fi
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test") printf '%s\n' '%aID%|proj-c' ;;
    esac
    exit 0
    ;;
  "network ls") exit 0 ;;
  "volume ls") exit 0 ;;
  "container inspect")
    printf '%s\n' '%aID%|/proj-c|bh-card-0429-test|<no value>'
    exit 0
    ;;
esac

printf 'unexpected arguments: %s\n' "$*" >&2
exit 2
`
	compose, logPath := newScopedInventoryFake(t, script)
	want := []ProjectResource{{Kind: "container", Name: "proj-c"}}

	for _, churn := range []string{"foreign-present", "foreign-gone"} {
		if churn == "foreign-gone" {
			if err := os.WriteFile(filepath.Join(os.Getenv("STATE_DIR"), "foreign-gone"), []byte("1"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		before := len(scopedInventoryCalls(t, logPath))
		resources, err := compose.ListOwnedProjectResources(context.Background(), scopedInventoryProject)
		if err != nil {
			t.Fatalf("churn=%s: ListOwnedProjectResources: %v", churn, err)
		}
		if !reflect.DeepEqual(resources, want) {
			t.Fatalf("churn=%s: resources = %#v, want %#v", churn, resources, want)
		}
		calls := scopedInventoryCalls(t, logPath)
		run := calls[before:]
		// A stable, foreign-independent inventory earns no resample: the call
		// budget is exactly two label listings plus one inspection per kind.
		if len(run) != 7 {
			t.Fatalf("churn=%s: runtime calls = %d, want 7 (no resample); calls=%q", churn, len(run), run)
		}
		for _, call := range run {
			if strings.Contains(call, "foreign-c") {
				t.Fatalf("churn=%s: foreign sibling leaked into scoped inventory: %q", churn, call)
			}
		}
	}
}

// scopedInventoryDisappearanceScript renders a runtime where one scoped object
// disappears between the project-scoped listing and the batched inspection.
// The first attempt lists it, the engine inspection then fails with the real
// engine's missing-object error after printing the surviving object's line
// (the verified Docker/Podman partial-output behaviour); the second attempt no
// longer lists the vanished object.
func scopedInventoryDisappearanceScript(engine fakeRuntimeEngine, kind string) string {
	var listBlock string
	switch kind {
	case "container":
		listBlock = `  "container ls")
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test")
        if [ ! -f "$STATE_DIR/listed" ]; then
          touch "$STATE_DIR/listed"
          printf '%s\n' '%cID%|gone-c' '%dID%|stay-c'
        else
          printf '%s\n' '%dID%|stay-c'
        fi
        ;;
    esac
    exit 0
    ;;
  "network ls") exit 0 ;;
  "volume ls") exit 0 ;;
  "container inspect")
    shift 4
    names="$*"
    case "$names" in
      *gone-c*)
        printf '%s\n' '%dID%|/stay-c|bh-card-0429-test|%MISSING%'
        printf '%s\n' '` + engine.missingInspectError("container", "gone-c") + `' >&2
        exit ` + engine.exitCode + `
        ;;
    esac
    printf '%s\n' '%dID%|/stay-c|bh-card-0429-test|%MISSING%'
    exit 0
    ;;`
	case "network":
		listBlock = `  "container ls") exit 0 ;;
  "network ls")
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test")
        if [ ! -f "$STATE_DIR/listed" ]; then
          touch "$STATE_DIR/listed"
          printf '%s\n' '%cID%|gone-n' '%dID%|stay-n'
        else
          printf '%s\n' '%dID%|stay-n'
        fi
        ;;
    esac
    exit 0
    ;;
  "volume ls") exit 0 ;;
  "network inspect")
    shift 4
    names="$*"
    case "$names" in
      *gone-n*)
        printf '%s\n' '%dID%|stay-n|bh-card-0429-test|%MISSING%'
        printf '%s\n' '` + engine.missingInspectError("network", "gone-n") + `' >&2
        exit ` + engine.exitCode + `
        ;;
    esac
    printf '%s\n' '%dID%|stay-n|bh-card-0429-test|%MISSING%'
    exit 0
    ;;
  "container inspect") exit 0 ;;`
	case "volume":
		listBlock = `  "container ls") exit 0 ;;
  "network ls") exit 0 ;;
  "volume ls")
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test")
        if [ ! -f "$STATE_DIR/listed" ]; then
          touch "$STATE_DIR/listed"
          printf '%s\n' 'gone-v' 'stay-v'
        else
          printf '%s\n' 'stay-v'
        fi
        ;;
    esac
    exit 0
    ;;
  "volume inspect")
    shift 4
    names="$*"
    case "$names" in
      *gone-v*)
        printf '%s\n' 'stay-v|bh-card-0429-test|%MISSING%'
        printf '%s\n' '` + engine.missingInspectError("volume", "gone-v") + `' >&2
        exit ` + engine.exitCode + `
        ;;
    esac
    printf '%s\n' 'stay-v|bh-card-0429-test|%MISSING%'
    exit 0
    ;;
  "container inspect") exit 0 ;;`
	default:
		panic("unsupported kind " + kind)
	}

	return `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$CALL_LOG"

sub="$1 $2"
filter=""
if [ "$2" = "ls" ]; then
  shift 2
  while [ $# -gt 0 ]; do
    case "$1" in
      --filter) filter="$2"; shift 2 ;;
      *) shift ;;
    esac
  done
fi

case "$sub" in
` + listBlock + `
esac

printf 'unexpected arguments: %s\n' "$*" >&2
exit 2
`
}

func TestListOwnedProjectResourcesDisappearanceResamplesCompleteInventoryOnce(t *testing.T) {
	for _, engine := range []fakeRuntimeEngine{dockerFakeEngine(), podmanFakeEngine()} {
		for _, kind := range []string{"container", "network", "volume"} {
			t.Run(engine.name+"/"+kind, func(t *testing.T) {
				script := strings.ReplaceAll(scopedInventoryDisappearanceScript(engine, kind), "%MISSING%", engine.missingLabel)
				compose, logPath := newScopedInventoryFake(t, script)

				resources, err := compose.ListOwnedProjectResources(context.Background(), scopedInventoryProject)
				if err != nil {
					t.Fatalf("ListOwnedProjectResources: %v", err)
				}
				survivorName := map[string]string{"container": "stay-c", "network": "stay-n", "volume": "stay-v"}[kind]
				want := []ProjectResource{{Kind: kind, Name: survivorName}}
				if !reflect.DeepEqual(resources, want) {
					t.Fatalf("resources = %#v, want %#v", resources, want)
				}

				calls := scopedInventoryCalls(t, logPath)
				// The failed attempt listed the object twice (both labels) and
				// inspected once; the resample listed twice again and inspected
				// once. Exactly one bounded, complete resample happened.
				requireScopedInventoryCallCount(t, calls, kind+" ls", 4)
				inspectPrefix := map[string]string{
					"container": scopedInventoryContainerInspectPrefix,
					"network":   scopedInventoryNetworkInspectPrefix,
					"volume":    scopedInventoryVolumeInspectPrefix,
				}[kind]
				requireScopedInventoryCallCount(t, calls, inspectPrefix, 2)
			})
		}
	}
}

func TestListOwnedProjectResourcesResampleRejectsReappearance(t *testing.T) {
	engine := dockerFakeEngine()
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$CALL_LOG"

sub="$1 $2"
filter=""
if [ "$2" = "ls" ]; then
  shift 2
  while [ $# -gt 0 ]; do
    case "$1" in
      --filter) filter="$2"; shift 2 ;;
      *) shift ;;
    esac
  done
fi

case "$sub" in
  "container ls")
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test")
        if [ -f "$STATE_DIR/listed" ]; then
          printf '%s\n' '%RESAMPLE%'
        else
          touch "$STATE_DIR/listed"
          printf '%s\n' '%cID%|gone-c'
        fi
        ;;
    esac
    exit 0
    ;;
  "network ls") exit 0 ;;
  "volume ls") exit 0 ;;
  "container inspect")
    printf '%s\n' '` + engine.missingInspectError("container", "gone-c") + `' >&2
    exit ` + engine.exitCode + `
    ;;
esac

printf 'unexpected arguments: %s\n' "$*" >&2
exit 2
`
	cases := map[string]string{
		"original name and ID": "%cID%|gone-c",
		"replacement ID":       "%dID%|gone-c",
		"renamed original ID":  "%cID%|renamed-c",
	}
	for name, row := range cases {
		t.Run(name, func(t *testing.T) {
			compose, logPath := newScopedInventoryFake(t, strings.ReplaceAll(script, "%RESAMPLE%", row))

			resources, err := compose.ListOwnedProjectResources(context.Background(), scopedInventoryProject)
			var missing *errProjectResourceMissingAfterList
			if resources != nil || !errors.As(err, &missing) || !strings.Contains(err.Error(), "reappeared") {
				t.Fatalf("resources = %v, error = %v, want a failed resample with original missing evidence", resources, err)
			}
			if missing.kind != "container" || missing.resources["gone-c"].id != scopedFixtureIDs("%cID%") {
				t.Fatalf("typed missing evidence = %#v, want the original full ID of container gone-c", missing)
			}

			calls := scopedInventoryCalls(t, logPath)
			requireScopedInventoryCallCount(t, calls, "container ls", 4)
			requireScopedInventoryCallCount(t, calls, scopedInventoryContainerInspectPrefix, 1)
		})
	}
}

func TestListOwnedProjectResourcesMissingInspectLineFailsClosed(t *testing.T) {
	// A successful command with an omitted row provides no native disappearance evidence.
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$CALL_LOG"

sub="$1 $2"
filter=""
if [ "$2" = "ls" ]; then
  shift 2
  while [ $# -gt 0 ]; do
    case "$1" in
      --filter) filter="$2"; shift 2 ;;
      *) shift ;;
    esac
  done
fi

case "$sub" in
  "container ls")
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test")
        if [ ! -f "$STATE_DIR/listed" ]; then
          touch "$STATE_DIR/listed"
          printf '%s\n' '%cID%|gone-c' '%dID%|stay-c'
        else
          printf '%s\n' '%dID%|stay-c'
        fi
        ;;
    esac
    exit 0
    ;;
  "network ls") exit 0 ;;
  "volume ls") exit 0 ;;
  "container inspect")
    # The vanished object never appears in the inspection output.
    printf '%s\n' '%dID%|/stay-c|bh-card-0429-test|<no value>'
    exit 0
    ;;
esac

printf 'unexpected arguments: %s\n' "$*" >&2
exit 2
`
	compose, logPath := newScopedInventoryFake(t, script)

	resources, err := compose.ListOwnedProjectResources(context.Background(), scopedInventoryProject)
	if err == nil || !strings.Contains(err.Error(), "incomplete ownership inspection") || resources != nil {
		t.Fatalf("resources = %v, error = %v, want failed completeness proof", resources, err)
	}

	calls := scopedInventoryCalls(t, logPath)
	requireScopedInventoryCallCount(t, calls, "container ls", 2)
	requireScopedInventoryCallCount(t, calls, scopedInventoryContainerInspectPrefix, 1)
}

func TestListOwnedProjectResourcesFailsClosedWithoutResample(t *testing.T) {
	const (
		defaultList     = `printf '%s\n' '%aID%|a-c'`
		defaultPodmanLS = `exit 0`
		defaultInspect  = `printf '%s\n' '%aID%|/a-c|bh-card-0429-test|<no value>'`
	)
	failClosedCases := []struct {
		name            string
		listBehavior    string
		podmanList      string
		inspectBehavior string
		wantErr         string
		wantIs          error
		wantTotalCalls  int
	}{
		{
			name:            "duplicate inspect lines",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' '%aID%|/a-c|bh-card-0429-test|<no value>' '%aID%|/a-c|bh-card-0429-test|<no value>'`,
			wantErr:         "duplicate lines",
			wantTotalCalls:  3,
		},
		{
			name:            "malformed inspect line",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' '%aID%|/a-c|bh-card-0429-test'`,
			wantErr:         "malformed ownership line",
			wantTotalCalls:  3,
		},
		{
			name:            "malformed listing line",
			listBehavior:    `printf '%s\n' 'a-c'`,
			podmanList:      defaultPodmanLS,
			inspectBehavior: defaultInspect,
			wantErr:         "malformed listing identity",
			wantTotalCalls:  1,
		},
		{
			name:            "no-value listing identity",
			listBehavior:    `printf '%s\n' '<no value>|a-c'`,
			podmanList:      defaultPodmanLS,
			inspectBehavior: defaultInspect,
			wantErr:         "malformed listing identity",
			wantTotalCalls:  1,
		},
		{
			name:            "missing owner label",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' '%aID%|/a-c|<no value>|<no value>'`,
			wantErr:         "not owned by project",
			wantIs:          ErrResourceOwnership,
			wantTotalCalls:  3,
		},
		{
			name:            "foreign owner label",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' '%aID%|/a-c|other-project|<no value>'`,
			wantErr:         "not owned by project",
			wantIs:          ErrResourceOwnership,
			wantTotalCalls:  3,
		},
		{
			name:            "conflicting owner labels",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' '%aID%|/a-c|bh-card-0429-test|other-project'`,
			wantErr:         "conflicting project labels",
			wantTotalCalls:  3,
		},
		{
			name:            "replaced identity",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' '%bID%|/a-c|bh-card-0429-test|<no value>'`,
			wantErr:         "replaced",
			wantTotalCalls:  3,
		},
		{
			name:            "unexpected extra inspect line",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' '%aID%|/a-c|bh-card-0429-test|<no value>' '%bID%|/x-c|bh-card-0429-test|<no value>'`,
			wantErr:         "unexpected resources: x-c",
			wantTotalCalls:  3,
		},
		{
			name:            "duplicate row within one filter",
			listBehavior:    `printf '%s\n' '%aID%|a-c' '%aID%|a-c'`,
			podmanList:      defaultPodmanLS,
			inspectBehavior: defaultInspect,
			wantErr:         "duplicate listing",
			wantTotalCalls:  1,
		},
		{
			name:            "same full ID with two names",
			listBehavior:    defaultList,
			podmanList:      `printf '%s\n' '%aID%|renamed-c'`,
			inspectBehavior: defaultInspect,
			wantErr:         "conflicting listing names",
			wantTotalCalls:  2,
		},
		{
			name:            "same name with two full IDs",
			listBehavior:    defaultList,
			podmanList:      `printf '%s\n' '%nearID%|a-c'`,
			inspectBehavior: defaultInspect,
			wantErr:         "conflicting listing IDs",
			wantTotalCalls:  2,
		},
		{
			name:            "multiple primary names in one container row",
			listBehavior:    `printf '%s\n' '%aID%|a-c,sibling'`,
			podmanList:      defaultPodmanLS,
			inspectBehavior: defaultInspect,
			wantErr:         "multiple primary container listing names",
			wantTotalCalls:  1,
		},
		{
			name:            "truncated listing ID even with valid inspect ID",
			listBehavior:    `printf '%s\n' 'aaaaaaaaaaaa|a-c'`,
			podmanList:      defaultPodmanLS,
			inspectBehavior: defaultInspect,
			wantErr:         "malformed listing identity",
			wantTotalCalls:  1,
		},
		{
			name:            "different full inspect ID with same displayed prefix",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' '%nearID%|/a-c|bh-card-0429-test|<no value>'`,
			wantErr:         "replaced",
			wantTotalCalls:  3,
		},
		{
			name:            "inspect reports only the other filter label",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' '%aID%|/a-c|<no value>|bh-card-0429-test'`,
			wantErr:         "disagree with scoped listing filters",
			wantIs:          ErrResourceOwnership,
			wantTotalCalls:  3,
		},
		{
			name:            "inspect ownership label has trailing whitespace",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' '%aID%|/a-c|bh-card-0429-test |<no value>'`,
			wantErr:         "not owned by project",
			wantIs:          ErrResourceOwnership,
			wantTotalCalls:  3,
		},
		{
			name:            "extra successful row cannot mask an omitted row",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' '%bID%|/x-c|bh-card-0429-test|<no value>'`,
			wantErr:         "unexpected resources",
			wantTotalCalls:  3,
		},
		{
			name:         "exact missing diagnostic cannot mask conflicting ownership in partial stdout",
			listBehavior: `printf '%s\n' '%aID%|a-c' '%bID%|b-c'`,
			podmanList:   defaultPodmanLS,
			inspectBehavior: `printf '%s\n' '%aID%|/a-c|bh-card-0429-test|other-project'
printf '%s\n' 'Error: no such container "b-c"' >&2; exit 125`,
			wantErr:        "conflicting project labels",
			wantIs:         ErrResourceOwnership,
			wantTotalCalls: 3,
		},
		{
			name:            "exact missing diagnostic does not account for unrelated missing stdout",
			listBehavior:    `printf '%s\n' '%aID%|a-c' '%bID%|b-c'`,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' 'Error: no such container "b-c"' >&2; exit 125`,
			wantErr:         "no such container",
			wantTotalCalls:  3,
		},
		{
			name:            "native error names a foreign sibling with a scoped name prefix",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' 'Error response from daemon: No such container: a-c-sibling' >&2; exit 1`,
			wantErr:         "No such container: a-c-sibling",
			wantTotalCalls:  3,
		},
		{
			name:            "permission denied inspection",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf 'Error: permission denied\n' >&2; exit 1`,
			wantErr:         "permission denied",
			wantTotalCalls:  3,
		},
		{
			name:            "unknown inspection error",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf 'boom\n' >&2; exit 1`,
			wantErr:         "boom",
			wantTotalCalls:  3,
		},
		{
			name:            "daemon unavailable listing",
			listBehavior:    `printf 'Cannot connect to the Docker daemon\n' >&2; exit 1`,
			podmanList:      defaultPodmanLS,
			inspectBehavior: defaultInspect,
			wantErr:         "Cannot connect to the Docker daemon",
			wantTotalCalls:  1,
		},
		{
			name:            "podman-label listing failure",
			listBehavior:    defaultList,
			podmanList:      `printf 'daemon error\n' >&2; exit 1`,
			inspectBehavior: defaultInspect,
			wantErr:         "daemon error",
			wantTotalCalls:  2,
		},
	}

	for _, tc := range failClosedCases {
		t.Run(tc.name, func(t *testing.T) {
			compose, logPath := newScopedInventoryFake(t, scopedInventoryFailClosedScript(tc.listBehavior, tc.podmanList, tc.inspectBehavior))

			resources, err := compose.ListOwnedProjectResources(context.Background(), scopedInventoryProject)
			if err == nil || resources != nil {
				t.Fatalf("resources = %v, error = %v, want fail-closed result", resources, err)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Fatalf("error = %v, want errors.Is %v", err, tc.wantIs)
			}

			calls := scopedInventoryCalls(t, logPath)
			if len(calls) != tc.wantTotalCalls {
				t.Fatalf("runtime calls = %d, want %d (a resample would double them); calls=%q", len(calls), tc.wantTotalCalls, calls)
			}
			if inspectHits := countScopedInventoryCalls(calls, scopedInventoryContainerInspectPrefix); inspectHits > 1 {
				t.Fatalf("inspection ran %d times; a fail-closed error must never resample; calls=%q", inspectHits, calls)
			}
		})
	}
}

// scopedInventoryFailClosedScript renders a fake runtime whose container
// listing or inspection misbehaves in exactly one way. The three behavior
// strings are the shell bodies of the Docker-label container listing, the
// Podman-label container listing and the batched container inspection.
func scopedInventoryFailClosedScript(listBehavior, podmanListBehavior, inspectBehavior string) string {
	return `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$CALL_LOG"

sub="$1 $2"
filter=""
if [ "$2" = "ls" ]; then
  shift 2
  while [ $# -gt 0 ]; do
    case "$1" in
      --filter) filter="$2"; shift 2 ;;
      *) shift ;;
    esac
  done
fi

case "$sub" in
  "container ls")
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test") ` + listBehavior + ` ;;
      "label=io.podman.compose.project=bh-card-0429-test") ` + podmanListBehavior + ` ;;
    esac
    exit 0
    ;;
  "network ls") exit 0 ;;
  "volume ls") exit 0 ;;
  "container inspect")
` + inspectBehavior + `
    exit 0
    ;;
esac

printf 'unexpected arguments: %s\n' "$*" >&2
exit 2
`
}

func TestListOwnedProjectResourcesContextBounds(t *testing.T) {
	blockingScript := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$CALL_LOG"
if [ "$1 $2" = "container ls" ]; then
  # exec replaces the shell so context cancellation kills the blocking
  # process directly instead of orphaning a child that holds the pipes.
  exec sleep 30
fi
printf 'unexpected arguments: %s\n' "$*" >&2
exit 2
`

	t.Run("cancelled context never reaches the runtime", func(t *testing.T) {
		compose, logPath := newScopedInventoryFake(t, blockingScript)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := compose.ListOwnedProjectResources(ctx, scopedInventoryProject)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if calls := scopedInventoryCalls(t, logPath); len(calls) != 0 {
			t.Fatalf("runtime calls = %d, want 0; calls=%q", len(calls), calls)
		}
	})

	t.Run("cancellation during the first listing fails closed without resample", func(t *testing.T) {
		compose, logPath := newScopedInventoryFake(t, blockingScript)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		done := make(chan error, 1)
		go func() {
			_, err := compose.ListOwnedProjectResources(ctx, scopedInventoryProject)
			done <- err
		}()

		deadline := time.Now().Add(5 * time.Second)
		for len(scopedInventoryCalls(t, logPath)) == 0 {
			if time.Now().After(deadline) {
				t.Fatal("the first runtime call was never logged")
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()

		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v, want context.Canceled", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("ListOwnedProjectResources did not return after cancellation")
		}

		calls := scopedInventoryCalls(t, logPath)
		if len(calls) != 1 {
			t.Fatalf("runtime calls = %d, want 1 (no resample); calls=%q", len(calls), calls)
		}
	})

	t.Run("deadline during the first listing fails closed", func(t *testing.T) {
		compose, logPath := newScopedInventoryFake(t, blockingScript)
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()

		_, err := compose.ListOwnedProjectResources(ctx, scopedInventoryProject)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error = %v, want context.DeadlineExceeded", err)
		}
		if calls := scopedInventoryCalls(t, logPath); len(calls) > 1 {
			t.Fatalf("runtime calls = %d, want at most 1 (no resample); calls=%q", len(calls), calls)
		}
	})
}

func TestListOwnedProjectResourcesRejectsInvalidInput(t *testing.T) {
	if _, err := (Compose{command: ""}).ListOwnedProjectResources(context.Background(), scopedInventoryProject); !errors.Is(err, ErrRuntimeNotFound) {
		t.Fatalf("error = %v, want ErrRuntimeNotFound", err)
	}
	compose, _ := newScopedInventoryFake(t, "#!/bin/sh\nexit 0\n")
	if _, err := compose.ListOwnedProjectResources(context.Background(), "   "); err == nil || !strings.Contains(err.Error(), "project is required") {
		t.Fatalf("error = %v, want project is required", err)
	}
}

func TestCoversMissingProjectResources(t *testing.T) {
	docker, podman := dockerFakeEngine(), podmanFakeEngine()
	for _, engine := range []fakeRuntimeEngine{docker, podman} {
		for _, kind := range []string{"container", "network", "volume"} {
			t.Run(engine.name+"/"+kind, func(t *testing.T) {
				missing := map[string]scopedProjectResource{"alpha-beta": {name: "alpha-beta"}}
				diagnostic := engine.missingInspectError(kind, "alpha-beta")
				if !coversMissingProjectResources(kind, diagnostic, missing) {
					t.Fatalf("did not recognize exact native diagnostic %q", diagnostic)
				}
				for _, invalid := range []string{
					engine.missingInspectError(kind, "alpha"),
					engine.missingInspectError(kind, "alpha-beta-sibling"),
					engine.missingInspectError(kind, "ALPHA-BETA"),
					diagnostic + "\nError: permission denied",
					diagnostic + " (permission denied)",
					diagnostic + "\n" + diagnostic,
					"",
				} {
					if coversMissingProjectResources(kind, invalid, missing) {
						t.Errorf("accepted ambiguous disappearance %q", invalid)
					}
				}
			})
		}
	}

	missing := map[string]scopedProjectResource{
		"alpha": {name: "alpha"}, "alpha-beta": {name: "alpha-beta"},
	}
	first := strings.TrimPrefix(podman.missingInspectError("container", "alpha"), "Error: ")
	last := podman.missingInspectError("container", "alpha-beta")
	if !coversMissingProjectResources("container", first+"\n"+last, missing) {
		t.Fatal("expected one exact diagnostic for each missing Podman object")
	}
	if coversMissingProjectResources("container", last, missing) {
		t.Fatal("missing diagnostic for another omitted inspection row")
	}
	if coversMissingProjectResources("network", first+"\n"+last, missing) {
		t.Fatal("container diagnostics cannot account for missing networks")
	}
}
