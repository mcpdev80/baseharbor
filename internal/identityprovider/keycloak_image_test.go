package identityprovider

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"go.yaml.in/yaml/v3"
)

func TestKeycloakBootstrapUsesImmutableImagePin(t *testing.T) {
	// Independent verification that the bootstrap compose pins the exact
	// immutable OCI image reference on both single and HA topologies.
	// This test uses a fully qualified expected reference as a test oracle, not derived from the code under test.
	const expectedImage = "quay.io/keycloak/keycloak:26.8.4@sha256:d6fa62cdbf02f731d58ecc23d26dc90d3696a7bd839d6452189ad19b454bb165"
	want := expectedImage
	if !strings.Contains(want, "26.8.4") || !strings.Contains(want, "@sha256:") {
		t.Fatalf("expected image reference malformed: %s", want)
	}
	for _, ha := range []bool{false, true} {
		t.Run(fmt.Sprintf("ha=%v", ha), func(t *testing.T) {
			app := application.WithHA(application.New("demo", "prod", false, false, false), ha)
			files := KeycloakFiles{Project: "owned", ConsumerNetwork: "consumer", InternalNetwork: "internal"}
			var doc struct {
				Services map[string]struct{ Image string } `yaml:"services"`
			}
			if err := yaml.Unmarshal([]byte(keycloakCompose(app, files)), &doc); err != nil {
				t.Fatal(err)
			}
			members := 1
			if ha {
				members = 3
			}
			for n := 1; n <= members; n++ {
				if got := doc.Services[fmt.Sprintf("keycloak-%d", n)].Image; got != want {
					t.Fatalf("member %d uses mutable or mismatched image %q, want %q", n, got, want)
				}
			}
		})
	}
}
