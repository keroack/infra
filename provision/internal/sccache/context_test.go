package sccache

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func absolute(parts ...string) string {
	root := string(filepath.Separator)
	if runtime.GOOS == "windows" {
		root = `C:\`
	}
	return filepath.Join(append([]string{root}, parts...)...)
}

func cacheContext() Context {
	return Context{
		PhysicalCache: absolute("c", "sccache"), Version: "0.19.0", Realm: NativeLinux,
		Executable:  ExecutableIdentity{Path: absolute("tools", "sccache"), SHA256: strings.Repeat("a", 64), FileID: "device:inode"},
		BudgetBytes: 1 << 30, Roots: []string{absolute("repo")},
		CollectionTargets: []string{absolute("c", "sccache"), absolute("c", "act")},
	}
}

func TestContextUsesAdmittedPhysicalIdentityAcrossCatalogsAndActOverrides(t *testing.T) {
	first := cacheContext()
	layout, err := first.Plan()
	if err != nil {
		t.Fatal(err)
	}
	wantCoordination := first.PhysicalCache + ".keroack-sccache"
	if layout.Payload != first.PhysicalCache || layout.Coordination != wantCoordination ||
		layout.VersionState != filepath.Join(wantCoordination, first.Version) || layout.Socket != filepath.Join(wantCoordination, first.Version, "server.sock") {
		t.Fatalf("not the family's own folder and a version-independent authority: %+v", layout)
	}
	// Two catalogs resolve different aliases to the same admitted identity. Their act
	// overrides, repositories, binaries and budgets must not split that authority.
	second := first
	second.Executable = ExecutableIdentity{Path: absolute("other-catalog", "sccache"), SHA256: strings.Repeat("b", 64), FileID: "other-file"}
	second.Roots = []string{absolute("other-repo")}
	second.BudgetBytes = 2 << 30
	second.CollectionTargets = []string{first.PhysicalCache, absolute("other-act")}
	other, err := second.Plan()
	if err != nil || other != layout {
		t.Fatalf("supplied alias identity split authority across catalogs/act roots: %+v, %v", other, err)
	}
	second.Version = "0.20.0-beta.1"
	other, err = second.Plan()
	// sccache keys its entries by its own version, so every version stores in the family's folder,
	// whose size cap ages a superseded version's out; only their servers' state stays apart.
	if err != nil || other.Payload != first.PhysicalCache || other.VersionState == layout.VersionState || other.Socket == layout.Socket || other.Coordination != layout.Coordination {
		t.Fatalf("versions must share the family's folder and separate state within one authority: %+v, %v", other, err)
	}
	second.PhysicalCache = absolute("another-cache")
	other, err = second.Plan()
	if err != nil || other.Coordination == layout.Coordination {
		t.Fatalf("distinct physical caches share authority: %+v, %v", other, err)
	}
}

// An invocation from outside every checkout registers no root and still plans.
func TestContextWithoutRootsPlans(t *testing.T) {
	c := cacheContext()
	c.Roots = nil
	if layout, err := c.Plan(); err != nil || layout.VersionState == "" {
		t.Fatalf("a context without roots: %+v, %v", layout, err)
	}
}

func TestContextRejectsIncompleteOrInvalidInputs(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*Context)
	}{
		{"missing cache", func(c *Context) { c.PhysicalCache = "" }},
		{"relative cache", func(c *Context) { c.PhysicalCache = "cache" }},
		{"root cache", func(c *Context) { c.PhysicalCache = absolute() }},
		{"unclean cache", func(c *Context) { c.PhysicalCache += string(filepath.Separator) + ".." }},
		{"non UTF-8 cache", func(c *Context) { c.PhysicalCache += "\xff" }},
		{"NUL cache", func(c *Context) { c.PhysicalCache += "\x00" }},
		{"newline cache", func(c *Context) { c.PhysicalCache += "\n" }},
		{"missing version", func(c *Context) { c.Version = "" }},
		{"escaping version", func(c *Context) { c.Version = "../0.19.0" }},
		{"backslash version", func(c *Context) { c.Version = `0.19.0\other` }},
		{"non UTF-8 version", func(c *Context) { c.Version = "0.19.0\xff" }},
		{"unknown realm", func(c *Context) { c.Realm = "linux-maybe-desktop" }},
		{"missing executable", func(c *Context) { c.Executable.Path = "" }},
		{"relative executable", func(c *Context) { c.Executable.Path = "sccache" }},
		{"root executable", func(c *Context) { c.Executable.Path = absolute() }},
		{"missing digest", func(c *Context) { c.Executable.SHA256 = "" }},
		{"short digest", func(c *Context) { c.Executable.SHA256 = "abcd" }},
		{"invalid digest", func(c *Context) { c.Executable.SHA256 = strings.Repeat("z", 64) }},
		{"missing file identity", func(c *Context) { c.Executable.FileID = "" }},
		{"non UTF-8 file identity", func(c *Context) { c.Executable.FileID = "\xff" }},
		{"blank file identity", func(c *Context) { c.Executable.FileID = " \t" }},
		{"missing root path", func(c *Context) { c.Roots = []string{""} }},
		{"relative root", func(c *Context) { c.Roots = []string{"repo"} }},
		{"missing collection path", func(c *Context) { c.CollectionTargets = []string{""} }},
		{"relative collection path", func(c *Context) { c.CollectionTargets = []string{"act"} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := cacheContext()
			test.change(&c)
			if layout, err := c.Plan(); err == nil || layout != (Layout{}) {
				t.Fatalf("unsafe context produced plan: %+v, %v", layout, err)
			}
		})
	}
}

func TestCoordinationRejectsPhysicalCollectionOverlap(t *testing.T) {
	c := cacheContext()
	coord := c.PhysicalCache + ".keroack-sccache"
	for _, target := range []string{coord, filepath.Dir(coord), filepath.Join(coord, "nested-native-cache")} {
		c.CollectionTargets = []string{target}
		if _, err := c.Plan(); err == nil || !strings.Contains(err.Error(), "overlap") {
			t.Fatalf("collection target %q can collect/nest coordination: %v", target, err)
		}
	}
	// The caller supplies an alias's physical identity as the target above; spelling
	// prefixes alone are not ancestry, and unrelated siblings remain usable.
	c.CollectionTargets = []string{coord + "-unrelated"}
	if _, err := c.Plan(); err != nil {
		t.Fatalf("unrelated sibling rejected: %v", err)
	}
}

func TestEndpointPlansRespectPlatformByteLimits(t *testing.T) {
	for _, test := range []struct {
		realm Realm
		limit int
	}{{NativeLinux, 107}, {NativeMacOS, 103}, {DesktopLinux, 107}} {
		t.Run(string(test.realm), func(t *testing.T) {
			c := cacheContext()
			c.Realm = test.realm
			c.PhysicalCache = absolute("é")
			initial, err := c.Plan()
			if err != nil {
				t.Fatal(err)
			}
			c.PhysicalCache += strings.Repeat("x", test.limit-len(initial.Socket))
			layout, err := c.Plan()
			if err != nil || len(layout.Socket) != test.limit {
				t.Fatalf("maximum UTF-8 byte pathname rejected: %+v, %v", layout, err)
			}
			c.PhysicalCache += "x"
			if _, err := c.Plan(); err == nil {
				t.Fatal("socket path beyond platform byte limit accepted")
			}
		})
	}
	c := cacheContext()
	c.Realm = NativeWindows
	c.PhysicalCache = absolute(strings.Repeat("x", 150))
	layout, err := c.Plan()
	if err != nil || layout.Socket != "" || layout.Payload != c.PhysicalCache {
		t.Fatalf("Windows must leave loopback allocation to its authority: %+v, %v", layout, err)
	}
}
