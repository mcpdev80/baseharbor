package metrics

import (
	"errors"
	"fmt"
	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ProviderRetentionFlag is the explicit Prometheus time-series database
// retention setting BaseHarbor renders for every managed Prometheus member.
// The 15-day window is the fixed product retention contract; keeping it a
// named constant lets the renderer and the native acceptance proof agree on
// the exact effective value.
const ProviderRetentionFlag = "--storage.tsdb.retention.time=15d"

func PublishNetworkName(project string) string {
	project = strings.TrimSpace(project)
	if project == "" {
		project = "baseharbor-metrics"
	}
	return project + "-prometheus-publish"
}

// ProviderEndpoint returns the Prometheus management endpoint of the
// materialized provider files.
//
// The host form (with a port) is what a process on the TARGET HOST (the baha
// CLI verify path, which carries the service-access mTLS identity) reaches the
// gateway publish at: loopback is correct there because the publish binding is
// "127.0.0.1:${BASEHARBOR_PROMETHEUS_PORT}" on the host.
//
// The bare service form (no port) is the in-network DNS name every consumer
// INSIDE the managed networks uses — a container cannot route the host's
// loopback, and the port is fixed at 9090 inside the network regardless of the
// host publish. Consumers that resolve this form (the Perses datasource proxy,
// 0428-083) pair it with their own TLS trust anchor.
func ProviderEndpoint(files ProviderFiles) (string, error) {
	data, err := os.ReadFile(files.Env)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && key == "BASEHARBOR_PROMETHEUS_PORT" {
			port, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || port < 1 || port > 65535 {
				return "", errors.New("invalid Prometheus port")
			}
			return "https://127.0.0.1:" + strconv.Itoa(port), nil
		}
	}
	return "", errors.New("Prometheus port is not materialized")
}

// ProviderNetworkEndpoint returns the in-network HTTPS endpoint of the
// materialized Prometheus management gateway (card 0428-083): the service DNS
// name of the gateway alias the provider render registers
// (prometheusHAAccessSpec NetworkAliases -> serviceaccess
// HTTPGatewayComposeService, prometheus_files.go:551). It carries NO port: the
// gateway listens on its container port 9090 inside every managed network it
// joins, so no host port allocation is read and endpoint rotation never
// touches in-network consumers. Consumers reach the SAME access boundary here
// that the host-form ProviderEndpoint names on the host.
func ProviderNetworkEndpoint() string {
	return "https://" + ProviderNetworkEndpointHost
}

// ProviderNetworkEndpointHost is the DNS name ProviderNetworkEndpoint names
// (the Prometheus gateway service alias inside the managed networks).
const ProviderNetworkEndpointHost = "prometheus"

type targetGroup struct {
	Targets []string          `json:"targets"`
	Labels  map[string]string `json:"labels"`
}

func targetFilePrefix(m application.Manifest) string {
	return m.Name + "--" + m.Environment + "--"
}

// targetFileName is the single canonical application-class Prometheus target
// filename: application--<app>--<env>--<source>.json. The application-- prefix
// is structurally disjoint from the provider target family
// ("provider--"/"provider-secure--"). Registration
// (runtimePrometheusRealization.RegisterTarget), registry projection
// (syncProviderTargets/writeApplicationTargetFile), the desired-set/prune
// reconciliation (DesiredTargetFiles, pruneApplicationTargetsFromFiles), the
// legacy migration and the baseharbor-applications file-SD selector all derive
// the application-class identity through this one function, so repeated
// registration/projection converge on exactly one canonical target file per
// application/environment/source.
func targetFileName(m application.Manifest, source string) string {
	return applicationTargetPrefix + targetFilePrefix(m) + source + ".json"
}

func providerComposeYAML(placement Placement, registrations []sourceRegistration) string {
	return providerComposeYAMLWithProviderNetworks(placement, registrations, nil, false)
}

func providerComposeYAMLWithProviderNetworks(placement Placement, registrations []sourceRegistration, providerNetworks []string, hasRuntimeCA bool) string {
	access := serviceaccess.HTTPGatewayFiles{
		Caddyfile: "./service-access/Caddyfile",
		Material: serviceaccess.TLSMaterial{
			CA:                "./service-access/runtime/ca.pem",
			ServerCertificate: "./service-access/runtime/server.pem",
			ServerKey:         "./service-access/runtime/server-key.pem",
		},
	}
	return providerComposeYAMLWithProviderNetworksAndAccess(placement, registrations, providerNetworks, hasRuntimeCA, false, access)
}

func providerComposeYAMLWithProviderNetworksAndAccess(placement Placement, registrations []sourceRegistration, providerNetworks []string, hasRuntimeCA, hasProviderSecurity bool, access serviceaccess.HTTPGatewayFiles, providerSources ...[]observability.MetricsSource) string {
	return providerComposeYAMLWithLifecycle(placement, registrations, providerNetworks, hasRuntimeCA, hasProviderSecurity, access,
		access.HealthAuthorizationEnv == "BASEHARBOR_PROMETHEUS_HEALTH_AUTHORIZATION", providerSources...)
}

func providerComposeYAMLWithLifecycle(placement Placement, registrations []sourceRegistration, providerNetworks []string, hasRuntimeCA, hasProviderSecurity bool, access serviceaccess.HTTPGatewayFiles, httpLifecycle bool, providerSources ...[]observability.MetricsSource) string {
	registrations = append([]sourceRegistration(nil), registrations...)
	sort.Slice(registrations, func(i, j int) bool {
		if registrations[i].Application != registrations[j].Application {
			return registrations[i].Application < registrations[j].Application
		}
		return registrations[i].Environment < registrations[j].Environment
	})

	securityFiles := map[string]struct{}{}
	if hasProviderSecurity && len(providerSources) > 0 {
		for _, source := range providerSources[0] {
			if !source.Security.TLSRequired {
				continue
			}
			token := providerSourceToken(source.ID)
			securityFiles[token+"-ca.pem"] = struct{}{}
			if source.Security.ClientCertificate != "" {
				securityFiles[token+"-client.pem"] = struct{}{}
				securityFiles[token+"-client-key.pem"] = struct{}{}
			}
		}
	}

	var b strings.Builder
	b.WriteString("services:\n")
	renderMember := func(name, dataVolume string) {
		fmt.Fprintf(&b, "  %s:\n", name)
		fmt.Fprintf(&b, "    image: %s\n", ProviderImage)
		b.WriteString("    restart: unless-stopped\n")
		b.WriteString("    read_only: true\n")
		b.WriteString("    command:\n")
		b.WriteString("      - --config.file=/etc/prometheus/prometheus.yml\n")
		b.WriteString("      - --storage.tsdb.path=/prometheus\n")
		fmt.Fprintf(&b, "      - %s\n", ProviderRetentionFlag)
		if httpLifecycle {
			b.WriteString("      - --web.enable-lifecycle\n")
		}
		b.WriteString("      - --web.config.file=/etc/prometheus/web-config.yml\n")
		b.WriteString("    volumes:\n")
		b.WriteString("      - ./prometheus.yml:/etc/prometheus/prometheus.yml:ro\n")
		b.WriteString("      - ./rules:/etc/prometheus/rules:ro\n")
		b.WriteString("      - ./targets:/etc/prometheus/targets:ro\n")
		b.WriteString("      - ./web-config.yml:/etc/prometheus/web-config.yml:ro\n")
		b.WriteString("      - ./members/service-access/runtime:/run/baseharbor/tls:ro\n")
		if hasRuntimeCA {
			b.WriteString("      - ./baseharbor-runtime-ca.pem:/etc/prometheus/baseharbor-runtime-ca.pem:ro\n")
		}
		if hasProviderSecurity {
			if len(securityFiles) == 0 {
				b.WriteString("      - ./provider-security:/etc/prometheus/provider-security:ro\n")
			} else {
				names := make([]string, 0, len(securityFiles))
				for file := range securityFiles {
					names = append(names, file)
				}
				sort.Strings(names)
				for _, file := range names {
					fmt.Fprintf(&b, "      - %s\n", strconv.Quote("./provider-security/"+file+":/etc/prometheus/provider-security/"+file+":ro"))
				}
			}
		}
		fmt.Fprintf(&b, "      - %s:/prometheus\n", dataVolume)
		for i, registration := range registrations {
			if registration.RuntimeVolume != "" {
				fmt.Fprintf(&b, "      - runtime-targets-%d:/etc/prometheus/runtime-targets/%d:ro\n", i, i)
			}
		}
		b.WriteString("    tmpfs:\n      - /tmp\n")
		b.WriteString("    cap_drop:\n      - ALL\n")
		b.WriteString("    security_opt:\n      - no-new-privileges:true\n")
		b.WriteString("    networks:\n      access: {}\n")
		for i, registration := range registrations {
			if registration.Network != "" {
				fmt.Fprintf(&b, "      %s: {}\n", prometheusNetworkKey(registration, i))
			}
		}
		for i := range providerNetworks {
			fmt.Fprintf(&b, "      provider-%d: {}\n", i)
		}
	}
	members := placement.Members
	if members < 1 {
		members = 1
	}
	for n := 1; n <= members; n++ {
		renderMember(fmt.Sprintf("prometheus-%d", n), fmt.Sprintf("prometheus-data-%d", n))
	}

	accessSpec := prometheusHAAccessSpec(filepath.Join(placement.Dir, "members", "service-access", "runtime", "ca.pem"), members)
	if placement.Scope == capability.ScopeApplication {
		accessSpec.ServiceName = "baseharbor-internal-prometheus-access"
	}
	b.WriteString(serviceaccess.HTTPGatewayComposeService(access, accessSpec))

	b.WriteString("\nnetworks:\n")
	b.WriteString("  access:\n    internal: true\n")
	fmt.Fprintf(&b, "  publish:\n    name: %s\n", strconv.Quote(PublishNetworkName(placement.Project)))
	for i, registration := range registrations {
		if registration.Network != "" {
			fmt.Fprintf(&b, "  %s:\n    name: %s\n", prometheusNetworkKey(registration, i), strconv.Quote(registration.Network))
		}
	}
	for i, network := range providerNetworks {
		fmt.Fprintf(&b, "  provider-%d:\n    external: true\n    name: %s\n", i, strconv.Quote(network))
	}

	b.WriteString("\nvolumes:\n")
	fmt.Fprintf(&b, "  prometheus-data-1:\n    name: %s\n", strconv.Quote(placement.Volume))
	for n := 2; n <= members; n++ {
		fmt.Fprintf(&b, "  prometheus-data-%d:\n    name: %s\n", n, strconv.Quote(fmt.Sprintf("%s-replica-%d", placement.Volume, n)))
	}
	for i, registration := range registrations {
		if registration.RuntimeVolume != "" {
			fmt.Fprintf(&b, "  runtime-targets-%d:\n    external: true\n    name: %s\n", i, strconv.Quote(registration.RuntimeVolume))
		}
	}
	return b.String()
}

func prometheusConfig(registrations []sourceRegistration, hasRuntimeCA bool, providerSources ...[]observability.MetricsSource) string {
	var b strings.Builder
	b.WriteString(`global:
  scrape_interval: 5s
  scrape_timeout: 4s

  evaluation_interval: 5s

rule_files:
  - /etc/prometheus/rules/*.yml

scrape_configs:
  - job_name: baseharbor-applications
    file_sd_configs:
      - files:
          - /etc/prometheus/targets/application--*.json
`)
	for i, registration := range registrations {
		if registration.RuntimeVolume == "" {
			continue
		}
		fmt.Fprintf(&b, "          - /etc/prometheus/runtime-targets/%d/*.json\n", i)
	}
	b.WriteString(`        refresh_interval: 2s
`)
	if hasRuntimeCA {
		b.WriteString(`    tls_config:
      ca_file: /etc/prometheus/baseharbor-runtime-ca.pem
`)
	}
	b.WriteString(`    relabel_configs:
      - source_labels: [baseharbor_metrics_path]
        target_label: __metrics_path__
      - source_labels: [baseharbor_metrics_scheme]
        target_label: __scheme__
      - action: labeldrop
        regex: baseharbor_metrics_(path|scheme)

  - job_name: baseharbor-providers
    file_sd_configs:
      - files:
          - /etc/prometheus/targets/provider--*.json
        refresh_interval: 2s
    relabel_configs:
      - source_labels: [baseharbor_metrics_path]
        target_label: __metrics_path__
      - action: labeldrop
        regex: baseharbor_metrics_path
`)
	if len(providerSources) > 0 {
		for _, source := range providerSources[0] {
			if !source.Security.TLSRequired {
				continue
			}
			token := providerSourceToken(source.ID)
			fmt.Fprintf(&b, "\n  - job_name: baseharbor-provider-secure-%s\n", token)
			b.WriteString("    scheme: https\n")
			fmt.Fprintf(&b, "    metrics_path: %s\n", strconv.Quote(source.Path))
			b.WriteString("    file_sd_configs:\n")
			b.WriteString("      - files:\n")
			fmt.Fprintf(&b, "          - /etc/prometheus/targets/%s\n", providerTargetFileName(source))
			b.WriteString("        refresh_interval: 2s\n")
			b.WriteString("    tls_config:\n")
			fmt.Fprintf(&b, "      ca_file: /etc/prometheus/provider-security/%s-ca.pem\n", token)
			if source.Security.ClientCertificate != "" {
				fmt.Fprintf(&b, "      cert_file: /etc/prometheus/provider-security/%s-client.pem\n", token)
				fmt.Fprintf(&b, "      key_file: /etc/prometheus/provider-security/%s-client-key.pem\n", token)
			}
			if strings.TrimSpace(source.Security.ServerName) != "" {
				fmt.Fprintf(&b, "      server_name: %s\n", strconv.Quote(source.Security.ServerName))
			}
		}
	}
	return b.String()
}
