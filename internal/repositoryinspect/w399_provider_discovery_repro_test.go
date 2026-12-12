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
// TestComposeDetectionKeepsScraperContradictionAmbiguous is the 0428-289
// review follow-up (P1): when a provider-like service name ("mongo-db",
// "postgres-db") is contradicted by a generic scraper image
// ("someorg/db-scraper:2"), the contradiction must be recorded as ambiguity
// BEFORE the scraper rule clears the provider flags. Otherwise the service
// loses every provider marker silently, is not ambiguous, and the wizard
// adopts it as workload without the explicit ambiguous-service confirmation.
func TestComposeDetectionKeepsScraperContradictionAmbiguous(t *testing.T) {
	root := t.TempDir()
	data := []byte(`services:
  app:
    image: example/app:1
  mongo-db:
    image: someorg/db-scraper:2
  postgres-db:
    image: someorg/db-scraper:2
`)
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	analysis, err := AnalyzeComposeFile(root, "compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, consumer := range []string{"mongo-db", "postgres-db"} {
		if !slices.Contains(analysis.AmbiguousServices, consumer) {
			t.Fatalf("contradictory %q must stay ambiguous for confirmation: AMBIG=%v WORKLOAD=%v",
				consumer, analysis.AmbiguousServices, analysis.WorkloadServices)
		}
		if slices.Contains(analysis.WorkloadServices, consumer) {
			t.Fatalf("contradictory %q must not be auto-adopted as workload: WORKLOAD=%v",
				consumer, analysis.WorkloadServices)
		}
		if slices.Contains(analysis.InfrastructureServices, consumer) {
			t.Fatalf("contradictory %q must not be classified as infrastructure: INFRA=%v",
				consumer, analysis.InfrastructureServices)
		}
	}
	if slices.Contains(analysis.SQLInstances, "postgres-db") || slices.Contains(analysis.DocumentDatabaseInstances, "mongo-db") {
		t.Fatalf("scraper images must not inflate provider inventories: SQL=%v DOC=%v",
			analysis.SQLInstances, analysis.DocumentDatabaseInstances)
	}
}

// TestComposeImageRepositoryIdentityStripsTagAndDigest pins that provider
// detection evaluates repository evidence only: a tag or digest suffix never
// establishes a provider (the 0428-289 review follow-up P2), while registry
// hosts with ports keep their path.
func TestComposeImageRepositoryIdentityStripsTagAndDigest(t *testing.T) {
	for _, tc := range []struct{ image, want string }{
		{"postgres:17", "postgres"},
		{"example/api:moto", "example/api"},
		{"valkey/valkey:8@sha256:640c5e62", "valkey/valkey"},
		{"quay.io/minio/minio:latest", "quay.io/minio/minio"},
		{"localhost:5000/moto", "localhost:5000/moto"},
		{"localhost:5000/moto:2", "localhost:5000/moto"},
		{"mongo:7", "mongo"},
		{"someorg/mongo-scraper:2", "someorg/mongo-scraper"},
		{"example/api", "example/api"},
	} {
		if got := composeImageRepositoryIdentity(tc.image); got != tc.want {
			t.Fatalf("composeImageRepositoryIdentity(%q) = %q, want %q", tc.image, got, tc.want)
		}
	}
	// A tag word that matches a provider or emulator marker is not evidence.
	if composeObjectStorageMarker(composeImageRepositoryIdentity("example/api:moto")) {
		t.Fatal("tag 'moto' must not classify example/api:moto as object storage")
	}
	if composePostgresMarker(composeImageRepositoryIdentity("example/api:postgres")) {
		t.Fatal("tag 'postgres' must not classify example/api:postgres as Postgres")
	}
}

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

// TestComposeDetectionExcludesMongoAdminClients is the 0428-289 review P2
// negative regression: an administration client image ("mongo-express") must
// never classify as a MongoDB document-database provider, even when the
// service name carries provider intent. The client is a consumer that connects
// to a server, not a replaceable infrastructure instance.
func TestComposeDetectionExcludesMongoAdminClients(t *testing.T) {
	root := t.TempDir()
	data := []byte(`services:
  app:
    image: example/app:1
  admin:
    image: mongo-express:1
  product_db:
    image: mongo:7
`)
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	analysis, err := AnalyzeComposeFile(root, "compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(analysis.DocumentDatabaseInstances, "admin") {
		t.Fatalf("mongo-express admin client must not be a document-database instance: DOC=%v",
			analysis.DocumentDatabaseInstances)
	}
	if slices.Contains(analysis.InfrastructureServices, "admin") {
		t.Fatalf("mongo-express admin client must not be infrastructure: INFRA=%v",
			analysis.InfrastructureServices)
	}
	if !slices.Contains(analysis.DocumentDatabaseInstances, "product-db") {
		t.Fatalf("genuine mongo server must stay a document-database instance: DOC=%v",
			analysis.DocumentDatabaseInstances)
	}
}

// TestClassifyInfrastructureStripsTagBeforeProviderChecks is the 0428-289
// review P2 negative regression for the shared classification path: the
// normalize fallback must strip tag and digest from the image before any
// provider check, so "example/api:pgvector" never classifies as database.sql
// and "example/api:localstack" never classifies as storage.object.
func TestClassifyInfrastructureStripsTagBeforeProviderChecks(t *testing.T) {
	for _, tc := range []struct{ name, image, want string }{
		{"api", "example/api:pgvector", ""},
		{"api", "example/api:localstack", ""},
		{"api", "example/api:moto", ""},
		{"api", "example/api:postgres", ""},
		{"api", "example/api@sha256:640c5e62", ""},
		{"product_db", "mongo:7", "database.document"},
		{"vector_db", "pgvector/pgvector:pg16", "database.sql"},
		{"floci", "localstack/localstack:3", "storage.object"},
		{"admin", "mongo-express:1", ""},
	} {
		if got := classifyInfrastructure(tc.name, tc.image); got != tc.want {
			t.Fatalf("classifyInfrastructure(%q, %q) = %q, want %q", tc.name, tc.image, got, tc.want)
		}
	}
}

// TestNormalizeComposeSourceExcludesTagWordProviders proves the full
// normalize path the wizard walks: a service whose image tag carries a
// provider word ("example/api:pgvector", "example/api:localstack") stays a
// workload component, while genuine providers still classify.
func TestNormalizeComposeSourceExcludesTagWordProviders(t *testing.T) {
	snapshot := Snapshot{Files: map[string][]byte{
		"compose.yaml": []byte(`services:
  api:
    image: example/api:pgvector
  floci:
    image: localstack/localstack:3
  product_db:
    image: mongo:7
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
		"api":        "",
		"floci":      "storage.object",
		"product-db": "database.document",
	} {
		if byID[id] != class {
			t.Fatalf("component %q infrastructure class = %q, want %q (all: %#v)", id, byID[id], class, byID)
		}
	}
}

// TestComposeDetectionExcludesMongoConsumersByServiceName is the 0428-289
// review P1 regression: a service named "mongo-express" or "mongoui" (consumer
// names) must not be classified as a document-database provider through the
// name-derived marker, even when the service name carries "mongo". The
// end-to-end path AnalyzeComposeFile -> normalizeComposeSource ->
// guidedWorkloadSelection must keep these as workload (not infrastructure).
func TestComposeDetectionExcludesMongoConsumersByServiceName(t *testing.T) {
	root := t.TempDir()
	data := []byte(`services:
  app:
    image: example/app:1
  mongo-express:
    image: mongo-express:1
  mongoui:
    image: mongoui:latest
  product_db:
    image: mongo:7
`)
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	analysis, err := AnalyzeComposeFile(root, "compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// Consumer names must not be document-database instances.
	for _, consumer := range []string{"mongo-express", "mongoui"} {
		if slices.Contains(analysis.DocumentDatabaseInstances, consumer) {
			t.Fatalf("consumer service %q must not be document-database instance: DOC=%v",
				consumer, analysis.DocumentDatabaseInstances)
		}
		if slices.Contains(analysis.InfrastructureServices, consumer) {
			t.Fatalf("consumer service %q must not be infrastructure: INFRA=%v",
				consumer, analysis.InfrastructureServices)
		}
	}
	// Consumer names with their own image must stay workload.
	snapshot := Snapshot{Files: map[string][]byte{"compose.yaml": data}}
	components, err := normalizeComposeSource(snapshot, WorkloadSourceCandidate{Path: "compose.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]string{}
	for _, component := range components {
		byID[component.ID] = component.InfrastructureClass
	}
	for id, class := range map[string]string{
		"app":           "",
		"mongo-express": "",
		"mongoui":       "",
		"product-db":    "database.document",
	} {
		if byID[id] != class {
			t.Fatalf("component %q infrastructure class = %q, want %q (all: %#v)", id, byID[id], class, byID)
		}
	}
}

// TestComposeDetectionMongoDBContradictedNameWithConsumerImage is the
// 0428-289 review P1 regression: a service named "mongo-db" with a consumer
// image ("mongo-express:1") must be ambiguous, not a confirmed document
// database. The contradiction (name says provider, image says consumer) must
// keep the service ambiguous so the wizard asks the user before adoption.
func TestComposeDetectionMongoDBContradictedNameWithConsumerImage(t *testing.T) {
	root := t.TempDir()
	data := []byte(`services:
  app:
    image: example/app:1
  mongo-db:
    image: mongo-express:1
  product_db:
    image: mongo:7
`)
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	analysis, err := AnalyzeComposeFile(root, "compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(analysis.AmbiguousServices, "mongo-db") {
		t.Fatalf("contradicted 'mongo-db' with consumer image must be ambiguous: AMBIG=%v WORKLOAD=%v",
			analysis.AmbiguousServices, analysis.WorkloadServices)
	}
	if slices.Contains(analysis.WorkloadServices, "mongo-db") {
		t.Fatalf("contradicted 'mongo-db' must not be auto-adopted as workload: WORKLOAD=%v",
			analysis.WorkloadServices)
	}
	if slices.Contains(analysis.DocumentDatabaseInstances, "mongo-db") {
		t.Fatalf("contradicted 'mongo-db' must not be document-database instance: DOC=%v",
			analysis.DocumentDatabaseInstances)
	}
}

// TestComposeMongoDBServerMarkerRejectsOrgNamespace is the 0428-289 review
// P2 negative regression: composeMongoDBServerMarker must inspect only the
// final repository name segment, so org/registry namespaces like
// "example/mongo-backup:1", "mongo-org/api:1", "mongodb/atlas-cli:1", or
// "percona/mongodb_exporter:0.40" do not classify as document-database
// providers. These must stay workload (not infrastructure) end-to-end.
func TestComposeMongoDBServerMarkerRejectsOrgNamespace(t *testing.T) {
	for _, image := range []string{
		"example/mongo-backup:1",
		"mongo-org/api:1",
		"mongodb/atlas-cli:1",
		"percona/mongodb_exporter:0.40",
	} {
		if composeMongoDBServerMarker(composeImageRepositoryIdentity(image)) {
			t.Fatalf("org namespace in %q must not establish MongoDB server evidence", image)
		}
	}
	// End-to-end: these services must stay workload, not infrastructure.
	snapshot := Snapshot{Files: map[string][]byte{
		"compose.yaml": []byte(`services:
  backup:
    image: example/mongo-backup:1
  api:
    image: mongo-org/api:1
  atlas-cli:
    image: mongodb/atlas-cli:1
  exporter:
    image: percona/mongodb_exporter:0.40
  product_db:
    image: mongo:7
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
		"backup":     "",
		"api":        "",
		"atlas-cli":  "",
		"exporter":   "",
		"product-db": "database.document",
	} {
		if byID[id] != class {
			t.Fatalf("component %q infrastructure class = %q, want %q (all: %#v)", id, byID[id], class, byID)
		}
	}
}

// TestComposeObjectStorageMarkerRejectsTagWords is the 0428-289 review P2
// regression: composeObjectStorageMarker must evaluate markers against the
// repository identity only, so a tag like ":localstack" is never provider
// evidence. "example/api:localstack" must stay workload, not infrastructure.
func TestComposeObjectStorageMarkerRejectsTagWords(t *testing.T) {
	for _, image := range []string{
		"example/api:localstack",
		"example/api:zenko",
		"example/api:storageos",
	} {
		repository := composeImageRepositoryIdentity(image)
		if composeObjectStorageMarker(image) {
			t.Fatalf("tag word in %q must not classify as object storage (raw=%q)", image, repository)
		}
	}
}
