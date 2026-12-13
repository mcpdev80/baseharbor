package podman

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

func emptyQuadletProject(project string) QuadletProject {
	return QuadletProject{
		Project:            project,
		Files:              map[string]string{},
		ServiceUnits:       map[string]string{},
		Containers:         map[string]string{},
		CompletedServices:  map[string]bool{},
		AmbientEnvironment: map[string][]string{},
	}
}

func quadletLoadComposeModel(composePaths []string, envFile string, environment map[string]string) (quadletComposeProject, string, error) {
	env, ambientKeys, err := quadletComposeEnvironment(envFile)
	if err != nil {
		return quadletComposeProject{}, "", err
	}
	for key, value := range environment {
		if strings.TrimSpace(key) == "" || strings.ContainsRune(key, '=') || strings.ContainsRune(value, 0) {
			return quadletComposeProject{}, "", errors.New("invalid Compose process environment")
		}
		env[key] = value
		// Managed environment override removes ambient provenance for this key.
		delete(ambientKeys, key)
	}

	var document yaml.Node
	var provenance map[string]map[string]quadletEnvProvenance
	for index, composePath := range composePaths {
		data, err := os.ReadFile(composePath)
		if err != nil {
			return quadletComposeProject{}, "", err
		}
		var current yaml.Node
		if err := yaml.Unmarshal(data, &current); err != nil {
			return quadletComposeProject{}, "", fmt.Errorf("decode Compose YAML %s: %w", composePath, err)
		}
		// Capture provenance BEFORE expansion substitutes the scalar text (card 0428-434).
		if index == 0 {
			provenance = quadletCaptureEnvironmentProvenance(&current, ambientKeys)
		}
		expandQuadletComposeNode(&current, env)
		if index == 0 {
			document = current
			continue
		}
		if err := mergeQuadletComposeDocuments(&document, &current); err != nil {
			return quadletComposeProject{}, "", fmt.Errorf("merge Compose YAML %s: %w", composePath, err)
		}
	}

	var model quadletComposeProject
	if err := document.Decode(&model); err != nil {
		return quadletComposeProject{}, "", fmt.Errorf("decode rendered Compose model: %w", err)
	}
	model.EnvironmentProvenance = provenance
	return model, composePaths[0], nil
}

func quadletSelectComposeServices(model quadletComposeProject, selectedServices []string) (map[string]struct{}, error) {
	selected := map[string]struct{}{}
	for _, service := range selectedServices {
		service = strings.TrimSpace(service)
		if service != "" {
			selected[service] = struct{}{}
		}
	}
	for service := range selected {
		if _, ok := model.Services[service]; !ok {
			return nil, fmt.Errorf("Compose service %q not found", service)
		}
	}
	return selected, nil
}

func quadletEnsureDefaultNetwork(model *quadletComposeProject, selected map[string]struct{}) {
	for name, service := range model.Services {
		if !quadletComposeServiceEnabled(name, service, selected) {
			continue
		}
		if len(service.Networks.Names) != 0 {
			continue
		}
		if model.Networks == nil {
			model.Networks = map[string]quadletComposeResource{}
		}
		if _, ok := model.Networks["default"]; !ok {
			model.Networks["default"] = quadletComposeResource{}
		}
		return
	}
}

func quadletRenderProjectResources(result *QuadletProject, model quadletComposeProject, project string) {
	for name, volume := range model.Volumes {
		if volume.External {
			continue
		}
		actual := strings.TrimSpace(volume.Name)
		if actual == "" {
			actual = project + "_" + name
		}
		unit := quadletResourceUnitBase(project, name, actual)
		var b strings.Builder
		b.WriteString("[Volume]\nVolumeName=" + actual + "\nLabel=com.docker.compose.project=" + project + "\nLabel=io.podman.compose.project=" + project + "\n")
		quadletRenderPodmanProcessEnvironment(&b)
		result.Files[unit+".volume"] = b.String()
	}

	for name, network := range model.Networks {
		if network.External {
			continue
		}
		actual := strings.TrimSpace(network.Name)
		if actual == "" {
			actual = project + "_" + name
		}
		unit := quadletResourceUnitBase(project, name, actual)
		var b strings.Builder
		b.WriteString("[Network]\nNetworkName=" + actual + "\n")
		b.WriteString("Label=com.docker.compose.project=" + project + "\n")
		b.WriteString("Label=io.podman.compose.project=" + project + "\n")
		if network.Internal {
			b.WriteString("Internal=true\n")
		}
		quadletRenderPodmanProcessEnvironment(&b)
		result.Files[unit+".network"] = b.String()
	}
}

func quadletEnabledServiceNames(model quadletComposeProject, selected map[string]struct{}) []string {
	names := make([]string, 0, len(model.Services))
	for name, service := range model.Services {
		if quadletComposeServiceEnabled(name, service, selected) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func quadletRenderProjectService(result *QuadletProject, composePath, project string, model quadletComposeProject, serviceName string, selected map[string]struct{}) error {
	service := model.Services[serviceName]
	for _, dependency := range service.DependsOn.Names {
		if service.DependsOn.Conditions[dependency] != "service_completed_successfully" {
			continue
		}
		if len(selected) > 0 {
			if _, ok := selected[dependency]; !ok {
				continue
			}
		}
		result.CompletedServices[dependency] = true
	}
	unitBase := project + "-" + sanitizeQuadletName(serviceName)
	containerName := strings.TrimSpace(service.ContainerName)
	if containerName == "" {
		containerName = unitBase
	}

	image, err := quadletRenderServiceImage(result, composePath, project, serviceName, unitBase, service)
	if err != nil {
		return err
	}
	serviceProvenance := model.EnvironmentProvenance[serviceName]
	envName, err := quadletRenderServiceEnvironment(result, unitBase, service, serviceProvenance)
	if err != nil {
		return err
	}

	var unit strings.Builder
	ambientEnvironment := result.AmbientEnvironment[unitBase]
	quadletRenderServiceUnitHeader(&unit, project, serviceName, image, containerName, envName, ambientEnvironment, model, service, selected)
	quadletRenderServiceSecurity(&unit, service)
	if err := quadletRenderServiceNetworks(&unit, project, serviceName, model, service); err != nil {
		return err
	}
	if err := quadletRenderServiceVolumes(&unit, composePath, project, serviceName, model, service); err != nil {
		return err
	}
	if err := quadletRenderServiceSecrets(&unit, composePath, serviceName, model, service); err != nil {
		return err
	}
	if err := quadletRenderServiceProcess(&unit, serviceName, service); err != nil {
		return err
	}
	if err := quadletRenderServiceHealth(&unit, serviceName, service); err != nil {
		return err
	}
	quadletRenderServiceLogging(&unit, service)
	if err := quadletRenderServiceRestart(&unit, project, service, selected); err != nil {
		return err
	}

	result.Files[unitBase+".container"] = unit.String()
	result.ServiceUnits[serviceName] = unitBase + ".service"
	result.Containers[serviceName] = containerName
	return nil
}

func quadletRenderServiceImage(result *QuadletProject, composePath, project, serviceName, unitBase string, service quadletComposeService) (string, error) {
	image := strings.TrimSpace(service.Image)
	if strings.TrimSpace(service.Build.Context) == "" {
		if image == "" {
			return "", fmt.Errorf("Compose service %q has neither image nor build", serviceName)
		}
		if quadletLocalBaseHarborImage(image) {
			image = "localhost/" + image
		}
		return image, nil
	}

	contextDir := service.Build.Context
	if !filepath.IsAbs(contextDir) {
		contextDir = filepath.Join(filepath.Dir(composePath), contextDir)
	}
	contextDir, err := filepath.Abs(contextDir)
	if err != nil {
		return "", err
	}
	dockerfile := strings.TrimSpace(service.Build.Dockerfile)
	if dockerfile == "" {
		dockerfile = "Dockerfile"
	}
	var build strings.Builder
	fmt.Fprintf(&build,
		"[Unit]\nDescription=BaseHarbor Quadlet build for %s/%s\n\n[Build]\nImageTag=localhost/%s:quadlet\nSetWorkingDirectory=%s\nFile=%s\n",
		project, serviceName, unitBase, systemdEscapeValue(contextDir), systemdEscapeValue(dockerfile),
	)
	build.WriteString("\n[Service]\nTimeoutStartSec=900\n")
	quadletRenderPodmanProcessEnvironmentEntries(&build)
	result.Files[unitBase+".build"] = build.String()
	return unitBase + ".build", nil
}

func quadletLocalBaseHarborImage(image string) bool {
	image = strings.TrimSpace(image)
	if image == "" || strings.Contains(image, "/") {
		return false
	}
	name := image
	if at := strings.IndexByte(name, '@'); at >= 0 {
		name = name[:at]
	}
	if colon := strings.LastIndexByte(name, ':'); colon >= 0 {
		name = name[:colon]
	}
	return strings.HasPrefix(name, "baseharbor-")
}

func quadletRenderServiceEnvironment(result *QuadletProject, unitBase string, service quadletComposeService, provenance map[string]quadletEnvProvenance) (string, error) {
	if len(service.Environment) == 0 {
		return "", nil
	}
	envName := unitBase + ".env"
	// Card 0428-434: use provenance captured during Compose YAML expansion to
	// determine which environment entries were resolved from ambient operator
	// environment variables. Exact ambient references (${NAME} where NAME is
	// ambient) are represented as valueless Environment=NAME in the unit header,
	// keeping their values out of the on-disk .env file. Composite ambient-derived
	// values (surrounding text or fallback with ambient reference) fail closed.
	// Literals, env-file overrides, and managed environment values retain the
	// established plaintext projection.
	keys := make([]string, 0, len(service.Environment))
	for key := range service.Environment {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var envOut strings.Builder
	ambientEnvironment := []string{}
	for _, key := range keys {
		value := service.Environment[key]
		prov := provenance[key]
		if prov.kind == quadletEnvProvenanceKindExactAmbient {
			// Exact ambient reference: represent as valueless Environment=NAME.
			// The referenced NAME is the ambient variable name from the original
			// ${NAME} token, stored in the provenance during YAML expansion.
			ambientEnvironment = append(ambientEnvironment, key+"="+prov.ambientVar)
			continue
		}
		if prov.kind == quadletEnvProvenanceKindCompositeAmbient {
			// Composite ambient-derived value: cannot be represented unambiguously.
			return "", fmt.Errorf("Compose service environment %s resolved from an ambient environment variable in a composite expression that cannot be represented unambiguously; use an exact ${NAME} reference or set an explicit value", key)
		}
		// Literal, env-file override, or managed environment: retain plaintext projection.
		if strings.ContainsAny(value, "\r\n") {
			return "", fmt.Errorf("Compose service environment %s contains a multiline value unsupported by Podman env files; encode structured values on one line", key)
		}
		fmt.Fprintf(&envOut, "%s=%s\n", key, value)
	}
	if envOut.Len() == 0 {
		envName = ""
	} else {
		result.Files[envName] = envOut.String()
	}
	if len(ambientEnvironment) > 0 {
		if result.AmbientEnvironment == nil {
			result.AmbientEnvironment = map[string][]string{}
		}
		result.AmbientEnvironment[unitBase] = ambientEnvironment
	}
	return envName, nil
}

// ambientCollisionMarker is the sentinel value stored for an ambient value
// shared by two or more distinct environment variables. The Compose model
// expansion cannot attribute such text to one unambiguous ambient name, so the
// disk writer must fail closed instead of emitting it (card 0428-434).
const ambientCollisionMarker = "\x00ambient-collision"

// ambientResolvedEnvironment snapshots the process environment by value
// (values shared by several variables map to ambientCollisionMarker, empty
// values never map). The disk writer uses it to identify text the Compose
// model expansion resolved FROM an ambient operator variable (card 0428-316,
// hunt H-V43 FUND-A).
func ambientResolvedEnvironment() map[string]string {
	byValue := map[string]string{}
	for _, item := range os.Environ() {
		key, value, ok := strings.Cut(item, "=")
		if !ok || value == "" {
			continue
		}
		if previous, clash := byValue[value]; !clash {
			byValue[value] = key
		} else if previous != key {
			byValue[value] = ambientCollisionMarker
		}
	}
	return byValue
}

func quadletRenderServiceUnitHeader(unit *strings.Builder, project, serviceName, image, containerName, envName string, ambientEnvironment []string, model quadletComposeProject, service quadletComposeService, selected map[string]struct{}) {
	unit.WriteString("[Unit]\n")
	fmt.Fprintf(unit, "Description=BaseHarbor Quadlet service %s/%s\n", project, serviceName)
	deps := append([]string(nil), service.DependsOn.Names...)
	sort.Strings(deps)
	for _, dep := range deps {
		if len(selected) > 0 {
			if _, ok := selected[dep]; !ok {
				continue
			}
		}
		depUnit := project + "-" + sanitizeQuadletName(dep) + ".service"
		// Compose depends_on controls startup ordering/readiness. It must not
		// introduce systemd stop propagation between otherwise independent
		// services, especially HA members and their stable proxy.
		fmt.Fprintf(unit, "Wants=%s\nAfter=%s\n", depUnit, depUnit)
	}

	serviceNetworks := append([]string(nil), service.Networks.Names...)
	if len(serviceNetworks) == 0 {
		serviceNetworks = []string{"default"}
	}
	sort.Strings(serviceNetworks)
	for _, networkName := range serviceNetworks {
		network, declared := model.Networks[networkName]
		if !declared || network.External {
			continue
		}
		actual := strings.TrimSpace(network.Name)
		if actual == "" {
			actual = project + "_" + networkName
		}
		networkUnit := quadletResourceUnitBase(project, networkName, actual) + "-network.service"
		fmt.Fprintf(unit, "Requires=%s\nAfter=%s\n", networkUnit, networkUnit)
	}

	unit.WriteString("\n[Container]\n")
	fmt.Fprintf(unit, "Image=%s\nContainerName=%s\n", image, containerName)
	if hostname := strings.TrimSpace(service.Hostname); hostname != "" {
		fmt.Fprintf(unit, "HostName=%s\n", hostname)
	}
	if strings.HasPrefix(image, "localhost/baseharbor-") {
		unit.WriteString("Pull=never\n")
	}
	fmt.Fprintf(unit, "Label=com.docker.compose.project=%s\n", project)
	fmt.Fprintf(unit, "Label=com.docker.compose.service=%s\n", serviceName)
	fmt.Fprintf(unit, "Label=io.podman.compose.project=%s\n", project)
	fmt.Fprintf(unit, "Label=io.podman.compose.service=%s\n", serviceName)
	if envName != "" {
		fmt.Fprintf(unit, "EnvironmentFile=./%s\n", envName)
	}
	for _, entry := range ambientEnvironment {
		_, ambientName, _ := strings.Cut(entry, "=")
		// Valueless Environment= is documented podman behaviour: podman
		// reads the value from the host (systemd unit) environment at
		// container start, so the ambient secret never touches disk
		// (card 0428-316, hunt H-V43 FUND-A). The reference names the
		// ambient VARIABLE whose value the model resolved, not the service
		// environment key, because podman fills the variable from the unit
		// process environment (card 0428-434).
		fmt.Fprintf(unit, "Environment=%q\n", systemdEscapeValue(ambientName))
	}
}

func quadletRenderServiceSecurity(unit *strings.Builder, service quadletComposeService) {
	if mode := strings.TrimSpace(service.UserNSMode); mode != "" {
		fmt.Fprintf(unit, "UserNS=%s\n", mode)
	}
	if gidMap := strings.TrimSpace(service.PodmanGIDMap); gidMap != "" {
		fmt.Fprintf(unit, "GIDMap=%s\n", gidMap)
	}
	if user := strings.TrimSpace(service.User); user != "" {
		userPart, groupPart, found := strings.Cut(user, ":")
		fmt.Fprintf(unit, "User=%s\n", userPart)
		if found && strings.TrimSpace(groupPart) != "" {
			fmt.Fprintf(unit, "Group=%s\n", groupPart)
		}
	}
	for _, group := range service.GroupAdd {
		if strings.TrimSpace(group) != "" {
			fmt.Fprintf(unit, "GroupAdd=%s\n", strings.TrimSpace(group))
		}
	}
	if service.ReadOnly {
		unit.WriteString("ReadOnly=true\n")
	}
	for _, capability := range service.CapDrop {
		if strings.TrimSpace(capability) != "" {
			fmt.Fprintf(unit, "DropCapability=%s\n", strings.ToLower(strings.TrimSpace(capability)))
		}
	}
	for _, capability := range service.CapAdd {
		if strings.TrimSpace(capability) != "" {
			fmt.Fprintf(unit, "AddCapability=%s\n", strings.TrimSpace(capability))
		}
	}
	for _, option := range service.DNSOptions {
		if strings.TrimSpace(option) != "" {
			fmt.Fprintf(unit, "DNSOption=%s\n", strings.TrimSpace(option))
		}
	}
	for _, domain := range service.DNSSearch {
		if strings.TrimSpace(domain) != "" {
			fmt.Fprintf(unit, "DNSSearch=%s\n", strings.TrimSpace(domain))
		}
	}
	for _, option := range service.SecurityOpt {
		if strings.EqualFold(strings.TrimSpace(option), "no-new-privileges:true") || strings.EqualFold(strings.TrimSpace(option), "no-new-privileges") {
			unit.WriteString("NoNewPrivileges=true\n")
		}
	}
	for _, tmpfs := range service.Tmpfs {
		if strings.TrimSpace(tmpfs) != "" {
			fmt.Fprintf(unit, "Tmpfs=%s\n", strings.TrimSpace(tmpfs))
		}
	}
	for _, port := range service.Ports {
		if strings.TrimSpace(port) != "" {
			fmt.Fprintf(unit, "PublishPort=%s\n", strings.TrimSpace(port))
		}
	}
}

func quadletResourceUnitBase(project, logicalName, actualName string) string {
	if consolidatedProject(project) {
		if actual := sanitizeQuadletName(actualName); actual != "" {
			return project + "-resource-" + actual
		}
	}
	return project + "-" + sanitizeQuadletName(logicalName)
}

func quadletRenderServiceNetworks(unit *strings.Builder, project, serviceName string, model quadletComposeProject, service quadletComposeService) error {
	serviceNetworks := append([]string(nil), service.Networks.Names...)
	if len(serviceNetworks) == 0 {
		serviceNetworks = []string{"default"}
	}
	sort.Strings(serviceNetworks)
	for _, networkName := range serviceNetworks {
		network, declared := model.Networks[networkName]
		if !declared {
			return fmt.Errorf("Compose service %q references undeclared network %q", serviceName, networkName)
		}
		actual := strings.TrimSpace(network.Name)
		if actual == "" {
			if network.External {
				actual = networkName
			} else {
				actual = project + "_" + networkName
			}
		}

		aliases := []string{serviceName}
		seen := map[string]struct{}{serviceName: {}}
		for _, alias := range service.Networks.Aliases[networkName] {
			alias = strings.TrimSpace(alias)
			if alias == "" {
				continue
			}
			if _, ok := seen[alias]; ok {
				continue
			}
			seen[alias] = struct{}{}
			aliases = append(aliases, alias)
		}

		spec := actual
		if !network.External {
			// Keep managed Quadlet network references ending in .network so the
			// generator can resolve the matching network unit and its dependency.
			spec = quadletResourceUnitBase(project, networkName, actual) + ".network"
		}
		for index, alias := range aliases {
			if index == 0 {
				spec += ":alias=" + alias
			} else {
				spec += ",alias=" + alias
			}
		}
		fmt.Fprintf(unit, "Network=%s\n", spec)
	}
	return nil
}

func quadletRenderServiceVolumes(unit *strings.Builder, composePath, project, serviceName string, model quadletComposeProject, service quadletComposeService) error {
	for _, mount := range service.Volumes {
		quadletMount, err := renderQuadletVolumeMount(composePath, project, model.Volumes, mount)
		if err != nil {
			return fmt.Errorf("Compose service %q volume %q: %w", serviceName, mount, err)
		}
		fmt.Fprintf(unit, "Volume=%s\n", quadletMount)
	}
	return nil
}

func quadletRenderServiceSecrets(unit *strings.Builder, composePath, serviceName string, model quadletComposeProject, service quadletComposeService) error {
	for _, secretRef := range service.Secrets {
		secretName := strings.TrimSpace(secretRef.Source)
		secretTarget := strings.TrimSpace(secretRef.Target)
		if secretName == "" {
			return fmt.Errorf("Compose service %q references an empty secret source", serviceName)
		}
		if secretTarget == "" {
			secretTarget = secretName
		}
		secret, ok := model.Secrets[secretName]
		if !ok {
			return fmt.Errorf("Compose service %q references undeclared secret %q", serviceName, secretName)
		}
		if secret.External {
			return fmt.Errorf("Compose service %q uses external secret %q which is unsupported by the Quadlet runtime", serviceName, secretName)
		}
		source := strings.TrimSpace(secret.File)
		if source == "" {
			return fmt.Errorf("Compose secret %q has no file source", secretName)
		}
		if !filepath.IsAbs(source) {
			source = filepath.Join(filepath.Dir(composePath), source)
		}
		source, err := filepath.Abs(source)
		if err != nil {
			return err
		}
		fmt.Fprintf(unit, "Volume=%s:/run/secrets/%s:ro\n", source, secretTarget)
	}
	return nil
}

func quadletRenderServiceProcess(unit *strings.Builder, serviceName string, service quadletComposeService) error {
	if len(service.Entrypoint) > 0 {
		entrypoint, err := json.Marshal([]string(service.Entrypoint))
		if err != nil {
			return fmt.Errorf("encode Compose service %q entrypoint: %w", serviceName, err)
		}
		fmt.Fprintf(unit, "Entrypoint=%s\n", entrypoint)
	}
	if len(service.Command) > 0 {
		fmt.Fprintf(unit, "Exec=%s\n", quadletSystemdJoin(service.Command))
	}
	return nil
}

func quadletRenderServiceHealth(unit *strings.Builder, serviceName string, service quadletComposeService) error {
	if service.Healthcheck.Disable {
		unit.WriteString("HealthCmd=none\n")
		return nil
	}
	if len(service.Healthcheck.Test) == 0 {
		return nil
	}
	// Most Compose health checks participate in dependency ordering. The
	// application runtime broker is the exception: BaseHarbor performs its
	// composite OpenBao/executor readiness explicitly after the container starts.
	if serviceName != "broker" {
		unit.WriteString("Notify=healthy\n")
	}
	health, err := renderQuadletHealthCommand(service.Healthcheck.Test)
	if err != nil {
		return fmt.Errorf("Compose service %q healthcheck: %w", serviceName, err)
	}
	fmt.Fprintf(unit, "HealthCmd=%s\n", health)
	if strings.TrimSpace(service.Healthcheck.Interval) != "" {
		fmt.Fprintf(unit, "HealthInterval=%s\n", service.Healthcheck.Interval)
	}
	if strings.TrimSpace(service.Healthcheck.Timeout) != "" {
		fmt.Fprintf(unit, "HealthTimeout=%s\n", service.Healthcheck.Timeout)
	}
	if service.Healthcheck.Retries > 0 {
		fmt.Fprintf(unit, "HealthRetries=%d\n", service.Healthcheck.Retries)
	}
	if strings.TrimSpace(service.Healthcheck.StartPeriod) != "" {
		fmt.Fprintf(unit, "HealthStartPeriod=%s\n", service.Healthcheck.StartPeriod)
	}
	return nil
}

func quadletRenderServiceLogging(unit *strings.Builder, service quadletComposeService) {
	driver := strings.TrimSpace(service.Logging.Driver)
	if driver == "" {
		return
	}
	fmt.Fprintf(unit, "LogDriver=%s\n", driver)
	keys := make([]string, 0, len(service.Logging.Options))
	for key := range service.Logging.Options {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Fprintf(unit, "LogOpt=%s=%s\n", key, service.Logging.Options[key])
	}
}

func quadletRenderPodmanProcessEnvironment(unit *strings.Builder) {
	var entries strings.Builder
	quadletRenderPodmanProcessEnvironmentEntries(&entries)
	if entries.Len() == 0 {
		return
	}
	unit.WriteString("\n[Service]\n")
	unit.WriteString(entries.String())
}

func quadletRenderPodmanProcessEnvironmentEntries(unit *strings.Builder) {
	for _, key := range []string{
		"CONTAINERS_STORAGE_CONF",
		"CONTAINERS_REGISTRIES_CONF",
		"STORAGE_DRIVER",
		"STORAGE_OPTS",
	} {
		value := strings.TrimSpace(os.Getenv(key))
		if value == "" {
			continue
		}
		fmt.Fprintf(unit, "Environment=%q\n", systemdEscapeValue(key+"="+value))
	}
}

func quadletRenderServiceRestart(unit *strings.Builder, project string, service quadletComposeService, selected map[string]struct{}) error {
	unit.WriteString("\n[Service]\nTimeoutStartSec=900\n")
	quadletRenderPodmanProcessEnvironmentEntries(unit)
	deps := append([]string(nil), service.DependsOn.Names...)
	sort.Strings(deps)
	for _, dep := range deps {
		if len(selected) > 0 {
			if _, ok := selected[dep]; !ok {
				continue
			}
		}
		if service.DependsOn.Conditions[dep] != "service_completed_successfully" {
			continue
		}
		depUnit := project + "-" + sanitizeQuadletName(dep) + ".service"
		script := quadletCompletedDependencyScript(depUnit)
		fmt.Fprintf(unit, "ExecStartPre=/bin/sh -ec %s\n", strconv.Quote(quadletSystemdValue(script)))
	}
	switch strings.ToLower(strings.TrimSpace(service.Restart)) {
	case "always", "unless-stopped":
		unit.WriteString("Restart=always\n")
	case "on-failure":
		unit.WriteString("Restart=on-failure\n")
	case "", "no":
		unit.WriteString("Restart=no\n")
	default:
		return fmt.Errorf("Compose restart policy %q is unsupported", service.Restart)
	}
	return nil
}

func quadletCompletedDependencyScript(unit string) string {
	const complete = `BEGIN { FS="=" } { p[$1]=$2 } END { exit !((p["SubState"]=="exited" || p["SubState"]=="dead") && (p["ActiveState"]=="active" || p["ActiveState"]=="inactive") && p["Result"]=="success" && p["ExecMainCode"]=="1" && p["ExecMainStatus"]=="0" && p["ExecMainExitTimestampMonotonic"] ~ /^[1-9][0-9]*$/) }`
	return fmt.Sprintf(`for i in $(seq 1 240); do if systemctl --user is-failed --quiet %s; then exit 1; fi; state=$(systemctl --user show %s --property=ActiveState,SubState,Result,ExecMainCode,ExecMainStatus,ExecMainExitTimestampMonotonic --no-pager) || exit 1; if printf '%%s\n' "$state" | awk '%s'; then exit 0; fi; sleep 0.5; done; exit 1`, unit, unit, complete)
}

// classifyEnvProvenance determines the interpolation source of one Compose
// environment scalar (card 0428-434). A whole-value ${NAME} whose NAME is
// ambient is representable as a valueless unit reference; an ambient reference
// inside surrounding text or fallback syntax is not, and literals and
// non-ambient references are plain values.
func classifyEnvProvenance(value string, ambientKeys map[string]struct{}) quadletEnvProvenance {
	if strings.Contains(value, "$$") {
		// Escaped dollars stay literal unless a real reference remains.
		if strings.Contains(value, "${") {
			return quadletEnvProvenance{kind: quadletEnvProvenanceKindCompositeAmbient}
		}
		return quadletEnvProvenance{kind: quadletEnvProvenanceKindLiteral}
	}
	if strings.HasPrefix(value, "${") && strings.HasSuffix(value, "}") {
		return classifyEnvReference(value[2:len(value)-1], ambientKeys)
	}
	for _, token := range quadletEnvReferenceTokens(value) {
		if _, isAmbient := ambientKeys[token]; isAmbient {
			return quadletEnvProvenance{kind: quadletEnvProvenanceKindCompositeAmbient}
		}
	}
	return quadletEnvProvenance{kind: quadletEnvProvenanceKindLiteral}
}

// classifyEnvReference classifies one ${...} token: an exact ambient name is
// representable, a fallback or a non-ambient name is not ambient-derived.
func classifyEnvReference(inner string, ambientKeys map[string]struct{}) quadletEnvProvenance {
	if name, _, hasFallback := strings.Cut(inner, ":-"); hasFallback {
		if _, isAmbient := ambientKeys[name]; isAmbient {
			return quadletEnvProvenance{kind: quadletEnvProvenanceKindCompositeAmbient}
		}
		return quadletEnvProvenance{kind: quadletEnvProvenanceKindLiteral}
	}
	if _, isAmbient := ambientKeys[inner]; isAmbient {
		return quadletEnvProvenance{kind: quadletEnvProvenanceKindExactAmbient, ambientVar: inner}
	}
	return quadletEnvProvenance{kind: quadletEnvProvenanceKindLiteral}
}

// quadletEnvReferenceTokens lists every ${...} token content in a value.
func quadletEnvReferenceTokens(value string) []string {
	var tokens []string
	for i := 0; i+1 < len(value); i++ {
		if value[i] != '$' || value[i+1] != '{' {
			continue
		}
		if end := strings.Index(value[i+2:], "}"); end >= 0 {
			tokens = append(tokens, value[i+2:i+2+end])
		}
	}
	return tokens
}
