package platform

import (
	"path/filepath"
	"testing"
)

func TestNativePolicyKeepsHostCommandAndContainerProperties(t *testing.T) {
	for _, row := range []struct {
		native, launcher, key, containerRoot string
		hostPaths                            bool
	}{
		{"linux", "sh", "", "", true},
		{"darwin", "sh", "", "", true},
		{"windows", "powershell", "SYSTEMROOT", "/var/cache/keroack", false},
	} {
		t.Run(row.native, func(t *testing.T) {
			policy, err := ForNativeOS(row.native)
			if err != nil || policy.DefaultLauncher != row.launcher || policy.CommandEnvironmentKey != row.key || policy.ActContainerRoot != row.containerRoot || policy.ActHostPaths != row.hostPaths {
				t.Fatalf("native %s: %+v %v", row.native, policy, err)
			}
		})
	}
	for _, name := range []string{"windows-x64", "macos", "freebsd", ""} {
		if policy, err := ForNativeOS(name); err == nil || policy != (Policy{}) {
			t.Fatalf("native alias %q accepted: %+v %v", name, policy, err)
		}
	}
}

func TestHeavyActConfigDiscoveryUsesAmbientActRules(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	local := filepath.Join(home, "ambient-local")
	t.Setenv("LOCALAPPDATA", local)
	for _, row := range []struct {
		os   OS
		want string
	}{
		{Linux, filepath.Join(home, ".config")},
		{MacOS, filepath.Join(home, "Library", "Application Support")},
		{Windows, local},
	} {
		policy, err := ForOS(row.os)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("XDG_CONFIG_HOME", "relative/override")
		if got, err := policy.ActConfigHome(); err != nil || got != "relative/override" {
			t.Fatalf("%s override: %q %v", row.os, got, err)
		}
		t.Setenv("XDG_CONFIG_HOME", "")
		if got, err := policy.ActConfigHome(); err != nil || got != row.want {
			t.Fatalf("%s default: %q %v want %q", row.os, got, err, row.want)
		}
	}
	t.Setenv("LOCALAPPDATA", "")
	policy, _ := ForOS(Windows)
	if got, err := policy.ActConfigHome(); err != nil || got != "" {
		t.Fatalf("missing ambient folder: %q %v", got, err)
	}
}
