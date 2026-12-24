package identityprovider

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"go.yaml.in/yaml/v3"
)

func TestKeycloakBootstrapUsesImmutableReleaseInventory(t *testing.T) {
	// Verify the hardcoded KeycloakImage constant matches expected 26.8.4 pin.
	// This test ensures the image pin remains immutable and correct.
	want := KeycloakImage
	if !strings.Contains(want, "26.8.4") || !strings.Contains(want, "@sha256:") {
		t.Fatalf("KeycloakImage does not match expected 26.8.4 pin with digest: %s", want)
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
