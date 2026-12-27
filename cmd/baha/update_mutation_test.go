package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestChecksumForReleaseAsset(t *testing.T) {
	digest := strings.Repeat("a", 64)
	manifest := []byte(digest + "  baseharbor_linux_amd64.tar.gz\n")
	got, err := checksumForReleaseAsset(manifest, "baseharbor_linux_amd64.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if got != digest {
		t.Fatalf("unexpected checksum: %s", got)
	}
	if _, err := checksumForReleaseAsset(manifest, "missing.tar.gz"); err == nil {
		t.Fatal("expected missing asset checksum error")
	}
}

func TestExtractBahaCandidateRejectsNonRegularEntry(t *testing.T) {
	archive := buildSelfUpdateArchive(t, tar.TypeSymlink, []byte("ignored"))
	if _, err := extractBahaCandidate(archive, t.TempDir()); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("expected regular-file rejection, got %v", err)
	}
}

func TestExtractBahaCandidateWritesExecutable(t *testing.T) {
	payload := []byte("candidate-binary")
	archive := buildSelfUpdateArchive(t, tar.TypeReg, payload)
	path, err := extractBahaCandidate(archive, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("candidate mismatch: %q", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("candidate is not executable: %o", info.Mode().Perm())
	}
}

func TestReplaceExecutableWithRecoveryAndRestore(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "baha")
	candidate := filepath.Join(dir, "candidate")
	oldBytes := []byte("old-binary")
	newBytes := []byte("new-binary")
	if err := os.WriteFile(executable, oldBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(candidate, newBytes, 0o700); err != nil {
		t.Fatal(err)
	}

	recovery, err := replaceExecutableWithRecovery(executable, candidate, "0.2.0")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, newBytes) {
		t.Fatalf("installed binary mismatch: %q", got)
	}
	recovered, err := os.ReadFile(recovery)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(recovered, oldBytes) {
		t.Fatalf("recovery binary mismatch: %q", recovered)
	}

	if err := restoreExecutableFromRecovery(executable, recovery); err != nil {
		t.Fatal(err)
	}
	got, err = os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, oldBytes) {
		t.Fatalf("restored binary mismatch: %q", got)
	}
}

func TestPreflightSelfUpdateExecutableRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real-baha")
	link := filepath.Join(dir, "baha")
	if err := os.WriteFile(target, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := preflightSelfUpdateExecutable(link); err == nil || !strings.Contains(err.Error(), "symlinked") {
		t.Fatalf("expected symlink rejection, got %v", err)
	}
}

func TestReleaseArchiveChecksumRoundTrip(t *testing.T) {
	archive := buildSelfUpdateArchive(t, tar.TypeReg, []byte("baha"))
	sum := sha256.Sum256(archive)
	manifest := []byte(hex.EncodeToString(sum[:]) + "  release.tar.gz\n")
	got, err := checksumForReleaseAsset(manifest, "release.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if got != hex.EncodeToString(sum[:]) {
		t.Fatalf("unexpected checksum: %s", got)
	}
}

func TestPerformSelfUpdateReplacesBinaryAndRetainsRecovery(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "baha")
	oldBinary := []byte(candidateVersionBody("baha 0.2.0 (commit old, built test)", "0.2.0"))
	newBinary := []byte(candidateVersionBody("baha 0.3.0 (commit new, built test)", "0.3.0"))
	if err := os.WriteFile(executable, oldBinary, 0o755); err != nil {
		t.Fatal(err)
	}

	archive := buildSelfUpdateArchive(t, tar.TypeReg, newBinary)
	check, server := selfUpdateFixture(t, archive)
	defer server.Close()
	withSelfUpdateMutationFixture(t, executable, server)

	var out strings.Builder
	if err := performSelfUpdate(context.Background(), check, selfUpdateOptions{Yes: true, Version: "0.3.0"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(installed, newBinary) {
		t.Fatalf("installed binary mismatch: %q", installed)
	}
	recovery, err := os.ReadFile(executable + ".previous-0.2.0")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(recovery, oldBinary) {
		t.Fatalf("recovery binary mismatch: %q", recovery)
	}
	if !strings.Contains(out.String(), "BaseHarbor updated successfully: 0.2.0 -> 0.3.0") {
		t.Fatalf("unexpected output: %q", out.String())
	}
}

func TestPerformSelfUpdateRestoresBinaryWhenRuntimeVerificationFails(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "baha")
	oldBinary := []byte(candidateVersionBody("baha 0.2.0 (commit old, built test)", "0.2.0"))
	newBinary := []byte("#!/bin/sh\nif [ \"$1\" = system ] && [ \"$2\" = version ]; then echo 'baha 0.3.0 (commit new, built test)'; printf '{\"version\":\"0.3.0\"}\n'; exit 0; fi\nexit 42\n")
	if err := os.WriteFile(executable, oldBinary, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "baseharbor.yaml"), []byte("name: demo\nenvironment: dev\nservices: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	archive := buildSelfUpdateArchive(t, tar.TypeReg, newBinary)
	check, server := selfUpdateFixture(t, archive)
	defer server.Close()
	withSelfUpdateMutationFixture(t, executable, server)

	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })

	var out strings.Builder
	err = performSelfUpdate(context.Background(), check, selfUpdateOptions{Yes: true, Version: "0.3.0"}, &out, &out)
	if err == nil || !strings.Contains(err.Error(), "previous CLI binary restored") {
		t.Fatalf("expected runtime verification rollback error, got %v", err)
	}
	installed, readErr := os.ReadFile(executable)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(installed, oldBinary) {
		t.Fatalf("old binary was not restored: %q", installed)
	}
}

func selfUpdateFixture(t *testing.T, archive []byte) (selfUpdateCheck, *httptest.Server) {
	t.Helper()
	// Use runtime.GOOS and runtime.GOARCH to ensure tests run correctly on any platform (including Darwin)
	assetName := fmt.Sprintf("baseharbor_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	sum := sha256.Sum256(archive)
	digest := hex.EncodeToString(sum[:])
	manifest := []byte(digest + "  " + assetName + "\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/checksums.txt":
			_, _ = w.Write(manifest)
		case "/asset.tar.gz":
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	return selfUpdateCheck{
		Installed:    "0.2.0",
		Target:       "0.3.0",
		Relation:     "update-available",
		AssetName:    assetName,
		AssetURL:     server.URL + "/asset.tar.gz",
		AssetDigest:  "sha256:" + digest,
		ChecksumsURL: server.URL + "/checksums.txt",
	}, server
}

func withSelfUpdateMutationFixture(t *testing.T, executable string, server *httptest.Server) {
	t.Helper()
	oldExecutable := selfUpdateExecutable
	oldClient := releaseHTTPClient
	selfUpdateExecutable = func() (string, error) { return executable, nil }
	releaseHTTPClient = server.Client()
	// The protected state-owner read rejects symlinked ancestor directories of
	// the selected state root. macOS system temp locations resolve through
	// symlinked paths (for example /tmp -> private/tmp), so canonicalize the
	// fixture root before handing it to the isolated state selection.
	stateRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve isolated state root: %v", err)
	}
	t.Setenv("BASEHARBOR_STATE_DIR", filepath.Join(stateRoot, "runtime-not-created"))
	t.Cleanup(func() {
		selfUpdateExecutable = oldExecutable
		releaseHTTPClient = oldClient
	})
}

func buildSelfUpdateArchive(t *testing.T, typeflag byte, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	header := &tar.Header{
		Name:     "baha",
		Mode:     0o755,
		Size:     int64(len(payload)),
		Typeflag: typeflag,
	}
	if typeflag == tar.TypeSymlink {
		header.Size = 0
		header.Linkname = "somewhere"
	}
	if err := tw.WriteHeader(header); err != nil {
		t.Fatal(err)
	}
	if typeflag == tar.TypeReg {
		if _, err := io.Copy(tw, bytes.NewReader(payload)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSelfUpdateUpToDateDoesNotClaimCoreReconciliation(t *testing.T) {
	check := selfUpdateCheck{Relation: "up-to-date", Target: "0.4.24", CoreReconciliation: "planned_read_only"}
	var out strings.Builder
	err := performSelfUpdate(context.Background(), check, selfUpdateOptions{Yes: true}, &out, &out)
	if err == nil || !strings.Contains(err.Error(), "installed Core providers") {
		t.Fatalf("unreconciled Core was reported successful: err=%v output=%q", err, out.String())
	}
	if strings.Contains(out.String(), "already installed") {
		t.Fatal("unverified update advertised success")
	}
}

func TestSelfUpdateUpToDateVerifiesUnchangedCore(t *testing.T) {
	old := verifyCoreBinaryOnly
	defer func() { verifyCoreBinaryOnly = old }()
	verified := 0
	verifyCoreBinaryOnly = func(_ context.Context, release string) error {
		verified++
		if release != "0.4.24" {
			t.Fatalf("incorrect release %s", release)
		}
		return nil
	}
	check := selfUpdateCheck{Relation: "up-to-date", Target: "0.4.24", CoreReconciliation: "partial_read_only"}
	var out strings.Builder
	if err := performSelfUpdate(context.Background(), check, selfUpdateOptions{Yes: true}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if verified != 1 || !strings.Contains(out.String(), "already installed") {
		t.Fatalf("Core no-change verification missing: %d %s", verified, out.String())
	}
	verifyCoreBinaryOnly = func(context.Context, string) error { return errors.New("identity degraded") }
	out.Reset()
	if err := performSelfUpdate(context.Background(), check, selfUpdateOptions{Yes: true}, &out, &out); err == nil || !strings.Contains(err.Error(), "identity degraded") {
		t.Fatalf("degraded Core falsely accepted: %v", err)
	}
}

// candidateVersionScript writes a shell candidate whose `system version -o json`
// rendering can include a human banner before the machine-readable document.
func candidateVersionScript(t *testing.T, path, humanLine, jsonBody string) {
	t.Helper()
	script := "#!/bin/sh\n" +
		"if [ \"$#\" -eq 4 ] && [ \"$1\" = system ] && [ \"$2\" = version ] && [ \"$3\" = -o ] && [ \"$4\" = json ]; then echo '" + humanLine + "'; printf '%s\\n' '" + jsonBody + "'; exit 0; fi\n" +
		"exit 3\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyCandidateVersionAcceptsJSONMatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "baha")
	candidateVersionScript(t, path, "baha 0.3.0 (commit abc123, built today)", `{"version":"0.3.0","commit":"abc123","built":"2026-12-02"}`)
	if err := verifyCandidateVersion(context.Background(), path, "0.3.0"); err != nil {
		t.Fatalf("expected JSON match to verify, got %v", err)
	}
}

func TestVerifyCandidateVersionNormalizesVersionPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "baha")
	candidateVersionScript(t, path, "baha v0.3.0 (commit abc123, built unknown)", `{"version":"v0.3.0","commit":"abc123","built":"unknown"}`)
	if err := verifyCandidateVersion(context.Background(), path, "v0.3.0"); err != nil {
		t.Fatalf("expected normalized v-prefixed match, got %v", err)
	}
}

func TestVerifyCandidateVersionRejectsMismatchedJSONVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "baha")
	candidateVersionScript(t, path, "baha 9.9.9 (commit abc123, built unknown)", `{"version":"9.9.9","commit":"abc123","built":"unknown"}`)
	err := verifyCandidateVersion(context.Background(), path, "0.3.0")
	if err == nil || !strings.Contains(err.Error(), "9.9.9") || !strings.Contains(err.Error(), "expected 0.3.0") {
		t.Fatalf("expected fail-closed mismatch error, got %v", err)
	}
}

func TestVerifyCandidateVersionNeverParsesHumanOutput(t *testing.T) {
	// Human-only output that names the target version must fail: verification
	// trusts only the machine-readable JSON document. A trailing line that is
	// not a JSON object counts as the same human-only output.
	for _, body := range []string{
		`baha 0.3.0 (commit abc123, built today)`,
		`not json at all`,
	} {
		path := filepath.Join(t.TempDir(), "baha")
		candidateVersionScript(t, path, "baha 0.3.0 (commit abc123, built today)", body)
		err := verifyCandidateVersion(context.Background(), path, "0.3.0")
		if err == nil || !strings.Contains(err.Error(), "no machine-readable JSON document") {
			t.Fatalf("expected human-only output rejection for %q, got %v", body, err)
		}
	}

	// Malformed JSON documents fail closed with a decoding error.
	for _, body := range []string{
		`{"version":"0.3.0"`,
		`{"version":tru}`,
		`{"version":0.3.0}`,
	} {
		path := filepath.Join(t.TempDir(), "baha")
		candidateVersionScript(t, path, "baha 0.3.0 (commit abc123, built today)", body)
		err := verifyCandidateVersion(context.Background(), path, "0.3.0")
		if err == nil || !strings.Contains(err.Error(), "decode candidate version JSON output") {
			t.Fatalf("expected malformed-JSON rejection for %q, got %v", body, err)
		}
	}

	// Variation of the human-readable output must not change the verdict.
	for _, human := range []string{
		"BaseHarbor CLI baha 1.2.3-alpha (special build)",
		"baha 9.9.9 (commit none, built unknown)",
		"totally different human banner with 0.3.0 inside",
	} {
		path := filepath.Join(t.TempDir(), "baha")
		candidateVersionScript(t, path, human, `{"version":"0.3.0"}`)
		if err := verifyCandidateVersion(context.Background(), path, "0.3.0"); err != nil {
			t.Fatalf("human output variation %q must not affect JSON verification, got %v", human, err)
		}
	}
}

func TestVerifyCandidateVersionRejectsMalformedOrMultipleReports(t *testing.T) {
	for _, test := range []struct {
		output string
		want   string
	}{
		{`{malformed` + "\n" + `{"version":"0.3.0"}`, "decode candidate version JSON output"},
		{`{"version":"0.3.0"}` + "\n" + `{"version":"9.9.9"}`, "multiple JSON documents"},
		{`{"version":"0.3.0"}` + "\n" + `{"version":"0.3.0"}`, "multiple JSON documents"},
	} {
		path := filepath.Join(t.TempDir(), "baha")
		candidateVersionScript(t, path, "BaseHarbor update candidate", test.output)
		err := verifyCandidateVersion(context.Background(), path, "0.3.0")
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("verify version output %q: got %v, want %q", test.output, err, test.want)
		}
	}
}

func TestVerifyCandidateVersionRejectsMissingOrEmptyVersionField(t *testing.T) {
	for _, body := range []string{
		`{"commit":"abc123","built":"unknown"}`,
		`{"version":"","commit":"abc123"}`,
		`{"version":"   "}`,
		`{}`,
	} {
		path := filepath.Join(t.TempDir(), "baha")
		candidateVersionScript(t, path, "baha 0.3.0 (commit abc123, built today)", body)
		err := verifyCandidateVersion(context.Background(), path, "0.3.0")
		if err == nil || !strings.Contains(err.Error(), `"version" field`) {
			t.Fatalf("expected missing/empty version rejection for %q, got %v", body, err)
		}
	}
}

func TestVerifyCandidateVersionRejectsCommandFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "baha")
	script := "#!/bin/sh\nif [ \"$1\" = system ] && [ \"$2\" = version ]; then echo 'candidate broken' >&2; exit 42; fi\nexit 0\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	err := verifyCandidateVersion(context.Background(), path, "0.3.0")
	if err == nil || !strings.Contains(err.Error(), "run candidate version command") {
		t.Fatalf("expected command-failure error, got %v", err)
	}
	if !strings.Contains(err.Error(), "candidate broken") {
		t.Fatalf("expected stderr detail in command-failure error, got %v", err)
	}
}

func TestPerformSelfUpdateRejectsCandidateWithMismatchedJSONVersion(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "baha")
	oldBinary := []byte("#!/bin/sh\nif [ \"$1\" = system ] && [ \"$2\" = version ]; then echo 'baha 0.2.0'; printf '{\"version\":\"0.2.0\"}\\n'; exit 0; fi\nexit 3\n")
	// Downloaded candidate reports a different JSON version than the target.
	newBinary := []byte("#!/bin/sh\nif [ \"$1\" = system ] && [ \"$2\" = version ]; then echo 'baha 9.9.9'; printf '{\"version\":\"9.9.9\"}\\n'; exit 0; fi\nexit 3\n")
	if err := os.WriteFile(executable, oldBinary, 0o755); err != nil {
		t.Fatal(err)
	}

	archive := buildSelfUpdateArchive(t, tar.TypeReg, newBinary)
	check, server := selfUpdateFixture(t, archive)
	defer server.Close()
	withSelfUpdateMutationFixture(t, executable, server)

	var out strings.Builder
	err := performSelfUpdate(context.Background(), check, selfUpdateOptions{Yes: true, Version: "0.3.0"}, &out, &out)
	if err == nil || !strings.Contains(err.Error(), "verify downloaded BaseHarbor candidate") {
		t.Fatalf("expected candidate verification failure, got %v", err)
	}
	if !strings.Contains(err.Error(), "9.9.9") {
		t.Fatalf("expected candidate version in error, got %v", err)
	}
	installed, readErr := os.ReadFile(executable)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(installed, oldBinary) {
		t.Fatalf("running binary must be untouched on candidate rejection: %q", installed)
	}
	if _, err := os.Stat(executable + ".previous-0.2.0"); !os.IsNotExist(err) {
		t.Fatalf("no recovery binary may be created before replacement, got %v", err)
	}
}

// candidateVersionBody renders a shell script that answers `version --json`
// with the real CLI's human banner plus machine-readable JSON document.
func candidateVersionBody(humanLine, jsonVersion string) string {
	return "#!/bin/sh\nif [ \"$1\" = system ] && [ \"$2\" = version ]; then echo '" + humanLine +
		"'; printf '{\"version\":\"" + jsonVersion + "\"}\\n'; exit 0; fi\nexit 3\n"
}
