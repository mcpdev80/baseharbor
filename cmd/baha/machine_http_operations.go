package main

import "sort"

type httpOperationKind uint8

const (
	httpRead httpOperationKind = iota + 1
	httpRuntimeMutation
	httpPlatformMutation
	httpLifecycle
)

// The executor and discovery share this transport support registry. Semantic
// descriptors, safety and authorization still come from machine.Operations.
var httpOperationKinds = map[string]httpOperationKind{
	"operator.identity":    httpRead,
	"control-plane.status": httpRead,
	"control-plane.doctor": httpRead,
	"control-plane.repair": httpPlatformMutation,
	"control-plane.up":     httpPlatformMutation,
	"openbao.rotate":       httpPlatformMutation,
	"dev.credentials":      httpPlatformMutation,
	"dev.domain":           httpPlatformMutation,
	"secret.set":           httpPlatformMutation,
	"target":               httpRead,
	"target.list":          httpRead,
	"app.list":             httpRead,
	"app.attach.inspect":   httpRead,
	"workspace.list":       httpRead,
	"inspect":              httpRead,
	"workspace.resolve":    httpRead,
	"workspace.status":     httpRead,
	"runtime.capabilities": httpRead,
	"runtime.list":         httpRead,
	"runtime.inspect":      httpRead,
	"runtime.metrics":      httpRead,
	"plan":                 httpRead,
	"app.preflight":        httpRead,
	"status":               httpRead,
	"doctor":               httpRead,
	"observe":              httpRead,
	"evidence":             httpRead,
	"provider.list":        httpRead,
	"provider.inspect":     httpRead,
	"provider.verify":      httpRead,
	"organization.inspect": httpRead,
	"organization.check":   httpRead,
	"policy.check":         httpRead,
	"policy.explain":       httpRead,
	"runtime.start":        httpRuntimeMutation,
	"runtime.stop":         httpRuntimeMutation,
	"runtime.restart":      httpRuntimeMutation,
	"workspace.update":     httpPlatformMutation,
	"app.new":              httpPlatformMutation,
	"app.create":           httpPlatformMutation,
	"app.configure":        httpPlatformMutation,
	"provider.add":         httpPlatformMutation,
	"provider.remove":      httpPlatformMutation,
	"organization.set":     httpPlatformMutation,
	"organization.update":  httpPlatformMutation,
	"app.stop":             httpLifecycle,
	"apply":                httpLifecycle,
	"update":               httpLifecycle,
	"repair":               httpLifecycle,
	"backup":               httpLifecycle,
	"restore":              httpLifecycle,
	"destroy":              httpLifecycle,
	"installation.destroy": httpLifecycle,
}

func (e *bahaMachineExecutor) SupportedOperationIDs() []string {
	ids := make([]string, 0, len(httpOperationKinds))
	for id := range httpOperationKinds {
		if id == "app.attach.inspect" && e.coreAuthority == nil {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
