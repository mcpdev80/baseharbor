// pr-conformance-validate validates the platform conformance evidence JSON
// without requiring python3 on the runner. It is used by
// scripts/pr-platform-conformance-lane.sh to verify the evidence record
// on both darwin and windows runners where setup-python is not available.
package main

import (
	"encoding/json"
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

	path := os.Args[1]
	expectedGoos := os.Args[2]

	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "REJECT: evidence file is not valid JSON: %v\n", err)
		os.Exit(1)
	}

	var evidence conformanceEvidence
	if err := json.Unmarshal(data, &evidence); err != nil {
		fmt.Fprintf(os.Stderr, "REJECT: evidence file is not valid JSON: %v\n", err)
		os.Exit(1)
	}

	if evidence.Class != "host-platform-conformance" {
		fmt.Fprint(os.Stderr, "REJECT: evidence has no conformance class\n")
		os.Exit(1)
	}

	if evidence.Platform != expectedGoos {
		fmt.Fprintf(os.Stderr, "REJECT: evidence platform does not bind to the %s lane\n", expectedGoos)
		os.Exit(1)
	}

	if evidence.Lane != expectedGoos {
		fmt.Fprint(os.Stderr, "REJECT: evidence lane binding is missing\n")
		os.Exit(1)
	}

	// Verify other fields exist and are strings (json decode already ensures this,
	// but we check for empty strings to match python3 behavior).
	if evidence.Architecture == "" {
		fmt.Fprint(os.Stderr, "REJECT: evidence field architecture is missing or invalid\n")
		os.Exit(1)
	}
	if evidence.GoVersion == "" {
		fmt.Fprint(os.Stderr, "REJECT: evidence field goVersion is missing or invalid\n")
		os.Exit(1)
	}
	if evidence.SourceSha == "" {
		fmt.Fprint(os.Stderr, "REJECT: evidence field sourceSha is missing or invalid\n")
		os.Exit(1)
	}

	os.Exit(0)
}
