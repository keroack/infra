package strategy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
)

func TestManagerInstallRejectsConcurrentHomeMutation(t *testing.T) {
	for _, unit := range []string{"python", "cargo", "rustup"} {
		t.Run(unit, func(t *testing.T) {
			cat, err := catalog.Load("../../catalog.json")
			if err != nil {
				t.Fatal(err)
			}
			p := newTestProduction(cat, testLayout(t))
			platform := hostPlatform()
			uvRoot, err := p.Layout.packageRoot(cat, cat.Packages["uv"], platform, nil)
			if err != nil {
				t.Fatal(err)
			}
			name := "uv"
			if hostIsWindows() {
				name += ".exe"
			}
			if err := os.MkdirAll(uvRoot, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(uvRoot, name), []byte("fake uv"), 0o755); err != nil {
				t.Fatal(err)
			}
			p.Run = func(string, []string, []string) (CommandResult, error) {
				t.Fatal("manager mutated a locked home")
				return CommandResult{}, nil
			}
			release, err := acquireManagerLocks(p.defaultRootBase(unit, platform))
			if err != nil {
				t.Fatal(err)
			}
			if unit == "python" {
				err = p.installPython(cat.Packages["python"], platform, nil)
			} else {
				err = p.installRustup(cat.Packages["rust"], platform, nil)
			}
			if err == nil || !strings.Contains(err.Error(), "already running") {
				t.Fatalf("concurrent manager installation: %v", err)
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
			release, err = acquireManagerLocks(p.defaultRootBase("cargo", platform), p.defaultRootBase("rustup", platform), p.defaultRootBase("python", platform))
			if err != nil {
				t.Fatalf("failed acquisition leaked a manager lock: %v", err)
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestManagerLocksProtectEitherSharedRustHome(t *testing.T) {
	dir := t.TempDir()
	shared := filepath.Join(dir, "shared home")
	release, err := acquireManagerLocks(filepath.Join(dir, "first cargo"), shared)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if releaseSecond, err := acquireManagerLocks(shared, filepath.Join(dir, "second rustup")); err == nil {
		releaseSecond()
		t.Fatal("different root pairs bypassed their shared home's lock")
	}
}
