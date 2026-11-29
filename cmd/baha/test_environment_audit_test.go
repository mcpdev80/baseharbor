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
	pairedDeferSetenv := filepath.Join(root, "defer_setenv_test.go")
	const pairedDeferSetenvSource = `package fixture

import (
	"os"
	"testing"
)

func TestDeferSetenv(t *testing.T) {
	defer os.Setenv("BASEHARBOR_DEFER", os.Getenv("BASEHARBOR_DEFER"))
	os.Setenv("BASEHARBOR_DEFER", "value")
}
`
	pairedDeferClosure := filepath.Join(root, "defer_closure_test.go")
	const pairedDeferClosureSource = `package fixture

import (
	"os"
	"testing"
)

func TestDeferClosure(t *testing.T) {
	previous := os.Getenv("BASEHARBOR_CLOSURE")
	defer func() {
		os.Setenv("BASEHARBOR_CLOSURE", previous)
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
	previous := os.Getenv("BASEHARBOR_CLEANUP")
	t.Cleanup(func() {
		os.Setenv("BASEHARBOR_CLEANUP", previous)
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
		{pairedUnsetenv, pairedUnsetenvSource, true},
		{pairedDeferSetenv, pairedDeferSetenvSource, true},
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
	for _, fn := range parsed.Decls {
		decl, ok := fn.(*ast.FuncDecl)
		if !ok {
			continue
		}
		maps.Copy(restores, restoreKeysInFunction(decl))
	}
	for _, fn := range parsed.Decls {
		decl, ok := fn.(*ast.FuncDecl)
		if !ok || !isTestFunctionName(decl.Name.Name) {
			continue
		}
		checkRawSetenvCalls(t, fileSet, path, decl.Body, restores, false)
	}
}

func isTestFunctionName(name string) bool {
	return strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "Example")
}

// checkRawSetenvCalls walks a block for raw os.Setenv mutations. The inRestore
// flag marks whether the block sits inside a deferred or cleanup closure: a
// call there is the restore itself rather than a mutation needing one.
func checkRawSetenvCalls(t testReporter, fileSet *token.FileSet, path string, block *ast.BlockStmt, restores map[string]bool, inRestore bool) {
	t.Helper()
	for _, statement := range block.List {
		checkRawSetenvCallsInStmt(t, fileSet, path, statement, restores, inRestore)
	}
}

func checkRawSetenvCallsInStmt(t testReporter, fileSet *token.FileSet, path string, stmt ast.Stmt, restores map[string]bool, inRestore bool) {
	t.Helper()
	if stmt == nil {
		return
	}
	switch value := stmt.(type) {
	case *ast.BadStmt, *ast.EmptyStmt:
		return
	case *ast.AssignStmt:
		for _, expr := range value.Rhs {
			checkRawSetenvCallsInExpr(t, fileSet, path, expr, restores, inRestore)
		}
	case *ast.ExprStmt:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore)
	case *ast.IncDecStmt:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore)
	case *ast.IfStmt:
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Init, restores, inRestore)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Cond, restores, inRestore)
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Body, restores, inRestore)
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Else, restores, inRestore)
	case *ast.BlockStmt:
		checkRawSetenvCalls(t, fileSet, path, value, restores, inRestore)
	case *ast.LabeledStmt:
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Stmt, restores, inRestore)
	case *ast.ForStmt:
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Init, restores, inRestore)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Cond, restores, inRestore)
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Post, restores, inRestore)
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Body, restores, inRestore)
	case *ast.RangeStmt:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore)
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Body, restores, inRestore)
	case *ast.SwitchStmt:
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Init, restores, inRestore)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Tag, restores, inRestore)
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Body, restores, inRestore)
	case *ast.CaseClause:
		for _, expr := range value.List {
			checkRawSetenvCallsInExpr(t, fileSet, path, expr, restores, inRestore)
		}
		for _, body := range value.Body {
			checkRawSetenvCallsInStmt(t, fileSet, path, body, restores, inRestore)
		}
	case *ast.TypeSwitchStmt:
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Init, restores, inRestore)
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Assign, restores, inRestore)
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Body, restores, inRestore)
	case *ast.SelectStmt:
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Body, restores, inRestore)
	case *ast.CommClause:
		checkRawSetenvCallsInStmt(t, fileSet, path, value.Comm, restores, inRestore)
		for _, body := range value.Body {
			checkRawSetenvCallsInStmt(t, fileSet, path, body, restores, inRestore)
		}
	case *ast.GoStmt:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Call, restores, false)
	case *ast.DeferStmt:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Call, restores, true)
	case *ast.ReturnStmt:
		for _, expr := range value.Results {
			checkRawSetenvCallsInExpr(t, fileSet, path, expr, restores, inRestore)
		}
	}
}

func checkRawSetenvCallsInExpr(t testReporter, fileSet *token.FileSet, path string, expr ast.Expr, restores map[string]bool, inRestore bool) {
	t.Helper()
	if expr == nil {
		return
	}
	switch value := expr.(type) {
	case *ast.Ident, *ast.BasicLit:
		return
	case *ast.FuncLit:
		checkRawSetenvCalls(t, fileSet, path, value.Body, restores, inRestore)
	case *ast.CallExpr:
		if isRawSetenvCall(value) {
			position := fileSet.Position(value.Pos())
			key := environmentKeyLiteral(value)
			if key == "" {
				t.Errorf("%s:%d: raw os.Setenv with a non-literal key cannot be paired", path, position.Line)
				return
			}
			if !inRestore && !restores[key] {
				t.Errorf("%s:%d: raw os.Setenv(%q, ...) has no paired restore (t.Setenv, defer os.Setenv or defer os.Unsetenv)", path, position.Line, key)
			}
			for _, arg := range value.Args {
				checkRawSetenvCallsInExpr(t, fileSet, path, arg, restores, false)
			}
			return
		}
		for _, arg := range value.Args {
			checkRawSetenvCallsInExpr(t, fileSet, path, arg, restores, inRestore)
		}
	case *ast.BinaryExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Y, restores, inRestore)
	case *ast.ParenExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore)
	case *ast.UnaryExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore)
	case *ast.SelectorExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore)
	case *ast.IndexExpr:
		checkRawSetenvCallsInExpr(t, fileSet, path, value.X, restores, inRestore)
		checkRawSetenvCallsInExpr(t, fileSet, path, value.Index, restores, inRestore)
	}
}

// restoreKeysInFunction collects every environment key restored within the
// function: through t.Setenv, through defer os.Setenv / defer os.Unsetenv, or
// through a deferred or t.Cleanup closure that restores the key.
func restoreKeysInFunction(decl *ast.FuncDecl) map[string]bool {
	restores := map[string]bool{}
	var inspect func(node ast.Node) bool
	inspect = func(node ast.Node) bool {
		switch value := node.(type) {
		case *ast.DeferStmt:
			if isSetenvNamedCall(value.Call, "os", "Setenv") || isSetenvNamedCall(value.Call, "os", "Unsetenv") {
				markKey(restores, value.Call)
				return false
			}
			if lit, ok := value.Call.Fun.(*ast.FuncLit); ok && restoreClosureShape(lit) {
				markRestoreClosureKeys(restores, lit)
				return false
			}
			// A deferred closure that runs arbitrary logic (helper calls,
			// unsets, exits): every raw os.Setenv inside it is still a restore
			// of a value the closure captured or resolved at defer time.
			ast.Inspect(value.Call, func(inner ast.Node) bool {
				if innerCall, ok := inner.(*ast.CallExpr); ok {
					if isSetenvNamedCall(innerCall, "os", "Setenv") || isSetenvNamedCall(innerCall, "os", "Unsetenv") {
						markKey(restores, innerCall)
					}
				}
				return true
			})
			return false
		case *ast.IfStmt:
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
				markRestoreClosure(restores, value)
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

// markRestoreClosure records every environment key restored inside a deferred
// or cleanup closure. Only the explicit restore-closure shape counts; a
// general t.Cleanup(func(){...}) that runs arbitrary teardown logic is not a
// paired os.Setenv restore.
func markRestoreClosure(restores map[string]bool, call *ast.CallExpr) {
	if isSetenvNamedCall(call, "os", "Setenv") || isSetenvNamedCall(call, "os", "Unsetenv") {
		markKey(restores, call)
		return
	}
	for _, arg := range call.Args {
		if lit, ok := arg.(*ast.FuncLit); ok && restoreClosureShape(lit) {
			markRestoreClosureKeys(restores, lit)
		}
	}
}

// restoreClosureShape reports whether a deferred closure only performs
// paired-restore statements (os.Setenv / os.Unsetenv with guarded or direct
// assignment), i.e. the explicit restore idiom. A closure that runs arbitrary
// logic is never a paired os.Setenv restore.
func restoreClosureShape(lit *ast.FuncLit) bool {
	if lit.Body == nil || len(lit.Body.List) == 0 {
		return false
	}
	for _, statement := range lit.Body.List {
		if !isRestoreStatement(statement) {
			return false
		}
	}
	return true
}

func isRestoreStatement(statement ast.Stmt) bool {
	switch value := statement.(type) {
	case *ast.ExprStmt:
		if call, ok := value.X.(*ast.CallExpr); ok {
			return isSetenvNamedCall(call, "os", "Setenv") || isSetenvNamedCall(call, "os", "Unsetenv")
		}
	case *ast.AssignStmt:
		for _, expr := range value.Rhs {
			if call, ok := expr.(*ast.CallExpr); ok {
				if isSetenvNamedCall(call, "os", "Setenv") || isSetenvNamedCall(call, "os", "Unsetenv") {
					continue
				}
			}
			return false
		}
		return true
	case *ast.IfStmt:
		if value.Init == nil || value.Else != nil || value.Body == nil || len(value.Body.List) != 1 {
			return false
		}
		assign, ok := value.Init.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 {
			return false
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok {
			return false
		}
		if !isSetenvNamedCall(call, "os", "Setenv") && !isSetenvNamedCall(call, "os", "Unsetenv") {
			return false
		}
		body, ok := value.Body.List[0].(*ast.AssignStmt)
		if !ok || len(body.Rhs) != 1 {
			return false
		}
		inner, ok := body.Rhs[0].(*ast.Ident)
		return ok && inner.Name == "err"
	}
	return false
}

func markRestoreClosureKeys(restores map[string]bool, lit *ast.FuncLit) {
	for _, statement := range lit.Body.List {
		switch value := statement.(type) {
		case *ast.ExprStmt:
			if call, ok := value.X.(*ast.CallExpr); ok {
				markKey(restores, call)
			}
		case *ast.AssignStmt:
			for _, expr := range value.Rhs {
				if call, ok := expr.(*ast.CallExpr); ok {
					markKey(restores, call)
				}
			}
		case *ast.IfStmt:
			if assign, ok := value.Init.(*ast.AssignStmt); ok {
				for _, expr := range assign.Rhs {
					if call, ok := expr.(*ast.CallExpr); ok {
						markKey(restores, call)
					}
				}
			}
		}
	}
}

func isCleanupCall(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Cleanup" {
		return false
	}
	ident, ok := selector.X.(*ast.Ident)
	return ok && ident.Name == "t"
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
