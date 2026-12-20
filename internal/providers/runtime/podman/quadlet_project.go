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

type QuadletProject struct {
	Project           string
	Files             map[string]string
	ServiceUnits      map[string]string
	Containers        map[string]string
	CompletedServices map[string]bool
	// AmbientEnvironment records, per unit base, the environment entries the
	// Compose model resolved from the ambient operator environment (card
	// 0428-316, hunt H-V43 FUND-A). They stay OUT of the on-disk {service}.env
	// file and are projected as valueless [Container] Environment=KEY lines
	// on the generated unit; podman fills KEY from the unit process
	// environment at container start.
	AmbientEnvironment map[string][]string
}

type quadletComposeProject struct {
	Services map[string]quadletComposeService  `yaml:"services"`
	Volumes  map[string]quadletComposeResource `yaml:"volumes"`
	Networks map[string]quadletComposeResource `yaml:"networks"`
	Secrets  map[string]quadletComposeSecret   `yaml:"secrets"`
	// EnvironmentProvenance records per service name and environment key the
	// interpolation source of the Compose scalar that produced the FINAL
	// (merged, expanded) value. Each Compose file/overlay contributes its own
	// provenance before expansion; a later file replaces an earlier key's
	// provenance only where it declares that key (card 0428-434).
	EnvironmentProvenance map[string]map[string]quadletEnvProvenance
}

// quadletEnvProvenance classifies a Compose service environment entry by its
// interpolation source; ambientVar names the ambient variable of an exact
// ${NAME} reference and stays empty otherwise (card 0428-434).
type quadletEnvProvenance struct {
	kind       quadletEnvProvenanceKind
	ambientVar string
}

type quadletEnvProvenanceKind int

const (
	// quadletEnvProvenanceKindLiteral is a literal, env-file override or
	// managed value with no ambient process environment reference.
	quadletEnvProvenanceKindLiteral quadletEnvProvenanceKind = iota
	// quadletEnvProvenanceKindExactAmbient is a whole-value ${NAME} reference
	// resolving from the ambient environment; represented as a valueless
	// Environment=NAME in the unit header.
	quadletEnvProvenanceKindExactAmbient
	// quadletEnvProvenanceKindCompositeAmbient carries an ambient reference
	// inside surrounding text or fallback syntax; it cannot be represented
	// unambiguously and must fail closed.
	quadletEnvProvenanceKindCompositeAmbient
	// quadletEnvProvenanceKindHostPassthrough is an entry declared without an
	// explicit value ("- KEY", "KEY:", "KEY: null"); Compose passes the ambient
	// host value through, so treat it like an exact ambient reference and never
	// resolve it into the .env file (card 0428-434).
	quadletEnvProvenanceKindHostPassthrough
)

type quadletComposeService struct {
	Image         string                    `yaml:"image"`
	ContainerName string                    `yaml:"container_name"`
	Build         composeBuild              `yaml:"build"`
	Ports         []string                  `yaml:"ports"`
	Environment   composeEnv                `yaml:"environment"`
	Restart       string                    `yaml:"restart"`
	Command       quadletStringList         `yaml:"command"`
	Entrypoint    quadletStringList         `yaml:"entrypoint"`
	Volumes       []string                  `yaml:"volumes"`
	Networks      quadletNetworkAttachments `yaml:"networks"`
	DependsOn     quadletDependencies       `yaml:"depends_on"`
	Profiles      []string                  `yaml:"profiles"`
	User          string                    `yaml:"user"`
	Hostname      string                    `yaml:"hostname"`
	UserNSMode    string                    `yaml:"userns_mode"`
	GroupAdd      []string                  `yaml:"group_add"`
	PodmanGIDMap  string                    `yaml:"x-baseharbor-podman-gid-map"`
	ReadOnly      bool                      `yaml:"read_only"`
	CapDrop       []string                  `yaml:"cap_drop"`
	CapAdd        []string                  `yaml:"cap_add"`
	DNSOptions    []string                  `yaml:"dns_opt"`
	DNSSearch     quadletStringList         `yaml:"dns_search"`
	SecurityOpt   []string                  `yaml:"security_opt"`
	Tmpfs         []string                  `yaml:"tmpfs"`
	Healthcheck   quadletComposeHealthcheck `yaml:"healthcheck"`
	Logging       quadletComposeLogging     `yaml:"logging"`
	Secrets       quadletSecretRefs         `yaml:"secrets"`
}

type quadletComposeResource struct {
	Name     string `yaml:"name"`
	External bool   `yaml:"external"`
	Internal bool   `yaml:"internal"`
}

type quadletComposeSecret struct {
	File     string `yaml:"file"`
	External bool   `yaml:"external"`
}

type quadletSecretRef struct {
	Source string
	Target string
}

type quadletSecretRefs []quadletSecretRef

func (s *quadletSecretRefs) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case 0:
		return nil
	case yaml.SequenceNode:
		var refs []quadletSecretRef
		for _, item := range node.Content {
			switch item.Kind {
			case yaml.ScalarNode:
				name := strings.TrimSpace(item.Value)
				if name != "" {
					refs = append(refs, quadletSecretRef{Source: name, Target: name})
				}
			case yaml.MappingNode:
				var raw struct {
					Source string `yaml:"source"`
					Target string `yaml:"target"`
				}
				if err := item.Decode(&raw); err != nil {
					return err
				}
				source := strings.TrimSpace(raw.Source)
				if source == "" {
					return errors.New("Compose secret mapping requires source")
				}
				target := strings.TrimSpace(raw.Target)
				if target == "" {
					target = source
				}
				refs = append(refs, quadletSecretRef{Source: source, Target: target})
			default:
				return errors.New("unsupported Compose secret reference syntax")
			}
		}
		*s = refs
		return nil
	default:
		return errors.New("Compose secrets must be a sequence")
	}
}

type quadletComposeHealthcheck struct {
	Test        []string `yaml:"test"`
	Interval    string   `yaml:"interval"`
	Timeout     string   `yaml:"timeout"`
	Retries     int      `yaml:"retries"`
	StartPeriod string   `yaml:"start_period"`
	Disable     bool     `yaml:"disable"`
}

type quadletComposeLogging struct {
	Driver  string            `yaml:"driver"`
	Options map[string]string `yaml:"options"`
}

type quadletStringList []string

func (s *quadletStringList) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case 0:
		return nil
	case yaml.ScalarNode:
		if strings.TrimSpace(node.Value) != "" {
			*s = []string{node.Value}
		}
		return nil
	case yaml.SequenceNode:
		var values []string
		for _, item := range node.Content {
			values = append(values, item.Value)
		}
		*s = values
		return nil
	default:
		return errors.New("unsupported Compose string/list syntax")
	}
}

type quadletDependencies struct {
	Names      []string
	Conditions map[string]string
}

func (d *quadletDependencies) UnmarshalYAML(node *yaml.Node) error {
	d.Conditions = map[string]string{}
	switch node.Kind {
	case 0:
		return nil
	case yaml.SequenceNode:
		for _, item := range node.Content {
			name := strings.TrimSpace(item.Value)
			if name == "" {
				continue
			}
			d.Names = append(d.Names, name)
			d.Conditions[name] = "service_started"
		}
		return nil
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			name := strings.TrimSpace(node.Content[i].Value)
			if name == "" {
				continue
			}
			condition := "service_started"
			value := node.Content[i+1]
			if value.Kind == yaml.MappingNode {
				for j := 0; j+1 < len(value.Content); j += 2 {
					if value.Content[j].Value == "condition" {
						condition = strings.TrimSpace(value.Content[j+1].Value)
					}
				}
			}
			switch condition {
			case "", "service_started":
				condition = "service_started"
			case "service_healthy", "service_completed_successfully":
			default:
				return fmt.Errorf("unsupported Compose depends_on condition %q for %s", condition, name)
			}
			d.Names = append(d.Names, name)
			d.Conditions[name] = condition
		}
		return nil
	default:
		return errors.New("unsupported Compose depends_on syntax")
	}
}

type quadletNetworkAttachments struct {
	Names   []string
	Aliases map[string][]string
}

func (n *quadletNetworkAttachments) UnmarshalYAML(node *yaml.Node) error {
	n.Aliases = map[string][]string{}
	switch node.Kind {
	case 0:
		return nil
	case yaml.SequenceNode:
		for _, item := range node.Content {
			name := strings.TrimSpace(item.Value)
			if name != "" {
				n.Names = append(n.Names, name)
			}
		}
		return nil
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			name := strings.TrimSpace(node.Content[i].Value)
			if name == "" {
				continue
			}
			n.Names = append(n.Names, name)
			value := node.Content[i+1]
			if value.Kind != yaml.MappingNode {
				continue
			}
			for j := 0; j+1 < len(value.Content); j += 2 {
				if value.Content[j].Value != "aliases" {
					continue
				}
				aliasesNode := value.Content[j+1]
				if aliasesNode.Kind != yaml.SequenceNode {
					return errors.New("Compose network aliases must be a sequence")
				}
				for _, alias := range aliasesNode.Content {
					if value := strings.TrimSpace(alias.Value); value != "" {
						n.Aliases[name] = append(n.Aliases[name], value)
					}
				}
			}
		}
		return nil
	default:
		return errors.New("unsupported Compose networks syntax")
	}
}

func quadletComposeServiceEnabled(name string, service quadletComposeService, selected map[string]struct{}) bool {
	if len(selected) > 0 {
		_, ok := selected[name]
		return ok
	}
	return len(service.Profiles) == 0
}

func RenderComposeProjectQuadlets(composePath, envFile, project string, selectedServices ...string) (QuadletProject, error) {
	return RenderComposeProjectFilesQuadlets([]string{composePath}, envFile, project, selectedServices...)
}

func RenderComposeProjectFilesQuadlets(composePaths []string, envFile, project string, selectedServices ...string) (QuadletProject, error) {
	return RenderComposeProjectFilesQuadletsEnv(composePaths, envFile, nil, project, selectedServices...)
}

// RenderComposeProjectFilesQuadletsEnvIsolated renders a Quadlet project without loading the ambient process environment (os.Environ()).
// This is the isolated build path for card 0429-032: workload-only credentials that were removed from the build environment must not leak back in through os.Environ().
func RenderComposeProjectFilesQuadletsEnvIsolated(composePaths []string, envFile string, environment map[string]string, project string, selectedServices ...string) (QuadletProject, error) {
	project = sanitizeQuadletName(project)
	if project == "" {
		return QuadletProject{}, errors.New("Quadlet project name is empty")
	}
	if len(composePaths) == 0 {
		return QuadletProject{}, errors.New("at least one Compose file is required")
	}

	// Isolated load: do not merge os.Environ(), use only the provided environment.
	model, composePath, err := quadletLoadComposeModelIsolated(composePaths, envFile, environment)
	if err != nil {
		return QuadletProject{}, err
	}
	if len(model.Services) == 0 {
		return emptyQuadletProject(project), nil
	}

	selected, err := quadletSelectComposeServices(model, selectedServices)
	if err != nil {
		return QuadletProject{}, err
	}
	quadletEnsureDefaultNetwork(&model, selected)

	result := emptyQuadletProject(project)
	quadletRenderProjectResources(&result, model, project)

	for _, serviceName := range quadletEnabledServiceNames(model, selected) {
		if err := quadletRenderProjectService(&result, composePath, project, model, serviceName, selected); err != nil {
			return QuadletProject{}, err
		}
	}
	for service := range result.CompletedServices {
		file := strings.TrimSuffix(result.ServiceUnits[service], ".service") + ".container"
		if content, ok := result.Files[file]; ok {
			result.Files[file] = content + "\n[Service]\nRemainAfterExit=yes\n"
		}
	}

	return result, nil
}

func RenderComposeProjectFilesQuadletsEnv(composePaths []string, envFile string, environment map[string]string, project string, selectedServices ...string) (QuadletProject, error) {
	project = sanitizeQuadletName(project)
	if project == "" {
		return QuadletProject{}, errors.New("Quadlet project name is empty")
	}
	if len(composePaths) == 0 {
		return QuadletProject{}, errors.New("at least one Compose file is required")
	}

	model, composePath, err := quadletLoadComposeModel(composePaths, envFile, environment)
	if err != nil {
		return QuadletProject{}, err
	}
	if len(model.Services) == 0 {
		return emptyQuadletProject(project), nil
	}

	selected, err := quadletSelectComposeServices(model, selectedServices)
	if err != nil {
		return QuadletProject{}, err
	}
	quadletEnsureDefaultNetwork(&model, selected)

	result := emptyQuadletProject(project)
	quadletRenderProjectResources(&result, model, project)

	for _, serviceName := range quadletEnabledServiceNames(model, selected) {
		if err := quadletRenderProjectService(&result, composePath, project, model, serviceName, selected); err != nil {
			return QuadletProject{}, err
		}
	}
	// Keep successful init exit evidence available for dependents and later
	// start calls. Classification is complete only after all services render.
	for service := range result.CompletedServices {
		file := strings.TrimSuffix(result.ServiceUnits[service], ".service") + ".container"
		if content, ok := result.Files[file]; ok {
			result.Files[file] = content + "\n[Service]\nRemainAfterExit=yes\n"
		}
	}

	return result, nil
}

func WriteQuadletProject(dir string, project QuadletProject) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	names := make([]string, 0, len(project.Files))
	for name := range project.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		mode := os.FileMode(0o600)
		if strings.HasSuffix(name, ".network") || strings.HasSuffix(name, ".volume") || strings.HasSuffix(name, ".container") || strings.HasSuffix(name, ".build") {
			mode = 0o644
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(project.Files[name]), mode); err != nil {
			return err
		}
	}
	return nil
}

func quadletComposeEnvironment(envFile string) (map[string]string, map[string]struct{}, error) {
	// envFile + ambient process environment, the compose-style expansion map
	// (project envFile values win per key). Returns the expansion map and the
	// set of keys that remain sourced from the ambient process environment
	// (not overridden by envFile). Card 0428-434 provenance tracking.
	result := map[string]string{}
	ambientKeys := map[string]struct{}{}
	for _, item := range os.Environ() {
		key, value, ok := strings.Cut(item, "=")
		if ok {
			result[key] = value
			ambientKeys[key] = struct{}{}
		}
	}
	if strings.TrimSpace(envFile) == "" {
		return result, ambientKeys, nil
	}
	data, err := os.ReadFile(envFile)
	if err != nil {
		return nil, nil, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) == "" {
			return nil, nil, fmt.Errorf("invalid environment line in %s", envFile)
		}
		trimmedKey := strings.TrimSpace(key)
		result[trimmedKey] = value
		// envFile override removes ambient provenance for this key.
		delete(ambientKeys, trimmedKey)
	}
	return result, ambientKeys, nil
}

// quadletCaptureEnvironmentProvenance records, per service environment key, whether the Compose scalar of ONE file/overlay is an exact ambient reference, a composite ambient-derived value, or a literal/overridden value. It runs before expansion; undeclared keys keep earlier provenance.
func quadletCaptureEnvironmentProvenance(document *yaml.Node, ambientKeys map[string]struct{}, provenance map[string]map[string]quadletEnvProvenance) map[string]map[string]quadletEnvProvenance {
	if provenance == nil {
		provenance = map[string]map[string]quadletEnvProvenance{}
	}
	if document == nil {
		return provenance
	}
	if document.Kind == yaml.DocumentNode && len(document.Content) > 0 {
		document = document.Content[0]
	}
	if document.Kind != yaml.MappingNode {
		return provenance
	}
	services := quadletComposeMappingValue(document, "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return provenance
	}
	for i := 0; i+1 < len(services.Content); i += 2 {
		name, service := services.Content[i].Value, services.Content[i+1]
		if service.Kind != yaml.MappingNode {
			continue
		}
		// Compose accepts both the mapping and the "KEY=value" sequence form.
		env := quadletComposeMappingValue(service, "environment")
		if env == nil {
			continue
		}
		if provenance[name] == nil {
			provenance[name] = map[string]quadletEnvProvenance{}
		}
		if env.Kind == yaml.MappingNode {
			for j := 0; j+1 < len(env.Content); j += 2 {
				key := strings.TrimSpace(env.Content[j].Value)
				if key == "" {
					continue
				}
				value := env.Content[j+1]
				if value.Tag == "!!null" {
					// "KEY:" with no value is a host passthrough.
					provenance[name][key] = quadletEnvHostPassthrough()
					continue
				}
				provenance[name][key] = classifyEnvProvenance(value.Value, ambientKeys)
			}
			continue
		}
		for _, item := range env.Content {
			key, value, found := strings.Cut(item.Value, "=")
			if key = strings.TrimSpace(key); key == "" {
				continue
			}
			if !found {
				// "- KEY" is a host passthrough.
				provenance[name][key] = quadletEnvHostPassthrough()
				continue
			}
			provenance[name][key] = classifyEnvProvenance(value, ambientKeys)
		}
	}
	return provenance
}

// quadletComposeMappingValue returns a mapping key's value node, or nil.
func quadletComposeMappingValue(node *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func expandQuadletComposeNode(node *yaml.Node, env map[string]string) {
	if node == nil {
		return
	}
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		node.Value = expandQuadletComposeString(node.Value, env)
	}
	for _, child := range node.Content {
		expandQuadletComposeNode(child, env)
	}
}

func expandQuadletComposeString(value string, env map[string]string) string {
	const dollarSentinel = "__BASEHARBOR_DOLLAR__"
	value = strings.ReplaceAll(value, "$$", dollarSentinel)
	for {
		start := strings.Index(value, "${")
		if start < 0 {
			break
		}
		endRel := strings.Index(value[start+2:], "}")
		if endRel < 0 {
			break
		}
		end := start + 2 + endRel
		expr := value[start+2 : end]
		key := expr
		fallback := ""
		hasFallback := false
		if before, after, ok := strings.Cut(expr, ":-"); ok {
			key, fallback, hasFallback = before, after, true
		}
		replacement := env[key]
		if replacement == "" && hasFallback {
			replacement = fallback
		}
		value = value[:start] + replacement + value[end+1:]
	}
	return strings.ReplaceAll(value, dollarSentinel, "$")
}

func renderQuadletVolumeMount(composePath, project string, volumes map[string]quadletComposeResource, mount string) (string, error) {
	parts := strings.Split(mount, ":")
	if len(parts) < 1 || len(parts) > 3 {
		return "", errors.New("unsupported volume syntax")
	}
	if len(parts) == 1 {
		return strings.TrimSpace(parts[0]), nil
	}
	source := strings.TrimSpace(parts[0])
	target := strings.TrimSpace(parts[1])
	if source == "" || target == "" {
		return "", errors.New("empty volume source or target")
	}
	options := ""
	if len(parts) == 3 && strings.TrimSpace(parts[2]) != "" {
		options = ":" + strings.TrimSpace(parts[2])
	}
	if volume, ok := volumes[source]; ok {
		if volume.External {
			actual := strings.TrimSpace(volume.Name)
			if actual == "" {
				actual = source
			}
			return actual + ":" + target + options, nil
		}
		actual := strings.TrimSpace(volume.Name)
		if actual == "" {
			actual = project + "_" + source
		}
		return quadletResourceUnitBase(project, source, actual) + ".volume:" + target + options, nil
	}
	if strings.HasPrefix(source, ".") {
		absolute, err := filepath.Abs(filepath.Join(filepath.Dir(composePath), source))
		if err != nil {
			return "", err
		}
		source = absolute
	}
	return source + ":" + target + options, nil
}

func renderQuadletHealthCommand(test []string) (string, error) {
	if len(test) == 0 {
		return "", nil
	}
	mode := strings.ToUpper(strings.TrimSpace(test[0]))
	switch mode {
	case "NONE":
		return "none", nil
	case "CMD":
		if len(test) < 2 {
			return "", errors.New("CMD requires a command")
		}
		// Podman treats a string health command as CMD-SHELL. Compose CMD is
		// an argv vector: use Podman's native JSON form to retain literal arguments.
		encoded, err := json.Marshal(test[1:])
		if err != nil {
			return "", err
		}
		return quadletSystemdValue(string(encoded)), nil
	case "CMD-SHELL":
		if len(test) != 2 {
			return "", errors.New("CMD-SHELL requires exactly one command")
		}
		return quadletSystemdValue(test[1]), nil
	default:
		return quadletSystemdJoin(test), nil
	}
}

func quadletSystemdValue(value string) string {
	value = strings.ReplaceAll(value, "%", "%%")
	return strings.ReplaceAll(value, "$", "$$")
}

func quadletSystemdJoin(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.ReplaceAll(value, "%", "%%")
		value = strings.ReplaceAll(value, "$", "$$")
		if value == "" || strings.ContainsAny(value, " \t\n\"'\\") {
			quoted = append(quoted, strconv.Quote(value))
		} else {
			quoted = append(quoted, value)
		}
	}
	return strings.Join(quoted, " ")
}

func mergeQuadletComposeDocuments(base, override *yaml.Node) error {
	baseMap, err := quadletDocumentMap(base)
	if err != nil {
		return err
	}
	overrideMap, err := quadletDocumentMap(override)
	if err != nil {
		return err
	}
	mergeQuadletYAMLMap(baseMap, overrideMap)
	return nil
}

func quadletDocumentMap(document *yaml.Node) (*yaml.Node, error) {
	if document == nil || document.Kind != yaml.DocumentNode || len(document.Content) != 1 {
		return nil, errors.New("Compose document must contain one root mapping")
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("Compose document root must be a mapping")
	}
	return root, nil
}

func mergeQuadletComposeVolumeSequence(base, override *yaml.Node) {
	indexByTarget := map[string]int{}
	for i, item := range base.Content {
		if target := quadletComposeVolumeTarget(item); target != "" {
			indexByTarget[target] = i
		}
	}
	for _, item := range override.Content {
		copy := cloneQuadletYAMLNode(item)
		target := quadletComposeVolumeTarget(item)
		if target != "" {
			if index, ok := indexByTarget[target]; ok {
				base.Content[index] = copy
				continue
			}
			indexByTarget[target] = len(base.Content)
		}
		base.Content = append(base.Content, copy)
	}
}

func quadletComposeVolumeTarget(node *yaml.Node) string {
	if node == nil {
		return ""
	}
	if node.Kind == yaml.ScalarNode {
		value := strings.TrimSpace(node.Value)
		if value == "" {
			return ""
		}
		parts := strings.SplitN(value, ":", 3)
		if len(parts) == 1 {
			return strings.TrimSpace(parts[0])
		}
		return strings.TrimSpace(parts[1])
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == "target" {
				return strings.TrimSpace(node.Content[i+1].Value)
			}
		}
	}
	return ""
}

func mergeQuadletYAMLMap(base, override *yaml.Node) {
	mergeQuadletYAMLMapAt(base, override, nil)
}

func mergeQuadletYAMLMapAt(base, override *yaml.Node, path []string) {
	for i := 0; i+1 < len(override.Content); i += 2 {
		key := override.Content[i]
		value := override.Content[i+1]
		found := -1
		for j := 0; j+1 < len(base.Content); j += 2 {
			if base.Content[j].Value == key.Value {
				found = j
				break
			}
		}
		if found < 0 {
			base.Content = append(base.Content, cloneQuadletYAMLNode(key), cloneQuadletYAMLNode(value))
			continue
		}
		baseValue := base.Content[found+1]
		if value.Tag == "!override" {
			replacement := cloneQuadletYAMLNode(value)
			switch replacement.Kind {
			case yaml.SequenceNode:
				replacement.Tag = "!!seq"
			case yaml.MappingNode:
				replacement.Tag = "!!map"
			case yaml.ScalarNode:
				replacement.Tag = "!!str"
			}
			base.Content[found+1] = replacement
			continue
		}
		if len(path) == 2 && path[0] == "services" && key.Value == "networks" {
			baseAttachments, overrideAttachments := quadletNetworkAttachmentMap(baseValue), quadletNetworkAttachmentMap(value)
			if baseAttachments != nil && overrideAttachments != nil {
				mergeQuadletYAMLMap(baseAttachments, overrideAttachments)
				base.Content[found+1] = baseAttachments
				continue
			}
		}
		if baseValue.Kind == yaml.MappingNode && value.Kind == yaml.MappingNode {
			mergeQuadletYAMLMapAt(baseValue, value, append(append([]string(nil), path...), key.Value))
			continue
		}
		if key.Value == "volumes" && baseValue.Kind == yaml.SequenceNode && value.Kind == yaml.SequenceNode {
			mergeQuadletComposeVolumeSequence(baseValue, value)
			continue
		}
		base.Content[found+1] = cloneQuadletYAMLNode(value)
	}
}

func cloneQuadletYAMLNode(node *yaml.Node) *yaml.Node {
	if node == nil {
		return nil
	}
	clone := *node
	clone.Content = make([]*yaml.Node, len(node.Content))
	for i, child := range node.Content {
		clone.Content[i] = cloneQuadletYAMLNode(child)
	}
	return &clone
}

func RenderComposeProjectFilesJSON(composePaths []string, environment map[string]string) (string, error) {
	if len(composePaths) == 0 {
		return "", errors.New("at least one Compose file is required")
	}
	env, _, err := quadletComposeEnvironment("")
	if err != nil {
		return "", err
	}
	for key, value := range environment {
		if strings.TrimSpace(key) == "" || strings.ContainsRune(key, '=') || strings.ContainsRune(value, 0) {
			return "", errors.New("invalid Compose process environment")
		}
		env[key] = value
	}
	var document yaml.Node
	for index, composePath := range composePaths {
		data, err := os.ReadFile(composePath)
		if err != nil {
			return "", err
		}
		var current yaml.Node
		if err := yaml.Unmarshal(data, &current); err != nil {
			return "", fmt.Errorf("decode Compose YAML %s: %w", composePath, err)
		}
		expandQuadletComposeNode(&current, env)
		if index == 0 {
			document = current
			continue
		}
		if err := mergeQuadletComposeDocuments(&document, &current); err != nil {
			return "", fmt.Errorf("merge Compose YAML %s: %w", composePath, err)
		}
	}
	var model any
	if err := document.Decode(&model); err != nil {
		return "", err
	}
	data, err := json.Marshal(model)
	if err != nil {
		return "", err
	}
	return string(data), nil
}
