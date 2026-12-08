package capability

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/shared"
)

func TestServiceBindingWellKnownNames(t *testing.T) {
	for _, name := range []string{
		ServiceBindingType,
		ServiceBindingProvider,
		ServiceBindingHost,
		ServiceBindingPort,
		ServiceBindingURI,
		ServiceBindingUsername,
		ServiceBindingPassword,
		ServiceBindingCertificates,
		ServiceBindingPrivateKey,
	} {
		if !IsServiceBindingWellKnownName(name) {
			t.Fatalf("%q not recognized as well-known", name)
		}
		if err := ValidateServiceBindingName(name); err != nil {
			t.Fatalf("%q rejected: %v", name, err)
		}
	}
}

func TestServiceBindingRejectsAliases(t *testing.T) {
	for _, name := range []string{"hostname", "connectionHost", "user", "pass", "connectionString"} {
		if err := ValidateServiceBindingName(name); err == nil {
			t.Fatalf("alias %q accepted", name)
		}
	}
}

func TestServiceBindingAllowsNamespacedExtensions(t *testing.T) {
	if err := ValidateServiceBindingName("baha.identity-ref"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateServiceBindingName("provider.example/region"); err != nil {
		t.Fatal(err)
	}
}

func TestProjectingServiceBindingNamesAtBoundary(t *testing.T) {
	standardBinding := Binding{
		Resource: Resource{Application: "app", Kind: SQL, Name: "pg", Provider: "baseharbor"},
		Security: &SecureBinding{
			Identity:    &WorkloadIdentityBinding{Subject: "spiffe://baseharbor/apps/app", Reference: "openbao://secret"},
			Credentials: []CredentialReference{{Name: "c", Reference: "openbao://c"}},
			Secrets:     []SecretReference{{Name: "s", Reference: "openbao://s"}},
			Trust:       []TrustMaterialReference{{Name: "t", Reference: "ca-bundle"}},
		},
	}
	for _, name := range projectedServiceBindingNames(standardBinding) {
		if err := ValidateServiceBindingName(name); err != nil {
			t.Fatalf("projected entry %q at binding boundary rejected: %v", name, err)
		}
	}

	unknownNamespacedBinding := Binding{
		Resource: Resource{Application: "app", Kind: SQL, Name: "pg", Provider: "baseharbor"},
	}
	_ = projectedServiceBindingNames(unknownNamespacedBinding)
	if err := ValidateServiceBindingName("region"); err == nil {
		t.Fatal("projected entry \"region\" at binding boundary accepted though non-namespaced/unknown")
	}
}

func TestProjectedServiceBindingNamesEmptyWithoutProvider(t *testing.T) {
	binding := Binding{}
	if got := len(projectedServiceBindingNames(binding)); got != 0 {
		t.Fatalf("expected no projected output names for empty binding, got %d", got)
	}
}

func TestRegistryWriterReleaseRoundTrip(t *testing.T) {
	previous := shared.WriterRelease()
	t.Cleanup(func() { shared.SetWriterRelease(previous) })
	shared.SetWriterRelease("0.4.28-rc.2")

	store := RegistryStore{Path: filepath.Join(t.TempDir(), "provider-registry.json")}
	if err := store.Save(NewRegistry()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"written_by": "v0.4.28-rc.2"`) {
		t.Fatalf("saved registry missing the writer release: %s", raw)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.WrittenBy != "v0.4.28-rc.2" || loaded.Version != RegistryVersion {
		t.Fatalf("unexpected loaded metadata: schema %d, writer %q", loaded.Version, loaded.WrittenBy)
	}
}

func TestRegistryVersionMismatchReportsWriterRelease(t *testing.T) {
	for _, test := range []struct{ name, input, writer string }{
		{"newer version", `{"version":99,"written_by":"v0.4.29"}`, "v0.4.29"},
		{"older version", `{"version":1,"written_by":"v0.4.22"}`, "v0.4.22"},
		{"unrecorded writer", `{"version":99}`, "unrecorded"},
		{"unusable writer", `{"version":99,"written_by":"dev"}`, "unrecorded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "provider-registry.json")
			if err := os.WriteFile(path, []byte(test.input), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := (RegistryStore{Path: path}).Load()
			if !shared.IsVersionMismatch(err) {
				t.Fatalf("expected typed version mismatch, got %v", err)
			}
			if !strings.Contains(err.Error(), "writer release: "+test.writer) {
				t.Fatalf("missing release in %q", err.Error())
			}
		})
	}
}
