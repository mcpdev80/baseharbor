// The freeze probe builds a fixture handoff through existing Core contracts.
package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/delivery"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/reconciliation"
	"github.com/mcpdev80/baseharbor/internal/runtime/model"
)

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	log.SetFlags(0)
	if len(os.Args) != 4 {
		log.Fatal("usage: probe <intent.yaml> <namespace> <resolved OCI image>")
	}
	source, err := os.ReadFile(os.Args[1])
	check(err)
	namespace, image := os.Args[2], os.Args[3]
	if !strings.Contains(image, "@sha256:") {
		log.Fatal("fixture requires a digest-pinned OCI image")
	}
	manifest, err := application.ParseYAML(string(source))
	check(err)
	intent, err := application.PortableContractFromManifest(manifest)
	check(err)
	if len(intent.Capabilities) != 1 || intent.Capabilities[0].Kind != capability.KeyValue {
		log.Fatal("expected one cache requirement")
	}
	appID, err := application.NewApplicationID()
	check(err)
	identity, err := deployment.NewDeploymentIdentity("proof", appID, manifest.Name, "dev")
	check(err)

	direct := delivery.Direct()
	delegated := delivery.Selection{
		Mode: delivery.ModeDelegated, Provider: "example.gitops", Owner: delivery.OwnerExternal,
	}
	check(direct.Validate())
	check(delegated.Validate())
	external := reconciliation.Evaluate(reconciliation.Desired{},
		reconciliation.Observed{Exists: true, Owner: reconciliation.OwnershipExternal})
	if external.State != reconciliation.StateForeignOwnership || external.Action != reconciliation.ActionBlocked {
		log.Fatal("Core did not block an external resource withdrawal")
	}

	requirement := intent.Capabilities[0]
	providers := []capability.Resource{}
	for _, product := range []capability.ProviderKind{capability.ProviderValkey, "example.resp"} {
		resource, err := capability.Resolve(appID, requirement, capability.Provider{
			Kind: product, Capabilities: []capability.Kind{capability.KeyValue},
		})
		check(err)
		providers = append(providers, resource)
	}
	if _, err := capability.Resolve(appID, requirement, capability.Provider{Kind: capability.ProviderPostgreSQL}); err == nil {
		log.Fatal("incompatible capability provider unexpectedly accepted")
	}

	secret := capability.SecretReference{Name: capability.ServiceBindingPassword, Reference: "baseharbor://fixture/cache-password"}
	check((capability.SecureBinding{Secrets: []capability.SecretReference{secret}}).Validate())
	for _, name := range []string{capability.ServiceBindingHost, capability.ServiceBindingPort, secret.Name} {
		check(capability.ValidateServiceBindingName(name))
	}
	plans := map[string]model.WorkloadPlan{}
	var sameScopeTarget deployment.ResolvedTarget
	for _, runtime := range []string{"docker", "podman", "kubernetes"} {
		scope := "local-fixture"
		access := deployment.AccessDefinition{Provider: "local", Reference: "local"}
		if runtime == "kubernetes" {
			scope, access = namespace, deployment.AccessDefinition{Provider: "native-api", Reference: "fixture-access"}
		}
		config := deployment.Config{
			Version: deployment.ConfigVersion,
			Access:  map[string]deployment.AccessDefinition{"probe": access},
			Targets: map[string]deployment.TargetDefinition{"proof": {
				Runtime: deployment.RuntimeDefinition{Provider: runtime},
				Access:  deployment.TargetAccess{Reference: "probe"}, Scope: scope,
			}},
		}
		if runtime == "kubernetes" {
			config.Targets["second-target"] = config.Targets["proof"]
		}
		check(config.Validate())
		if runtime == "kubernetes" {
			sameScopeTarget, err = config.ResolveTarget("second-target", "")
			check(err)
			if sameScopeTarget.AccessReference != "probe" || sameScopeTarget.RuntimeProvider != runtime {
				log.Fatal("second target did not preserve the runtime access axis")
			}
		}
		target, err := config.ResolveTarget("proof", "")
		check(err)
		if target.Scope != scope || target.RuntimeProvider != runtime || target.AccessProvider != access.Provider || target.AccessReference != "probe" {
			log.Fatalf("target resolution mismatch for %s: %+v", runtime, target)
		}
		plan := model.WorkloadPlan{
			Application: identity.ApplicationID, Environment: identity.Environment,
			Target:   model.Target{Scope: target.Scope},
			Services: []model.Service{{Name: "web", Image: image, Ports: []model.ContainerPort{{Container: 8080, Protocol: "tcp"}}}},
			Bindings: []model.Binding{
				{Name: capability.ServiceBindingHost, PublicValue: "cache"},
				{Name: capability.ServiceBindingPort, PublicValue: "6379"},
				{Name: secret.Name, SecretRef: secret.Reference},
			},
		}
		check(plan.Validate())
		plans[runtime] = plan
	}
	// Two BaseHarbor Targets can resolve to the same runtime scope and access.
	// The current Runtime Provider handoff discards the distinct DeploymentID.
	other, err := deployment.NewDeploymentIdentity("second-target", appID, manifest.Name, identity.Environment)
	check(err)
	firstPlan := plans["kubernetes"]
	otherPlan := firstPlan
	otherPlan.Application, otherPlan.Environment = other.ApplicationID, other.Environment
	otherPlan.Target.Scope = sameScopeTarget.Scope
	firstRuntimeKey := [3]string{firstPlan.Application, firstPlan.Environment, firstPlan.Target.Scope}
	otherRuntimeKey := [3]string{otherPlan.Application, otherPlan.Environment, otherPlan.Target.Scope}
	if identity.DeploymentID == other.DeploymentID || firstRuntimeKey != otherRuntimeKey {
		log.Fatal("ownership witness did not reproduce the runtime identity collision")
	}

	check(json.NewEncoder(os.Stdout).Encode(map[string]any{
		"intent_sha256": fmt.Sprintf("%x", sha256.Sum256(source)), "intent": intent,
		"identity": identity, "plans": plans, "capability_alternatives": providers,
		"runtime_identity_collision": true, "second_deployment_id": other.DeploymentID,
		"direct_delivery": direct, "delegated_delivery": delegated, "foreign_removal": external,
	}))
}
