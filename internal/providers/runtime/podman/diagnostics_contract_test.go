package podman

import "context"

// The workload readiness failure path (card 0429-052) asserts this optional
// provider interface in cmd/baha to capture container, health and Quadlet
// state before cleanup. Pin the method shape here so the concrete provider
// cannot drift from the asserted signature.
var _ interface {
	DiagnosticsProjectFilesEnv(context.Context, string, string, map[string]string, ...string) string
} = PodmanProvider{}
