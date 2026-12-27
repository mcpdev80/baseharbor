package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/development"
	"github.com/mcpdev80/baseharbor/internal/runtimebroker"
)

const (
	repositoryAppliedFingerprintName        = "applied-desired-state.sha256"
	repositoryAppliedControlFingerprintName = "applied-control-state.sha256"
)

type repositoryUpDecision string

const (
	repositoryUpApply         repositoryUpDecision = "apply"
	repositoryUpWorkloadApply repositoryUpDecision = "workload-apply"
	repositoryUpStart         repositoryUpDecision = "start"
	repositoryUpNoop          repositoryUpDecision = "noop"
)

func decideRepositoryUp(state string, runtimeDefinitionOK, fingerprintMatch, controlFingerprintMatch bool) repositoryUpDecision {
	switch state {
	case "stopped":
		if fingerprintMatch {
			// Resume verifies the existing runtime definition before mutation.
			// A damaged generated file must not turn a resume into re-apply.
			return repositoryUpStart
		}
	case "running":
		if runtimeDefinitionOK && fingerprintMatch {
			return repositoryUpNoop
		}
		if runtimeDefinitionOK && controlFingerprintMatch {
			return repositoryUpWorkloadApply
		}
	}
	return repositoryUpApply
}

func repositoryAppliedFingerprintPath(files application.RuntimeFiles) string {
	return filepath.Join(files.Dir, repositoryAppliedFingerprintName)
}

func repositoryAppliedControlFingerprintPath(files application.RuntimeFiles) string {
	return filepath.Join(files.Dir, repositoryAppliedControlFingerprintName)
}

func repositoryControlStateFingerprint(resolved resolvedApplication) (string, error) {
	if !resolved.FromRepository {
		return "", nil
	}
	h, write := newCanonicalFingerprintHash()

	manifestPath := strings.TrimSpace(resolved.ManifestPath)
	if manifestPath == "" {
		return "", errors.New("repository application manifest path is unavailable")
	}
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", fmt.Errorf("read application contract for control fingerprint: %w", err)
	}
	write("baseharbor.yaml", manifest)
	if _, sourceModelPath, err := development.LoadSourceModel(resolved.ManifestPath); err == nil {
		data, readErr := os.ReadFile(sourceModelPath)
		if readErr != nil {
			return "", fmt.Errorf("read source identity model for control fingerprint: %w", readErr)
		}
		write(".baseharbor/sources.yaml", data)
	} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, development.ErrWorkspaceModelMissing) {
		return "", fmt.Errorf("load source identity model for control fingerprint: %w", err)
	}

	if data, err := os.ReadFile(repositoryInitEnvPathFromStateRoot(resolved.stateRoot())); err == nil {
		write(".baseharbor/init.env", data)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read repository deployment control state: %w", err)
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// newCanonicalFingerprintHash returns the SHA-256 hasher and its canonical
// name/data writer shared by every desired-state fingerprint derivation, so
// all fingerprint inputs are hashed with the exact same framing.
func newCanonicalFingerprintHash() (hash.Hash, func(string, []byte)) {
	h := sha256.New()
	write := func(name string, data []byte) {
		_, _ = io.WriteString(h, name)
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(data)
		_, _ = h.Write([]byte{0})
	}
	return h, write
}

func repositoryDesiredStateFingerprint(ctx context.Context, resolved resolvedApplication) (string, error) {
	if !resolved.FromRepository {
		return "", nil
	}
	repoRoot := resolved.repositoryRoot()
	h, write := newCanonicalFingerprintHash()

	if err := writeRepositoryTreeFingerprint(ctx, write, "canonical", repoRoot); err != nil {
		return "", err
	}
	if err := fingerprintResolvedWorkspace(ctx, resolved, write); err != nil {
		return "", fmt.Errorf("fingerprint multi-repository workspace: %w", err)
	}

	if data, err := os.ReadFile(repositoryInitEnvPathFromStateRoot(resolved.stateRoot())); err == nil {
		write(".baseharbor/init.env", data)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read repository deployment state: %w", err)
	}
	if data, err := os.ReadFile(filepath.Join(repoRoot, ".env")); err == nil {
		write(".env", data)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read repository compose environment: %w", err)
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeRepositoryTreeFingerprint(ctx context.Context, write func(string, []byte), logicalPrefix, root string) error {
	paths, err := repositoryTrackedAndUntrackedFiles(ctx, root)
	if err != nil {
		return err
	}
	for _, rel := range paths {
		path := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("inspect desired-state input %s: %w", rel, err)
		}
		label := filepath.ToSlash(rel)
		if strings.TrimSpace(logicalPrefix) != "" {
			label = strings.TrimSuffix(logicalPrefix, "/") + "/" + label
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// Hash the link itself, never the target. Following a source-tree
			// symlink here could read data outside the declared component root.
			target, err := os.Readlink(path)
			if err != nil {
				return fmt.Errorf("read desired-state symlink %s: %w", rel, err)
			}
			write(label, []byte("symlink:"+target))
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read desired-state input %s: %w", rel, err)
		}
		write(label, append([]byte("file:"), data...))
	}
	return nil
}

// revisionTreeEntry is one blob entry of a fetched Git revision.
type revisionTreeEntry struct {
	Mode string
	Path string
	SHA  string
}

// revisionTree is the read-only blob view of one fetched Git revision.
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

// loadRevisionTree reads one fetched revision's blob view via ls-tree plus one batched cat-file.
func loadRevisionTree(ctx context.Context, repoRoot, revision string) (*revisionTree, error) {
	raw, err := runGitOutput(ctx, repoRoot, nil, nil, "ls-tree", "-r", "-z", revision)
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
		var fields []string
		if tab >= 0 {
			fields = strings.Fields(chunk[:tab])
		}
		if tab < 0 || len(fields) != 3 {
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

// gitRevisionBlobContents reads the requested blobs in one `git cat-file --batch` process.
func gitRevisionBlobContents(ctx context.Context, repoRoot string, shas []string) (map[string][]byte, error) {
	if len(shas) == 0 {
		return map[string][]byte{}, nil
	}
	out, err := runGitOutput(ctx, repoRoot, strings.NewReader(strings.Join(shas, "\n")+"\n"), nil, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	data := []byte(out)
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

// loadRevisionSourceModel validates the fetched target revision's source model
// through the same development loader, staged in a private temporary directory.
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

func fingerprintResolvedWorkspace(ctx context.Context, resolved resolvedApplication, write func(string, []byte)) error {
	model, sourceModelPath, err := development.LoadSourceModel(resolved.ManifestPath)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, development.ErrWorkspaceModelMissing) {
		return nil
	}
	if err != nil {
		return err
	}
	data, err := os.ReadFile(sourceModelPath)
	if err != nil {
		return fmt.Errorf("read canonical source model: %w", err)
	}
	return fingerprintWorkspaceSources(ctx, resolved, write, model, data)
}

// fingerprintWorkspaceSources writes the canonical fingerprint of one resolved
// workspace: the source model itself plus every component's source identity
// and source tree. Both the working-tree desired-state fingerprint and the
// read-only fetched-target candidate fingerprint bind through this one helper,
// so the shown and bound digests can never diverge.
func fingerprintWorkspaceSources(ctx context.Context, resolved resolvedApplication, write func(string, []byte), model development.SourceModel, modelData []byte) error {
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
		if err := writeComponentSourceIdentity(write, component); err != nil {
			return err
		}
		if component.Type == development.SourceRepository || component.Type == development.SourceLocal {
			if err := writeRepositoryTreeFingerprint(ctx, write, "component/"+component.Component+"/source", component.Root); err != nil {
				return fmt.Errorf("fingerprint component %s source: %w", component.Component, err)
			}
		}
	}
	return nil
}

// writeComponentSourceIdentity writes one component's canonical source
// identity JSON under its logical fingerprint label.
func writeComponentSourceIdentity(write func(string, []byte), component development.ResolvedComponentSource) error {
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
	return nil
}

func repositoryTrackedAndUntrackedFiles(ctx context.Context, repoRoot string) ([]string, error) {
	out, err := gitOutput(ctx, repoRoot, "ls-files", "--cached", "--others", "--exclude-standard")
	if err == nil {
		lines := strings.Split(strings.TrimSpace(out), "\n")
		paths := make([]string, 0, len(lines))
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, ".baseharbor/") {
				continue
			}
			paths = append(paths, filepath.ToSlash(line))
		}
		sort.Strings(paths)
		return paths, nil
	}

	var paths []string
	err = filepath.WalkDir(repoRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", ".baseharbor", "node_modules", ".next", "dist", "build", "target", ".venv", "venv", "__pycache__":
				if rel != "." {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if entry.Type().IsRegular() || entry.Type()&os.ModeSymlink != 0 {
			paths = append(paths, rel)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("enumerate repository desired-state inputs: %w", err)
	}
	sort.Strings(paths)
	return paths, nil
}

func repositoryFingerprintMatches(ctx context.Context, resolved resolvedApplication, files application.RuntimeFiles) (bool, error) {
	expected, err := os.ReadFile(repositoryAppliedFingerprintPath(files))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	current, err := repositoryDesiredStateFingerprint(ctx, resolved)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(expected)) == current, nil
}

func repositoryControlFingerprintMatches(resolved resolvedApplication, files application.RuntimeFiles) (bool, error) {
	expected, err := os.ReadFile(repositoryAppliedControlFingerprintPath(files))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	current, err := repositoryControlStateFingerprint(resolved)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(expected)) == current, nil
}

func writeRepositoryFingerprint(path, digest string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(digest+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func recordRepositoryAppliedFingerprint(ctx context.Context, resolved resolvedApplication, files application.RuntimeFiles) error {
	if !resolved.FromRepository {
		return nil
	}
	digest, err := repositoryDesiredStateFingerprint(ctx, resolved)
	if err != nil {
		return err
	}
	controlDigest, err := repositoryControlStateFingerprint(resolved)
	if err != nil {
		return err
	}
	if err := writeRepositoryFingerprint(repositoryAppliedFingerprintPath(files), digest); err != nil {
		return err
	}
	if err := writeRepositoryFingerprint(repositoryAppliedControlFingerprintPath(files), controlDigest); err != nil {
		return err
	}
	return nil
}

func repositoryUpCurrentDecision(ctx context.Context, resolved resolvedApplication) (repositoryUpDecision, application.RuntimeFiles, error) {
	files, err := application.ExistingRuntimeFiles(resolved.Store, resolved.Manifest)
	if errors.Is(err, application.ErrRuntimeNotApplied) {
		return repositoryUpApply, application.RuntimeFiles{}, nil
	}
	if err != nil {
		return repositoryUpApply, application.RuntimeFiles{}, err
	}

	runtimeDefinitionOK := application.CheckManagedRuntimeDefinition(files, resolved.Manifest) == nil
	if application.RequiresRuntimeBroker(resolved.Manifest) && runtimebroker.IsMutableDevelopmentImage(os.Getenv("BASEHARBOR_RUNTIME_IMAGE")) {
		// A moving development tag cannot be proven current without consulting
		// the registry. Force the normal convergence path; it performs the pull,
		// recreation and compatibility verification before reporting READY.
		return repositoryUpApply, files, nil
	}
	fingerprintMatch, err := repositoryFingerprintMatches(ctx, resolved, files)
	if err != nil {
		return repositoryUpApply, files, err
	}
	controlFingerprintMatch, err := repositoryControlFingerprintMatches(resolved, files)
	if err != nil {
		return repositoryUpApply, files, err
	}
	status, err := collectApplicationStatus(ctx, resolved.Store, nil)
	if err != nil {
		return repositoryUpApply, files, nil
	}
	if status.State == "running" && !status.Ready {
		return repositoryUpApply, files, nil
	}
	decision := decideRepositoryUp(status.State, runtimeDefinitionOK, fingerprintMatch, controlFingerprintMatch)
	if decision == repositoryUpApply {
		return decision, files, nil
	}
	// Provider selection and protected bindings can change independently of
	// repository files. A restart, no-op or workload-only apply must not
	// report success before the normal lifecycle reviews those consequences.
	plan, err := buildResolvedApplicationPlan(ctx, resolved)
	if err != nil {
		return repositoryUpApply, files, err
	}
	if !plan.ProviderPlan.Complete || plan.ProviderPlan.Impact != nil {
		return repositoryUpApply, files, nil
	}
	return decision, files, nil
}
