package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/devgateway"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/onboardingbundle"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	testruntime "github.com/mcpdev80/baseharbor/internal/testsupport/runtimeprovider"
)

// TestWorkstationOnboardingRemoteNativeInCI is deliberately a mandatory real
// native proof, not an HTTP mock. Its later cells must never be marked PASS by
// skipping a missing integration fixture. The CI proof reader also rejects a
// successful Go package exit when a cell was absent.
func TestWorkstationOnboardingRemoteNativeInCI(t *testing.T) {
	if os.Getenv("BASEHARBOR_ONBOARDING_NATIVE_ACCEPTANCE") != "1" {
		t.Skip("native workstation onboarding qualification is not requested")
	}
	kind := strings.TrimSpace(os.Getenv("BASEHARBOR_TEST_RUNTIME"))
	if kind != "docker" && kind != "podman" {
		t.Fatalf("native onboarding requires Docker or Podman, got %q", kind)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	ctx = testOperatorContext(ctx)
	ensureRuntimeIntegrationTrustPlane(t, ctx)
	name := runtimeIntegrationTrustPlaneTargetName
	if name == "" || !strings.HasPrefix(name, "w169-ci-bootstrap-") {
		t.Fatalf("isolated Core fixture unavailable: %q", name)
	}
	provider, err := testruntime.Resolve(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Stop the fixture gateway before the package removes Core's identity networks.
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := devgateway.DestroyTarget(cleanupCtx, provider, name); err != nil {
			t.Errorf("remove the isolated workstation fixture gateway: %v", err)
		}
	})
	cleanupNativeWorkstationService(t, name)
	t.Run("CoreReady", func(t *testing.T) {
		containers, err := provider.ListRuntimeContainers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, container := range containers {
			if container.Project == bhruntime.SharedProjectName(name) && container.Running {
				return
			}
		}
		t.Fatalf("no running owned Core services on native %s", kind)
	})

	var invitation, peerInvitation string
	invitationRoot := t.TempDir()
	t.Run("Invitation", func(t *testing.T) {
		previousPasswordReader := readOnboardInitialPasswordForInvite
		readOnboardInitialPasswordForInvite = func(io.Writer, *bufio.Reader) ([]byte, error) {
			return []byte("native-ci-temporary-password"), nil
		}
		t.Cleanup(func() { readOnboardInitialPasswordForInvite = previousPasswordReader })
		var first, peer onboardingbundle.Bundle
		invitation, first = issueNativeWorkstationInvitation(t, ctx, invitationRoot, name, kind, "ci-workstation-native")
		peerInvitation, peer = issueNativeWorkstationInvitation(t, ctx, invitationRoot, name, kind, "ci-workstation-peer")
		if first.CoreInstallationID != peer.CoreInstallationID || first.CoreTarget != peer.CoreTarget || first.Station == peer.Station {
			t.Fatal("invitations must identify independent workstations on the same owning Core and Target")
		}
		// The remote Core runs app doctor for the later deployment, so its own
		// local Target configuration must describe the operator-auth boundary.
		// Configure this only after service readiness and invitation issuance:
		// the isolated placeholder issuer is not available during Core startup.
		if err := deployment.SetOperatorAuthForTargetEnvironment(name, "dev", deployment.OperatorAuthEnvironmentConfig{
			Provider: "external-oidc", Issuer: "https://issuer.test", ClientID: "cli-test",
		}); err != nil {
			t.Fatalf("configure isolated operator-auth boundary on Core Target: %v", err)
		}
	})

	workstationRoot, peerRoot := t.TempDir(), t.TempDir()
	var workstationTarget, peerTarget string
	workloadDir := t.TempDir()
	var observedAttachment repositoryAttachmentResult
	var workstationActor string
	applied := false
	t.Run("WorkstationImport", func(t *testing.T) {
		workstationTarget = importNativeWorkstation(t, workstationRoot, invitation)
		peerTarget = importNativeWorkstation(t, peerRoot, peerInvitation)
	})
	t.Run("RemoteDeployment", func(t *testing.T) {
		if workstationTarget == "" {
			t.Fatal("fresh workstation did not complete remote import")
		}
		t.Setenv("BASEHARBOR_STATE_DIR", workstationRoot)
		t.Setenv("BASEHARBOR_TARGET", workstationTarget)
		t.Chdir(workloadDir)
		if err := os.WriteFile("compose.yaml", []byte(corelessHTTPWorkload), 0o600); err != nil {
			t.Fatal(err)
		}
		manifest := application.WithWorkloadComponents(application.New("onboard-native", "dev", false, false, false), "api")
		// A fresh remote app has no local application identity: the Core assigns
		// it during registration. Do not preseed the local Store from application.New.
		if err := os.WriteFile("baseharbor.yaml", []byte(manifest.AuthoredYAML()), 0o600); err != nil {
			t.Fatal(err)
		}
		// The ordinary repository journey must register through the owning Core,
		// configure the app and infer its name/environment from the manifest.
		// Noninteractive clients still need the exact candidate approval.
		for _, args := range [][]string{
			{"app", "setup", "init"},
			{"app", "plan", "onboard-native", "--environment", "dev", "--json"},
			{"app", "list", "--json"},
			{"app", "up"},
			{"app", "status", "onboard-native", "--environment", "dev", "--json"},
			{"app", "doctor", "onboard-native", "--environment", "dev", "--json"},
		} {
			isUp := args[0] == "app" && args[1] == "up"
			if isUp {
				// The first request must fail closed before recording the candidate.
				// The server supplies the hash of its exact verified source, which
				// is then explicitly confirmed by this CI automation.
				var output, errorsOut bytes.Buffer
				attempt := runWithIOAsTestOperator(ctx, append([]string{"--no-input"}, args...), &output, &errorsOut)
				var denied *machine.Error
				if !errors.As(attempt, &denied) || denied.CauseCode != "candidate_confirmation_required" {
					t.Fatalf("unconfirmed remote candidate was not refused with a typed consent challenge: %v", attempt)
				}
				match := regexp.MustCompile(` --confirm-candidate ([0-9a-f]{64})$`).FindStringSubmatch(denied.Next)
				if len(match) != 2 {
					t.Fatalf("Core did not supply an exact candidate confirmation hash: %q", denied.Next)
				}
				args = append(args, "--confirm-candidate", match[1])
			}
			var stdout, stderr bytes.Buffer
			err := runWithIOAsTestOperator(ctx, append([]string{"--no-input"}, args...), &stdout, &stderr)
			var memoryApproval *machine.Error
			if isUp && errors.As(err, &memoryApproval) &&
				memoryApproval.Code == machine.ErrorApprovalRequired && memoryApproval.CauseCode == "host_memory_tight" {
				// Use the separate operator approval for this isolated workload when
				// the Core explicitly reports TIGHT. UNSAFE and other errors fail.
				stdout.Reset()
				stderr.Reset()
				args = append(args, "--skip-memory-preflight")
				err = runWithIOAsTestOperator(ctx, append([]string{"--no-input"}, args...), &stdout, &stderr)
			}
			if err != nil {
				t.Fatalf("remote CLI operation %v failed over the enrolled device: %v\nstdout:\n%s\nstderr:\n%s", args, err, stdout.String(), stderr.String())
			}
			if isUp {
				applied = true
			}
			if len(args) > 1 && args[1] == "status" {
				var observed applicationStatusResult
				if err := json.Unmarshal(stdout.Bytes(), &observed); err != nil {
					t.Fatalf("remote Core status is not valid JSON: %v\n%s", err, stdout.String())
				}
				if !observed.Ready || observed.State != "running" || observed.Application != "onboard-native" {
					t.Fatalf("remote Core did not observe the deployed workload as ready: state=%q ready=%t application=%q checks=%+v", observed.State, observed.Ready, observed.Application, observed.Checks)
				}
				observedAttachment, workstationActor = verifyNativeWorkstationAttachment(t, ctx, observed)
			}
			if len(args) > 1 && args[1] == "plan" {
				var observed applicationLifecyclePlan
				if err := json.Unmarshal(stdout.Bytes(), &observed); err != nil || observed.Application != "onboard-native" || observed.Environment != "dev" {
					t.Fatalf("remote Core plan does not describe the selected application: %v\n%s", err, stdout.String())
				}
			}
			if len(args) > 1 && args[1] == "list" {
				var observed machineApplicationListResult
				if err := json.Unmarshal(stdout.Bytes(), &observed); err != nil || observed.ContractVersion != machine.ContractVersion {
					t.Fatalf("remote Core application list has no valid contract: %v\n%s", err, stdout.String())
				}
				found := false
				for _, item := range observed.Deployments {
					if item.Application == "onboard-native" && item.Environment == "dev" && item.Target == workstationTarget {
						found = true
					}
				}
				if !found {
					t.Fatalf("remote Core application list omitted the selected Target deployment: %s", stdout.String())
				}
			}
			if len(args) > 1 && args[1] == "doctor" {
				var observed applicationDoctorResult
				if err := json.Unmarshal(stdout.Bytes(), &observed); err != nil || !observed.Healthy || observed.Target != workstationTarget || observed.Application != "onboard-native" {
					t.Fatalf("remote Core doctor did not report a healthy selected Target application: %v\n%s", err, stdout.String())
				}
			}
		}
	})
	t.Run("PeerAttachment", func(t *testing.T) {
		if !applied || peerTarget == "" || workstationActor == "" {
			t.Fatal("both enrolled clients and the first applied revision are required")
		}
		t.Setenv("BASEHARBOR_STATE_DIR", peerRoot)
		t.Setenv("BASEHARBOR_TARGET", peerTarget)
		t.Chdir(t.TempDir())
		selector := repositoryAttachment{ApplicationID: observedAttachment.ApplicationID,
			Application: observedAttachment.Application, Environment: observedAttachment.Environment}
		attached, peerActor := readNativeWorkstationAttachment(t, ctx, selector)
		if peerActor == workstationActor || peerActor == "" {
			t.Fatal("the Core did not authenticate the second workstation independently")
		}
		if attached != observedAttachment {
			t.Fatal("the second checkout did not observe the same canonical application and applied revision")
		}
		if _, err := os.Stat(".baseharbor"); !os.IsNotExist(err) {
			t.Fatalf("reading the remote attachment wrote local application state or could not verify its absence: %v", err)
		}
	})
	t.Run("RemoteDestroy", func(t *testing.T) {
		if !applied || workstationTarget == "" {
			t.Fatal("remote application was not deployed by this test")
		}
		t.Setenv("BASEHARBOR_STATE_DIR", workstationRoot)
		t.Setenv("BASEHARBOR_TARGET", workstationTarget)
		t.Chdir(workloadDir)
		var stdout, stderr bytes.Buffer
		destroyCtx := withApplicationInput(ctx, strings.NewReader("y\ny\n"))
		if err := runWithIOAsTestOperator(destroyCtx, []string{"app", "setup", "destroy", "onboard-native", "--yes"}, &stdout, &stderr); err != nil {
			t.Fatalf("remote application destroy failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
		}
		if _, err := deployment.LoadConfig(); err != nil {
			t.Fatalf("remote destroy damaged the workstation's target configuration: %v", err)
		}
	})
}

func cleanupNativeWorkstationService(t *testing.T, target string) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	unitName := "baseharbor-core-" + target + ".service"
	unitPath := filepath.Join(home, ".config", "systemd", "user", unitName)
	if _, err := os.Lstat(unitPath); !os.IsNotExist(err) {
		t.Fatalf("isolated fixture needs a new managed service path: %v", err)
	}
	t.Cleanup(func() {
		info, err := os.Lstat(unitPath)
		if os.IsNotExist(err) {
			return
		}
		if err != nil || !info.Mode().IsRegular() {
			t.Errorf("cannot verify the isolated managed service file: %v", err)
			return
		}
		payload, err := os.ReadFile(unitPath)
		if err != nil || !strings.Contains(string(payload), "Description=BaseHarbor owned Core LAN HTTPS ("+target+")\n") {
			t.Errorf("isolated managed service does not have the expected owner: %v", err)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if output, err := exec.CommandContext(ctx, "systemctl", "--user", "disable", "--now", unitName).CombinedOutput(); err != nil {
			t.Errorf("remove the isolated Core service from systemd: %v: %s", err, output)
			return
		}
		if err := os.Remove(unitPath); err != nil {
			t.Errorf("remove the isolated Core service file: %v", err)
			return
		}
		if output, err := exec.CommandContext(ctx, "systemctl", "--user", "daemon-reload").CombinedOutput(); err != nil {
			t.Errorf("reload systemd after removing the isolated Core service: %v: %s", err, output)
		}
	})
}

func issueNativeWorkstationInvitation(t *testing.T, ctx context.Context, root, target, runtime, station string) (string, onboardingbundle.Bundle) {
	t.Helper()
	owned := filepath.Join(root, station)
	if err := os.Mkdir(owned, 0o700); err != nil {
		t.Fatal(err)
	}
	invitation := filepath.Join(owned, "invite.json")
	var out bytes.Buffer
	if err := runOnboardInvite(ctx, []string{"--target", target, "--name", "CI Workstation " + station,
		"--login", station, "--email", station + "@example.invalid", "--station", station,
		"--certificate-ttl", "5y", "--output", invitation}, &out); err != nil {
		t.Fatalf("Core cannot issue an invitation without hidden manual endpoint setup: %v", err)
	}
	bundle, err := onboardingbundle.Read(invitation, time.Now())
	if err != nil {
		t.Fatalf("invalid native private invitation: %v", err)
	}
	if bundle.RuntimeProvider != runtime || bundle.Station != station || bundle.CoreURL == "" || bundle.CoreInstallationID == "" {
		t.Fatal("invitation does not identify the expected workstation, native Core and runtime")
	}
	return invitation, bundle
}

func importNativeWorkstation(t *testing.T, stateRoot, invitation string) string {
	t.Helper()
	if invitation == "" {
		t.Fatal("Core did not create an invitation")
	}
	// Neither workstation receives the Core's state or the other client's credentials.
	if err := os.Chmod(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASEHARBOR_STATE_DIR", stateRoot)
	t.Setenv("BASEHARBOR_TARGET", "")
	var output bytes.Buffer
	// Start with an unprivileged workstation context. Host or test operator
	// credentials would hide the first-Target login dependency.
	importCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := runOnboardImport(importCtx, []string{invitation}, &output); err != nil {
		t.Fatalf("fresh workstation cannot enroll against the live Core: %v", err)
	}
	cfg, err := deployment.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range cfg.TargetNames() {
		resolved, err := cfg.ResolveTarget(target, "")
		if err == nil && resolved.AccessProvider == "baseharbor-core" {
			return target
		}
	}
	t.Fatal("import did not configure a remotely authenticated Core Target")
	return ""
}

func verifyNativeWorkstationAttachment(t *testing.T, ctx context.Context, status applicationStatusResult) (repositoryAttachmentResult, string) {
	t.Helper()
	applied := status.Versions.Stages.Applied
	if status.ApplicationID == "" || applied == nil || applied.MissingData || applied.Reference == "" {
		t.Fatal("remote status did not include a canonical application ID and applied revision")
	}
	selector := repositoryAttachment{ApplicationID: status.ApplicationID, Application: status.Application, Environment: status.Environment}
	attached, actor := readNativeWorkstationAttachment(t, ctx, selector)
	if attached.ApplicationID != selector.ApplicationID || attached.Application != selector.Application ||
		attached.Environment != selector.Environment || attached.Revision != applied.Reference {
		t.Fatal("remote attachment differs from the canonical applied identity")
	}
	return attached, actor
}

func readNativeWorkstationAttachment(t *testing.T, ctx context.Context, selector repositoryAttachment) (repositoryAttachmentResult, string) {
	t.Helper()
	target, err := effectiveTarget(ctx)
	if err != nil {
		t.Fatal(err)
	}
	core, err := dialVerifiedRemoteCore(ctx, target.Name, target.RuntimeProvider, target.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(selector)
	if err != nil {
		t.Fatal(err)
	}
	scope := machine.OperationContext{Application: selector.ApplicationID, Environment: selector.Environment, Target: target.Name}
	// Each subtest makes a new request under its own enrolled workstation.
	// The Core binds an accepted idempotency key to the original actor.
	requestKey := "native-onboarding-explicit-attachment-" + t.Name()
	execution, err := core.requestMachineExecution(ctx, "app.attach.inspect", scope, payload, requestKey)
	if err != nil {
		t.Fatal(err)
	}
	result, err := core.confirmRemoteExecutionSuccess(ctx, execution)
	if err != nil {
		t.Fatal(err)
	}
	var attached repositoryAttachmentResult
	if err := json.Unmarshal(result, &attached); err != nil {
		t.Fatalf("decode the authenticated attachment result: %v", err)
	}
	return attached, execution.Actor.Subject
}
