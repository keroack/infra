package main_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

var provCatBeyondLinux = []string{"macos-x64", "macos-arm64", "windows-x64", "windows-arm64"}

func provCatRequireLinux(t testing.TB) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("Linux provisioning tests")
	}
	infratest.RequireBash(t)
}

func provCatRequireLinuxX64(t testing.TB) {
	t.Helper()
	provCatRequireLinux(t)
	if runtime.GOARCH != "amd64" {
		t.Skip("runs the Linux x64 engine this checkout builds")
	}
}

func provCatEnv(t testing.TB) map[string]string {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home with spaces")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", home, err)
	}
	return map[string]string{
		"HOME":                   home,
		"XDG_DATA_HOME":          filepath.Join(home, "data"),
		"XDG_STATE_HOME":         filepath.Join(home, "state"),
		"XDG_CACHE_HOME":         filepath.Join(home, "cache"),
		"XDG_CONFIG_HOME":        filepath.Join(home, "config"),
		"KEROACK_DOWNLOAD_CACHE": filepath.Join(root, "shared download cache"),
		"GITHUB_ACTIONS":         "true",
		"GITHUB_ENV":             filepath.Join(home, "github-env"),
		"GITHUB_PATH":            filepath.Join(home, "github-path"),
	}
}

func provCatSplitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func provCatDecodeJSON(t testing.TB, text string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("unmarshal json: %v\ninput:\n%s", err, text)
	}
	return out
}

func provCatRawArtifact(t testing.TB, raw map[string]any, id string) map[string]any {
	t.Helper()
	items, ok := raw["artifacts"].([]any)
	if !ok {
		t.Fatalf("catalog artifacts missing")
	}
	for _, entry := range items {
		obj, ok := entry.(map[string]any)
		if ok && obj["id"] == id {
			return obj
		}
	}
	t.Fatalf("catalog artifact %q not found", id)
	return nil
}

func provCatRawPackage(t testing.TB, raw map[string]any, id string) map[string]any {
	t.Helper()
	items, ok := raw["packages"].([]any)
	if !ok {
		t.Fatalf("catalog packages missing")
	}
	for _, entry := range items {
		obj, ok := entry.(map[string]any)
		if ok && obj["id"] == id {
			return obj
		}
	}
	t.Fatalf("catalog package %q not found", id)
	return nil
}

func provCatWriteSyntheticCatalog(t testing.TB, dir string, raw map[string]any) string {
	t.Helper()
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal synthetic catalog: %v", err)
	}
	data = append(data, '\n')
	infratest.WriteFile(t, filepath.Join(dir, "provision", "catalog.json"), data, 0o644)
	return dir
}

// provCatSnapshotFiles recursively hashes/reads every file beneath dir,
// following dir itself if dir is a symlink (matching Python Path.rglob("*")).
func provCatSnapshotFiles(t testing.TB, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out
		}
		t.Fatalf("stat %s: %v", dir, err)
	}
	var walk func(curr string)
	walk = func(curr string) {
		entries, err := os.ReadDir(curr)
		if err != nil {
			t.Fatalf("readdir %s: %v", curr, err)
		}
		for _, entry := range entries {
			full := filepath.Join(curr, entry.Name())
			linfo, err := os.Lstat(full)
			if err != nil {
				t.Fatalf("lstat %s: %v", full, err)
			}
			if linfo.IsDir() {
				walk(full)
				continue
			}
			if info, err := os.Stat(full); err == nil && info.Mode().IsRegular() {
				data, err := os.ReadFile(full)
				if err != nil {
					t.Fatalf("read %s: %v", full, err)
				}
				rel, err := filepath.Rel(dir, full)
				if err != nil {
					t.Fatalf("rel %s: %v", full, err)
				}
				out[filepath.ToSlash(rel)] = data
			}
		}
	}
	walk(dir)
	return out
}

func provCatMkTempInTmp(t testing.TB, prefix string) string {
	t.Helper()
	scratch, err := os.MkdirTemp("/tmp", prefix)
	if err != nil {
		t.Fatalf("mktemp in /tmp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(scratch) })
	resolved, err := filepath.EvalSymlinks(scratch)
	if err != nil {
		return scratch
	}
	return resolved
}

type provCatForbiddenRuntime struct {
	engine.Runtime
}

func (provCatForbiddenRuntime) BeginInstall(engine.Request) (func() error, error) {
	panic("installation lock accessed")
}

func TestHeavyConsumerToolResolvesToExactManagedPackage(t *testing.T) {
	provCatRequireLinuxX64(t)
	cases := []struct {
		capability string
		supplier   string
	}{
		{"b2", "b2"},
		{"cntb", "cntb"},
		{"helm", "helm"},
		{"stripe", "stripe"},
		{"talosctl", "talosctl"},
		{"tofu", "opentofu"},
		{"docker-compose", "docker-compose"},
	}
	cat := infratest.LoadCatalog(t)
	repoRoot := infratest.RepoRoot(t)
	for _, tc := range cases {
		t.Run(tc.capability, func(t *testing.T) {
			env := provCatEnv(t)
			res := infratest.RunEngine(t, env, repoRoot, "plan", "--capability", tc.capability, "--format", "json")
			plan := provCatDecodeJSON(t, res.Stdout)
			if !reflect.DeepEqual(plan["capabilities"], []any{tc.capability}) {
				t.Fatalf("capabilities = %#v, want [%s]", plan["capabilities"], tc.capability)
			}
			pin := cat.Package(t, tc.supplier).EffectivePin("linux-x64")
			pkgs := plan["packages"].([]any)
			if len(pkgs) != 1 {
				t.Fatalf("expected 1 package row, got %#v", pkgs)
			}
			row := pkgs[0].(map[string]any)
			if row["package"] != tc.supplier || row["version"] != pin {
				t.Fatalf("row = (%v, %v), want (%s, %s)", row["package"], row["version"], tc.supplier, pin)
			}
			wantRoot := filepath.Join(env["XDG_DATA_HOME"], "keroack", "packages", tc.supplier, pin)
			if row["root"] != wantRoot {
				t.Fatalf("root = %v, want %s", row["root"], wantRoot)
			}
			if _, err := os.Stat(env["GITHUB_PATH"]); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected GITHUB_PATH not to exist, stat err = %v", err)
			}
		})
	}
}

func TestHeavyOptInToolsRefuseVersionOtherThanPin(t *testing.T) {
	provCatRequireLinuxX64(t)
	cases := []struct {
		pkg     string
		pin     string
		version string
	}{
		{"docker-compose", "5.7.0", "5.6.0"},
		{"docker-compose", "5.7.0", "5.7"},
		{"docker-compose", "5.7.0", "latest"},
		{"b2", "5.0.4", "5.0.3"},
		{"b2", "5.0.4", "latest"},
		{"cntb", "1.7", "1.6"},
		{"cntb", "1.7", "latest"},
		{"stripe", "1.56.0", "1.55.0"},
		{"stripe", "1.56.0", "latest"},
		{"talosctl", "1.14.6", "1.14.5"},
		{"talosctl", "1.14.6", "latest"},
	}
	repoRoot := infratest.RepoRoot(t)
	for _, tc := range cases {
		t.Run(tc.pkg+"/"+tc.version, func(t *testing.T) {
			env := provCatEnv(t)
			refused := infratest.TryEngine(t, env, repoRoot, "install", tc.pkg, tc.version, "--elevation", "never")
			if refused.ExitCode == 0 {
				t.Fatalf("expected non-zero exit code for %s %s", tc.pkg, tc.version)
			}
			wantMsg := fmt.Sprintf("%s accepts only the catalog version: %s", tc.pkg, tc.pin)
			if !strings.Contains(refused.Stderr, wantMsg) {
				t.Fatalf("stderr %q missing %q", refused.Stderr, wantMsg)
			}
			pkgDir := filepath.Join(env["XDG_DATA_HOME"], "keroack", "packages", tc.pkg)
			if _, err := os.Stat(pkgDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected %s not to exist, stat err = %v", pkgDir, err)
			}
		})
	}
}

func TestHeavyOrdinaryConsumerPlansAndProbesAsBeforeCompose(t *testing.T) {
	provCatRequireLinuxX64(t)
	before := infratest.LoadCatalogRaw(t)
	for _, kind := range []string{"root_units", "capabilities", "packages"} {
		filtered := make([]any, 0)
		for _, item := range before[kind].([]any) {
			if item.(map[string]any)["id"] != "docker-compose" {
				filtered = append(filtered, item)
			}
		}
		before[kind] = filtered
	}
	filteredArtifacts := make([]any, 0)
	for _, item := range before["artifacts"].([]any) {
		if !strings.HasPrefix(item.(map[string]any)["id"].(string), "docker-compose-") {
			filteredArtifacts = append(filteredArtifacts, item)
		}
	}
	before["artifacts"] = filteredArtifacts

	synthetic := provCatWriteSyntheticCatalog(t, filepath.Join(t.TempDir(), "infra before compose"), before)
	env := provCatEnv(t)
	consumer := strings.Fields("bash direnv gh git go golangci-lint jq node pwsh python ripgrep uv")
	selection := make([]string, 0, len(consumer))
	for _, item := range consumer {
		selection = append(selection, "--capability="+item)
	}
	repoRoot := infratest.RepoRoot(t)

	args0 := append([]string{"plan"}, selection...)
	args0 = append(args0, "--format", "json")
	plan0 := provCatDecodeJSON(t, infratest.RunEngine(t, env, repoRoot, args0...).Stdout)

	args1 := append([]string{"--infra", synthetic, "plan"}, selection...)
	args1 = append(args1, "--format", "json")
	plan1 := provCatDecodeJSON(t, infratest.RunEngine(t, env, repoRoot, args1...).Stdout)

	if plan0["catalog_sha256"] == plan1["catalog_sha256"] {
		t.Fatalf("expected catalog_sha256 to differ, both %v", plan0["catalog_sha256"])
	}
	if !reflect.DeepEqual(plan0["packages"], plan1["packages"]) {
		t.Fatalf("packages differ:\nwith compose:    %#v\nwithout compose: %#v", plan0["packages"], plan1["packages"])
	}
	for _, row := range plan0["packages"].([]any) {
		if row.(map[string]any)["package"] == "docker-compose" {
			t.Fatalf("docker-compose should not be in ordinary consumer plan")
		}
	}
}

func TestHeavyConsumerToolRefusesUnsupportedPlatformsBeforeRuntimeSideEffects(t *testing.T) {
	provCatRequireLinux(t)
	cat, err := catalog.Load(infratest.RepoPath(t, "provision", "catalog.json"))
	if err != nil {
		t.Fatalf("catalog.Load: %v", err)
	}
	cases := []struct {
		capability string
		supplier   string
		refused    []string
	}{
		{"b2", "b2", []string{"macos-x64", "macos-arm64", "windows-arm64"}},
		{"cntb", "cntb", []string{"windows-arm64"}},
		{"stripe", "stripe", []string{"windows-arm64"}},
		{"helm", "helm", append([]string{"linux-arm64"}, provCatBeyondLinux...)},
		{"tofu", "opentofu", append([]string{"linux-arm64"}, provCatBeyondLinux...)},
		{"docker-compose", "docker-compose", slices.Clone(provCatBeyondLinux)},
	}
	for _, tc := range cases {
		t.Run(tc.capability, func(t *testing.T) {
			for _, plat := range tc.refused {
				eng := engine.Engine{
					Catalog:  cat,
					Platform: plat,
					Runtime:  provCatForbiddenRuntime{},
				}
				_, execErr := eng.Execute(engine.Request{
					Action:        engine.ActionInstall,
					SelectionKind: engine.SelectionCapabilities,
					Capabilities:  []string{tc.capability},
				})
				want := fmt.Sprintf("capability %s requires package %s, which is unavailable on %s", tc.capability, tc.supplier, plat)
				if execErr == nil || execErr.Error() != want {
					t.Fatalf("%s on %s: err = %v, want %q", tc.capability, plat, execErr, want)
				}
			}
		})
	}
}

func TestHeavyHelmCachedArchiveInstallsWithFileIdentityAndPublishesPath(t *testing.T) {
	provCatRequireLinuxX64(t)
	raw := infratest.LoadCatalogRaw(t)
	helmArt := provCatRawArtifact(t, raw, "helm-linux-x64")
	env := provCatEnv(t)
	payload := []byte("synthetic Helm executable; must never be invoked\n")
	archiveBytes := infratest.BuildTarGzBytes(t,
		infratest.ArchiveEntry{Name: "linux-amd64/helm", Body: payload, Mode: 0o755},
		infratest.ArchiveEntry{Name: "linux-amd64/LICENSE", Body: []byte("synthetic license\n"), Mode: 0o644},
	)
	digest := infratest.BytesSHA256(archiveBytes)
	helmArt["sha256"] = digest
	helmArt["url"] = "https://helm.invalid/helm-linux-amd64.tar.gz"
	synthetic := provCatWriteSyntheticCatalog(t, filepath.Join(t.TempDir(), "synthetic infra"), raw)
	cachePath := filepath.Join(env["KEROACK_DOWNLOAD_CACHE"], "helm-linux-x64-"+digest)
	infratest.WriteFile(t, cachePath, archiveBytes, 0o644)
	repoRoot := infratest.RepoRoot(t)

	infratest.RunEngine(t, env, repoRoot, "--infra", synthetic, "install", "--capability", "helm", "--elevation", "never")

	pin := provCatRawPackage(t, raw, "helm")["pin"].(string)
	root := filepath.Join(env["XDG_DATA_HOME"], "keroack", "packages", "helm", pin)
	executable := filepath.Join(root, "helm")
	gotPayload, err := os.ReadFile(executable)
	if err != nil {
		t.Fatalf("read %s: %v", executable, err)
	}
	if !bytes.Equal(gotPayload, payload) {
		t.Fatalf("helm payload mismatch")
	}
	info, err := os.Stat(executable)
	if err != nil {
		t.Fatalf("stat %s: %v", executable, err)
	}
	if info.Mode().Perm()&0o111 != 0o111 {
		t.Fatalf("helm mode = %o, want executable bits 0111", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(root, "linux-amd64")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected implicit archive root linux-amd64 to be stripped")
	}
	receiptPath := filepath.Join(root, ".keroack-receipts", "helm")
	receipt := infratest.ReadText(t, receiptPath)
	if !strings.Contains(receipt, fmt.Sprintf("version:%s\n", pin)) {
		t.Fatalf("receipt missing version:%s: %q", pin, receipt)
	}
	if !strings.Contains(receipt, fmt.Sprintf("artifact:helm-linux-x64:%s\n", digest)) {
		t.Fatalf("receipt missing artifact digest: %q", receipt)
	}
	if got := provCatSplitLines(infratest.ReadText(t, env["GITHUB_PATH"])); !slices.Equal(got, []string{root}) {
		t.Fatalf("GITHUB_PATH = %v, want [%s]", got, root)
	}
	cachedData, err := os.ReadFile(cachePath)
	if err != nil || !bytes.Equal(cachedData, archiveBytes) {
		t.Fatalf("download cache modified or unreadable: err=%v", err)
	}
	infratest.RunEngine(t, env, repoRoot, "--infra", synthetic, "verify", "--capability", "helm")
	activated := provCatDecodeJSON(t, infratest.RunEngine(t, env, repoRoot, "--infra", synthetic, "env", "--format", "json").Stdout)
	if !reflect.DeepEqual(activated["paths"], []any{root}) {
		t.Fatalf("env paths = %#v, want [%s]", activated["paths"], root)
	}

	if err := os.Chmod(executable, 0o644); err != nil {
		t.Fatalf("chmod 0644: %v", err)
	}
	refused := infratest.TryEngine(t, env, repoRoot, "--infra", synthetic, "verify", "--capability", "helm")
	if refused.ExitCode == 0 {
		t.Fatalf("expected verify to fail when helm is non-executable")
	}
	activated = provCatDecodeJSON(t, infratest.RunEngine(t, env, repoRoot, "--infra", synthetic, "env", "--format", "json").Stdout)
	if !reflect.DeepEqual(activated["paths"], []any{}) {
		t.Fatalf("env paths after non-executable = %#v, want []", activated["paths"])
	}
	if err := os.Chmod(executable, 0o755); err != nil {
		t.Fatalf("chmod 0755: %v", err)
	}
	infratest.WriteText(t, receiptPath, "version:4.2.0\n")
	refused = infratest.TryEngine(t, env, repoRoot, "--infra", synthetic, "verify", "--capability", "helm")
	if refused.ExitCode == 0 {
		t.Fatalf("expected verify to fail after receipt version tampering")
	}
}

func TestHeavyCntbCachedArchiveInstallsWithFileIdentityAndPublishesPath(t *testing.T) {
	provCatRequireLinuxX64(t)
	raw := infratest.LoadCatalogRaw(t)
	cntbArt := provCatRawArtifact(t, raw, "cntb-linux-x64")
	env := provCatEnv(t)
	payload := []byte("synthetic cntb executable; must never be invoked\n")
	archiveBytes := infratest.BuildTarGzBytes(t,
		infratest.ArchiveEntry{Name: "cntb", Body: payload, Mode: 0o755},
		infratest.ArchiveEntry{Name: "LICENSE", Body: []byte("synthetic license\n"), Mode: 0o644},
		infratest.ArchiveEntry{Name: "README.md", Body: []byte("synthetic readme\n"), Mode: 0o644},
	)
	digest := infratest.BytesSHA256(archiveBytes)
	cntbArt["sha256"] = digest
	cntbArt["url"] = "https://cntb.invalid/cntb-linux-amd64.tar.gz"
	synthetic := provCatWriteSyntheticCatalog(t, filepath.Join(t.TempDir(), "synthetic infra"), raw)
	cachePath := filepath.Join(env["KEROACK_DOWNLOAD_CACHE"], "cntb-linux-x64-"+digest)
	infratest.WriteFile(t, cachePath, archiveBytes, 0o644)
	repoRoot := infratest.RepoRoot(t)

	infratest.RunEngine(t, env, repoRoot, "--infra", synthetic, "install", "--capability", "cntb", "--elevation", "never")

	pin := provCatRawPackage(t, raw, "cntb")["pin"].(string)
	root := filepath.Join(env["XDG_DATA_HOME"], "keroack", "packages", "cntb", pin)
	executable := filepath.Join(root, "cntb")
	gotPayload, err := os.ReadFile(executable)
	if err != nil {
		t.Fatalf("read %s: %v", executable, err)
	}
	if !bytes.Equal(gotPayload, payload) {
		t.Fatalf("cntb payload mismatch")
	}
	info, err := os.Stat(executable)
	if err != nil {
		t.Fatalf("stat %s: %v", executable, err)
	}
	if info.Mode().Perm()&0o111 != 0o111 {
		t.Fatalf("cntb mode = %o, want executable bits 0111", info.Mode().Perm())
	}
	receipt := infratest.ReadText(t, filepath.Join(root, ".keroack-receipts", "cntb"))
	if !strings.Contains(receipt, fmt.Sprintf("version:%s\n", pin)) {
		t.Fatalf("receipt missing version:%s: %q", pin, receipt)
	}
	if !strings.Contains(receipt, fmt.Sprintf("artifact:cntb-linux-x64:%s\n", digest)) {
		t.Fatalf("receipt missing artifact digest: %q", receipt)
	}
	if got := provCatSplitLines(infratest.ReadText(t, env["GITHUB_PATH"])); !slices.Equal(got, []string{root}) {
		t.Fatalf("GITHUB_PATH = %v, want [%s]", got, root)
	}
	infratest.RunEngine(t, env, repoRoot, "--infra", synthetic, "verify", "--capability", "cntb")
	activated := provCatDecodeJSON(t, infratest.RunEngine(t, env, repoRoot, "--infra", synthetic, "env", "--format", "json").Stdout)
	if !reflect.DeepEqual(activated["paths"], []any{root}) {
		t.Fatalf("env paths = %#v, want [%s]", activated["paths"], root)
	}

	if err := os.Chmod(executable, 0o644); err != nil {
		t.Fatalf("chmod 0644: %v", err)
	}
	refused := infratest.TryEngine(t, env, repoRoot, "--infra", synthetic, "verify", "--capability", "cntb")
	if refused.ExitCode == 0 {
		t.Fatalf("expected verify to fail when cntb is non-executable")
	}
}

func TestHeavyStripeCachedArchiveInstallsWithFileIdentityAndPublishesPath(t *testing.T) {
	provCatRequireLinuxX64(t)
	raw := infratest.LoadCatalogRaw(t)
	stripeArt := provCatRawArtifact(t, raw, "stripe-linux-x64")
	env := provCatEnv(t)
	payload := []byte("synthetic stripe executable; must never be invoked\n")
	archiveBytes := infratest.BuildTarGzBytes(t,
		infratest.ArchiveEntry{Name: "stripe", Body: payload, Mode: 0o755},
	)
	digest := infratest.BytesSHA256(archiveBytes)
	stripeArt["sha256"] = digest
	stripeArt["url"] = "https://stripe.invalid/stripe_1.56.0_linux_x86_64.tar.gz"
	synthetic := provCatWriteSyntheticCatalog(t, filepath.Join(t.TempDir(), "synthetic infra"), raw)
	cachePath := filepath.Join(env["KEROACK_DOWNLOAD_CACHE"], "stripe-linux-x64-"+digest)
	infratest.WriteFile(t, cachePath, archiveBytes, 0o644)
	repoRoot := infratest.RepoRoot(t)

	infratest.RunEngine(t, env, repoRoot, "--infra", synthetic, "install", "--capability", "stripe", "--elevation", "never")

	pin := provCatRawPackage(t, raw, "stripe")["pin"].(string)
	root := filepath.Join(env["XDG_DATA_HOME"], "keroack", "packages", "stripe", pin)
	executable := filepath.Join(root, "stripe")
	gotPayload, err := os.ReadFile(executable)
	if err != nil {
		t.Fatalf("read %s: %v", executable, err)
	}
	if !bytes.Equal(gotPayload, payload) {
		t.Fatalf("stripe payload mismatch")
	}
	info, err := os.Stat(executable)
	if err != nil {
		t.Fatalf("stat %s: %v", executable, err)
	}
	if info.Mode().Perm()&0o111 != 0o111 {
		t.Fatalf("stripe mode = %o, want executable bits 0111", info.Mode().Perm())
	}
	receipt := infratest.ReadText(t, filepath.Join(root, ".keroack-receipts", "stripe"))
	if !strings.Contains(receipt, fmt.Sprintf("version:%s\n", pin)) {
		t.Fatalf("receipt missing version:%s: %q", pin, receipt)
	}
	if !strings.Contains(receipt, fmt.Sprintf("artifact:stripe-linux-x64:%s\n", digest)) {
		t.Fatalf("receipt missing artifact digest: %q", receipt)
	}
	if got := provCatSplitLines(infratest.ReadText(t, env["GITHUB_PATH"])); !slices.Equal(got, []string{root}) {
		t.Fatalf("GITHUB_PATH = %v, want [%s]", got, root)
	}
	infratest.RunEngine(t, env, repoRoot, "--infra", synthetic, "verify", "--capability", "stripe")
	activated := provCatDecodeJSON(t, infratest.RunEngine(t, env, repoRoot, "--infra", synthetic, "env", "--format", "json").Stdout)
	if !reflect.DeepEqual(activated["paths"], []any{root}) {
		t.Fatalf("env paths = %#v, want [%s]", activated["paths"], root)
	}

	if err := os.Chmod(executable, 0o644); err != nil {
		t.Fatalf("chmod 0644: %v", err)
	}
	refused := infratest.TryEngine(t, env, repoRoot, "--infra", synthetic, "verify", "--capability", "stripe")
	if refused.ExitCode == 0 {
		t.Fatalf("expected verify to fail when stripe is non-executable")
	}
}

func TestHeavyGolangciLintCapabilityInstallsGoBeforeLinter(t *testing.T) {
	provCatRequireLinuxX64(t)
	env := provCatEnv(t)
	res := infratest.RunEngine(t, env, infratest.RepoRoot(t), "plan", "--capability", "golangci-lint", "--format", "json")
	plan := provCatDecodeJSON(t, res.Stdout)
	var names []string
	for _, row := range plan["packages"].([]any) {
		names = append(names, row.(map[string]any)["package"].(string))
	}
	if !slices.Equal(names, []string{"go", "golangci-lint"}) {
		t.Fatalf("packages = %v, want [go golangci-lint]", names)
	}
}

func TestHeavyRustCapabilityInstallsSccacheBeforeToolchain(t *testing.T) {
	provCatRequireLinuxX64(t)
	env := provCatEnv(t)
	res := infratest.RunEngine(t, env, infratest.RepoRoot(t), "plan", "--capability", "rust", "--format", "json")
	plan := provCatDecodeJSON(t, res.Stdout)
	var names []string
	for _, row := range plan["packages"].([]any) {
		names = append(names, row.(map[string]any)["package"].(string))
	}
	if !slices.Equal(names, []string{"sccache", "rust"}) {
		t.Fatalf("packages = %v, want [sccache rust]", names)
	}
}

func TestHeavySccacheCachedArchiveInstallsAndPublishesRustcWrapper(t *testing.T) {
	provCatRequireLinuxX64(t)
	cases := []struct {
		execution   string
		admission   string
		watchDamage string
	}{
		{"host", "payload_alias", "absent_frontend"},
		{"host", "root_separator", "foreign_frontend"},
		{"host", "payload_alias", "absent_record"},
		{"host", "root_separator", "foreign_record"},
		{"host", "attach_only", "foreign_frontend"},
		{"host", "invalid_control", "absent_record"},
		{"host", "bound_cargo", "absent_frontend"},
		{"ci", "", ""},
	}
	repoRoot := infratest.RepoRoot(t)
	for _, tc := range cases {
		name := tc.execution
		if tc.admission != "" || tc.watchDamage != "" {
			name = fmt.Sprintf("%s/%s/%s", tc.execution, tc.admission, tc.watchDamage)
		}
		t.Run(name, func(t *testing.T) {
			raw := infratest.LoadCatalogRaw(t)
			sccacheArt := provCatRawArtifact(t, raw, "sccache-linux-x64")
			env := provCatEnv(t)
			env["KEROACK_SCCACHE_ATTACH_ONLY"] = ""
			payload := []byte("#!/bin/sh\n" +
				"# Native gap: the fixture records managed server startup without a real cache daemon.\n" +
				`printf "%s\n" "$SCCACHE_DIR" "$SCCACHE_SERVER_UDS" "$SCCACHE_BASEDIRS" ` +
				`"$SCCACHE_START_SERVER" "$SCCACHE_NO_DAEMON" "$SCCACHE_IDLE_TIMEOUT" "$#" ` +
				`> "$HOME/sccache-server-started"` + "\nexit 17\n")
			archiveRootName := sccacheArt["archive_root_name"].(string)
			archiveBytes := infratest.BuildTarGzBytes(t,
				infratest.ArchiveEntry{Name: archiveRootName + "/sccache", Body: payload, Mode: 0o755},
				infratest.ArchiveEntry{Name: archiveRootName + "/LICENSE", Body: []byte("synthetic license\n"), Mode: 0o644},
			)
			digest := infratest.BytesSHA256(archiveBytes)
			sccacheArt["sha256"] = digest
			sccacheArt["size"] = len(archiveBytes)
			sccacheArt["critical_files"] = []any{
				map[string]any{"path": "sccache", "sha256": infratest.BytesSHA256(payload)},
			}
			sccacheArt["url"] = "https://sccache.invalid/sccache-linux-x64.tar.gz"
			synthetic := provCatWriteSyntheticCatalog(t, filepath.Join(t.TempDir(), "synthetic infra"), raw)
			cachePath := filepath.Join(env["KEROACK_DOWNLOAD_CACHE"], "sccache-linux-x64-"+digest)
			infratest.WriteFile(t, cachePath, archiveBytes, 0o644)

			var policy []string
			if tc.execution != "host" {
				policy = []string{"--package-execution", tc.execution}
			}
			engineArgs := func(rest ...string) []string {
				return append([]string{"--infra", synthetic}, rest...)
			}
			installArgs := append([]string{"install"}, policy...)
			installArgs = append(installArgs, "--capability", "sccache", "--elevation", "never")
			installed := infratest.TryEngine(t, env, repoRoot, engineArgs(installArgs...)...)
			if installed.ExitCode != 0 {
				t.Fatalf("install failed (exit %d): %s", installed.ExitCode, installed.Stderr)
			}

			pin := provCatRawPackage(t, raw, "sccache")["pin"].(string)
			root := filepath.Join(env["XDG_DATA_HOME"], "keroack", "packages", "sccache", pin)
			rawBin := filepath.Join(root, "sccache")
			gotRaw, err := os.ReadFile(rawBin)
			if err != nil || !bytes.Equal(gotRaw, payload) {
				t.Fatalf("raw sccache mismatch: err=%v", err)
			}
			started := filepath.Join(env["HOME"], "sccache-server-started")
			if _, err := os.Stat(started); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("server should not have started during install")
			}
			published := provCatSplitLines(infratest.ReadText(t, env["GITHUB_ENV"]))
			if len(published) != 1 || !strings.HasPrefix(published[0], "RUSTC_WRAPPER=") {
				t.Fatalf("GITHUB_ENV = %v, want single RUSTC_WRAPPER=...", published)
			}
			wrapper := strings.TrimPrefix(published[0], "RUSTC_WRAPPER=")
			wrapperDir := filepath.Dir(wrapper)
			recordPath := filepath.Join(wrapperDir, ".keroack-managed-commands.json")
			var record map[string]any
			if tc.execution == "host" {
				if wrapper == rawBin {
					t.Fatalf("native activation still publishes the raw shared-endpoint client")
				}
				rel, err := filepath.Rel(env["XDG_STATE_HOME"], wrapper)
				if err != nil || strings.HasPrefix(rel, "..") {
					t.Fatalf("wrapper %s not inside XDG_STATE_HOME %s", wrapper, env["XDG_STATE_HOME"])
				}
				record = infratest.ReadJSONMap(t, recordPath)
				cmds := record["commands"].([]any)
				if cmds[0].(map[string]any)["raw"].(map[string]any)["path"] != rawBin {
					t.Fatalf("record raw path mismatch: %#v", record)
				}
				if err := filepath.WalkDir(env["XDG_STATE_HOME"], func(p string, d os.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if d.Name() == "publication.json" {
						t.Fatalf("unexpected publication.json at %s", p)
					}
					return nil
				}); err != nil {
					t.Fatalf("walk XDG_STATE_HOME: %v", err)
				}
			} else if wrapper != rawBin {
				t.Fatalf("ci wrapper = %s, want raw %s", wrapper, rawBin)
			}
			if got := provCatSplitLines(infratest.ReadText(t, env["GITHUB_PATH"])); !slices.Equal(got, []string{wrapperDir}) {
				t.Fatalf("GITHUB_PATH = %v, want [%s]", got, wrapperDir)
			}
			verifyArgs := append([]string{"verify"}, policy...)
			verifyArgs = append(verifyArgs, "--capability", "sccache")
			infratest.RunEngine(t, env, repoRoot, engineArgs(verifyArgs...)...)

			envArgs := append([]string{"env"}, policy...)
			envArgs = append(envArgs, "--format", "json")
			activated := provCatDecodeJSON(t, infratest.RunEngine(t, env, repoRoot, engineArgs(envArgs...)...).Stdout)
			if !reflect.DeepEqual(activated["variables"], map[string]any{"RUSTC_WRAPPER": wrapper}) {
				t.Fatalf("env variables = %#v", activated["variables"])
			}
			if !reflect.DeepEqual(activated["paths"], []any{wrapperDir}) {
				t.Fatalf("env paths = %#v", activated["paths"])
			}
			if tc.execution == "ci" {
				if _, ok := activated["managed_sccache"]; ok {
					t.Fatalf("ci env should not include managed_sccache: %#v", activated["managed_sccache"])
				}
			}

			if tc.execution == "host" {
				watched := provCatAnyToStrings(t, activated["watch_files"])
				enginePath := record["commands"].([]any)[0].(map[string]any)["engine"].(map[string]any)["path"].(string)
				for _, wantWatch := range []string{wrapper, recordPath, enginePath} {
					if !slices.Contains(watched, wantWatch) {
						t.Fatalf("watch_files %v missing %s", watched, wantWatch)
					}
				}
				originalWrapper, err := os.ReadFile(wrapper)
				if err != nil {
					t.Fatalf("read wrapper: %v", err)
				}
				target := recordPath
				if tc.watchDamage == "absent_frontend" || tc.watchDamage == "foreign_frontend" {
					target = wrapper
				}
				targetBytes, err := os.ReadFile(target)
				if err != nil {
					t.Fatalf("read target %s: %v", target, err)
				}
				targetInfo, err := os.Stat(target)
				if err != nil {
					t.Fatalf("stat target %s: %v", target, err)
				}
				targetMode := targetInfo.Mode().Perm()
				if tc.watchDamage == "absent_frontend" || tc.watchDamage == "absent_record" {
					if err := os.Remove(target); err != nil {
						t.Fatalf("remove %s: %v", target, err)
					}
				} else {
					infratest.WriteFile(t, target, []byte("foreign frontend or record; preserve\n"), targetMode)
				}
				beforeState := provCatSnapshotFiles(t, env["XDG_STATE_HOME"])
				for _, action := range [][]string{
					{"plan", "sccache", "--format", "json"},
					{"verify", "sccache"},
					{"env", "--format", "json"},
				} {
					observed := infratest.RunEngine(t, env, repoRoot, engineArgs(action...)...)
					if action[0] == "env" {
						doc := provCatDecodeJSON(t, observed.Stdout)
						if !reflect.DeepEqual(doc["variables"], map[string]any{}) {
							t.Fatalf("damaged env variables = %#v, want {}", doc["variables"])
						}
						if !reflect.DeepEqual(doc["paths"], []any{}) {
							t.Fatalf("damaged env paths = %#v, want []", doc["paths"])
						}
						if _, ok := doc["managed_sccache"]; ok {
							t.Fatalf("damaged env should omit managed_sccache")
						}
						obsWatch := provCatAnyToStrings(t, doc["watch_files"])
						for _, req := range []string{wrapper, recordPath, enginePath, rawBin} {
							if !slices.Contains(obsWatch, req) {
								t.Fatalf("damaged env watch_files %v missing %s", obsWatch, req)
							}
						}
					}
				}
				afterState := provCatSnapshotFiles(t, env["XDG_STATE_HOME"])
				if !reflect.DeepEqual(beforeState, afterState) {
					t.Fatalf("read-only actions mutated XDG_STATE_HOME")
				}
				infratest.WriteFile(t, target, targetBytes, targetMode)
				if err := os.Chmod(target, targetMode); err != nil {
					t.Fatalf("restore chmod: %v", err)
				}
				repaired := provCatDecodeJSON(t, infratest.RunEngine(t, env, repoRoot, engineArgs("env", "--format", "json")...).Stdout)
				if !reflect.DeepEqual(repaired["variables"], map[string]any{"RUSTC_WRAPPER": wrapper}) {
					t.Fatalf("repaired env variables = %#v", repaired["variables"])
				}
				if !reflect.DeepEqual(repaired["paths"], []any{wrapperDir}) {
					t.Fatalf("repaired env paths = %#v", repaired["paths"])
				}

				infratest.WriteFile(t, wrapper, []byte("foreign frontend; preserve\n"), 0o755)
				refused := infratest.TryEngine(t, env, repoRoot, engineArgs("install", "sccache", "--elevation", "never")...)
				if refused.ExitCode == 0 || !strings.Contains(refused.Stderr, "preserving foreign") {
					t.Fatalf("expected foreign frontend preservation error, got exit=%d stderr=%q", refused.ExitCode, refused.Stderr)
				}
				if got, _ := os.ReadFile(wrapper); string(got) != "foreign frontend; preserve\n" {
					t.Fatalf("foreign wrapper was overwritten: %q", string(got))
				}
				if got, _ := os.ReadFile(rawBin); !bytes.Equal(got, payload) {
					t.Fatalf("raw binary changed")
				}
				infratest.WriteFile(t, wrapper, originalWrapper, 0o755)

				physical := provCatMkTempInTmp(t, "sccache-bridge-*")
				checkout := filepath.Join(physical, "repo")
				if err := os.MkdirAll(checkout, 0o755); err != nil {
					t.Fatalf("mkdir checkout: %v", err)
				}
				infratest.RunCmd(t, infratest.CmdOptions{Dir: physical, Env: env}, "git", "-c", "init.templateDir=", "init", "--quiet", checkout)

				cacheEnv := maps.Clone(env)
				cacheEnv["KEROACK_CACHE_ROOT"] = filepath.Join(physical, "cache")
				mismatch := infratest.TryEngine(t, cacheEnv, physical, engineArgs(
					"sccache", "--managed", "--raw-executable", filepath.Join(root, "wrong-selected-client"), "--", "compiler",
				)...)
				if mismatch.ExitCode != 1 || !strings.Contains(mismatch.Stderr, "differs from the selected verified payload") {
					t.Fatalf("expected payload mismatch error, got exit=%d stderr=%q", mismatch.ExitCode, mismatch.Stderr)
				}
				if _, err := os.Stat(started); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("server should not start on payload mismatch")
				}

				forgedEnv := maps.Clone(cacheEnv)
				forgedEnv["SCCACHE_DIR"] = "/forged-payload"
				forgedEnv["SCCACHE_SERVER_UDS"] = "/forged-endpoint"
				forgedEnv["SCCACHE_BASEDIRS"] = "/forged-root"
				refused = infratest.TryCmd(t, infratest.CmdOptions{Dir: checkout, Env: forgedEnv},
					wrapper, "compiler", "", "雪", "--package-execution", "invalid")
				if refused.ExitCode != 1 || !strings.Contains(refused.Stderr, "foreground server exited before readiness") {
					t.Fatalf("expected foreground server readiness error, got exit=%d stderr=%q", refused.ExitCode, refused.Stderr)
				}
				wantStarted := []string{
					filepath.Join(physical, "cache", "sccache"),
					filepath.Join(physical, "cache", "sccache.keroack-sccache", pin, "server.sock"),
					checkout,
					"1",
					"1",
					"0",
					"0",
				}
				if got := provCatSplitLines(infratest.ReadText(t, started)); !slices.Equal(got, wantStarted) {
					t.Fatalf("started lines = %v, want %v", got, wantStarted)
				}
				if err := os.Remove(started); err != nil {
					t.Fatalf("remove started: %v", err)
				}

				prep := infratest.TryCmd(t, infratest.CmdOptions{Dir: checkout, Env: cacheEnv}, wrapper, "--prepare-guarded")
				if prep.ExitCode != 1 || !strings.Contains(prep.Stderr, "foreground server exited before readiness") {
					t.Fatalf("expected prepare-guarded readiness error, got exit=%d stderr=%q", prep.ExitCode, prep.Stderr)
				}
				if _, err := os.Stat(started); err != nil {
					t.Fatalf("explicit guarded preparation did not start admitted storage: %v", err)
				}
				if err := os.Remove(started); err != nil {
					t.Fatalf("remove started: %v", err)
				}

				invocationRoot := checkout
				invocationEnv := maps.Clone(cacheEnv)
				invocationCmd := wrapper
				invocationArgs := []string{"compiler"}
				legacy := filepath.Join(physical, "cache", "sccache-coordination-elsewhere")
				coordination := filepath.Join(physical, "cache", "sccache.keroack-sccache")
				switch tc.admission {
				case "payload_alias":
					if err := os.Rename(coordination, legacy); err != nil {
						t.Fatalf("rename coordination: %v", err)
					}
					infratest.WriteText(t, filepath.Join(legacy, "retained"), "legacy cache payload\n")
					if err := os.Symlink(legacy, coordination); err != nil {
						t.Fatalf("symlink coordination: %v", err)
					}
				case "root_separator":
					invocationRoot = filepath.Join(physical, fmt.Sprintf("repo%csplit", os.PathListSeparator))
					if err := os.MkdirAll(invocationRoot, 0o755); err != nil {
						t.Fatalf("mkdir root_separator: %v", err)
					}
					infratest.RunCmd(t, infratest.CmdOptions{Dir: physical, Env: env}, "git", "-c", "init.templateDir=", "init", "--quiet", invocationRoot)
				case "bound_cargo":
					invocationRoot = filepath.Join(physical, "owner")
					if err := os.MkdirAll(invocationRoot, 0o755); err != nil {
						t.Fatalf("mkdir owner: %v", err)
					}
					infratest.RunCmd(t, infratest.CmdOptions{Dir: physical, Env: env}, "git", "-c", "init.templateDir=", "init", "--quiet", invocationRoot)
					invocationCmd = infratest.HostEngine(t)
					invocationArgs = engineArgs("cache", "cargo-build", "run", "--owner", invocationRoot, "--", wrapper, "compiler")
				case "attach_only":
					invocationEnv["KEROACK_SCCACHE_ATTACH_ONLY"] = "1"
				case "invalid_control":
					invocationEnv["KEROACK_SCCACHE_ATTACH_ONLY"] = "invalid"
				default:
					t.Fatalf("unexpected admission %q", tc.admission)
				}
				beforeCoord := provCatSnapshotFiles(t, coordination)
				refused = infratest.TryCmd(t, infratest.CmdOptions{Dir: invocationRoot, Env: invocationEnv}, invocationCmd, invocationArgs...)
				if _, err := os.Stat(started); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("%s reached managed server startup", tc.admission)
				}
				if refused.ExitCode != 1 {
					t.Fatalf("%s exit = %d, want 1 (stderr=%q)", tc.admission, refused.ExitCode, refused.Stderr)
				}
				afterCoord := provCatSnapshotFiles(t, coordination)
				if !reflect.DeepEqual(beforeCoord, afterCoord) {
					t.Fatalf("%s mutated coordination dir", tc.admission)
				}
				if tc.admission == "payload_alias" {
					if got := infratest.ReadText(t, filepath.Join(legacy, "retained")); got != "legacy cache payload\n" {
						t.Fatalf("legacy retained = %q", got)
					}
				}

				wantManaged := map[string]any{
					"schema":               float64(1),
					"state":                "managed",
					"ensure":               []any{wrapper, "--prepare-guarded"},
					"compiler_environment": []any{[]any{"KEROACK_SCCACHE_ATTACH_ONLY", "1"}},
					"bindings":             map[string]any{"RUSTC_WRAPPER": wrapper},
					"path":                 wrapperDir,
				}
				if !reflect.DeepEqual(activated["managed_sccache"], wantManaged) {
					t.Fatalf("managed_sccache = %#v, want %#v", activated["managed_sccache"], wantManaged)
				}
			}

			tampered := append(slices.Clone(payload), []byte("# tampered executable\n")...)
			infratest.WriteFile(t, rawBin, tampered, 0o755)
			refused := infratest.TryEngine(t, env, repoRoot, engineArgs(verifyArgs...)...)
			if refused.ExitCode == 0 {
				t.Fatalf("expected verify to fail after raw binary tampering")
			}
			activated = provCatDecodeJSON(t, infratest.RunEngine(t, env, repoRoot, engineArgs(envArgs...)...).Stdout)
			if !reflect.DeepEqual(activated["variables"], map[string]any{}) {
				t.Fatalf("tampered env variables = %#v", activated["variables"])
			}
			if !reflect.DeepEqual(activated["paths"], []any{}) {
				t.Fatalf("tampered env paths = %#v", activated["paths"])
			}
			if _, ok := activated["managed_sccache"]; ok {
				t.Fatalf("tampered env should omit managed_sccache")
			}
			if tc.execution == "host" {
				scratch := provCatMkTempInTmp(t, "sccache-identity-*")
				idEnv := maps.Clone(env)
				idEnv["KEROACK_CACHE_ROOT"] = filepath.Join(scratch, "cache")
				refused = infratest.TryCmd(t, infratest.CmdOptions{Dir: scratch, Env: idEnv}, wrapper, "compiler")
				if refused.ExitCode != 1 || !strings.Contains(refused.Stderr, "has an unverified raw executable") {
					t.Fatalf("expected unverified raw executable error, got exit=%d stderr=%q", refused.ExitCode, refused.Stderr)
				}
				if _, err := os.Stat(started); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("tampered frontend started server")
				}
			}
		})
	}
}

func provCatAnyToStrings(t testing.TB, value any) []string {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("expected []any, got %T", value)
	}
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.(string)
	}
	return out
}

func provCatPinnedSccache(t testing.TB) string {
	t.Helper()
	found, err := exec.LookPath("sccache")
	if err != nil {
		t.Skip("sccache is not provisioned")
	}
	recordPath := filepath.Join(filepath.Dir(found), ".keroack-managed-commands.json")
	if info, err := os.Stat(recordPath); err == nil && info.Mode().IsRegular() {
		record := infratest.ReadJSONMap(t, recordPath)
		for _, entry := range record["commands"].([]any) {
			cmd := entry.(map[string]any)
			if cmd["name"] == "sccache" {
				return cmd["raw"].(map[string]any)["path"].(string)
			}
		}
	}
	return found
}

func provCatPublishedFrontend(t testing.TB) (map[string]string, string) {
	t.Helper()
	rawPayload, err := os.ReadFile(provCatPinnedSccache(t))
	if err != nil {
		t.Fatalf("read pinned sccache: %v", err)
	}
	raw := infratest.LoadCatalogRaw(t)
	sccacheArt := provCatRawArtifact(t, raw, "sccache-linux-x64")
	env := provCatEnv(t)
	archiveRootName := sccacheArt["archive_root_name"].(string)
	archiveBytes := infratest.BuildTarGzBytes(t,
		infratest.ArchiveEntry{Name: archiveRootName + "/sccache", Body: rawPayload, Mode: 0o755},
	)
	digest := infratest.BytesSHA256(archiveBytes)
	sccacheArt["sha256"] = digest
	sccacheArt["size"] = len(archiveBytes)
	sccacheArt["critical_files"] = []any{
		map[string]any{"path": "sccache", "sha256": infratest.BytesSHA256(rawPayload)},
	}
	sccacheArt["url"] = "https://sccache.invalid/sccache-linux-x64.tar.gz"
	synthetic := provCatWriteSyntheticCatalog(t, filepath.Join(t.TempDir(), "synthetic infra"), raw)
	cachePath := filepath.Join(env["KEROACK_DOWNLOAD_CACHE"], "sccache-linux-x64-"+digest)
	infratest.WriteFile(t, cachePath, archiveBytes, 0o644)
	installed := infratest.TryEngine(t, env, infratest.RepoRoot(t),
		"--infra", synthetic, "install", "--capability", "sccache", "--elevation", "never")
	if installed.ExitCode != 0 {
		t.Fatalf("install sccache failed (exit %d): %s", installed.ExitCode, installed.Stderr)
	}
	published := provCatSplitLines(infratest.ReadText(t, env["GITHUB_ENV"]))
	return env, strings.TrimPrefix(published[0], "RUSTC_WRAPPER=")
}

func TestHeavyManagedFrontendColdStartsServerAndBuildsCargoBinaries(t *testing.T) {
	provCatRequireLinuxX64(t)
	cargo, cargoErr := exec.LookPath("cargo")
	gitBin, gitErr := exec.LookPath("git")
	if cargoErr != nil || gitErr != nil {
		t.Skip("cargo and git are not provisioned")
	}
	tmpDir := t.TempDir()
	shim := filepath.Join(tmpDir, "git shim")
	asked := filepath.Join(tmpDir, "git calls")
	infratest.WriteStub(t, shim, "git", fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\nexec %q \"$@\"\n", asked, gitBin))

	env, wrapper := provCatPublishedFrontend(t)
	crate := filepath.Join(tmpDir, "crate")
	infratest.WriteText(t, filepath.Join(crate, "Cargo.toml"),
		"[package]\nname = \"probe\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n"+
			"[[bin]]\nname = \"probe-check\"\npath = \"src/main.rs\"\n")
	infratest.WriteText(t, filepath.Join(crate, "src", "main.rs"), "fn main() {}\n")
	infratest.WriteText(t, filepath.Join(crate, "tests", "bin.rs"),
		"#[test]\nfn the_binary_is_built() {\n    assert!(std::path::Path::new("+
			"env!(\"CARGO_BIN_EXE_probe-check\")).is_file());\n}\n")

	building := maps.Clone(env)
	building["PATH"] = shim + string(os.PathListSeparator) + os.Getenv("PATH")
	building["CARGO_HOME"] = filepath.Join(tmpDir, "cargo home")
	building["CARGO_TARGET_DIR"] = filepath.Join(tmpDir, "target")
	building["CARGO_INCREMENTAL"] = "0"
	building["CARGO_BUILD_JOBS"] = "2"
	for _, name := range []string{"RUSTUP_HOME", "RUSTUP_TOOLCHAIN"} {
		if val, ok := os.LookupEnv(name); ok {
			building[name] = val
		}
	}
	infratest.RunCmd(t, infratest.CmdOptions{Dir: crate, Env: building}, cargo, "generate-lockfile", "--offline")

	scratch := provCatMkTempInTmp(t, "sccache-cold-*")
	building["KEROACK_CACHE_ROOT"] = filepath.Join(scratch, "cache")
	defer func() {
		_ = infratest.TryCmd(t, infratest.CmdOptions{Dir: crate, Env: building}, wrapper, "--stop-server")
	}()
	withWrapper := maps.Clone(building)
	withWrapper["RUSTC_WRAPPER"] = wrapper
	built := infratest.TryCmd(t, infratest.CmdOptions{Dir: crate, Env: withWrapper}, cargo, "test", "--no-run", "--locked", "--offline")
	if built.ExitCode != 0 {
		t.Fatalf("cargo test --no-run failed (exit %d): %s", built.ExitCode, built.Stderr)
	}
	if _, err := os.Stat(asked); err == nil {
		for _, call := range provCatSplitLines(infratest.ReadText(t, asked)) {
			if strings.Contains(call, "--show-toplevel") {
				t.Fatalf("unexpected git --show-toplevel call: %s", call)
			}
		}
	}
}

func TestHeavyManagedFrontendCompilesGitDependencyInCargosHome(t *testing.T) {
	provCatRequireLinuxX64(t)
	cargo, cargoErr := exec.LookPath("cargo")
	gitBin, gitErr := exec.LookPath("git")
	if cargoErr != nil || gitErr != nil {
		t.Skip("cargo and git are not provisioned")
	}
	cat := infratest.LoadCatalog(t)
	sccachePin := cat.Package(t, "sccache").EffectivePin("linux-x64")

	placements := []struct {
		name     string
		location string
		checkout bool
		admitted bool
	}{
		{"cargo family", "crate", false, true},
		{"cargo home in a checkout", "crate", false, false},
		{"checkout in a family", "downloads/project", true, false},
		{"checkout in the cargo family", "cargo/project", true, false},
		{"registry sources", "cargo/registry/src/index.example-0123456789abcdef/vendored", true, true},
	}
	for _, tc := range placements {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			shim := filepath.Join(tmpDir, "git shim")
			asked := filepath.Join(tmpDir, "git calls")
			infratest.WriteStub(t, shim, "git", fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\nexec %q \"$@\"\n", asked, gitBin))

			env, wrapper := provCatPublishedFrontend(t)
			home := filepath.Join(env["XDG_STATE_HOME"], "keroack", "infra", "user-data", "cargo")
			if tc.name == "cargo home in a checkout" {
				infratest.RunCmd(t, infratest.CmdOptions{Dir: tmpDir}, gitBin, "-c", "init.templateDir=", "init", "-q", filepath.Join(tmpDir, "project"))
				home = filepath.Join(tmpDir, "project", ".cache", "cargo")
				env["KEROACK_CACHE_CARGO_PATH"] = home
			}
			folders := map[string]string{
				"cargo":     home,
				"downloads": env["KEROACK_DOWNLOAD_CACHE"],
			}
			first, rest, hasSlash := strings.Cut(tc.location, "/")
			var crate string
			if base, ok := folders[first]; ok && hasSlash {
				crate = filepath.Join(base, filepath.FromSlash(rest))
			} else {
				crate = filepath.Join(tmpDir, filepath.FromSlash(tc.location))
			}
			dependency := filepath.Join(tmpDir, "dependency")
			depURI := (&url.URL{Scheme: "file", Path: filepath.ToSlash(dependency)}).String()

			for _, item := range []struct {
				root     string
				manifest string
				source   string
			}{
				{dependency, "", "pub fn answer() -> u32 {\n    42\n}\n"},
				{crate, fmt.Sprintf("\n[dependencies]\ndependency = { git = %q }\n", depURI), "pub fn answer() -> u32 {\n    dependency::answer()\n}\n"},
			} {
				infratest.WriteText(t, filepath.Join(item.root, "src", "lib.rs"), item.source)
				infratest.WriteText(t, filepath.Join(item.root, "Cargo.toml"),
					fmt.Sprintf("[package]\nname = %q\nversion = \"0.1.0\"\nedition = \"2024\"\n%s", filepath.Base(item.root), item.manifest))
			}
			infratest.RunCmd(t, infratest.CmdOptions{Dir: tmpDir}, gitBin, "-c", "init.templateDir=", "init", "-q", dependency)
			infratest.RunCmd(t, infratest.CmdOptions{Dir: dependency}, gitBin, "add", "-A")
			infratest.RunCmd(t, infratest.CmdOptions{Dir: dependency}, gitBin, "commit", "-q", "-m", "dependency")
			if tc.checkout {
				infratest.RunCmd(t, infratest.CmdOptions{Dir: tmpDir}, gitBin, "-c", "init.templateDir=", "init", "-q", crate)
			}

			building := maps.Clone(env)
			building["PATH"] = shim + string(os.PathListSeparator) + os.Getenv("PATH")
			building["CARGO_HOME"] = home
			building["CARGO_TARGET_DIR"] = filepath.Join(tmpDir, "target")
			building["CARGO_INCREMENTAL"] = "0"
			for _, name := range []string{"RUSTUP_HOME", "RUSTUP_TOOLCHAIN"} {
				if val, ok := os.LookupEnv(name); ok {
					building[name] = val
				}
			}
			infratest.RunCmd(t, infratest.CmdOptions{Dir: crate, Env: building}, cargo, "generate-lockfile")
			_ = os.Remove(asked)

			scratch := provCatMkTempInTmp(t, "sccache-git-*")
			cache := filepath.Join(scratch, "cache")
			building["KEROACK_CACHE_ROOT"] = cache
			var built infratest.CmdResult
			var registered []any
			func() {
				defer func() {
					_ = infratest.TryCmd(t, infratest.CmdOptions{Dir: crate, Env: building}, wrapper, "--stop-server")
				}()
				withWrapper := maps.Clone(building)
				withWrapper["RUSTC_WRAPPER"] = wrapper
				built = infratest.TryCmd(t, infratest.CmdOptions{Dir: crate, Env: withWrapper}, cargo, "build", "--locked", "--offline")
				recorded := filepath.Join(cache, "sccache.keroack-sccache", sccachePin, "roots.json")
				if _, err := os.Stat(recorded); err == nil {
					registered = infratest.ReadJSON[[]any](t, recorded)
				}
			}()
			if !tc.admitted {
				if built.ExitCode == 0 {
					t.Fatalf("expected build to fail for unadmitted placement %q", tc.name)
				}
				if !strings.Contains(built.Stderr, "cache path overlaps the checkout or its Git metadata") {
					t.Fatalf("stderr %q missing overlap diagnostic", built.Stderr)
				}
				return
			}
			if built.ExitCode != 0 {
				t.Fatalf("cargo build failed (exit %d): %s", built.ExitCode, built.Stderr)
			}
			if len(registered) != 0 {
				t.Fatalf("registered roots = %#v, want []", registered)
			}
			if _, err := os.Stat(asked); err == nil {
				for _, call := range provCatSplitLines(infratest.ReadText(t, asked)) {
					if strings.Contains(call, home) {
						t.Fatalf("unexpected git call referencing cargo home %s: %s", home, call)
					}
				}
			}
		})
	}
}

func TestHeavyPublicBootstrapHelpExposesPackageExecutionPolicy(t *testing.T) {
	provCatRequireLinux(t)
	res := infratest.RunBash(t, infratest.CmdOptions{Dir: t.TempDir()}, infratest.RepoPath(t, "install.sh"), "--help")
	if !strings.Contains(res.Stdout, "[--package-execution host|ci] (host by default)") {
		t.Fatalf("install.sh --help missing package-execution default:\n%s", res.Stdout)
	}
	foundEnvLine := false
	for _, line := range provCatSplitLines(res.Stdout) {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "env ") && strings.Contains(trimmed, "--package-execution host|ci") {
			foundEnvLine = true
			break
		}
	}
	if !foundEnvLine {
		t.Fatalf("install.sh --help missing env --package-execution line:\n%s", res.Stdout)
	}
}

func TestHeavyNativeNoServiceIsAuthoritativeButCIAndFailureAreUnqualified(t *testing.T) {
	provCatRequireLinuxX64(t)
	env := provCatEnv(t)
	repoRoot := infratest.RepoRoot(t)
	native := provCatDecodeJSON(t, infratest.RunEngine(t, env, repoRoot, "env").Stdout)
	wantNone := map[string]any{"schema": float64(1), "state": "none"}
	if !reflect.DeepEqual(native["managed_sccache"], wantNone) {
		t.Fatalf("native managed_sccache = %#v, want %#v", native["managed_sccache"], wantNone)
	}
	ci := provCatDecodeJSON(t, infratest.RunEngine(t, env, repoRoot, "env", "--package-execution", "ci").Stdout)
	if _, ok := ci["managed_sccache"]; ok {
		t.Fatalf("ci env should omit managed_sccache: %#v", ci["managed_sccache"])
	}

	configPath := filepath.Join(t.TempDir(), "invalid-config.toml")
	infratest.WriteText(t, configPath, "schema=999\n")
	invalidEnv := maps.Clone(env)
	invalidEnv["KEROACK_CONFIG"] = configPath
	invalid := infratest.TryEngine(t, invalidEnv, repoRoot, "env", "--cache")
	if invalid.ExitCode != 0 {
		t.Fatalf("env --cache failed (exit %d): %s", invalid.ExitCode, invalid.Stderr)
	}
	snapshot := provCatDecodeJSON(t, invalid.Stdout)
	if errMsg, _ := snapshot["error"].(string); errMsg == "" {
		t.Fatalf("expected error in snapshot, got %#v", snapshot)
	}
	if _, ok := snapshot["managed_sccache"]; ok {
		t.Fatalf("error snapshot should omit managed_sccache")
	}

	cat := infratest.LoadCatalog(t)
	sccachePin := cat.Package(t, "sccache").EffectivePin("linux-x64")
	root := filepath.Join(env["XDG_DATA_HOME"], "keroack", "packages", "sccache", sccachePin)
	infratest.WriteText(t, filepath.Join(root, "foreign"), "unowned compiler root\n")
	foreign := provCatDecodeJSON(t, infratest.RunEngine(t, env, repoRoot, "env").Stdout)
	if _, ok := foreign["managed_sccache"]; ok {
		t.Fatalf("foreign root env should omit managed_sccache: %#v", foreign["managed_sccache"])
	}

	digest := infratest.FileSHA256(t, infratest.RepoPath(t, "provision", "catalog.json"))
	statePath := filepath.Join(env["XDG_STATE_HOME"], "keroack", "infra", "catalogs", digest, "root-overrides-linux-x64.json")
	infratest.WriteText(t, statePath, "{\"schema\":99,\"roots\":[]}\n")
	failed := provCatDecodeJSON(t, infratest.RunEngine(t, env, repoRoot, "env").Stdout)
	if errMsg, _ := failed["error"].(string); errMsg == "" {
		t.Fatalf("expected error for corrupt root-overrides, got %#v", failed)
	}
	if _, ok := failed["managed_sccache"]; ok {
		t.Fatalf("corrupt state env should omit managed_sccache")
	}
}

func TestHeavyDistributionCapabilityResolvesToItsPackage(t *testing.T) {
	provCatRequireLinux(t)
	cases := []struct {
		capability   string
		distribution string
	}{
		{"rsync", "rsync"},
		{"certutil", "libnss3-tools"},
		{"bwrap", "bubblewrap"},
		{"sqlite3", "sqlite3"},
	}
	raw := infratest.LoadCatalogRaw(t)
	packagesSh := infratest.RepoPath(t, "provision", "packages.sh")
	for _, tc := range cases {
		t.Run(tc.capability, func(t *testing.T) {
			res := infratest.TryBash(t, infratest.CmdOptions{FullEnv: infratest.SliceToEnv(os.Environ())},
				packagesSh, "plan", "--capability", "git", "--capability", tc.capability, "--format", "json")
			if res.ExitCode != 0 {
				t.Fatalf("packages.sh plan failed (exit %d): %s", res.ExitCode, res.Stderr)
			}
			plan := provCatDecodeJSON(t, res.Stdout)
			wantCaps := []string{"git", tc.capability}
			slices.Sort(wantCaps)
			gotCaps := provCatAnyToStrings(t, plan["capabilities"])
			if !slices.Equal(gotCaps, wantCaps) {
				t.Fatalf("capabilities = %v, want %v", gotCaps, wantCaps)
			}
			var plannedPkgs []string
			for _, row := range plan["packages"].([]any) {
				plannedPkgs = append(plannedPkgs, row.(map[string]any)["package"].(string))
			}
			if !slices.Contains(plannedPkgs, tc.capability) {
				t.Fatalf("planned packages %v missing %s", plannedPkgs, tc.capability)
			}
			pkg := provCatRawPackage(t, raw, tc.capability)
			if pkg["strategy"] != "package-manager" {
				t.Fatalf("%s strategy = %v, want package-manager", tc.capability, pkg["strategy"])
			}
			bindings := pkg["platform_bindings"].(map[string]any)["linux-x64"].(map[string]any)
			if !reflect.DeepEqual(bindings["install_ids"], []any{tc.distribution}) {
				t.Fatalf("%s install_ids = %#v, want [%s]", tc.capability, bindings["install_ids"], tc.distribution)
			}
		})
	}
}
