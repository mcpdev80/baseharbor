package metrics

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/mcpdev80/baseharbor/internal/observability"
)

// maxLegacyTargetFileBytes bounds the legacy target payload accepted for
// migration proof; a legitimate single-target group is far below this limit.
const maxLegacyTargetFileBytes = 1 << 20

// applicationTargetLabels is the single canonical application-class target
// label contract. Registration (runtimePrometheusRealization.RegisterTarget)
// and registry projection (writeApplicationTargetFile) emit exactly these
// labels, so repeated registration/projection converge byte-identically on one
// canonical target per exact application/environment/source.
//
// baseharbor_source carries the bare source name: every application-class
// verification path (Driver.Verify, verifyProviderSourcesAt and
// prometheusTargetDiagnostic) keys on it. Provider-class sources keep their
// own source-ID label contract and are never written here.
func applicationTargetLabels(applicationName, environment, sourceName, path, scheme string) map[string]string {
	return map[string]string{
		"job":                       "baseharbor-applications",
		"baseharbor_application":    applicationName,
		"baseharbor_environment":    environment,
		"baseharbor_source":         sourceName,
		"baseharbor_source_class":   string(observability.SourceApplication),
		"baseharbor_metrics_path":   path,
		"baseharbor_metrics_scheme": scheme,
	}
}

// writeApplicationTargetFile writes a single application-class metrics source to
// its own canonical application--<app>--<env>--<source>.json file in the
// baseharbor-applications job path, carrying the canonical application-class
// labels the application verification queries key on. It never touches a
// provider--<hash>.json file, so the app-class source leaves the provider file
// entirely, and it never writes the legacy unprefixed filename: registration
// and projection agree on exactly one canonical target file per identity.
func writeApplicationTargetFile(dir string, source observability.MetricsSource) error {
	name := appTargetFileName(source)
	if name == "" {
		return fmt.Errorf("metrics target for %q has no application filename", source.ID)
	}
	sourceName := appTargetSourceName(source)
	if sourceName == "" {
		return fmt.Errorf("metrics target for %q has no application source segment", source.ID)
	}
	target := targetGroup{
		Targets: []string{source.Target},
		Labels:  applicationTargetLabels(source.OwnerApplication, appTargetEnvironment(source), sourceName, metricsPathFor(source), source.Scheme),
	}
	data, err := json.MarshalIndent([]targetGroup{target}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		return err
	}
	return nil
}

// validateOwnedLegacyTargetFile proves that the legacy unprefixed
// <app>--<env>--<source>.json file written by the earlier registration writer
// is a duplicate of exactly this application/environment/source identity: a
// regular file whose parsed payload matches the expected legacy target group
// (single target, exact expected labels) byte-semantically. A missing legacy
// file is not an error (nothing to migrate). Any other state — symlink,
// directory, oversized, malformed, conflicting target or labels — fails closed
// so an ambiguous or foreign file is never removed or masked.
func validateOwnedLegacyTargetFile(dir, legacyName string, want targetGroup) error {
	path := filepath.Join(dir, legacyName)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("legacy Prometheus target %s is not a regular file; refusing an ambiguous application identity", legacyName)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(data) > maxLegacyTargetFileBytes {
		return fmt.Errorf("legacy Prometheus target %s exceeds the accepted size; refusing an ambiguous application identity", legacyName)
	}
	var groups []targetGroup
	if err := json.Unmarshal(data, &groups); err != nil {
		return fmt.Errorf("legacy Prometheus target %s is malformed; refusing to migrate an ambiguous application identity", legacyName)
	}
	if len(groups) != 1 || len(groups[0].Targets) != 1 || groups[0].Targets[0] != want.Targets[0] ||
		!reflect.DeepEqual(groups[0].Labels, want.Labels) {
		return fmt.Errorf("legacy Prometheus target %s does not match the owned %s/%s application identity payload; refusing to remove it",
			legacyName, want.Labels["baseharbor_application"], want.Labels["baseharbor_environment"])
	}
	return nil
}

// removeProvenLegacyTargetFile retires a legacy duplicate that
// validateOwnedLegacyTargetFile has already proven owned by this exact
// application/environment/source identity and whose canonical replacement is
// already in place. It removes only that one file; a missing file is not an
// error, which keeps migration idempotent across repeated registrations.
func removeProvenLegacyTargetFile(dir, legacyName string) error {
	if err := os.Remove(filepath.Join(dir, legacyName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove proven legacy Prometheus target %s: %w", legacyName, err)
	}
	return nil
}
