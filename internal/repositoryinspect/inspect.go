package repositoryinspect

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"go.yaml.in/yaml/v3"
)

const (
	maxInspectionFileSize   = 2 << 20
	maxInspectionFiles      = 10000
	maxInspectionTotalBytes = 64 << 20
	maxInspectionDepth      = 64
)

type inspectionBudget struct {
	files int
	bytes int64
}

func (b *inspectionBudget) add(size int64) error {
	b.files++
	if b.files > maxInspectionFiles {
		return fmt.Errorf("repository inspection file limit exceeded: more than %d relevant files", maxInspectionFiles)
	}
	b.bytes += size
	if b.bytes > maxInspectionTotalBytes {
		return fmt.Errorf("repository inspection size limit exceeded: more than %d bytes of relevant files", maxInspectionTotalBytes)
	}
	return nil
}

var ignoredDirectories = map[string]struct{}{
	".git": {}, ".baseharbor": {}, "node_modules": {}, "vendor": {},
	"dist": {}, "build": {}, ".venv": {}, "venv": {}, "__pycache__": {},
}

func DefaultEngine() Engine {
	return Engine{Detectors: []Detector{
		sqlDetector{},
		keyValueDetector{},
		documentDatabaseDetector{},
		secretsDetector{},
		httpExposureDetector{},
		objectStorageDetector{},
		openMetricsDetector{},
		otlpDetector{},
		runtimeAPIDetector{},
	}}
}

func Inspect(ctx context.Context, root string) (Result, error) {
	return DefaultEngine().Inspect(ctx, root)
}

func (e Engine) Inspect(ctx context.Context, root string) (Result, error) {
	absRoot, err := resolveInspectionRoot(root)
	if err != nil {
		return Result{}, err
	}

	snapshot, artifacts, err := collectSnapshot(ctx, absRoot)
	if err != nil {
		return Result{}, err
	}
	result := Result{
		ContractVersion: "v1",
		Root:            absRoot,
		Application:     slugify(filepath.Base(absRoot)),
		Artifacts:       artifacts,
		SecretSources:   map[string]string{},
	}
	if result.Application == "" {
		result.Application = "app"
	}

	workloadCandidates, err := InspectWorkloadSources(snapshot)
	if err != nil {
		return Result{}, fmt.Errorf("inspect workload sources: %w", err)
	}
	result.WorkloadSourceCandidates = workloadCandidates
	repositoryMetadata, metadataErr := repositoryMetadataFromSnapshot(snapshot)
	if metadataErr != nil {
		result.WorkloadSourceResolution = WorkloadSourceResolution{
			SchemaVersion:  "baseharbor.workload-source-resolution/v1",
			State:          WorkloadSourceResolutionInvalid,
			Reason:         WorkloadSourceReasonInvalidRepositoryMetadata,
			CandidateCount: len(workloadCandidates),
			Message:        metadataErr.Error(),
		}
	} else {
		var explicit *WorkloadSourceCandidate
		if repositoryMetadata != nil {
			explicit = &WorkloadSourceCandidate{
				Kind: repositoryMetadata.WorkloadSource.Kind,
				Path: repositoryMetadata.WorkloadSource.Path,
			}
		}
		result.WorkloadSourceResolution = resolveInspectionWorkloadSource(workloadCandidates, explicit)
		if result.WorkloadSourceResolution.State == WorkloadSourceResolutionInvalid && result.WorkloadSourceResolution.Message == "" {
			result.WorkloadSourceResolution.Message = fmt.Sprintf("%s does not match any detected workload source", RepositoryMetadataName)
		}
	}
	selected := result.WorkloadSourceResolution.Selected
	if selected != nil {
		result.SelectedWorkloadSource = selected
		evidence, err := normalizeSelectedWorkloadSource(snapshot, *selected)
		if err != nil {
			return Result{}, err
		}
		result.WorkloadEvidence = &evidence
	}

	var manifest *application.Manifest
	var declared []CapabilityIntent
	if _, ok := snapshot.Files["baseharbor.yaml"]; ok {
		result.ExistingManifest = "baseharbor.yaml"
		loaded, err := application.LoadManifestFile(filepath.Join(absRoot, application.RepositoryManifestName))
		if err != nil {
			return Result{}, fmt.Errorf("load existing BaseHarbor manifest: %w", err)
		}
		manifest = &loaded
		result.Application = loaded.Name
		result.RequiredSecrets = append([]string(nil), application.RequiredSecretNames(loaded)...)
		declared, err = CapabilityIntentsFromManifest(loaded)
		if err != nil {
			return Result{}, fmt.Errorf("normalize existing BaseHarbor manifest intent: %w", err)
		}
		manifestEvidence := []Evidence{{Kind: EvidenceManifest, Path: application.RepositoryManifestName, Detail: "declared by BaseHarbor application contract"}}
		for _, intent := range declared {
			result.Findings = mergeFindings(result.Findings, []Finding{{
				Capability: intent.Capability,
				Name:       intent.Name,
				Direction:  intent.Direction,
				Confidence: ConfidenceDetected,
				Evidence:   manifestEvidence,
			}})
		}
	}
	result.ComposeCandidates = artifactPaths(artifacts, "compose")
	if manifest != nil {
		result.WorkloadServices = append([]string(nil), application.WorkloadComponentNames(*manifest)...)
	}
	if result.SelectedWorkloadSource != nil && result.SelectedWorkloadSource.Kind == WorkloadSourceCompose {
		result.SelectedCompose = result.SelectedWorkloadSource.Path
	}
	if result.SelectedCompose != "" {
		rel := result.SelectedCompose
		services, detectErr := detectComposeServices(snapshot.Files[rel])
		if detectErr != nil {
			return Result{}, fmt.Errorf("inspect selected Compose file %s: %w", rel, detectErr)
		}
		for _, service := range services {
			if manifest == nil && rel == result.SelectedCompose {
				if service.Postgres || service.Redis || service.MongoDB || service.RabbitMQ || service.ObjectStorage {
					result.InfrastructureServices = append(result.InfrastructureServices, service.Name)
				} else if service.AmbiguousInfrastructure || service.Unresolved {
					result.AmbiguousServices = append(result.AmbiguousServices, service.Name)
				} else if service.HasBuild || service.HasImage || service.HasPorts {
					result.WorkloadServices = append(result.WorkloadServices, service.Name)
				}
			}
			for _, port := range service.Ports {
				result.Ports = append(result.Ports, PortEvidence{
					Path: rel, Service: service.Name, Value: port, Unresolved: unresolvedComposePort(port),
				})
			}
			if service.HealthCheck {
				result.HealthChecks = append(result.HealthChecks, Evidence{
					Kind: EvidenceHealth, Path: rel,
					Detail: "compose service " + service.Name + " declares healthcheck",
				})
			}
			if service.DatabaseBootstrap {
				result.DatabaseBootstrapServices = append(result.DatabaseBootstrapServices, service.Name)
			}
		}
	}
	for _, rel := range artifactPaths(artifacts, "dockerfile") {
		ports, health := inspectDockerfile(snapshot.Files[rel], rel)
		result.Ports = append(result.Ports, ports...)
		result.HealthChecks = append(result.HealthChecks, health...)
	}

	for _, rel := range artifactPaths(artifacts, "env") {
		for _, name := range readEnvNames(snapshot.Files[rel]) {
			if likelySecretName(name) {
				result.SecretCandidates = append(result.SecretCandidates, name)
				if _, exists := result.SecretSources[name]; !exists {
					result.SecretSources[name] = rel
				}
			}
		}
	}
	result.DatabaseBootstrapServices = uniqueSorted(result.DatabaseBootstrapServices)
	result.SecretCandidates = uniqueSorted(result.SecretCandidates)
	result.WorkloadServices = uniqueSorted(result.WorkloadServices)
	result.InfrastructureServices = uniqueSorted(result.InfrastructureServices)
	result.AmbiguousServices = uniqueSorted(result.AmbiguousServices)
	if result.SelectedWorkloadSource != nil && result.SelectedWorkloadSource.Kind != WorkloadSourceCompose &&
		result.WorkloadEvidence != nil {
		shareProjectSummaryFromComponents(&result, result.WorkloadEvidence)
	}
	if manifest == nil && result.SelectedWorkloadSource != nil && len(result.WorkloadServices) > 0 {
		result.Findings = mergeFindings(result.Findings, []Finding{{
			Capability: "logs",
			Direction:  DirectionExport,
			Confidence: ConfidenceSuggested,
			Evidence: []Evidence{{
				Kind:   sourceEvidenceKindScalar(result.SelectedWorkloadSource.Kind),
				Path:   result.SelectedWorkloadSource.Path,
				Detail: "application workload can opt into managed stdout/stderr log collection",
			}},
		}})
	}

	detectorSnapshot := snapshotForSelectedWorkloadSource(snapshot, result.SelectedWorkloadSource)
	for _, detector := range e.Detectors {
		if detector == nil {
			continue
		}
		findings, err := detector.Detect(ctx, detectorSnapshot)
		if err != nil {
			return Result{}, fmt.Errorf("repository detector %s: %w", detector.Name(), err)
		}
		result.Findings = mergeFindings(result.Findings, findings)
	}
	result.Findings = enrichDeclaredIntentEvidence(snapshot, declared, result.Findings)
	if manifest == nil && result.SelectedCompose != "" {
		if err := reconcileSelectedComposeInspectionView(&result, snapshot.Files[result.SelectedCompose]); err != nil {
			return Result{}, fmt.Errorf("reconcile selected Compose inspection view: %w", err)
		}
	}
	for i := range result.Findings {
		normalizeFindingService(&result.Findings[i])
	}
	result.Declared, result.Reconciliation = Reconcile(result.Findings, declared)
	sortResult(&result)
	return result, nil
}

func normalizeSelectedWorkloadSource(snapshot Snapshot, selected WorkloadSourceCandidate) (WorkloadEvidence, error) {
	evidence, err := NormalizeWorkloadSource(snapshot, selected)
	if err == nil {
		return evidence, nil
	}
	if selected.Kind == WorkloadSourceCompose {
		// Valid YAML can still fail normalization for a different reason.
		var document composeDocument
		if decodeErr := yaml.Unmarshal(snapshot.Files[selected.Path], &document); decodeErr != nil {
			problem := machine.NewError(machine.ErrorInvalidWorkload,
				fmt.Sprintf("Compose file %q has invalid YAML or structure.", selected.Path),
				"Check YAML syntax and indentation and make sure services is a mapping, then rerun repository inspection.", false)
			problem.CauseCode = "invalid_compose_yaml"
			problem.Resource = selected.Path
			problem.Cause = composeYAMLDiagnostic{cause: decodeErr}
			return WorkloadEvidence{}, problem
		}
	}
	return WorkloadEvidence{}, fmt.Errorf("normalize workload source %s %s: %w", selected.Kind, selected.Path, err)
}

type composeYAMLDiagnostic struct {
	cause error
}

func (d composeYAMLDiagnostic) Error() string {
	// Raw YAML diagnostics can quote authored values and report parser offsets.
	var typeError *yaml.TypeError
	if errors.As(d.cause, &typeError) {
		return "The YAML parser found a field with an unexpected type."
	}
	return "The YAML parser could not decode the selected Compose document."
}

func (d composeYAMLDiagnostic) Unwrap() error { return d.cause }

func resolveInspectionRoot(root string) (string, error) {
	if root == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve inspection root: %w", err)
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return "", repositoryReadError(absRoot, err)
		}
		return "", fmt.Errorf("inspect repository root: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("inspection root %s is not a directory", absRoot)
	}
	if home, err := os.UserHomeDir(); err == nil {
		if homeInfo, err := os.Stat(home); err == nil && os.SameFile(info, homeInfo) {
			problem := machine.NewError(machine.ErrorValidationFailed,
				"The home directory is too broad for repository inspection.",
				"Run 'baha app setup inspect PATH' with the project directory, or change to that directory before running 'baha app setup init --quick'.", false)
			problem.CauseCode = "inspection_root_too_broad"
			return "", problem
		}
	}
	return absRoot, nil
}

func resolveInspectionWorkloadSource(candidates []WorkloadSourceCandidate, explicit *WorkloadSourceCandidate) WorkloadSourceResolution {
	eligible := candidates
	if explicit == nil {
		// Dev container Compose files configure tooling. Preserve them in
		// inspection evidence and permit the user to select one explicitly.
		eligible = slices.DeleteFunc(slices.Clone(candidates), func(candidate WorkloadSourceCandidate) bool {
			return candidate.Kind == WorkloadSourceCompose &&
				slices.Contains(strings.Split(filepath.ToSlash(candidate.Path), "/"), ".devcontainer")
		})
	}
	resolution := ResolveWorkloadSource(eligible, explicit)
	resolution.CandidateCount = len(candidates)
	return resolution
}

func snapshotForSelectedWorkloadSource(snapshot Snapshot, selected *WorkloadSourceCandidate) Snapshot {
	filtered := Snapshot{Root: snapshot.Root, Files: make(map[string][]byte, len(snapshot.Files))}
	selectedCompose := ""
	if selected != nil && selected.Kind == WorkloadSourceCompose {
		selectedCompose = filepath.ToSlash(selected.Path)
	}
	for path, data := range snapshot.Files {
		base := strings.ToLower(filepath.Base(path))
		if isComposeFile(base) && filepath.ToSlash(path) != selectedCompose {
			continue
		}
		filtered.Files[path] = data
	}
	return filtered
}

func singleRootComposeCandidate(candidates []string) string {
	var selected string
	for _, candidate := range candidates {
		candidate = filepath.ToSlash(strings.TrimSpace(candidate))
		if candidate == "" || strings.Contains(candidate, "/") {
			continue
		}
		if selected != "" {
			return ""
		}
		selected = candidate
	}
	return selected
}

func collectSnapshot(ctx context.Context, root string) (Snapshot, []Artifact, error) {
	snapshot := Snapshot{Root: root, Files: map[string][]byte{}}
	var artifacts []Artifact
	var budget inspectionBudget
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if len(strings.Split(filepath.ToSlash(rel), "/")) > maxInspectionDepth {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			if _, ignored := ignoredDirectories[entry.Name()]; ignored {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel = filepath.ToSlash(rel)
		kind, read := classifyFile(rel)
		if !read {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() > maxInspectionFileSize {
			return nil
		}
		if err := budget.add(info.Size()); err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if kind == "env" {
			data = envNamesOnly(data)
		}
		snapshot.Files[rel] = data
		if kind != "" {
			artifacts = append(artifacts, Artifact{Kind: kind, Path: rel})
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Snapshot{}, nil, err
		}
		if errors.Is(err, os.ErrPermission) {
			return Snapshot{}, nil, repositoryReadError(root, err)
		}
		return Snapshot{}, nil, fmt.Errorf("inspect repository: %w", err)
	}
	sort.Slice(artifacts, func(i, j int) bool {
		if artifacts[i].Kind != artifacts[j].Kind {
			return artifacts[i].Kind < artifacts[j].Kind
		}
		return artifacts[i].Path < artifacts[j].Path
	})
	return snapshot, artifacts, nil
}

func repositoryReadError(root string, err error) error {
	resource := "."
	var pathError *os.PathError
	if errors.As(err, &pathError) {
		if relative, relErr := filepath.Rel(root, pathError.Path); relErr == nil && filepath.IsLocal(relative) {
			resource = filepath.ToSlash(relative)
		}
	}
	problem := machine.NewError(machine.ErrorValidationFailed,
		fmt.Sprintf("Repository inspection could not read %q.", resource),
		"Check read and directory access in the selected project, or inspect a narrower project directory.", false)
	problem.CauseCode = "repository_path_unreadable"
	problem.Resource = resource
	problem.Cause = err
	return problem
}

func classifyFile(rel string) (string, bool) {
	base := strings.ToLower(filepath.Base(rel))
	switch base {
	case "baseharbor.yaml":
		return "baseharbor-manifest", true
	case RepositoryMetadataName:
		return "baseharbor-repository-metadata", true
	case "compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml":
		return "compose", true
	case "dockerfile":
		return "dockerfile", true
	case ".env.example", ".env.template", ".env.sample", ".env":
		return "env", true
	case "package.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock",
		"go.mod", "go.sum", "pyproject.toml", "requirements.txt", "poetry.lock",
		"pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts",
		"gradle.properties", "cargo.toml", "cargo.lock":
		return "dependency", true
	}
	ext := strings.ToLower(filepath.Ext(base))
	switch ext {
	case ".container", ".pod", ".network", ".volume", ".kube":
		return "quadlet", true
	case ".json", ".yaml", ".yml", ".toml", ".ini", ".conf", ".properties":
		return "config", true
	case ".go", ".py", ".js", ".mjs", ".cjs", ".ts", ".tsx", ".jsx", ".java", ".kt", ".kts":
		return "", true
	default:
		return "", false
	}
}

func reconcileSelectedComposeInspectionView(result *Result, data []byte) error {
	services, err := detectComposeServices(data)
	if err != nil {
		return err
	}

	var workload, infrastructure, ambiguous, bootstrap []string
	var ports []PortEvidence
	var health []Evidence
	ambiguousSet := map[string]struct{}{}

	for _, service := range services {
		switch {
		case service.Postgres || service.Redis || service.MongoDB || service.RabbitMQ || service.ObjectStorage:
			infrastructure = append(infrastructure, service.Name)
		case service.AmbiguousInfrastructure || service.Unresolved:
			ambiguous = append(ambiguous, service.Name)
			ambiguousSet[service.Name] = struct{}{}
		case service.HasBuild || service.HasImage || service.HasPorts:
			workload = append(workload, service.Name)
		}
		for _, port := range service.Ports {
			ports = append(ports, PortEvidence{
				Path: result.SelectedCompose, Service: service.Name, Value: port, Unresolved: unresolvedComposePort(port),
			})
		}
		if service.HealthCheck {
			health = append(health, Evidence{
				Kind: EvidenceHealth, Path: result.SelectedCompose,
				Detail: "compose service " + service.Name + " declares healthcheck",
			})
		}
		if service.DatabaseBootstrap {
			bootstrap = append(bootstrap, service.Name)
		}
	}

	filtered := result.Findings[:0]
	for _, finding := range result.Findings {
		if _, blocked := ambiguousSet[finding.Name]; blocked &&
			finding.Confidence == ConfidenceDetected &&
			(finding.Capability == "database.sql" ||
				finding.Capability == "cache.key-value" ||
				finding.Capability == "database.document" ||
				finding.Capability == "messaging" ||
				finding.Capability == "object-storage.s3") {
			continue
		}
		filtered = append(filtered, finding)
	}
	result.Findings = filtered

	result.WorkloadServices = uniqueSorted(workload)
	result.InfrastructureServices = uniqueSorted(infrastructure)
	result.AmbiguousServices = uniqueSorted(ambiguous)
	result.Ports = ports
	result.HealthChecks = uniqueEvidence(health)
	result.DatabaseBootstrapServices = uniqueSorted(bootstrap)
	return nil
}

// shareProjectSummaryFromComponents projects the shared inspection summary
// (workload vs infrastructure service classification, published ports,
// readiness/health checks and capability findings implied by normalized
// infrastructure classes) from the canonical normalized workload evidence.
//
// NormalizeWorkloadSource fills WorkloadEvidence.Components for every supported
// source family (compose, quadlet, kubernetes); gating the shared summary on
// SelectedCompose only made Quadlet and Kubernetes repositories under-report.
// This is the non-Compose projection path; Compose keeps its dedicated parser
// (database bootstrap details, ambiguous-service reconciliation), which already
// classifies infrastructure services and emits capability findings, so running
// the projection for Compose too would duplicate reconciled findings.
func shareProjectSummaryFromComponents(result *Result, evidence *WorkloadEvidence) {
	path := evidence.Source.Path
	for _, component := range evidence.Components {
		switch {
		case component.InfrastructureClass == "database.sql" ||
			component.InfrastructureClass == "cache.key-value" ||
			component.InfrastructureClass == "database.document" ||
			component.InfrastructureClass == "messaging" ||
			component.InfrastructureClass == "storage.object":
			result.InfrastructureServices = append(result.InfrastructureServices, component.ID)
		case len(component.Ports) > 0 || component.Health || component.Image != "" || component.Build != "":
			result.WorkloadServices = append(result.WorkloadServices, component.ID)
		}
		for _, port := range component.Ports {
			result.Ports = append(result.Ports, PortEvidence{Path: path, Service: component.ID, Value: port})
		}
		if component.Health {
			result.HealthChecks = append(result.HealthChecks, Evidence{
				Kind: EvidenceHealth, Path: path,
				Detail: string(evidence.Source.Kind) + " component " + component.ID + " exposes readiness",
			})
		}
		if finding, ok := capabilityFindingForInfrastructureClass(component); ok {
			result.Findings = mergeFindings(result.Findings, []Finding{finding})
		}
	}
	result.WorkloadServices = uniqueSorted(result.WorkloadServices)
	result.InfrastructureServices = uniqueSorted(result.InfrastructureServices)
}

// capabilityFindingForInfrastructureClass maps a normalized component's
// infrastructure class to the source-neutral capability finding it implies, so
// Quadlet and Kubernetes repositories surface the same capability findings as
// Compose. Empty InfrastructureClass yields no finding.
func capabilityFindingForInfrastructureClass(component WorkloadComponent) (Finding, bool) {
	class := component.InfrastructureClass
	if class == "" {
		return Finding{}, false
	}
	var capability string
	switch class {
	case "database.sql":
		capability = "database.sql"
	case "cache.key-value":
		capability = "cache.key-value"
	case "database.document":
		capability = "database.document"
	case "messaging":
		capability = "messaging"
	case "storage.object":
		capability = "object-storage.s3"
	default:
		return Finding{}, false
	}
	return Finding{
		Capability: capability,
		Name:       component.ID,
		Direction:  DirectionExport,
		Confidence: ConfidenceDetected,
		Evidence: []Evidence{{
			Kind:   sourceEvidenceKind(component.Source),
			Path:   component.Source[len(component.Source)-1].Path,
			Detail: component.InfrastructureClass + " implied by normalized workload component",
		}},
	}, true
}

// sourceEvidenceKindScalar maps a source family to the evidence kind that
// records it. Compose keeps its compose evidence kind; any other source family
// records config provenance so the evidence never falsely claims Compose
// provenance.
func sourceEvidenceKindScalar(kind WorkloadSourceKind) EvidenceKind {
	if kind == WorkloadSourceCompose {
		return EvidenceCompose
	}
	return EvidenceConfig
}

// sourceEvidenceKind derives the evidence kind from a component's provenance
// sources: compose provenance records compose, any other source family records
// config so the evidence never falsely claims Compose provenance.
func sourceEvidenceKind(sources []WorkloadSourceReference) EvidenceKind {
	for _, ref := range sources {
		if ref.Kind == WorkloadSourceCompose {
			return EvidenceCompose
		}
	}
	return EvidenceConfig
}
