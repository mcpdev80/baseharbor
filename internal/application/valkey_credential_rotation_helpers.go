package application

import (
	"context"
	"errors"
	"strings"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// valkeyMemberCLIArgs returns the valkey-cli connection arguments for a member.
// Single-instance (count==1) uses native TLS with the CA cert; HA (count>1)
// uses plaintext internally because the HAProxy gateway terminates TLS for
// consumers. Keeping this decision in one place ensures credential rotation and
// verification stay consistent with the member's actual internal transport.
func valkeyMemberCLIArgs(m Manifest, instance string) string {
	if valkeyMemberCount(m, instance) == 1 {
		return "--tls --cacert /run/baseharbor/tls/ca.pem -h localhost -p 6379"
	}
	return "-h localhost -p 6379"
}

func valkeyAddPassword(ctx context.Context, runtime bhruntime.RuntimeProvider, files RuntimeFiles, m Manifest, instance, service, oldPassword, newPassword string) error {
	cliArgs := valkeyMemberCLIArgs(m, instance)
	script := "IFS= read -r old_password\nIFS= read -r new_password\nexport VALKEYCLI_AUTH=\"$old_password\"\nprintf '>%s' \"$new_password\" | valkey-cli " + cliArgs + " -x ACL SETUSER default on >/dev/null\n"
	_, err := runtime.ExecProjectInput(ctx, files.Project, files.Compose, files.Env, []byte(oldPassword+"\n"+newPassword+"\n"), service, "sh", "-ceu", script)
	return err
}

func valkeyRemovePassword(ctx context.Context, runtime bhruntime.RuntimeProvider, files RuntimeFiles, m Manifest, instance, service, activePassword, retiredPassword string) error {
	cliArgs := valkeyMemberCLIArgs(m, instance)
	script := "IFS= read -r active_password\nIFS= read -r retired_password\nexport VALKEYCLI_AUTH=\"$active_password\"\nprintf '<%s' \"$retired_password\" | valkey-cli " + cliArgs + " -x ACL SETUSER default >/dev/null\n"
	_, err := runtime.ExecProjectInput(ctx, files.Project, files.Compose, files.Env, []byte(activePassword+"\n"+retiredPassword+"\n"), service, "sh", "-ceu", script)
	return err
}

func valkeyVerifyPassword(ctx context.Context, runtime bhruntime.RuntimeProvider, files RuntimeFiles, m Manifest, instance, service, password string, wantAccepted bool) error {
	cliArgs := valkeyMemberCLIArgs(m, instance)
	script := "IFS= read -r password\nexport VALKEYCLI_AUTH=\"$password\"\nout=\"$(valkey-cli " + cliArgs + " ping 2>&1 || true)\"\nprintf '%s' \"$out\"\n"
	out, err := runtime.ExecProjectInput(ctx, files.Project, files.Compose, files.Env, []byte(password+"\n"), service, "sh", "-ceu", script)
	if err != nil {
		return err
	}
	accepted := strings.TrimSpace(out) == "PONG"
	if accepted != wantAccepted {
		if wantAccepted {
			return errors.New("credential was rejected")
		}
		return errors.New("retired credential is still accepted")
	}
	return nil
}
