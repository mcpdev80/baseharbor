package coreupdate

import "testing"

func TestCICandidateCoverageProbe(t *testing.T) {
	if _, err := LoadRelease("v0.4.24"); err != nil {
		t.Fatal(err)
	}
}
