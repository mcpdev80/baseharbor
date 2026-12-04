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
// paired restore for the same key within the file: t.Setenv(key, value)
// restores at the test boundary, defer os.Setenv(key, previous) and defer
// os.Unsetenv(key) restore when the enclosing test function returns, and a
// deferred or t.Cleanup(func() {...}) closure that restores the key counts as
// the restore for its body. A call inside such a restore closure is the restore
// itself, not a mutation needing its own pair. Unpaired calls fail the build.
// The companion TestCMDBahaTestEnvironmentAuditRejectsUnpairedSetenv proves the
// audit discriminates: crafted unpaired snippets are rejected and every crafted
// paired form is accepted. The audit skips its own file so those fixtures can
// contain raw os.Setenv calls.
func TestCMDBahaTestFilesRestoreEveryRawSetenv(t *testing.T) {
	for _, file := range cmdBahaTestFiles(t) {
		if strings.HasSuffix(file, "test_environment_audit_test.go") {
			continue
		}
		assertRawSetenvCallsInSourceHaveRestores(t, file, readTestFile(t, file))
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
		{pairedDeferClosure, pairedDeferClosureSource, true},
		{pairedCleanup, pairedCleanupSource, true},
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
	t.Helper()
	fileSet := token.NewFileSet()
	parsed, err := parser.ParseFile(fileSet, path, source, parser.ParseComments)
	if err != nil {
		t.Errorf("parse %s: %v", path, err)
		return
	}
	restores := map[string]bool{}
	fileCaptured := capturedFileVariables(parsed)
	variableCaptured := map[string]string{}
	presenceCaptured := map[string]string{}
	for _, fn := range parsed.Decls {
		decl, ok := fn.(*ast.FuncDecl)
		if !ok {
			continue
		}
		maps.Copy(variableCaptured, localCapturedKeys(decl))
		maps.Copy(presenceCaptured, localLookupPresenceKeys(decl))
	}
	for _, fn := range parsed.Decls {
		decl, ok := fn.(*ast.FuncDecl)
		if !ok {
			continue
		}
		maps.Copy(restores, restoreKeysInFunction(decl, fileCaptured, variableCaptured, presenceCaptured))
	}
	for _, fn := range parsed.Decls {
		decl, ok := fn.(*ast.FuncDecl)
		if !ok {
			continue
		}
		checkRawSetenvCallsInBlock(t, fileSet, path, decl.Body, restores, false, nil, decl, fileCaptured)
	}
}

// checkRawSetenvCalls walks a block for raw os.Setenv mutations. The inRestore
// flag marks whether the block sits inside a deferred or cleanup closure: a
// call there is the restore itself rather than a mutation needing one.
func checkRawSetenvCalls(t testReporter, fileSet *token.FileSet, path string, block *ast.BlockStmt, restores map[string]bool, inRestore bool, decl *ast.FuncDecl, fileCaptured map[string]string) {
	t.Helper()
	checkRawSetenvCallsInBlock(t, fileSet, path, block, restores, inRestore, nil, decl, fileCaptured)
}

// checkRawSetenvCallsInBlock walks a block; closure records the innermost
// enclosing function literal so a captured-variable restore can be resolved.
func checkRawSetenvCallsInBlock(t testReporter, fileSet *token.FileSet, path string, block *ast.BlockStmt, restores map[string]bool, inRestore bool, closure *ast.FuncLit, decl *ast.FuncDecl, fileCaptured map[string]string) {
	t.Helper()
	for _, statement := range block.List {
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, statement, restores, inRestore, closure, decl, fileCaptured)
	}
}

func checkRawSetenvCallsInStmtInClosure(t testReporter, fileSet *token.FileSet, path string, stmt ast.Stmt, restores map[string]bool, inRestore bool, closure *ast.FuncLit, decl *ast.FuncDecl, fileCaptured map[string]string) {
	t.Helper()
	if stmt == nil {
		return
	}
	switch value := stmt.(type) {
	case *ast.BadStmt, *ast.EmptyStmt:
		return
	case *ast.AssignStmt:
		for _, expr := range value.Rhs {
			checkRawSetenvCallsInExpr(t, fileSet, path, expr, restores, inRestore, closure, decl, fileCaptured)
		}
	case *ast.ExprStmt:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, fileCaptured)
	case *ast.IncDecStmt:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, fileCaptured)
	case *ast.IfStmt:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Init, restores, inRestore, closure, decl, fileCaptured)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Cond, restores, inRestore, closure, decl, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Body, restores, inRestore, closure, decl, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Else, restores, inRestore, closure, decl, fileCaptured)
	case *ast.BlockStmt:
		checkRawSetenvCallsInBlock(t, fileSet, path, value, restores, inRestore, closure, decl, fileCaptured)
	case *ast.LabeledStmt:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Stmt, restores, inRestore, closure, decl, fileCaptured)
	case *ast.ForStmt:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Init, restores, inRestore, closure, decl, fileCaptured)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Cond, restores, inRestore, closure, decl, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Post, restores, inRestore, closure, decl, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Body, restores, inRestore, closure, decl, fileCaptured)
	case *ast.RangeStmt:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Body, restores, inRestore, closure, decl, fileCaptured)
	case *ast.SwitchStmt:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Init, restores, inRestore, closure, decl, fileCaptured)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Tag, restores, inRestore, closure, decl, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Body, restores, inRestore, closure, decl, fileCaptured)
	case *ast.CaseClause:
		for _, expr := range value.List {
			checkRawSetenvCallsInExpr(t, fileSet, path, expr, restores, inRestore, closure, decl, fileCaptured)
		}
		for _, body := range value.Body {
			checkRawSetenvCallsInStmtInClosure(t, fileSet, path, body, restores, inRestore, closure, decl, fileCaptured)
		}
	case *ast.TypeSwitchStmt:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Init, restores, inRestore, closure, decl, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Assign, restores, inRestore, closure, decl, fileCaptured)
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Body, restores, inRestore, closure, decl, fileCaptured)
	case *ast.SelectStmt:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Body, restores, inRestore, closure, decl, fileCaptured)
	case *ast.CommClause:
		checkRawSetenvCallsInStmtInClosure(t, fileSet, path, value.Comm, restores, inRestore, closure, decl, fileCaptured)
		for _, body := range value.Body {
			checkRawSetenvCallsInStmtInClosure(t, fileSet, path, body, restores, inRestore, closure, decl, fileCaptured)
		}
	case *ast.GoStmt:
		// A goroutine body mutates the shared process environment concurrently:
		// every raw os.Setenv inside it is a mutation needing its own pair,
		// never a deferred restore.
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Call, restores, false, nil, decl, fileCaptured)
	case *ast.DeferStmt:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Call, restores, true, nil, decl, fileCaptured)
	case *ast.ReturnStmt:
		for _, expr := range value.Results {
			checkRawSetenvCallsInExpr(t, fileSet, path, expr, restores, inRestore, closure, decl, fileCaptured)
		}
	}
}

func checkRawSetenvCallsInExpr(t testReporter, fileSet *token.FileSet, path string, expr ast.Expr, restores map[string]bool, inRestore bool, closure *ast.FuncLit, decl *ast.FuncDecl, fileCaptured map[string]string) {
	t.Helper()
	if expr == nil {
		return
	}
	switch value := expr.(type) {
	case *ast.Ident, *ast.BasicLit:
		return
	case *ast.FuncLit:
		checkRawSetenvCallsInBlock(t, fileSet, path, value.Body, restores, inRestore, value, decl, fileCaptured)
	case *ast.CallExpr:
		if isRawSetenvCall(value) {
			position := fileSet.Position(value.Pos())
			key := environmentKeyLiteral(value)
			if key == "" {
				t.Errorf("%s:%d: raw os.Setenv with a non-literal key cannot be paired", path, position.Line)
				return
			}
			// A well-formed restore call is only the restore itself when the
			// walk reached it through defer; anywhere else it is a mutation
			// that still needs its pair.
			if !directEnvironmentSelector(value) {
				t.Errorf("%s:%d: raw os.Setenv through an indirect function value cannot be paired", path, position.Line)
				return
			}
			if !constantValueArgument(value) && !restoresPreviousValue(value, closure, decl, fileCaptured) {
				t.Errorf("%s:%d: raw os.Setenv(%q, ...) is not a paired restore form: its value argument does not resolve the previous value of the same key", path, position.Line, key)
				return
			}
			if inRestore {
				if wellFormedRestore(value) || (restores[key] && restoresPreviousValue(value, closure, decl, fileCaptured)) {
					return
				}
				t.Errorf("%s:%d: deferred os.Setenv(%q, ...) does not preserve prior presence; use a LookupEnv Setenv/Unsetenv restore branch", path, position.Line, key)
				return
			}
			if !inRestore && !restores[key] {
				t.Errorf("%s:%d: raw os.Setenv(%q, ...) has no paired restore (t.Setenv, defer os.Setenv or defer os.Unsetenv)", path, position.Line, key)
			}
			// A constant-valued os.Setenv is a mutation: walk its arguments so
			// a nested mutation there cannot hide behind the call. A
			// well-formed restore call (os.Getenv value or a captured
			// variable) never hides another mutation, so nothing is walked
			// below it.
			if wellFormedRestore(value) {
				return
			}
			for _, arg := range value.Args[1:] {
				checkRawSetenvCallsInExpr(t, fileSet, path, arg, restores, false, closure, decl, fileCaptured)
			}
			return
		}
		for _, arg := range value.Args {
			checkRawSetenvCallsInExpr(t, fileSet, path, arg, restores, inRestore, closure, decl, fileCaptured)
		}
	case *ast.BinaryExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, fileCaptured)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Y, restores, inRestore, closure, decl, fileCaptured)
	case *ast.ParenExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, fileCaptured)
	case *ast.UnaryExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, fileCaptured)
	case *ast.SelectorExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, fileCaptured)
	case *ast.IndexExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore, closure, decl, fileCaptured)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Index, restores, inRestore, closure, decl, fileCaptured)
	}
}

// restoreKeysInFunction collects every environment key restored within the
// function: through t.Setenv, through defer os.Setenv / defer os.Unsetenv, or
// through a deferred or t.Cleanup closure that restores the key.
// localCapturedKeys maps every local variable read from os.Getenv or
// os.LookupEnv to its key; callers must separately reject lossy restore forms.
func localCapturedKeys(decl *ast.FuncDecl) map[string]string {
	captured := map[string]string{}
	if decl.Body == nil {
		return captured
	}
	ast.Inspect(decl.Body, func(node ast.Node) bool {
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

func localLookupPresenceKeys(decl *ast.FuncDecl) map[string]string {
	captured := map[string]string{}
	if decl.Body == nil {
		return captured
	}
	ast.Inspect(decl.Body, func(node ast.Node) bool {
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

func restoreKeysInFunction(decl *ast.FuncDecl, fileCaptured map[string]string, variableCaptured, presenceCaptured map[string]string) map[string]bool {
	restores := map[string]bool{}
	captured := capturedEnvironmentKeys(decl.Body)
	var inspect func(node ast.Node) bool
	inspect = func(node ast.Node) bool {
		switch value := node.(type) {
		case *ast.DeferStmt:
			if isSetenvNamedCall(value.Call, "os", "Unsetenv") {
				markKey(restores, value.Call)
				return false
			}
			if lit, ok := value.Call.Fun.(*ast.FuncLit); ok {
				// A deferred closure restores every captured key it touches
				// with an explicit os.Setenv/os.Unsetenv, regardless of what
				// other teardown logic the closure performs. An inline bare
				// mutation like func() { os.Setenv(k, "value"); os.Exit(0) }()
				// is not a capture and never counts.
				markRestoreClosureKeys(restores, lit, fileCaptured, captured, variableCaptured, presenceCaptured)
				return false
			}
			// A deferred closure with any other shape is not a paired restore;
			// its body is not inspected for restore claims at all.
			return false
		case *ast.IfStmt:
			if key, valid := lookupEnvRestoreBranch(value, variableCaptured, presenceCaptured, true); valid {
				restores[key] = true
				return false
			}
			inspect(value.Init)
			inspect(value.Body)
			inspect(value.Else)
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
			inspect(value.Post)
			inspect(value.Body)
			return false
		case *ast.RangeStmt:
			inspect(value.Body)
			return false
		case *ast.SwitchStmt:
			inspect(value.Init)
			inspect(value.Body)
			return false
		case *ast.CaseClause:
			for _, body := range value.Body {
				inspect(body)
			}
			return false
		case *ast.TypeSwitchStmt:
			inspect(value.Assign)
			inspect(value.Body)
			return false
		case *ast.SelectStmt:
			inspect(value.Body)
			return false
		case *ast.CommClause:
			inspect(value.Comm)
			for _, body := range value.Body {
				inspect(body)
			}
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
						markRestoreClosureKeys(restores, lit, fileCaptured, captured, variableCaptured, presenceCaptured)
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
	inspect(decl.Body)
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

// capturedEnvironmentKeys collects every key the function body reads back
// through os.Getenv / os.LookupEnv, the variables a paired restore may use.
func capturedEnvironmentKeys(block *ast.BlockStmt) map[string]bool {
	captured := map[string]bool{}
	ast.Inspect(block, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (selector.Sel.Name != "Getenv" && selector.Sel.Name != "LookupEnv") {
			return true
		}
		if key := stringLiteral(call.Args[0]); key != "" {
			captured[key] = true
		}
		return true
	})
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
func directEnvironmentSelector(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := selector.X.(*ast.Ident)
	return ok && ident.Name == "os"
}

// wellFormedRestore reports whether the call is an explicit restore of an
// originally absent key. Setenv(Getenv(key)) cannot preserve absence.
func wellFormedRestore(call *ast.CallExpr) bool {
	if isSetenvNamedCall(call, "os", "Unsetenv") {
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
	for _, statement := range lit.Body.List {
		assign, ok := statement.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 || assign.Tok != token.DEFINE {
			continue
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			continue
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "LookupEnv" || len(assign.Lhs) < 2 {
			continue
		}
		if stringLiteral(call.Args[0]) != key {
			continue
		}
		if ident, ok := assign.Lhs[0].(*ast.Ident); ok && ident.Name == name {
			return true
		}
	}
	return false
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
	ast.Inspect(decl.Body, func(node ast.Node) bool {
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

// markRestoreClosureKeys marks the environment keys a closure restores: every
// call that would be a well-formed restore for some key the function already
// captured (an os.Getenv-of-same-key call or a variable identifier as the
// value argument). A closure that merely mutates with a literal value, such as
// the unpaired `func() { os.Setenv("K", "value") }()` form, claims nothing.
func markRestoreClosureKeys(restores map[string]bool, lit *ast.FuncLit, fileCaptured map[string]string, captured map[string]bool, variableCaptured, presenceCaptured map[string]string) {
	// Restore statements in the closure body are collected first; a call whose
	// value argument is a constant is never treated as a restore, so it stays
	// visible to the mutation walk.
	for _, statement := range lit.Body.List {
		if conditional, ok := statement.(*ast.IfStmt); ok {
			if key, valid := lookupEnvRestoreBranch(conditional, variableCaptured, presenceCaptured, false); valid {
				restores[key] = true
				continue
			}
		}
		for _, call := range restoreCallStatements(statement) {
			key := stringLiteral(call.Args[0])
			if key != "" && restoresSameKeyArgument(call, key) {
				restores[key] = true
			}
		}
	}
	mark := func(call *ast.CallExpr) {
		if isSetenvNamedCall(call, "os", "Unsetenv") {
			key := stringLiteral(call.Args[0])
			if captured[key] {
				restores[key] = true
			}
			return
		}
		if !isSetenvNamedCall(call, "os", "Setenv") {
			return
		}
		key := stringLiteral(call.Args[0])
		if key == "" {
			return
		}
		switch value := call.Args[1].(type) {
		case *ast.CallExpr:
			if restoresSameKey(value, key) {
				restores[key] = true
			}
			return
		case *ast.Ident:
			if value.Name == "_" || value.Name == "err" {
				return
			}
			// Only a variable that captures this key's previous value through
			// LookupEnv counts. Capturing
			// a different key must not pair this one.
			if capturesKeyInto(lit, value.Name, key) || packageCapturesKeyInto(fileCaptured, value.Name, key) || variableCaptured[value.Name] == key {
				restores[key] = true
			}
		}
	}
	for _, statement := range lit.Body.List {
		switch value := statement.(type) {
		case *ast.ExprStmt:
			if call, ok := value.X.(*ast.CallExpr); ok {
				mark(call)
			}
		case *ast.AssignStmt:
			for _, expr := range value.Rhs {
				if call, ok := expr.(*ast.CallExpr); ok {
					mark(call)
				}
			}
		case *ast.IfStmt:
			// Conditional environment restoration is accepted only when the
			// LookupEnv presence bit selects Setenv(previous) vs Unsetenv.
		}
	}
}

func lookupEnvRestoreBranch(statement *ast.IfStmt, values, presence map[string]string, deferred bool) (string, bool) {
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
	if !isSetenvNamedCall(setenv, "os", "Setenv") || stringLiteral(setenv.Args[0]) != key ||
		!isSetenvNamedCall(unsetenv, "os", "Unsetenv") || stringLiteral(unsetenv.Args[0]) != key {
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

func markKey(restores map[string]bool, call *ast.CallExpr) {
	if len(call.Args) > 0 {
		if key := stringLiteral(call.Args[0]); key != "" {
			restores[key] = true
		}
	}
}

func isRawSetenvCall(call *ast.CallExpr) bool {
	return isSetenvNamedCall(call, "os", "Setenv")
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
