package repositoryinspect

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/machine"
)

func TestInspectBoundsHomeAndUnreadableSources(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeTestFile(t, home, ".local/share/docker/machine/compose.yaml", "services: {}\n")
	_, err := Inspect(t.Context(), home)
	if classified := machine.Classify(err); classified == nil || classified.CauseCode != "inspection_root_too_broad" || classified.Next == "" {
		t.Fatalf("expected actionable home-root error, got %v", err)
	}
	if os.Geteuid() == 0 {
		t.Skip("requires an unprivileged user for repository permission checks")
	}

	project := filepath.Join(home, "project")
	dotted := ".deployment/compose.yaml"
	writeTestFile(t, project, dotted, "services:\n  api:\n    image: nginx:alpine\n")
	ignored := filepath.Join(project, "node_modules")
	if err := os.Mkdir(ignored, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ignored, 0o700) })
	result, err := Inspect(t.Context(), project)
	if err != nil || result.SelectedCompose != dotted {
		t.Fatalf("project dot-directory was not inspected: selected %q, error %v", result.SelectedCompose, err)
	}

	unreadable := filepath.Join(project, dotted)
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	result, err = Inspect(t.Context(), project)
	classified := machine.Classify(err)
	if classified == nil || classified.CauseCode != "repository_path_unreadable" || classified.Resource != dotted || classified.Next == "" ||
		strings.Contains(classified.Message, home) || result.Root != "" {
		t.Fatalf("unreadable selected source produced result %+v and error %+v", result, classified)
	}
}

func TestWorkloadSourceCrossSourceSemanticParity(t *testing.T) {
	fixtures := map[string]string{
		"compose":    filepath.Join("..", "..", "testdata", "adoption-parity", "compose"),
		"quadlet":    filepath.Join("..", "..", "testdata", "adoption-parity", "quadlet"),
		"kubernetes": filepath.Join("..", "..", "testdata", "adoption-parity", "kubernetes"),
	}

	for name, root := range fixtures {
		t.Run(name, func(t *testing.T) {
			snapshot, _, err := collectSnapshot(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			candidates, err := InspectWorkloadSources(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			if len(candidates) != 1 {
				t.Fatalf("candidates = %#v", candidates)
			}
			evidence, err := NormalizeWorkloadSource(snapshot, candidates[0])
			if err != nil {
				t.Fatal(err)
			}
			byID := map[string]WorkloadComponent{}
			for _, component := range evidence.Components {
				byID[component.ID] = component
				if len(component.Source) == 0 {
					t.Fatalf("%s has no provenance: %#v", component.ID, component)
				}
			}
			for _, id := range []string{"api", "worker", "db", "cache"} {
				if _, ok := byID[id]; !ok {
					t.Fatalf("missing logical component %q: %#v", id, evidence.Components)
				}
			}
			if byID["db"].InfrastructureClass != "database.sql" {
				t.Fatalf("db classification = %#v", byID["db"])
			}
			if byID["cache"].InfrastructureClass != "cache.key-value" {
				t.Fatalf("cache classification = %#v", byID["cache"])
			}
			if len(byID["api"].Ports) == 0 {
				t.Fatalf("api port evidence missing: %#v", byID["api"])
			}
			if len(byID["api"].Exposure) == 0 {
				t.Fatalf("api exposure evidence missing: %#v", byID["api"])
			}
			if !byID["api"].Health {
				t.Fatalf("api health/readiness evidence missing: %#v", byID["api"])
			}
			if evidence.Fingerprint == "" {
				t.Fatal("fingerprint missing")
			}
		})
	}
}

// TestInspectProjectsNeutralSummaryForAllSourceFamilies asserts that the shared
// inspection summary (ports, health/readiness, workload vs infrastructure
// classification and capability findings) is projected from normalized workload
// evidence for every supported source family, not only Compose. This is the
// core-750 contract: Quadlet and Kubernetes repositories must not under-report.
// The object-storage variants additionally prove that the normalized
// infrastructure class storage.object (MinIO/SeaweedFS) maps to infrastructure
// classification and the object-storage.s3 capability in all three families.
func TestInspectProjectsNeutralSummaryForAllSourceFamilies(t *testing.T) {
	fixtures := map[string]struct {
		root           string
		components     []string
		infrastructure map[string]string
	}{
		"compose": {
			root:           filepath.Join("..", "..", "testdata", "adoption-parity", "compose"),
			components:     []string{"api", "worker", "db", "cache", "storage"},
			infrastructure: map[string]string{"db": "database.sql", "cache": "cache.key-value", "storage": "object-storage.s3"},
		},
		"quadlet": {
			root:           filepath.Join("..", "..", "testdata", "adoption-parity", "quadlet"),
			components:     []string{"api", "worker", "db", "cache", "storage"},
			infrastructure: map[string]string{"db": "database.sql", "cache": "cache.key-value", "storage": "object-storage.s3"},
		},
		"kubernetes": {
			root:           filepath.Join("..", "..", "testdata", "adoption-parity", "kubernetes"),
			components:     []string{"api", "worker", "db", "cache", "storage"},
			infrastructure: map[string]string{"db": "database.sql", "cache": "cache.key-value", "storage": "object-storage.s3"},
		},
	}

	for name, fx := range fixtures {
		t.Run(name, func(t *testing.T) {
			result, err := Inspect(context.Background(), fx.root)
			if err != nil {
				t.Fatal(err)
			}

			for _, id := range fx.components {
				if !contains(result.WorkloadServices, id) && !contains(result.InfrastructureServices, id) {
					t.Fatalf("%s: component %q not projected to workload/infrastructure services: workload=%v infra=%v",
						name, id, result.WorkloadServices, result.InfrastructureServices)
				}
			}
			for id, class := range fx.infrastructure {
				if !contains(result.InfrastructureServices, id) {
					t.Fatalf("%s: infrastructure component %q (%s) not projected: infra=%v", name, id, class, result.InfrastructureServices)
				}
				if contains(result.WorkloadServices, id) {
					t.Fatalf("%s: infrastructure component %q (%s) must not be classified workload: workload=%v", name, id, class, result.WorkloadServices)
				}
				assertFindingConfidence(t, result, class, ConfidenceDetected)
			}
			if len(result.Ports) == 0 {
				t.Fatalf("%s: ports not projected from normalized component evidence", name)
			}
			if len(result.HealthChecks) == 0 {
				t.Fatalf("%s: health/readiness not projected from normalized component evidence", name)
			}
			logFinding := resultFindByCapability(result, "logs")
			if logFinding == nil {
				t.Fatal("logs suggestion not projected; it must not be Compose-only")
			}
			assertSourceEvidenceKind(t, name, *logFinding)
		})
	}
}

// TestInspectObjectStorageParityAcrossSourceFamilies compares the shared
// classification semantics for the same logical application expressed in
// Compose, Quadlet and Kubernetes: the MinIO storage component must land in
// InfrastructureServices (never WorkloadServices) and carry a detected
// object-storage.s3 capability finding in every family. The finding Name stays
// empty for the aggregate Compose detector finding and names the providing
// component for per-component projections; that source-native naming is
// provenance, not shared semantics, and is therefore excluded from the
// cross-family equality.
func TestInspectObjectStorageParityAcrossSourceFamilies(t *testing.T) {
	families := []string{"compose", "quadlet", "kubernetes"}
	type projection struct {
		infrastructure bool
		workload       bool
		capability     string
		confidence     Confidence
	}
	projected := map[string]projection{}
	for _, name := range families {
		root := filepath.Join("..", "..", "testdata", "adoption-parity", name)
		result, err := Inspect(context.Background(), root)
		if err != nil {
			t.Fatal(err)
		}
		p := projection{
			infrastructure: contains(result.InfrastructureServices, "storage"),
			workload:       contains(result.WorkloadServices, "storage"),
		}
		if finding := resultFindByCapability(result, "object-storage.s3"); finding != nil {
			p.capability = finding.Capability
			p.confidence = finding.Confidence
		}
		projected[name] = p
	}
	for _, name := range families {
		p := projected[name]
		if !p.infrastructure {
			t.Fatalf("%s: object-storage component not classified infrastructure while %v are", name, projected)
		}
		if p.workload {
			t.Fatalf("%s: object-storage component misclassified as workload: %#v", name, p)
		}
		if p.capability != "object-storage.s3" || p.confidence != ConfidenceDetected {
			t.Fatalf("%s: object-storage capability finding mismatch: %#v", name, p)
		}
	}
	if projected["compose"] != projected["quadlet"] ||
		projected["compose"] != projected["kubernetes"] {
		t.Fatalf("object-storage semantics differ across families: %#v", projected)
	}
}

// assertSourceEvidenceKind verifies the workload log suggestion carries the
// evidence kind of the selected source family: Compose records compose, every
// other family records config provenance and never falsely claims Compose.
func assertSourceEvidenceKind(t *testing.T, name string, finding Finding) {
	t.Helper()
	if len(finding.Evidence) == 0 {
		t.Fatalf("%s: logs finding has no evidence", name)
	}
	if name == "compose" && finding.Evidence[0].Kind != EvidenceCompose {
		t.Fatalf("%s: compose logs finding kind = %q, want compose", name, finding.Evidence[0].Kind)
	}
	if name != "compose" && finding.Evidence[0].Kind == EvidenceCompose {
		t.Fatalf("%s: non-compose logs finding must not claim compose evidence, got %q", name, finding.Evidence[0].Kind)
	}
	if name != "compose" && finding.Evidence[0].Kind != EvidenceConfig {
		t.Fatalf("%s: non-compose logs finding kind = %q, want config", name, finding.Evidence[0].Kind)
	}
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func resultFindByName(result Result, name string) *Finding {
	for i := range result.Findings {
		if result.Findings[i].Name == name {
			return &result.Findings[i]
		}
	}
	return nil
}

func resultFindByCapability(result Result, capability string) *Finding {
	for i := range result.Findings {
		if result.Findings[i].Capability == capability {
			return &result.Findings[i]
		}
	}
	return nil
}

func TestInspectRequiresExplicitDevcontainerComposeSelection(t *testing.T) {
	root := t.TempDir()
	fixturePath := ".devcontainer/docker-compose.yml"
	writeTestFile(t, root, fixturePath, `services:
  dev:
    image: nginx:alpine
    ports: ["127.0.0.1:8080:80"]
  database:
    image: postgres:17-alpine
`)
	for _, name := range []string{"basic.yml", "caddy.yml", "traefik.yml"} {
		writeTestFile(t, root, "contrib/docker-compose/"+name, "services:\n  api:\n    image: nginx:alpine\n")
	}
	result, err := Inspect(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if result.WorkloadSourceResolution.State != WorkloadSourceResolutionNotDetected ||
		result.SelectedWorkloadSource != nil || len(result.Ports) != 0 || len(result.InfrastructureServices) != 0 {
		t.Fatalf("inspection inferred deployment from a devcontainer: %+v", result)
	}
	if len(result.WorkloadSourceCandidates) != 1 || result.WorkloadSourceCandidates[0].Path != fixturePath {
		t.Fatalf("expected the devcontainer to be available for explicit selection: %+v", result.WorkloadSourceCandidates)
	}

	writeTestFile(t, root, "compose.yaml", "services:\n  api:\n    image: nginx:alpine\n")
	result, err = Inspect(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if result.SelectedCompose != "compose.yaml" || len(result.Ports) != 0 || len(result.InfrastructureServices) != 0 {
		t.Fatalf("root Compose did not isolate the devcontainer: %+v", result)
	}

	if _, err := WriteRepositoryMetadata(root, WorkloadSourceCandidate{Kind: WorkloadSourceCompose, Path: fixturePath}); err != nil {
		t.Fatal(err)
	}
	result, err = Inspect(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if result.SelectedCompose != fixturePath || len(result.Ports) != 1 || len(result.InfrastructureServices) != 1 {
		t.Fatalf("explicit devcontainer selection was not respected: %+v", result)
	}
}
