package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestCMDBahaTestFilesRestoreEveryRawSetenv is the ambient-environment audit
// gate required by card 0428-331. For every cmd/baha _test.go source file it
// parses the file and walks every function body, including if-guarded,
// closure-wrapped and deferred raw os.Setenv calls. Each mutation must carry a
// paired restore for the same key within the same function: t.Setenv(key,
// value) restores at the test boundary, while LookupEnv must capture the
// original state before mutation and its presence branch must defer
// Setenv(previous) or Unsetenv as appropriate. The two package fixture
// helpers are covered only by the verified TestMain restore that encloses them.
// A call inside a restore branch is the restore itself, not a mutation needing
// its own pair. Unpaired calls fail the build.
// The companion TestCMDBahaTestEnvironmentAuditRejectsUnpairedSetenv proves the
// audit discriminates: crafted unpaired snippets are rejected and every crafted
// paired form is accepted. The audit skips its own file so those fixtures can
// contain raw os.Setenv calls.
func TestCMDBahaTestFilesRestoreEveryRawSetenv(t *testing.T) {
	files := cmdBahaTestFiles(t)
	sources := make(map[string]string, len(files))
	for _, file := range files {
		sources[file] = readTestFile(t, file)
	}
	inherited := packageLifecycleRestoreKeys(files, sources)
	for _, file := range files {
		if strings.HasSuffix(file, "test_environment_audit_test.go") {
			continue
		}
		assertRawSetenvCallsInSourceHaveRestoresWithInherited(t, file, sources[file], inherited)
	}
}

// TestCMDBahaTestEnvironmentAuditRejectsUnpairedSetenv proves the audit fails a
// raw os.Setenv without a paired restore and accepts each paired form.
func TestCMDBahaTestEnvironmentAuditRejectsUnpairedSetenv(t *testing.T) {
	root := t.TempDir()
	unpaired := filepath.Join(root, "unpaired_test.go")
	const unpairedSource = `package fixture

import "os"

func TestUnpaired(t *testing.T) {
	os.Setenv("BASEHARBOR_UNPAIRED", "value")
}
`
	unpairedGuarded := filepath.Join(root, "unpaired_guarded_test.go")
	const unpairedGuardedSource = `package fixture

import "os"

func TestUnpairedGuarded(t *testing.T) {
	if err := os.Setenv("BASEHARBOR_GUARDED", "value"); err != nil {
		t.Fatal(err)
	}
}
`
	unpairedClosure := filepath.Join(root, "unpaired_closure_test.go")
	const unpairedClosureSource = `package fixture

import (
	"os"
	"testing"
)

var unpairedClosureOther = os.Getenv("BASEHARBOR_OTHER")

func TestUnpairedClosure(t *testing.T) {
	_ = unpairedClosureOther
	f := func() {
		os.Setenv("BASEHARBOR_CLOSURE_UNPAIRED", unpairedClosureOther)
	}
	f()
}
`
	pairedUnsetenv := filepath.Join(root, "paired_test.go")
	const pairedUnsetenvSource = `package fixture

import (
	"os"
	"testing"
)

func TestPaired(t *testing.T) {
	os.Setenv("BASEHARBOR_PAIRED", "value")
	defer os.Unsetenv("BASEHARBOR_PAIRED")
}
`
	deferGetenv := filepath.Join(root, "defer_getenv_test.go")
	const deferGetenvSource = `package fixture

import (
	"os"
	"testing"
)

func TestDeferSetenvFromGetenv(t *testing.T) {
	defer os.Setenv("BASEHARBOR_DEFER", os.Getenv("BASEHARBOR_DEFER"))
	os.Setenv("BASEHARBOR_DEFER", "value")
}
`
	lookupEnvBranch := filepath.Join(root, "lookupenv_branch_test.go")
	const lookupEnvBranchSource = `package fixture

import "os"

func TestLookupEnvBranchRestore() {
	previous, present := os.LookupEnv("BASEHARBOR_LOOKUP")
	if present {
		defer os.Setenv("BASEHARBOR_LOOKUP", previous)
	} else {
		defer os.Unsetenv("BASEHARBOR_LOOKUP")
	}
	os.Setenv("BASEHARBOR_LOOKUP", "value")
}
`
	lookupEnvUnconditionalRestore := filepath.Join(root, "lookupenv_unconditional_restore_test.go")
	const lookupEnvUnconditionalRestoreSource = `package fixture

import (
	"os"
	"testing"
)

func TestLookupEnvUnconditionalRestore(t *testing.T) {
	previous, _ := os.LookupEnv("BASEHARBOR_LOOKUP_UNCONDITIONAL")
	os.Setenv("BASEHARBOR_LOOKUP_UNCONDITIONAL", "value")
	defer func() {
		os.Setenv("BASEHARBOR_LOOKUP_UNCONDITIONAL", previous)
	}()
}
`
	lookupEnvAfterMutation := filepath.Join(root, "lookupenv_after_mutation_test.go")
	const lookupEnvAfterMutationSource = `package fixture

import "os"

func TestLookupEnvAfterMutation() {
	os.Setenv("BASEHARBOR_LOOKUP_AFTER_MUTATION", "value")
	previous, present := os.LookupEnv("BASEHARBOR_LOOKUP_AFTER_MUTATION")
	if present {
		defer os.Setenv("BASEHARBOR_LOOKUP_AFTER_MUTATION", previous)
	} else {
		defer os.Unsetenv("BASEHARBOR_LOOKUP_AFTER_MUTATION")
	}
}
`
	unrelatedFuncRestore := filepath.Join(root, "unrelated_func_restore_test.go")
	const unrelatedFuncRestoreSource = `package fixture

import (
	"os"
	"testing"
)

func restoreEnvironmentElsewhere() {
	previous, present := os.LookupEnv("BASEHARBOR_UNRELATED_FUNC")
	if present {
		defer os.Setenv("BASEHARBOR_UNRELATED_FUNC", previous)
	} else {
		defer os.Unsetenv("BASEHARBOR_UNRELATED_FUNC")
	}
}

func TestUnpairedRestoreFromOtherFunction(t *testing.T) {
	os.Setenv("BASEHARBOR_UNRELATED_FUNC", "value")
}
`
	returnedClosureRestore := filepath.Join(root, "returned_closure_restore_test.go")
	const returnedClosureRestoreSource = `package fixture

import "os"

func TestReturnedClosureRestoreDoesNotCoverLaterMutation() {
	restoreBeforeReturn := func() {
		previous, present := os.LookupEnv("BASEHARBOR_RETURNED_CLOSURE")
		if present {
			defer os.Setenv("BASEHARBOR_RETURNED_CLOSURE", previous)
		} else {
			defer os.Unsetenv("BASEHARBOR_RETURNED_CLOSURE")
		}
	}
	restoreBeforeReturn()
	os.Setenv("BASEHARBOR_RETURNED_CLOSURE", "changed after the closure returned")
}
`
	inactiveClosureCapture := filepath.Join(root, "inactive_closure_capture_test.go")
	const inactiveClosureCaptureSource = `package fixture

import "os"

func TestInactiveClosureCaptureDoesNotRestoreOuterMutation() {
	var previous string
	var present bool
	capture := func() {
		previous, present := os.LookupEnv("BASEHARBOR_INACTIVE_CAPTURE")
		_, _ = previous, present
	}
	_ = capture
	defer func() {
		if present {
			os.Setenv("BASEHARBOR_INACTIVE_CAPTURE", previous)
		} else {
			os.Unsetenv("BASEHARBOR_INACTIVE_CAPTURE")
		}
	}()
	os.Setenv("BASEHARBOR_INACTIVE_CAPTURE", "value")
}
`
	deferredCaptureIsLate := filepath.Join(root, "deferred_capture_is_late_test.go")
	const deferredCaptureIsLateSource = `package fixture

import "os"

func TestDeferredCallbackLookupEnvCaptureIsTooLate() {
	defer func() {
		previous, present := os.LookupEnv("BASEHARBOR_DEFERRED_LATE_CAPTURE")
		if present {
			os.Setenv("BASEHARBOR_DEFERRED_LATE_CAPTURE", previous)
		} else {
			os.Unsetenv("BASEHARBOR_DEFERRED_LATE_CAPTURE")
		}
	}()
	os.Setenv("BASEHARBOR_DEFERRED_LATE_CAPTURE", "changed before deferred callback runs")
}
`
	helper := filepath.Join(root, "helper_test.go")
	const helperSource = `package fixture

import "os"

func setFromHelper() {
	_ = os.Setenv("BASEHARBOR_HELPER", "value")
}

func TestCallsHelper(t *testing.T) {
	setFromHelper()
}
`
	pairedDeferClosure := filepath.Join(root, "defer_closure_test.go")
	const pairedDeferClosureSource = `package fixture

import (
	"os"
	"testing"
)

func TestDeferClosure(t *testing.T) {
	previous, present := os.LookupEnv("BASEHARBOR_CLOSURE")
	defer func() {
		if present {
			os.Setenv("BASEHARBOR_CLOSURE", previous)
		} else {
			os.Unsetenv("BASEHARBOR_CLOSURE")
		}
	}()
	os.Setenv("BASEHARBOR_CLOSURE", "value")
}
`
	pairedCleanup := filepath.Join(root, "cleanup_test.go")
	const pairedCleanupSource = `package fixture

import (
	"os"
	"testing"
)

func TestCleanup(t *testing.T) {
	previous, present := os.LookupEnv("BASEHARBOR_CLEANUP")
	t.Cleanup(func() {
		if present {
			os.Setenv("BASEHARBOR_CLEANUP", previous)
		} else {
			os.Unsetenv("BASEHARBOR_CLEANUP")
		}
	})
	os.Setenv("BASEHARBOR_CLEANUP", "value")
}
`
	pairedDynamicMutation := filepath.Join(root, "paired_dynamic_mutation_test.go")
	const pairedDynamicMutationSource = `package fixture

import "os"

func TestDynamicMutationWithLookupEnvRestore() {
	previous, present := os.LookupEnv("BASEHARBOR_DYNAMIC_PAIRED")
	if present {
		defer os.Setenv("BASEHARBOR_DYNAMIC_PAIRED", previous)
	} else {
		defer os.Unsetenv("BASEHARBOR_DYNAMIC_PAIRED")
	}
	value := os.Getenv("BASEHARBOR_DYNAMIC_VALUE")
	if err := os.Setenv("BASEHARBOR_DYNAMIC_PAIRED", value); err != nil {
		panic(err)
	}
}
`
	unpairedDynamicMutation := filepath.Join(root, "unpaired_dynamic_mutation_test.go")
	const unpairedDynamicMutationSource = `package fixture

import "os"

func TestDynamicMutationWithoutRestore() {
	value := os.Getenv("BASEHARBOR_DYNAMIC_VALUE")
	os.Setenv("BASEHARBOR_DYNAMIC_UNPAIRED", value)
}
`
	pairedTSetenv := filepath.Join(root, "t_setenv_test.go")
	const pairedTSetenvSource = `package fixture

import "testing"

func TestTSetenv(t *testing.T) {
	t.Setenv("BASEHARBOR_TSETENV", "value")
}
`
	fixtures := []struct {
		path   string
		source string
		ok     bool
	}{
		{unpaired, unpairedSource, false},
		{unpairedGuarded, unpairedGuardedSource, false},
		{unpairedClosure, unpairedClosureSource, false},
		{helper, helperSource, false},
		{pairedUnsetenv, pairedUnsetenvSource, true},
		{deferGetenv, deferGetenvSource, false},
		{lookupEnvBranch, lookupEnvBranchSource, true},
		{lookupEnvUnconditionalRestore, lookupEnvUnconditionalRestoreSource, false},
		{lookupEnvAfterMutation, lookupEnvAfterMutationSource, false},
		{unrelatedFuncRestore, unrelatedFuncRestoreSource, false},
		{returnedClosureRestore, returnedClosureRestoreSource, false},
		{inactiveClosureCapture, inactiveClosureCaptureSource, false},
		{deferredCaptureIsLate, deferredCaptureIsLateSource, false},
		{pairedDeferClosure, pairedDeferClosureSource, true},
		{pairedCleanup, pairedCleanupSource, true},
		{pairedDynamicMutation, pairedDynamicMutationSource, true},
		{unpairedDynamicMutation, unpairedDynamicMutationSource, false},
		{pairedTSetenv, pairedTSetenvSource, true},
	}
	for _, fixture := range fixtures {
		if err := os.WriteFile(fixture.path, []byte(fixture.source), 0o600); err != nil {
			t.Fatal(err)
		}
		recorder := &recordingT{}
		assertRawSetenvCallsInSourceHaveRestores(recorder, filepath.Base(fixture.path), fixture.source)
		if fixture.ok && recorder.errorCount != 0 {
			t.Errorf("the audit rejected an already paired raw os.Setenv in %s: %v", filepath.Base(fixture.path), recorder.messages)
		}
		if !fixture.ok && recorder.errorCount == 0 {
			t.Errorf("the audit accepted an unpaired raw os.Setenv in %s", filepath.Base(fixture.path))
		}
	}
}

// TestEnvironmentAuditHandlesAliasedOSImport proves the audit resolves the
// local identifier of the "os" import instead of trusting the literal name. A
// file that imports the standard library under a different alias (for example
// `import env "os"` and `env.Setenv(...)`) must be treated exactly like the
// unaliased form: an unpaired alias-qualified Setenv is rejected and a paired
// one is accepted.
func TestEnvironmentAuditHandlesAliasedOSImport(t *testing.T) {
	root := t.TempDir()

	aliasedUnpaired := filepath.Join(root, "aliased_unpaired_test.go")
	const aliasedUnpairedSource = `package fixture

import env "os"

func TestAliasedUnpaired(t *testing.T) {
	env.Setenv("BASEHARBOR_ALIASED_UNPAIRED", "value")
}
`
	aliasedUnpairedGuarded := filepath.Join(root, "aliased_unpaired_guarded_test.go")
	const aliasedUnpairedGuardedSource = `package fixture

import env "os"

func TestAliasedUnpairedGuarded(t *testing.T) {
	if err := env.Setenv("BASEHARBOR_ALIASED_UNPAIDED_GUARDED", "value"); err != nil {
		t.Fatal(err)
	}
}
`
	aliasedPaired := filepath.Join(root, "aliased_paired_test.go")
	const aliasedPairedSource = `package fixture

import env "os"

func TestAliasedPaired(t *testing.T) {
	env.Setenv("BASEHARBOR_ALIASED_PAIRED", "value")
	defer env.Unsetenv("BASEHARBOR_ALIASED_PAIRED")
}
`
	aliasedPairedLookupEnv := filepath.Join(root, "aliased_paired_lookupenv_test.go")
	const aliasedPairedLookupEnvSource = `package fixture

import env "os"

func TestAliasedPairedLookupEnv(t *testing.T) {
	previous, present := env.LookupEnv("BASEHARBOR_ALIASED_LOOKUP")
	env.Setenv("BASEHARBOR_ALIASED_LOOKUP", "value")
	if present {
		defer env.Setenv("BASEHARBOR_ALIASED_LOOKUP", previous)
	} else {
		defer env.Unsetenv("BASEHARBOR_ALIASED_LOOKUP")
	}
}
`
	cases := []struct {
		path      string
		source    string
		expectErr bool
	}{
		{aliasedUnpaired, aliasedUnpairedSource, true},
		{aliasedUnpairedGuarded, aliasedUnpairedGuardedSource, true},
		{aliasedPaired, aliasedPairedSource, false},
		{aliasedPairedLookupEnv, aliasedPairedLookupEnvSource, false},
	}
	for _, c := range cases {
		if err := os.WriteFile(c.path, []byte(c.source), 0o600); err != nil {
			t.Fatal(err)
		}
		recorder := &recordingT{}
		assertRawSetenvCallsInSourceHaveRestores(recorder, filepath.Base(c.path), c.source)
		if c.expectErr && recorder.errorCount == 0 {
			t.Errorf("the audit accepted an unpaired aliased os.Setenv in %s: %v", filepath.Base(c.path), recorder.messages)
		}
		if !c.expectErr && recorder.errorCount != 0 {
			t.Errorf("the audit rejected an already paired aliased os.Setenv in %s: %v", filepath.Base(c.path), recorder.messages)
		}
	}
}

func TestRuntimeIntegrationTrustPlaneOncePreservesOnlyTestMainRestoreProof(t *testing.T) {
	files := cmdBahaTestFiles(t)
	sources := make(map[string]string, len(files))
	for _, file := range files {
		sources[file] = readTestFile(t, file)
	}
	inherited := packageLifecycleRestoreKeys(files, sources)
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		if !inherited["ensureRuntimeIntegrationTrustPlane"][key] {
			t.Fatalf("TestMain lifecycle no longer proves restore for %s", key)
		}
	}
	asynchronousSources := make(map[string]string, len(sources))
	for path, source := range sources {
		asynchronousSources[path] = strings.ReplaceAll(
			source, "ensureRuntimeIntegrationTrustPlane(t, ", "go ensureRuntimeIntegrationTrustPlane(t, ")
	}
	if proof := packageLifecycleRestoreKeys(files, asynchronousSources)["ensureRuntimeIntegrationTrustPlane"]; len(proof) != 0 {
		t.Fatalf("TestMain restore was inherited by asynchronous helper calls: %v", proof)
	}
	var path string
	for candidate := range sources {
		if strings.HasSuffix(candidate, "runtime_integration_test_support_test.go") {
			path = candidate
			break
		}
	}
	if path == "" {
		t.Fatal("runtime integration TestMain source is missing")
	}
	source := sources[path]
	recorder := &recordingT{}
	assertRawSetenvCallsInSourceHaveRestoresWithInherited(recorder, path, source, inherited)
	if recorder.errorCount != 0 {
		t.Fatalf("synchronous trust-plane Once.Do lost the proven TestMain restore: %v", recorder.messages)
	}

	for _, replacement := range []string{
		"otherOnce.Do(func()",
		"go runtimeIntegrationTrustPlaneOnce.Do(func()",
		"defer runtimeIntegrationTrustPlaneOnce.Do(func()",
	} {
		untrusted := strings.Replace(source, "runtimeIntegrationTrustPlaneOnce.Do(func()", replacement, 1)
		if untrusted == source {
			t.Fatalf("could not apply negative trust-plane fixture %q", replacement)
		}
		recorder := &recordingT{}
		assertRawSetenvCallsInSourceHaveRestoresWithInherited(recorder, path, untrusted, inherited)
		if recorder.errorCount == 0 {
			t.Errorf("the audit accepted XDG mutations in untrusted callback form %q", replacement)
		}
	}

	recorder = &recordingT{}
	assertRawSetenvCallsInSourceHaveRestores(recorder, path, source)
	if recorder.errorCount == 0 {
		t.Fatal("the audit accepted the callback without a package-lifecycle proof")
	}

	const inheritedGoMutation = `package main
import "os"
func ensureRuntimeIntegrationTrustPlane() {
	runtimeIntegrationTrustPlaneOnce.Do(func() {
		go os.Setenv("XDG_CONFIG_HOME", "async")
	})
}`
	const inheritedGoClosureMutation = `package main
import "os"
func ensureRuntimeIntegrationTrustPlane() {
	runtimeIntegrationTrustPlaneOnce.Do(func() {
		go func() { os.Setenv("XDG_DATA_HOME", "async") }()
	})
}`
	const inheritedMissingKeyMutation = `package main
import "os"
func ensureRuntimeIntegrationTrustPlane() {
	runtimeIntegrationTrustPlaneOnce.Do(func() {
		go os.Setenv("XDG_DATA_HOME", "async")
	})
}`
	proven := map[string]map[string]bool{
		"ensureRuntimeIntegrationTrustPlane": {
			"XDG_CONFIG_HOME": true,
			"XDG_DATA_HOME":   true,
		},
	}
	for _, fixture := range []struct {
		name   string
		source string
	}{
		{name: "go os.Setenv", source: inheritedGoMutation},
		{name: "go func Setenv", source: inheritedGoClosureMutation},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			recorder := &recordingT{}
			assertRawSetenvCallsInSourceHaveRestoresWithInherited(recorder, fixture.name, fixture.source, proven)
			if recorder.errorCount == 0 {
				t.Errorf("the audit inherited TestMain restore proof in asynchronous mutation %q", fixture.name)
			}
		})
	}
	partialProof := map[string]map[string]bool{
		"ensureRuntimeIntegrationTrustPlane": {"XDG_CONFIG_HOME": true},
	}
	recorder = &recordingT{}
	assertRawSetenvCallsInSourceHaveRestoresWithInherited(recorder, "missing inherited key", inheritedMissingKeyMutation, partialProof)
	if recorder.errorCount == 0 {
		t.Fatal("the audit treated an absent XDG_DATA_HOME lifecycle proof as a token.NoPos proof")
	}
}

type recordingT struct {
	errorCount int
	messages   []string
}

func (r *recordingT) Helper() {}

func (r *recordingT) Errorf(format string, args ...any) {
	r.errorCount++
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

type testReporter interface {
	Helper()
	Errorf(format string, args ...any)
}

func cmdBahaTestFiles(t testReporter) []string {
	t.Helper()
	var matches []string
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), "_test.go") {
			matches = append(matches, path)
		}
		return nil
	})
	if err != nil {
		t.Errorf("discover test files under cmd/baha: %v", err)
	}
	slices.Sort(matches)
	if len(matches) == 0 {
		t.Errorf("no _test.go files discovered in cmd/baha")
	}
	return matches
}

func readTestFile(t testReporter, path string) string {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("read %s: %v", path, err)
		return ""
	}
	return string(contents)
}

func assertRawSetenvCallsInSourceHaveRestores(t testReporter, path string, source string) {
	assertRawSetenvCallsInSourceHaveRestoresWithInherited(t, path, source, nil)
}

const packageLifecycleRestoreSentinel = "\x00package-lifecycle-restore:"

func assertRawSetenvCallsInSourceHaveRestoresWithInherited(t testReporter, path string, source string, inherited map[string]map[string]bool) {
	t.Helper()
	fileSet := token.NewFileSet()
	parsed, err := parser.ParseFile(fileSet, path, source, parser.ParseComments)
	if err != nil {
		t.Errorf("parse %s: %v", path, err)
		return
	}
	fileCaptured := capturedFileVariables(parsed)
	osAlias := osPackageAlias(parsed)
	for _, fn := range parsed.Decls {
		decl, ok := fn.(*ast.FuncDecl)
		if !ok || decl.Body == nil {
			continue
		}
		variableCaptured := localCapturedKeys(decl, osAlias)
		presenceCaptured := localLookupPresenceKeys(decl, osAlias)
		restores := restoreKeysInFunction(decl, variableCaptured, presenceCaptured, osAlias)
		for key := range inherited[decl.Name.Name] {
			if _, ok := restores[key]; !ok {
				restores[key] = token.NoPos
			}
			restores[packageLifecycleRestoreSentinel+key] = token.NoPos
		}
		checkRawSetenvCallsInBlock(t, fileSet, path, decl.Body, restores, false, nil, decl, osAlias, fileCaptured)
	}
}

// packageLifecycleRestoreKeys recognizes only the package's explicit TestMain
// wrapper: its runRuntimeIntegrationTestMain call restores the process roots
// after m.Run, and the two named shared fixture helpers run under that wrapper.
// This narrow exception does not transfer restores between arbitrary FuncDecls.
func packageLifecycleRestoreKeys(files []string, sources map[string]string) map[string]map[string]bool {
	functions := map[string]*ast.FuncDecl{}
	for _, path := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), path, sources[path], 0)
		if err != nil {
			return nil
		}
		for _, node := range parsed.Decls {
			if decl, ok := node.(*ast.FuncDecl); ok && decl.Recv == nil && decl.Body != nil {
				functions[decl.Name.Name] = decl
			}
		}
	}
	testMain, runner := functions["TestMain"], functions["runRuntimeIntegrationTestMain"]
	if testMain == nil || runner == nil || !functionCalls(testMain, "runRuntimeIntegrationTestMain") || !functionCalls(runner, "Run") {
		return nil
	}
	// The TestMain / runner fixtures always use the literal os package, never an
	// import alias, so pass "os" directly here.
	runnerKeys := restoreKeysInFunction(runner, localCapturedKeys(runner, "os"), localLookupPresenceKeys(runner, "os"), "os")
	finalRun := lastSelectorCall(runner, "Run")
	for key := range runnerKeys {
		if !hasRestoreBranchBefore(runner, key, finalRun) {
			delete(runnerKeys, key)
		}
	}
	inherited := map[string]map[string]bool{}
	for _, helper := range []string{"ensurePackageConfigIsolation", "ensureRuntimeIntegrationTrustPlane"} {
		decl := functions[helper]
		called := helper == "ensurePackageConfigIsolation" && functionCalls(runner, helper)
		if helper == "ensureRuntimeIntegrationTrustPlane" {
			called = calledFromTestFunction(files, sources, helper)
		}
		if decl == nil || !called {
			continue
		}
		keys := map[string]bool{}
		for key := range runnerKeys {
			if (helper == "ensurePackageConfigIsolation" && (key == "HOME" || key == "XDG_CONFIG_HOME" || key == "XDG_DATA_HOME")) ||
				(helper == "ensureRuntimeIntegrationTrustPlane" && (key == "XDG_CONFIG_HOME" || key == "XDG_DATA_HOME")) {
				keys[key] = true
			}
		}
		if len(keys) != 0 {
			inherited[helper] = keys
		}
	}
	if keys := inherited["ensurePackageConfigIsolation"]; len(keys) != 0 {
		callAt := functionCallPosition(runner, "ensurePackageConfigIsolation")
		for key := range keys {
			if !hasRestoreBranchBefore(runner, key, callAt) {
				delete(keys, key)
			}
		}
		if len(keys) == 0 {
			delete(inherited, "ensurePackageConfigIsolation")
		}
	}
	return inherited
}

func functionCallPosition(decl *ast.FuncDecl, name string) token.Pos {
	var position token.Pos
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		ident, isIdent := call.Fun.(*ast.Ident)
		if isIdent && ident.Name == name && (position == token.NoPos || call.Pos() < position) {
			position = call.Pos()
		}
		return true
	})
	return position
}

func lastSelectorCall(decl *ast.FuncDecl, method string) token.Pos {
	var last token.Pos
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if ok && selector.Sel.Name == method && call.Pos() > last {
			last = call.Pos()
		}
		return true
	})
	return last
}

func hasRestoreBranchBefore(decl *ast.FuncDecl, key string, before token.Pos) bool {
	if before == token.NoPos {
		return false
	}
	found := false
	presence := localLookupPresenceKeys(decl, "os")
	values := localCapturedKeys(decl, "os")
	inspectLexicalScope(decl.Body, func(node ast.Node) bool {
		branch, ok := node.(*ast.IfStmt)
		if ok && branch.Pos() < before {
			branchKey, valid := lookupEnvRestoreBranch(branch, values, presence, true, "os")
			captureAt := lookupEnvCapturePositionForBranch(decl, branch, true, "os")
			found = found || valid && branchKey == key && captureAt != token.NoPos && captureAt < branch.Pos()
		}
		return true
	})
	return found
}

func functionCalls(decl *ast.FuncDecl, name string) bool {
	called := false
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		ident, isIdent := call.Fun.(*ast.Ident)
		if isIdent && ident.Name == name {
			called = true
		}
		selector, isSelector := call.Fun.(*ast.SelectorExpr)
		if isSelector && selector.Sel.Name == name {
			called = true
		}
		return true
	})
	return called
}

func calledFromTestFunction(files []string, sources map[string]string, name string) bool {
	calledSynchronously := false
	for _, path := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), path, sources[path], 0)
		if err != nil {
			continue
		}
		for _, node := range parsed.Decls {
			decl, ok := node.(*ast.FuncDecl)
			if !ok || decl.Recv != nil || decl.Body == nil || decl.Name.Name == name {
				continue
			}
			called, synchronous := synchronousFunctionCall(decl, name)
			if called && (!strings.HasPrefix(decl.Name.Name, "Test") || !synchronous) {
				return false
			}
			if called {
				calledSynchronously = true
			}
		}
	}
	return calledSynchronously
}

func synchronousFunctionCall(decl *ast.FuncDecl, name string) (bool, bool) {
	synchronousCalls := map[*ast.CallExpr]bool{}
	inspectLexicalScope(decl.Body, func(node ast.Node) bool {
		statement, ok := node.(*ast.ExprStmt)
		if !ok {
			return true
		}
		call, ok := statement.X.(*ast.CallExpr)
		if !ok {
			return true
		}
		function, ok := call.Fun.(*ast.Ident)
		if ok && function.Name == name {
			synchronousCalls[call] = true
		}
		return true
	})
	found, synchronous := false, true
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		function, ok := call.Fun.(*ast.Ident)
		if ok && function.Name == name {
			found = true
			if !synchronousCalls[call] {
				synchronous = false
			}
		}
		return true
	})
	return found, synchronous
}

// inspectLexicalScope visits nodes in one function body but never enters a
// nested function literal. A nested closure's captures execute only if that
// closure is called; they cannot establish an enclosing function's saved
// environment state by source order alone.
func inspectLexicalScope(root ast.Node, visit func(ast.Node) bool) {
	ast.Inspect(root, func(node ast.Node) bool {
		if node == nil {
			return true
		}
		if _, ok := node.(*ast.FuncLit); ok {
			return false
		}
		return visit(node)
	})
}

// checkRawSetenvCalls walks a block for raw os.Setenv mutations. The inRestore
// flag marks whether the block sits inside a deferred or cleanup closure: a
// call there is the restore itself rather than a mutation needing one.
func checkRawSetenvCalls(t testReporter, fileSet *token.FileSet, path string, block *ast.BlockStmt, restores map[string]token.Pos, inRestore bool, decl *ast.FuncDecl, osAlias string, fileCaptured map[string]string) {
	t.Helper()
	checkRawSetenvCallsInBlock(t, fileSet, path, block, restores, inRestore, nil, decl, osAlias, fileCaptured)
}

// checkRawSetenvCallsInBlock walks a block; closure records the innermost
// enclosing function literal so a captured-variable restore can be resolved.
func checkRawSetenvCallsInBlock(t testReporter, fileSet *token.FileSet, path string, block *ast.BlockStmt, restores map[string]token.Pos, inRestore bool, closure *ast.FuncLit, decl *ast.FuncDecl, osAlias string, fileCaptured map[string]string) {
	t.Helper()
	for _, statement := range block.List {
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, statement, restores, inRestore, closure, decl, osAlias, fileCaptured)
	}
}

func checkRawSetenvCallsInStmtInClosure(t testReporter, fileSet *token.FileSet, path string, stmt ast.Stmt, restores map[string]token.Pos, inRestore bool, closure *ast.FuncLit, decl *ast.FuncDecl, osAlias string, fileCaptured map[string]string) {
	t.Helper()
	if stmt == nil {
		return
	}
	branchRestores := func(block *ast.BlockStmt) map[string]token.Pos {
		scoped := maps.Clone(restores)
		if block == nil || decl == nil {
			return scoped
		}
		scopeDecl := decl
		if closure != nil {
			scopeDecl = &ast.FuncDecl{Body: closure.Body}
		}
		for key, pos := range restoreKeysInBlock(scopeDecl, block, localCapturedKeys(scopeDecl, osAlias), localLookupPresenceKeys(scopeDecl, osAlias), osAlias) {
			scoped[key] = pos
		}
		return scoped
	}
	switch value := stmt.(type) {
	case *ast.BadStmt, *ast.EmptyStmt:
		return
	case *ast.AssignStmt:
		for _, expr := range value.Rhs {
			checkRawSetenvCallsInExpr(t, fileSet, path, expr, restores, inRestore, closure, decl, osAlias, fileCaptured)
		}
	case *ast.ExprStmt:
		if call, ok := value.X.(*ast.CallExpr); ok && closure == nil && !inRestore {
			if lit := runtimeIntegrationTrustPlaneOnceClosure(call, decl); lit != nil {
				scope := &ast.FuncDecl{Body: lit.Body}
				scopeRestores := restoreKeysInFunction(scope, localCapturedKeys(scope, osAlias), localLookupPresenceKeys(scope, osAlias), osAlias)
				for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
					if _, hasLocalRestore := scopeRestores[key]; hasLocalRestore {
						continue
					}
					if _, hasInheritedRestore := restores[packageLifecycleRestoreSentinel+key]; hasInheritedRestore {
						scopeRestores[key] = token.NoPos
						scopeRestores[packageLifecycleRestoreSentinel+key] = token.NoPos
					}
				}
				checkRawSetenvCallsInBlock(t, fileSet, path, lit.Body, scopeRestores, false, lit, decl, osAlias, fileCaptured)
				return
			}
		}
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, osAlias, fileCaptured)
	case *ast.IncDecStmt:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, osAlias, fileCaptured)
	case *ast.IfStmt:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Init, restores, inRestore, closure, decl, osAlias, fileCaptured)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Cond, restores, inRestore, closure, decl, osAlias, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Body, branchRestores(value.Body), inRestore, closure, decl, osAlias, fileCaptured)
		if block, ok := value.Else.(*ast.BlockStmt); ok {
			checkRawSetenvCallsInStmtInClosure(t, fileSet, path, block, branchRestores(block), inRestore, closure, decl, osAlias, fileCaptured)
		} else {
			checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Else, restores, inRestore, closure, decl, osAlias, fileCaptured)
		}
	case *ast.BlockStmt:
		checkRawSetenvCallsInBlock(t, fileSet, path, value, restores, inRestore, closure, decl, osAlias, fileCaptured)
	case *ast.LabeledStmt:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Stmt, restores, inRestore, closure, decl, osAlias, fileCaptured)
	case *ast.ForStmt:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Init, restores, inRestore, closure, decl, osAlias, fileCaptured)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Cond, restores, inRestore, closure, decl, osAlias, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Post, restores, inRestore, closure, decl, osAlias, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Body, branchRestores(value.Body), inRestore, closure, decl, osAlias, fileCaptured)
	case *ast.RangeStmt:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, osAlias, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Body, branchRestores(value.Body), inRestore, closure, decl, osAlias, fileCaptured)
	case *ast.SwitchStmt:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Init, restores, inRestore, closure, decl, osAlias, fileCaptured)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Tag, restores, inRestore, closure, decl, osAlias, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Body, restores, inRestore, closure, decl, osAlias, fileCaptured)
	case *ast.CaseClause:
		for _, expr := range value.List {
			checkRawSetenvCallsInExpr(t, fileSet, path, expr, restores, inRestore, closure, decl, osAlias, fileCaptured)
		}
		scoped := branchRestores(&ast.BlockStmt{List: value.Body})
		for _, body := range value.Body {
			checkRawSetenvCallsInStmtInClosure(t, fileSet, path, body, scoped, inRestore, closure, decl, osAlias, fileCaptured)
		}
	case *ast.TypeSwitchStmt:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Init, restores, inRestore, closure, decl, osAlias, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Assign, restores, inRestore, closure, decl, osAlias, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Body, restores, inRestore, closure, decl, osAlias, fileCaptured)
	case *ast.SelectStmt:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Body, restores, inRestore, closure, decl, osAlias, fileCaptured)
	case *ast.CommClause:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Comm, restores, inRestore, closure, decl, osAlias, fileCaptured)
		scoped := branchRestores(&ast.BlockStmt{List: value.Body})
		for _, body := range value.Body {
			checkRawSetenvCallsInStmtInClosure(t, fileSet, path, body, scoped, inRestore, closure, decl, osAlias, fileCaptured)
		}
	case *ast.GoStmt:
		// A goroutine body mutates the shared process environment concurrently:
		// it cannot inherit a package-lifecycle restore that runs when the
		// enclosing test process returns. A function literal gets only its own
		// lexical restore proof.
		if literal, ok := value.Call.Fun.(*ast.FuncLit); ok {
			scope := &ast.FuncDecl{Body: literal.Body}
			scopeRestores := restoreKeysInFunction(scope, localCapturedKeys(scope, osAlias), localLookupPresenceKeys(scope, osAlias), osAlias)
			checkRawSetenvCallsInBlock(t, fileSet, path, literal.Body, scopeRestores, false, literal, decl, osAlias, fileCaptured)
			return
		}
		goRestores := maps.Clone(restores)
		for key := range restores {
			if strings.HasPrefix(key, packageLifecycleRestoreSentinel) {
				inheritedKey := strings.TrimPrefix(key, packageLifecycleRestoreSentinel)
				delete(goRestores, key)
				delete(goRestores, inheritedKey)
			}
		}
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Call, goRestores, false, nil, decl, osAlias, fileCaptured)
	case *ast.DeferStmt:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Call, restores, true, closure, decl, osAlias, fileCaptured)
	case *ast.ReturnStmt:
		for _, expr := range value.Results {
			checkRawSetenvCallsInExpr(t, fileSet, path, expr, restores, inRestore, closure, decl, osAlias, fileCaptured)
		}
	}
}

func checkRawSetenvCallsInExpr(t testReporter, fileSet *token.FileSet, path string, expr ast.Expr, restores map[string]token.Pos, inRestore bool, closure *ast.FuncLit, decl *ast.FuncDecl, osAlias string, fileCaptured map[string]string) {
	t.Helper()
	if expr == nil {
		return
	}
	switch value := expr.(type) {
	case *ast.Ident, *ast.BasicLit:
		return
	case *ast.FuncLit:
		scopeRestores := restores
		if !inRestore {
			scope := &ast.FuncDecl{Body: value.Body}
			scopeRestores = restoreKeysInFunction(scope, localCapturedKeys(scope, osAlias), localLookupPresenceKeys(scope, osAlias), osAlias)
		}
		checkRawSetenvCallsInBlock(t, fileSet, path, value.Body, scopeRestores, inRestore, value, decl, osAlias, fileCaptured)
	case *ast.CallExpr:
		if isRawSetenvCall(value, osAlias) {
			position := fileSet.Position(value.Pos())
			key := environmentKeyLiteral(value)
			if key == "" {
				t.Errorf("%s:%d: raw os.Setenv with a non-literal key cannot be paired", path, position.Line)
				return
			}
			// A well-formed restore call is only the restore itself when the
			// walk reached it through defer; anywhere else it is a mutation
			// that still needs its pair.
			if !directEnvironmentSelector(value, osAlias) {
				t.Errorf("%s:%d: raw os.Setenv through an indirect function value cannot be paired", path, position.Line)
				return
			}
			// A dynamic value is normal for a mutation (e.g. a temporary root
			// created at runtime). It is only required to resolve the saved value
			// when this call itself is being used as the restore in a defer or
			// cleanup callback; ordinary mutations are validated against the
			// separately proven restore below.
			if inRestore && !constantValueArgument(value) && !restoresPreviousValue(value, closure, decl, fileCaptured) {
				t.Errorf("%s:%d: raw os.Setenv(%q, ...) is not a paired restore form: its value argument does not resolve the previous value of the same key", path, position.Line, key)
				return
			}
			restoreAt, paired := restores[key]
			if inRestore {
				if wellFormedRestore(value, osAlias) || (paired && restoresPreviousValue(value, closure, decl, fileCaptured)) {
					return
				}
				t.Errorf("%s:%d: deferred os.Setenv(%q, ...) does not preserve prior presence; use a LookupEnv Setenv/Unsetenv restore branch", path, position.Line, key)
				return
			}
			if !paired {
				t.Errorf("%s:%d: raw os.Setenv(%q, ...) has no paired restore (t.Setenv, defer os.Setenv or defer os.Unsetenv)", path, position.Line, key)
			} else if restoreAt != token.NoPos && restoreAt >= value.Pos() {
				t.Errorf("%s:%d: raw os.Setenv(%q, ...) is not preceded by its original-state capture and reachable restore", path, position.Line, key)
			}
			// A validated restore call has no nested mutation to inspect. A
			// constant-valued Setenv is a mutation, so walk its arguments too.
			if wellFormedRestore(value, osAlias) {
				return
			}
			for _, arg := range value.Args[1:] {
				checkRawSetenvCallsInExpr(t, fileSet, path, arg, restores, false, closure, decl, osAlias, fileCaptured)
			}
			return
		}
		if isCleanupCall(value) {
			for _, arg := range value.Args {
				checkRawSetenvCallsInExpr(t, fileSet, path, arg, restores, true, closure, decl, osAlias, fileCaptured)
			}
			return
		}
		for _, arg := range value.Args {
			checkRawSetenvCallsInExpr(t, fileSet, path, arg, restores, inRestore, closure, decl, osAlias, fileCaptured)
		}
	case *ast.BinaryExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, osAlias, fileCaptured)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Y, restores, inRestore, closure, decl, osAlias, fileCaptured)
	case *ast.ParenExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, osAlias, fileCaptured)
	case *ast.UnaryExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, osAlias, fileCaptured)
	case *ast.SelectorExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, osAlias, fileCaptured)
	case *ast.IndexExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, osAlias, fileCaptured)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Index, restores, inRestore, closure, decl, osAlias, fileCaptured)
	}
}

// runtimeIntegrationTrustPlaneOnceClosure preserves only the inherited
// TestMain restore proof while walking the one synchronous sync.Once.Do
// callback whose mutations are restored when runRuntimeIntegrationTestMain
// returns. The caller supplies inherited keys only after proving that exact
// TestMain lifecycle; arbitrary closures and returned/deferred callbacks do
// not inherit that authority.
func runtimeIntegrationTrustPlaneOnceClosure(call *ast.CallExpr, decl *ast.FuncDecl) *ast.FuncLit {
	if call == nil || decl == nil || decl.Name == nil || decl.Name.Name != "ensureRuntimeIntegrationTrustPlane" || len(call.Args) != 1 {
		return nil
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Do" {
		return nil
	}
	receiver, ok := selector.X.(*ast.Ident)
	if !ok || receiver.Name != "runtimeIntegrationTrustPlaneOnce" {
		return nil
	}
	lit, _ := call.Args[0].(*ast.FuncLit)
	return lit
}

// localCapturedKeys maps captures in this lexical function scope, excluding
// nested function literals, to the environment key. Callers must still prove
// the presence bit selects the matching Setenv/Unsetenv restore branch.
func localCapturedKeys(decl *ast.FuncDecl, osAlias string) map[string]string {
	captured := map[string]string{}
	if decl.Body == nil {
		return captured
	}
	inspectLexicalScope(decl.Body, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok || assign.Tok != token.DEFINE || len(assign.Rhs) != 1 {
			return true
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "LookupEnv" || len(assign.Lhs) < 2 {
			return true
		}
		key := stringLiteral(call.Args[0])
		if key == "" {
			return true
		}
		if ident, ok := assign.Lhs[0].(*ast.Ident); ok && ident.Name != "_" {
			captured[ident.Name] = key
		}
		return true
	})
	return captured
}

func localLookupPresenceKeys(decl *ast.FuncDecl, osAlias string) map[string]string {
	captured := map[string]string{}
	if decl.Body == nil {
		return captured
	}
	inspectLexicalScope(decl.Body, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok || assign.Tok != token.DEFINE || len(assign.Rhs) != 1 || len(assign.Lhs) < 2 {
			return true
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "LookupEnv" {
			return true
		}
		key := stringLiteral(call.Args[0])
		if key == "" {
			return true
		}
		if ident, ok := assign.Lhs[1].(*ast.Ident); ok && ident.Name != "_" {
			captured[ident.Name] = key
		}
		return true
	})
	return captured
}

// restoreKeysInFunction collects environment keys restored within this
// function through t.Setenv or a LookupEnv presence branch.
func restoreKeysInFunction(decl *ast.FuncDecl, variableCaptured, presenceCaptured map[string]string, osAlias string) map[string]token.Pos {
	return restoreKeysInBlock(decl, decl.Body, variableCaptured, presenceCaptured, osAlias)
}

func restoreKeysInBlock(decl *ast.FuncDecl, block *ast.BlockStmt, variableCaptured, presenceCaptured map[string]string, osAlias string) map[string]token.Pos {
	restores := map[string]token.Pos{}
	var inspect func(node ast.Node) bool
	inspect = func(node ast.Node) bool {
		switch value := node.(type) {
		case *ast.DeferStmt:
			if isSetenvNamedCall(value.Call, osAlias, "Unsetenv") {
				key := stringLiteral(value.Call.Args[0])
				if !hasLookupEnvPresence(presenceCaptured, key) {
					markUncapturedRestore(restores, key)
				}
				return false
			}
			if lit, ok := value.Call.Fun.(*ast.FuncLit); ok {
				// A deferred closure restores every captured key it touches
				// with an explicit os.Setenv/os.Unsetenv, regardless of what
				// other teardown logic the closure performs. An inline bare
				// mutation like func() { os.Setenv(k, "value"); os.Exit(0) }()
				// is not a capture and never counts.
				markRestoreClosureKeys(restores, lit, decl, variableCaptured, presenceCaptured, osAlias)
				return false
			}
			// A deferred closure with any other shape is not a paired restore;
			// its body is not inspected for restore claims at all.
			return false
		case *ast.IfStmt:
			if foundKey, valid := lookupEnvRestoreBranch(value, variableCaptured, presenceCaptured, true, osAlias); valid {
				if captureAt := lookupEnvCapturePositionForBranch(decl, value, true, osAlias); captureAt != token.NoPos {
					markRestorePosition(restores, foundKey, captureAt)
				}
				return false
			}
			// An arbitrary conditional branch is not guaranteed to execute and
			// cannot establish a restore for the enclosing function.
			inspect(value.Init)
			return false
		case *ast.BlockStmt:
			for _, statement := range value.List {
				inspect(statement)
			}
			return false
		case *ast.LabeledStmt:
			inspect(value.Stmt)
			return false
		case *ast.ForStmt:
			inspect(value.Init)
			return false
		case *ast.RangeStmt:
			return false
		case *ast.SwitchStmt:
			inspect(value.Init)
			return false
		case *ast.CaseClause:
			for _, body := range value.Body {
				inspect(body)
			}
			return false
		case *ast.TypeSwitchStmt:
			inspect(value.Assign)
			return false
		case *ast.SelectStmt:
			return false
		case *ast.CommClause:
			inspect(value.Comm)
			for _, body := range value.Body {
				inspect(body)
			}
			return false
		case *ast.FuncLit:
			// A restore deferred inside a returned or completed closure belongs
			// to that closure's execution scope. It cannot restore a later
			// mutation in this enclosing function. Deferred and t.Cleanup
			// callback literals are handled explicitly at their registration
			// sites above; the checker builds their own scope when it visits them.
			return false
		case *ast.AssignStmt:
			for _, expr := range value.Rhs {
				inspect(expr)
			}
			return false
		case *ast.ExprStmt:
			inspect(value.X)
			return false
		case *ast.ReturnStmt:
			for _, expr := range value.Results {
				inspect(expr)
			}
			return false
		case *ast.CallExpr:
			if isSetenvNamedCall(value, "t", "Setenv") {
				markKey(restores, value)
				return false
			}
			if isCleanupCall(value) {
				// A t.Cleanup closure restores every captured key it touches
				// with an explicit os.Setenv/os.Unsetenv; see the deferred
				// closure rule above. Uncaptured inline mutations never count.
				for _, arg := range value.Args {
					if lit, ok := arg.(*ast.FuncLit); ok {
						markRestoreClosureKeys(restores, lit, decl, variableCaptured, presenceCaptured, osAlias)
					}
				}
				return false
			}
			for _, arg := range value.Args {
				inspect(arg)
			}
			return false
		}
		return true
	}
	inspect(block)
	return restores
}

// restoreClosureShape reports whether a deferred or t.Cleanup closure performs
// paired restores of captured values and nothing else: guarded or direct
// os.Setenv / os.Unsetenv restore statements (their value argument resolves
// the previous value through os.Getenv of the same key or through a variable
// captured earlier in the body or function), the os.Getenv / os.LookupEnv
// capture statements they rely on, and the plain error branches of a guarded
// restore. A closure with any other content is not a paired restore form.
func restoreClosureShape(lit *ast.FuncLit, bodyCaptured map[string]bool) bool {
	if lit.Body == nil || len(lit.Body.List) == 0 {
		return false
	}
	captured := maps.Clone(bodyCaptured)
	for _, statement := range lit.Body.List {
		if key, ok := captureStatementKey(statement); ok {
			captured[key] = true
		}
	}
	restored := 0
	for _, statement := range lit.Body.List {
		if isRestoreStatementWithCaptured(statement, captured) {
			restored++
			continue
		}
		if isCaptureStatement(statement) || isRestoreErrorBranch(statement) {
			continue
		}
		// A guarded restore whose error branch sits in a `var err error`
		// declaration block: the os.Setenv call inside the guarded form is a
		// restore statement and its key counts.
		if claimRestoreKeys(statement, captured) {
			continue
		}
		return false
	}
	return restored > 0
}

// claimRestoreKeys accepts statements that restore a captured key while doing
// other teardown bookkeeping: the guarded `if err := os.Setenv(...); err != nil
// {...}` form is checked by isRestoreStatementWithCaptured; this helper covers
// a plain statement block that contains such a restore call for a captured key.
func claimRestoreKeys(statement ast.Stmt, captured map[string]bool) bool {
	claims := false
	ast.Inspect(statement, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if !isSetenvNamedCall(call, "os", "Setenv") && !isSetenvNamedCall(call, "os", "Unsetenv") {
			return true
		}
		key := stringLiteral(call.Args[0])
		if key != "" && captured[key] {
			claims = true
		}
		return true
	})
	return claims
}

// isCaptureStatement matches `x := os.Getenv(key)` and
// `x, ok := os.LookupEnv(key)` style capture statements.
func isCaptureStatement(statement ast.Stmt) bool {
	_, ok := captureStatementKey(statement)
	return ok
}

func captureStatementKey(statement ast.Stmt) (string, bool) {
	assign, ok := statement.(*ast.AssignStmt)
	if !ok || len(assign.Rhs) != 1 {
		return "", false
	}
	call, ok := assign.Rhs[0].(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return "", false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (selector.Sel.Name != "Getenv" && selector.Sel.Name != "LookupEnv") {
		return "", false
	}
	key := stringLiteral(call.Args[0])
	return key, key != ""
}

// isRestoreStatementWithCaptured accepts a restore statement whose value
// argument is a variable captured from the environment.
func isRestoreStatementWithCaptured(statement ast.Stmt, captured map[string]bool) bool {
	if isRestoreStatement(statement) {
		return true
	}
	extract := func(call *ast.CallExpr) bool {
		if isSetenvNamedCall(call, "os", "Unsetenv") {
			return captured[stringLiteral(call.Args[0])]
		}
		if !isSetenvNamedCall(call, "os", "Setenv") {
			return false
		}
		key := stringLiteral(call.Args[0])
		if key == "" || !captured[key] {
			return false
		}
		ident, ok := call.Args[1].(*ast.Ident)
		return ok && ident.Name != "_"
	}
	switch value := statement.(type) {
	case *ast.ExprStmt:
		if call, ok := value.X.(*ast.CallExpr); ok {
			return extract(call)
		}
	case *ast.AssignStmt:
		for _, expr := range value.Rhs {
			if call, ok := expr.(*ast.CallExpr); ok {
				if extract(call) {
					continue
				}
			}
			return false
		}
		return true
	case *ast.IfStmt:
		if value.Else != nil || value.Body == nil || value.Init == nil {
			return false
		}
		assign, ok := value.Init.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 {
			return false
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok || !extract(call) {
			return false
		}
		for _, bodyStatement := range value.Body.List {
			switch bodyStatement.(type) {
			case *ast.AssignStmt, *ast.IfStmt, *ast.ExprStmt, *ast.ReturnStmt:
				continue
			}
			return false
		}
		return true
	}
	return false
}

// capturedFileVariables maps every package-level variable of the file that
// holds the previous value of an environment key (`var name = os.Getenv(key)`
// or `var name, ok = os.LookupEnv(key)`) to that key.
func capturedFileVariables(parsed *ast.File) map[string]string {
	captured := map[string]string{}
	for _, decl := range parsed.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || len(value.Values) != 1 || len(value.Names) == 0 {
				continue
			}
			call, ok := value.Values[0].(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				continue
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "LookupEnv" || len(value.Names) < 2 {
				continue
			}
			key := stringLiteral(call.Args[0])
			if key == "" {
				continue
			}
			if value.Names[0].Name != "_" {
				captured[value.Names[0].Name] = key
			}
		}
	}
	return captured
}

// restoreCallKey reports the environment key a well-formed restore call
// recovers: an os.Unsetenv of a captured key or an os.Setenv of a captured
// value for that key.
func restoreCallKey(call *ast.CallExpr, captured map[string]bool) string {
	if isSetenvNamedCall(call, "os", "Unsetenv") {
		key := stringLiteral(call.Args[0])
		if captured[key] {
			return key
		}
		return ""
	}
	if !isSetenvNamedCall(call, "os", "Setenv") {
		return ""
	}
	key := stringLiteral(call.Args[0])
	if key == "" {
		return ""
	}
	switch value := call.Args[1].(type) {
	case *ast.CallExpr:
		return ""
	case *ast.Ident:
		if value.Name == "_" || value.Name == "err" {
			return ""
		}
		if captured[key] {
			return key
		}
		return ""
	}
	return ""
}

// isRestoreErrorBranch accepts the `if err != nil { ... }` error report that
// follows a guarded os.Setenv/os.Unsetenv restore inside a restore closure.
func isRestoreErrorBranch(statement ast.Stmt) bool {
	ifStmt, ok := statement.(*ast.IfStmt)
	if !ok || ifStmt.Init != nil || ifStmt.Else != nil || ifStmt.Body == nil {
		return false
	}
	binary, ok := ifStmt.Cond.(*ast.BinaryExpr)
	if !ok || binary.Op != token.NEQ {
		return false
	}
	ident, ok := binary.X.(*ast.Ident)
	if !ok || ident.Name != "err" {
		return false
	}
	for _, bodyStatement := range ifStmt.Body.List {
		switch bodyStatement.(type) {
		case *ast.AssignStmt, *ast.IfStmt, *ast.ExprStmt, *ast.ReturnStmt:
			continue
		}
		return false
	}
	return true
}

func isRestoreStatement(statement ast.Stmt) bool {
	switch value := statement.(type) {
	case *ast.ExprStmt:
		if call, ok := value.X.(*ast.CallExpr); ok {
			return isRestoreCall(call)
		}
	case *ast.AssignStmt:
		for _, expr := range value.Rhs {
			if call, ok := expr.(*ast.CallExpr); ok {
				if isRestoreCall(call) {
					continue
				}
			}
			return false
		}
		return true
	case *ast.IfStmt:
		if value.Else != nil || value.Body == nil {
			return false
		}
		if value.Init != nil {
			assign, ok := value.Init.(*ast.AssignStmt)
			if !ok || len(assign.Rhs) != 1 {
				return false
			}
			call, ok := assign.Rhs[0].(*ast.CallExpr)
			if !ok || !isRestoreCall(call) {
				return false
			}
		} else {
			binary, ok := value.Cond.(*ast.BinaryExpr)
			if !ok || binary.Op != token.NEQ {
				return false
			}
			ident, ok := binary.X.(*ast.Ident)
			if !ok || ident.Name != "err" {
				return false
			}
		}
		// The body only reports the restore error through simple statements.
		for _, bodyStatement := range value.Body.List {
			switch bodyStatement.(type) {
			case *ast.AssignStmt, *ast.IfStmt, *ast.ExprStmt, *ast.ReturnStmt:
				continue
			}
			return false
		}
		return true
	}
	return false
}

// isRestoreCall reports whether the call is a well-formed paired restore: an
// os.Unsetenv or an os.Setenv whose value argument resolves the previous
// value through os.Getenv of the same key or a captured variable.
func isRestoreCall(call *ast.CallExpr) bool {
	if isSetenvNamedCall(call, "os", "Unsetenv") {
		return len(call.Args) == 1 && stringLiteral(call.Args[0]) != ""
	}
	if !isSetenvNamedCall(call, "os", "Setenv") || len(call.Args) != 2 {
		return false
	}
	key := stringLiteral(call.Args[0])
	if key == "" {
		return false
	}
	return restoresSameKey(call.Args[1], key)
}

// restoresSameKey reports whether an inline value expression can restore the
// original state of a key. Getenv alone cannot preserve whether it was absent.
func restoresSameKey(_ ast.Expr, _ string) bool {
	// Getenv cannot distinguish an originally absent variable from one set to
	// an empty value. A valid restore must capture LookupEnv's presence bit and
	// defer the matching Setenv or Unsetenv branch.
	return false
}

// restoreValueArgument reports whether the expression resolves a previous
// environment value through os.Getenv of a literal key.
func restoreValueArgument(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Getenv" {
		return false
	}
	return stringLiteral(call.Args[0]) != ""
}

// directEnvironmentSelector reports whether the call's function expression is
// the literal os.Setenv / os.Unsetenv selector, not an aliased function value.
// osPackageAlias resolves the local identifier that imports the "os" package,
// defaulting to "os" when no import alias is in effect. It resolves the import
// path of every import in the file instead of trusting the identifier name, so
// an aliased import (for example `import env "os"; env.Setenv(...)`) is still
// treated as the standard-library os package by the Setenv audit. A third-party
// package named identically to "os" can never shadow the standard library here,
// because the path comparison is against the literal "os" import path.
func osPackageAlias(parsed *ast.File) string {
	for _, imp := range parsed.Imports {
		if imp.Path != nil && imp.Path.Kind == token.STRING && imp.Path.Value == `"os"` {
			if imp.Name != nil && imp.Name.Name != "" {
				return imp.Name.Name
			}
			return "os"
		}
	}
	return "os"
}

// directEnvironmentSelector reports whether the call's function expression is
// the literal os.Setenv / os.Unsetenv selector, not an aliased function value.
func directEnvironmentSelector(call *ast.CallExpr, osAlias string) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := selector.X.(*ast.Ident)
	return ok && ident.Name == osAlias
}

// wellFormedRestore reports whether the call is an explicit restore of an
// originally absent key. Setenv(Getenv(key)) cannot preserve absence.
func wellFormedRestore(call *ast.CallExpr, osAlias string) bool {
	if isSetenvNamedCall(call, osAlias, "Unsetenv") {
		return len(call.Args) == 1 && stringLiteral(call.Args[0]) != ""
	}
	return false
}

// capturesKeyInto reports whether the identifier is bound by the value result
// of LookupEnv for exactly this key.
func capturesKeyInto(lit *ast.FuncLit, name string, key string) bool {
	if lit == nil || lit.Body == nil {
		return false
	}
	found := false
	inspectLexicalScope(lit.Body, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 || assign.Tok != token.DEFINE {
			return true
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "LookupEnv" || len(assign.Lhs) < 2 {
			return true
		}
		if stringLiteral(call.Args[0]) != key {
			return true
		}
		if ident, ok := assign.Lhs[0].(*ast.Ident); ok && ident.Name == name {
			found = true
		}
		return true
	})
	return found
}

// packageCapturesKeyInto reports whether a package-level variable of this file
// holds the previous value of exactly this key (`var name = os.Getenv(key)`).
func packageCapturesKeyInto(captured map[string]string, name string, key string) bool {
	return captured[name] == key
}

// restoreCallStatements returns the explicit restore calls of a statement:
// direct or guarded os.Setenv with a previous-value argument (os.Getenv or a
// variable) and os.Unsetenv. A constant-valued os.Setenv is a mutation, not a
// restore, and is never returned.
func restoreCallStatements(statement ast.Stmt) []*ast.CallExpr {
	collect := func(expr ast.Expr) []*ast.CallExpr {
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return nil
		}
		if isSetenvNamedCall(call, "os", "Unsetenv") {
			return []*ast.CallExpr{call}
		}
		if isSetenvNamedCall(call, "os", "Setenv") && len(call.Args) == 2 {
			switch call.Args[1].(type) {
			case *ast.BasicLit:
				return nil
			}
			return []*ast.CallExpr{call}
		}
		return nil
	}
	switch value := statement.(type) {
	case *ast.ExprStmt:
		return collect(value.X)
	case *ast.AssignStmt:
		var calls []*ast.CallExpr
		for _, expr := range value.Rhs {
			calls = append(calls, collect(expr)...)
		}
		return calls
	case *ast.IfStmt:
		if value.Init != nil {
			if assign, ok := value.Init.(*ast.AssignStmt); ok {
				var calls []*ast.CallExpr
				for _, expr := range assign.Rhs {
					calls = append(calls, collect(expr)...)
				}
				return calls
			}
		}
	}
	return nil
}

// restoresSameKeyArgument reports whether the call restores exactly this key:
// an os.Unsetenv(key) or an os.Setenv whose value argument resolves the
// previous value of the same key through os.Getenv / os.LookupEnv.
func restoresSameKeyArgument(call *ast.CallExpr, key string) bool {
	if isSetenvNamedCall(call, "os", "Unsetenv") {
		return true
	}
	if !isSetenvNamedCall(call, "os", "Setenv") || len(call.Args) != 2 {
		return false
	}
	return restoresSameKey(call.Args[1], key)
}

// constantValueArgument reports whether an os.Setenv call carries a literal
// value (a mutation such as os.Setenv(key, "value")) rather than a previous
// value.
func constantValueArgument(call *ast.CallExpr) bool {
	if len(call.Args) != 2 {
		return false
	}
	basic, ok := call.Args[1].(*ast.BasicLit)
	return ok && basic.Kind == token.STRING
}

// restoresPreviousValue reports whether an os.Setenv call restores the same key
// from a previous value: an inline os.Getenv(key) argument, or an identifier
// the enclosing function or closure binds to os.LookupEnv(key)/os.Getenv(key).
func restoresPreviousValue(call *ast.CallExpr, closure *ast.FuncLit, decl *ast.FuncDecl, fileCaptured map[string]string) bool {
	if len(call.Args) != 2 {
		return false
	}
	key := stringLiteral(call.Args[0])
	if key == "" {
		return false
	}
	switch value := call.Args[1].(type) {
	case *ast.CallExpr:
		return restoresSameKey(value, key)
	case *ast.Ident:
		if value.Name == "_" || value.Name == "err" {
			return false
		}
		if closure != nil && capturesKeyInto(closure, value.Name, key) {
			return true
		}
		if declCapturesKey(decl, value.Name, key) {
			return true
		}
		return fileCaptured[value.Name] == key
	}
	return false
}

// declCapturesKey reports whether the function (or a deferred closure inside
// it) binds the named variable to the previous value of exactly this key.
func declCapturesKey(decl *ast.FuncDecl, name string, key string) bool {
	if decl == nil || decl.Body == nil {
		return false
	}
	found := false
	inspectLexicalScope(decl.Body, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok || assign.Tok != token.DEFINE || len(assign.Rhs) != 1 {
			return true
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "LookupEnv" || len(assign.Lhs) < 2 {
			return true
		}
		if stringLiteral(call.Args[0]) != key {
			return true
		}
		if ident, ok := assign.Lhs[0].(*ast.Ident); ok && ident.Name == name {
			found = true
		}
		return true
	})
	return found
}

func isCleanupCall(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Cleanup" {
		return false
	}
	ident, ok := selector.X.(*ast.Ident)
	return ok && ident.Name == "t"
}

// markRestoreClosureKeys recognizes LookupEnv presence branches in deferred or
// cleanup closures. A captured value by itself is insufficient because it
// cannot distinguish an absent variable from an empty one.
func markRestoreClosureKeys(restores map[string]token.Pos, lit *ast.FuncLit, decl *ast.FuncDecl, variableCaptured, presenceCaptured map[string]string, osAlias string) {
	closureScope := &ast.FuncDecl{Body: lit.Body}
	closureValues := localCapturedKeys(closureScope, osAlias)
	closurePresence := localLookupPresenceKeys(closureScope, osAlias)
	// A closure restore is accepted only when presence selects Setenv(previous)
	// or Unsetenv. LookupEnv executed in this callback runs at cleanup time,
	// after the enclosing mutation, so it cannot prove the original state.
	for _, statement := range lit.Body.List {
		if conditional, ok := statement.(*ast.IfStmt); ok {
			previous, present := restoreBranchCaptureNames(conditional, false, osAlias)
			if previous == "" || present == "" || closureValues[previous] != "" || closurePresence[present] != "" {
				continue
			}
			if key, valid := lookupEnvRestoreBranch(conditional, variableCaptured, presenceCaptured, false, osAlias); valid {
				if captureAt := lookupEnvCapturePositionForBranch(decl, conditional, false, osAlias); captureAt != token.NoPos {
					markRestorePosition(restores, key, captureAt)
				}
			}
		}
	}
}

func restoreBranchCaptureNames(branch *ast.IfStmt, deferred bool, osAlias string) (string, string) {
	if branch == nil {
		return "", ""
	}
	present, ok := branch.Cond.(*ast.Ident)
	if !ok || len(branch.Body.List) != 1 {
		return "", ""
	}
	setenv := restoreBranchCall(branch.Body.List[0], deferred)
	if !isSetenvNamedCall(setenv, osAlias, "Setenv") || len(setenv.Args) != 2 {
		return "", ""
	}
	previous, ok := setenv.Args[1].(*ast.Ident)
	if !ok {
		return "", ""
	}
	return previous.Name, present.Name
}

func lookupEnvCapturePositionForBranch(decl *ast.FuncDecl, branch *ast.IfStmt, deferred bool, osAlias string) token.Pos {
	if decl == nil || decl.Body == nil {
		return token.NoPos
	}
	// Search only this function's lexical body. Nested function literals do not
	// execute at their source position and cannot prove an earlier capture.
	present, ok := branch.Cond.(*ast.Ident)
	if !ok || len(branch.Body.List) != 1 || branch.Else == nil {
		return token.NoPos
	}
	setenv := restoreBranchCall(branch.Body.List[0], deferred)
	if !isSetenvNamedCall(setenv, osAlias, "Setenv") || len(setenv.Args) != 2 {
		return token.NoPos
	}
	previous, ok := setenv.Args[1].(*ast.Ident)
	if !ok || previous.Name == "_" {
		return token.NoPos
	}
	key := stringLiteral(setenv.Args[0])
	var captureAt token.Pos
	inspectLexicalScope(decl.Body, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok || assign.Tok != token.DEFINE || len(assign.Lhs) < 2 || len(assign.Rhs) != 1 {
			return true
		}
		value, valueOK := assign.Lhs[0].(*ast.Ident)
		presence, presenceOK := assign.Lhs[1].(*ast.Ident)
		call, callOK := assign.Rhs[0].(*ast.CallExpr)
		if !valueOK || !presenceOK || !callOK || value.Name != previous.Name || presence.Name != present.Name || len(call.Args) != 1 {
			return true
		}
		selector, selectorOK := call.Fun.(*ast.SelectorExpr)
		if selectorOK && selector.Sel.Name == "LookupEnv" && stringLiteral(call.Args[0]) == key &&
			call.Pos() < branch.Pos() && (captureAt == token.NoPos || call.Pos() > captureAt) {
			captureAt = call.Pos()
		}
		return true
	})
	if captureAt == token.NoPos || captureAt >= branch.Pos() {
		return token.NoPos
	}
	return captureAt
}

func markRestorePosition(restores map[string]token.Pos, key string, position token.Pos) {
	if key == "" || position == token.NoPos {
		return
	}
	if current, ok := restores[key]; !ok || current == token.NoPos || position < current {
		restores[key] = position
	}
}

func markUncapturedRestore(restores map[string]token.Pos, key string) {
	if key == "" {
		return
	}
	if _, ok := restores[key]; !ok {
		// Preserve the established fixture form that explicitly cleans a
		// temporary key to absent without claiming a LookupEnv capture.
		restores[key] = token.NoPos
	}
}

func hasLookupEnvPresence(captured map[string]string, key string) bool {
	for _, capturedKey := range captured {
		if capturedKey == key {
			return true
		}
	}
	return false
}

func lookupEnvRestoreBranch(statement *ast.IfStmt, values, presence map[string]string, deferred bool, osAlias string) (string, bool) {
	condition, ok := statement.Cond.(*ast.Ident)
	if !ok || statement.Init != nil || statement.Else == nil {
		return "", false
	}
	elseBlock, ok := statement.Else.(*ast.BlockStmt)
	if !ok {
		return "", false
	}
	key, ok := presence[condition.Name]
	if !ok {
		return "", false
	}
	if len(statement.Body.List) != 1 || len(elseBlock.List) != 1 {
		return "", false
	}
	setenv := restoreBranchCall(statement.Body.List[0], deferred)
	unsetenv := restoreBranchCall(elseBlock.List[0], deferred)
	if !isSetenvNamedCall(setenv, osAlias, "Setenv") || stringLiteral(setenv.Args[0]) != key ||
		!isSetenvNamedCall(unsetenv, osAlias, "Unsetenv") || stringLiteral(unsetenv.Args[0]) != key {
		return "", false
	}
	previous, ok := setenv.Args[1].(*ast.Ident)
	if !ok || values[previous.Name] != key {
		return "", false
	}
	return key, true
}

func restoreBranchCall(statement ast.Stmt, deferred bool) *ast.CallExpr {
	if deferred {
		deferStmt, ok := statement.(*ast.DeferStmt)
		if !ok {
			return nil
		}
		return deferStmt.Call
	}
	return singleCallStatement(statement)
}

func singleCallStatement(statement ast.Stmt) *ast.CallExpr {
	switch value := statement.(type) {
	case *ast.ExprStmt:
		call, _ := value.X.(*ast.CallExpr)
		return call
	case *ast.AssignStmt:
		if len(value.Rhs) == 1 {
			call, _ := value.Rhs[0].(*ast.CallExpr)
			return call
		}
	}
	return nil
}

func markKey(restores map[string]token.Pos, call *ast.CallExpr) {
	if len(call.Args) > 0 {
		if key := stringLiteral(call.Args[0]); key != "" {
			markRestorePosition(restores, key, call.Pos())
		}
	}
}

func isRawSetenvCall(call *ast.CallExpr, osAlias string) bool {
	return isSetenvNamedCall(call, osAlias, "Setenv")
}

func isSetenvNamedCall(call *ast.CallExpr, packageAlias, method string) bool {
	if call == nil {
		return false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != method {
		return false
	}
	if method == "Setenv" && len(call.Args) != 2 {
		return false
	}
	if method == "Unsetenv" && len(call.Args) != 1 {
		return false
	}
	ident, ok := selector.X.(*ast.Ident)
	return ok && ident.Name == packageAlias
}

func environmentKeyLiteral(call *ast.CallExpr) string {
	return stringLiteral(call.Args[0])
}

func stringLiteral(expr ast.Expr) string {
	basic, ok := expr.(*ast.BasicLit)
	if !ok || basic.Kind != token.STRING {
		return ""
	}
	value, err := strconv.Unquote(basic.Value)
	if err != nil {
		return ""
	}
	return value
}

// captureEnvironmentRestore pins the given environment keys for the running
// test: the values present at call time are restored at cleanup, so every raw
// os.Setenv inside the body is paired by construction. Used by TestMain and the
// runtime-integration bootstrap path, which mutate ambient roots for the whole
// package run and cannot use t.Setenv.
func captureEnvironmentRestore(t *testing.T, keys ...string) {
	t.Helper()
	before := maps.Clone(environmentSnapshot())
	t.Cleanup(func() { restoreEnvironmentKeys(before, keys...) })
}

// captureEnvironmentRestoreFunc is captureEnvironmentRestore for callers that
// must own the restore callback explicitly, such as the runtime-integration
// trust-plane bootstrap that runs once per process.
func captureEnvironmentRestoreFunc(t *testing.T, keys ...string) func() {
	t.Helper()
	before := maps.Clone(environmentSnapshot())
	return func() { restoreEnvironmentKeys(before, keys...) }
}

func restoreEnvironmentKeys(before map[string]string, keys ...string) {
	if len(keys) == 0 {
		keys = slices.Sorted(maps.Keys(before))
	}
	for _, key := range keys {
		if value, ok := before[key]; ok {
			_ = os.Setenv(key, value)
			continue
		}
		_ = os.Unsetenv(key)
	}
}

func environmentSnapshot() map[string]string {
	values := map[string]string{}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	return values
}

func TestEnvironmentAuditRejectsConditionalRestoreOutsideScope(t *testing.T) {
	for name, statement := range map[string]string{
		"constant-false":       `if false { if present { defer os.Setenv("EXAMPLE", previous) } else { defer os.Unsetenv("EXAMPLE") } }`,
		"conditional":          `if os.Getenv("ENABLE") == "1" { if present { defer os.Setenv("EXAMPLE", previous) } else { defer os.Unsetenv("EXAMPLE") } }`,
		"loop":                 `for false { if present { defer os.Setenv("EXAMPLE", previous) } else { defer os.Unsetenv("EXAMPLE") } }`,
		"deferred-conditional": `defer func(){ if os.Getenv("ENABLE") == "1" { if present { os.Setenv("EXAMPLE", previous) } else { os.Unsetenv("EXAMPLE") } } }()`,
		"switch":               `switch os.Getenv("ENABLE") { case "yes": if present { defer os.Setenv("EXAMPLE", previous) } else { defer os.Unsetenv("EXAMPLE") } }`,
	} {
		t.Run(name, func(t *testing.T) {
			source := `package fixture
import("os";"testing")
func TestUnrestored(t *testing.T) { previous,present:=os.LookupEnv("EXAMPLE"); ` + statement + `; os.Setenv("EXAMPLE","changed") }`
			r := &recordingT{}
			assertRawSetenvCallsInSourceHaveRestores(r, "unreachable_test.go", source)
			if r.errorCount == 0 {
				t.Fatal("audit accepted a potentially unreachable restore")
			}
		})
	}
}
func TestEnvironmentAuditAcceptsConditionalScopedRestore(t *testing.T) {
	const source = `package fixture
import("os";"testing")
func TestScoped(t *testing.T) {
 if os.Getenv("ENABLE") == "1" {
  previous,present:=os.LookupEnv("EXAMPLE")
  if present { defer os.Setenv("EXAMPLE",previous) } else { defer os.Unsetenv("EXAMPLE") }
  os.Setenv("EXAMPLE","changed")
 }
}`
	r := &recordingT{}
	assertRawSetenvCallsInSourceHaveRestores(r, "scoped_test.go", source)
	if r.errorCount > 0 {
		t.Fatalf("valid scoped restore rejected: %v", r.messages)
	}
}
func TestEnvironmentAuditAcceptsLoopScopedRestore(t *testing.T) {
	const source = `package fixture
import("os";"testing")
func TestScoped(t *testing.T) {
 for i:=0;i<1;i++ {
  previous,present:=os.LookupEnv("EXAMPLE")
  if present { defer os.Setenv("EXAMPLE",previous) } else { defer os.Unsetenv("EXAMPLE") }
  os.Setenv("EXAMPLE","changed")
 }
}`
	r := &recordingT{}
	assertRawSetenvCallsInSourceHaveRestores(r, "loop_scoped_test.go", source)
	if r.errorCount > 0 {
		t.Fatalf("valid loop restore rejected: %v", r.messages)
	}
}

func TestEnvironmentAuditAcceptsClosureScopedRestore(t *testing.T) {
	const source = `package fixture
import("os";"testing")
func TestClosureLocalRestore(t *testing.T) {
 mutate := func() {
  if os.Getenv("ENABLE") == "1" {
   previous,present:=os.LookupEnv("EXAMPLE")
   if present { defer os.Setenv("EXAMPLE",previous) } else { defer os.Unsetenv("EXAMPLE") }
   os.Setenv("EXAMPLE","changed")
  }
 }
 mutate()
}`
	r := &recordingT{}
	assertRawSetenvCallsInSourceHaveRestores(r, "closure_scoped_test.go", source)
	if r.errorCount > 0 {
		t.Fatalf("valid closure-scoped restore rejected: %v", r.messages)
	}
}

func TestEnvironmentAuditRejectsSiblingCaseRestore(t *testing.T) {
	const source = `package fixture
import("os";"testing")
func TestSwitchCasesNotCoexecuted(t *testing.T) {
 previous,present:=os.LookupEnv("EXAMPLE")
 switch os.Getenv("MODE") {
 case "restore": if present { defer os.Setenv("EXAMPLE",previous) } else { defer os.Unsetenv("EXAMPLE") }
 case "mutate": os.Setenv("EXAMPLE","changed")
 }
}`
	r := &recordingT{}
	assertRawSetenvCallsInSourceHaveRestores(r, "sibling_cases_test.go", source)
	if r.errorCount == 0 {
		t.Fatal("audit accepted a restore from a different case")
	}
}
