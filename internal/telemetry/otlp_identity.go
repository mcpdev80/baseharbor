package telemetry

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/providertopology"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

// ManagedOTLPProviderName is the service-access provider this package reconciles.
const ManagedOTLPProviderName = "opentelemetry-collector"

// ManagedOTLSServerName is the one DNS identity the shared member certificate
// carries. It is both the container-reachable service name and the name the
// loopback reader verifies, so producer authentication and the verified endpoint
// contract stay a single decision instead of two drifting ones.
const ManagedOTLSServerName = "otel-collector"

// managedOTLPContainerPort is the single OTLP HTTP/protobuf receiver port every
// member listens on. The provider supports HTTP/protobuf only (no gRPC receiver
// is declared anywhere in this package or its contracts), so there is exactly
// one supported binding and no second port to expose.
const managedOTLPContainerPort = 4318

// managedOTLPGatewayService is the one Compose service name of the HA ingress
// gateway. Rotation stops and starts this exact service by name, so the name is
// declared once here instead of being repeated as a literal at every call site
// that would otherwise have to agree with the renderer.
const managedOTLPGatewayService = "otel-collector-access"

// managedOTLSPolicy is the ONE service-access policy the managed Collector is
// reconciled under. It is keyed by the application environment like every other
// provider, then states the two properties that are about the Collector itself
// rather than about the environment:
//
//   - it always terminates TLS and always verifies producers, so a single-member
//     installation and an HA member group present the same enrolled identity;
//   - its server name is the stable service name, so the name the Collector
//     presents, the name the reader verifies and the name in the certificate
//     SANs are one value instead of three drifting ones.
//
// The environment is NOT a knob for this posture. Resolve() keeps its contract
// (an environment is required, an explicit BASEHARBOR_SERVICE_AUTHENTICATION
// override still applies); this function only fixes what the managed Collector
// must always do on top of it.
func managedOTLSPolicy(environment string) (serviceaccess.Policy, error) {
	environment = strings.TrimSpace(environment)
	if environment == "" {
		environment = "dev"
	}
	policy, err := serviceaccess.Resolve(environment, ManagedOTLPProviderName, serviceaccess.AuthenticationMTLS)
	if err != nil {
		return serviceaccess.Policy{}, err
	}
	policy.AuthenticationRequired = true
	policy.Authentication = serviceaccess.AuthenticationMTLS
	policy.ServerName = ManagedOTLSServerName
	return policy, nil
}

// ManagedOTLPMembersDir is the one state directory holding the shared member
// PKI source and its container-readable runtime projection.
func ManagedOTLPMembersDir(providerDir string) string {
	return filepath.Join(providerDir, "members")
}

// managedOTLPCertificateNames declares the shared identity's SAN contract: the
// stable service name plus every member name that presents it. Declaring the
// member names keeps one certificate valid for the whole retained topology
// instead of minting a divergent per-member identity.
//
// The member names are the ones the Compose renderer actually emits, so the
// certificate covers the containers that present it. Using the service-access
// provider name here instead would mint SANs for names no container answers to.
func managedOTLPCertificateNames(members int) []string {
	names := []string{ManagedOTLSServerName}
	return append(names, providertopology.Names(ProviderService, members)...)
}

// managedOTLPServiceAccessDir is the protected source tree of the shared member
// identity; its sibling runtime/ is the projection the Collector mounts.
func managedOTLPServiceAccessDir(providerDir string) string {
	return filepath.Join(ManagedOTLPMembersDir(providerDir), "service-access")
}

// managedOTLPPKIDir is the authoritative member PKI source directory.
func managedOTLPPKIDir(providerDir string) string {
	return filepath.Join(managedOTLPServiceAccessDir(providerDir), "pki")
}

// ManagedOTLPRuntimeDir is the projection the Collector members mount read-only
// at /run/baseharbor/tls. Renderers must emit exactly this path so the mounted
// bytes and the projected bytes cannot drift apart.
func ManagedOTLPRuntimeDir() string {
	return "./members/service-access/runtime"
}

// ManagedOTLPCertificatePath names one projected member certificate inside the
// mounted runtime directory. It is the single spelling both the Compose renderer
// and the retirement inventory use.
func ManagedOTLPCertificatePath(name string) string {
	return filepath.ToSlash(filepath.Join(ManagedOTLPRuntimeDir(), name))
}
func managedOTLSTLSMaterial(environment string, files ProviderFiles) (serviceaccess.Policy, serviceaccess.TLSMaterial, error) {
	policy, err := managedOTLSPolicy(environment)
	if err != nil {
		return serviceaccess.Policy{}, serviceaccess.TLSMaterial{}, err
	}
	material, err := serviceaccess.ExistingTLSMaterial(policy, managedOTLPPKIDir(files.Dir))
	if err != nil {
		return serviceaccess.Policy{}, serviceaccess.TLSMaterial{},
			fmt.Errorf("load OpenTelemetry Collector service access identity: %w", err)
	}
	return policy, material, nil
}

func managedOTLPHTTPClient(environment string, files ProviderFiles) (*http.Client, error) {
	policy, material, err := managedOTLSTLSMaterial(environment, files)
	if err != nil {
		return nil, err
	}
	client, err := serviceaccess.NewHTTPClientForPolicy(material, policy)
	if err != nil {
		return nil, err
	}
	return withOTelHostHeader(client, policy.ServerName), nil
}

type otelHostHeaderTransport struct {
	base http.RoundTripper
	host string
}

func (t otelHostHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Host = t.host
	return t.base.RoundTrip(clone)
}

func withOTelHostHeader(client *http.Client, host string) *http.Client {
	if client == nil || strings.TrimSpace(host) == "" {
		return client
	}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	copyClient := *client
	copyClient.Transport = otelHostHeaderTransport{base: base, host: host}
	return &copyClient
}

// managedOTLPGatewayDir is the protected state tree of the gateway identity.
// The gateway is NOT a member: it terminates the published ingress and holds its
// own certificate. Reconciling it under the member tree (the defect this card
// fixes) made EnsureHTTPGateway rewrite the SAME members/service-access/pki the
// member identity lives in, with the gateway's SAN set — the member certificate
// was overwritten on every HA reconcile and its member SANs were lost.
// Following the Develop design already used by Prometheus, the gateway owns its
// own tree directly under the provider root, beside members/.
func managedOTLPGatewayDir(providerDir string) string {
	return filepath.Join(providerDir, "service-access")
}

// managedOTLPGatewayPKIDir is the authoritative gateway PKI source directory.
func managedOTLPGatewayPKIDir(providerDir string) string {
	return filepath.Join(managedOTLPGatewayDir(providerDir), "pki")
}

// ensureHAComposeWithGateway creates the gateway PKI/Caddyfile and renders
// the HA compose YAML. The spec is shared between EnsureHTTPGateway and the
// compose renderer so they cannot drift.
func ensureHAComposeWithGateway(ctx context.Context, issuer serviceaccess.Issuer, memberPolicy serviceaccess.Policy, memberTLS serviceaccess.NativeTLSFiles, files ProviderFiles, traceNetwork string, members int, requireClientCertificate bool) (string, error) {
	gatewayPolicy := memberPolicy
	gatewayPolicy.ServerName = ManagedOTLSServerName
	gatewaySpec := serviceaccess.HTTPGatewaySpec{
		ServiceName:               managedOTLPGatewayService,
		Upstreams:                 collectorUpstreams(members),
		PublishedPortEnv:          "BASEHARBOR_OTLP_PORT",
		ContainerPort:             managedOTLPContainerPort,
		Networks:                  []string{"telemetry"},
		NetworkAliases:            []string{ManagedOTLSServerName},
		RequireClient:             requireClientCertificate,
		UpstreamTrustFile:         memberTLS.Material.CA,
		UpstreamServerName:        ManagedOTLSServerName,
		UpstreamClientCertificate: memberTLS.Material.ClientCertificate,
		UpstreamClientKey:         memberTLS.Material.ClientKey,
	}
	// The gateway reconciles under its OWN state tree (files.Dir), never under
	// the member tree, so its certificate and its pki/ cannot replace the member
	// identity minted by EnsureNativeTLS.
	gatewayFiles, err := serviceaccess.EnsureHTTPGateway(ctx, issuer, gatewayPolicy, files.Dir, gatewaySpec)
	if err != nil {
		return "", fmt.Errorf("create HA OTLP gateway: %w", err)
	}
	gatewayFiles.ProviderDir = files.Dir
	return providerComposeYAMLWithTraceNetworkAndNativeTLSAndGateway(traceNetwork, memberTLS, gatewayFiles, files.Network, members, gatewaySpec), nil
}
