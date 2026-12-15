package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Error-surface source-of-record guard for card 0428-323 (H-V45 F7): no
// machine.Error literal in cmd/baha may be constructed without a Next. The
// scan runs in TestErrorSurfacePartialCompletionSitesCarryConcreteNext so a
// regression that reintroduces one of the nine akte-listed Next-less literals
// — or adds a new one — fails Hosted CI, not just review.

// assertNoNextLessMachineErrorLiterals never uses machine.Error literals
// itself; the pattern below is the scan target documented only in prose.
func assertNoNextLessMachineErrorLiterals(t *testing.T) {
	t.Helper()
	root := repositoryRootForTest(t)
	packages := []string{"cmd/baha", "internal/machine", "internal/operatorauth", "internal/deployment", "internal/applicationlifecycle"}
	var offenders []string
	for _, dir := range packages {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil //nolint:nilerr // unreadable sibling paths cannot carry package literals
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") {
				return nil
			}
			// The guard's own source quotes the literal pattern; this file and
			// all test sources are exempt from the scan.
			if strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, "error_surface_literals.go") {
				return nil
			}
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			defer file.Close()
			scanner := bufio.NewScanner(file)
			scanner.Buffer(make([]byte, 0, 256*1024), 8*1024*1024)
			lineNumber := 0
			inLiteral, depth, hasNext, start := false, 0, false, 0
			for scanner.Scan() {
				lineNumber++
				line := scanner.Text()
				if !inLiteral {
					idx := strings.Index(line, "machine.Error{")
					if idx < 0 || strings.Contains(line[:idx], "//") {
						continue
					}
					inLiteral, depth, hasNext, start = true, 1, false, lineNumber
					line = line[idx+len("machine.Error{"):]
				}
				for _, char := range line {
					switch char {
					case '{':
						depth++
					case '}':
						depth--
					}
				}
				if literalCarriesNext(line) {
					hasNext = true
				}
				if depth == 0 {
					if !hasNext {
						offenders = append(offenders, fmt.Sprintf("%s:%d", strings.TrimPrefix(path, root+"/"), start))
					}
					inLiteral = false
				}
			}
			return scanner.Err()
		})
		if err != nil {
			t.Fatalf("literal scan of %s failed: %v", dir, err)
		}
	}
	if len(offenders) > 0 {
		t.Fatalf("machine.Error literals without a Next exist (akte-F7 regression): %s", strings.Join(offenders, ", "))
	}
}

// literalCarriesNext recognizes both the explicit Next field and the
// positional next argument of the machine.NewError/machine.Wrap constructors.
func literalCarriesNext(line string) bool {
	if strings.Contains(line, "Next:") || strings.Contains(line, "next,") {
		return true
	}
	if strings.Contains(line, "machine.NewError(") || strings.Contains(line, "machine.Wrap(") ||
		strings.Contains(line, "NewAuthenticationDenied(") || strings.Contains(line, "CanonicalAuthenticationNext()") {
		return true
	}
	return false
}

// assertCanonicalAuthenticationVocabulary is the F2 source-of-record guard:
// every production site that constructs an authentication_failed denial in the
// canonicalized command surface must build it through
// machine.NewAuthenticationDenied or with machine.CanonicalAuthenticationNext
// as the next argument. A site that re-diverges to a free-sentence remediation
// fails here. Sites that intentionally add a precondition clause keep it but
// must still append the canonical string.
func assertCanonicalAuthenticationVocabulary(t *testing.T) {
	t.Helper()
	root := repositoryRootForTest(t)
	sources := []string{
		"cmd/baha/node.go",
		"cmd/baha/node_read.go",
		"cmd/baha/node_owner_context.go",
		"cmd/baha/node_disconnect_client.go",
		"cmd/baha/operator_operations.go",
		"cmd/baha/use_target.go",
		"cmd/baha/management_remote_reads.go",
		"cmd/baha/management_remote_create.go",
		"cmd/baha/management_remote_secret.go",
		"cmd/baha/management_remote_status.go",
		"cmd/baha/management_remote_mutation.go",
		"cmd/baha/management_remote_dev_credentials.go",
		"internal/operatorauth/authorization.go",
	}
	obsolete := []string{
		"Authenticate and retry.",
		"Authenticate with the configured OIDC provider.",
		"Log in to the registered Core Target/environment.",
		"Run the Core's first-owner onboarding or baha access login, then retry.",
		"Authenticate the operator for the selected Target and environment, then retry the same operation.",
		"Run 'baha access login' for the selected Core Target/environment and retry.",
		"Run 'baha access login' for the Core Target/environment and retry.",
		"Run baha access login for the selected Target/environment.",
	}
	for _, source := range sources {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(source)))
		if err != nil {
			t.Fatalf("cannot read %s: %v", source, err)
		}
		text := string(data)
		for _, variant := range obsolete {
			if strings.Contains(text, strconv.Quote(variant)) {
				t.Fatalf("%s still embeds the obsolete authentication remediation %q", source, variant)
			}
		}
		// Each authentication_failed construction in the canonicalized surface
		// names the login command: either through the shared denial seam or
		// with the canonical next string in the same statement.
		lines := strings.Split(text, "\n")
		for i, line := range lines {
			if !strings.Contains(line, "machine.ErrorAuthenticationFailed") {
				continue
			}
			statement := strings.Join(lines[i:min(i+6, len(lines))], " ")
			namesCommand := strings.Contains(statement, "NewAuthenticationDenied") ||
				strings.Contains(statement, "CanonicalAuthenticationNext") ||
				strings.Contains(statement, "canonicalAuthenticationNext")
			if !namesCommand {
				t.Fatalf("%s:%d constructs authentication_failed without naming the canonical login command: %s", source, i+1, strings.TrimSpace(statement))
			}
		}
	}
}

var repositoryRootCache struct {
	sync.Once
	path string
	err  error
}

func repositoryRootForTest(t *testing.T) string {
	t.Helper()
	repositoryRootCache.Do(func() {
		cwd, err := os.Getwd()
		if err != nil {
			repositoryRootCache.err = err
			return
		}
		dir := cwd
		for {
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				repositoryRootCache.path = dir
				return
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				repositoryRootCache.err = errors.New("no go.mod above the test working directory")
				return
			}
			dir = parent
		}
	})
	if repositoryRootCache.err != nil {
		t.Fatalf("cannot locate the repository root: %v", repositoryRootCache.err)
	}
	return repositoryRootCache.path
}

var _ = io.Discard
