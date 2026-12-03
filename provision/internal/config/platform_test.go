package config

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestConfigurationTargetPaths(t *testing.T) {
	for _, row := range []struct {
		os, home, local, program, system, user, root string
	}{
		{"linux", "/home/a space", "", "", "/etc/keroack/config.toml", "/home/a space/.config/keroack/config.toml", "/home/a space/.cache/keroack"},
		{"macos", "/Users/a space", "", "", "/Library/Application Support/xyz.keroack.infra/config.toml", "/Users/a space/Library/Application Support/xyz.keroack.infra/config.toml", "/Users/a space/Library/Caches/xyz.keroack.infra"},
		{"windows", `C:\Users\a space`, `C:/redirected/local/`, `\\server\machine`, `\\server\machine\Keroack\config.toml`, `C:/redirected/local/\Keroack\config.toml`, `C:/redirected/local/\Keroack\Cache`},
	} {
		for _, arch := range []string{"x64", "arm64"} {
			t.Run(row.os+"-"+arch, func(t *testing.T) {
				facts := Facts{Platform: row.os + "-" + arch, Home: row.home, LocalAppData: row.local, ProgramData: row.program, XDGConfigHome: "unused-relative", XDGCacheHome: "unused-relative"}
				if row.os == "linux" {
					facts.XDGConfigHome, facts.XDGCacheHome = "", ""
				}
				paths, err := LayerPaths(facts)
				if want := (Paths{System: row.system, User: row.user}); err != nil || paths != want {
					t.Fatalf("layers = %+v, %v; want %+v", paths, err, want)
				}
				if root, err := DefaultRoot(facts); err != nil || root != row.root {
					t.Fatalf("root = %q, %v; want %q", root, err, row.root)
				}
			})
		}
	}
}

func TestConfigurationPathValidation(t *testing.T) {
	for _, row := range []struct {
		facts                       Facts
		layerError, rootError, root string
	}{
		{Facts{Platform: "linux-x64", Home: "relative", XDGCacheHome: "/xdg/cache"}, "home must be an absolute path", "", "/xdg/cache/keroack"},
		{Facts{Platform: "linux-x64", Home: "/h", XDGConfigHome: "relative", XDGCacheHome: "relative"}, "XDG_CONFIG_HOME must be an absolute path", "XDG_CACHE_HOME must be an absolute path", ""},
		{Facts{Platform: "macos-x64", Home: "relative"}, "home must be an absolute path", "", "relative/Library/Caches/xyz.keroack.infra"},
		{Facts{Platform: "windows-x64", LocalAppData: `D:\local`}, "Windows Known Folders are required", "", `D:\local\Keroack\Cache`},
		{Facts{Platform: "windows-x64", LocalAppData: "/posix", ProgramData: `C:\program`}, "Windows Known Folders are required", "Windows Known Folders are required", ""},
		{Facts{Platform: "linux-s390x", Home: "/h"}, "", "", "/h/.cache/keroack"},
		{Facts{Platform: "linux-", Home: "/h"}, "", "", "/h/.cache/keroack"},
		{Facts{Platform: "linux-x64", Home: "/h\n"}, "", "", "/h\n/.cache/keroack"},
		{Facts{Platform: "linux", Home: "/h"}, "unknown platform: linux", "unknown platform: linux", ""},
		{Facts{Platform: "plan9-x64", Home: "/h"}, "unknown platform: plan9-x64", "unknown platform: plan9-x64", ""},
	} {
		t.Run(row.facts.Platform+row.facts.Home+row.facts.LocalAppData, func(t *testing.T) {
			paths, err := LayerPaths(row.facts)
			if errorText(err) != row.layerError || err != nil && paths != (Paths{}) {
				t.Fatalf("layers = %+v, %v; want error %q", paths, err, row.layerError)
			}
			root, err := DefaultRoot(row.facts)
			if errorText(err) != row.rootError || root != row.root {
				t.Fatalf("root = %q, %v; want %q, %q", root, err, row.root, row.rootError)
			}
		})
	}
	for _, target := range []string{"linux-x64", "macos-arm64", "windows-arm64"} {
		for _, named := range []string{"relative", "/a\n", "C:\\a\r", "\\\\server\x00", "/a/../b", `C:/a/../b`, `\\server\share`} {
			facts := Facts{Platform: target, Home: "/h", LocalAppData: `C:\local`, ProgramData: `C:\program`, Getenv: func(string) string { return named }}
			paths, err := LayerPaths(facts)
			wantAbsolute := strings.HasPrefix(named, "/")
			if strings.HasPrefix(target, "windows-") {
				wantAbsolute = strings.HasPrefix(named, "C:/") || strings.HasPrefix(named, `\\`)
			}
			if wantAbsolute && !strings.ContainsAny(named, "\x00\r\n") {
				if err != nil || paths.File != named {
					t.Fatalf("%s named %q = %+v, %v", target, named, paths, err)
				}
			} else if errorText(err) != "KEROACK_CONFIG must be an absolute path" || paths != (Paths{}) {
				t.Fatalf("%s accepted named %q: %+v, %v", target, named, paths, err)
			}
		}
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestHeavyConfigurationLoadAdmissionAndTiming(t *testing.T) {
	for _, target := range []string{"linux-s390x", "macos-arm64", "windows-arm64", "linux", "plan9-x64"} {
		facts := Facts{Platform: target, Home: t.TempDir(), LocalAppData: `C:\local`, ProgramData: `C:\program`}
		cfg, err := Load(facts, nil)
		if target == "linux" || target == "plan9-x64" {
			if errorText(err) != "unknown platform: "+target {
				t.Fatalf("%s = %v", target, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		native := map[string]string{"linux": "linux", "darwin": "macos", "windows": "windows"}[runtime.GOOS]
		if got := len(cfg.Facts.Checkouts) != 0; got != strings.HasPrefix(target, native+"-") {
			t.Fatalf("%s on %s checkouts = %v", target, runtime.GOOS, cfg.Facts.Checkouts)
		}
	}
	facts := Facts{Platform: "linux-x64", Home: t.TempDir(), Checkouts: []string{}, Getenv: func(string) string {
		t.Fatal("read environment before rejecting layer paths")
		return ""
	}}
	facts.XDGConfigHome = "relative"
	if _, err := Load(facts, []string{"invalid flag"}); errorText(err) != "XDG_CONFIG_HOME must be an absolute path" {
		t.Fatalf("load validation order = %v", err)
	}
}

func TestHeavyForeignWindowsFamilyAndMountBytes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("foreign lexical rendering requires a non-Windows process")
	}
	facts := Facts{Platform: "windows-arm64", LocalAppData: `C:/local/`, ProgramData: `\\server\machine`}
	cfg, err := Load(facts, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range Families {
		if family.Name == "uv" {
			got, err := cfg.Family(family, Locations{})
			if err != nil || got.Path != `C:/local/\Keroack\Cache\uv` || !reflect.DeepEqual(got.Variables, map[string]string{"UV_CACHE_DIR": `C:/local/\Keroack\Cache\uv`}) {
				t.Fatalf("family = %+v, %v", got, err)
			}
		}
	}
	env, err := cfg.Env("container", Locations{}, Runtime{Runner: "runner", Catalog: "catalog", Root: "/cache"})
	if err != nil {
		t.Fatal(err)
	}
	want := Mount{Source: `C:/local/\Keroack\Cache\toolchains\runner\catalog`, Target: "/cache/toolchains"}
	found := false
	for _, mount := range env.Mounts {
		found = found || mount == want
	}
	if !found || env.Variables["XDG_DATA_HOME"] != "/cache/toolchains/data-versioned" || env.Variables["PYTHONPYCACHEPREFIX"] != "/cache/generated/python-bytecode" {
		t.Fatalf("environment = %+v", env)
	}
}

func TestHeavyDirenvTargetSpelling(t *testing.T) {
	for _, row := range []struct{ target, allow, content string }{
		{"linux-x64", `/srv/a space:/srv/a"quote`, "[global]\nbash_path = \"/bin/bash\"\n\n[whitelist]\nprefix = [\"/srv/a space/\", \"/srv/a\\\"quote/\"]\n"},
		{"macos-arm64", "/Users/a:/Users/b", "[global]\nbash_path = \"/opt/homebrew/bin/bash\"\n\n[whitelist]\nprefix = [\"/Users/a/\", \"/Users/b/\"]\n"},
		{"macos-x64", "/Users/a", "[global]\nbash_path = \"/usr/local/bin/bash\"\n\n[whitelist]\nprefix = [\"/Users/a/\"]\n"},
		{"windows-arm64", `C:\a space;\\server\a"quote`, "[global]\nbash_path = \"C:\\\\local\\\\Programs\\\\Git\\\\bin\\\\bash.exe\"\n\n[whitelist]\nprefix = [\"C:\\\\a space\\\\\", \"\\\\\\\\server\\\\a\\\"quote\\\\\"]\n"},
	} {
		t.Run(row.target, func(t *testing.T) {
			facts := Facts{Platform: row.target, Home: t.TempDir(), XDGConfigHome: t.TempDir(), LocalAppData: `C:\local`, ProgramData: `C:\program`, Checkouts: []string{}}
			cfg, err := Load(facts, []string{"direnv.allow=" + row.allow})
			if err != nil {
				t.Fatal(err)
			}
			filename, err := cfg.ApplyDirenv()
			if err != nil || filename != filepath.Join(facts.XDGConfigHome, "direnv", "direnv.toml") {
				t.Fatalf("apply = %q, %v", filename, err)
			}
			data, err := os.ReadFile(filename)
			if err != nil || string(data) != row.content {
				t.Fatalf("direnv = %q, %v; want %q", data, err, row.content)
			}
			cfg.values["direnv.allow"] = StringValue("relative")
			if _, err := cfg.ApplyDirenv(); errorText(err) != "direnv.allow: relative is not an absolute directory" {
				t.Fatalf("relative direnv = %v", err)
			}
			cfg.values["direnv.allow"] = StringValue("")
			if got, err := cfg.ApplyDirenv(); err != nil || got != "" {
				t.Fatalf("empty direnv = %q, %v", got, err)
			}
			if data, err := os.ReadFile(filename); err != nil || string(data) != row.content {
				t.Fatalf("empty allow changed direnv = %q, %v", data, err)
			}
			if row.target == "windows-arm64" {
				for _, local := range []string{"", "local"} {
					cfg.Facts.LocalAppData = local
					if _, err := cfg.ApplyDirenv(); errorText(err) != "Windows Known Folders are required" {
						t.Fatalf("direnv with LocalAppData %q = %v", local, err)
					}
					if data, err := os.ReadFile(filename); err != nil || string(data) != row.content {
						t.Fatalf("a failed apply changed direnv = %q, %v", data, err)
					}
				}
			} else {
				cfg.Facts.XDGConfigHome = ""
				cfg.values["direnv.allow"] = StringValue(row.allow)
				want := filepath.Join(facts.Home, ".config", "direnv", "direnv.toml")
				if got, err := cfg.ApplyDirenv(); err != nil || got != want {
					t.Fatalf("fallback direnv = %q, %v; want %q", got, err, want)
				}
			}
		})
	}
	facts := Facts{Platform: "macos-s390x", Home: t.TempDir(), XDGConfigHome: t.TempDir(), Checkouts: []string{}}
	cfg, err := Load(facts, []string{"direnv.allow=/Users/a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.ApplyDirenv(); errorText(err) != "unknown architecture: s390x" {
		t.Fatalf("direnv on s390x = %v", err)
	}
	if _, err := os.Stat(filepath.Join(facts.XDGConfigHome, "direnv", "direnv.toml")); !os.IsNotExist(err) {
		t.Fatalf("direnv on s390x wrote a file: %v", err)
	}
}
