package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/connectivityrelay"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

type connectivityEndpointInput struct {
	Application string `json:"application"`
	Environment string `json:"environment,omitempty"`
	Service     string `json:"service"`
	Port        int    `json:"port,omitempty"`
}

func connectCommand() *cli.Command {
	return &cli.Command{
		Name:    "connect",
		Summary: "Allow one explicit application service to reach another",
		Usage:   "baha app connection add SOURCE TARGET",
		Long:    "Creates one directional deny-by-default exception such as 'baha app connection add app-a/api app-b/sql'. BaseHarbor resolves environment, runtime network and target port from current runtime state. Qualify app@environment/service or service:port only when runtime state is ambiguous.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			filtered, format, err := parseReadOutputArgs(args, "connect")
			if err != nil {
				return err
			}
			args = filtered
			if len(args) != 2 {
				return usageError("baha app connection add requires SOURCE and TARGET", "Example: baha app connection add app-a/api app-b/sql")
			}
			sourceInput, err := parseConnectivityEndpointInput(args[0])
			if err != nil {
				return err
			}
			if sourceInput.Port != 0 {
				return usageError("SOURCE must not include a port", "BaseHarbor needs only the source service identity.")
			}
			targetInput, err := parseConnectivityEndpointInput(args[1])
			if err != nil {
				return err
			}
			progress := out
			if format == outputJSON {
				progress = io.Discard
			}
			result, err := connectApplications(ctx, sourceInput, targetInput, progress)
			if err != nil {
				return err
			}
			if format == outputJSON {
				return writeJSON(out, result)
			}
			return nil
		},
	}
}

func disconnectCommand() *cli.Command {
	return &cli.Command{
		Name:    "disconnect",
		Summary: "Remove one explicit cross-application connectivity exception",
		Usage:   "baha app connection remove SOURCE TARGET",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			filtered, format, err := parseReadOutputArgs(args, "disconnect")
			if err != nil {
				return err
			}
			args = filtered

			if len(args) != 2 {
				return usageError("baha app connection remove requires SOURCE and TARGET", "Example: baha app connection remove app-a/api app-b/sql")
			}
			source, err := parseConnectivityEndpointInput(args[0])
			if err != nil {
				return err
			}
			target, err := parseConnectivityEndpointInput(args[1])
			if err != nil {
				return err
			}
			rule, err := disconnectApplications(ctx, source, target)
			if err != nil {
				return err
			}
			if format == outputJSON {
				return writeJSON(out, rule)
			}
			term := cli.NewTerminal(ctx, out, errOut)
			term.Section("Connectivity")
			term.Result("REMOVED", "connectivity", formatConnectivityEndpoint(rule.Source)+" -> "+formatConnectivityEndpoint(rule.Target))
			return nil
		},
	}
}

func connectionsCommand() *cli.Command {
	return &cli.Command{
		Name:    "connections",
		Summary: "List explicit cross-application connectivity policy",
		Usage:   "baha app connection list",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			filtered, format, err := parseReadOutputArgs(args, "connections")
			if err != nil {
				return err
			}
			args = filtered

			if len(args) != 0 {
				return usageError("baha app connection list does not accept arguments", "Run 'baha app connection list --help' for usage.")
			}
			rules, err := listConnectivityRules(ctx)
			if err != nil {
				return err
			}
			if format == outputJSON {
				return writeJSON(out, normalizedConnectivityList(rules))
			}
			if len(rules) == 0 {
				fmt.Fprintln(out, "No cross-application connectivity is allowed.")
				return nil
			}
			for _, rule := range rules {
				fmt.Fprintf(out, "%s -> %s\n", formatConnectivityEndpoint(rule.Source), formatConnectivityEndpoint(rule.Target))
			}
			return nil
		},
	}
}

func reconcileConnectivityForManifest(ctx context.Context, out io.Writer, compose bhruntime.RuntimeProvider, resolved resolvedApplication) error {
	m := resolved.Manifest
	rules, err := application.LoadConnectivityRulesAt(resolved.TargetStateRoot)
	if err != nil {
		return err
	}
	if len(rules) == 0 {
		return nil
	}
	containers, err := compose.ListRuntimeContainers(ctx)
	if err != nil {
		return err
	}
	for _, rule := range rules {
		if !connectivityEndpointMatchesManifest(rule.Source, m) && !connectivityEndpointMatchesManifest(rule.Target, m) {
			continue
		}
		sourceContainers := containersForResolvedEndpoint(rule.Source, containers, resolved.Target.Name)
		targetContainers := containersForResolvedEndpoint(rule.Target, containers, resolved.Target.Name)
		if len(sourceContainers) == 0 || len(targetContainers) == 0 {
			continue
		}
		targetNetwork, err := resolveConnectivityTargetNetwork(ctx, compose, rule.Target, containers, resolved.Target.Name)
		if err != nil {
			return err
		}
		if err := convergeConnectivityRuleAt(ctx, compose, resolved.TargetStateRoot, resolved.Target.Name, rule, sourceContainers, targetNetwork); err != nil {
			return err
		}
		fmt.Fprintf(out, "[OK] connectivity       %s -> %s\n", formatConnectivityEndpoint(rule.Source), formatConnectivityEndpoint(rule.Target))
	}
	return nil
}

func suspendConnectivityForManifest(ctx context.Context, compose bhruntime.RuntimeProvider, resolved resolvedApplication) error {
	m := resolved.Manifest
	rules, err := application.LoadConnectivityRulesAt(resolved.TargetStateRoot)
	if err != nil {
		return err
	}
	if len(rules) == 0 {
		return nil
	}
	containers, err := compose.ListRuntimeContainers(ctx)
	if err != nil {
		return err
	}
	for _, rule := range rules {
		if !connectivityEndpointMatchesManifest(rule.Source, m) && !connectivityEndpointMatchesManifest(rule.Target, m) {
			continue
		}
		if err := suspendConnectivityRuleAt(ctx, compose, resolved.TargetStateRoot, resolved.Target.Name, rule, containers); err != nil {
			return err
		}
	}
	return nil
}

func convergeConnectivityRuleAt(ctx context.Context, compose bhruntime.RuntimeProvider, dataDir, namespace string, rule application.ConnectivityRule, sourceContainers []string, targetNetwork string) error {
	network := application.ConnectivityNetworkName(rule)
	if err := compose.EnsureManagedNetwork(ctx, network); err != nil {
		return fmt.Errorf("create connectivity network: %w", err)
	}
	connected := make([]string, 0, len(sourceContainers))
	for _, container := range sourceContainers {
		if err := compose.ConnectManagedNetwork(ctx, network, container, ""); err != nil {
			for _, attached := range connected {
				_ = compose.DisconnectManagedNetwork(context.Background(), network, attached)
			}
			return fmt.Errorf("attach connectivity source %s: %w", container, err)
		}
		connected = append(connected, container)
	}

	files, err := connectivityrelay.EnsureFilesAt(dataDir, namespace, connectivityrelay.RuntimeSpec{
		ID:            application.ConnectivityRuleID(rule),
		SourceNetwork: network,
		SourceAlias:   application.ConnectivityTargetAlias(rule),
		TargetNetwork: targetNetwork,
		TargetHost:    rule.Target.Service,
		TargetPort:    rule.Target.Port,
	})
	if err != nil {
		return err
	}
	if err := compose.ConfigProject(ctx, files.Project, files.Compose, files.Env); err != nil {
		return err
	}
	if err := compose.UpProject(ctx, files.Project, files.Compose, files.Env); err != nil {
		return fmt.Errorf("start directed connectivity relay: %w", err)
	}
	if err := waitConnectivityRelayReady(ctx, compose, files.Project); err != nil {
		return err
	}
	return nil
}

func convergeConnectivityRule(ctx context.Context, compose bhruntime.RuntimeProvider, rule application.ConnectivityRule, sourceContainers []string, targetNetwork string) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return convergeConnectivityRuleAt(ctx, compose, dataDir, "", rule, sourceContainers, targetNetwork)
}

func waitConnectivityRelayReady(ctx context.Context, compose bhruntime.RuntimeProvider, project string) error {
	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var lastStatus string
	for waitCtx.Err() == nil {
		containers, err := compose.ListRuntimeContainers(waitCtx)
		if err != nil {
			return err
		}
		var relay string
		for _, container := range containers {
			if container.Project == project && container.Service == "relay" {
				if relay != "" && relay != container.Name {
					return fmt.Errorf("connectivity relay project %s has multiple relay containers", project)
				}
				relay = container.Name
			}
		}
		if relay != "" {
			status, err := compose.ContainerHealthStatus(waitCtx, relay)
			if err != nil {
				return err
			}
			lastStatus = status
			if status == "healthy" {
				return nil
			}
		}
		select {
		case <-waitCtx.Done():
		case <-time.After(250 * time.Millisecond):
		}
	}
	return fmt.Errorf("directed connectivity relay did not become ready: last status %q: %w", lastStatus, waitCtx.Err())
}

func suspendConnectivityRuleAt(ctx context.Context, compose bhruntime.RuntimeProvider, dataDir, namespace string, rule application.ConnectivityRule, containers []bhruntime.RuntimeContainer) error {
	id := application.ConnectivityRuleID(rule)
	files, err := connectivityrelay.ExistingFilesAt(dataDir, namespace, id)
	if err == nil {
		if err := compose.DestroyProject(ctx, files.Project, files.Compose, files.Env); err != nil {
			return fmt.Errorf("stop directed connectivity relay: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	network := application.ConnectivityNetworkName(rule)
	for _, container := range containersForResolvedEndpoint(rule.Source, containers, namespace) {
		if err := compose.DisconnectManagedNetwork(ctx, network, container); err != nil {
			return fmt.Errorf("detach connectivity source %s: %w", container, err)
		}
	}
	if err := compose.RemoveManagedNetwork(ctx, network); err != nil {
		return fmt.Errorf("remove connectivity network: %w", err)
	}
	return nil
}

func suspendConnectivityRule(ctx context.Context, compose bhruntime.RuntimeProvider, rule application.ConnectivityRule, containers []bhruntime.RuntimeContainer) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return suspendConnectivityRuleAt(ctx, compose, dataDir, "", rule, containers)
}

func connectivityEndpointMatchesManifest(endpoint application.ConnectivityEndpoint, m application.Manifest) bool {
	return endpoint.Application == m.Name && endpoint.Environment == m.Environment
}

func parseConnectivityEndpointInput(raw string) (connectivityEndpointInput, error) {
	raw = strings.TrimSpace(raw)
	left, servicePart, ok := strings.Cut(raw, "/")
	if !ok || strings.TrimSpace(left) == "" || strings.TrimSpace(servicePart) == "" || strings.Contains(servicePart, "/") {
		return connectivityEndpointInput{}, fmt.Errorf("connectivity endpoint %q must use application/service", raw)
	}
	app := strings.TrimSpace(left)
	environment := ""
	if value, env, found := strings.Cut(app, "@"); found {
		app = strings.TrimSpace(value)
		environment = strings.TrimSpace(env)
		if app == "" || environment == "" {
			return connectivityEndpointInput{}, fmt.Errorf("connectivity endpoint %q has invalid application@environment", raw)
		}
	}
	service := strings.TrimSpace(servicePart)
	port := 0
	if name, rawPort, found := strings.Cut(service, ":"); found {
		service = strings.TrimSpace(name)
		value, err := strconv.Atoi(strings.TrimSpace(rawPort))
		if err != nil || value < 1 || value > 65535 {
			return connectivityEndpointInput{}, fmt.Errorf("connectivity endpoint %q has invalid port", raw)
		}
		port = value
	}
	if service == "" {
		return connectivityEndpointInput{}, fmt.Errorf("connectivity endpoint %q has no service", raw)
	}
	return connectivityEndpointInput{Application: app, Environment: environment, Service: canonicalConnectivityService(service), Port: port}, nil
}

func canonicalConnectivityService(service string) string {
	service = strings.TrimSpace(service)
	switch strings.ToLower(service) {
	case "sql":
		return "postgres"
	case "cache", "redis":
		return "valkey"
	default:
		return service
	}
}

func resolveConnectivityEndpoint(input connectivityEndpointInput, containers []bhruntime.RuntimeContainer, namespace string) (application.ConnectivityEndpoint, []string, error) {
	type candidate struct {
		endpoint   application.ConnectivityEndpoint
		containers []string
	}
	byKey := map[string]*candidate{}
	for _, container := range containers {
		environment, ok := connectivityProjectEnvironment(container.Project, input.Application, namespace)
		if !ok || (input.Environment != "" && input.Environment != environment) {
			continue
		}
		if !connectivityServiceMatches(input.Service, container.Service) {
			continue
		}
		endpoint := application.ConnectivityEndpoint{Application: input.Application, Environment: environment, Service: container.Service}
		key := endpoint.Environment + "\x00" + endpoint.Service
		item := byKey[key]
		if item == nil {
			item = &candidate{endpoint: endpoint}
			byKey[key] = item
		}
		item.containers = append(item.containers, container.Name)
	}
	if len(byKey) == 0 {
		return application.ConnectivityEndpoint{}, nil, errors.New("no matching BaseHarbor-managed Compose service found")
	}
	if len(byKey) > 1 {
		var choices []string
		for _, item := range byKey {
			choices = append(choices, formatConnectivityEndpoint(item.endpoint))
		}
		sort.Strings(choices)
		return application.ConnectivityEndpoint{}, nil, fmt.Errorf("endpoint is ambiguous (%s); qualify the environment or exact service", strings.Join(choices, ", "))
	}
	for _, item := range byKey {
		sort.Strings(item.containers)
		return item.endpoint, item.containers, nil
	}
	panic("unreachable")
}

func resolveConnectivityTargetPort(ctx context.Context, compose bhruntime.RuntimeProvider, input connectivityEndpointInput, endpoint application.ConnectivityEndpoint, containers []string) (int, error) {
	if input.Port != 0 {
		return input.Port, nil
	}
	switch {
	case endpoint.Service == "postgres" || strings.HasPrefix(endpoint.Service, "postgres-"):
		return 5432, nil
	case endpoint.Service == "valkey" || strings.HasPrefix(endpoint.Service, "valkey-"):
		return 6379, nil
	}
	ports := map[int]struct{}{}
	for _, container := range containers {
		values, err := compose.ContainerExposedTCPPorts(ctx, container)
		if err != nil {
			return 0, err
		}
		for _, port := range values {
			ports[port] = struct{}{}
		}
	}
	if len(ports) != 1 {
		return 0, errors.New("target port is not unambiguous; use application/service:PORT")
	}
	for port := range ports {
		return port, nil
	}
	panic("unreachable")
}

func resolveConnectivityTargetNetwork(ctx context.Context, compose bhruntime.RuntimeProvider, endpoint application.ConnectivityEndpoint, containers []bhruntime.RuntimeContainer, namespace string) (string, error) {
	var matched []bhruntime.RuntimeContainer
	for _, container := range containers {
		environment, ok := connectivityProjectEnvironment(container.Project, endpoint.Application, namespace)
		if ok && environment == endpoint.Environment && container.Service == endpoint.Service {
			matched = append(matched, container)
		}
	}
	if len(matched) == 0 {
		return "", errors.New("target service is not running")
	}

	expectedBackend := application.ApplicationBackendNetworkName(application.Manifest{
		Name:        endpoint.Application,
		Environment: endpoint.Environment,
	})
	common := map[string]int{}
	projectOwned := map[string]struct{}{}
	for _, container := range matched {
		networks, err := compose.ContainerNetworks(ctx, container.Name)
		if err != nil {
			return "", err
		}
		for _, network := range networks {
			common[network]++
			if network == expectedBackend || network == container.Project+"_default" {
				if common[network] == len(matched) {
					return network, nil
				}
				continue
			}
			owner, err := compose.NetworkProjectOwner(ctx, network)
			if err == nil && owner == container.Project {
				projectOwned[network] = struct{}{}
			}
		}
	}

	var ownedCommon []string
	for network := range projectOwned {
		if common[network] == len(matched) {
			ownedCommon = append(ownedCommon, network)
		}
	}
	sort.Strings(ownedCommon)
	switch len(ownedCommon) {
	case 1:
		return ownedCommon[0], nil
	case 0:
		return "", errors.New("target service has no unambiguous application-owned network")
	default:
		return "", fmt.Errorf("target service has multiple application-owned networks (%s); fail closed", strings.Join(ownedCommon, ", "))
	}
}

func connectivityServiceMatches(requested, actual string) bool {
	if requested == actual {
		return true
	}
	if requested == "postgres" && strings.HasPrefix(actual, "postgres-") {
		return true
	}
	if requested == "valkey" && strings.HasPrefix(actual, "valkey-") {
		return true
	}
	return false
}

func connectivityProjectEnvironment(project, applicationName, namespace string) (string, bool) {
	canonicalPrefix := strings.TrimSuffix(
		bhruntime.ApplicationProjectName(namespace, applicationName, "dev"),
		"dev",
	)
	if strings.HasPrefix(project, canonicalPrefix) {
		environment := strings.TrimPrefix(project, canonicalPrefix)
		if environment != "" {
			return environment, true
		}
	}

	namespace = strings.TrimSpace(strings.ReplaceAll(namespace, ".", "-"))
	prefixes := []string{
		"baseharbor-workload-" + applicationName + "-",
		"baseharbor-" + applicationName + "-",
	}
	if namespace != "" {
		prefixes = []string{
			"baseharbor-workload-" + namespace + "-" + applicationName + "-",
			"baseharbor-" + namespace + "-" + applicationName + "-",
		}
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(project, prefix) {
			environment := strings.TrimPrefix(project, prefix)
			if environment != "" {
				return environment, true
			}
		}
	}
	return "", false
}

func findConnectivityRule(dataDir string, source, target connectivityEndpointInput) (application.ConnectivityRule, error) {
	rules, err := application.LoadConnectivityRulesAt(dataDir)
	if err != nil {
		return application.ConnectivityRule{}, err
	}
	var matches []application.ConnectivityRule
	for _, rule := range rules {
		if connectivityInputMatchesEndpoint(source, rule.Source) && connectivityInputMatchesEndpoint(target, rule.Target) {
			matches = append(matches, rule)
		}
	}
	if len(matches) == 0 {
		return application.ConnectivityRule{}, errors.New("connectivity rule not found")
	}
	if len(matches) > 1 {
		return application.ConnectivityRule{}, errors.New("connectivity rule is ambiguous; qualify application environment or target port")
	}
	return matches[0], nil
}

func connectivityInputMatchesEndpoint(input connectivityEndpointInput, endpoint application.ConnectivityEndpoint) bool {
	if input.Application != endpoint.Application {
		return false
	}
	if input.Environment != "" && input.Environment != endpoint.Environment {
		return false
	}
	if input.Port != 0 && input.Port != endpoint.Port {
		return false
	}
	return connectivityServiceMatches(input.Service, endpoint.Service)
}

func containersForResolvedEndpoint(endpoint application.ConnectivityEndpoint, containers []bhruntime.RuntimeContainer, namespace string) []string {
	var result []string
	for _, container := range containers {
		environment, ok := connectivityProjectEnvironment(container.Project, endpoint.Application, namespace)
		if !ok || environment != endpoint.Environment || container.Service != endpoint.Service {
			continue
		}
		result = append(result, container.Name)
	}
	sort.Strings(result)
	return result
}

func formatConnectivityEndpoint(endpoint application.ConnectivityEndpoint) string {
	service := endpoint.Service
	switch service {
	case "postgres":
		service = "sql"
	case "valkey":
		service = "cache"
	}
	value := endpoint.Application + "@" + endpoint.Environment + "/" + service
	if endpoint.Port != 0 && !((service == "sql" && endpoint.Port == 5432) || (service == "cache" && endpoint.Port == 6379)) {
		value += ":" + strconv.Itoa(endpoint.Port)
	}
	return value
}

func formatConnectivityInput(input connectivityEndpointInput) string {
	name := input.Application
	if input.Environment != "" {
		name += "@" + input.Environment
	}
	service := input.Service
	if input.Port != 0 {
		service += fmt.Sprintf(":%d", input.Port)
	}
	return name + "/" + service
}
func authorizeConnectivityRule(ctx context.Context, operationID, target string, rule application.ConnectivityRule) error {
	for _, endpoint := range []application.ConnectivityEndpoint{rule.Source, rule.Target} {
		if err := authorizeMCPOperation(ctx, operationID, target, endpoint.Environment, endpoint.Application, ""); err != nil {
			return err
		}
	}
	return nil
}
func connectApplications(ctx context.Context, sourceInput, targetInput connectivityEndpointInput, out io.Writer) (application.ConnectivityRule, error) {
	if err := authorizeCurrentMCPContext(ctx, "connectivity.connect", "", sourceInput.Environment, ""); err != nil {
		return application.ConnectivityRule{}, err
	}
	if err := authorizeCurrentMCPContext(ctx, "connectivity.connect", "", targetInput.Environment, ""); err != nil {
		return application.ConnectivityRule{}, err
	}
	selectedTarget, err := effectiveTarget(ctx)
	if err != nil {
		return application.ConnectivityRule{}, err
	}
	compose, err := detectRuntimeForTarget(ctx, selectedTarget)
	if err != nil {
		return application.ConnectivityRule{}, err
	}
	dataDir, err := targetDataRoot(selectedTarget)
	if err != nil {
		return application.ConnectivityRule{}, err
	}
	containers, err := compose.ListRuntimeContainers(ctx)
	if err != nil {
		return application.ConnectivityRule{}, err
	}
	source, sourceContainers, err := resolveConnectivityEndpoint(sourceInput, containers, selectedTarget.Name)
	if err != nil {
		return application.ConnectivityRule{}, fmt.Errorf("resolve source %q: %w", formatConnectivityInput(sourceInput), err)
	}
	target, targetContainers, err := resolveConnectivityEndpoint(targetInput, containers, selectedTarget.Name)
	if err != nil {
		return application.ConnectivityRule{}, fmt.Errorf("resolve target %q: %w", formatConnectivityInput(targetInput), err)
	}
	target.Port, err = resolveConnectivityTargetPort(ctx, compose, targetInput, target, targetContainers)
	if err != nil {
		return application.ConnectivityRule{}, fmt.Errorf("resolve target %q: %w", formatConnectivityInput(targetInput), err)
	}
	targetNetwork, err := resolveConnectivityTargetNetwork(ctx, compose, target, containers, selectedTarget.Name)
	if err != nil {
		return application.ConnectivityRule{}, fmt.Errorf("resolve target network for %q: %w", formatConnectivityInput(targetInput), err)
	}
	rule := application.ConnectivityRule{Source: source, Target: target}
	if err := rule.Validate(); err != nil {
		return application.ConnectivityRule{}, err
	}
	if err := authorizeConnectivityRule(ctx, "connectivity.connect", selectedTarget.Name, rule); err != nil {
		return application.ConnectivityRule{}, err
	}
	if _, err := application.LoadConnectivityRulesAt(dataDir); err != nil {
		return application.ConnectivityRule{}, fmt.Errorf("validate existing connectivity policy before mutation: %w", err)
	}

	fmt.Fprintln(out, "Connectivity plan")
	fmt.Fprintf(out, "  source: %s\n", formatConnectivityEndpoint(rule.Source))
	fmt.Fprintf(out, "  target: %s\n", formatConnectivityEndpoint(rule.Target))
	fmt.Fprintf(out, "  policy: directional, deny-by-default exception on TCP/%d\n", rule.Target.Port)

	if err := convergeConnectivityRuleAt(ctx, compose, dataDir, selectedTarget.Name, rule, sourceContainers, targetNetwork); err != nil {
		_ = suspendConnectivityRuleAt(context.Background(), compose, dataDir, selectedTarget.Name, rule, containers)
		_ = connectivityrelay.RemoveFilesAt(dataDir, application.ConnectivityRuleID(rule))
		return application.ConnectivityRule{}, err
	}
	if err := application.AddConnectivityRuleAt(dataDir, rule); err != nil {
		_ = suspendConnectivityRuleAt(context.Background(), compose, dataDir, selectedTarget.Name, rule, containers)
		_ = connectivityrelay.RemoveFilesAt(dataDir, application.ConnectivityRuleID(rule))
		return application.ConnectivityRule{}, fmt.Errorf("persist connectivity policy after verified convergence: %w", err)
	}
	fmt.Fprintf(out, "[OK] connectivity       %s -> %s\n", formatConnectivityEndpoint(rule.Source), formatConnectivityEndpoint(rule.Target))
	fmt.Fprintf(out, "     target alias:      %s\n", application.ConnectivityTargetAlias(rule))
	return rule, nil
}

func disconnectApplications(ctx context.Context, source, target connectivityEndpointInput) (application.ConnectivityRule, error) {
	if err := authorizeCurrentMCPContext(ctx, "connectivity.disconnect", "", source.Environment, ""); err != nil {
		return application.ConnectivityRule{}, err
	}
	selectedTarget, err := effectiveTarget(ctx)
	if err != nil {
		return application.ConnectivityRule{}, err
	}
	dataDir, err := targetDataRoot(selectedTarget)
	if err != nil {
		return application.ConnectivityRule{}, err
	}
	rule, err := findConnectivityRule(dataDir, source, target)
	if err != nil {
		return application.ConnectivityRule{}, err
	}
	if err := authorizeConnectivityRule(ctx, "connectivity.disconnect", selectedTarget.Name, rule); err != nil {
		return application.ConnectivityRule{}, err
	}
	compose, err := detectRuntimeForTarget(ctx, selectedTarget)
	if err != nil {
		return application.ConnectivityRule{}, err
	}
	containers, err := compose.ListRuntimeContainers(ctx)
	if err != nil {
		return application.ConnectivityRule{}, err
	}
	if err := suspendConnectivityRuleAt(ctx, compose, dataDir, selectedTarget.Name, rule, containers); err != nil {
		return application.ConnectivityRule{}, err
	}
	if err := application.RemoveConnectivityRuleAt(dataDir, rule); err != nil {
		return application.ConnectivityRule{}, err
	}
	if err := connectivityrelay.RemoveFilesAt(dataDir, application.ConnectivityRuleID(rule)); err != nil {
		return application.ConnectivityRule{}, err
	}
	return rule, nil
}

func listConnectivityRules(ctx context.Context) ([]application.ConnectivityRule, error) {
	if err := authorizeCurrentMCPContext(ctx, "connectivity.list", "", "", ""); err != nil {
		return nil, err
	}
	target, err := effectiveTarget(ctx)
	if err != nil {
		return nil, err
	}
	dataDir, err := targetDataRoot(target)
	if err != nil {
		return nil, err
	}
	rules, err := application.LoadConnectivityRulesAt(dataDir)
	if err != nil {
		return nil, err
	}
	return rules, nil
}
