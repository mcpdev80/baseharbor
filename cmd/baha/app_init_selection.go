package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	repositoryinspect "github.com/mcpdev80/baseharbor/internal/repositoryinspect"
)

type guidedInitSelection struct {
	name                         string
	environment                  string
	workloadSource               *repositoryinspect.WorkloadSourceCandidate
	persistWorkloadSource        bool
	compose                      string
	workloadServices             []string
	workloadProtocols            map[string]string
	workloadPorts                []repositoryinspect.PortEvidence
	selected                     []bool
	sqlInstances                 []string
	cacheInstances               []string
	keyValueInstances            []string
	documentDatabaseInstances    []string
	messagingQueueInstances      []string
	messagingPubSubInstances     []string
	messagingStreamInstances     []string
	objectStorageBuckets         []string
	secretPolicies               []guidedSecretPolicy
	sqlManagementUI              bool
	cacheManagementUI            bool
	keyValueManagementUI         bool
	documentDatabaseManagementUI bool
	messagingManagementUI        bool
	objectStorageManagementUI    bool
	secretsManagementUI          bool
	identityManagementUI         bool
	observabilityManagementUI    bool
}

func collectGuidedInitSelection(reader *bufio.Reader, out io.Writer, d appProjectDetection) (guidedInitSelection, error) {
	var selection guidedInitSelection

	name, err := promptLine(reader, out, "Application name", d.Name)
	if err != nil {
		return selection, err
	}
	selection.name = slugifyAppName(name)
	if selection.name == "" {
		return selection, errors.New("application name cannot be empty")
	}

	environment, err := promptLine(reader, out, "Environment", "dev")
	if err != nil {
		return selection, err
	}
	selection.environment = slugifyAppName(environment)
	if selection.environment == "" {
		return selection, errors.New("environment cannot be empty")
	}

	selection.workloadSource, selection.persistWorkloadSource, selection.compose, selection.workloadServices, selection.workloadProtocols, selection.workloadPorts, err = guidedWorkloadSelection(reader, out, d)
	if err != nil {
		return selection, err
	}

	defaults := make([]bool, guidedCapabilityCount)
	defaults[guidedCapabilitySQL] = d.SQL
	defaults[guidedCapabilityCache] = d.Cache
	defaults[guidedCapabilityObjectStorage] = d.ObjectStorage
	defaults[guidedCapabilitySecrets] = len(d.SecretCandidates) > 0
	defaults[guidedCapabilityIdentity] = false
	defaults[guidedCapabilityMetrics] = d.Metrics
	defaults[guidedCapabilityOTLP] = d.OTLP && len(d.OTLPSignals) > 0
	defaults[guidedCapabilityLogs] = false
	// Purpose-bound preselect (0428-291 r3): exactly one positively identified
	// replaceable messaging queue (for example RabbitMQ) is preselected. Multiple
	// detections leave it deselected because the evidence does not identify which
	// instance the application intends to use.
	// Absent or ambiguous evidence leaves it deselected and optional; the
	// selection never broadens runtime.create grants.
	defaults[guidedCapabilityMessagingQueue] = len(d.MessagingQueueInstances) == 1
	selection.selected, err = promptCapabilityList(reader, out, defaults, len(selection.workloadServices) > 0)
	if err != nil {
		return selection, err
	}

	if selection.selected[guidedCapabilitySQL] {
		selection.sqlInstances, err = promptServiceInstances(reader, out, "PostgreSQL", d.SQLInstances)
		if err != nil {
			return selection, err
		}
	}
	if selection.selected[guidedCapabilityCache] {
		selection.cacheInstances, err = promptServiceInstances(reader, out, "Valkey / Redis cache", d.CacheInstances)
		if err != nil {
			return selection, err
		}
	}
	if selection.selected[guidedCapabilityDurableKeyValue] {
		selection.keyValueInstances, err = promptDurableKeyValueInstances(reader, out, selection.selected[guidedCapabilityCache], selection.cacheInstances)
		if err != nil {
			return selection, err
		}
	}
	if selection.selected[guidedCapabilityDocumentDatabase] {
		selection.documentDatabaseInstances, err = promptServiceInstances(reader, out, "MongoDB-compatible document database", nil)
		if err != nil {
			return selection, err
		}
	}
	if selection.selected[guidedCapabilityMessagingQueue] {
		if len(d.MessagingQueueInstances) == 1 {
			// A single positively detected instance can be safely preselected.
			fmt.Fprintf(out, "Detected messaging queue instance (for example RabbitMQ): %s (preselected)\n", strings.Join(d.MessagingQueueInstances, ", "))
		} else if len(d.MessagingQueueInstances) > 1 {
			fmt.Fprintf(out, "Multiple messaging queue instances detected (%s); none is preselected.\n", strings.Join(d.MessagingQueueInstances, ", "))
		}
		selection.messagingQueueInstances, err = promptMessagingQueueInstances(reader, out, d.MessagingQueueInstances)
		if err != nil {
			return selection, err
		}
	}
	if selection.selected[guidedCapabilityMessagingPubSub] {
		selection.messagingPubSubInstances, err = promptServiceInstances(reader, out, "Messaging pub/sub", nil)
		if err != nil {
			return selection, err
		}
	}
	if selection.selected[guidedCapabilityMessagingStream] {
		selection.messagingStreamInstances, err = promptServiceInstances(reader, out, "Messaging stream", nil)
		if err != nil {
			return selection, err
		}
	}
	if selection.selected[guidedCapabilityObjectStorage] {
		selection.objectStorageBuckets, err = promptServiceInstances(reader, out, "S3 buckets", nil)
		if err != nil {
			return selection, err
		}
		if len(selection.objectStorageBuckets) == 0 {
			selection.objectStorageBuckets = []string{"default"}
		}
	}
	if selection.selected[guidedCapabilitySecrets] {
		printManagedCredentialSummary(out, selection.selected, len(d.RuntimePermissions) > 0)
		var userSuppliedCandidates []string
		for _, candidate := range d.SecretCandidates {
			if _, hasManagedSource := d.SecretSourcePolicies[candidate]; !hasManagedSource {
				userSuppliedCandidates = append(userSuppliedCandidates, candidate)
			}
		}
		selection.secretPolicies, err = promptSecretPolicies(reader, out, userSuppliedCandidates, d.SecretSources)
		if err != nil {
			return selection, err
		}
		additional, err := promptLine(reader, out, "Additional application secret names (comma-separated, Enter for none)", "")
		if err != nil {
			return selection, err
		}
		for _, item := range strings.Split(additional, ",") {
			item = strings.TrimSpace(item)
			if item != "" {
				selection.secretPolicies = append(selection.secretPolicies, guidedSecretPolicy{Name: item, Required: true, Provision: "later"})
			}
		}
	}

	if appInitReaderIsRealTerminal(appInitInput) {
		if selection.selected[guidedCapabilitySQL] {
			selection.sqlManagementUI, err = promptOptionalYesNo(reader, out, "PostgreSQL management UI?", false)
			if err != nil {
				return selection, err
			}
		}
		if selection.selected[guidedCapabilityCache] {
			selection.cacheManagementUI, err = promptOptionalYesNo(reader, out, "Cache management UI?", false)
			if err != nil {
				return selection, err
			}
		}
		if selection.selected[guidedCapabilityDurableKeyValue] {
			selection.keyValueManagementUI, err = promptOptionalYesNo(reader, out, "Durable key-value management UI?", false)
			if err != nil {
				return selection, err
			}
		}
		if selection.selected[guidedCapabilityDocumentDatabase] {
			selection.documentDatabaseManagementUI, err = promptOptionalYesNo(reader, out, "Document database management UI?", false)
			if err != nil {
				return selection, err
			}
		}
		if selection.selected[guidedCapabilityMessagingQueue] || selection.selected[guidedCapabilityMessagingPubSub] || selection.selected[guidedCapabilityMessagingStream] {
			selection.messagingManagementUI, err = promptOptionalYesNo(reader, out, "Messaging management UI?", false)
			if err != nil {
				return selection, err
			}
		}
		if selection.selected[guidedCapabilityObjectStorage] {
			selection.objectStorageManagementUI, err = promptOptionalYesNo(reader, out, "Object storage management UI?", false)
			if err != nil {
				return selection, err
			}
		}
		if selection.selected[guidedCapabilitySecrets] {
			selection.secretsManagementUI, err = promptOptionalYesNo(reader, out, "Secrets management UI?", false)
			if err != nil {
				return selection, err
			}
		}
		if selection.selected[guidedCapabilityIdentity] {
			selection.identityManagementUI, err = promptOptionalYesNo(reader, out, "Identity management UI?", false)
			if err != nil {
				return selection, err
			}
		}
		if selection.selected[guidedCapabilityMetrics] {
			selection.observabilityManagementUI, err = promptOptionalYesNo(reader, out, "Observability management UI (Prometheus)?", false)
			if err != nil {
				return selection, err
			}
		}
	}
	return selection, nil
}

func guidedWorkloadSelection(reader *bufio.Reader, out io.Writer, d appProjectDetection) (*repositoryinspect.WorkloadSourceCandidate, bool, string, []string, map[string]string, []repositoryinspect.PortEvidence, error) {
	selected := d.SelectedWorkloadSource
	persist := false
	if selected == nil && len(d.WorkloadSourceCandidates) > 1 {
		fmt.Fprintln(out, "\nMultiple workload sources detected:")
		for i, candidate := range d.WorkloadSourceCandidates {
			fmt.Fprintf(out, "  %d. %-12s %s\n", i+1, candidate.Kind, candidate.Path)
		}
		choice, err := promptNumber(reader, out, "Workload source", 1, len(d.WorkloadSourceCandidates), 1)
		if err != nil {
			return nil, false, "", nil, nil, nil, err
		}
		chosen := d.WorkloadSourceCandidates[choice-1]
		selected = &chosen
		persist = true
	} else if selected == nil && len(d.WorkloadSourceCandidates) == 1 {
		chosen := d.WorkloadSourceCandidates[0]
		selected = &chosen
	}

	compose := d.Compose
	workloadServices := append([]string(nil), d.WorkloadServices...)
	ambiguousServices := append([]string(nil), d.AmbiguousServices...)
	ports := append([]repositoryinspect.PortEvidence(nil), d.Ports...)
	protocols := map[string]string{}

	if selected != nil {
		evidence, err := repositoryinspect.NormalizeRepositoryWorkloadSource(".", *selected)
		if err != nil {
			return nil, false, "", nil, nil, nil, err
		}
		workloadServices = nil
		ports = nil
		// An unresolved Compose service may still normalize to an empty
		// InfrastructureClass when its provider-like name is contradicted by
		// consumer evidence (for example "mongo-db" with a scraper image): the
		// analyzer marks it ambiguous, but only the explicit ambiguous-service
		// confirmation below may turn it into a workload. Never adopt it here.
		analysis := repositoryinspect.ComposeAnalysis{}
		if selected.Kind == repositoryinspect.WorkloadSourceCompose {
			compose = selected.Path
			var err error
			analysis, err = repositoryinspect.AnalyzeComposeFile(".", compose)
			if err != nil {
				return nil, false, "", nil, nil, nil, err
			}
			ambiguousServices = append([]string(nil), analysis.AmbiguousServices...)
		} else {
			compose = ""
			ambiguousServices = nil
		}
		ambiguousSet := map[string]struct{}{}
		for _, service := range ambiguousServices {
			ambiguousSet[repositoryinspect.NormalizeWorkloadComponentID(service)] = struct{}{}
		}
		for _, component := range evidence.Components {
			if component.InfrastructureClass != "" {
				continue
			}
			if _, ambiguous := ambiguousSet[component.ID]; ambiguous {
				continue
			}
			workloadServices = append(workloadServices, component.ID)
			for _, port := range component.Ports {
				ports = append(ports, repositoryinspect.PortEvidence{Path: selected.Path, Service: component.ID, Value: port})
			}
		}
		workloadServices = uniqueSorted(workloadServices)
		if selected.Kind == repositoryinspect.WorkloadSourceCompose {
			for service, protocol := range analysis.WorkloadProtocols {
				protocols[service] = protocol
			}
			ports = append([]repositoryinspect.PortEvidence(nil), analysis.Ports...)
		}
	}

	if len(ambiguousServices) > 0 {
		confirmedWorkload, err := promptAmbiguousComposeServices(reader, out, ambiguousServices)
		if err != nil {
			return nil, false, "", nil, nil, nil, err
		}
		// A confirmed ambiguous service is a raw Compose service name; carry
		// its logical component ID so the manifest workload binding matches
		// the normalized component identity.
		for _, service := range confirmedWorkload {
			workloadServices = append(workloadServices, repositoryinspect.NormalizeWorkloadComponentID(service))
		}
		workloadServices = uniqueSorted(workloadServices)
	}
	return selected, persist, compose, workloadServices, protocols, ports, nil
}

func buildGuidedInitManifest(reader *bufio.Reader, out io.Writer, d appProjectDetection, selection guidedInitSelection) (application.Manifest, error) {
	m := detectedApplicationManifest(
		selection.name,
		selection.environment,
		selection.selected[guidedCapabilitySQL],
		selection.selected[guidedCapabilityCache],
		selection.selected[guidedCapabilityObjectStorage],
		selection.selected[guidedCapabilitySecrets],
		selection.compose != "" && len(selection.workloadServices) > 0,
	)
	if len(selection.sqlInstances) > 0 {
		m = application.WithSQLInstances(m, selection.sqlInstances...)
	}
	if len(selection.cacheInstances) > 0 {
		m = application.WithCacheInstances(m, selection.cacheInstances...)
	}
	if selection.selected[guidedCapabilityDurableKeyValue] {
		m.Services.KeyValue = true
		if len(selection.keyValueInstances) > 0 {
			m = application.WithKeyValueInstances(m, selection.keyValueInstances...)
		}
	}
	if selection.selected[guidedCapabilityDocumentDatabase] {
		m.Services.DocumentDatabase = true
		if len(selection.documentDatabaseInstances) > 0 {
			m = application.WithDocumentDatabaseInstances(m, selection.documentDatabaseInstances...)
		}
	}
	if selection.selected[guidedCapabilityMessagingQueue] {
		m.Services.MessagingQueue = true
		if len(selection.messagingQueueInstances) > 0 {
			m = application.WithMessagingQueueInstances(m, selection.messagingQueueInstances...)
		}
	}
	if selection.selected[guidedCapabilityMessagingPubSub] {
		m.Services.MessagingPubSub = true
		if len(selection.messagingPubSubInstances) > 0 {
			m = application.WithMessagingPubSubInstances(m, selection.messagingPubSubInstances...)
		}
	}
	if selection.selected[guidedCapabilityMessagingStream] {
		m.Services.MessagingStream = true
		if len(selection.messagingStreamInstances) > 0 {
			m = application.WithMessagingStreamInstances(m, selection.messagingStreamInstances...)
		}
	}
	if len(selection.objectStorageBuckets) > 0 {
		m = application.WithObjectStorageBuckets(m, selection.objectStorageBuckets...)
	}
	if selection.selected[guidedCapabilityIdentity] {
		m = application.WithIdentity(m)
	}
	m.Services.SQLManagementUI = selection.sqlManagementUI
	m.Services.CacheManagementUI = selection.cacheManagementUI
	m.Services.KeyValueManagementUI = selection.keyValueManagementUI
	m.Services.DocumentDatabaseManagementUI = selection.documentDatabaseManagementUI
	m.Services.MessagingManagementUI = selection.messagingManagementUI
	m.Services.ObjectStorageManagementUI = selection.objectStorageManagementUI
	m.Services.SecretsManagementUI = selection.secretsManagementUI
	m.Services.IdentityManagementUI = selection.identityManagementUI
	m.Services.ObservabilityManagementUI = selection.observabilityManagementUI
	m = applyGuidedSecretPolicies(m, selection.secretPolicies)
	m = applyDetectedSecretSourcePolicies(m, d.SecretSourcePolicies)
	if len(selection.workloadServices) > 0 {
		m = application.WithWorkloadComponents(m, selection.workloadServices...)
		var exposureErr error
		m, exposureErr = addGuidedDetectedExposures(m, selection)
		if exposureErr != nil {
			return application.Manifest{}, exposureErr
		}
	}

	var err error
	m, err = addGuidedObservability(reader, out, d, selection, m)
	if err != nil {
		return application.Manifest{}, err
	}
	if len(d.RuntimePermissions) > 0 {
		var operations []string
		for _, ops := range d.RuntimePermissions {
			operations = append(operations, ops...)
		}
		services, err := runtimePermissionServices(reader, out, selection.workloadServices, operations)
		if err != nil {
			return application.Manifest{}, err
		}
		for capabilityID, ops := range d.RuntimePermissions {
			m = application.WithRuntimePermission(m, capabilityID, services, ops...)
		}
	}
	return m, nil
}

func addGuidedDetectedExposures(m application.Manifest, selection guidedInitSelection) (application.Manifest, error) {
	for _, service := range selection.workloadServices {
		protocol := strings.ToLower(strings.TrimSpace(selection.workloadProtocols[service]))
		if protocol == "" {
			continue
		}
		if protocol != "http" && protocol != "https" {
			return application.Manifest{}, fmt.Errorf("workload service %s declares unsupported protocol %q", service, protocol)
		}
		ports := map[int]struct{}{}
		for _, evidence := range selection.workloadPorts {
			if evidence.Service != service {
				continue
			}
			if port, ok := composeTargetPort(evidence.Value); ok {
				ports[port] = struct{}{}
			}
		}
		if len(ports) != 1 {
			return application.Manifest{}, usageError(
				fmt.Sprintf("workload service %s declares %s but its HTTP target port is ambiguous", service, protocol),
				"Declare one unambiguous target port for the service or add exposure.http explicitly.",
			)
		}
		var port int
		for value := range ports {
			port = value
		}
		name := slugifyAppName(service)
		if name == "" {
			return application.Manifest{}, fmt.Errorf("workload service %q cannot be converted to a stable exposure name", service)
		}
		m = application.WithHTTPExposure(m, name, service, port, protocol)
	}
	return m, nil
}

func addGuidedObservability(reader *bufio.Reader, out io.Writer, d appProjectDetection, selection guidedInitSelection, m application.Manifest) (application.Manifest, error) {
	if selection.selected[guidedCapabilityMetrics] {
		source, service, port, path, ok := detectedMetricsTarget(d, selection.workloadServices)
		if !ok {
			var err error
			service, port, path, err = promptMetricsTarget(reader, out, selection.workloadServices, d.MetricsPath)
			if err != nil {
				return application.Manifest{}, err
			}
		}
		m = application.WithMetricsSource(m, source, service, port, path)
	}
	if selection.selected[guidedCapabilityOTLP] {
		signals, err := promptOTLPSignals(reader, out, d.OTLPSignals)
		if err != nil {
			return application.Manifest{}, err
		}
		m = application.WithOTLPTelemetry(m, signals...)
	}
	if selection.selected[guidedCapabilityLogs] {
		m = application.WithLogsCollection(m, "application")
	}
	return m, nil
}
