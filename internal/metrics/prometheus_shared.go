package metrics

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v3"
)

func StopProvider(ctx context.Context, runtime Runtime, m application.Manifest) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return StopProviderAt(ctx, runtime, dataDir, "", m)
}

func StopProviderAt(ctx context.Context, runtime Runtime, dataDir, namespace string, m application.Manifest) error {
	placement, found, err := RegisteredPlacementForAt(dataDir, namespace, m)
	if err != nil {
		return err
	}
	if !found || placement.Scope != capability.ScopeApplication {
		return nil
	}
	files, err := existingProviderFilesForPlacement(placement)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return runtime.DownProject(ctx, placement.Project, files.Compose, files.Env)
}

func DestroyProvider(ctx context.Context, runtime Runtime, m application.Manifest) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return DestroyProviderAt(ctx, runtime, dataDir, "", m)
}

func DestroyProviderAt(ctx context.Context, runtime Runtime, dataDir, namespace string, m application.Manifest) error {
	placement, found, err := RegisteredPlacementForAt(dataDir, namespace, m)
	if err != nil {
		return err
	}
	if !found || placement.Scope == capability.ScopeExternal {
		return nil
	}
	files, err := existingProviderFilesForPlacement(placement)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := runtime.DestroyProject(ctx, placement.Project, files.Compose, files.Env); err != nil {
		return err
	}
	return os.RemoveAll(files.Dir)
}

func SharedProbeManifest() application.Manifest {
	return application.Manifest{Name: "shared-probe", Environment: "dev"}
}

type SharedProviderInstance struct {
	Placement Placement
	Files     ProviderFiles
}

func ExistingSharedProviderInstances() ([]SharedProviderInstance, error) {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return nil, err
	}
	return ExistingSharedProviderInstancesAt(dataDir, "")
}

func ExistingSharedProviderInstancesAt(dataDir, namespace string) ([]SharedProviderInstance, error) {
	root := filepath.Join(filepath.Clean(dataDir), "providers", "prometheus", "shared")
	namespace = strings.TrimSpace(strings.ReplaceAll(namespace, ".", "-"))
	baseProject := bhruntime.SharedProjectName(namespace)
	baseVolume := "baseharbor-prometheus-data"
	if namespace != "" {
		baseVolume = "baseharbor-prometheus-data-" + namespace
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var instances []SharedProviderInstance
	if files, err := providerFilesAt(root); err == nil {
		instances = append(instances, SharedProviderInstance{
			Placement: Placement{
				Scope:   capability.ScopeShared,
				Project: baseProject,
				Volume:  baseVolume,
				Dir:     root,
			},
			Files: files,
		})
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		token := entry.Name()
		dir := filepath.Join(root, token)
		files, err := providerFilesAt(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		instances = append(instances, SharedProviderInstance{
			Placement: Placement{
				Scope:   capability.ScopeShared,
				Project: baseProject,
				Volume:  baseVolume + "-" + token,
				Dir:     dir,
			},
			Files: files,
		})
	}
	sort.Slice(instances, func(i, j int) bool {
		return instances[i].Placement.Project < instances[j].Placement.Project
	})
	return instances, nil
}

func providerFilesAt(dir string) (ProviderFiles, error) {
	files := ProviderFiles{
		Dir:                 dir,
		Compose:             filepath.Join(dir, "compose.yaml"),
		Env:                 filepath.Join(dir, "runtime.env"),
		Config:              filepath.Join(dir, "prometheus.yml"),
		WebConfig:           filepath.Join(dir, "web-config.yml"),
		TargetsDir:          filepath.Join(dir, "targets"),
		RulesDir:            filepath.Join(dir, "rules"),
		ProviderSecurityDir: filepath.Join(dir, "provider-security"),
		Registrations:       filepath.Join(dir, "registrations.json"),
		RuntimeCA:           filepath.Join(dir, "baseharbor-runtime-ca.pem"),
	}
	for _, path := range []string{files.Compose, files.Env, files.Config, files.TargetsDir} {
		if _, err := os.Stat(path); err != nil {
			return ProviderFiles{}, err
		}
	}
	return files, nil
}

func DestroyAllSharedProviders(ctx context.Context, runtime Runtime) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return DestroyAllSharedProvidersAt(ctx, runtime, dataDir, "")
}

func DestroyAllSharedProvidersAt(ctx context.Context, runtime Runtime, dataDir, namespace string) error {
	instances, err := ExistingSharedProviderInstancesAt(dataDir, namespace)
	if err != nil {
		return err
	}
	for _, instance := range instances {
		if err := runtime.DestroyProject(ctx, instance.Placement.Project, instance.Files.Compose, instance.Files.Env); err != nil {
			return fmt.Errorf("destroy shared Prometheus project %s: %w", instance.Placement.Project, err)
		}
	}
	if len(instances) == 0 {
		return nil
	}
	return os.RemoveAll(filepath.Join(filepath.Clean(dataDir), "providers", "prometheus", "shared"))
}

func ExistingSharedProviderFiles() (ProviderFiles, error) {
	m := SharedProbeManifest()
	placement, err := PlacementFor(m)
	if err != nil {
		return ProviderFiles{}, err
	}
	if placement.Scope != capability.ScopeShared {
		return ProviderFiles{}, os.ErrNotExist
	}
	dir := placement.Dir
	files := ProviderFiles{
		Dir: dir, Compose: filepath.Join(dir, "compose.yaml"), Env: filepath.Join(dir, "runtime.env"),
		Config: filepath.Join(dir, "prometheus.yml"), WebConfig: filepath.Join(dir, "web-config.yml"), TargetsDir: filepath.Join(dir, "targets"),
		ProviderSecurityDir: filepath.Join(dir, "provider-security"),
	}
	files.RuntimeCA = filepath.Join(dir, "baseharbor-runtime-ca.pem")
	for _, path := range []string{files.Compose, files.Env, files.Config, files.TargetsDir} {
		if _, err := os.Stat(path); err != nil {
			return ProviderFiles{}, err
		}
	}
	return files, nil
}

func DestroySharedProvider(ctx context.Context, runtime Runtime) error {
	m := SharedProbeManifest()
	return DestroyProvider(ctx, runtime, m)
}

func registrationFor(m application.Manifest) sourceRegistration {
	return registrationForAt(m, "")
}

func registrationForAt(m application.Manifest, namespace string) sourceRegistration {
	registration := sourceRegistration{
		Application: m.Name,
		Environment: m.Environment,
	}
	if application.HasMetricsSources(m) || application.HasRuntimeMetricsPermissions(m) {
		registration.Network = application.MetricsProviderNetworkNameForNamespace(m, namespace)
	}
	if application.HasRuntimeMetricsPermissions(m) {
		registration.RuntimeVolume = application.MetricsRuntimeTargetVolumeNameForNamespace(m, namespace)
	}
	return registration
}

func readRegistrations(path string) ([]sourceRegistration, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var registrations []sourceRegistration
	if err := json.Unmarshal(data, &registrations); err != nil {
		return nil, errors.New("Prometheus shared registration state is invalid")
	}
	if err := validatePrometheusNetworkKeys(registrations); err != nil {
		return nil, err
	}
	return registrations, nil
}

// Newly registered networks have a stable identity-derived Compose key.
func stablePrometheusNetworkKey(network string) string {
	sum := sha256.Sum256([]byte(network))
	return fmt.Sprintf("metrics-n-%x", sum[:8])
}

func prometheusNetworkKey(registration sourceRegistration, legacyIndex int) string {
	if registration.NetworkKey != "" {
		return registration.NetworkKey
	}
	return fmt.Sprintf("metrics-%d", legacyIndex)
}

var legacyPrometheusNetworkKey = regexp.MustCompile("^metrics-(0|[1-9][0-9]{0,5})$")

func validatePrometheusNetworkKeys(registrations []sourceRegistration) error {
	keys, names, identities := map[string]bool{}, map[string]bool{}, map[string]bool{}
	hasLegacy, hasStable := false, false
	for _, r := range registrations {
		identity := r.Application + "\x00" + r.Environment
		if identities[identity] {
			return errors.New("duplicate Prometheus registration identity")
		}
		identities[identity] = true
		if r.Network == "" {
			if r.NetworkKey != "" {
				return errors.New("Prometheus registration has a key without network")
			}
			continue
		}
		if names[r.Network] {
			return errors.New("duplicate Prometheus registration network")
		}
		names[r.Network] = true
		if r.NetworkKey == "" {
			hasLegacy = true
			continue
		}
		hasStable = true
		if keys[r.NetworkKey] || (!legacyPrometheusNetworkKey.MatchString(r.NetworkKey) && r.NetworkKey != stablePrometheusNetworkKey(r.Network)) {
			return errors.New("invalid or duplicate Prometheus registration network key")
		}
		keys[r.NetworkKey] = true
	}
	if hasLegacy && hasStable {
		return errors.New("mixed legacy and persisted Prometheus network keys")
	}
	return nil
}

// Legacy keys are not inferred from arbitrary Compose. The old canonical
// renderer sorted registrations and assigned metrics-N by index. Verify the
// complete previous exact network-name/key projection before persisting those
// original keys. No relabel, delete, or recreation of a retained network.
func migrateLegacyPrometheusNetworkKeys(path string, registrations []sourceRegistration) error {
	if err := validatePrometheusNetworkKeys(registrations); err != nil {
		return err
	}
	sort.Slice(registrations, func(i, j int) bool {
		if registrations[i].Application != registrations[j].Application {
			return registrations[i].Application < registrations[j].Application
		}
		return registrations[i].Environment < registrations[j].Environment
	})
	expected := map[string]string{}
	for i, r := range registrations {
		if r.Network != "" && r.NetworkKey == "" {
			expected[prometheusNetworkKey(r, i)] = r.Network
		}
	}
	if len(expected) == 0 {
		return nil
	}
	var compose struct {
		Networks map[string]struct {
			Name     string
			External bool
		}
	}
	composePath := filepath.Join(filepath.Dir(path), "compose.yaml")
	info, err := os.Lstat(composePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return errors.New("legacy Prometheus network owner definition unavailable")
	}
	data, err := os.ReadFile(composePath)
	if err != nil || yaml.Unmarshal(data, &compose) != nil {
		return errors.New("legacy Prometheus network owner definition unavailable")
	}
	actual := map[string]string{}
	for key, n := range compose.Networks {
		if strings.HasPrefix(key, "metrics-") {
			if n.External || n.Name == "" {
				return errors.New("legacy Prometheus network owner definition invalid")
			}
			actual[key] = n.Name
		}
	}
	if len(actual) != len(expected) {
		return errors.New("legacy Prometheus network keys differ from canonical registrations")
	}
	for key, name := range expected {
		if actual[key] != name {
			return errors.New("legacy Prometheus network key does not match canonical registration")
		}
	}
	for i := range registrations {
		if registrations[i].Network != "" {
			registrations[i].NetworkKey = prometheusNetworkKey(registrations[i], i)
		}
	}
	return validatePrometheusNetworkKeys(registrations)
}

func reconcileSharedRegistration(path string, m application.Manifest, present bool) ([]sourceRegistration, error) {
	return reconcileSharedRegistrationAt(path, m, "", present)
}

func reconcileSharedRegistrationAt(path string, m application.Manifest, namespace string, present bool) ([]sourceRegistration, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	var registrations []sourceRegistration
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &registrations); err != nil {
			return nil, errors.New("Prometheus shared registration state is invalid")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := migrateLegacyPrometheusNetworkKeys(path, registrations); err != nil {
		return nil, err
	}
	var previous sourceRegistration
	filtered := registrations[:0]
	for _, registration := range registrations {
		if registration.Application == m.Name && registration.Environment == m.Environment {
			previous = registration
			continue
		}
		filtered = append(filtered, registration)
	}
	registrations = filtered
	if present {
		next := registrationForAt(m, namespace)
		if next.Network != "" {
			next.NetworkKey = stablePrometheusNetworkKey(next.Network)
			if next.Network == previous.Network {
				next.NetworkKey = previous.NetworkKey
			}
		}
		registrations = append(registrations, next)
	}
	if err := validatePrometheusNetworkKeys(registrations); err != nil {
		return nil, err
	}
	sort.Slice(registrations, func(i, j int) bool {
		if registrations[i].Application != registrations[j].Application {
			return registrations[i].Application < registrations[j].Application
		}
		return registrations[i].Environment < registrations[j].Environment
	})
	data, err := json.MarshalIndent(registrations, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return nil, err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	return registrations, nil
}
