package buildcause

import (
	"cmp"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/host"
)

// importing imports by its function.
type importing func(path string) (*types.Package, error)

func (i importing) Import(path string) (*types.Package, error) { return i(path) }

// dependency is the package the sources import, which declares Old alone.
func dependency(fset *token.FileSet) types.Importer {
	return importing(func(path string) (*types.Package, error) {
		if path != "dep" {
			return nil, errors.New("no package " + path)
		}
		file, err := parser.ParseFile(fset, "dep.go", "package dep\n\nfunc Old() {}\n", 0)
		if err != nil {
			return nil, err
		}
		return new(types.Config).Check(path, fset, []*ast.File{file}, nil)
	})
}

// written is sources, written as files of one package.
func written(t *testing.T, sources ...string) []string {
	t.Helper()
	var files []string
	for index, source := range sources {
		file := filepath.Join(t.TempDir(), string(rune('a'+index))+".go")
		if err := os.WriteFile(file, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	return files
}

var (
	undeclared = "package a\n\nvar _ = New()\n"
	imported   = "package a\n\nimport \"dep\"\n\nvar _ = dep.New\n"
	method     = "package a\n\ntype T struct{}\n\nvar _ = T{}.Method\n"
	field      = "package a\n\ntype U struct{}\n\nvar _ = U{Field: 1}\n"
	mismatched = "package a\n\nvar _ int = \"s\"\n"
)

// The toolchain that builds the engine is the one its error codes were verified against, the
// catalog's Go on every platform: bumping it fails here until the codes are verified again.
func TestTheEngineIsBuiltByTheToolchainItsCodesAreVerifiedFor(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	platform, err := host.Detect(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cat.Artifacts["go-"+platform]; !ok || runtime.Version() != verified {
		t.Errorf("codes verified for %s; this test runs %s on %s", verified, runtime.Version(), platform)
	}
	for name, artifact := range cat.Artifacts {
		if strings.HasPrefix(name, "go-") && "go"+artifact.Version != verified {
			t.Errorf("codes verified for %s; the catalog pins %s as %s", verified, artifact.Version, name)
		}
	}
}

// go/types still keeps each error's code where code reads it, numbered as the unresolved codes
// say: the compiler's own messages for these are "undefined: New", "undefined: dep.New",
// "T{}.Method undefined (type T has no field or method Method)" and "unknown field Field in
// struct literal of type U".
func TestGoTypesKeepsTheCodesOfUnresolvedNamesWhereTheyAreRead(t *testing.T) {
	for source, want := range map[string]int64{field: 66, imported: 73, undeclared: 75, method: 76} {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "a.go", source, 0)
		if err != nil {
			t.Fatal(err)
		}
		var codes []int64
		config := types.Config{Importer: dependency(fset), Error: func(err error) { codes = append(codes, code(err.(types.Error))) }}
		_, _ = config.Check("a", fset, []*ast.File{file}, nil)
		if !slices.Equal(codes, []int64{want}) {
			t.Errorf("%q: codes %v, want [%d]", source, codes, want)
		}
	}
}

// A package fails on unresolved names alone where it fails and each error leaves a name, an
// imported name, a field or a method undeclared; another error, a file that does not parse, an
// import that fails or a package that builds says otherwise.
func TestAPackageFailsOnUnresolvedNamesOnlyWhereEveryErrorLeavesOne(t *testing.T) {
	for _, test := range []struct {
		name    string
		sources []string
		want    bool
	}{
		{"undeclared", []string{undeclared}, true},
		{"imported", []string{imported}, true},
		{"method", []string{method}, true},
		{"field", []string{field}, true},
		{"every one", []string{undeclared, imported, method, field}, true},
		{"mismatched", []string{mismatched}, false},
		{"and mismatched", []string{undeclared, mismatched}, false},
		{"unparsed", []string{undeclared, "package a\n\nvar _ = (\n"}, false},
		{"unimported", []string{"package a\n\nimport \"gone\"\n\nvar _ = gone.New\n"}, false},
		{"built", []string{"package a\n\nimport \"dep\"\n\nvar _ = dep.Old\n"}, false},
	} {
		fset := token.NewFileSet()
		if got := unresolvedOnly(fset, "a", written(t, test.sources...), types.Config{Importer: dependency(fset)}); got != test.want {
			t.Errorf("%s: %v, want %v", test.name, got, test.want)
		}
	}
}

// An engine built by a toolchain its codes were not verified for says nothing of any package.
func TestAnotherToolchainsEngineSaysNothing(t *testing.T) {
	defer func(was string) { verified = was }(verified)
	verified = "go1.0"
	var output strings.Builder
	if err := Go(t.TempDir(), []string{"./..."}, &output); err == nil || output.Len() > 0 {
		t.Errorf("%v: %q", err, output.String())
	}
}

// module writes files into a fresh directory, a module's.
func module(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, source := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// A package checks in the context its build had: its target's sizes and its module's language
// version, so an error only they give is no unresolved name, and its files' cgo, which a build without cgo leaves out,
// so a name such a file declares is the environment's, not the change's.
func TestHeavyAPackageFailsOnUnresolvedNamesOnlyInItsOwnBuildContext(t *testing.T) {
	plain := map[string]string{"go.mod": "module m\n\ngo 1.22\n", "a/a.go": "package a\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { _ = New() }\n"}
	with := func(files map[string]string) map[string]string {
		merged := maps.Clone(plain)
		maps.Copy(merged, files)
		return merged
	}
	for _, test := range []struct {
		name, arch, cgo, goflags string
		files                    map[string]string
		want                     string
	}{
		{"target sizes", "386", "0", "", map[string]string{"go.mod": "module m\n\ngo 1.22\n", "a/a.go": "package a\n",
			"a/a_test.go": "package a\n\nimport (\n\t\"testing\"\n\t\"unsafe\"\n)\n\nfunc TestA(t *testing.T) { var _ [unsafe.Sizeof(uintptr(0)) - 8]int; _ = New() }\n"}, ""},
		{"language version", "", "0", "", map[string]string{"go.mod": "module m\n\ngo 1.20\n", "a/a.go": "package a\n",
			"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { m := map[int]int{}; clear(m); _ = New() }\n"}, ""},
		{"ignored cgo", "", "0", "", map[string]string{"go.mod": "module m\n\ngo 1.22\n", "a/a.go": "package a\n",
			"a/native.go": "package a\n\nimport \"C\"\n\nfunc Native() {}\n",
			"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { Native() }\n"}, ""},
		{"compiler language override", "", "0", "-gcflags=m/a=-lang=go1.20", map[string]string{"go.mod": "module m\n\ngo 1.22\n", "a/a.go": "package a\n",
			"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { m := map[int]int{}; clear(m); _ = New() }\n"}, ""},
		{"source overlay", "", "0", "-overlay=overlay.json", map[string]string{"go.mod": "module m\n\ngo 1.22\n", "a/a.go": "package a\n",
			"overlay.json": `{"Replace": {"a/a_test.go": "a/replaced.txt"}}`, "a/replaced.txt": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { var _ int = \"\"; _ = New() }\n",
			"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { _ = New() }\n"}, ""},
		{"ignored cgo, raw", "", "0", "", map[string]string{"go.mod": "module m\n\ngo 1.22\n", "a/a.go": "package a\n",
			"a/native.go": "package a\n\nimport `C`\n\nfunc Native() {}\n",
			"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { Native() }\n"}, ""},
		{"ignored cgo, escaped", "", "0", "", map[string]string{"go.mod": "module m\n\ngo 1.22\n", "a/a.go": "package a\n",
			"a/native.go": "package a\n\nimport \"\\x43\"\n\nfunc Native() {}\n",
			"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { Native() }\n"}, ""},
		{"quoted compiler override", "", "0", "'-gcflags=m/a=-lang=go1.20'", with(map[string]string{
			"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { m := map[int]int{}; clear(m); _ = New() }\n"}), ""},
		{"quoted overlay", "", "0", `"-overlay=overlay.json"`, with(map[string]string{
			"overlay.json": `{"Replace": {"a/a_test.go": "a/replaced.txt"}}`, "a/replaced.txt": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { var _ int = \"\"; _ = New() }\n"}), ""},
		{"assembly", "", "0", "", with(map[string]string{"a/a.go": "package a\n\nfunc Asm()\n",
			"a/a_amd64.s": "#ifdef GOAMD64_v1\n#include \"missing.h\"\n#endif\nTEXT ·Asm(SB),0,$0\n\tRET\n",
			"a/a_386.s":   "TEXT ·Asm(SB),0,$0\n\tRET\n", "a/a_arm64.s": "TEXT ·Asm(SB),0,$0\n\tRET\n"}), ""},
		// Automatic PGO reads a main package's profile, never a library's: a test of a library holding
		// one, even malformed, builds as the checker sees it. A main's profile fails before compiling,
		// which the report filter counts as other.
		{"a library's default profile", "", "0", "", with(map[string]string{"a/default.pgo": "not a profile\n"}), "unresolved"},
		{"flags go list reproduces", "", "0", "-mod=mod -modcacherw -trimpath -tags=a,b -buildvcs=false", plain, "unresolved"},
		{"a test flag, which reaches no build", "", "0", "-short", plain, "unresolved"},
		{"a workspace", "", "0", "", with(map[string]string{"go.work": "go 1.22\n\nuse .\n"}), "unresolved"},
		{"compiled cgo", "", "1", "", map[string]string{"go.mod": "module m\n\ngo 1.22\n", "a/a.go": "package a\n",
			"a/native.go": "package a\n\nimport \"C\"\n\nfunc Native() {}\n",
			"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { Native(); _ = New() }\n"}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("CGO_ENABLED", test.cgo)
			t.Setenv("GOARCH", cmp.Or(test.arch, runtime.GOARCH))
			t.Setenv("GOFLAGS", test.goflags)
			var output strings.Builder
			if err := Go(module(t, test.files), []string{"./a"}, &output); err != nil {
				t.Fatal(err)
			}
			// Every package that failed says the cause, the test variant among them.
			lines, cause := strings.Split(strings.TrimSpace(output.String()), "\n"), `","BuildCause":"`+cmp.Or(test.want, "other")+`"}`
			if !slices.Contains(lines, `{"ImportPath":"m/a [m/a.test]`+cause) || slices.ContainsFunc(lines, func(line string) bool { return !strings.HasSuffix(line, cause) }) {
				t.Errorf("%q, want each %s", output.String(), cause)
			}
		})
	}
}

// A go that PATH or a module's toolchain line selects other than the one the codes were verified
// for says nothing of any package.
func TestHeavyAnotherSelectedGoSaysNothing(t *testing.T) {
	dir := module(t, map[string]string{"go.mod": "module m\n\ngo 1.22\n", "a/a.go": "package a\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { _ = New() }\n"})
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\n[ \"$1 $2\" = \"env GOVERSION\" ] && { echo go1.0; "+goTool(t)+" env GOARCH GOFLAGS; exit 0; }\nexec "+goTool(t)+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var output strings.Builder
	if err := Go(dir, []string{"./a"}, &output); err == nil || !strings.Contains(err.Error(), "verified for") || output.Len() > 0 {
		t.Errorf("%v: %q", err, output.String())
	}
}

// goTool is the go that PATH selects.
func goTool(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// Of the real go's test builds, each package that fails to compile itself is named, as go test's
// FailedBuild names it, with its cause: an external test with its package's test variant's
// declarations, and an internal one whose names are unresolved; one that builds, or one whose
// import failed to, is not.
func TestHeavyGoNamesEachPackageThatFailedToCompileWithItsCause(t *testing.T) {
	t.Setenv("GOFLAGS", "") // the plain build its causes mean, whatever the caller's
	dir := t.TempDir()
	for name, source := range map[string]string{
		"go.mod": "module m\n\ngo 1.22\n",
		"a/a.go": "package a\n\nfunc Old() int { return 1 }\n", "a/export_test.go": "package a\n\nvar Internal = 1\n",
		"a/x_test.go": "package a_test\n\nimport (\n\t\"testing\"\n\n\t\"m/a\"\n)\n\nfunc TestX(t *testing.T) { var _ string = a.Internal; _ = a.New }\n",
		"b/b.go":      "package b\n", "b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) { _ = New() }\n",
		"b/x_test.go": "package b_test\n\nimport (\n\t\"testing\"\n\n\t_ \"m/b\"\n)\n\nfunc TestX(t *testing.T) {}\n",
		"c/c.go":      "package c\n", "c/c_test.go": "package c\n\nimport \"testing\"\n\nfunc TestC(t *testing.T) {}\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var output strings.Builder
	if err := Go(dir, []string{"./a", "./b", "./c"}, &output); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	slices.Sort(lines)
	if want := []string{`{"ImportPath":"m/a_test [m/a.test]","BuildCause":"other"}`, `{"ImportPath":"m/b [m/b.test]","BuildCause":"unresolved"}`}; !slices.Equal(lines, want) {
		t.Errorf("%q, want %q", lines, want)
	}
}
