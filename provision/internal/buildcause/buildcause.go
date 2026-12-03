// Package buildcause says whether Go packages failed to build on unresolved names alone, by
// go/types' own error codes, which the compiler's console and go test -json carry as text only.
package buildcause

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// verified is the toolchain, the catalog's Go that builds this engine, whose go/types keeps its
// error codes where code reads them and numbers them as unresolved does; any other refuses.
var verified = "go1.27.3"

// unresolved are the codes, internal/types/errors' numbers, of a name, imported name, field or
// method a package uses that neither it nor its imports declare: MissingLitField,
// UndeclaredImportedName, UndeclaredName and MissingFieldOrMethod.
var unresolved = map[int64]bool{66: true, 73: true, 75: true, 76: true}

// code is err's go/types error code, which go/types keeps unexported as an unstable preview, read
// by reflection as gopls reads it.
func code(err types.Error) int64 {
	return reflect.ValueOf(err).FieldByName("go116code").Int()
}

// unresolvedOnly says whether the files of the package at path fail to type-check by config,
// each error leaving a name unresolved: a file that does not parse, or an error without such a
// code, says no.
func unresolvedOnly(fset *token.FileSet, path string, files []string, config types.Config) bool {
	var parsed []*ast.File
	for _, file := range files {
		syntax, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			return false
		}
		parsed = append(parsed, syntax)
	}
	var codes []int64
	config.Error = func(err error) { codes = append(codes, code(err.(types.Error))) }
	_, _ = config.Check(path, fset, parsed, nil)
	return len(codes) > 0 && !slices.ContainsFunc(codes, func(code int64) bool { return !unresolved[code] })
}

// listed is what go list says of a package a test build compiles.
type listed struct {
	ImportPath, Dir, Export                           string
	CompiledGoFiles, CgoFiles, IgnoredGoFiles, SFiles []string
	ImportMap                                         map[string]string
	Module                                            *struct{ GoVersion string }
}

// reproducible says whether the checker sees the package as its build did: in a module, which
// names its language version; without cgo, whose files, compiled or left out, declare names the
// build environment decides; and without assembly, which fails in passes the checker never runs.
func (l listed) reproducible() bool {
	if l.Module == nil || l.Module.GoVersion == "" || len(l.CgoFiles) > 0 || len(l.SFiles) > 0 {
		return false
	}
	for _, file := range l.IgnoredGoFiles {
		syntax, err := parser.ParseFile(token.NewFileSet(), filepath.Join(l.Dir, file), nil, parser.ImportsOnly)
		if err != nil || slices.ContainsFunc(syntax.Imports, func(spec *ast.ImportSpec) bool {
			path, err := strconv.Unquote(spec.Path.Value)
			return err != nil || path == "C"
		}) {
			return false
		}
	}
	return true
}

// reproduced are the build flags go list applies as the build does, and -short, which reaches
// neither. Any other, such as -gcflags with -lang or -overlay, changes what the build compiled in
// ways the checker does not see.
var reproduced = map[string]bool{"-mod": true, "-modcacherw": true, "-modfile": true, "-tags": true, "-buildvcs": true, "-trimpath": true, "-short": true}

// faithful says whether every flag, of GOFLAGS or among the patterns, is one go list reproduces.
func faithful(flags []string) bool {
	return !slices.ContainsFunc(flags, func(flag string) bool {
		name, _, _ := strings.Cut(flag, "=")
		return strings.HasPrefix(flag, "-") && !reproduced["-"+strings.TrimLeft(name, "-")]
	})
}

// Go prints, a JSON line each, every package that the tests of patterns, from dir, build and
// that failed to compile though go list built its imports: its ID, as go test's FailedBuild
// names it, and its BuildCause, unresolved where every one of its errors left a name unresolved,
// else other.
// Report unresolved only for a nonempty set of missing references faithful to the compiler's actual files, contents and imports.
func Go(dir string, patterns []string, stdout io.Writer) error {
	environment := exec.Command("go", "env", "GOVERSION", "GOARCH", "GOFLAGS")
	environment.Dir, environment.Stderr = dir, os.Stderr
	selected, err := environment.Output()
	if err != nil {
		return err
	}
	values := strings.Split(strings.TrimSuffix(string(selected), "\n"), "\n")
	if len(values) != 3 {
		return fmt.Errorf("go env printed %q", selected)
	}
	toolchain, arch := values[0], values[1]
	// GOFLAGS quoted by Go's rules is a context this does not tokenize: other.
	exact := !strings.ContainsAny(values[2], `'"`) && faithful(strings.Fields(values[2])) && faithful(patterns)
	if runtime.Version() != verified || toolchain != verified {
		return fmt.Errorf("go/types' error codes are verified for %s, not %s nor %s", verified, runtime.Version(), toolchain)
	}
	sizes := types.SizesFor("gc", arch)
	if sizes == nil {
		return fmt.Errorf("no sizes for %s", arch)
	}
	list := exec.Command("go", append([]string{"list", "-e", "-export", "-deps", "-test", "-compiled",
		"-json=ImportPath,Dir,Export,CompiledGoFiles,CgoFiles,IgnoredGoFiles,SFiles,ImportMap,Module"}, patterns...)...)
	list.Dir, list.Stderr = dir, os.Stderr
	output, err := list.Output()
	if err != nil {
		return err
	}
	var packages []listed
	exports := map[string]string{}
	for decoder := json.NewDecoder(bytes.NewReader(output)); decoder.More(); {
		var listing listed
		if err := decoder.Decode(&listing); err != nil {
			return err
		}
		packages, exports[listing.ImportPath] = append(packages, listing), listing.Export
	}
	encoder := json.NewEncoder(stdout)
	for _, listing := range packages {
		if listing.Export != "" || len(listing.CompiledGoFiles) == 0 {
			continue
		}
		fset, files := token.NewFileSet(), listing.CompiledGoFiles
		for index, file := range files {
			files[index] = filepath.Join(listing.Dir, file)
		}
		imports := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
			return os.Open(exports[cmp.Or(listing.ImportMap[path], path)])
		})
		config := types.Config{Importer: imports, Sizes: sizes}
		only := exact && listing.reproducible()
		if only {
			config.GoVersion = "go" + listing.Module.GoVersion
			only = unresolvedOnly(fset, listing.ImportPath, files, config)
		}
		cause := map[bool]string{true: "unresolved", false: "other"}[only]
		if err := encoder.Encode(struct{ ImportPath, BuildCause string }{listing.ImportPath, cause}); err != nil {
			return err
		}
	}
	return nil
}
