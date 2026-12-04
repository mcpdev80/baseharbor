package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/applicationbackup"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

func TestRecoveryComposeModelAcceptsNormalizedAndShortVolumeSyntax(t *testing.T) {
	for _, tc := range []struct {
		name       string
		input      string
		wantSource string
		wantTarget string
		wantType   string
	}{
		{
			name:       "normalized object",
			input:      `{"services":{"api":{"volumes":[{"type":"volume","source":"data","target":"/data"}]}},"volumes":{"data":{}}}`,
			wantSource: "data",
			wantTarget: "/data",
			wantType:   "volume",
		},
		{
			name:       "compose short syntax",
			input:      `{"services":{"api":{"volumes":["data:/data"]}},"volumes":{"data":{}}}`,
			wantSource: "data",
			wantTarget: "/data",
		},
		{
			name:       "bind short syntax with options",
			input:      `{"services":{"api":{"volumes":["./cache:/cache:ro"]}}}`,
			wantSource: "./cache",
			wantTarget: "/cache",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var model recoveryComposeModel
			if err := json.Unmarshal([]byte(tc.input), &model); err != nil {
				t.Fatal(err)
			}
			mounts := model.Services["api"].Volumes
			if len(mounts) != 1 {
				t.Fatalf("mounts=%d want 1", len(mounts))
			}
			got := mounts[0]
			if got.Source != tc.wantSource || got.Target != tc.wantTarget || got.Type != tc.wantType {
				t.Fatalf("mount=%#v want source=%q target=%q type=%q", got, tc.wantSource, tc.wantTarget, tc.wantType)
			}
		})
	}
}

func TestApplicationBackupCapturesEveryOwnedWorkloadVolume(t *testing.T) {
	const compose = `services:
  api:
    image: example/api:1
    volumes: [cache:/cache, postgres-data:/data, shared:/shared]
volumes:
  cache: {}
  postgres-data: {}
  shared:
    external: true
`
	t.Setenv("BASEHARBOR_RUNTIME_API_URL", "")
	for _, missing := range []string{"", "postgres-data"} {
		name := "captures both owned volumes"
		if missing != "" {
			name = "rejects missing owned volume before writing archive"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte(compose), 0600); err != nil {
				t.Fatal(err)
			}
			manifest := application.WithWorkloadComponents(application.New("volume-recovery", "dev", false, false, false), "api")
			store := application.Store{Root: filepath.Join(root, "apps"), Namespace: "backup-fixture"}
			resolved := resolvedApplication{
				Manifest: manifest, RepositoryRoot: root, FromRepository: true,
				Store: store, DeploymentStateRoot: filepath.Join(root, "deployment-state"),
			}
			files := application.RuntimeFilesFor(store, manifest)
			if err := os.MkdirAll(files.Dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(files.Env, nil, 0600); err != nil {
				t.Fatal(err)
			}
			runtime := &workloadVolumeBackupFixture{project: files.Project, missing: missing}
			output := filepath.Join(root, "backup.bhbackup")
			password := []byte("workload backup fixture password")
			err := captureApplicationBackup(t.Context(), runtime, bhruntime.Files{}, resolved, files, recoverySelectionArgs{}, password, output)
			if missing != "" {
				if err == nil || !strings.Contains(err.Error(), files.Project+"_"+missing+" is declared but not materialized") {
					t.Fatalf("expected the missing volume to block capture, got %v", err)
				}
				if _, statErr := os.Stat(output); !os.IsNotExist(statErr) || len(runtime.exports) != 0 {
					t.Fatalf("failed discovery created backup state: stat=%v exports=%v", statErr, runtime.exports)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			archive, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			payload, err := applicationbackup.Open(archive, password)
			if err != nil {
				t.Fatal(err)
			}
			recovery, found, err := applicationbackup.RecoveryManifestFromPayload(payload)
			if err != nil || !found {
				t.Fatalf("decode recovery manifest: found=%v err=%v", found, err)
			}
			var owned []string
			var externalPreserved bool
			for _, contributor := range recovery.Contributors {
				if contributor.StateClass != applicationbackup.StateWorkloadStorage {
					continue
				}
				if contributor.Selected && contributor.Durable && contributor.Ownership == "application" {
					owned = append(owned, contributor.LogicalResource)
				}
				if contributor.LogicalResource == "shared" {
					externalPreserved = !contributor.Selected && contributor.Ownership == "external"
				}
			}
			if !externalPreserved {
				t.Fatal("external volume must be recorded without being selected")
			}
			if want := []string{"cache", "postgres-data"}; !reflect.DeepEqual(owned, want) {
				t.Fatalf("owned workload storage contributors = %v, want %v", owned, want)
			}
			if want := []string{files.Project + "_cache", files.Project + "_postgres-data"}; !reflect.DeepEqual(runtime.exports, want) {
				t.Fatalf("exported volumes = %v, want %v", runtime.exports, want)
			}
			storage, err := applicationbackup.WorkloadStorageFromPayload(payload)
			if err != nil || len(storage) != 2 || len(storage["cache"]) == 0 || len(storage["postgres-data"]) == 0 {
				t.Fatalf("workload storage payload does not match the owned volume manifest: %v", err)
			}
		})
	}
}

type workloadVolumeBackupFixture struct {
	bhruntime.RuntimeProvider
	project string
	missing string
	exports []string
}

func (*workloadVolumeBackupFixture) ConfigJSONProjectFilesEnv(context.Context, string, string, map[string]string, ...string) (string, error) {
	return `{"services":{"api":{"volumes":["cache:/cache","postgres-data:/data","shared:/shared"]}},"volumes":{"cache":{},"postgres-data":{},"shared":{"external":true}}}`, nil
}

func (r *workloadVolumeBackupFixture) InspectProjectResource(_ context.Context, project string, resource bhruntime.ProjectResource) (bool, error) {
	if project != r.project || resource.Kind != "volume" || !strings.HasPrefix(resource.Name, r.project+"_") {
		return false, fmt.Errorf("unexpected workload resource: %s %+v", project, resource)
	}
	return resource.Name != r.project+"_"+r.missing, nil
}

func (r *workloadVolumeBackupFixture) ExportOwnedVolume(_ context.Context, project, volume string) ([]byte, error) {
	if project != r.project || !strings.HasPrefix(volume, r.project+"_") {
		return nil, fmt.Errorf("unexpected owned volume export: %s %s", project, volume)
	}
	r.exports = append(r.exports, volume)
	return []byte("fixture export data"), nil
}
