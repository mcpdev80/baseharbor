package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/machine"
	repositoryinspect "github.com/mcpdev80/baseharbor/internal/repositoryinspect"
)

func TestAppInspectCommandIsReadOnlyAndReportsConfidence(t *testing.T) {
	root := t.TempDir()
	mustWriteInspectTestFile(t, root, "compose.yaml", `services:
  api:
    image: example/api
    ports:
      - "8080:8080"
  db:
    image: postgres:17
`)
	mustWriteInspectTestFile(t, root, ".env.example", "DATABASE_URL=\nOPENAI_API_KEY=\n")

	var out bytes.Buffer
	if err := appInspectCommand().Run(context.Background(), []string{root}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"Capabilities:", "SQL Database", "OPENAI_API_KEY", "No changes were made."} {
		if !strings.Contains(text, want) {
			t.Fatalf("output missing %q:\n%s", want, text)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "baseharbor.yaml")); !os.IsNotExist(err) {
		t.Fatalf("inspect mutated repository, stat err = %v", err)
	}
}

func TestAppInspectMalformedComposeHasActionableError(t *testing.T) {
	const privateValue = "noecho"
	for _, tt := range []struct {
		name    string
		content string
	}{
		{name: "indentation", content: "services:\n  api:\n    image: nginx:alpine\n   ports:\n      - 8080:80\n"},
		{name: "invalid syntax", content: "services: [\n"},
		{name: "invalid structure", content: "services: " + privateValue + "\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			const file = "deploy/compose.yaml"
			mustWriteInspectTestFile(t, root, file, tt.content)
			var out, diagnostics, human bytes.Buffer
			err := runWithIO(t.Context(), []string{"app", "setup", "inspect", root, "-o", "json"}, &out, &diagnostics)
			problem := machine.Classify(classifyMachineCLIError(err))
			if cli.ResolveProcessExitCode(err) != 1 || problem.Code != machine.ErrorInvalidWorkload ||
				problem.CauseCode != "invalid_compose_yaml" || problem.Resource != file || problem.Next == "" || out.Len() != 0 {
				t.Fatalf("expected structured invalid Compose error, got %+v and stdout %q", problem, out.String())
			}
			data, err := json.Marshal(machine.ResultError(problem))
			if err != nil {
				t.Fatal(err)
			}
			formatCLIErrorVerbose(&human, problem, true)
			for _, output := range []string{string(data), human.String()} {
				if strings.Contains(output, privateValue) || strings.Contains(output, "yaml: line 1") || !strings.Contains(output, file) {
					t.Fatalf("unsafe or incomplete diagnostic: %s", output)
				}
			}
		})
	}
}

func TestAppInspectJSONUsesSharedResult(t *testing.T) {
	root := t.TempDir()
	mustWriteInspectTestFile(t, root, "package.json", `{"dependencies":{"ioredis":"latest"}}`)

	var out bytes.Buffer
	if err := appInspectCommand().Run(context.Background(), []string{"--json", root}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var result repositoryinspect.Result
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Findings) != 1 || result.Findings[0].Capability != "cache.key-value" ||
		result.Findings[0].Confidence != repositoryinspect.ConfidenceSuggested {
		t.Fatalf("result = %#v", result)
	}
}

func TestInspectPlainReconciledDefaultCapabilitiesOnce(t *testing.T) {
	for _, test := range []struct {
		name, manifest, additional string
		sqlRows, cacheRows         int
	}{
		{name: "reconciled", manifest: "", sqlRows: 1, cacheRows: 1},
		{name: "distinct", additional: "  replica:\n    image: postgres:17\n  second-cache:\n    image: redis:7\n", sqlRows: 3, cacheRows: 3},
		{name: "manifest free", manifest: "absent", sqlRows: 1, cacheRows: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			mustWriteInspectTestFile(t, root, "compose.yaml", "services:\n  app:\n    image: example/app:1\n  db:\n    image: postgres:17\n  broker:\n    image: redis:7\n"+test.additional)
			if test.manifest != "absent" {
				mustWriteInspectTestFile(t, root, "baseharbor.yaml", "version: 1\napp:\n  name: inspect-app\n  environment: dev\nservices:\n  sql:\n    enabled: true\n  cache:\n    enabled: true\n")
			}
			var plain, wire bytes.Buffer
			for format, out := range map[string]*bytes.Buffer{"--plain": &plain, "--json": &wire} {
				if err := runWithIO(t.Context(), []string{"app", "setup", "inspect", root, format}, out, &bytes.Buffer{}); err != nil {
					t.Fatal(err)
				}
			}
			if sql, cache := strings.Count(plain.String(), "  SQL Database "), strings.Count(plain.String(), "  Cache "); sql != test.sqlRows || cache != test.cacheRows {
				t.Errorf("plain SQL rows = %d, cache rows = %d:\n%s", sql, cache, plain.String())
			}
			var result repositoryinspect.Result
			if err := json.Unmarshal(wire.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if test.name == "reconciled" {
				for _, capability := range []string{"database.sql", "cache.key-value"} {
					evidence := map[repositoryinspect.EvidenceKind]bool{}
					for _, finding := range result.Findings {
						if finding.Capability == capability {
							for _, entry := range finding.Evidence {
								evidence[entry.Kind] = true
							}
						}
					}
					if !evidence[repositoryinspect.EvidenceManifest] || !evidence[repositoryinspect.EvidenceCompose] {
						t.Errorf("missing raw %s provenance: %v", capability, evidence)
					}
				}
			}
		})
	}
}

func TestAppInspectRejectsUnknownOptions(t *testing.T) {
	for _, tt := range []struct {
		args []string
		flag string
	}{
		{args: []string{"--write"}, flag: "--write"},
		{args: []string{".", "--workload-source", "compose:compose.yaml"}, flag: "--workload-source"},
	} {
		var out, diagnostics bytes.Buffer
		err := runWithIO(t.Context(), append([]string{"app", "setup", "inspect"}, tt.args...), &out, &diagnostics)
		if cli.ExitCode(err) != 2 || !strings.Contains(err.Error(), "unknown option "+tt.flag) || out.Len() != 0 {
			t.Fatalf("%v: stdout %q, error %v", tt.args, out.String(), err)
		}
	}
}

func mustWriteInspectTestFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAppInspectGuidesExplicitWorkloadSelection(t *testing.T) {
	root := filepath.Join(t.TempDir(), "demo")
	mustWriteInspectTestFile(t, root, "compose.yaml", "services:\n  api:\n    image: nginx:alpine\n")
	mustWriteInspectTestFile(t, root, "docker-compose.yml", "services:\n  worker:\n    image: nginx:alpine\n")
	t.Chdir(root)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	for _, name := range []string{"BASEHARBOR_TARGET", "BASEHARBOR_ENVIRONMENT"} {
		t.Setenv(name, "")
	}
	var human, rawJSON, diagnostics bytes.Buffer
	if err := runWithIO(t.Context(), []string{"app", "setup", "inspect", ".", "--plain"}, &human, &diagnostics); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"compose.yaml", "docker-compose.yml"} {
		want := "baha app setup init --workload-source 'compose:" + path + "'"
		if !strings.Contains(human.String(), want) {
			t.Errorf("missing selection command %q in %s", want, human.String())
		}
	}
	if err := runWithIO(t.Context(), []string{"app", "setup", "inspect", ".", "-o", "json"}, &rawJSON, &diagnostics); err != nil {
		t.Fatal(err)
	}
	var result repositoryinspect.Result
	if err := json.Unmarshal(rawJSON.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.WorkloadSourceResolution.State != repositoryinspect.WorkloadSourceResolutionAmbiguous ||
		result.SelectedWorkloadSource != nil || len(result.WorkloadSourceCandidates) != 2 {
		t.Fatalf("JSON lost the ambiguity: %+v", result.WorkloadSourceResolution)
	}
	for _, name := range []string{"baseharbor.yaml", repositoryinspect.RepositoryMetadataName} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatalf("inspect changed %s: %v", name, err)
		}
	}

	ctx := testOperatorContext(t.Context())
	for _, bad := range []string{"compose:missing.yml", "compose:../foreign.yml"} {
		err := runWithIO(ctx, []string{"app", "setup", "init", "--workload-source", bad}, &bytes.Buffer{}, &diagnostics)
		if err == nil || !strings.Contains(err.Error(), "was not detected") {
			t.Fatalf("invalid source %q returned %v", bad, err)
		}
	}
	if err := runWithIO(ctx, []string{"app", "setup", "init", "--workload-source", "compose:docker-compose.yml"}, &bytes.Buffer{}, &diagnostics); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(repositoryinspect.RepositoryMetadataName)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := repositoryinspect.ParseRepositoryMetadata(data)
	if err != nil || metadata.WorkloadSource.Path != "docker-compose.yml" {
		t.Fatalf("init saved metadata %+v, error %v", metadata, err)
	}
}

func TestAppInspectVerboseKeepsDetailedEvidence(t *testing.T) {
	root := t.TempDir()
	mustWriteInspectTestFile(t, root, "compose.yaml", `services:
  api:
    image: example/api
  db:
    image: postgres:18
`)

	var concise bytes.Buffer
	if err := appInspectCommand().Run(context.Background(), []string{root}, &concise, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(concise.String(), "compose service db matches database.sql") {
		t.Fatalf("concise output leaked detailed evidence:\n%s", concise.String())
	}

	var verbose bytes.Buffer
	if err := appInspectCommand().Run(context.Background(), []string{"--verbose", root}, &verbose, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(verbose.String(), "compose service db matches database.sql") {
		t.Fatalf("verbose output missing detailed evidence:\n%s", verbose.String())
	}
}

func TestAppInspectSummarizesAmbiguousComposeRoles(t *testing.T) {
	root := t.TempDir()
	mustWriteInspectTestFile(t, root, "compose.yaml", `services:
  api:
    image: example/api
  db:
    image: postgres:18
`)
	mustWriteInspectTestFile(t, root, "deploy/docker-compose.yml", `services:
  worker:
    image: example/worker
  object-storage:
    image: minio/minio
`)

	var out bytes.Buffer
	if err := appInspectCommand().Run(context.Background(), []string{root}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"2 candidates", "workload: api", "infrastructure: db", "workload: worker", "infrastructure: object-storage"} {
		if !strings.Contains(text, want) {
			t.Fatalf("output missing %q:\n%s", want, text)
		}
	}
}
