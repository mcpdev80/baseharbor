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

// TestGuidedWorkloadSelectionRequiresConfirmationForAmbiguousContradiction
// covers the 0428-289 review follow-up (P1): a service whose provider-like
// name is contradicted by consumer evidence ("mongo-db" with image
// someorg/mongo-scraper:2) is detected as ambiguous, but its normalized
// component carries no InfrastructureClass. The wizard must not adopt it as a
// workload implicitly: only the explicit ambiguous-services confirmation may
// select it. Both selection cases are asserted — "Enter = none" keeps it out
// of the selection, and an explicit confirmation selects it exactly once.
func TestGuidedWorkloadSelectionRequiresConfirmationForAmbiguousContradiction(t *testing.T) {
	root := t.TempDir()
	mustWriteWizardTestFile(t, filepath.Join(root, "compose.yaml"), `services:
  app:
    image: example/app:1
    ports:
      - "8080:8080"
  product_db:
    image: mongo:7
  mongo-db:
    image: someorg/mongo-scraper:2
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

	// The contradiction is genuinely detected as ambiguous before selection.
	analysis, err := repositoryinspect.AnalyzeComposeFile(root, "compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(analysis.AmbiguousServices, "mongo-db") {
		t.Fatalf("fixture must keep mongo-db ambiguous: AMBIG=%v", analysis.AmbiguousServices)
	}

	// Case 1: "Enter = none" at the ambiguous prompt — mongo-db must stay out.
	// The single newline answers the ambiguous-services prompt (the workload
	// source is already unambiguously selected in the detection fixture).
	noneReader := bufio.NewReader(strings.NewReader("\n"))
	var noneOut bytes.Buffer
	_, _, _, noneWorkload, _, _, err := guidedWorkloadSelection(noneReader, &noneOut, detection)
	if err != nil {
		t.Fatalf("guidedWorkloadSelection (none): %v", err)
	}
	if !slices.Contains(noneWorkload, "app") {
		t.Fatalf("unambiguous services lost: %q (output: %s)", noneWorkload, noneOut.String())
	}
	if slices.Contains(noneWorkload, "product-db") {
		t.Fatalf("genuine mongo provider must stay infrastructure: %q", noneWorkload)
	}
	if slices.Contains(noneWorkload, "mongo-db") {
		t.Fatalf("unconfirmed ambiguous service mongo-db must not be adopted as workload: %q", noneWorkload)
	}

	// Case 2: explicit confirmation of mongo-db — it is selected exactly once,
	// under its logical component ID.
	confirmReader := bufio.NewReader(strings.NewReader("1\n"))
	var confirmOut bytes.Buffer
	_, _, _, confirmWorkload, _, _, err := guidedWorkloadSelection(confirmReader, &confirmOut, detection)
	if err != nil {
		t.Fatalf("guidedWorkloadSelection (confirmed): %v", err)
	}
	if !slices.Contains(confirmWorkload, "mongo-db") {
		t.Fatalf("confirmed ambiguous service must be selected: %q (output: %s)", confirmWorkload, confirmOut.String())
	}
	count := 0
	for _, service := range confirmWorkload {
		if service == "mongo-db" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("confirmed ambiguous service must appear exactly once: %q", confirmWorkload)
	}
}

// TestGuidedWorkloadSelectionExcludesMongoAdminClients covers the 0428-289
// review P2 negative regression at the wizard level: an "admin" service running
// mongo-express is an administration client, not a MongoDB server. The wizard
// must keep it as selectable workload, never drop it as replaceable
// infrastructure.
func TestGuidedWorkloadSelectionExcludesMongoAdminClients(t *testing.T) {
	root := t.TempDir()
	mustWriteWizardTestFile(t, filepath.Join(root, "compose.yaml"), `services:
  app:
    image: example/app:1
  admin:
    image: mongo-express:1
  product_db:
    image: mongo:7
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
	reader := bufio.NewReader(strings.NewReader("\n"))
	var out bytes.Buffer
	_, _, _, workloadServices, _, _, err := guidedWorkloadSelection(reader, &out, detection)
	if err != nil {
		t.Fatalf("guidedWorkloadSelection: %v", err)
	}
	if !slices.Contains(workloadServices, "admin") {
		t.Fatalf("mongo-express admin client must stay workload: %q (output: %s)", workloadServices, out.String())
	}
	if slices.Contains(workloadServices, "product-db") {
		t.Fatalf("genuine mongo server must stay infrastructure: %q", workloadServices)
	}
}

// TestGuidedWorkloadSelectionStripsTagWordsBeforeProviders covers the 0428-289
// review P2 negative regression at the wizard level: the normalize fallback
// must strip tag and digest before provider checks, so "api" with image
// "example/api:pgvector" or "example/api:localstack" stays selectable workload
// instead of being silently dropped as database.sql / storage.object.
func TestGuidedWorkloadSelectionStripsTagWordsBeforeProviders(t *testing.T) {
	root := t.TempDir()
	mustWriteWizardTestFile(t, filepath.Join(root, "compose.yaml"), `services:
  api:
    image: example/api:pgvector
  floci:
    image: localstack/localstack:3
  product_db:
    image: mongo:7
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
	reader := bufio.NewReader(strings.NewReader("\n"))
	var out bytes.Buffer
	_, _, _, workloadServices, _, _, err := guidedWorkloadSelection(reader, &out, detection)
	if err != nil {
		t.Fatalf("guidedWorkloadSelection: %v", err)
	}
	if !slices.Contains(workloadServices, "api") {
		t.Fatalf("api with tag :pgvector must stay workload: %q (output: %s)", workloadServices, out.String())
	}
	for _, provider := range []string{"floci", "product-db"} {
		if slices.Contains(workloadServices, provider) {
			t.Fatalf("genuine provider %q must stay infrastructure: %q", provider, workloadServices)
		}
	}
}

// TestDetectAppProjectFiltersAmbiguousFromWorkload is the 0428-289 review
// regression: detectAppProject must filter normalized AmbiguousServices out of
// WorkloadServices and Ports. A contradicted service (e.g., "mongo-db" with
// image "someorg/mongo-scraper:2") must NOT appear in confirmed workload
// before the user has seen and confirmed the ambiguity.
func TestDetectAppProjectFiltersAmbiguousFromWorkload(t *testing.T) {
	dir := t.TempDir()
	mustWriteWizardTestFile(t, filepath.Join(dir, "compose.yaml"), `services:
  app:
    image: example/app:1
    ports:
      - "8080:8080"
  product_db:
    image: mongo:7
  mongo-db:
    image: someorg/mongo-scraper:2
  vector_db:
    image: pgvector/pgvector:pg16
`)
	mustWriteWizardTestFile(t, filepath.Join(dir, ".env.example"), `DATABASE_URL=
REDIS_URL=
`)

	d, err := detectAppProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	// "mongo-db" is ambiguous (scraper image contradicts the mongo name).
	// It must not appear in WorkloadServices.
	if slices.Contains(d.WorkloadServices, "mongo-db") {
		t.Fatalf("ambiguous service 'mongo-db' must be filtered from WorkloadServices: %v", d.WorkloadServices)
	}
	// Genuine workload services must still appear.
	if !slices.Contains(d.WorkloadServices, "app") {
		t.Fatalf("genuine workload 'app' must appear: %v", d.WorkloadServices)
	}
	// Ports from the ambiguous service must also be filtered out.
	for _, port := range d.Ports {
		if port.Service == "mongo-db" {
			t.Fatalf("port from ambiguous service 'mongo-db' must be filtered: %+v", d.Ports)
		}
	}
}
