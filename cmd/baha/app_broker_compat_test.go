package main

import (
	"strings"
	"testing"
)

func TestVerifyRuntimeBrokerBuildIdentity(t *testing.T) {
	oldVersion, oldCommit := version, commit
	t.Cleanup(func() {
		version, commit = oldVersion, oldCommit
	})

	version = "0.4.15"
	commit = "abc123"
	if err := verifyRuntimeBrokerBuildIdentity("0.4.15", "abc123"); err != nil {
		t.Fatalf("matching runtime identity rejected: %v", err)
	}
	if err := verifyRuntimeBrokerBuildIdentity("v0.4.15", "abc123"); err != nil {
		t.Fatalf("v-prefixed matching runtime identity rejected: %v", err)
	}
	if err := verifyRuntimeBrokerBuildIdentity("0.4.14", "abc123"); err == nil {
		t.Fatal("mismatched runtime version was accepted")
	}
	if err := verifyRuntimeBrokerBuildIdentity("0.4.15", "old"); err != nil {
		t.Fatalf("commit provenance mismatch must not define compatibility: %v", err)
	}
	if err := verifyRuntimeBrokerBuildIdentity("", ""); err == nil {
		t.Fatal("missing runtime build identity was accepted")
	}

	version = "dev"
	commit = "none"
	if err := verifyRuntimeBrokerBuildIdentity("edge", "some-edge-commit"); err != nil {
		t.Fatalf("development CLI should accept edge runtime identity: %v", err)
	}
}

func TestVerifyRuntimeBrokerBuildIdentityReportsDifferentConcreteCommits(t *testing.T) {
	oldVersion, oldCommit := version, commit
	t.Cleanup(func() {
		version, commit = oldVersion, oldCommit
	})

	version = "0.4.15"
	commit = "cli-commit-123"
	const brokerCommit = "broker-commit-456"
	if err := verifyRuntimeBrokerBuildIdentity("0.4.15", brokerCommit); err == nil {
		t.Fatalf("same-version broker commit divergence was silently accepted: CLI commit %q, broker commit %q", commit, brokerCommit)
	} else if !strings.Contains(err.Error(), commit) || !strings.Contains(err.Error(), brokerCommit) {
		t.Fatalf("commit divergence must be named with both concrete commits %q and %q: %v", commit, brokerCommit, err)
	}
}
