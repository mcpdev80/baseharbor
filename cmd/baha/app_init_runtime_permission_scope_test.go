package main

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
)

// TestQuickRuntimePermissionScopesToObservedConsumer asserts least privilege at
// the detection→grant boundary: when object storage is detected and exactly ONE
// workload service actually references the S3 runtime API, the inferred
// runtime.create grant must be scoped to that observed service only — never
// spread across all workload services by default.
//
// Candidate (green): the single observed consumer keeps runtime.create and no
// unrelated service inherits it.
func TestQuickRuntimePermissionScopesToObservedConsumer(t *testing.T) {
	root := t.TempDir()
	mustWriteWizardTestFile(t, filepath.Join(root, "compose.yaml"), `services:
  api:
    image: example/api
    environment:
      - AWS_S3_BUCKET=tokens
`)
	// A source that creates S3 buckets at runtime lives in the api module only.
	mustWriteWizardTestFile(t, filepath.Join(root, "api.go"), `package main
func provision(client *S3Client) { client.CreateBucket("tokens") }
`)
	withWizardTestDir(t, root)

	d, err := detectAppProject(root)
	if err != nil {
		t.Fatalf("detectAppProject: %v", err)
	}

	if _, ok := d.RuntimePermissions["object-storage.s3/v1"]; !ok {
		t.Fatalf("expected runtime.create inference for object-storage.s3/v1: %#v", d.RuntimePermissions)
	}

	m, err := manifestFromDetectedProject(d, true)
	if err != nil {
		t.Fatalf("manifestFromDetectedProject: %v", err)
	}

	if !application.HasRuntimeCapabilityPermission(m, "object-storage.s3/v1") {
		t.Fatalf("expected object-storage.s3/v1 runtime grant")
	}

	// Least privilege: with a single observed workload, runtime.create must be
	// granted to that observed service only.
	var grantedServices []string
	for _, p := range m.Runtime.Permissions {
		if p.Capability != "object-storage.s3/v1" {
			continue
		}
		for _, op := range p.Operations {
			if op == "runtime.create" {
				grantedServices = append(grantedServices, p.Services...)
			}
		}
	}
	if strings.Join(grantedServices, ",") != "api" {
		t.Fatalf("runtime.create must be scoped to the single observed service [api], got %v:\n%s", grantedServices, marshalManifest(m))
	}

	// The observed consumer (api) keeps runtime.create.
	if !application.RuntimePermissionFor(m, "object-storage.s3/v1", "runtime.create") {
		t.Fatalf("runtime.create missing for observed consumer:\n%s", marshalManifest(m))
	}
}

// TestGuidedRuntimePermissionRequiresAffirmativeSingleServiceSelection keeps
// runtime.create fail-closed until the user explicitly names one workload.
func TestGuidedRuntimePermissionRequiresAffirmativeSingleServiceSelection(t *testing.T) {
	root := t.TempDir()
	mustWriteWizardTestFile(t, filepath.Join(root, "compose.yaml"), `services:
  api:
    image: example/api
    environment:
      - AWS_S3_BUCKET=tokens
  worker:
    image: example/worker
`)
	mustWriteWizardTestFile(t, filepath.Join(root, "api.go"), `package main
func provision(client *S3Client) { client.CreateBucket("tokens") }
`)
	withWizardTestDir(t, root)

	d, err := detectAppProject(root)
	if err != nil {
		t.Fatalf("detectAppProject: %v", err)
	}
	if _, ok := d.RuntimePermissions["object-storage.s3/v1"]; !ok {
		t.Fatalf("expected runtime.create inference for object-storage.s3/v1")
	}

	if got := strings.Join(uniqueSorted(d.WorkloadServices), ","); got != "api,worker" || len(d.AmbiguousServices) != 0 {
		t.Fatalf("fixture needs exactly two unambiguous workload services, got %q with ambiguous services %v", got, d.AmbiguousServices)
	}
	// The default-only quick path cannot attribute runtime.create across
	// multiple workloads.
	if _, err := manifestFromDetectedProject(d, true); err == nil || !strings.Contains(err.Error(), "workload service scope is ambiguous") {
		t.Fatalf("quick init must remain fail-closed for multiple workloads, got %v", err)
	}

	// Guided selection confirms all ordinary defaults, but leaves the required
	// runtime.create consumer unanswered. It must not create a grant.
	reader := bufio.NewReader(strings.NewReader(strings.Repeat("\n", 80)))
	selection, err := collectGuidedInitSelection(reader, &noopWriter{}, d)
	if err != nil {
		t.Fatalf("collectGuidedInitSelection: %v", err)
	}
	if got := strings.Join(uniqueSorted(selection.workloadServices), ","); got != "api,worker" {
		t.Fatalf("guided defaults must keep both workload services until permission attribution, got %q", got)
	}
	var prompt bytes.Buffer
	noAuthorization := bufio.NewReader(strings.NewReader("\n")) // blank required service
	if m, err := buildGuidedInitManifest(noAuthorization, &prompt, d, selection); err == nil {
		t.Fatalf("guided init granted runtime.create without an affirmative service choice:\n%s", marshalManifest(m))
	} else if !strings.Contains(err.Error(), "explicit selection of exactly one workload service") {
		t.Fatalf("expected an explicit single-service authorization error, got: %v", err)
	}

	// An affirmative one-service choice creates exactly that grant and no
	// permission for the other workload.
	chosen := "worker"
	choice := 0
	for i, service := range uniqueSorted(d.WorkloadServices) {
		if service == chosen {
			choice = i + 1
			break
		}
	}
	if choice == 0 {
		t.Fatalf("fixture does not contain workload service %q: %v", chosen, d.WorkloadServices)
	}
	prompt.Reset()
	authorization := bufio.NewReader(strings.NewReader(strconv.Itoa(choice) + "\n"))
	m, err := buildGuidedInitManifest(authorization, &prompt, d, selection)
	if err != nil {
		t.Fatalf("guided init with explicit service authorization: %v", err)
	}
	var granted []string
	for _, permission := range m.Runtime.Permissions {
		if permission.Capability == "object-storage.s3/v1" {
			for _, operation := range permission.Operations {
				if operation == "runtime.create" {
					granted = append(granted, permission.Services...)
				}
			}
		}
	}
	if strings.Join(uniqueSorted(granted), ",") != chosen {
		t.Fatalf("runtime.create must be granted only to the explicitly selected %q service, got %v:\n%s", chosen, granted, marshalManifest(m))
	}
	if !strings.Contains(prompt.String(), "explicit single-service authorization") || !strings.Contains(prompt.String(), "Authorized workload service number (required; no default)") {
		t.Fatalf("guided prompt did not request an affirmative service choice: %s", prompt.String())
	}
}

// TestRuntimePermissionRequiresAttribution pins the attribution selector.
func TestRuntimePermissionRequiresAttribution(t *testing.T) {
	cases := []struct {
		name   string
		ops    []string
		attrib bool
	}{
		{"none", nil, false},
		{"runtime.get only", []string{"runtime.get", "runtime.delete"}, false},
		{"runtime.create present", []string{"runtime.create", "runtime.get"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := runtimePermissionRequiresAttribution(tc.ops); got != tc.attrib {
				t.Fatalf("runtimePermissionRequiresAttribution(%v) = %t, want %t", tc.ops, got, tc.attrib)
			}
		})
	}
}

func marshalManifest(m application.Manifest) string {
	return m.YAML()
}

// TestMessagingQueuePreselectedWhenPositiveDetection asserts the 0428-291 contract:
// a positively identified (detected) messaging queue such as RabbitMQ is
// preselected as the guided-prompt default with its detected instance name.
// Candidate (green): the single detected messaging queue instance is the default.
func TestMessagingQueuePreselectedWhenPositiveDetection(t *testing.T) {
	root := t.TempDir()
	// RabbitMQ compose service: classified as infrastructure messaging.
	mustWriteWizardTestFile(t, filepath.Join(root, "compose.yaml"), `services:
  api:
    image: example/api
  rabbitmq:
    image: rabbitmq:3
`)
	withWizardTestDir(t, root)

	d, err := detectAppProject(root)
	if err != nil {
		t.Fatalf("detectAppProject: %v", err)
	}

	if len(d.MessagingQueueInstances) != 1 {
		t.Fatalf("positive preselection counterprobe requires exactly one detected queue, got %#v", d.MessagingQueueInstances)
	}

	// The guided prompt shows the detected name as its default; typing it
	// accepts the preselection (matching SQL/cache). Newlines cover the name
	// and environment prompts; "5" selects the Messaging Queue capability
	// (number 5); the detected name "rabbitmq" accepts the preselection.
	reader := bufio.NewReader(strings.NewReader("\n\n5\nrabbitmq\n"))
	selection, err := collectGuidedInitSelection(reader, &noopWriter{}, d)
	if err != nil {
		t.Fatalf("collectGuidedInitSelection: %v", err)
	}
	if strings.Join(selection.messagingQueueInstances, ",") != strings.Join(uniqueSorted(d.MessagingQueueInstances), ",") {
		t.Fatalf("messaging queue not preselected to the detected instance:\n got %v\nwant %v",
			selection.messagingQueueInstances, d.MessagingQueueInstances)
	}
}

// TestMessagingQueueStaysOptionalWhenAmbiguous asserts the contract's failure
// mode: when detection is not positively identified, no instance name is
// preselected and the prompt stays optional (Enter yields no default).
func TestMessagingQueueStaysOptionalWhenAmbiguous(t *testing.T) {
	root := t.TempDir()
	// A source that only suggests a binding (no detected messaging queue) keeps
	// the messaging queue optional and un-preselected.
	mustWriteWizardTestFile(t, filepath.Join(root, "compose.yaml"), `services:
  api:
    image: example/api
`)
	mustWriteWizardTestFile(t, filepath.Join(root, "go.mod"), `module example

require amqp091-go v1.0.0
`)
	withWizardTestDir(t, root)

	d, err := detectAppProject(root)
	if err != nil {
		t.Fatalf("detectAppProject: %v", err)
	}

	// No positive (detected) messaging queue with a concrete name: the
	// preselection stays empty and the selection is optional.
	if len(d.MessagingQueueInstances) > 0 {
		t.Fatalf("messaging queue instances should stay optional without positive detection, got %v", d.MessagingQueueInstances)
	}

	reader := bufio.NewReader(strings.NewReader("\n\n\n"))
	selection, err := collectGuidedInitSelection(reader, &noopWriter{}, d)
	if err != nil {
		t.Fatalf("collectGuidedInitSelection without queue detection: %v", err)
	}
	if selection.selected[guidedCapabilityMessagingQueue] {
		t.Fatal("guided init must leave messaging queue capability disabled when no queue was detected")
	}
	if len(selection.messagingQueueInstances) != 0 {
		t.Fatalf("guided init must leave queue instances empty when no queue was detected, got %v", selection.messagingQueueInstances)
	}
}

// noopWriter discards output for the guided-manifest probe.
type noopWriter struct{}

// TestMessagingQueuePreselectIsRedFirstOnBaseline asserts the 0428-291
// red-first contract: this preselect regression must fail against the
// unfixed guided path, where a positively identified RabbitMQ is never
// preselected. The test asserts the detected instance is preselected; on the
// pre-fix code the preselection is empty and the assertion fails. It is
// CI-runnable (no external fixture), so the red baseline is proven through the
// hosted check, not a local run.
func TestMessagingQueuePreselectIsRedFirstOnBaseline(t *testing.T) {
	root := t.TempDir()
	// RabbitMQ compose service: classified as infrastructure messaging.
	mustWriteWizardTestFile(t, filepath.Join(root, "compose.yaml"), `services:
  api:
    image: example/api
  rabbitmq:
    image: rabbitmq:3
`)
	withWizardTestDir(t, root)

	d, err := detectAppProject(root)
	if err != nil {
		t.Fatalf("detectAppProject: %v", err)
	}
	// Positive detection supplies the instance name; the unfixed guided path
	// hardcodes the messaging-queue default to none, so this assertion fails on
	// the pre-fix baseline and passes only after the preselect fix.
	if len(d.MessagingQueueInstances) == 0 {
		t.Fatalf("positively identified messaging queue must be preselected (red-first baseline fails here)")
	}

	// "5" selects the Messaging Queue capability (number 5). The two leading
	// newlines accept the application name and environment defaults; typing the
	// detected instance name confirms the preselected default (confirming via
	// Enter would yield no instances, so the detected name is echoed here).
	reader := bufio.NewReader(strings.NewReader("\n\n5\nrabbitmq\n"))
	selection, err := collectGuidedInitSelection(reader, &noopWriter{}, d)
	if err != nil {
		t.Fatalf("collectGuidedInitSelection: %v", err)
	}
	if strings.Join(selection.messagingQueueInstances, ",") != strings.Join(uniqueSorted(d.MessagingQueueInstances), ",") {
		t.Fatalf("messaging queue must be preselected to the detected instance on the candidate path:\n got %v\nwant %v",
			selection.messagingQueueInstances, d.MessagingQueueInstances)
	}
}

// TestMessagingQueuePreselectsOnDefaultNoManualEntry asserts the 0428-291
// WIRKPFAED contract: a positively identified (detected) messaging queue such
// as RabbitMQ is preselected through the guided defaults WITHOUT any manual
// entry of the capability number or instance name. Confirming every prompt by
// pressing Enter (defaults) must still select the detected messaging queue and
// bind the detected instance name.
//
// This is deterministic and non-interactive: the reader only ever yields the
// default (empty) responses. On the pre-fix baseline defaults[guidedCapabilityMessagingQueue]
// is never set, so Enter keeps the capability deselected and the detected
// instance is not bound; this assertion fails there. It is CI-runnable (no
// external fixture), so the red baseline is proven through the hosted check,
// not a local run.
func TestMessagingQueuePreselectsOnDefaultNoManualEntry(t *testing.T) {
	root := t.TempDir()
	mustWriteWizardTestFile(t, filepath.Join(root, "compose.yaml"), `services:
  api:
    image: example/api
  rabbitmq:
    image: rabbitmq:3
`)
	withWizardTestDir(t, root)

	d, err := detectAppProject(root)
	if err != nil {
		t.Fatalf("detectAppProject: %v", err)
	}
	if len(d.MessagingQueueInstances) == 0 {
		t.Fatalf("expected a detected messaging queue instance name, got none: %#v", d.MessagingQueueInstances)
	}

	// Only default responses: Enter for application name, environment, the
	// capability list and the messaging-queue instance prompt. No manual
	// entry of a capability number or instance name.
	reader := bufio.NewReader(strings.NewReader("\n\n\n\n"))
	selection, err := collectGuidedInitSelection(reader, &noopWriter{}, d)
	if err != nil {
		t.Fatalf("collectGuidedInitSelection: %v", err)
	}

	// The Messaging Queue capability must be selected purely via the default.
	if !selection.selected[guidedCapabilityMessagingQueue] {
		t.Fatalf("messaging queue capability must be preselected on default input:\n%#v", selection.selected)
	}

	// The detected instance name must be bound as the preselected default.
	if strings.Join(selection.messagingQueueInstances, ",") != strings.Join(uniqueSorted(d.MessagingQueueInstances), ",") {
		t.Fatalf("messaging queue must bind the detected instance on default input:\n got %v\nwant %v",
			selection.messagingQueueInstances, d.MessagingQueueInstances)
	}
}

func TestMessagingQueueMultipleDetectionsStayUnselected(t *testing.T) {
	root := t.TempDir()
	mustWriteWizardTestFile(t, filepath.Join(root, "compose.yaml"), `services:
  api:
    image: example/api
  rabbitmq-primary:
    image: rabbitmq:3
  rabbitmq-replica:
    image: rabbitmq:3
`)
	withWizardTestDir(t, root)

	d, err := detectAppProject(root)
	if err != nil {
		t.Fatalf("detectAppProject: %v", err)
	}
	if len(d.MessagingQueueInstances) != 2 {
		t.Fatalf("fixture needs two positively detected RabbitMQ instances, got %v", d.MessagingQueueInstances)
	}

	defaults := bufio.NewReader(strings.NewReader("\n\n\n"))
	selection, err := collectGuidedInitSelection(defaults, &noopWriter{}, d)
	if err != nil {
		t.Fatalf("collectGuidedInitSelection with ambiguous queue detections: %v", err)
	}
	if selection.selected[guidedCapabilityMessagingQueue] || len(selection.messagingQueueInstances) != 0 {
		t.Fatalf("multiple RabbitMQ detections must remain unselected on defaults: selected=%t instances=%v", selection.selected[guidedCapabilityMessagingQueue], selection.messagingQueueInstances)
	}

	// Even after the user affirmatively enables the queue capability, the
	// ambiguous set of detected names itself has no implicit instance choices.
	explicitCapability := bufio.NewReader(strings.NewReader("\n\n5\n\n"))
	selection, err = collectGuidedInitSelection(explicitCapability, &noopWriter{}, d)
	if err != nil {
		t.Fatalf("collectGuidedInitSelection with explicit queue capability: %v", err)
	}
	if !selection.selected[guidedCapabilityMessagingQueue] || len(selection.messagingQueueInstances) != 0 {
		t.Fatalf("multiple RabbitMQ instances must not be implicitly selected: selected=%t instances=%v", selection.selected[guidedCapabilityMessagingQueue], selection.messagingQueueInstances)
	}
}

func TestMessagingQueueDefaultNamedInstanceIsSelectableAndGenericDefaultsStayUnchanged(t *testing.T) {
	root := t.TempDir()
	mustWriteWizardTestFile(t, filepath.Join(root, "compose.yaml"), `services:
  api:
    image: example/api
  default:
    image: rabbitmq:3
`)
	withWizardTestDir(t, root)

	d, err := detectAppProject(root)
	if err != nil {
		t.Fatalf("detectAppProject: %v", err)
	}
	if len(d.MessagingQueueInstances) != 1 || d.MessagingQueueInstances[0] != "default" {
		t.Fatalf("fixture needs exactly the valid RabbitMQ service name default, got %v", d.MessagingQueueInstances)
	}

	reader := bufio.NewReader(strings.NewReader("\n\n\n\n"))
	selection, err := collectGuidedInitSelection(reader, &noopWriter{}, d)
	if err != nil {
		t.Fatalf("collectGuidedInitSelection: %v", err)
	}
	if !selection.selected[guidedCapabilityMessagingQueue] {
		t.Fatal("the single positively detected messaging queue capability should remain preselected")
	}
	if strings.Join(selection.messagingQueueInstances, ",") != "default" {
		t.Fatalf("Enter must accept the concrete detected RabbitMQ instance named default, got %v", selection.messagingQueueInstances)
	}

	// SQL and cache prompts keep their pre-existing empty-default behavior;
	// RabbitMQ's concrete single-instance default is isolated to its own prompt.
	for _, tc := range []struct {
		label string
		name  string
	}{
		{label: "PostgreSQL", name: "postgres"},
		{label: "Valkey / Redis cache", name: "redis"},
	} {
		got, err := promptServiceInstances(bufio.NewReader(strings.NewReader("\n")), &noopWriter{}, tc.label, []string{tc.name})
		if err != nil {
			t.Fatalf("promptServiceInstances(%s): %v", tc.label, err)
		}
		if len(got) != 0 {
			t.Fatalf("single detected %s instance must retain the previous no-binding Enter default, got %v", tc.label, got)
		}
	}
}

func TestGenericServiceInstancePromptsPreserveMultiDetectedDefaults(t *testing.T) {
	for _, tc := range []struct {
		label    string
		detected []string
		want     string
	}{
		{label: "PostgreSQL", detected: []string{"postgres-primary", "postgres-replica"}, want: "postgres-primary,postgres-replica"},
		{label: "Valkey / Redis cache", detected: []string{"redis-primary", "redis-replica"}, want: "redis-primary,redis-replica"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			// The established generic behavior accepts all concrete detections
			// together when the user confirms the displayed joined default.
			got, err := promptServiceInstances(bufio.NewReader(strings.NewReader("\n")), &noopWriter{}, tc.label, tc.detected)
			if err != nil {
				t.Fatalf("promptServiceInstances Enter: %v", err)
			}
			if strings.Join(got, ",") != tc.want {
				t.Fatalf("Enter must preserve the joined multi-detection default: got %v, want %s", got, tc.want)
			}

			// The literal sentinel still gives the user a way to opt out of
			// those defaults without changing the RabbitMQ-only prompt.
			got, err = promptServiceInstances(bufio.NewReader(strings.NewReader("default\n")), &noopWriter{}, tc.label, tc.detected)
			if err != nil {
				t.Fatalf("promptServiceInstances default sentinel: %v", err)
			}
			if len(got) != 0 {
				t.Fatalf("the explicit default sentinel must leave %s unselected, got %v", tc.label, got)
			}
		})
	}
}

func (noopWriter) Write(p []byte) (int, error) { return len(p), nil }

// usageErrType is a structural type-check helper: usageError returns a
// *cli.UsageError, so we compare via a sentinel error rather than importing the
// concrete type. It returns the sentinel carried by usageError.
func usageErrType() error {
	return usageError("", "")
}

// ensure os import is retained for potential fixture use
var _ = os.Stdout
