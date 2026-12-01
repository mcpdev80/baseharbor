package runtime_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/runtime"
)

// TestManualRepro0428_329 documents the card-0428-329 manual repro protocol:
// which volumes, expected vs observed Shared/deletion, for the fixed heuristic.
func TestManualRepro0428_329(t *testing.T) {
	for _, engine := range []string{"docker", "podman"} {
		dir := t.TempDir()
		command := filepath.Join(dir, engine)
		script := `#!/bin/sh
case "$1 $2" in
"container ls") printf 'app\n' ;;
"container inspect") printf '%s\n' '/app|app-project||[{"Type":"volume","Name":"state"},{"Type":"volume","Name":"owned-backup"},{"Type":"volume","Name":"foreign-backup"}]' ;;
"volume ls") printf 'state\nowned-backup\nforeign-backup\n' ;;
"volume inspect")
case "$5" in
state) printf '{"Name":"state","Labels":{"com.docker.compose.project":"app-project","io.baseharbor.owner":"app-project"}}' ;;
owned-backup) printf '{"Name":"owned-backup","Labels":{"com.docker.compose.project":"app-project","io.baseharbor.owner":"app-project","io.baseharbor.backup":"true"}}' ;;
foreign-backup) printf '{"Name":"foreign-backup","Labels":{"com.docker.compose.project":"other-project","io.baseharbor.owner":"other-project","io.baseharbor.foo":"backup-substr"}}' ;;
esac ;;
*) exit 9 ;;
esac
`
		if err := os.WriteFile(command, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		volumes, err := runtime.NewCLIBackend(command).InventoryRepositoryVolumes(context.Background(), "app-project")
		if err != nil {
			t.Fatal(err)
		}
		byName := map[string]runtime.RepositoryVolume{}
		for _, v := range volumes {
			byName[v.Name] = v
		}
		owned, ok := byName["owned-backup"]
		if !ok {
			t.Fatalf("owned-backup missing")
		}
		foreign, ok := byName["foreign-backup"]
		if !ok {
			t.Fatalf("foreign-backup missing")
		}
		// Expected (card 0428-329): owned recovery/backup => Shared=false (deleted);
		// foreign => Shared=true (spared).
		if owned.Shared {
			t.Fatalf("[%s] owned-backup expected Shared=false (full destroy deletes), observed Shared=true", engine)
		}
		if !foreign.Shared {
			t.Fatalf("[%s] foreign-backup expected Shared=true (spared), observed Shared=false", engine)
		}
		t.Logf("[%s] owned-backup: project=%q Shared=%v (expected Shared=false => deleted) OK", engine, owned.Project, owned.Shared)
		t.Logf("[%s] foreign-backup: project=%q Shared=%v (expected Shared=true => spared) OK", engine, foreign.Project, foreign.Shared)
	}
}
