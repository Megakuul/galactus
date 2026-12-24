// Command check-contracts enforces the mechanical rules of
// docs/CONTRIBUTING.md that parallel work kept drifting on:
//
//	imports    packages under internal/ import only core, proto, config, the
//	           standard library, third-party modules, their own subtree, and
//	           the exceptions listed in allowedImports below
//	indirect   no "// indirect" marker in go.mod on a module that is imported
//	           directly
//	cgo        no `import "C"` (all binaries cross-compile with CGO_ENABLED=0)
//	gofmt      every Go file is gofmt-ed
//	exit       no log.Fatal* / os.Exit in library code (outside package main
//	           and the re-exec entry points in allowedExits)
//	literals   no string literal that repeats the value of a bus topic
//	           (core.Topic*) or node protocol path (proto.Path*) constant
//	todo       TODO/FIXME/XXX markers: reported, never failing
//
// It parses the sources itself and uses only the standard library, so it
// runs on a tree whose packages do not compile.
//
//	go run ./tools/check-contracts [-q] [file ...]
//
// With files, only findings in those files are reported (and go.mod findings
// only when go.mod is among them): the pre-commit hook passes the staged
// files so nobody is blocked by somebody else's drift.
package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// contracts are importable by every package under internal/.
var contracts = map[string]bool{"core": true, "proto": true, "config": true}

// allowedImports lists the cross-package imports under internal/ that exist
// by design (found in the tree on 2026-12-21). Key: importing component
// (first path element under internal/); value: components it may import.
// "*" allows everything.
var allowedImports = map[string][]string{
	// The control-plane wiring (cmd/galactusd is a thin main around it).
	"app": {"*"},
	// The end-to-end suite drives the whole system like a main does.
	"e2e": {"*"},
	// The session manager runs agent CLIs (adapters in agent) inside the
	// per-session sandbox.
	"session": {"agent", "sandbox"},
	// wsync is the workspace-sync library shared by both ends of the node
	// protocol: the control plane (nodes) and the node helper (node/...).
	"nodes": {"wsync"},
	// The repository of project data comes from the backup settings.
	"deploy": {"backup"},
	"node":   {"wsync"},
	// Deploy, for a project that does not say yet what it runs, starts a
	// session, from the console and from Discord.
	"api":     {"deploysetup"},
	"discord": {"deploysetup"},
}

// allowedTestImports are allowed in _test.go files only.
var allowedTestImports = map[string][]string{
	// Tests of the preview routes use the real preview gate.
	"api": {"preview"},
}

// allowedExits are library files whose os.Exit is a deliberate process
// entry point: the binary re-executes itself in a helper mode.
var allowedExits = map[string]string{
	"internal/node/runner/helper.go":       "MaybeHelper: galactus-node re-executed as a job shim",
	"internal/node/runner/exec_windows.go": "execReplace: emulates exec(2), which Windows lacks",
	"internal/backup/runner.go":            "MaybeRun: galactusd started as the root service for its own backup",
	"internal/sandbox/netfwd_linux.go":     "init: the sandbox network forwarder re-execs the binary",
	"internal/agent/fakecli/fakecli.go":    "Main: a test binary re-executed as a fake agent CLI from TestMain",
}

type finding struct {
	check string
	file  string // repository-relative; "" for repository-wide
	line  int
	msg   string
}

func (f finding) String() string {
	switch {
	case f.file == "":
		return f.msg
	case f.line == 0:
		return f.file + ": " + f.msg
	default:
		return fmt.Sprintf("%s:%d: %s", f.file, f.line, f.msg)
	}
}

type goFile struct {
	path string // repository-relative, slash-separated
	src  []byte
	ast  *ast.File
	test bool
}

var (
	module   string
	root     string
	fset     = token.NewFileSet()
	findings []finding
)

func add(check, file string, line int, format string, args ...any) {
	findings = append(findings, finding{check, file, line, fmt.Sprintf(format, args...)})
}

func main() {
	quiet := flag.Bool("q", false, "do not list TODO/FIXME/XXX markers")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: check-contracts [-q] [file ...]")
		flag.PrintDefaults()
	}
	flag.Parse()

	var err error
	if root, err = findRoot(); err != nil {
		fmt.Fprintln(os.Stderr, "check-contracts:", err)
		os.Exit(2)
	}
	gomod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "check-contracts:", err)
		os.Exit(2)
	}
	module = modulePath(gomod)

	files, parseErrs := loadGoFiles()
	for _, e := range parseErrs {
		add("parse", e.file, e.line, "%s", e.msg)
	}

	checkImports(files)
	checkIndirect(gomod, files)
	checkCgo(files)
	checkGofmt(files)
	checkExits(files)
	checkLiterals(files)
	todos := findTodos(files)

	only := map[string]bool{}
	for _, a := range flag.Args() {
		only[relPath(a)] = true
	}
	keep := func(f finding) bool {
		if len(only) == 0 {
			return true
		}
		if f.file == "" || f.file == "go.mod" {
			return only["go.mod"]
		}
		return only[f.file]
	}

	order := []string{"parse", "imports", "indirect", "cgo", "gofmt", "exit", "literals"}
	byCheck := map[string][]finding{}
	for _, f := range findings {
		if keep(f) {
			byCheck[f.check] = append(byCheck[f.check], f)
		}
	}
	failed := 0
	for _, c := range order {
		fs := byCheck[c]
		if len(fs) == 0 {
			continue
		}
		failed += len(fs)
		fmt.Printf("\n%s: %d finding(s): %s\n", c, len(fs), explain[c])
		for _, f := range fs {
			fmt.Println("  " + f.String())
		}
	}
	if !*quiet {
		var shown []finding
		for _, t := range todos {
			if keep(t) {
				shown = append(shown, t)
			}
		}
		if len(shown) > 0 {
			fmt.Printf("\ntodo: %d marker(s) (informational, not failing)\n", len(shown))
			for _, t := range shown {
				fmt.Println("  " + t.String())
			}
		}
	}
	if failed > 0 {
		fmt.Printf("\ncheck-contracts: %d finding(s); rules in docs/CONTRIBUTING.md and tools/check-contracts/main.go\n", failed)
		os.Exit(1)
	}
	fmt.Println("check-contracts: ok")
}

var explain = map[string]string{
	"parse":    "files that do not parse (other checks skip them)",
	"imports":  "internal/ packages may import only core, proto, config, their own subtree and the listed exceptions",
	"indirect": "go.mod marks these modules // indirect but they are imported directly; fix with `go mod edit -droprequire=<module> -require=<module>@<version>` (not `go mod tidy`, see CONTRIBUTING)",
	"cgo":      "cgo is not allowed: every binary must build with CGO_ENABLED=0",
	"gofmt":    "not gofmt-ed; run `just fmt`",
	"exit":     "library code must return errors, not exit the process",
	"literals": "use the constant from internal/core or internal/proto instead of repeating its value",
}

func findRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod above the current directory")
		}
		dir = parent
	}
}

func relPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		if r, err := filepath.Rel(root, abs); err == nil {
			return filepath.ToSlash(r)
		}
	}
	return filepath.ToSlash(p)
}

func modulePath(gomod []byte) string {
	for _, l := range strings.Split(string(gomod), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "module" {
			return f[1]
		}
	}
	return ""
}

type parseErr struct {
	file string
	line int
	msg  string
}

// loadGoFiles parses every .go file of the module, skipping nested modules,
// testdata, hidden directories and result symlinks.
func loadGoFiles() ([]goFile, []parseErr) {
	var files []goFile
	var errs []parseErr
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable entries are not ours to judge
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "vendor" || name == "node_modules" || strings.HasPrefix(name, "result")) {
				return filepath.SkipDir
			}
			if p != root {
				if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || !d.Type().IsRegular() {
			return nil
		}
		rel := relPath(p)
		src, err := os.ReadFile(p)
		if err != nil {
			errs = append(errs, parseErr{rel, 0, err.Error()})
			return nil
		}
		f, err := parser.ParseFile(fset, rel, src, parser.ParseComments)
		if err != nil {
			errs = append(errs, parseErr{rel, 0, firstLine(err.Error())})
			return nil
		}
		files = append(files, goFile{path: rel, src: src, ast: f, test: strings.HasSuffix(name, "_test.go")})
		return nil
	})
	return files, errs
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func line(pos token.Pos) int { return fset.Position(pos).Line }

// component is the first path element under internal/ ("node" for
// internal/node/runner); "" for paths outside internal/.
func component(dir string) string {
	rest, ok := strings.CutPrefix(dir, "internal/")
	if !ok {
		return ""
	}
	c, _, _ := strings.Cut(rest, "/")
	return c
}

func allowed(list []string, c string) bool {
	for _, a := range list {
		if a == "*" || a == c {
			return true
		}
	}
	return false
}

func checkImports(files []goFile) {
	for _, f := range files {
		from := component(filepath.ToSlash(filepath.Dir(f.path)))
		if from == "" {
			continue
		}
		for _, imp := range f.ast.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			rest, ok := strings.CutPrefix(p, module+"/")
			if !ok {
				continue
			}
			if strings.HasPrefix(rest, "cmd/") {
				add("imports", f.path, line(imp.Pos()), "imports %s: internal/ must not depend on cmd/", rest)
				continue
			}
			to := component(rest)
			if to == "" || to == from || contracts[to] {
				// The contract packages themselves stay leaves.
				if contracts[from] && to != from && to != "" && !contracts[to] {
					add("imports", f.path, line(imp.Pos()), "contract package %s imports %s", from, rest)
				}
				continue
			}
			if contracts[from] {
				add("imports", f.path, line(imp.Pos()), "contract package %s imports %s", from, rest)
				continue
			}
			if allowed(allowedImports[from], to) || (f.test && allowed(allowedTestImports[from], to)) {
				continue
			}
			what := "imports"
			if f.test {
				what = "test imports"
			}
			add("imports", f.path, line(imp.Pos()), "internal/%s %s %s (not core/proto/config and not an allowed exception)", from, what, rest)
		}
	}
}

func checkIndirect(gomod []byte, files []goFile) {
	type req struct {
		mod      string
		line     int
		indirect bool
	}
	var reqs []req
	inBlock := false
	for i, l := range strings.Split(string(gomod), "\n") {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "require ("):
			inBlock = true
			continue
		case inBlock && t == ")":
			inBlock = false
			continue
		}
		var spec string
		if inBlock {
			spec = t
		} else if s, ok := strings.CutPrefix(t, "require "); ok {
			spec = s
		} else {
			continue
		}
		fields := strings.Fields(spec)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "//") {
			continue
		}
		reqs = append(reqs, req{fields[0], i + 1, strings.Contains(spec, "// indirect")})
	}

	// Map every imported path to the longest required module prefix.
	direct := map[string]string{} // module -> first importing file:line
	for _, f := range files {
		for _, imp := range f.ast.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			best := ""
			for _, r := range reqs {
				if (p == r.mod || strings.HasPrefix(p, r.mod+"/")) && len(r.mod) > len(best) {
					best = r.mod
				}
			}
			if best != "" {
				if _, seen := direct[best]; !seen {
					direct[best] = fmt.Sprintf("%s:%d", f.path, line(imp.Pos()))
				}
			}
		}
	}
	for _, r := range reqs {
		if at, ok := direct[r.mod]; ok && r.indirect {
			add("indirect", "go.mod", r.line, "%s is marked // indirect but imported directly (e.g. %s)", r.mod, at)
		}
	}
}

func checkCgo(files []goFile) {
	for _, f := range files {
		for _, imp := range f.ast.Imports {
			if imp.Path.Value == `"C"` {
				add("cgo", f.path, line(imp.Pos()), `import "C"`)
			}
		}
	}
}

func checkGofmt(files []goFile) {
	for _, f := range files {
		out, err := format.Source(f.src)
		if err == nil && !bytes.Equal(out, f.src) {
			add("gofmt", f.path, 0, "not gofmt-ed")
		}
	}
}

// importName returns the local name under which file f imports path, or ""
// when it does not import it.
func importName(f *ast.File, path string) string {
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == path {
			if imp.Name != nil {
				return imp.Name.Name
			}
			return filepath.Base(path)
		}
	}
	return ""
}

func checkExits(files []goFile) {
	for _, f := range files {
		if f.test || f.ast.Name.Name == "main" || strings.HasPrefix(f.path, "cmd/") || strings.HasPrefix(f.path, "tools/") {
			continue
		}
		if _, ok := allowedExits[f.path]; ok {
			continue
		}
		osName, logName := importName(f.ast, "os"), importName(f.ast, "log")
		ast.Inspect(f.ast, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			x, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			switch {
			case osName != "" && x.Name == osName && sel.Sel.Name == "Exit",
				logName != "" && x.Name == logName && strings.HasPrefix(sel.Sel.Name, "Fatal"):
				add("exit", f.path, line(call.Pos()), "%s.%s in library code", x.Name, sel.Sel.Name)
			}
			return true
		})
	}
}

// constants collects the string values of exported constants named prefix*
// declared in the package at dir.
func constants(files []goFile, dir, prefix string) map[string]string {
	vals := map[string]string{} // value -> qualified name
	pkg := filepath.Base(dir)
	for _, f := range files {
		if f.test || filepath.ToSlash(filepath.Dir(f.path)) != dir {
			continue
		}
		for _, d := range f.ast.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, s := range gd.Specs {
				vs := s.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if !strings.HasPrefix(n.Name, prefix) || i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if v, err := strconv.Unquote(lit.Value); err == nil && v != "" {
							vals[v] = pkg + "." + n.Name
						}
					}
				}
			}
		}
	}
	return vals
}

// checkLiterals reports string literals that repeat a topic or path
// constant. Topic values are ordinary words ("job", "node"), so a topic
// literal only counts where a topic is expected: as an argument of a
// Publish/Subscribe call or compared with something.Topic. Path values are
// distinctive and count anywhere, also as a prefix ("/node/v1/workspaces/"+id).
func checkLiterals(files []goFile) {
	topics := constants(files, "internal/core", "Topic")
	paths := constants(files, "internal/proto", "Path")
	for _, f := range files {
		dir := filepath.ToSlash(filepath.Dir(f.path))
		if f.test || dir == "internal/core" || dir == "internal/proto" {
			continue
		}
		topicLit := func(e ast.Expr) {
			lit, ok := e.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return
			}
			v, _ := strconv.Unquote(lit.Value)
			if name, ok := topics[v]; ok {
				add("literals", f.path, line(lit.Pos()), "topic %q: use %s", v, name)
			}
		}
		isTopicField := func(e ast.Expr) bool {
			sel, ok := e.(*ast.SelectorExpr)
			return ok && sel.Sel.Name == "Topic"
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Publish" || sel.Sel.Name == "Subscribe") {
					for _, a := range n.Args {
						topicLit(a)
					}
				}
			case *ast.BinaryExpr:
				if n.Op == token.EQL || n.Op == token.NEQ {
					if isTopicField(n.X) {
						topicLit(n.Y)
					}
					if isTopicField(n.Y) {
						topicLit(n.X)
					}
				}
			case *ast.SwitchStmt:
				if n.Tag != nil && isTopicField(n.Tag) {
					for _, s := range n.Body.List {
						for _, e := range s.(*ast.CaseClause).List {
							topicLit(e)
						}
					}
				}
			case *ast.BasicLit:
				if n.Kind != token.STRING {
					return true
				}
				v, _ := strconv.Unquote(n.Value)
				for pv, name := range paths {
					if v == pv || (strings.HasSuffix(pv, "/") && strings.HasPrefix(v, pv)) {
						add("literals", f.path, line(n.Pos()), "node protocol path %q: use %s", v, name)
						break
					}
				}
			}
			return true
		})
	}
}

var todoRe = regexp.MustCompile(`\b(TODO|FIXME|XXX)\b`)

func clip(s string) string {
	if r := []rune(s); len(r) > 100 {
		return string(r[:100]) + "…"
	}
	return s
}

// todoExts are the non-Go sources scanned line by line for markers.
var todoExts = map[string]bool{".js": true, ".mjs": true, ".nix": true, ".sh": true, ".py": true, ".css": true, ".html": true}

func findTodos(files []goFile) []finding {
	var out []finding
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable entries are skipped
		}
		rel := relPath(p)
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "vendor" || d.Name() == "node_modules" || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !todoExts[filepath.Ext(p)] || !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil // markers are informational
		}
		for i, l := range strings.Split(string(b), "\n") {
			if todoRe.MatchString(l) {
				out = append(out, finding{"todo", rel, i + 1, clip(strings.TrimSpace(l))})
			}
		}
		return nil
	})
	for _, f := range files {
		if strings.HasPrefix(f.path, "tools/check-contracts/") {
			continue // names the markers in its own documentation
		}
		for _, cg := range f.ast.Comments {
			for _, c := range cg.List {
				if !todoRe.MatchString(c.Text) {
					continue
				}
				sc := bufio.NewScanner(strings.NewReader(c.Text))
				ln := line(c.Pos())
				for sc.Scan() {
					if t := sc.Text(); todoRe.MatchString(t) {
						t = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(t), "//"), "/*"))
						out = append(out, finding{"todo", f.path, ln, clip(t)})
					}
					ln++
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].file != out[j].file {
			return out[i].file < out[j].file
		}
		return out[i].line < out[j].line
	})
	return out
}
