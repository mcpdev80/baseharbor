package runtime

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ControlPlaneRuntimeInventory observes the existing native owner, including
// its bootstrap or secured renderer shape. It does not initialize credentials,
// issue certificates, change a profile or mutate runtime state.
type ControlPlaneRuntimeInventory struct {
	Files            Files
	SQLServices      []string
	SecretsServices  []string
	Resources        []ProjectResource
	ProfiledServices []string
	OneShotServices  []string
}

// ContinuousServices selects normal availability requirements without changing
// the complete module inventory used by stop, retirement and recovery owners.
func (inventory ControlPlaneRuntimeInventory) ContinuousServices(services []string) []string {
	selected := []string{}
	for _, service := range services {
		if !slices.Contains(inventory.ProfiledServices, service) && !slices.Contains(inventory.OneShotServices, service) {
			selected = append(selected, service)
		}
	}
	return selected
}

func ExistingControlPlaneRuntimeInventory(stateDir, project string) (ControlPlaneRuntimeInventory, error) {
	inventory := ControlPlaneRuntimeInventory{SQLServices: []string{}, SecretsServices: []string{}, Resources: []ProjectResource{}}
	for _, path := range []string{stateDir, filepath.Join(stateDir, composeName), filepath.Join(stateDir, envName)} {
		info, err := os.Lstat(path)
		if err != nil {
			return inventory, err
		}
		if info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 || (path == stateDir && !info.IsDir()) || (path != stateDir && !info.Mode().IsRegular()) {
			return inventory, errors.New("native control-plane inventory requires protected canonical owner files")
		}
	}
	files, err := ExistingFilesForProject(stateDir, project)
	if err != nil {
		return inventory, err
	}
	inventory.Files = files
	actual, err := readCanonicalOwnerFile(files.Compose)
	if err != nil {
		return inventory, err
	}
	bootstrap := renderControlPlaneForFiles(files)
	secured, err := renderSecureControlPlanePostgres(bootstrap)
	if err != nil {
		return inventory, err
	}
	secured, err = renderSecureControlPlaneOpenBao(secured)
	if err != nil {
		return inventory, err
	}
	if !controlPlaneComposeMatchesCanonical(actual, bootstrap) && !controlPlaneComposeMatchesCanonical(actual, secured) {
		return inventory, errors.New("native control-plane definition differs from its canonical owner shape")
	}
	var model struct {
		Services map[string]struct {
			Profiles  []string `yaml:"profiles"`
			Restart   string   `yaml:"restart"`
			DependsOn map[string]struct {
				Condition string `yaml:"condition"`
			} `yaml:"depends_on"`
		} `yaml:"services"`
		Volumes map[string]struct {
			Name string `yaml:"name"`
		} `yaml:"volumes"`
		Networks map[string]struct {
			Name     string `yaml:"name"`
			External bool   `yaml:"external"`
		} `yaml:"networks"`
	}
	if err := yaml.Unmarshal(actual, &model); err != nil {
		return inventory, err
	}
	for _, definition := range model.Services {
		for dependency, requirement := range definition.DependsOn {
			if requirement.Condition == "service_completed_successfully" && model.Services[dependency].Restart == "no" && !slices.Contains(inventory.OneShotServices, dependency) {
				inventory.OneShotServices = append(inventory.OneShotServices, dependency)
			}
		}
	}
	for service, definition := range model.Services {
		if len(definition.Profiles) > 0 {
			inventory.ProfiledServices = append(inventory.ProfiledServices, service)
		}
		if strings.HasPrefix(service, "postgres") {
			inventory.SQLServices = append(inventory.SQLServices, service)
		} else if strings.HasPrefix(service, "openbao") {
			inventory.SecretsServices = append(inventory.SecretsServices, service)
		} else {
			return inventory, fmt.Errorf("native control-plane service %s has no canonical module owner", service)
		}
	}
	// Use the shared protected-owner authority for resources as well as exact
	// renderer matching. UID, hardlinks and every parent are revalidated; a
	// matching document through a foreign link cannot authorize Core mutation.
	inventory.Resources, err = ExistingCanonicalProjectInventory(project, files.Compose, string(actual), files.Env)
	if err != nil {
		return inventory, err
	}
	sort.Strings(inventory.SQLServices)
	sort.Strings(inventory.SecretsServices)
	sort.Strings(inventory.ProfiledServices)
	sort.Strings(inventory.OneShotServices)
	sort.Slice(inventory.Resources, func(i, j int) bool {
		return inventory.Resources[i].Kind+inventory.Resources[i].Name < inventory.Resources[j].Kind+inventory.Resources[j].Name
	})
	return inventory, nil
}

// controlPlaneComposeMatchesCanonical accepts an older renderer only when its
// sole differences are the fixed image-user overrides removed for platforms
// that assign arbitrary non-root UIDs. All other owner-shape drift fails closed.
//
// After a verified provider upgrade transaction, images legitimately carry
// digest pins (tag@sha256:...). This function recognizes such transaction
// artifacts by accepting digest-pinned variants of the exact expected images,
// but only when all other Compose content matches the canonical shape exactly.
func controlPlaneComposeMatchesCanonical(actual []byte, canonical string) bool {
	if bytes.Equal(actual, []byte(canonical)) {
		return true
	}
	var observed map[string]any
	if yaml.Unmarshal(actual, &observed) != nil {
		return false
	}
	services, ok := observed["services"].(map[string]any)
	if !ok {
		return false
	}

	// First pass: check for legacy user overrides
	legacyUsers := make(map[string]struct{}, len(services))
	for _, rawService := range services {
		service, ok := rawService.(map[string]any)
		if !ok {
			return false
		}
		user, exists := service["user"]
		if !exists {
			continue
		}
		image, _ := service["image"].(string)
		// Check if this is a digest-pinned variant of an expected image
		baseImage, _ := splitImageDigest(image)
		want, supported := legacyControlPlaneUserForImage(baseImage)
		if !supported || fmt.Sprint(user) != want {
			return false
		}
		legacyUsers[image] = struct{}{}
		delete(service, "user")
	}

	// Second pass: check for digest pins and normalize them.
	// After a verified provider upgrade transaction, images legitimately carry
	// digest pins (tag@sha256:...). This pass recognizes such transaction
	// artifacts and replaces them with their base images for comparison.
	hasDigestPin := false
	for _, rawService := range services {
		service, ok := rawService.(map[string]any)
		if !ok {
			return false
		}
		image, exists := service["image"].(string)
		if !exists {
			continue
		}
		// Check if image is digest-pinned
		baseImage, isDigestPinned := splitImageDigest(image)
		if isDigestPinned {
			hasDigestPin = true
			// Must be a known expected image
			_, supported := legacyControlPlaneUserForImage(baseImage)
			if !supported {
				return false
			}
			// Replace with base image for comparison with canonical
			service["image"] = baseImage
		}
	}

	// Strict ownership check: if we have no legacy users AND no digest pins,
	// this is a completely foreign Compose and must be rejected.
	// This ensures we don't accept arbitrary modifications that happen to match
	// the expected structure.
	if len(legacyUsers) == 0 && !hasDigestPin {
		return false
	}

	// Compare the structure against the canonical shape.
	// After normalization (digest pins replaced with base images, legacy users removed),
	// the structures should match exactly. This rejects arbitrary modifications
	// while accepting legitimate transformation artifacts.
	var expected map[string]any
	if yaml.Unmarshal([]byte(canonical), &expected) != nil {
		return false
	}

	// Normalize expected: remove legacy user fields to match observed normalization
	if expectedServices, ok := expected["services"].(map[string]any); ok {
		for _, rawService := range expectedServices {
			service, ok := rawService.(map[string]any)
			if !ok {
				continue
			}
			delete(service, "user")
		}
	}

	return reflect.DeepEqual(observed, expected)
}

// splitImageDigest splits an image reference into base and digest components.
// Returns the base image and true if a digest was present, or the original
// image and false if no digest was present.
func splitImageDigest(image string) (string, bool) {
	if idx := strings.Index(image, "@sha256:"); idx >= 0 {
		return image[:idx], true
	}
	return image, false
}

func legacyControlPlaneUserForImage(image string) (string, bool) {
	switch image {
	case "docker.io/library/postgres:18-alpine":
		return "70:70", true
	case "docker.io/library/postgres:18.0-alpine":
		return "70:70", true
	case "docker.io/library/haproxy:3.2.23-alpine":
		return "99:99", true
	case "docker.io/openbao/openbao:2.7.3":
		return "100", true
	case "docker.io/openbao/openbao:2.7.1":
		return "100", true
	default:
		return "", false
	}
}
