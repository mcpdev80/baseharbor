package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectServiceImageIdentityBindsUniqueOwnerAndReturnsSafeMountFacts(t *testing.T) {
	runtimePath := filepath.Join(t.TempDir(), "podman")
	script := `#!/bin/sh
set -eu
if [ "$1" = container ] && [ "$2" = ls ]; then
	printf '%s\n' $CONTAINER_IDS
	exit 0
fi
if [ "$1" = container ] && [ "$2" = inspect ]; then
	if [ "$4" = "$LIST_FORMAT" ]; then
		for id in $CONTAINER_IDS; do
			printf '%s|/%s|baseharbor|<no value>|openbao-member-1|<no value>|{"Running":true,"Status":"running"}\n' "$id" "$id"
		done
		exit 0
	fi
	if [ "$4" = "$IMAGE_FORMAT" ] && [ "$5" = "$CONTAINER_ID" ]; then
		printf '%s\n' '"owned-container-id"' '"docker.io/openbao/openbao:2.7.1"' '"sha256:8b664b4dd46db74a327e373f7b9581e39a1447b7d788b9b69f664896683c14d5"' '"openbao"'
		for destination in $MOUNT_DESTINATIONS; do printf '"%s"\n' "$destination"; done
		exit 0
	fi
fi
if [ "$1" = image ] && [ "$2" = inspect ]; then
	printf '%s\n' 'docker.io/openbao/openbao@sha256:6d2b93856e3fcf7b18ad855a0b51eaba474dc8b79cf554379ea32034797d2acf'
	exit 0
fi
printf 'unexpected runtime arguments: %s\n' "$*" >&2
exit 2
`
	if err := os.WriteFile(runtimePath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONTAINER_IDS", "owned-container-id")
	t.Setenv("CONTAINER_ID", "owned-container-id")
	t.Setenv("LIST_FORMAT", runtimeContainerInspectTemplate)
	t.Setenv("IMAGE_FORMAT", projectServiceImageIdentityInspectTemplate)
	t.Setenv("MOUNT_DESTINATIONS", "/etc/hosts /run/baseharbor/openbao/openbao.hcl")
	compose := NewCLIBackend(runtimePath)
	identity, err := compose.ProjectServiceImageIdentity(context.Background(), "baseharbor", "openbao-member-1")
	if err != nil {
		t.Fatal(err)
	}
	if identity.ContainerID != "owned-container-id" || identity.Reference != "docker.io/openbao/openbao:2.7.1" || identity.Digest != "docker.io/openbao/openbao@sha256:6d2b93856e3fcf7b18ad855a0b51eaba474dc8b79cf554379ea32034797d2acf" || identity.ConfiguredUser != "openbao" || !identity.Running {
		t.Fatalf("container/image identity incomplete: %#v", identity)
	}
	if identity.MasksEtc || identity.MasksPasswd {
		t.Fatalf("unrelated mounts incorrectly mask passwd lookup: %#v", identity)
	}

	t.Setenv("MOUNT_DESTINATIONS", "/etc/passwd")
	identity, err = compose.ProjectServiceImageIdentity(context.Background(), "baseharbor", "openbao-member-1")
	if err != nil {
		t.Fatal(err)
	}
	if !identity.MasksPasswd || identity.MasksEtc {
		t.Fatalf("exact passwd mount was not represented safely: %#v", identity)
	}
	t.Setenv("MOUNT_DESTINATIONS", "/etc")
	identity, err = compose.ProjectServiceImageIdentity(context.Background(), "baseharbor", "openbao-member-1")
	if err != nil {
		t.Fatal(err)
	}
	if !identity.MasksEtc || identity.MasksPasswd {
		t.Fatalf("exact etc mount was not represented safely: %#v", identity)
	}

	t.Setenv("CONTAINER_IDS", "owned-container-id replacement-id")
	if _, err := compose.ProjectServiceImageIdentity(context.Background(), "baseharbor", "openbao-member-1"); err == nil {
		t.Fatal("ambiguous duplicate project/service containers were accepted")
	}
}
