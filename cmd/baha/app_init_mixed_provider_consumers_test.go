package main

import (
	"bufio"
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	repositoryinspect "github.com/mcpdev80/baseharbor/internal/repositoryinspect"
)

// TestGuidedWorkloadSelectionKeepsMixedProviderConsumers covers the real
// consumer path flagged by the 0428-289 cloud review (P1+P2): the guided
// wizard re-normalizes the selected Compose source (NormalizeRepositoryWorkloadSource)
// and derives its workload selection from the normalized components, dropping
// every component with an InfrastructureClass (app_init_selection.go).
//
// A MongoDB scraper consumer and an unrelated "motor-api" image (whose name
// contains the "moto" fragment without any S3 evidence) must therefore stay in
// the workload selection instead of being silently removed as infrastructure.
// Genuine providers (mongo, pgvector, localstack) must stay infrastructure.
func TestGuidedWorkloadSelectionKeepsMixedProviderConsumers(t *testing.T) {
	root := t.TempDir()
	mustWriteWizardTestFile(t, filepath.Join(root, "compose.yaml"), `services:
  app:
    image: example/app:1
    ports:
      - "8080:8080"
  product_db:
    image: mongo:7
  vector_db:
    image: pgvector/pgvector:pg16
  floci:
    image: "localstack/localstack:3"
  mongo-scraper:
    image: someorg/mongo-scraper:2
  motor-api:
    image: example/motor-api:1
`)
	withWizardTestDir(t, root)

	detection := appProjectDetection{
		Name: "demo",
		WorkloadSourceCandidates: []repositoryinspect.WorkloadSourceCandidate{{
			Kind:       repositoryinspect.WorkloadSourceCompose,
			Path:       "compose.yaml",
			Confidence: repositoryinspect.ConfidenceDetected,
			Evidence:   []string{"compose.yaml"},
		}},
	}
	// Only defaults are answered: application name, environment, and the
	// ambiguous-services prompt (Enter = none).
	reader := bufio.NewReader(strings.NewReader("\n\n\n"))
	var out bytes.Buffer
	_, _, _, workloadServices, _, _, err := guidedWorkloadSelection(reader, &out, detection)
	if err != nil {
		t.Fatalf("guidedWorkloadSelection: %v", err)
	}
	for _, consumer := range []string{"app", "mongo-scraper", "motor-api"} {
		if !slices.Contains(workloadServices, consumer) {
			t.Fatalf("consumer service %q must stay selectable workload; got %q (prompt output: %s)",
				consumer, workloadServices, out.String())
		}
	}
	for _, provider := range []string{"product-db", "vector-db", "floci"} {
		if slices.Contains(workloadServices, provider) {
			t.Fatalf("provider component %q must stay infrastructure, not workload: %q", provider, workloadServices)
		}
	}
}
