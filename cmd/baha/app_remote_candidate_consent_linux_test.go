package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/delivery"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"github.com/mcpdev80/baseharbor/internal/targetenrollment"
	"github.com/mcpdev80/baseharbor/internal/targetsession"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// TestRemoteApplyCandidateConsentConnectorRuntime drives the Core-side remote
// application lifecycle through an authenticated outbound Connector and the
// selected Docker/rootless-Podman runtime. The accepted digest is supplied at
// Core's request boundary; the workstation challenge/retry is covered
// separately by management remote journey tests. The test CA and admission
// registry do not qualify production enrollment or persisted certificate
// admission.
func TestRemoteApplyCandidateConsentConnectorRuntime(t *testing.T) {
	if os.Getenv("BASEHARBOR_REMOTE_APPLY_CONSENT_ACCEPTANCE") != "true" {
		t.Skip("explicit Core remote-apply Connector/runtime qualification")
	}
	engine := os.Getenv("BASEHARBOR_CONNECTOR_RUNTIME_KIND")
	image := os.Getenv("BASEHARBOR_CONNECTOR_RUNTIME_IMAGE")
	binary := os.Getenv("BASEHARBOR_TEST_CONNECTOR_BIN")
	if (engine != "docker" && engine != "podman") || !strings.Contains(image, "@sha256:") || !filepath.IsAbs(binary) {
		t.Fatal("Docker or rootless Podman, an immutable runtime image, and the exact Connector binary are required")
	}
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Setenv("BASEHARBOR_ENV", "")
	// Runtime and Core operations have a bounded test context, but the fixture
	// services must outlive it: after a timeout, Cleanup still needs a live
	// Connector route to remove any application resources published earlier.
	serviceCtx, stopServices := context.WithCancel(context.Background())
	// t.Cleanup is LIFO. Register service shutdown first so the application
	// cleanup, Connector stop, and Pool shutdown all run before it.
	t.Cleanup(stopServices)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	run := func(args ...string) string {
		t.Helper()
		output, err := exec.CommandContext(ctx, engine, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("runtime command %q failed: %v\n%s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	if engine == "podman" && run("info", "--format", "{{.Host.Security.Rootless}}") != "true" {
		t.Fatal("Podman qualification must run rootless")
	}

	base, core, _ := remoteApplicationCoreFixtureEmpty(t)
	cfg, err := deployment.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	const nodeID = "remote-apply-consent"
	access := cfg.Access["connector"]
	access.Reference = nodeID
	cfg.Access["connector"] = access
	definition := cfg.Targets["remote"]
	definition.Runtime.Provider = engine
	definition.Access.Reference = "connector"
	cfg.Targets["remote"] = definition
	cfg.DefaultTarget = "remote"
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	nodeTarget, err := cfg.ResolveTarget("remote", "")
	if err != nil {
		t.Fatal(err)
	}
	scope, err := connectorScopeForTarget(nodeTarget)
	if err != nil {
		t.Fatal(err)
	}
	connectorNode := targetsession.Node{TenantID: scope.TenantID, TargetID: scope.TargetID, NodeID: scope.NodeID, Runtime: scope.Runtime, Identity: scope.Identity()}

	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	runtimeNonce := hex.EncodeToString(nonce[:])
	applicationName := "remote-consent-" + runtimeNonce
	coreIdentity := "spiffe://baseharbor/platform/core/" + applicationName
	issuer := serviceissuer.New(t)
	nodeURI, _ := url.Parse(connectorNode.Identity)
	coreURI, _ := url.Parse(coreIdentity)
	nodeCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{CommonName: connectorNode.Identity, URIs: []*url.URL{nodeURI}, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	coreCert, err := issuer.Issue(ctx, serviceaccess.CertificateRequest{CommonName: "core.test", DNSNames: []string{"core.test"}, URIs: []*url.URL{coreURI}, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	trust, err := issuer.TrustBundle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, data := range map[string][]byte{"node.crt": nodeCert.Certificate, "node.key": nodeCert.PrivateKey, "ca.pem": trust.PEM} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	serverPair, err := tls.X509KeyPair(coreCert.Certificate, coreCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(trust.PEM) {
		t.Fatal("test CA did not load")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pool := targetsession.NewPool()
	registry := remoteApplyConsentRegistry{scope: scope}
	poolBaseCtx := targetsession.WithPool(withCoreAuthority(base, core), pool)
	poolCtx, cancelPoolOperations := context.WithTimeout(poolBaseCtx, 5*time.Minute)
	// Operations are bounded, but this cancellation is deliberately registered
	// before application cleanup so Cleanup can use poolBaseCtx instead.
	t.Cleanup(cancelPoolOperations)
	serveCtx, stopServe := context.WithCancel(serviceCtx)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- pool.Serve(serveCtx, listener, &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, Certificates: []tls.Certificate{serverPair}}, registry, coreIdentity)
	}()
	t.Cleanup(func() {
		stopServe()
		_ = listener.Close()
		select {
		case err := <-serveDone:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("stop test targetsession pool: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("targetsession pool did not stop")
		}
	})
	log, err := os.Create(filepath.Join(dir, "connector.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	quadletRoot := filepath.Join(dir, "quadlets")
	if engine == "podman" {
		runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
		if !filepath.IsAbs(runtimeDir) {
			t.Fatal("rootless Podman qualification requires an absolute XDG_RUNTIME_DIR")
		}
		if directoryMissing(t, runtimeDir) {
			t.Fatal("rootless Podman qualification requires an existing XDG_RUNTIME_DIR")
		}
		runtimeInfo, err := os.Lstat(runtimeDir)
		if err != nil {
			t.Fatalf("inspect rootless Podman runtime directory: %v", err)
		}
		if runtimeInfo.Mode().Perm()&0077 != 0 {
			t.Fatalf("rootless Podman runtime directory %s is accessible by other users", runtimeDir)
		}
		containersRoot := filepath.Join(runtimeDir, "containers")
		quadletRoot = filepath.Join(runtimeDir, "containers", "systemd")
		containersRootMissing := directoryMissing(t, containersRoot)
		quadletRootMissing := directoryMissing(t, quadletRoot)
		if err := os.MkdirAll(quadletRoot, 0700); err != nil {
			t.Fatal(err)
		}
		if containersRootMissing || quadletRootMissing {
			// Remove only empty directories this test had to create. If a
			// foreign or leftover unit remains, preserve it and report the
			// cleanup failure instead of recursively deleting the shared root.
			t.Cleanup(func() {
				if quadletRootMissing {
					if err := os.Remove(quadletRoot); err != nil && !errors.Is(err, os.ErrNotExist) {
						entries, _ := os.ReadDir(quadletRoot)
						var remaining []string
						for _, entry := range entries {
							remaining = append(remaining, entry.Name())
						}
						t.Errorf("remove empty test-created Quadlet directory %s: %v; remaining entries: %v", quadletRoot, err, remaining)
						return
					}
				}
				if containersRootMissing {
					if err := os.Remove(containersRoot); err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Errorf("remove empty test-created Podman containers directory %s: %v", containersRoot, err)
					}
				}
			})
		}
	}
	connectorStateRoot := filepath.Join(dir, "connector-state")
	connector := exec.CommandContext(serviceCtx, binary, "--runtime", engine, "--core", listener.Addr().String(), "--server-name", "core.test", "--core-identity", coreIdentity,
		"--tenant-id", scope.TenantID, "--target-id", scope.TargetID, "--node-id", scope.NodeID,
		"--state-root", connectorStateRoot, "--quadlet-root", quadletRoot,
		"--cert", filepath.Join(dir, "node.crt"), "--key", filepath.Join(dir, "node.key"), "--ca", filepath.Join(dir, "ca.pem"))
	connector.Stdout, connector.Stderr = log, log
	if err := connector.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopRemoteApplyConnector(t, connector)
	})
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := pool.LiveCapabilities(scope); err == nil {
			break
		}
		if time.Now().After(deadline) {
			data, _ := os.ReadFile(log.Name())
			t.Fatalf("real Connector did not establish its authenticated session: %s", data)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}

	t.Setenv(application.ProviderScopeEnv("postgresql"), "application")
	t.Setenv("BASEHARBOR_TARGET", "")
	t.Setenv("BASEHARBOR_ENV", "")
	t.Chdir(t.TempDir())
	if err := os.WriteFile("compose.yaml", []byte("name: "+applicationName+"\nservices:\n  api:\n    image: "+image+"\n    user: '1000:1000'\n    healthcheck:\n      test: [CMD, /bin/sh, -ec, 'test -f /tmp/ready']\n      interval: 1s\n      timeout: 1s\n      retries: 10\n    command: [/bin/sh, -ec, 'printf ready >/tmp/ready; exec sleep 300']\n"), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := application.WithWorkloadComponents(application.New(applicationName, "dev", false, false, false), "api")
	mustWriteInitializedAuthoredManifest(t, application.RepositoryManifestName, manifest)
	resolved, err := resolveApplication(poolCtx, application.DefaultStore(), nil, "apply")
	if err != nil {
		t.Fatal(err)
	}
	submission, _ := candidateSubmissionForResolvedApp(poolCtx, resolved)
	wantDigest := delivery.CandidateConsentDigest(submission)
	if wantDigest == "" {
		t.Fatal("resolved remote candidate has no canonical consent digest")
	}
	t.Cleanup(func() {
		// Activation follows durable publication of this exact deployment's
		// receipt. Cleanup uses only that nonce-scoped receipt; it never sweeps
		// the selected engine or resets provider volumes.
		record, err := deployment.LoadDeploymentRecord(resolved.DeploymentIdentity)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err != nil {
			t.Errorf("read test-owned deployment record before cleanup: %v", err)
			return
		}
		if record.Applied.RemoteProject == nil {
			// A pending record is durable before Publish starts, but Publish
			// can finish remote Stage and then lose its response or fail while
			// saving the returned receipt. There is no receipt-bound delete
			// operation for that ambiguous case, so do not claim it was clean.
			t.Errorf("test-owned deployment has no durable remote project receipt; a partial Publish may have staged an artifact that this route cannot safely identify or remove")
			return
		}
		cleanupCtx, stop := context.WithTimeout(poolBaseCtx, time.Minute)
		defer stop()
		runtime, intent, err := restoreRemoteApplication(cleanupCtx, resolved)
		if err != nil {
			t.Errorf("restore test-owned remote application for cleanup: %v", err)
			return
		}
		if err := runtime.DestroyApplication(cleanupCtx, intent, false); err != nil {
			t.Errorf("remove test-owned remote application: %v", err)
		}
	})

	for _, accepted := range []bool{false, true} {
		var output strings.Builder
		var pendingObserved bool
		var persistedPending deployment.DeploymentRecord
		var observerErr error
		var beforeRuntime, beforeQuadlets string
		var beforeUnits map[string]string
		if !accepted {
			beforeRuntime = remoteApplyRuntimeSnapshot(t, run)
			beforeQuadlets = remoteApplyDirectorySnapshot(t, quadletRoot)
		}
		if accepted && engine == "podman" {
			// The inventory is read at the loop start (like the refusal-path
			// snapshots), so it precedes any activation and any Cleanup.
			beforeUnits = remoteApplyUserUnits(t, quadletRoot)
		}
		runCtx := poolCtx
		if accepted {
			runCtx = withCandidateConsentDigest(runCtx, wantDigest)
			runCtx = withCandidateConsentPendingObserverForTest(runCtx, func() {
				pendingObserved = true
				persistedPending, observerErr = deployment.LoadDeploymentRecord(resolved.DeploymentIdentity)
			})
		}
		cliErr := executeRemoteApplicationApply(runCtx, resolved, &output)
		if !accepted {
			if cliErr == nil {
				t.Fatal("remote candidate without an explicit accepted digest unexpectedly applied")
			}
			if !strings.Contains(output.String(), "confirm-hash") || !strings.Contains(output.String(), "Re-run with --confirm-candidate") || strings.Contains(output.String(), "[y/N]") {
				t.Fatalf("remote challenge did not stay display-only and fail closed: %v\n%s", cliErr, output.String())
			}
			if _, err := deployment.LoadDeploymentRecord(resolved.DeploymentIdentity); err == nil {
				t.Fatal("refused candidate wrote a deployment record")
			}
			if got := remoteApplyRuntimeSnapshot(t, run); got != beforeRuntime {
				t.Fatalf("refused candidate changed remote runtime resources\nbefore:\n%s\nafter:\n%s", beforeRuntime, got)
			}
			if got := remoteApplyDirectorySnapshot(t, quadletRoot); got != beforeQuadlets {
				t.Fatalf("refused candidate changed Quadlet files\nbefore:\n%s\nafter:\n%s", beforeQuadlets, got)
			}
			if entries, err := os.ReadDir(filepath.Join(connectorStateRoot, "staging", "bundles")); err == nil && len(entries) != 0 {
				t.Fatalf("refused candidate staged remote artifacts: %v", entries)
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("inspect remote staging after refusal: %v", err)
			}
			continue
		}
		if cliErr != nil {
			// Read the node activation state before the deferred application
			// Cleanup can remove units; the diagnosis must describe reality.
			var diagnostics strings.Builder
			if observedRuntime, _, restoreErr := restoreRemoteApplication(poolCtx, resolved); restoreErr != nil {
				fmt.Fprintf(&diagnostics, "restore published remote runtime for diagnostics: %v\n", restoreErr)
			} else if observed, observeErr := observedRuntime.Observe(poolCtx); observeErr != nil {
				fmt.Fprintf(&diagnostics, "observe published remote runtime for diagnostics: %v\n", observeErr)
			} else {
				fmt.Fprintf(&diagnostics, "published remote service observations: %+v\n", observed)
			}
			if engine == "podman" {
				// The node-unit attribution runs before this Fatal, so a unit
				// this run created but cannot name is reported with evidence
				// and never collapses into the bare readiness-diagnostic path.
				diagnostics.WriteString(remoteApplyQuadletDiagnosis(poolCtx, t, run, beforeUnits, quadletRoot, runtimeNonce, engine))
			}
			connectorLog, _ := os.ReadFile(log.Name())
			t.Fatalf("remote apply with the client's accepted digest failed: %v\n%s\n%sconnector log:\n%s", cliErr, output.String(), diagnostics.String(), connectorLog)
		}
		shown := consentHashFromOutput(output.String())
		if shown == "" {
			t.Fatalf("successful remote apply did not show an exact candidate hash:\n%s", output.String())
		}
		if shown != wantDigest {
			t.Fatalf("remote route showed candidate hash %q, want independently computed canonical digest %q", shown, wantDigest)
		}
		if strings.Contains(output.String(), "[y/N]") {
			t.Fatalf("Core unexpectedly consumed interactive terminal consent:\n%s", output.String())
		}
		if !pendingObserved {
			t.Fatal("accepted remote route did not reach the synchronous pending-record observer")
		}
		if observerErr != nil {
			t.Fatalf("read test-owned pending deployment record at the durable write boundary: %v", observerErr)
		}
		if persistedPending.Consent == nil || persistedPending.Consent.Digest != shown || persistedPending.Consent.By != "operator" {
			t.Fatalf("durable pending consent does not match the exact accepted candidate hash %q: persisted=%+v", shown, persistedPending.Consent)
		}
		record, err := deployment.LoadDeploymentRecord(resolved.DeploymentIdentity)
		if err != nil {
			t.Fatal(err)
		}
		if record.Applied.RemoteProject == nil || record.Observed.State != "ready" || !record.Observed.Ready {
			t.Fatalf("remote publication/application was not retained as verified: state=%+v applied=%+v", record.Observed, record.Applied.RemoteProject)
		}
		// A successful remote submission does not authorize a later request. A
		// retry at the write boundary without a fresh accepted digest fails
		// closed and leaves the verified record untouched.
		if _, err := recordDeploymentBeforeMutation(poolCtx, resolved, "applying", ""); !errors.Is(err, errConsentRequiredForCandidateSubmission) {
			t.Fatalf("retry without a fresh confirmation did not fail closed: %v", err)
		}
		afterRetry, err := deployment.LoadDeploymentRecord(resolved.DeploymentIdentity)
		if err != nil {
			t.Fatal(err)
		}
		if afterRetry.Applied.RemoteProject == nil || afterRetry.Applied.RemoteProject.BundleID != record.Applied.RemoteProject.BundleID ||
			afterRetry.Observed.State != "ready" || !afterRetry.Observed.Ready {
			t.Fatalf("refused retry changed the verified deployment record: before=%+v after=%+v", record, afterRetry)
		}
		if engine == "podman" {
			// Node Runner and Connector share this host and user manager, so the
			// test can read the activation state of exactly the units this run
			// created. The Connector treats a quadlet restart failure as
			// non-fatal, so a unique terminal activation failure of this run's
			// unit must fail here with evidence instead of only expiring the
			// Core readiness deadline. Without a unique terminal signal,
			// readiness alone stays authoritative (Luna spec 3285).
			created := remoteApplyNonceUnits(t, beforeUnits, runtimeNonce, quadletRoot)
			if evidence := remoteApplyTerminalActivationFailure(poolCtx, t, engine, created); evidence != "" {
				t.Fatalf("accepted remote apply reached readiness while its Quadlet activation failed terminally:\n%s", evidence)
			}
		}
	}
}

// remoteApplyUserUnits maps every user unit known to the shared systemd
// manager of the CI session to its state triple. Runner and Connector run as
// the same user and XDG_RUNTIME_DIR, so comparing the inventory before/after
// an apply isolates the units this invocation created; nothing mutates state.
// A unit can transiently lack its generated drop-ins while systemd reloads
// them, so a unit with neither a FragmentPath nor a DropInPath is a synthetic
// systemd artifact (for example a cgroup-only scope) that cannot reference
// this run's nonce-bearing project; it is excluded as environment noise.
// Host-owned Podman/Quadlet units are excluded by exact fragment basename:
// this test only ever writes under quadletRoot, so a unit whose fragment lives
// anywhere else (for example the special-case podman-user-wait-network-online.service
// that Podlet's rootless users install globally) cannot belong to this run and
// must not be attributed to it.
func remoteApplyUserUnits(t *testing.T, quadletRoot string) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "systemctl", "--user", "list-units", "--all", "--no-legend", "--no-pager", "--plain", "--type=service").CombinedOutput()
	if err != nil {
		t.Fatalf("list user units: %v\n%s", err, output)
	}
	units := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || !strings.HasSuffix(fields[0], ".service") {
			continue
		}
		if !remoteApplyUnitReferenced(ctx, fields[0]) {
			continue
		}
		if remoteApplyHostOwnedFragment(ctx, t, fields[0], quadletRoot) {
			continue
		}
		units[fields[0]] = strings.Join(fields[1:4], " ")
	}
	return units
}

// remoteApplyHostOwnedFragment reports whether the unit's FragmentPath resolves
// to a file outside this run's Quadlet root. Every unit this test creates is
// written under quadletRoot by the node Connector, so a fragment whose path
// does not live under quadletRoot is host-owned (for example a globally
// installed Podman wait unit) and is never attributed to this invocation.
// The fragment path is the exact attribute, so a host unit whose fragment sits
// anywhere else stays excluded.
func remoteApplyHostOwnedFragment(ctx context.Context, t *testing.T, unit, quadletRoot string) bool {
	output, err := exec.CommandContext(ctx, "systemctl", "--user", "show", "--property=FragmentPath", unit).CombinedOutput()
	if err != nil {
		t.Fatalf("inspect unit fragment: %v\n%s", err, remoteApplyBoundedText(string(output), 1024))
	}
	fragmentPath := ""
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || key != "FragmentPath" || strings.TrimSpace(value) == "" {
			continue
		}
		fragmentPath = strings.TrimSpace(value)
		break
	}
	if fragmentPath == "" {
		// A fragmentless unit was already excluded upstream; treat a probe
		// miss conservatively as host-owned rather than dropping it here.
		return true
	}
	abs, absErr := filepath.Abs(fragmentPath)
	root, rootErr := filepath.Abs(quadletRoot)
	if absErr != nil || rootErr != nil {
		// Without a clean absolute comparison, keep the unit visible for
		// diagnosis rather than silently excluding or claiming it.
		return false
	}
	if abs == root || strings.HasPrefix(abs, root+string(os.PathSeparator)) {
		// The fragment lives under this run's Quadlet root: test-owned.
		return false
	}
	return true
}

// remoteApplyUnitReferenced reports whether a unit has any systemd file
// reference at all (fragment or drop-in). Purely synthetic units have none.
func remoteApplyUnitReferenced(ctx context.Context, unit string) bool {
	output, err := exec.CommandContext(ctx, "systemctl", "--user", "show", "--property=FragmentPath", "--property=DropInPaths", unit).CombinedOutput()
	if err != nil {
		return true // never silently drop a unit on a probe error
	}
	for _, line := range strings.Split(string(output), "\n") {
		_, value, found := strings.Cut(strings.TrimSpace(line), "=")
		if found && strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}

// remoteApplyNonceUnits is the unit inventory this run created: the units that
// newly appeared compared to the given earlier inventory. The service unit of
// this run embeds the nonce directly; a too-long resource-unit name is
// irreversibly compacted to bh-unit-<hash>, so the nonce is recovered from the
// unit's own ExecStart source (Quadlet generates exactly one podman
// run/create/start command per unit). A new unit that carries no nonce signal
// cannot belong to this invocation and is a fixture defect: fail fast, because
// no later diagnosis may claim an unattributable unit. A unit with more than
// one matching project path is ambiguous and is likewise not claimed (PO 3321).
func remoteApplyNonceUnits(t *testing.T, before map[string]string, nonce, quadletRoot string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var created []string
	for unit := range remoteApplyUserUnits(t, quadletRoot) {
		if _, existed := before[unit]; existed {
			continue
		}
		// The nonce appears in the service unit name and in the container
		// ExecStart line as the literal "remote-consent-<nonce>" name (the
		// compose service name equals the application name). Network and
		// volume units carry only the compacted name, so their fragment and
		// drop-in paths decide the attribution (Luna correction, plan
		// d187788): a unique path match marks this-run, anything else is
		// treated as unattributable and fails fast instead of being claimed.
		if !strings.Contains(unit, nonce) && !strings.Contains(remoteApplyUnitExecStart(ctx, unit), "remote-consent-"+nonce) {
			if unique := remoteApplyUnitRunPaths(ctx, unit, nonce); unique != 1 {
				t.Fatalf("unit %s appeared during this run but names neither the per-run nonce %s nor any this-run name; nonce/project path matches=%d is ambiguous (want exactly 1)", unit, nonce, unique)
			}
		}
		created = append(created, unit)
	}
	sort.Strings(created)
	return created
}

// remoteApplyUnitDetails shows the terminal-failure properties of one unit,
// including its ExecStart command line (the Quadlet-generated
// podman run/create/start command embeds the nonce-bearing container name,
// which identifies units whose file name was compacted to bh-unit-<hash>).
func remoteApplyUnitDetails(ctx context.Context, unit string) string {
	output, err := exec.CommandContext(ctx, "systemctl", "--user", "show",
		"--property=LoadState", "--property=ActiveState", "--property=SubState",
		"--property=Result", "--property=ExecMainCode", "--property=ExecMainStatus", unit).CombinedOutput()
	if err != nil {
		return fmt.Sprintf("systemctl show failed: %v %s", err, remoteApplyBoundedText(string(output), 2048))
	}
	return strings.TrimSpace(string(output))
}

// remoteApplyUnitExecStart returns the unit's generated command line; it
// embeds the nonce-bearing container name and identifies units whose file
// name was compacted to bh-unit-<hash>.
func remoteApplyUnitExecStart(ctx context.Context, unit string) string {
	output, err := exec.CommandContext(ctx, "systemctl", "--user", "show", "--property=ExecStart", unit).CombinedOutput()
	if err != nil {
		return ""
	}
	return string(output)
}

// remoteApplyUnitRunPaths counts how many of a unit's systemd file references
// (FragmentPath or any DropInPaths) name this run: the nonce directly, or the
// deterministic operator-visible project prefix bh-remote-remote-consent-<nonce>-<env>.
// The compacted bh-unit-<sha> unit names are one-way digests of that long
// project-prefixed source name (internal/runtime/remoteprojection/
// unit_names.go), so the file paths — the source file and the activation/
// execution drop-ins under "<name>.d/" — are the attribution witness for
// units whose names carry no readable nonce. A count of exactly one marks this
// run unambiguously; a count of zero or more than one is ambiguous and must not
// be claimed (PO 3303/3321).
func remoteApplyUnitRunPaths(ctx context.Context, unit, nonce string) int {
	output, err := exec.CommandContext(ctx, "systemctl", "--user", "show", "--property=FragmentPath", "--property=DropInPaths", unit).CombinedOutput()
	if err != nil {
		return 0
	}
	project := "bh-remote-remote-consent-" + nonce
	count := 0
	for _, line := range strings.Split(string(output), "\n") {
		_, value, found := strings.Cut(strings.TrimSpace(line), "=")
		if !found {
			continue
		}
		for _, path := range strings.Fields(value) {
			if strings.Contains(path, nonce) || strings.Contains(path, project) {
				count++
			}
		}
	}
	return count
}

func remoteApplyBoundedText(text string, limit int) string {
	text = strings.TrimSpace(text)
	if len(text) > limit {
		return text[:limit] + "... (truncated)"
	}
	return text
}

// remoteApplyUnitJournal renders the user-journal evidence for exactly one
// unit name. A journal without any matching line is reported as "no evidence"
// instead of being silently dropped.
func remoteApplyUnitJournal(ctx context.Context, unit string) string {
	output, err := exec.CommandContext(ctx, "journalctl", "--user", "--no-pager", "-o", "short-iso", "--lines=80", "--", "UNIT="+unit).CombinedOutput()
	if err != nil {
		return fmt.Sprintf("journalctl failed: %v %s", err, remoteApplyBoundedText(string(output), 1024))
	}
	var relevant []string
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "-- No entries") {
			relevant = append(relevant, trimmed)
		}
	}
	if len(relevant) == 0 {
		return "no journal entries for this unit"
	}
	if len(relevant) > 60 {
		relevant = relevant[len(relevant)-60:]
	}
	return strings.Join(relevant, "\n")
}

// remoteApplyContainerEvidence lists the containers the node's systemd created
// for exactly one unit and reports their last state.
func remoteApplyContainerEvidence(ctx context.Context, engine, unit string) string {
	output, err := exec.CommandContext(ctx, engine, "ps", "-a", "--no-trunc", "--format", "{{.ID}} {{.Names}} {{.Status}}", "--filter", "label=PODMAN_SYSTEMD_UNIT="+unit).CombinedOutput()
	if err != nil {
		return fmt.Sprintf("container listing for the unit label failed: %v %s", err, remoteApplyBoundedText(string(output), 1024))
	}
	if trimmed := strings.TrimSpace(string(output)); trimmed != "" {
		return "unit-labelled containers:\n" + trimmed
	}
	return "unit-labelled containers: none"
}

// remoteApplyTerminalActivationFailure fails fast only on exactly one unit of
// this run whose node systemd reports a terminal activation failure
// (ActiveState=failed). "inactive" and "activating" stay deliberately
// inconclusive: only Core-side readiness qualifies the application, so zero or
// multiple candidates keep the existing timeout path (Luna spec 3285).
func remoteApplyTerminalActivationFailure(ctx context.Context, t *testing.T, engine string, units []string) string {
	t.Helper()
	var failed []string
	for _, unit := range units {
		if strings.Contains(remoteApplyUnitDetails(ctx, unit), "ActiveState=failed") {
			failed = append(failed, unit)
		}
	}
	if len(failed) != 1 {
		return ""
	}
	unit := failed[0]
	return fmt.Sprintf("unit %s\n%s\nunit journal:\n%s\n%s", unit, remoteApplyUnitDetails(ctx, unit), remoteApplyUnitJournal(ctx, unit), remoteApplyContainerEvidence(ctx, engine, unit))
}

// remoteApplyQuadletDiagnosis renders the bounded read-only node picture for
// the units this run created, used when the Core-side readiness itself timed
// out. It is diagnosis, not an additional failure signal, and it preserves the
// timeout verdict with evidence instead of a bare deadline error.
func remoteApplyQuadletDiagnosis(ctx context.Context, t *testing.T, run func(...string) string, before map[string]string, quadletRoot, nonce, engine string) string {
	t.Helper()
	var report strings.Builder
	// Attribution is deliberately name/ExecStart-content based. The Node
	// Connector derives the compacted bh-unit-<sha> file names through the
	// Node-side unit_names helper, whose exact hash input is outside this
	// Core-side test scope; recomputing a guessed variant here would be a
	// false claim. A unit whose names and source carry no run signal is
	// therefore reported (fail fast), not silently accepted or mapped.
	units := remoteApplyNonceUnits(t, before, nonce, quadletRoot)
	fmt.Fprintf(&report, "this-run Quadlet units: %d\n", len(units))
	for _, unit := range units {
		fmt.Fprintf(&report, "\nunit %s\n%s\nunit journal:\n%s\n%s", unit, remoteApplyUnitDetails(ctx, unit), remoteApplyUnitJournal(ctx, unit), remoteApplyContainerEvidence(ctx, engine, unit))
	}
	entries, err := os.ReadDir(quadletRoot)
	if err != nil {
		fmt.Fprintf(&report, "\nquadlet root %s unreadable: %v\n", quadletRoot, err)
		return report.String()
	}
	report.WriteString("\nquadlet root inventory:\n")
	for _, entry := range entries {
		target := filepath.Join(quadletRoot, entry.Name())
		info, statErr := os.Lstat(target)
		switch {
		case statErr != nil:
			fmt.Fprintf(&report, "  %s: %v\n", entry.Name(), statErr)
		case info.IsDir():
			members, _ := os.ReadDir(target)
			var names []string
			for _, member := range members {
				names = append(names, member.Name())
			}
			fmt.Fprintf(&report, "  %s/: %v\n", entry.Name(), names)
		default:
			data, _ := os.ReadFile(target)
			fmt.Fprintf(&report, "  %s: %d bytes sha256=%x\n", entry.Name(), len(data), sha256.Sum256(data))
		}
	}
	report.WriteString("\nbaha-side runtime snapshot:\n" + remoteApplyRuntimeSnapshot(t, run) + "\n")
	return report.String()
}

func remoteApplyRuntimeSnapshot(t *testing.T, run func(...string) string) string {
	t.Helper()
	var snapshot strings.Builder
	for _, args := range [][]string{{"ps", "-aq"}, {"network", "ls", "-q"}, {"volume", "ls", "-q"}, {"images", "-q"}} {
		fmt.Fprintf(&snapshot, "%s\n%s\n", strings.Join(args, " "), run(args...))
	}
	return snapshot.String()
}

func remoteApplyDirectorySnapshot(t *testing.T, root string) string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "<absent>"
		}
		t.Fatalf("read runtime-owned directory %s: %v", root, err)
	}
	var snapshot strings.Builder
	for _, entry := range entries {
		fmt.Fprintf(&snapshot, "%s\n", entry.Name())
		if entry.Type().IsRegular() {
			data, err := os.ReadFile(filepath.Join(root, entry.Name()))
			if err != nil {
				t.Fatalf("read runtime-owned file %s: %v", entry.Name(), err)
			}
			fmt.Fprintf(&snapshot, "%x\n", sha256.Sum256(data))
		}
	}
	return snapshot.String()
}

func directoryMissing(t *testing.T, path string) bool {
	t.Helper()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil {
		t.Fatalf("inspect test runtime directory %s: %v", path, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("test runtime path %s is not a real directory", path)
	}
	return false
}

func stopRemoteApplyConnector(t *testing.T, connector *exec.Cmd) {
	t.Helper()
	if connector == nil || connector.Process == nil {
		return
	}
	if err := connector.Process.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("request graceful test Connector shutdown: %v", err)
	}
	waited := make(chan error, 1)
	go func() { waited <- connector.Wait() }()
	select {
	case <-waited:
		return
	case <-time.After(3 * time.Second):
	}
	if err := connector.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("force-stop test Connector after graceful shutdown timeout: %v", err)
	}
	select {
	case <-waited:
	case <-time.After(3 * time.Second):
		t.Error("test Connector did not exit after force-stop")
	}
}

type remoteApplyConsentRegistry struct{ scope targetenrollment.Scope }

func (r remoteApplyConsentRegistry) AdmitCertificate(_ context.Context, scope targetenrollment.Scope, serial string, expires time.Time) error {
	if scope != r.scope || serial == "" || !expires.After(time.Now()) {
		return targetenrollment.ErrDenied
	}
	return nil
}

func consentHashFromOutput(output string) string {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "confirm-hash" && len(fields[1]) == 64 {
			return fields[1]
		}
	}
	return ""
}
