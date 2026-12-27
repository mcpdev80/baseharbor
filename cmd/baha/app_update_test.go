package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/delivery"
	"github.com/mcpdev80/baseharbor/internal/deployment"
)

func TestInspectGitApplicationUpdateDetectsFastForwardAndDirtyTree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
	remote := filepath.Join(t.TempDir(), "remote.git")
	mustGitUpdateTest(t, "", "init", "--bare", remote)
	seed := filepath.Join(t.TempDir(), "seed")
	mustGitUpdateTest(t, "", "init", "-b", "main", seed)
	configureGitUpdateTestIdentity(t, seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGitUpdateTest(t, seed, "add", "README.md")
	mustGitUpdateTest(t, seed, "commit", "-m", "initial")
	mustGitUpdateTest(t, seed, "remote", "add", "origin", remote)
	mustGitUpdateTest(t, seed, "push", "-u", "origin", "main")
	work := filepath.Join(t.TempDir(), "work")
	mustGitUpdateTest(t, "", "clone", "--branch", "main", remote, work)
	configureGitUpdateTestIdentity(t, work)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGitUpdateTest(t, seed, "add", "README.md")
	mustGitUpdateTest(t, seed, "commit", "-m", "upstream")
	mustGitUpdateTest(t, seed, "push", "origin", "main")
	state, err := inspectGitApplicationUpdate(context.Background(), work, true)
	if err != nil {
		t.Fatal(err)
	}
	if state.Branch != "main" || state.Upstream != "origin/main" || state.Remote != "origin" {
		t.Fatalf("unexpected Git tracking state: %#v", state)
	}
	if state.Relation != "update-available" || state.Dirty || state.Current == state.Target {
		t.Fatalf("expected clean fast-forward update: %#v", state)
	}
	if err := os.WriteFile(filepath.Join(work, "local.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	state, err = inspectGitApplicationUpdate(context.Background(), work, false)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Dirty || state.Relation != "update-available" {
		t.Fatalf("expected dirty tree with update available: %#v", state)
	}
	if len(state.DirtyEntries) != 1 || state.DirtyEntries[0].Status != "untracked" || state.DirtyEntries[0].Path != "local.txt" {
		t.Fatalf("unexpected dirty details: %#v", state.DirtyEntries)
	}
}

func TestParseGitDirtyEntriesClassifiesBaseHarborLocalState(t *testing.T) {
	entries := parseGitDirtyEntries(" M README.md\n?? local.txt\n?? .baseharbor/runtime.env\n")
	if len(entries) != 3 {
		t.Fatalf("entries = %#v", entries)
	}
	if entries[0].Status != "modified" || entries[0].Path != "README.md" {
		t.Fatalf("modified entry = %#v", entries[0])
	}
	if entries[1].Status != "untracked" || entries[1].BaseHarborLocal {
		t.Fatalf("untracked entry = %#v", entries[1])
	}
	if !entries[2].BaseHarborLocal || entries[2].Path != ".baseharbor/runtime.env" {
		t.Fatalf("BaseHarbor entry = %#v", entries[2])
	}
}

func TestFormatGitApplicationUpdateCheckExplainsDirtyBlockers(t *testing.T) {
	state := gitUpdateState{
		RepositoryRoot: "/repo",
		Branch:         "main",
		Upstream:       "origin/main",
		Current:        "aaa",
		Target:         "bbb",
		Dirty:          true,
		DirtyEntries: []gitDirtyEntry{
			{Status: "modified", Path: "README.md"},
			{Status: "untracked", Path: ".baseharbor/runtime.env", BaseHarborLocal: true},
		},
		Relation: "update-available",
	}
	var out strings.Builder
	formatGitApplicationUpdateCheck(&out, "demo", "dev", state)
	text := out.String()
	for _, wanted := range []string{"Blocking changes:", "modified", "README.md", "BaseHarbor local state", ".baseharbor/runtime.env"} {
		if !strings.Contains(text, wanted) {
			t.Fatalf("output missing %q: %s", wanted, text)
		}
	}
}

func TestInspectGitApplicationUpdateRejectsDetachedHead(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
	repo := filepath.Join(t.TempDir(), "repo")
	mustGitUpdateTest(t, "", "init", "-b", "main", repo)
	configureGitUpdateTestIdentity(t, repo)
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGitUpdateTest(t, repo, "add", "README.md")
	mustGitUpdateTest(t, repo, "commit", "-m", "initial")
	mustGitUpdateTest(t, repo, "checkout", "--detach")
	_, err := inspectGitApplicationUpdate(context.Background(), repo, false)
	if err == nil || !strings.Contains(err.Error(), "detached HEAD") {
		t.Fatalf("expected detached HEAD rejection, got %v", err)
	}
}

func TestParseAppUpdateOptionsEnforcesRecoveryChoiceRules(t *testing.T) {
	opts, err := parseAppUpdateOptions([]string{"--backup-password-file", "/tmp/password"})
	if err != nil || opts.BackupPasswordFile != "/tmp/password" || opts.NoBackup || opts.Check {
		t.Fatalf("unexpected parsed options: %#v err=%v", opts, err)
	}
	if _, err := parseAppUpdateOptions([]string{"--backup-password-file", "/tmp/password", "--no-backup"}); err == nil {
		t.Fatal("expected mutually exclusive recovery policy error")
	}
	if _, err := parseAppUpdateOptions([]string{"--check", "--no-backup"}); err == nil {
		t.Fatal("expected read-only check to reject backup options")
	}
}

func TestApplicationUpdateDurableStateDetection(t *testing.T) {
	if applicationUpdateHasDurableState(application.Manifest{}) {
		t.Fatal("empty manifest should not require a recovery point")
	}
	if !applicationUpdateHasDurableState(application.Manifest{Services: application.Services{SQL: true}}) {
		t.Fatal("PostgreSQL should be durable")
	}
	if !applicationUpdateHasDurableState(application.Manifest{Services: application.Services{Secrets: true}}) {
		t.Fatal("managed secrets should be durable")
	}
}

func TestApplicationUpdateCommandIsDiscoverable(t *testing.T) {
	root := rootCommand()
	var appFound, updateFound bool
	for _, child := range root.Children {
		if child.Name != "app" {
			continue
		}
		appFound = true
		for _, appChild := range child.Children {
			if appChild.Name == "update" {
				updateFound = true
				if appChild.Usage != "baha app update [--check] [--backup-password-file FILE | --no-backup] [--confirm-candidate DIGEST]" {
					t.Fatalf("unexpected update usage: %s", appChild.Usage)
				}
			}
		}
	}
	if !appFound || !updateFound {
		t.Fatalf("application update command not discoverable: app=%v update=%v", appFound, updateFound)
	}
}

// updateCandidateFixture builds a Git-backed application repository whose
// upstream carries one pushed update, inspects the clean fast-forward state and
// returns the clone, the seed checkout and the resolved identity the update
// consent gate validates against. The manifest is authored directly (no runtime
// state), so the fingerprint comparison sees exactly the tracked tree.
func updateCandidateFixture(t *testing.T) (work, seed string, state gitUpdateState, resolved resolvedApplication) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
	remote := filepath.Join(t.TempDir(), "remote.git")
	mustGitUpdateTest(t, "", "init", "--bare", remote)
	seed = filepath.Join(t.TempDir(), "seed")
	mustGitUpdateTest(t, "", "init", "-b", "main", seed)
	configureGitUpdateTestIdentity(t, seed)
	m := application.New("demo", "dev", false, false, false)
	if err := os.WriteFile(filepath.Join(seed, application.RepositoryManifestName), []byte(m.AuthoredYAML()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "compose.yaml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, ".env"), []byte("DEMO_ENV=seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGitUpdateTest(t, seed, "add", ".")
	mustGitUpdateTest(t, seed, "commit", "-m", "initial")
	mustGitUpdateTest(t, seed, "remote", "add", "origin", remote)
	mustGitUpdateTest(t, seed, "push", "-u", "origin", "main")
	work = filepath.Join(t.TempDir(), "work")
	mustGitUpdateTest(t, "", "clone", "--branch", "main", remote, work)
	configureGitUpdateTestIdentity(t, work)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGitUpdateTest(t, seed, "add", "README.md")
	mustGitUpdateTest(t, seed, "commit", "-m", "upstream")
	mustGitUpdateTest(t, seed, "push", "origin", "main")
	var err error
	state, err = inspectGitApplicationUpdate(context.Background(), work, true)
	if err != nil {
		t.Fatal(err)
	}
	if state.Relation != "update-available" || state.Dirty {
		t.Fatalf("expected clean fast-forward update: %#v", state)
	}
	manifest, err := application.LoadManifestFile(filepath.Join(work, application.RepositoryManifestName))
	if err != nil {
		t.Fatal(err)
	}
	// The authored manifest carries no app.id; identity resolution assigns it
	// from the protected store, exactly like the real repository flow.
	manifest.ApplicationID = m.ApplicationID
	resolved = resolvedApplication{
		FromRepository:      true,
		RepositoryRoot:      work,
		ManifestPath:        filepath.Join(work, application.RepositoryManifestName),
		Manifest:            manifest,
		Target:              deployment.ResolvedTarget{Name: "test-target"},
		DeploymentIdentity:  deployment.DeploymentIdentity{ApplicationID: manifest.ApplicationID, Target: "test-target", Application: manifest.Name, Environment: manifest.Environment},
		DeploymentStateRoot: t.TempDir(),
	}
	return work, seed, state, resolved
}

// TestApplicationUpdateCandidateConsentRefusesBeforeFastForward proves the
// update consent gate fails closed at the exact fetched target candidate:
// absent confirmation is the typed usage challenge carrying the exact target
// digest, a wrong digest is refused as stale, and neither refusal advances Git.
func TestApplicationUpdateCandidateConsentRefusesBeforeFastForward(t *testing.T) {
	work, _, state, resolved := updateCandidateFixture(t)
	ctx := context.Background()

	consentErr := requireApplicationUpdateCandidateConsent(ctx, resolved, state)
	if !errors.Is(consentErr, errConsentRequiredForCandidateSubmission) {
		t.Fatalf("absent consent not refused as candidate challenge: %v", consentErr)
	}
	fingerprint, fingerprintErr := applicationUpdateTargetFingerprint(ctx, resolved, state)
	if fingerprintErr != nil {
		t.Fatal(fingerprintErr)
	}
	submission := applicationUpdateTargetSubmission(resolved, fingerprint)
	want := delivery.CandidateConsentDigest(submission)
	if want == "" {
		t.Fatal("target candidate digest is empty")
	}
	if got := candidateConsentDigestFromError(consentErr); got != want {
		t.Fatalf("challenge digest %q != exact target candidate digest %q", got, want)
	}
	if head := mustGitUpdateTest(t, work, "rev-parse", "HEAD"); head != state.Current {
		t.Fatalf("HEAD advanced despite refused consent: %s", head)
	}

	wrong := strings.Repeat("0", 64)
	err := requireApplicationUpdateCandidateConsent(withCandidateConsentDigest(ctx, wrong), resolved, state)
	if !errors.Is(err, errCandidateConsentDigestMismatch) {
		t.Fatalf("wrong digest not refused as stale: %v", err)
	}
	if head := mustGitUpdateTest(t, work, "rev-parse", "HEAD"); head != state.Current {
		t.Fatalf("HEAD advanced despite stale consent: %s", head)
	}

	if err := requireApplicationUpdateCandidateConsent(withCandidateConsentDigest(ctx, want), resolved, state); err != nil {
		t.Fatalf("exact target confirmation rejected: %v", err)
	}
}

// TestApplicationUpdateTargetFingerprintEqualsAppliedFingerprint proves the
// read-only target candidate digest is exactly the digest the post-fast-forward
// apply binds: after the fast-forward, repositoryDesiredStateFingerprint over
// the working tree must equal the target fingerprint computed before it.
func TestApplicationUpdateTargetFingerprintEqualsAppliedFingerprint(t *testing.T) {
	work, _, state, resolved := updateCandidateFixture(t)
	ctx := context.Background()
	targetFingerprint, err := applicationUpdateTargetFingerprint(ctx, resolved, state)
	if err != nil {
		t.Fatal(err)
	}
	if targetFingerprint == "" {
		t.Fatal("target fingerprint is empty")
	}
	if err := revalidateApplicationUpdateGitState(ctx, state); err != nil {
		t.Fatal(err)
	}
	if err := fastForwardGitApplicationUpdate(ctx, state); err != nil {
		t.Fatal(err)
	}
	if head := mustGitUpdateTest(t, work, "rev-parse", "HEAD"); head != state.Target {
		t.Fatalf("unexpected HEAD after fast-forward: %s", head)
	}
	applied, err := repositoryDesiredStateFingerprint(ctx, resolved)
	if err != nil {
		t.Fatal(err)
	}
	if targetFingerprint != applied {
		t.Fatalf("target candidate fingerprint %q != applied fingerprint %q", targetFingerprint, applied)
	}
}

// TestApplicationUpdateCandidateConsentRejectsChangedTargetManifest proves a
// fetched target revision that declares a different application identity is
// refused before any mutation, even with an otherwise well-formed confirmation.
func TestApplicationUpdateCandidateConsentRejectsChangedTargetManifest(t *testing.T) {
	work, seed, _, resolved := updateCandidateFixture(t)
	ctx := context.Background()
	state, err := inspectGitApplicationUpdate(ctx, work, true)
	if err != nil {
		t.Fatal(err)
	}
	// Replace the upstream manifest with a different application identity.
	foreign := application.New("foreign", "dev", false, false, false)
	if err := os.WriteFile(filepath.Join(seed, application.RepositoryManifestName), []byte(foreign.AuthoredYAML()), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGitUpdateTest(t, seed, "add", application.RepositoryManifestName)
	mustGitUpdateTest(t, seed, "commit", "-m", "foreign identity")
	mustGitUpdateTest(t, seed, "push", "origin", "main")
	state, err = inspectGitApplicationUpdate(ctx, work, true)
	if err != nil {
		t.Fatal(err)
	}
	if state.Relation != "update-available" {
		t.Fatalf("expected clean fast-forward state: %#v", state)
	}
	fingerprint, err := applicationUpdateTargetFingerprint(ctx, resolved, state)
	if err == nil || !strings.Contains(err.Error(), "different application identity") {
		t.Fatalf("foreign target manifest not refused: fingerprint=%q err=%v", fingerprint, err)
	}
	if head := mustGitUpdateTest(t, work, "rev-parse", "HEAD"); head != state.Current {
		t.Fatalf("HEAD advanced despite foreign target manifest: %s", head)
	}
}

// TestApplicationUpdateRevalidateRejectsMovedUpstream proves the effect-boundary
// revalidation refuses the fast-forward once the fetched upstream no longer
// points at the exact preflight target revision.
func TestApplicationUpdateRevalidateRejectsMovedUpstream(t *testing.T) {
	work, seed, state, _ := updateCandidateFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(seed, "NOTES.md"), []byte("moved\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGitUpdateTest(t, seed, "add", "NOTES.md")
	mustGitUpdateTest(t, seed, "commit", "-m", "moved upstream")
	mustGitUpdateTest(t, seed, "push", "origin", "main")
	// A fetch inside the update worktree moves its upstream tracking ref.
	mustGitUpdateTest(t, work, "fetch", "origin", "main")
	if err := revalidateApplicationUpdateGitState(ctx, state); err == nil || !strings.Contains(err.Error(), "changed after preflight") {
		t.Fatalf("moved upstream not refused: %v", err)
	}
	if head := mustGitUpdateTest(t, work, "rev-parse", "HEAD"); head != state.Current {
		t.Fatalf("HEAD advanced despite refused revalidation: %s", head)
	}
}

func configureGitUpdateTestIdentity(t *testing.T, dir string) {
	t.Helper()
	mustGitUpdateTest(t, dir, "config", "user.name", "BaseHarbor Test")
	mustGitUpdateTest(t, dir, "config", "user.email", "baseharbor@example.invalid")
}

func mustGitUpdateTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	path, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(path, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return strings.TrimSpace(string(output))
}
