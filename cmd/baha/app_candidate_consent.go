package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/delivery"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/development"
)

var candidateConsentDigestPattern = regexp.MustCompile(`(^|[[:space:]])--confirm-candidate[[:space:]]+([0-9a-f]{64})([[:space:]]|$)`)

// candidateConsentDigestFromError returns only the exact digest supplied by
// the candidate-consent UsageError. Other errors never trigger an interactive
// retry from the New wizard.
func candidateConsentDigestFromError(err error) string {
	var usage *cli.UsageError
	if !errors.As(err, &usage) {
		return ""
	}
	match := candidateConsentDigestPattern.FindStringSubmatch(usage.Hint)
	if len(match) != 4 {
		return ""
	}
	return match[2]
}

// candidateConsentOverrideKey carries the operator-provided candidate digest
// (--confirm-candidate) through the apply lifecycle. The zero value means no
// explicit consent was supplied; the repository apply path then fails closed
// before writing any deployment state.
type candidateConsentOverrideKey struct{}

// withCandidateConsentDigest stores a raw confirm digest on the context. An
// empty or whitespace-only digest is a no-op so callers can always pass the
// possibly-unparsed flag value.
func withCandidateConsentDigest(ctx context.Context, digest string) context.Context {
	if strings.TrimSpace(digest) == "" {
		return ctx
	}
	return context.WithValue(ctx, candidateConsentOverrideKey{}, strings.TrimSpace(digest))
}

func withRuntimeUpCandidateConsent(ctx context.Context, opts runtimeUpOptions) context.Context {
	return withCandidateConsentDigest(ctx, opts.CandidateConsent)
}

func clearCandidateConsentDigest(ctx context.Context) context.Context {
	return context.WithValue(ctx, candidateConsentOverrideKey{}, "")
}

// candidateConsentOverride returns the raw confirm digest from the context, or
// an empty string when none was supplied.
func candidateConsentOverride(ctx context.Context) string {
	value, _ := ctx.Value(candidateConsentOverrideKey{}).(string)
	return strings.TrimSpace(value)
}

// promptConfirmCandidateSubmission shows the exact candidate identity that will
// be bound to this deployment before any state is written. For a
// repository-owned candidate submission it prints the canonical content hash so
// the operator can confirm it and pass --confirm-candidate with that digest;
// the apply then fails closed without that flag. Non-candidate sources are
// unaffected.
//
// The displayed digest is derived from the SAME desired-state input the write
// binds: repositoryDesiredStateFingerprint(ctx, resolved) — the one helper both
// recordDeploymentBeforeMutation (the candidate choke point) and this prompt run
// over the same resolved application. The prompt never reads the persisted
// DeploymentRecord.Source.Digest, so an already-recorded pending record can no
// longer freeze the shown identity at an old digest: every re-run recomputes
// from the current source. A nil record still fingerprints the freshly resolved
// source, so a nil-record prompt shows the digest of the new submission, not
// an empty value.
func promptConfirmCandidateSubmission(ctx context.Context, resolved resolvedApplication, out io.Writer) {
	submission, current := candidateSubmissionForResolvedApp(ctx, resolved)
	if submission.SourceRevision == "" {
		return
	}
	// Derive the bound digest from the same helper finalizeCandidateConsent
	// uses for the same submission, so the digest shown here is exactly the
	// digest the write binds.
	digest := delivery.CandidateConsentDigest(submission)
	if digest == "" {
		return
	}
	fmt.Fprintf(out, "\nCandidate to bind for confirmation:\n")
	fmt.Fprintf(out, "  app.id      %s\n", submission.ApplicationID)
	fmt.Fprintf(out, "  target.name %s\n", submission.TargetName)
	fmt.Fprintf(out, "  source %s\n", current)
	fmt.Fprintf(out, "  confirm-hash %s\n", digest)
	fmt.Fprintf(out, "\nThis candidate requires explicit confirmation before deployment.\n")
	fmt.Fprintf(out, "To proceed, re-run with --confirm-candidate %s to acknowledge this exact submission.\n", digest)
}

// candidateSubmissionForResolved builds the repository-owned CandidateSubmission
// for a resolved application the SAME way recordDeploymentBeforeMutation binds
// it: the source revision is repositoryDesiredStateFingerprint(ctx, resolved),
// not the persisted DeploymentRecord.Source.Digest. It returns the submission
// together with the exact revision string that is shown to the operator, so the
// prompt and the write fingerprint the same input over the same resolved
// application. A nil record is handled transparently — the fingerprint is still
// computed from the freshly resolved source, so a nil-record prompt shows the
// new submission's digest rather than an empty value.
func candidateSubmissionForResolvedApp(ctx context.Context, resolved resolvedApplication) (delivery.CandidateSubmission, string) {
	identity := resolved.DeploymentRecord
	if identity == nil {
		identity = &deployment.DeploymentRecord{
			Identity: resolved.DeploymentIdentity,
			Source:   deployment.DeploymentSource{Kind: "repository", Repository: resolved.repositoryRoot()},
		}
	}
	revision := identity.Source.Digest
	fingerprint, fingerprintErr := repositoryDesiredStateFingerprint(ctx, resolved)
	if fingerprintErr == nil && fingerprint != "" {
		// The write binds this fingerprint; the prompt must show the same digest,
		// even when the persisted record already carries a different (older) digest.
		revision = fingerprint
	}
	submission := delivery.CandidateSubmission{
		ContractVersion:  delivery.CandidateContractVersion,
		ApplicationID:    identity.Identity.ApplicationID,
		TargetName:       identity.Identity.Target,
		SourceRepository: resolved.repositoryRoot(),
		SourceRevision:   revision,
		ImageDigest:      "",
	}
	return submission, revision
}

// finalizeCandidateConsent turns a non-empty operator confirm into an explicit
// operator/automation consent whose Digest is the canonical content-hash of the
// validated submission. It binds the computed digest (not the raw value the
// operator supplied), so the persisted consent always carries exactly the
// submission identity that was validated — a wrong or absent digest can never be
// persisted. An empty confirm returns nil, which the apply path rejects before
// persisting.
//
// The digest the operator confirmed is never trusted as-is: the helper computes
// the digest of the exact submission being bound and compares it against the
// supplied confirm in constant time. A mismatch is a contract violation and is
// rejected before any state is written, so a stale, partial, or forged confirm
// can never bind a submission. The prompt (promptConfirmCandidateSubmission)
// derives the displayed digest from this same helper with this same submission,
// so the shown digest always equals the bound digest.
// missingCandidateConsentError builds the clean usage error returned when a
// repository-owned apply has no explicit --confirm-candidate. The message
// prints the EXACT confirm-hash the candidate would bind, so automation can
// parse the value and re-run with that exact digest. It is a *cli.UsageError
// (exit 2), never a runtime failure, and never a stack trace.
func missingCandidateConsentError(submission delivery.CandidateSubmission) error {
	digest := delivery.CandidateConsentDigest(submission)
	message := "candidate submission requires an explicit operator/automation consent (--confirm-candidate); refusing to record deployment state"
	hint := "Re-run with --confirm-candidate " + digest + " to acknowledge this exact submission."
	return fmt.Errorf("%w: %w", errConsentRequiredForCandidateSubmission, usageError(message, hint))
}

func finalizeCandidateConsent(rawDigest, by string, submission delivery.CandidateSubmission) (*delivery.CandidateConsent, error) {
	if strings.TrimSpace(rawDigest) == "" {
		return nil, nil
	}
	if strings.TrimSpace(by) == "" {
		by = "operator"
	}
	// Single source of truth: the digest bound to the submission this leaf
	// validated, derived from the same helper the prompt prints.
	computed := delivery.CandidateConsentDigest(submission)
	if computed == "" {
		return nil, errConsentRequiredForCandidateSubmission
	}
	// Fail closed: the operator's confirm must match the submission identity
	// exactly (constant-time to avoid leaking the digest via timing).
	if !delivery.ConstantTimeDigestMatch(strings.TrimSpace(rawDigest), computed) {
		return nil, errCandidateConsentDigestMismatch
	}
	return &delivery.CandidateConsent{
		By:     by,
		At:     time.Now().UTC(),
		Digest: computed,
	}, nil
}

// requireApplicationUpdateCandidateConsent verifies the operator's exact
// candidate confirmation against the FETCHED TARGET revision before any
// backup or fast-forward mutation. The candidate this update binds is the
// target tree's canonical fingerprint — the same input the post-ff apply
// binds through recordDeploymentBeforeMutation — derived read-only from the
// fetched Git tree, never from a mutable branch name or a temporary path.
// Absent confirmation is the exact typed usage challenge carrying the target
// digest; a stale or wrong digest is refused with the refreshed challenge.
// Nothing advances Git and no deployment state is written on refusal.
func requireApplicationUpdateCandidateConsent(ctx context.Context, resolved resolvedApplication, state gitUpdateState) error {
	fingerprint, err := applicationUpdateTargetFingerprint(ctx, resolved, state)
	if err != nil {
		return err
	}
	submission := applicationUpdateTargetSubmission(resolved, fingerprint)
	rawDigest := candidateConsentOverride(ctx)
	if strings.TrimSpace(rawDigest) == "" {
		return missingCandidateConsentError(submission)
	}
	consent, err := finalizeCandidateConsent(rawDigest, "operator", submission)
	if err != nil {
		if errors.Is(err, errCandidateConsentDigestMismatch) {
			return staleCandidateConsentError(submission)
		}
		return err
	}
	return submission.Validate(consent)
}

// applicationUpdateTargetSubmission builds the candidate submission the
// post-fast-forward apply will bind, with the source revision pinned to the
// exact fetched target fingerprint. The identity fields mirror
// candidateSubmissionForResolvedApp so the shown digest equals the bound
// digest; no mutable branch/tag or temporary-path identity ever substitutes.
func applicationUpdateTargetSubmission(resolved resolvedApplication, fingerprint string) delivery.CandidateSubmission {
	identity := resolved.DeploymentRecord
	if identity == nil {
		identity = &deployment.DeploymentRecord{
			Identity: resolved.DeploymentIdentity,
			Source:   deployment.DeploymentSource{Kind: "repository", Repository: resolved.repositoryRoot()},
		}
	}
	return delivery.CandidateSubmission{
		ContractVersion:  delivery.CandidateContractVersion,
		ApplicationID:    identity.Identity.ApplicationID,
		TargetName:       identity.Identity.Target,
		SourceRepository: resolved.repositoryRoot(),
		SourceRevision:   fingerprint,
		ImageDigest:      "",
	}
}

// revalidateApplicationUpdateGitState revalidates the exact preflight Git
// identity immediately before the fast-forward effect: HEAD must still be the
// inspected current revision, the working tree must still be clean, and the
// configured upstream must still point at the exact fetched target revision.
func revalidateApplicationUpdateGitState(ctx context.Context, state gitUpdateState) error {
	current, err := gitOutput(ctx, state.RepositoryRoot, "rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("verify current Git revision immediately before update: %w", err)
	}
	if strings.TrimSpace(current) != state.Current {
		return fmt.Errorf("Git HEAD changed after preflight; expected %s, found %s", state.Current, strings.TrimSpace(current))
	}
	status, err := gitOutput(ctx, state.RepositoryRoot, "status", "--porcelain=v1", "--untracked-files=normal")
	if err != nil {
		return fmt.Errorf("verify Git working tree immediately before update: %w", err)
	}
	if strings.TrimSpace(status) != "" {
		return errors.New("Git working tree changed after preflight; automatic update aborted")
	}
	upstream, err := gitOutput(ctx, state.RepositoryRoot, "rev-parse", state.Upstream)
	if err != nil {
		return fmt.Errorf("revalidate fetched upstream %s: %w", state.Upstream, err)
	}
	if strings.TrimSpace(upstream) != state.Target {
		return fmt.Errorf("fetched upstream %s changed after preflight; expected target %s, found %s", state.Upstream, state.Target, strings.TrimSpace(upstream))
	}
	return nil
}

// revisionTreeEntry is one blob entry of a fetched Git revision.
type revisionTreeEntry struct {
	Mode string
	Path string
	SHA  string
}

// revisionTree is the read-only blob view of one fetched Git revision, used to
// derive the update candidate identity without touching the working tree.
type revisionTree struct {
	entries []revisionTreeEntry
	byPath  map[string]revisionTreeEntry
	blobs   map[string][]byte
}

// blob returns the content of one revision-tree path, if the revision tracks it.
func (t *revisionTree) blob(path string) ([]byte, bool) {
	entry, ok := t.byPath[path]
	if !ok {
		return nil, false
	}
	content, ok := t.blobs[entry.SHA]
	return content, ok
}

// loadRevisionTree reads the immutable blob view of one fetched revision with
// a single ls-tree listing plus one batched cat-file process.
func loadRevisionTree(ctx context.Context, repoRoot, revision string) (*revisionTree, error) {
	raw, err := gitOutputBytes(ctx, repoRoot, "ls-tree", "-r", "-z", revision)
	if err != nil {
		return nil, fmt.Errorf("read fetched target revision %s tree: %w", revision, err)
	}
	tree := &revisionTree{byPath: map[string]revisionTreeEntry{}, blobs: map[string][]byte{}}
	seenSHA := map[string]bool{}
	var shas []string
	for _, chunk := range strings.Split(raw, "\x00") {
		if chunk == "" {
			continue
		}
		tab := strings.Index(chunk, "\t")
		if tab < 0 {
			return nil, fmt.Errorf("parse fetched target revision %s tree entry", revision)
		}
		fields := strings.Fields(chunk[:tab])
		if len(fields) != 3 {
			return nil, fmt.Errorf("parse fetched target revision %s tree entry", revision)
		}
		entry := revisionTreeEntry{Mode: fields[0], SHA: fields[2], Path: chunk[tab+1:]}
		if entry.Path == "" || strings.HasPrefix(entry.Path, "/") {
			return nil, errors.New("invalid path in fetched target revision tree")
		}
		tree.entries = append(tree.entries, entry)
		tree.byPath[filepath.ToSlash(entry.Path)] = entry
		if !seenSHA[entry.SHA] {
			seenSHA[entry.SHA] = true
			shas = append(shas, entry.SHA)
		}
	}
	sort.Slice(tree.entries, func(i, j int) bool { return tree.entries[i].Path < tree.entries[j].Path })
	blobs, err := gitRevisionBlobContents(ctx, repoRoot, shas)
	if err != nil {
		return nil, err
	}
	tree.blobs = blobs
	return tree, nil
}

// gitRevisionBlobContents reads the requested blobs of one repository in a
// single `git cat-file --batch` process, keyed by object ID.
func gitRevisionBlobContents(ctx context.Context, repoRoot string, shas []string) (map[string][]byte, error) {
	if len(shas) == 0 {
		return map[string][]byte{}, nil
	}
	path, err := exec.LookPath("git")
	if err != nil {
		return nil, errors.New("git executable not found")
	}
	cmd := exec.CommandContext(ctx, path, "cat-file", "--batch")
	cmd.Dir = repoRoot
	cmd.Stdin = strings.NewReader(strings.Join(shas, "\n") + "\n")
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return nil, errors.New(detail)
	}
	data := stdout.Bytes()
	contents := make(map[string][]byte, len(shas))
	pos := 0
	for _, sha := range shas {
		nl := bytes.IndexByte(data[pos:], '\n')
		if nl < 0 {
			return nil, fmt.Errorf("read fetched target revision blob %s", sha)
		}
		header := string(data[pos : pos+nl])
		pos += nl + 1
		fields := strings.Fields(header)
		if len(fields) == 2 && fields[1] == "missing" {
			return nil, fmt.Errorf("fetched target revision blob %s is missing", sha)
		}
		if len(fields) != 3 {
			return nil, fmt.Errorf("parse fetched target revision blob header %q", header)
		}
		var size int
		if _, err := fmt.Sscanf(fields[2], "%d", &size); err != nil {
			return nil, fmt.Errorf("parse fetched target revision blob size %q", fields[2])
		}
		if pos+size > len(data) {
			return nil, fmt.Errorf("read fetched target revision blob %s", sha)
		}
		contents[sha] = data[pos : pos+size]
		pos += size + 1
	}
	return contents, nil
}

// gitOutputBytes runs a Git command and returns its raw stdout without trimming,
// for machine-readable output such as NUL-separated ls-tree entries.
func gitOutputBytes(ctx context.Context, dir string, args ...string) (string, error) {
	path, err := exec.LookPath("git")
	if err != nil {
		return "", errors.New("git executable not found")
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader("")
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return "", errors.New(detail)
	}
	return stdout.String(), nil
}

// applicationUpdateTargetFingerprint derives the exact desired-state fingerprint
// of the fetched target revision with the same canonical input sequence
// repositoryDesiredStateFingerprint binds for the post-fast-forward apply:
// the target tree without .baseharbor/, the workspace source model, the state
// root's .baseharbor/init.env and the .env tracked at the target (or the
// working-tree .env when the target does not track one). The working tree is
// never required to be at the target revision: every tracked input is read
// from the immutable fetched Git objects.
func applicationUpdateTargetFingerprint(ctx context.Context, resolved resolvedApplication, state gitUpdateState) (string, error) {
	tree, err := loadRevisionTree(ctx, state.RepositoryRoot, state.Target)
	if err != nil {
		return "", err
	}
	// The target revision must carry the exact application identity this update
	// resolved: the same manifest file the working tree declares at the current
	// revision (the file resolved.Manifest was resolved from). A replaced or
	// differently declared manifest upstream is refused before any mutation. The
	// application id itself lives in the protected store, never in the Git
	// tree; a declared id still has to match.
	manifestRel := application.RepositoryManifestName
	if resolved.ManifestPath != "" {
		if rel, relErr := filepath.Rel(state.RepositoryRoot, resolved.ManifestPath); relErr == nil {
			manifestRel = filepath.ToSlash(rel)
		}
	}
	manifestData, ok := tree.blob(manifestRel)
	if !ok {
		return "", fmt.Errorf("fetched target revision %s has no application manifest %s; refusing the update", state.Target, manifestRel)
	}
	targetManifest, err := application.ParseYAML(string(manifestData))
	if err != nil {
		return "", fmt.Errorf("parse application manifest of fetched target revision %s: %w", state.Target, err)
	}
	currentManifestData, err := os.ReadFile(resolved.ManifestPath)
	if err != nil {
		return "", fmt.Errorf("read current application manifest %s: %w", resolved.ManifestPath, err)
	}
	currentManifest, err := application.ParseYAML(string(currentManifestData))
	if err != nil {
		return "", fmt.Errorf("parse current application manifest %s: %w", resolved.ManifestPath, err)
	}
	if targetManifest.Name != currentManifest.Name ||
		targetManifest.Environment != currentManifest.Environment ||
		targetManifest.ApplicationID != currentManifest.ApplicationID {
		return "", fmt.Errorf("fetched target revision %s declares a different application identity (name %q, environment %q, app.id %q); refusing the update",
			state.Target, targetManifest.Name, targetManifest.Environment, targetManifest.ApplicationID)
	}

	h := sha256.New()
	write := func(name string, data []byte) {
		_, _ = io.WriteString(h, name)
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(data)
		_, _ = h.Write([]byte{0})
	}
	for _, entry := range tree.entries {
		if strings.HasPrefix(entry.Path, ".baseharbor/") {
			continue
		}
		content, ok := tree.blobs[entry.SHA]
		if !ok {
			return "", fmt.Errorf("read fetched target revision blob %s:%s", state.Target, entry.Path)
		}
		label := "canonical/" + filepath.ToSlash(entry.Path)
		switch entry.Mode {
		case "120000":
			// Hash the link itself, never a target outside the declared root.
			write(label, []byte("symlink:"+string(content)))
		case "100644", "100755":
			write(label, append([]byte("file:"), content...))
		default:
			// Gitlinks and other non-file entries contribute nothing, exactly
			// like the working-tree fingerprint skips non-regular files.
		}
	}
	if err := fingerprintUpdateTargetWorkspace(ctx, resolved, write, tree); err != nil {
		return "", fmt.Errorf("fingerprint multi-repository workspace: %w", err)
	}
	if data, err := os.ReadFile(repositoryInitEnvPathFromStateRoot(resolved.stateRoot())); err == nil {
		write(".baseharbor/init.env", data)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read repository deployment state: %w", err)
	}
	if content, ok := tree.blob(".env"); ok {
		write(".env", content)
	} else if data, err := os.ReadFile(filepath.Join(resolved.repositoryRoot(), ".env")); err == nil {
		write(".env", data)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read repository compose environment: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// fingerprintUpdateTargetWorkspace mirrors fingerprintResolvedWorkspace over
// the fetched target revision: the source model is the target's tracked
// .baseharbor/sources.yaml when the target carries one, otherwise the current
// on-disk model (which the fast-forward cannot change). Component identity and
// component source trees resolve exactly like the working-tree fingerprint.
func fingerprintUpdateTargetWorkspace(ctx context.Context, resolved resolvedApplication, write func(string, []byte), tree *revisionTree) error {
	var (
		model     development.SourceModel
		modelData []byte
	)
	if data, ok := tree.blob(development.SourceModelRelativePath); ok {
		loaded, err := loadRevisionSourceModel(tree)
		if err != nil {
			return err
		}
		model = loaded
		modelData = data
	} else {
		loaded, sourceModelPath, err := development.LoadSourceModel(resolved.ManifestPath)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, development.ErrWorkspaceModelMissing) {
			return nil
		}
		if err != nil {
			return err
		}
		model = loaded
		data, err := os.ReadFile(sourceModelPath)
		if err != nil {
			return fmt.Errorf("read canonical source model: %w", err)
		}
		modelData = data
	}
	if model.Application != resolved.Manifest.Name {
		return fmt.Errorf("source model application %q does not match application manifest %q", model.Application, resolved.Manifest.Name)
	}
	write("portable/.baseharbor/sources.yaml", modelData)

	mapping, _, err := development.LoadWorkspaceMapping(resolved.ManifestPath, resolved.Manifest.Name)
	if err != nil {
		return err
	}
	workspace, err := development.ResolveWorkspace(resolved.ManifestPath, model, mapping)
	if err != nil {
		return err
	}
	for _, component := range workspace.Components {
		identity, err := json.Marshal(struct {
			Component string                 `json:"component"`
			Source    string                 `json:"source"`
			Type      development.SourceKind `json:"type"`
			Identity  string                 `json:"identity"`
			Ref       string                 `json:"ref,omitempty"`
			SubPath   string                 `json:"sub_path,omitempty"`
			Image     string                 `json:"image,omitempty"`
		}{
			Component: component.Component,
			Source:    component.Source,
			Type:      component.Type,
			Identity:  component.Identity,
			Ref:       component.Ref,
			SubPath:   component.SubPath,
			Image:     component.Image,
		})
		if err != nil {
			return err
		}
		write("component/"+component.Component+"/source-identity.json", identity)
		if component.Type == development.SourceRepository || component.Type == development.SourceLocal {
			if err := writeRepositoryTreeFingerprint(ctx, write, "component/"+component.Component+"/source", component.Root); err != nil {
				return fmt.Errorf("fingerprint component %s source: %w", component.Component, err)
			}
		}
	}
	return nil
}

// loadRevisionSourceModel parses and validates the fetched target revision's
// source model through the same development loader the working-tree path uses,
// by staging the target blob at the loader's expected layout in a private
// temporary directory. The model never enters any persisted state.
func loadRevisionSourceModel(tree *revisionTree) (development.SourceModel, error) {
	data, _ := tree.blob(development.SourceModelRelativePath)
	dir, err := os.MkdirTemp("", "baseharbor-target-source-model")
	if err != nil {
		return development.SourceModel{}, err
	}
	defer os.RemoveAll(dir)
	modelDir := filepath.Join(dir, ".baseharbor")
	if err := os.MkdirAll(modelDir, 0o700); err != nil {
		return development.SourceModel{}, err
	}
	if err := os.WriteFile(filepath.Join(modelDir, "sources.yaml"), data, 0o600); err != nil {
		return development.SourceModel{}, err
	}
	model, _, err := development.LoadSourceModel(filepath.Join(dir, application.RepositoryManifestName))
	return model, err
}
