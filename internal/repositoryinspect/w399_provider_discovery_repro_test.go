package repositoryinspect

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// w399 REPRO (red-first): the 2026-11-16 J-Commerce live transcript shows the
// wizard mixing up providers in one repository: vector_db runs pgvector (SQL
// Postgres), product_db runs MongoDB (document DB), floci is a
// localstack/S3-compatible emulator, and the *-scraper services merely read a
// database — none of them is a plain Postgres provider instance.
//
// On the affected baseline the pgvector service is dropped from the SQL
// inventory entirely (and even where it surfaces, the logical identity keeps a
// trailing "-db" suffix, e.g. "vector-db"), localstack is not recognised as
// object storage, and any service whose name merely contains "pg" (a scraper)
// could be counted as Postgres. This fixture asserts the correct, verifiable
// distinction through the wizard's detection path (AnalyzeComposeFile).
func TestComposeDetectionDistinguishesMixedJCommerceProviders(t *testing.T) {
	root := t.TempDir()
	data := []byte(`services:
   app:
     image: jcommerce/app:1
     environment:
       MONGO_HOST: product_db
       PG_URL: postgres://vector_db:5432/vectors
       AWS_ENDPOINT: http://floci:4566
   product_db:
     image: mongo:7
   vector_db:
     image: pgvector/pgvector:pg16
   floci:
     image: "localstack/localstack:3"
   identity-db-scraper:
     image: someorg/db-scraper:2
   catalog-db-scraper:
     image: someorg/db-scraper:2
`)
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	analysis, err := AnalyzeComposeFile(root, "compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("SQL=%v DOC=%v OBJ=%v AMBIG=%v WORKLOAD=%v INFRA=%v",
		analysis.SQLInstances, analysis.DocumentDatabaseInstances,
		analysis.ObjectStorageServices, analysis.AmbiguousServices,
		analysis.WorkloadServices, analysis.InfrastructureServices)

	// pgvector Postgres is a SQL provider instance (was dropped on baseline).
	if !slices.Contains(analysis.SQLInstances, "vector-db") {
		t.Fatalf("pgvector service not identified as a SQL/Postgres instance: SQL=%v", analysis.SQLInstances)
	}
	// MongoDB is a document database, not SQL (binding name preserved as-is).
	if !slices.Contains(analysis.DocumentDatabaseInstances, "product-db") {
		t.Fatalf("mongo service not identified as a document-database instance: DOC=%v", analysis.DocumentDatabaseInstances)
	}
	if slices.Contains(analysis.SQLInstances, "product-db") {
		t.Fatalf("mongo service must not be counted as a SQL/Postgres instance: SQL=%v", analysis.SQLInstances)
	}
	// S3 emulator is object storage, identified by its image.
	if !slices.Contains(analysis.ObjectStorageServices, "floci") {
		t.Fatalf("localstack S3 emulator not identified as object storage: OBJ=%v", analysis.ObjectStorageServices)
	}
	// Scraper services are consumers, never inferred Postgres instances.
	for _, scraper := range []string{"identity-db-scraper", "catalog-db-scraper"} {
		if slices.Contains(analysis.SQLInstances, scraper) || slices.Contains(analysis.InfrastructureServices, scraper) {
			t.Fatalf("scraper service %q must not be classified as a SQL/Postgres provider: SQL=%v INFRA=%v",
				scraper, analysis.SQLInstances, analysis.InfrastructureServices)
		}
	}
}

// TestComposeDetectionKeepsPostgresProviderMarkers guards the positive side of
// the SQL classifier after removing the bare "pg" token: real Postgres images
// and names still classify as Postgres so valid bindings are preserved.
func TestComposeDetectionKeepsPostgresProviderMarkers(t *testing.T) {
	for _, service := range []string{
		"postgres:16",
		"docker.io/library/postgres:16",
		"postgresql:16",
	} {
		if !composePostgresMarker(strings.ToLower(service)) {
			t.Fatalf("Postgres image %q must classify as Postgres", service)
		}
	}
	for _, ambiguous := range []string{"someorg/db-scraper:2", "images/app-pg-tools:1"} {
		if composePostgresMarker(strings.ToLower(ambiguous)) {
			t.Fatalf("image %q must not classify as Postgres from a bare pg/db token", ambiguous)
		}
	}
}

// TestComposeMongoDBMarkerExcludesScrapers is the narrow regression for the
// broad "mongo" substring detection: a scraping consumer whose name or image
// contains "mongo" is not a MongoDB server, while real MongoDB providers and
// the J-Commerce binding names still classify.
func TestComposeMongoDBMarkerExcludesScrapers(t *testing.T) {
	for _, provider := range []string{
		"mongo:7",
		"docker.io/library/mongo:7",
		"product-mongo",
		"mongodb-cluster",
	} {
		if !composeMongoDBMarker(strings.ToLower(provider)) {
			t.Fatalf("MongoDB provider %q must classify as a document database", provider)
		}
	}
	for _, consumer := range []string{
		"mongo-scraper",
		"someorg/mongo-scraper:2",
	} {
		value := strings.ToLower(consumer)
		if !composeMongoDBMarker(value) || !composeScraperMarker(value) {
			t.Fatalf("consumer %q must carry both the mongo and scraper word for the guard", consumer)
		}
	}
}

// TestComposeDetectionSeparatesMongoProvidersFromScrapers asserts the
// end-to-end classification: a real MongoDB service stays a document-database
// instance, while a scraping service whose name or image contains "mongo"
// stays a consumer and never inflates the document-database inventory.
func TestComposeDetectionSeparatesMongoProvidersFromScrapers(t *testing.T) {
	root := t.TempDir()
	data := []byte(`services:
    product_db:
      image: mongo:7
    mongo-scraper:
      image: someorg/mongo-scraper:2
    mongo-db:
      image: someorg/mongo-scraper:2
    stats-db:
      image: jcommerce/stats-db:1
`)
	// Name-only scraper: build-only service named "...-scraper" has no image
	// classification at all (build-only services are application source).
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	analysis, err := AnalyzeComposeFile(root, "compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(analysis.DocumentDatabaseInstances, "product-db") {
		t.Fatalf("mongo provider not identified as document database: DOC=%v", analysis.DocumentDatabaseInstances)
	}
	if !slices.Contains(analysis.AmbiguousServices, "mongo-db") {
		t.Fatalf("conflicting mongo provider-name and scraper-image evidence must remain ambiguous: AMBIG=%v", analysis.AmbiguousServices)
	}
	for _, consumer := range []string{"mongo-scraper", "mongo-db", "stats-db"} {
		if slices.Contains(analysis.DocumentDatabaseInstances, consumer) {
			t.Fatalf("consumer service %q must not be classified as a document-database provider: DOC=%v",
				consumer, analysis.DocumentDatabaseInstances)
		}
		if slices.Contains(analysis.InfrastructureServices, consumer) {
			t.Fatalf("consumer service %q must not be classified as infrastructure: INFRA=%v",
				consumer, analysis.InfrastructureServices)
		}
	}
}

// TestNormalizeComposeSourceKeepsMixedProvidersAndConsumers covers the
// consumer path the wizard actually walks (0428-289 review P1): guided init
// re-normalizes the selected workload source and drops every component that
// carries an InfrastructureClass (cmd/baha/app_init_selection.go). A scraper
// that merely reads MongoDB, or an unrelated image whose name contains the
// "moto" fragment ("example/motor-api:1"), must stay a consumer: normalizeComposeSource
// must not re-classify it as infrastructure through classifyInfrastructure
// after detectComposeServices already excluded it.
func TestNormalizeComposeSourceKeepsMixedProvidersAndConsumers(t *testing.T) {
	snapshot := Snapshot{Files: map[string][]byte{
		"compose.yaml": []byte(`services:
  app:
    image: example/app:1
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
`),
	}}
	components, err := normalizeComposeSource(snapshot, WorkloadSourceCandidate{Path: "compose.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]string{}
	for _, component := range components {
		byID[component.ID] = component.InfrastructureClass
	}
	for id, class := range map[string]string{
		"product-db":    "database.document",
		"vector-db":     "database.sql",
		"floci":         "storage.object",
		"app":           "",
		"mongo-scraper": "",
		"motor-api":     "",
	} {
		if byID[id] != class {
			t.Fatalf("component %q infrastructure class = %q, want %q (all: %#v)", id, byID[id], class, byID)
		}
	}
}

// TestComposeObjectStorageMarkerRequiresBoundedEmulatorProof pins the moto
// fragment guard: only a bounded moto repository token or the bare name is S3
// emulator evidence, never an arbitrary substring of an unrelated service or
// image name.
func TestComposeObjectStorageMarkerRequiresBoundedEmulatorProof(t *testing.T) {
	for _, provider := range []string{
		"moto", "moto/server", "someorg/moto:5", "moto-s3", "moto_localstack",
		"minio/minio", "localstack/localstack:3", "seaweedfs", "zenko",
	} {
		if !composeObjectStorageMarker(strings.ToLower(provider)) {
			t.Fatalf("object storage provider %q must classify", provider)
		}
	}
	for _, consumer := range []string{
		"motor-api", "example/motor-api:1", "demotone", "motormq",
	} {
		if composeObjectStorageMarker(strings.ToLower(consumer)) {
			t.Fatalf("consumer %q must not classify as object storage without emulator proof", consumer)
		}
	}
}

func TestReclaimableReplacedInfrastructureVolumesPreservesScraperConsumer(t *testing.T) {
	rendered := []byte(`{
	  "services": {
	    "app": {"image":"example/app"},
	    "postgres-scraper": {
	      "image":"someorg/postgres-scraper:2",
	      "volumes":[{"type":"volume","source":"scraper-data","target":"/data"}]
	    }
	  },
	  "volumes":{"scraper-data":{"name":"bh-demo_scraper-data"}}
	}`)
	got, err := ReclaimableReplacedInfrastructureVolumes(rendered, []string{"app"}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("consumer volume must not be reclaimed, got %#v", got)
	}
}
