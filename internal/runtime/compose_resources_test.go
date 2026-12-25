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
	if err := os.WriteFile(runtimePath, []byte(script), 0o755); err != nil {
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

// scopedInventoryUnionScript lists one resource under the Docker ownership
// label, one under both labels and one under the Podman label per kind, so the
// inventory must union, deduplicate and sort the results. %MISSING% is the
// engine-specific rendering of an absent ownership label.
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
      "label=com.docker.compose.project=bh-card-0429-test") printf '%s\n' 'cid-alpha|alpha' ;;
      "label=io.podman.compose.project=bh-card-0429-test") printf '%s\n' 'cid-alpha|alpha' 'cid-beta|beta' ;;
    esac
    exit 0
    ;;
  "network ls")
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test") printf '%s\n' 'nid-net1|net-one' ;;
    esac
    exit 0
    ;;
  "volume ls")
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test") printf '%s\n' 'vol-one' ;;
      "label=io.podman.compose.project=bh-card-0429-test") printf '%s\n' 'vol-two' ;;
    esac
    exit 0
    ;;
  "container inspect")
    printf '%s\n' \
      'cid-alpha-full|/alpha|bh-card-0429-test|bh-card-0429-test' \
      'cid-beta-full|/beta|%MISSING%|bh-card-0429-test'
    exit 0
    ;;
  "network inspect")
    printf '%s\n' 'nid-net1-full|/net-one|bh-card-0429-test|%MISSING%'
    exit 0
    ;;
  "volume inspect")
    printf '%s\n' \
      'vol-one|bh-card-0429-test|%MISSING%' \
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
			script := strings.ReplaceAll(scopedInventoryUnionScript, "%MISSING%", engine.missingLabel)
			compose, logPath := newScopedInventoryFake(t, script)

			resources, err := compose.ListOwnedProjectResources(context.Background(), scopedInventoryProject)
			if err != nil {
				t.Fatalf("ListOwnedProjectResources: %v", err)
			}
			want := []ProjectResource{
				{Kind: "container", Name: "alpha"},
				{Kind: "container", Name: "beta"},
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
			for _, call := range calls {
				if strings.Contains(call, " ls ") && !strings.Contains(call, "--filter") {
					t.Fatalf("unfiltered listing leaked into scoped inventory: %q", call)
				}
			}
			// Each batched inspection receives exactly the deduplicated,
			// name-sorted scoped set of its kind.
			requireScopedInventoryCallCount(t, calls, scopedInventoryContainerInspectPrefix, 1)
			requireScopedInventoryCallCount(t, calls, scopedInventoryNetworkInspectPrefix, 1)
			requireScopedInventoryCallCount(t, calls, scopedInventoryVolumeInspectPrefix, 1)
			for _, want := range []string{
				scopedInventoryContainerInspectPrefix + `{{ index .Config.Labels "com.docker.compose.project" }}|{{ index .Config.Labels "io.podman.compose.project" }} alpha beta`,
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
      printf '%s\n' 'cid-proj|proj-c'
      if [ ! -f "$STATE_DIR/foreign-gone" ]; then
        printf '%s\n' 'cid-foreign|foreign-c'
      fi
      exit 0
    fi
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test") printf '%s\n' 'cid-proj|proj-c' ;;
    esac
    exit 0
    ;;
  "network ls") exit 0 ;;
  "volume ls") exit 0 ;;
  "container inspect")
    printf '%s\n' 'cid-proj-full|/proj-c|bh-card-0429-test|<no value>'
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
          printf '%s\n' 'cid-gone|gone-c' 'cid-stay|stay-c'
        else
          printf '%s\n' 'cid-stay|stay-c'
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
        printf '%s\n' 'cid-stay-full|/stay-c|bh-card-0429-test|%MISSING%'
        printf '%s\n' '` + engine.missingInspectError("container", "gone-c") + `' >&2
        exit ` + engine.exitCode + `
        ;;
    esac
    printf '%s\n' 'cid-stay-full|/stay-c|bh-card-0429-test|%MISSING%'
    exit 0
    ;;`
	case "network":
		listBlock = `  "container ls") exit 0 ;;
  "network ls")
    case "$filter" in
      "label=com.docker.compose.project=bh-card-0429-test")
        if [ ! -f "$STATE_DIR/listed" ]; then
          touch "$STATE_DIR/listed"
          printf '%s\n' 'nid-gone|gone-n' 'nid-stay|stay-n'
        else
          printf '%s\n' 'nid-stay|stay-n'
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
        printf '%s\n' 'nid-stay-full|/stay-n|bh-card-0429-test|%MISSING%'
        printf '%s\n' '` + engine.missingInspectError("network", "gone-n") + `' >&2
        exit ` + engine.exitCode + `
        ;;
    esac
    printf '%s\n' 'nid-stay-full|/stay-n|bh-card-0429-test|%MISSING%'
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

func TestListOwnedProjectResourcesPersistentDisappearanceStopsAfterOneResample(t *testing.T) {
	engine := dockerFakeEngine()
	script := strings.ReplaceAll(`#!/bin/sh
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
      "label=com.docker.compose.project=bh-card-0429-test") printf '%s\n' 'cid-gone|gone-c' ;;
    esac
    exit 0
    ;;
  "network ls") exit 0 ;;
  "volume ls") exit 0 ;;
  "container inspect")
    printf '%s\n' '`+engine.missingInspectError("container", "gone-c")+`' >&2
    exit `+engine.exitCode+`
    ;;
esac

printf 'unexpected arguments: %s\n' "$*" >&2
exit 2
`, "%MISSING%", engine.missingLabel)
	compose, logPath := newScopedInventoryFake(t, script)

	_, err := compose.ListOwnedProjectResources(context.Background(), scopedInventoryProject)
	if err == nil {
		t.Fatal("expected the persistent disappearance to fail closed after the bounded resample")
	}
	var missing *errProjectResourceMissingAfterList
	if !errors.As(err, &missing) {
		t.Fatalf("error = %v (%T), want *errProjectResourceMissingAfterList", err, err)
	}
	if missing.kind != "container" || missing.name != "gone-c" || missing.id != "cid-gone" {
		t.Fatalf("typed missing evidence = %#v, want container gone-c (cid-gone)", missing)
	}
	if !strings.Contains(err.Error(), "disappeared after project-scoped listing") {
		t.Fatalf("error message lost the missing-after-list evidence: %v", err)
	}

	calls := scopedInventoryCalls(t, logPath)
	// Two attempts, never three: each attempt lists both labels and inspects once.
	requireScopedInventoryCallCount(t, calls, "container ls", 4)
	requireScopedInventoryCallCount(t, calls, scopedInventoryContainerInspectPrefix, 2)
}

func TestListOwnedProjectResourcesMissingInspectLineResamplesOnce(t *testing.T) {
	// The batched inspection succeeds but omits the line of one scoped object
	// (incomplete inspection output). That is the typed missing-after-list
	// race and earns exactly one complete resample.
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
          printf '%s\n' 'cid-gone|gone-c' 'cid-stay|stay-c'
        else
          printf '%s\n' 'cid-stay|stay-c'
        fi
        ;;
    esac
    exit 0
    ;;
  "network ls") exit 0 ;;
  "volume ls") exit 0 ;;
  "container inspect")
    # The vanished object never appears in the inspection output.
    printf '%s\n' 'cid-stay-full|/stay-c|bh-card-0429-test|<no value>'
    exit 0
    ;;
esac

printf 'unexpected arguments: %s\n' "$*" >&2
exit 2
`
	compose, logPath := newScopedInventoryFake(t, script)

	resources, err := compose.ListOwnedProjectResources(context.Background(), scopedInventoryProject)
	if err != nil {
		t.Fatalf("ListOwnedProjectResources: %v", err)
	}
	want := []ProjectResource{{Kind: "container", Name: "stay-c"}}
	if !reflect.DeepEqual(resources, want) {
		t.Fatalf("resources = %#v, want %#v", resources, want)
	}

	calls := scopedInventoryCalls(t, logPath)
	requireScopedInventoryCallCount(t, calls, "container ls", 4)
	requireScopedInventoryCallCount(t, calls, scopedInventoryContainerInspectPrefix, 2)
}

func TestListOwnedProjectResourcesFailsClosedWithoutResample(t *testing.T) {
	const (
		defaultList     = `printf '%s\n' 'cid-a|a-c'`
		defaultPodmanLS = `exit 0`
		defaultInspect  = `printf '%s\n' 'cid-a-full|/a-c|bh-card-0429-test|<no value>'`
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
			inspectBehavior: `printf '%s\n' 'cid-a-full|/a-c|bh-card-0429-test|<no value>' 'cid-a-full|/a-c|bh-card-0429-test|<no value>'`,
			wantErr:         "duplicate lines",
			wantTotalCalls:  3,
		},
		{
			name:            "malformed inspect line",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' 'cid-a-full|/a-c|bh-card-0429-test'`,
			wantErr:         "malformed ownership line",
			wantTotalCalls:  3,
		},
		{
			name:            "malformed listing line",
			listBehavior:    `printf '%s\n' 'a-c'`,
			podmanList:      defaultPodmanLS,
			inspectBehavior: defaultInspect,
			wantErr:         "malformed listing line",
			wantTotalCalls:  1,
		},
		{
			name:            "no-value listing identity",
			listBehavior:    `printf '%s\n' '<no value>|a-c'`,
			podmanList:      defaultPodmanLS,
			inspectBehavior: defaultInspect,
			wantErr:         "malformed listing line",
			wantTotalCalls:  1,
		},
		{
			name:            "missing owner label",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' 'cid-a-full|/a-c|<no value>|<no value>'`,
			wantErr:         "not owned by project",
			wantIs:          ErrResourceOwnership,
			wantTotalCalls:  3,
		},
		{
			name:            "foreign owner label",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' 'cid-a-full|/a-c|other-project|<no value>'`,
			wantErr:         "not owned by project",
			wantIs:          ErrResourceOwnership,
			wantTotalCalls:  3,
		},
		{
			name:            "conflicting owner labels",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' 'cid-a-full|/a-c|bh-card-0429-test|other-project'`,
			wantErr:         "conflicting project labels",
			wantTotalCalls:  3,
		},
		{
			name:            "replaced identity",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' 'cid-other|/a-c|bh-card-0429-test|<no value>'`,
			wantErr:         "replaced",
			wantTotalCalls:  3,
		},
		{
			name:            "unexpected extra inspect line",
			listBehavior:    defaultList,
			podmanList:      defaultPodmanLS,
			inspectBehavior: `printf '%s\n' 'cid-a-full|/a-c|bh-card-0429-test|<no value>' 'cid-x|/x-c|bh-card-0429-test|<no value>'`,
			wantErr:         "unexpected resources: x-c",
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

			_, err := compose.ListOwnedProjectResources(context.Background(), scopedInventoryProject)
			if err == nil {
				t.Fatal("expected a fail-closed error")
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
			if err == nil {
				t.Fatal("expected an error after cancelling the in-flight listing")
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
		if err == nil {
			t.Fatal("expected an error after the deadline expired")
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

func TestScopedResourceMissingFromInspectError(t *testing.T) {
	scoped := []scopedProjectResource{
		{id: "cid-a", name: "alpha"},
		{id: "cid-b", name: "alpha-beta"},
	}
	cases := []struct {
		name     string
		kind     string
		err      error
		wantName string
		wantNil  bool
	}{
		{
			name:     "docker container names the missing resource",
			kind:     "container",
			err:      errors.New(`runtime container inspect --format tpl: Error response from daemon: No such container: alpha-beta`),
			wantName: "alpha-beta",
		},
		{
			name:     "podman container quotes the missing resource",
			kind:     "container",
			err:      errors.New(`runtime container inspect --format tpl: Error: no such container "alpha"`),
			wantName: "alpha",
		},
		{
			name:     "longest scoped name wins over a prefix",
			kind:     "container",
			err:      errors.New(`runtime container inspect --format tpl: Error response from daemon: No such container: alpha-beta`),
			wantName: "alpha-beta",
		},
		{
			name:     "docker network",
			kind:     "network",
			err:      errors.New(`runtime network inspect --format tpl: Error response from daemon: network alpha not found`),
			wantName: "alpha",
		},
		{
			name:     "podman network",
			kind:     "network",
			err:      errors.New(`runtime network inspect --format tpl: Error: network alpha-beta: unable to find network with name or ID alpha-beta: network not found`),
			wantName: "alpha-beta",
		},
		{
			name:     "docker volume",
			kind:     "volume",
			err:      errors.New(`runtime volume inspect --format tpl: Error response from daemon: get alpha: no such volume`),
			wantName: "alpha",
		},
		{
			name:     "podman volume",
			kind:     "volume",
			err:      errors.New(`runtime volume inspect --format tpl: Error: no such volume alpha-beta`),
			wantName: "alpha-beta",
		},
		{
			name:    "permission denied stays hard",
			kind:    "container",
			err:     errors.New(`runtime container inspect --format tpl: Error: permission denied`),
			wantNil: true,
		},
		{
			name:    "daemon unavailable stays hard",
			kind:    "container",
			err:     errors.New(`runtime container inspect --format tpl: Cannot connect to the Docker daemon`),
			wantNil: true,
		},
		{
			name:    "cancellation stays hard",
			kind:    "network",
			err:     errors.New(`runtime network inspect --format tpl: signal: killed`),
			wantNil: true,
		},
		{
			name:    "unknown failure stays hard",
			kind:    "volume",
			err:     errors.New(`runtime volume inspect --format tpl: boom`),
			wantNil: true,
		},
		{
			name:    "cross-kind phrase stays hard",
			kind:    "container",
			err:     errors.New(`runtime container inspect --format tpl: Error: no such volume alpha`),
			wantNil: true,
		},
		{
			name:    "nil error",
			kind:    "volume",
			err:     nil,
			wantNil: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := projectResourceInventorySpec{kind: tc.kind}
			got := scopedResourceMissingFromInspectError(spec, tc.err, scoped)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("classified %#v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatal("classified nil, want a typed missing-after-list error")
			}
			if got.kind != tc.kind || got.name != tc.wantName {
				t.Fatalf("typed evidence = %#v, want kind %s name %s", got, tc.kind, tc.wantName)
			}
		})
	}
}

func TestErrProjectResourceMissingAfterListMessage(t *testing.T) {
	cases := []struct {
		err  *errProjectResourceMissingAfterList
		want string
	}{
		{
			err:  &errProjectResourceMissingAfterList{kind: "container", id: "cid", name: "web"},
			want: "runtime container web (cid) disappeared after project-scoped listing",
		},
		{
			err:  &errProjectResourceMissingAfterList{kind: "network", name: "net"},
			want: "runtime network net disappeared after project-scoped listing",
		},
		{
			err:  &errProjectResourceMissingAfterList{kind: "volume", id: "vol"},
			want: "runtime volume vol disappeared after project-scoped listing",
		},
		{
			err:  &errProjectResourceMissingAfterList{kind: "container"},
			want: "runtime container resource disappeared after project-scoped listing",
		},
	}
	for _, tc := range cases {
		if got := tc.err.Error(); got != tc.want {
			t.Fatalf("Error() = %q, want %q", got, tc.want)
		}
	}
}
