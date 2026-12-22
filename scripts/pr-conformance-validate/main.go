// pr-conformance-validate validates the platform conformance evidence JSON
// without requiring python3 on the runner. It is used by
// scripts/pr-platform-conformance-lane.sh to verify the evidence record
// on both darwin and windows runners where setup-python is not available.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

type conformanceEvidence struct {
	Class        string `json:"class"`
	Platform     string `json:"platform"`
	Architecture string `json:"architecture"`
	GoVersion    string `json:"goVersion"`
	Lane         string `json:"lane"`
	SourceSha    string `json:"sourceSha"`
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintf(os.Stderr, "usage: %s <evidence-file> <expected-goos>\n", os.Args[0])
		os.Exit(2)
	}

	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "REJECT: evidence file is not valid JSON: %v\n", err)
		os.Exit(1)
	}

	if err := validateEvidence(data, os.Args[2]); err != nil {
		fmt.Fprintf(os.Stderr, "REJECT: %v\n", err)
		os.Exit(1)
	}
}

// validateEvidence applies the fail-closed binding rules to a conformance
// evidence record. The record is accepted only when it carries the
// conformance class, binds to the expected lane platform and carries the
// runtime identity fields; every gap rejects with a concrete reason.
func validateEvidence(data []byte, expectedGoos string) error {
	var evidence conformanceEvidence
	if err := json.Unmarshal(data, &evidence); err != nil {
		return fmt.Errorf("evidence file is not valid JSON: %w", err)
	}

	if evidence.Class != "host-platform-conformance" {
		return errors.New("evidence has no conformance class")
	}

	if evidence.Platform != expectedGoos {
		return fmt.Errorf("evidence platform does not bind to the %s lane", expectedGoos)
	}

	if evidence.Lane != expectedGoos {
		return errors.New("evidence lane binding is missing")
	}

	// Verify other fields exist and are strings (json decode already ensures this,
	// but we check for empty strings to match python3 behavior).
	if evidence.Architecture == "" {
		return errors.New("evidence field architecture is missing or invalid")
	}
	if evidence.GoVersion == "" {
		return errors.New("evidence field goVersion is missing or invalid")
	}
	if evidence.SourceSha == "" {
		return errors.New("evidence field sourceSha is missing or invalid")
	}

	return nil
}
