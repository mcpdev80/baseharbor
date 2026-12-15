package deployment

import (
	"testing"

	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/shared"
	"go.yaml.in/yaml/v3"
)

// TestConfigVersionGateNamesDirectionIsTheTypedVerdict locks the 0428-351
// acceptance invariant for the deployment config gate (both the decode path and
// the Validate path share it): a config written with a version other than the
// supported one raises the typed shared.VersionMismatch, names both the found
// and the supported version, and states the direction — and the classify layer
// routes it to a validation error carrying that next-action, so the CLI prints
// the version problem instead of a directionless "unsupported version".
func TestConfigVersionGateNamesDirectionIsTheTypedVerdict(t *testing.T) {
	cases := []struct {
		name     string
		version  int
		validate bool
	}{
		{"decode newer", 2, false},
		{"decode older", 0, false},
		{"validate newer", 99, true},
		{"validate older", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{Version: tc.version}
			var err error
			if tc.validate {
				err = cfg.Validate()
			} else {
				_, err = decodeConfig(marshalConfig(t, cfg))
			}
			if err == nil {
				t.Fatal("version gate must reject a non-supported config version")
			}
			if !shared.IsVersionMismatch(err) {
				t.Fatalf("gate must raise the typed version mismatch, got %v", err)
			}
			msg := err.Error()
			if !containsInt(msg, cfg.Version) || !containsInt(msg, ConfigVersion) {
				t.Fatalf("message %q must name found=%d and supported=%d", msg, cfg.Version, ConfigVersion)
			}
			classified := machine.Classify(err)
			if classified == nil {
				t.Fatal("classify must not drop the version mismatch")
			}
			if classified.Next == "" {
				t.Fatalf("classified version error must carry a next-action, got %+v", classified)
			}
			if classified.Code != machine.ErrorValidationFailed {
				t.Fatalf("version error must route to validation, got code %q", classified.Code)
			}
		})
	}
}

func TestConfigSupportedVersionLoads(t *testing.T) {
	cfg, err := decodeConfig(marshalConfig(t, Config{Version: ConfigVersion}))
	if err != nil {
		t.Fatalf("supported version must decode cleanly: %v", err)
	}
	if cfg.Version != ConfigVersion {
		t.Fatalf("version round-trip mismatch: got %d", cfg.Version)
	}
}

func marshalConfig(t *testing.T, cfg Config) []byte {
	t.Helper()
	data, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	return data
}

func containsInt(haystack string, n int) bool {
	return containsStr(haystack, itoaStr(n))
}

func itoaStr(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

func containsStr(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
