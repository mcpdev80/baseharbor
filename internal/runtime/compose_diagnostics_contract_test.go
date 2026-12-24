package runtime

import "context"

// The workload readiness failure path (card 0429-052) asserts this optional
// provider interface in cmd/baha to capture Compose container and log state
// before a fail-closed rollback. The Docker provider embeds Compose and
// inherits the method. Pin the method shape here so Compose cannot drift from
// the asserted signature.
var _ interface {
	DiagnosticsProjectFilesEnv(context.Context, string, string, map[string]string, ...string) string
} = Compose{}
