package metrics

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mcpdev80/baseharbor/internal/observability"
)

// writeApplicationTargetFile writes a single application-class metrics source to
// its own application--<app>--<env>--<source>.json file in the baseharbor-
// applications job path, carrying the baseharbor_application/environment/source
// labels the application verification query keys on. It never touches a
// provider--<hash>.json file, so the app-class source leaves the provider file
// entirely.
func writeApplicationTargetFile(dir string, source observability.MetricsSource) error {
	name := appTargetFileName(source)
	if name == "" {
		return fmt.Errorf("metrics target for %q has no application filename", source.ID)
	}
	target := targetGroup{
		Targets: []string{source.Target},
		Labels: map[string]string{
			"job":                       "baseharbor-applications",
			"baseharbor_application":    source.OwnerApplication,
			"baseharbor_environment":    appTargetEnvironment(source),
			"baseharbor_source":         source.ID,
			"baseharbor_source_class":   string(source.Class),
			"baseharbor_metrics_path":   metricsPathFor(source),
			"baseharbor_metrics_scheme": source.Scheme,
		},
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
