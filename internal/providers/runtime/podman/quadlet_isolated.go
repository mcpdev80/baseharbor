package podman

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"
)

// RenderComposeProjectFilesQuadletsEnvIsolated renders a Quadlet project
// without loading the ambient process environment (os.Environ()).
// This is the isolated build path for card 0429-032: workload-only credentials
// that were removed from the build environment must not leak back in through
// os.Environ(). The caller supplies the complete managed environment; ambient
// keys are not merged.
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

// quadletLoadComposeModelIsolated loads a Compose model WITHOUT merging os.Environ().
// This is the isolated build path for card 0429-032: removed workload-only credentials
// must not leak back in. Only envFile and the provided environment are used.
func quadletLoadComposeModelIsolated(composePaths []string, envFile string, environment map[string]string) (quadletComposeProject, string, error) {
	// Isolated: no os.Environ() merge, only envFile + provided environment.
	env := make(map[string]string)
	ambientKeys := make(map[string]struct{})
	if strings.TrimSpace(envFile) != "" {
		data, err := os.ReadFile(envFile)
		if err != nil {
			return quadletComposeProject{}, "", err
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok || strings.TrimSpace(key) == "" {
				return quadletComposeProject{}, "", fmt.Errorf("invalid environment line in %s", envFile)
			}
			trimmedKey := strings.TrimSpace(key)
			env[trimmedKey] = value
		}
	}
	for key, value := range environment {
		if strings.TrimSpace(key) == "" || strings.ContainsRune(key, '=') || strings.ContainsRune(value, 0) {
			return quadletComposeProject{}, "", errors.New("invalid Compose process environment")
		}
		env[key] = value
		delete(ambientKeys, key)
	}
	return quadletLoadComposeModelWithEnv(composePaths, envFile, env, ambientKeys)
}

// quadletLoadComposeModelWithEnv loads a Compose model with the given environment maps.
// This is the shared core for both the standard and isolated load paths.
func quadletLoadComposeModelWithEnv(composePaths []string, envFile string, env map[string]string, ambientKeys map[string]struct{}) (quadletComposeProject, string, error) {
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
		provenance = quadletCaptureEnvironmentProvenance(&current, ambientKeys, provenance)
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
