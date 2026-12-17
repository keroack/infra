package catalog_test

import (
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

var (
	provCatSemverPattern  = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	provCatSHA256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	provCatB2Quoted       = regexp.MustCompile(`"b2"`)
	provCatCntbQuoted     = regexp.MustCompile(`"cntb"`)
	provCatStripeQuoted   = regexp.MustCompile(`"stripe"`)
	provCatTalosctlQuoted = regexp.MustCompile(`"talosctl"`)
)

func provCatSlice(t testing.TB, value any, label string) []any {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("expected %s to be a slice, got %T", label, value)
	}
	return items
}

func provCatMap(t testing.TB, value any, label string) map[string]any {
	t.Helper()
	m, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("expected %s to be an object, got %T", label, value)
	}
	return m
}

func provCatString(t testing.TB, value any, label string) string {
	t.Helper()
	s, ok := value.(string)
	if !ok {
		t.Fatalf("expected %s to be a string, got %T", label, value)
	}
	return s
}

func provCatFloat(t testing.TB, value any, label string) float64 {
	t.Helper()
	n, ok := value.(float64)
	if !ok {
		t.Fatalf("expected %s to be a number, got %T", label, value)
	}
	return n
}

func provCatRawByID(t testing.TB, raw map[string]any, section, id string) map[string]any {
	t.Helper()
	for _, entry := range provCatSlice(t, raw[section], section) {
		obj := provCatMap(t, entry, section+" item")
		if obj["id"] == id {
			return maps.Clone(obj)
		}
	}
	t.Fatalf("catalog %s entry %q not found", section, id)
	return nil
}

func provCatContainsMap(items []any, want map[string]any) bool {
	for _, item := range items {
		if reflect.DeepEqual(item, want) {
			return true
		}
	}
	return false
}

func provCatStringSlice(t testing.TB, value any, label string) []string {
	t.Helper()
	items := provCatSlice(t, value, label)
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = provCatString(t, item, fmt.Sprintf("%s[%d]", label, i))
	}
	return out
}

func provCatPlatformMap(platforms []string, value string) map[string]any {
	out := make(map[string]any, len(platforms))
	for _, p := range platforms {
		out[p] = value
	}
	return out
}

func provCatAnySlice(items []string) []any {
	out := make([]any, len(items))
	for i, item := range items {
		out[i] = item
	}
	return out
}

func provCatDependentPackages(t testing.TB, raw map[string]any, target string) []string {
	t.Helper()
	var found []string
	for _, entry := range provCatSlice(t, raw["packages"], "packages") {
		pkg := provCatMap(t, entry, "package")
		deps := provCatStringSlice(t, pkg["dependencies"], "dependencies")
		if slices.Contains(deps, target) {
			found = append(found, provCatString(t, pkg["id"], "package.id"))
		}
	}
	return found
}

func TestHelmCatalogPinsTheOfficialLinuxX64Archive(t *testing.T) {
	t.Parallel()
	raw := infratest.LoadCatalogRaw(t)
	helm := provCatRawByID(t, raw, "packages", "helm")
	pin := provCatString(t, helm["pin"], "helm.pin")

	if helm["strategy"] != "direct-archive" {
		t.Fatalf("helm strategy = %v, want direct-archive", helm["strategy"])
	}
	if helm["version_policy"] != "exact" {
		t.Fatalf("helm version_policy = %v, want exact", helm["version_policy"])
	}
	if !provCatSemverPattern.MatchString(pin) {
		t.Fatalf("helm pin %q does not match semver", pin)
	}
	if !reflect.DeepEqual(helm["version_arguments"], map[string]any{"linux-x64": "exact-pin"}) {
		t.Fatalf("helm version_arguments = %#v", helm["version_arguments"])
	}
	if !reflect.DeepEqual(helm["platforms"], []any{"linux-x64"}) {
		t.Fatalf("helm platforms = %#v", helm["platforms"])
	}
	if helm["root_unit"] != "helm" || helm["install_unit"] != "helm" {
		t.Fatalf("helm root_unit=%v install_unit=%v, want helm", helm["root_unit"], helm["install_unit"])
	}
	if !reflect.DeepEqual(helm["artifacts"], []any{"helm-linux-x64"}) {
		t.Fatalf("helm artifacts = %#v", helm["artifacts"])
	}
	wantProbe := map[string]any{
		"kind":       "file-identity",
		"executable": "helm",
		"expected":   []any{map[string]any{"name": "version", "value": pin}},
	}
	if !reflect.DeepEqual(helm["probe"], wantProbe) {
		t.Fatalf("helm probe = %#v, want %#v", helm["probe"], wantProbe)
	}

	archive := provCatRawByID(t, raw, "artifacts", "helm-linux-x64")
	sha := provCatString(t, archive["sha256"], "helm-linux-x64.sha256")
	delete(archive, "sha256")
	if !provCatSHA256Pattern.MatchString(sha) {
		t.Fatalf("helm-linux-x64 sha256 %q invalid", sha)
	}
	size := provCatFloat(t, archive["size"], "helm-linux-x64.size")
	delete(archive, "size")
	if size <= 0 {
		t.Fatalf("helm-linux-x64 size = %v, want > 0", size)
	}
	wantArchive := map[string]any{
		"id":                   "helm-linux-x64",
		"version":              pin,
		"kind":                 "archive",
		"platform":             "linux-x64",
		"architecture":         "x64",
		"url":                  fmt.Sprintf("https://get.helm.sh/helm-v%s-linux-amd64.tar.gz", pin),
		"archive":              "tar-gz",
		"archive_root_name":    "linux-amd64",
		"archive_root_mode":    "implicit",
		"archive_subroot":      nil,
		"installed_executable": "helm",
	}
	if !reflect.DeepEqual(archive, wantArchive) {
		t.Fatalf("helm-linux-x64 = %#v, want %#v", archive, wantArchive)
	}
}

func TestDockerComposeCatalogPinsTheOfficialLinuxExecutables(t *testing.T) {
	t.Parallel()
	raw := infratest.LoadCatalogRaw(t)
	platforms := []string{"linux-arm64", "linux-x64"}
	wantCap := map[string]any{
		"id":               "docker-compose",
		"supplier":         "docker-compose",
		"direct_platforms": provCatAnySlice(platforms),
	}
	if !provCatContainsMap(provCatSlice(t, raw["capabilities"], "capabilities"), wantCap) {
		t.Fatalf("docker-compose capability %#v not found", wantCap)
	}
	wantRootUnit := map[string]any{"id": "docker-compose", "override": true, "exception": "none"}
	if !provCatContainsMap(provCatSlice(t, raw["root_units"], "root_units"), wantRootUnit) {
		t.Fatalf("docker-compose root unit %#v not found", wantRootUnit)
	}
	compose := provCatRawByID(t, raw, "packages", "docker-compose")
	if compose["strategy"] != "direct-executable" || compose["version_policy"] != "exact" || compose["pin"] != "5.8.1" {
		t.Fatalf("docker-compose strategy/policy/pin = (%v, %v, %v)", compose["strategy"], compose["version_policy"], compose["pin"])
	}
	if !reflect.DeepEqual(compose["platforms"], provCatAnySlice(platforms)) {
		t.Fatalf("docker-compose platforms = %#v", compose["platforms"])
	}
	if !reflect.DeepEqual(compose["version_arguments"], provCatPlatformMap(platforms, "exact-pin")) {
		t.Fatalf("docker-compose version_arguments = %#v", compose["version_arguments"])
	}
	if !reflect.DeepEqual(compose["capabilities"], []any{"docker-compose"}) {
		t.Fatalf("docker-compose capabilities = %#v", compose["capabilities"])
	}
	if compose["root_unit"] != "docker-compose" || compose["install_unit"] != "docker-compose" {
		t.Fatalf("docker-compose root_unit=%v install_unit=%v", compose["root_unit"], compose["install_unit"])
	}
	wantProbe := map[string]any{
		"kind":       "command-version",
		"executable": "docker-compose",
		"expected":   []any{map[string]any{"name": "version", "value": "5.8.1"}},
	}
	if !reflect.DeepEqual(compose["probe"], wantProbe) {
		t.Fatalf("docker-compose probe = %#v, want %#v", compose["probe"], wantProbe)
	}
	wantUpstream := []any{
		map[string]any{
			"feed": map[string]any{
				"kind":       "github-releases",
				"repository": "docker/compose",
				"tag":        "v{version}",
			},
		},
	}
	if !reflect.DeepEqual(compose["upstream"], wantUpstream) {
		t.Fatalf("docker-compose upstream = %#v, want %#v", compose["upstream"], wantUpstream)
	}

	gotArtifacts := make([]map[string]any, 0)
	for _, id := range provCatStringSlice(t, compose["artifacts"], "docker-compose.artifacts") {
		gotArtifacts = append(gotArtifacts, provCatRawByID(t, raw, "artifacts", id))
	}
	wantArtifacts := []map[string]any{
		{
			"id":                   "docker-compose-linux-arm64",
			"version":              "5.8.1",
			"kind":                 "executable",
			"platform":             "linux-arm64",
			"architecture":         "arm64",
			"url":                  "https://github.com/docker/compose/releases/download/v5.8.1/docker-compose-linux-aarch64",
			"sha256":               "e169103deb35aa6633a78eca0a2a0658275d573dd689a33c839c71badfa00cce",
			"size":                 float64(31_400_799),
			"archive":              nil,
			"archive_root_name":    nil,
			"archive_root_mode":    nil,
			"archive_subroot":      nil,
			"installed_executable": "docker-compose",
		},
		{
			"id":                   "docker-compose-linux-x64",
			"version":              "5.8.1",
			"kind":                 "executable",
			"platform":             "linux-x64",
			"architecture":         "x64",
			"url":                  "https://github.com/docker/compose/releases/download/v5.8.1/docker-compose-linux-x86_64",
			"sha256":               "cf2713394ca63900da5d00e0be12045634cea93a504e1ab2f2ae24eed7f2d359",
			"size":                 float64(33_692_701),
			"archive":              nil,
			"archive_root_name":    nil,
			"archive_root_mode":    nil,
			"archive_subroot":      nil,
			"installed_executable": "docker-compose",
		},
	}
	if !reflect.DeepEqual(gotArtifacts, wantArtifacts) {
		t.Fatalf("docker-compose artifacts =\n%#v\nwant\n%#v", gotArtifacts, wantArtifacts)
	}
	if deps := provCatDependentPackages(t, raw, "docker-compose"); len(deps) != 0 {
		t.Fatalf("unexpected packages depending on docker-compose: %v", deps)
	}
	registry := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
	if strings.Contains(registry, `"docker-compose"`) {
		t.Fatalf("registry.toml should not request the docker-compose capability")
	}
}

func TestB2CatalogPinsTheOfficialExecutables(t *testing.T) {
	t.Parallel()
	raw := infratest.LoadCatalogRaw(t)
	platforms := []string{"linux-arm64", "linux-x64", "windows-x64"}
	wantCap := map[string]any{
		"id":               "b2",
		"supplier":         "b2",
		"direct_platforms": provCatAnySlice(platforms),
	}
	if !provCatContainsMap(provCatSlice(t, raw["capabilities"], "capabilities"), wantCap) {
		t.Fatalf("b2 capability %#v not found", wantCap)
	}
	wantRootUnit := map[string]any{"id": "b2", "override": true, "exception": "none"}
	if !provCatContainsMap(provCatSlice(t, raw["root_units"], "root_units"), wantRootUnit) {
		t.Fatalf("b2 root unit %#v not found", wantRootUnit)
	}
	b2 := provCatRawByID(t, raw, "packages", "b2")
	if b2["strategy"] != "direct-executable" || b2["version_policy"] != "exact" || b2["pin"] != "5.0.4" {
		t.Fatalf("b2 strategy/policy/pin = (%v, %v, %v)", b2["strategy"], b2["version_policy"], b2["pin"])
	}
	if !reflect.DeepEqual(b2["platforms"], provCatAnySlice(platforms)) {
		t.Fatalf("b2 platforms = %#v", b2["platforms"])
	}
	if !reflect.DeepEqual(b2["version_arguments"], provCatPlatformMap(platforms, "exact-pin")) {
		t.Fatalf("b2 version_arguments = %#v", b2["version_arguments"])
	}
	if !reflect.DeepEqual(b2["capabilities"], []any{"b2"}) {
		t.Fatalf("b2 capabilities = %#v", b2["capabilities"])
	}
	if b2["root_unit"] != "b2" || b2["install_unit"] != "b2" {
		t.Fatalf("b2 root_unit=%v install_unit=%v", b2["root_unit"], b2["install_unit"])
	}
	wantProbe := map[string]any{
		"kind":       "command-version",
		"executable": "b2",
		"expected":   []any{map[string]any{"name": "version", "value": "5.0.4"}},
	}
	if !reflect.DeepEqual(b2["probe"], wantProbe) {
		t.Fatalf("b2 probe = %#v, want %#v", b2["probe"], wantProbe)
	}
	wantUpstream := []any{
		map[string]any{
			"feed": map[string]any{
				"kind":       "github-releases",
				"repository": "Backblaze/B2_Command_Line_Tool",
				"tag":        "v{version}",
			},
		},
	}
	if !reflect.DeepEqual(b2["upstream"], wantUpstream) {
		t.Fatalf("b2 upstream = %#v, want %#v", b2["upstream"], wantUpstream)
	}

	gotArtifacts := make([]map[string]any, 0)
	for _, id := range provCatStringSlice(t, b2["artifacts"], "b2.artifacts") {
		gotArtifacts = append(gotArtifacts, provCatRawByID(t, raw, "artifacts", id))
	}
	wantArtifacts := []map[string]any{
		{
			"id":                   "b2-linux-arm64",
			"version":              "5.0.4",
			"kind":                 "executable",
			"platform":             "linux-arm64",
			"architecture":         "arm64",
			"url":                  "https://github.com/Backblaze/B2_Command_Line_Tool/releases/download/v5.0.4/b2-linux-aarch64",
			"sha256":               "de148d75aa6090be1a2fa3d16397bf95650513036ebddd221e984f94f888ae61",
			"size":                 float64(17_335_792),
			"archive":              nil,
			"archive_root_name":    nil,
			"archive_root_mode":    nil,
			"archive_subroot":      nil,
			"installed_executable": "b2",
		},
		{
			"id":                   "b2-linux-x64",
			"version":              "5.0.4",
			"kind":                 "executable",
			"platform":             "linux-x64",
			"architecture":         "x64",
			"url":                  "https://github.com/Backblaze/B2_Command_Line_Tool/releases/download/v5.0.4/b2-linux",
			"sha256":               "e464d3e94e4a86a23178d67f9fb42dc70ab3c3b9b16a5081a628281b2d631cdf",
			"size":                 float64(18_118_632),
			"archive":              nil,
			"archive_root_name":    nil,
			"archive_root_mode":    nil,
			"archive_subroot":      nil,
			"installed_executable": "b2",
		},
		{
			"id":                   "b2-windows-x64",
			"version":              "5.0.4",
			"kind":                 "executable",
			"platform":             "windows-x64",
			"architecture":         "x64",
			"url":                  "https://github.com/Backblaze/B2_Command_Line_Tool/releases/download/v5.0.4/b2-windows.exe",
			"sha256":               "d14f994e6fd665379d86c72b3496b26c8e095464712591afc88980217a4913fb",
			"size":                 float64(18_473_112),
			"archive":              nil,
			"archive_root_name":    nil,
			"archive_root_mode":    nil,
			"archive_subroot":      nil,
			"installed_executable": "b2.exe",
		},
	}
	if !reflect.DeepEqual(gotArtifacts, wantArtifacts) {
		t.Fatalf("b2 artifacts =\n%#v\nwant\n%#v", gotArtifacts, wantArtifacts)
	}
	if deps := provCatDependentPackages(t, raw, "b2"); len(deps) != 0 {
		t.Fatalf("unexpected packages depending on b2: %v", deps)
	}
	registry := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
	if provCatB2Quoted.MatchString(registry) {
		t.Fatalf("registry.toml should not mention \"b2\"")
	}
}

func TestCntbCatalogPinsTheOfficialArchives(t *testing.T) {
	t.Parallel()
	raw := infratest.LoadCatalogRaw(t)
	platforms := []string{"linux-arm64", "linux-x64", "macos-arm64", "macos-x64", "windows-x64"}
	wantCap := map[string]any{
		"id":               "cntb",
		"supplier":         "cntb",
		"direct_platforms": provCatAnySlice(platforms),
	}
	if !provCatContainsMap(provCatSlice(t, raw["capabilities"], "capabilities"), wantCap) {
		t.Fatalf("cntb capability %#v not found", wantCap)
	}
	wantRootUnit := map[string]any{"id": "cntb", "override": true, "exception": "none"}
	if !provCatContainsMap(provCatSlice(t, raw["root_units"], "root_units"), wantRootUnit) {
		t.Fatalf("cntb root unit %#v not found", wantRootUnit)
	}
	cntb := provCatRawByID(t, raw, "packages", "cntb")
	if cntb["strategy"] != "direct-archive" || cntb["version_policy"] != "exact" || cntb["pin"] != "1.7" {
		t.Fatalf("cntb strategy/policy/pin = (%v, %v, %v)", cntb["strategy"], cntb["version_policy"], cntb["pin"])
	}
	if !reflect.DeepEqual(cntb["platforms"], provCatAnySlice(platforms)) {
		t.Fatalf("cntb platforms = %#v", cntb["platforms"])
	}
	if !reflect.DeepEqual(cntb["version_arguments"], provCatPlatformMap(platforms, "exact-pin")) {
		t.Fatalf("cntb version_arguments = %#v", cntb["version_arguments"])
	}
	if !reflect.DeepEqual(cntb["capabilities"], []any{"cntb"}) {
		t.Fatalf("cntb capabilities = %#v", cntb["capabilities"])
	}
	if cntb["root_unit"] != "cntb" || cntb["install_unit"] != "cntb" {
		t.Fatalf("cntb root_unit=%v install_unit=%v", cntb["root_unit"], cntb["install_unit"])
	}
	wantProbe := map[string]any{
		"kind":       "file-identity",
		"executable": "cntb",
		"expected":   []any{map[string]any{"name": "version", "value": "1.7"}},
	}
	if !reflect.DeepEqual(cntb["probe"], wantProbe) {
		t.Fatalf("cntb probe = %#v, want %#v", cntb["probe"], wantProbe)
	}
	wantUpstream := []any{
		map[string]any{
			"feed": map[string]any{
				"kind":       "github-releases",
				"repository": "contabo/cntb",
				"tag":        "v{version}",
			},
		},
	}
	if !reflect.DeepEqual(cntb["upstream"], wantUpstream) {
		t.Fatalf("cntb upstream = %#v, want %#v", cntb["upstream"], wantUpstream)
	}

	gotArtifacts := make([]map[string]any, 0)
	for _, id := range provCatStringSlice(t, cntb["artifacts"], "cntb.artifacts") {
		gotArtifacts = append(gotArtifacts, provCatRawByID(t, raw, "artifacts", id))
	}
	wantArtifacts := []map[string]any{
		{
			"id":                   "cntb-linux-arm64",
			"version":              "1.7",
			"kind":                 "archive",
			"platform":             "linux-arm64",
			"architecture":         "arm64",
			"url":                  "https://github.com/contabo/cntb/releases/download/v1.7/cntb_v1.7_linux_arm64.tar.gz",
			"sha256":               "2987525454a345ccb984ec3a6c5a0691eadd42021af32a11bf8706bbe23326db",
			"size":                 float64(5_066_844),
			"archive":              "tar-gz",
			"archive_root_name":    "cntb-release",
			"archive_root_mode":    "synthetic",
			"archive_subroot":      nil,
			"installed_executable": "cntb",
		},
		{
			"id":                   "cntb-linux-x64",
			"version":              "1.7",
			"kind":                 "archive",
			"platform":             "linux-x64",
			"architecture":         "x64",
			"url":                  "https://github.com/contabo/cntb/releases/download/v1.7/cntb_v1.7_linux_amd64.tar.gz",
			"sha256":               "9ac98e6c384dcc47074d2e8c46316a49d1440f1baaaa1a7dd27e8147ecf312a8",
			"size":                 float64(5_626_152),
			"archive":              "tar-gz",
			"archive_root_name":    "cntb-release",
			"archive_root_mode":    "synthetic",
			"archive_subroot":      nil,
			"installed_executable": "cntb",
		},
		{
			"id":                   "cntb-macos-arm64",
			"version":              "1.7",
			"kind":                 "archive",
			"platform":             "macos-arm64",
			"architecture":         "arm64",
			"url":                  "https://github.com/contabo/cntb/releases/download/v1.7/cntb_v1.7_darwin_arm64.tar.gz",
			"sha256":               "f6d45636b9a55a5ed62c4bc6c8526721f777acb90a96213c49f59c74010c76b6",
			"size":                 float64(5_264_154),
			"archive":              "tar-gz",
			"archive_root_name":    "cntb-release",
			"archive_root_mode":    "synthetic",
			"archive_subroot":      nil,
			"installed_executable": "cntb",
		},
		{
			"id":                   "cntb-macos-x64",
			"version":              "1.7",
			"kind":                 "archive",
			"platform":             "macos-x64",
			"architecture":         "x64",
			"url":                  "https://github.com/contabo/cntb/releases/download/v1.7/cntb_v1.7_darwin_amd64.tar.gz",
			"sha256":               "6200ebb4bd36239259fcf15c76f48f81d6fdaca34c6d9aa9d6e38af7b5f4f43d",
			"size":                 float64(5_704_168),
			"archive":              "tar-gz",
			"archive_root_name":    "cntb-release",
			"archive_root_mode":    "synthetic",
			"archive_subroot":      nil,
			"installed_executable": "cntb",
		},
		{
			"id":                   "cntb-windows-x64",
			"version":              "1.7",
			"kind":                 "archive",
			"platform":             "windows-x64",
			"architecture":         "x64",
			"url":                  "https://github.com/contabo/cntb/releases/download/v1.7/cntb_v1.7_windows_amd64.zip",
			"sha256":               "de34caeec1a632588c8ef16615923f7875580225fb7c60357196a19fa57ad612",
			"size":                 float64(5_782_527),
			"archive":              "zip",
			"archive_root_name":    "cntb-release",
			"archive_root_mode":    "synthetic",
			"archive_subroot":      nil,
			"installed_executable": "cntb.exe",
		},
	}
	if !reflect.DeepEqual(gotArtifacts, wantArtifacts) {
		t.Fatalf("cntb artifacts =\n%#v\nwant\n%#v", gotArtifacts, wantArtifacts)
	}
	if deps := provCatDependentPackages(t, raw, "cntb"); len(deps) != 0 {
		t.Fatalf("unexpected packages depending on cntb: %v", deps)
	}
	registry := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
	if provCatCntbQuoted.MatchString(registry) {
		t.Fatalf("registry.toml should not mention \"cntb\"")
	}
}

func TestStripeCatalogPinsTheOfficialArchives(t *testing.T) {
	t.Parallel()
	raw := infratest.LoadCatalogRaw(t)
	platforms := []string{"linux-arm64", "linux-x64", "macos-arm64", "macos-x64", "windows-x64"}
	wantCap := map[string]any{
		"id":               "stripe",
		"supplier":         "stripe",
		"direct_platforms": provCatAnySlice(platforms),
	}
	if !provCatContainsMap(provCatSlice(t, raw["capabilities"], "capabilities"), wantCap) {
		t.Fatalf("stripe capability %#v not found", wantCap)
	}
	wantRootUnit := map[string]any{"id": "stripe", "override": true, "exception": "none"}
	if !provCatContainsMap(provCatSlice(t, raw["root_units"], "root_units"), wantRootUnit) {
		t.Fatalf("stripe root unit %#v not found", wantRootUnit)
	}
	stripe := provCatRawByID(t, raw, "packages", "stripe")
	if stripe["strategy"] != "direct-archive" || stripe["version_policy"] != "exact" || stripe["pin"] != "1.56.4" {
		t.Fatalf("stripe strategy/policy/pin = (%v, %v, %v)", stripe["strategy"], stripe["version_policy"], stripe["pin"])
	}
	if !reflect.DeepEqual(stripe["platforms"], provCatAnySlice(platforms)) {
		t.Fatalf("stripe platforms = %#v", stripe["platforms"])
	}
	if !reflect.DeepEqual(stripe["version_arguments"], provCatPlatformMap(platforms, "exact-pin")) {
		t.Fatalf("stripe version_arguments = %#v", stripe["version_arguments"])
	}
	if !reflect.DeepEqual(stripe["capabilities"], []any{"stripe"}) {
		t.Fatalf("stripe capabilities = %#v", stripe["capabilities"])
	}
	if stripe["root_unit"] != "stripe" || stripe["install_unit"] != "stripe" {
		t.Fatalf("stripe root_unit=%v install_unit=%v", stripe["root_unit"], stripe["install_unit"])
	}
	wantProbe := map[string]any{
		"kind":       "file-identity",
		"executable": "stripe",
		"expected":   []any{map[string]any{"name": "version", "value": "1.56.4"}},
	}
	if !reflect.DeepEqual(stripe["probe"], wantProbe) {
		t.Fatalf("stripe probe = %#v, want %#v", stripe["probe"], wantProbe)
	}
	wantUpstream := []any{
		map[string]any{
			"feed": map[string]any{
				"kind":       "github-releases",
				"repository": "stripe/stripe-cli",
				"tag":        "v{version}",
			},
		},
	}
	if !reflect.DeepEqual(stripe["upstream"], wantUpstream) {
		t.Fatalf("stripe upstream = %#v, want %#v", stripe["upstream"], wantUpstream)
	}

	gotArtifacts := make([]map[string]any, 0)
	for _, id := range provCatStringSlice(t, stripe["artifacts"], "stripe.artifacts") {
		gotArtifacts = append(gotArtifacts, provCatRawByID(t, raw, "artifacts", id))
	}
	wantArtifacts := []map[string]any{
		{
			"id":                   "stripe-linux-arm64",
			"version":              "1.56.4",
			"kind":                 "archive",
			"platform":             "linux-arm64",
			"architecture":         "arm64",
			"url":                  "https://github.com/stripe/stripe-cli/releases/download/v1.56.4/stripe_1.56.4_linux_arm64.tar.gz",
			"sha256":               "a7966622ed19969ba999fbac08b9a510b5a52cb36e2a8a7c7bb97b23b7174a33",
			"size":                 float64(10_750_863),
			"archive":              "tar-gz",
			"archive_root_name":    "stripe-release",
			"archive_root_mode":    "synthetic",
			"archive_subroot":      nil,
			"installed_executable": "stripe",
		},
		{
			"id":                   "stripe-linux-x64",
			"version":              "1.56.4",
			"kind":                 "archive",
			"platform":             "linux-x64",
			"architecture":         "x64",
			"url":                  "https://github.com/stripe/stripe-cli/releases/download/v1.56.4/stripe_1.56.4_linux_x86_64.tar.gz",
			"sha256":               "d0e3f0d3dcdd079cf5aa50358bac476da40d990b52b33bde7c714ee876abac2b",
			"size":                 float64(11_890_815),
			"archive":              "tar-gz",
			"archive_root_name":    "stripe-release",
			"archive_root_mode":    "synthetic",
			"archive_subroot":      nil,
			"installed_executable": "stripe",
		},
		{
			"id":                   "stripe-macos-arm64",
			"version":              "1.56.4",
			"kind":                 "archive",
			"platform":             "macos-arm64",
			"architecture":         "arm64",
			"url":                  "https://github.com/stripe/stripe-cli/releases/download/v1.56.4/stripe_1.56.4_mac-os_arm64.tar.gz",
			"sha256":               "01aabb110cf1e3e547cf3f35e0c332a4a2e7df469775c3c52628adcae4bf5f2a",
			"size":                 float64(11_158_211),
			"archive":              "tar-gz",
			"archive_root_name":    "stripe-release",
			"archive_root_mode":    "synthetic",
			"archive_subroot":      nil,
			"installed_executable": "stripe",
		},
		{
			"id":                   "stripe-macos-x64",
			"version":              "1.56.4",
			"kind":                 "archive",
			"platform":             "macos-x64",
			"architecture":         "x64",
			"url":                  "https://github.com/stripe/stripe-cli/releases/download/v1.56.4/stripe_1.56.4_mac-os_x86_64.tar.gz",
			"sha256":               "bef034e71e328084da587d62247e2afc29ca3dd3743e548018954f96077b7dd7",
			"size":                 float64(12_311_303),
			"archive":              "tar-gz",
			"archive_root_name":    "stripe-release",
			"archive_root_mode":    "synthetic",
			"archive_subroot":      nil,
			"installed_executable": "stripe",
		},
		{
			"id":                   "stripe-windows-x64",
			"version":              "1.56.4",
			"kind":                 "archive",
			"platform":             "windows-x64",
			"architecture":         "x64",
			"url":                  "https://github.com/stripe/stripe-cli/releases/download/v1.56.4/stripe_1.56.4_windows_x86_64.zip",
			"sha256":               "e27545a08d4cbf89985f3e44131ec8d4a2fef949d946be8528189b7b512c8bb6",
			"size":                 float64(12_063_988),
			"archive":              "zip",
			"archive_root_name":    "stripe-release",
			"archive_root_mode":    "synthetic",
			"archive_subroot":      nil,
			"installed_executable": "stripe.exe",
		},
	}
	if !reflect.DeepEqual(gotArtifacts, wantArtifacts) {
		t.Fatalf("stripe artifacts =\n%#v\nwant\n%#v", gotArtifacts, wantArtifacts)
	}
	if deps := provCatDependentPackages(t, raw, "stripe"); len(deps) != 0 {
		t.Fatalf("unexpected packages depending on stripe: %v", deps)
	}
	registry := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
	if provCatStripeQuoted.MatchString(registry) {
		t.Fatalf("registry.toml should not mention \"stripe\"")
	}
}

func TestTalosctlCatalogPinsTheOfficialExecutables(t *testing.T) {
	t.Parallel()
	raw := infratest.LoadCatalogRaw(t)
	platforms := []string{"linux-arm64", "linux-x64", "macos-arm64", "macos-x64", "windows-arm64", "windows-x64"}
	wantCap := map[string]any{
		"id":               "talosctl",
		"supplier":         "talosctl",
		"direct_platforms": provCatAnySlice(platforms),
	}
	if !provCatContainsMap(provCatSlice(t, raw["capabilities"], "capabilities"), wantCap) {
		t.Fatalf("talosctl capability %#v not found", wantCap)
	}
	wantRootUnit := map[string]any{"id": "talosctl", "override": true, "exception": "none"}
	if !provCatContainsMap(provCatSlice(t, raw["root_units"], "root_units"), wantRootUnit) {
		t.Fatalf("talosctl root unit %#v not found", wantRootUnit)
	}
	talosctl := provCatRawByID(t, raw, "packages", "talosctl")
	if talosctl["strategy"] != "direct-executable" || talosctl["version_policy"] != "exact" || talosctl["pin"] != "1.14.6" {
		t.Fatalf("talosctl strategy/policy/pin = (%v, %v, %v)", talosctl["strategy"], talosctl["version_policy"], talosctl["pin"])
	}
	if !reflect.DeepEqual(talosctl["platforms"], provCatAnySlice(platforms)) {
		t.Fatalf("talosctl platforms = %#v", talosctl["platforms"])
	}
	if !reflect.DeepEqual(talosctl["version_arguments"], provCatPlatformMap(platforms, "exact-pin")) {
		t.Fatalf("talosctl version_arguments = %#v", talosctl["version_arguments"])
	}
	if !reflect.DeepEqual(talosctl["capabilities"], []any{"talosctl"}) {
		t.Fatalf("talosctl capabilities = %#v", talosctl["capabilities"])
	}
	if talosctl["root_unit"] != "talosctl" || talosctl["install_unit"] != "talosctl" {
		t.Fatalf("talosctl root_unit=%v install_unit=%v", talosctl["root_unit"], talosctl["install_unit"])
	}
	wantProbe := map[string]any{
		"kind":       "command-version",
		"executable": "talosctl",
		"expected":   []any{map[string]any{"name": "version", "value": "1.14.6"}},
	}
	if !reflect.DeepEqual(talosctl["probe"], wantProbe) {
		t.Fatalf("talosctl probe = %#v, want %#v", talosctl["probe"], wantProbe)
	}
	wantUpstream := []any{
		map[string]any{
			"feed": map[string]any{
				"kind":       "github-releases",
				"repository": "siderolabs/talos",
				"tag":        "v{version}",
			},
			"lag": map[string]any{
				"reason": "Cluster requires talosctl to match the exact Talos node version",
				"event":  "Cluster updates its Talos node version",
			},
		},
	}
	if !reflect.DeepEqual(talosctl["upstream"], wantUpstream) {
		t.Fatalf("talosctl upstream = %#v, want %#v", talosctl["upstream"], wantUpstream)
	}

	gotArtifacts := make([]map[string]any, 0)
	for _, id := range provCatStringSlice(t, talosctl["artifacts"], "talosctl.artifacts") {
		gotArtifacts = append(gotArtifacts, provCatRawByID(t, raw, "artifacts", id))
	}
	wantArtifacts := []map[string]any{
		{
			"id":                   "talosctl-linux-arm64",
			"version":              "1.14.6",
			"kind":                 "executable",
			"platform":             "linux-arm64",
			"architecture":         "arm64",
			"url":                  "https://github.com/siderolabs/talos/releases/download/v1.14.6/talosctl-linux-arm64",
			"sha256":               "fd22e0678d783105646d824c23ee45cf7a57f737edae274ca41376d03a4def65",
			"size":                 float64(111_542_434),
			"archive":              nil,
			"archive_root_name":    nil,
			"archive_root_mode":    nil,
			"archive_subroot":      nil,
			"installed_executable": "talosctl",
		},
		{
			"id":                   "talosctl-linux-x64",
			"version":              "1.14.6",
			"kind":                 "executable",
			"platform":             "linux-x64",
			"architecture":         "x64",
			"url":                  "https://github.com/siderolabs/talos/releases/download/v1.14.6/talosctl-linux-amd64",
			"sha256":               "11acde7f7578ffe9cbe6fb8349b34595065f597de0842615982e350b365de987",
			"size":                 float64(119_058_594),
			"archive":              nil,
			"archive_root_name":    nil,
			"archive_root_mode":    nil,
			"archive_subroot":      nil,
			"installed_executable": "talosctl",
		},
		{
			"id":                   "talosctl-macos-arm64",
			"version":              "1.14.6",
			"kind":                 "executable",
			"platform":             "macos-arm64",
			"architecture":         "arm64",
			"url":                  "https://github.com/siderolabs/talos/releases/download/v1.14.6/talosctl-darwin-arm64",
			"sha256":               "dd290798702d60ce8c1f59f4c223d5bdbc9c0638db45a9827d7f6cb4bd4a3f39",
			"size":                 float64(114_276_754),
			"archive":              nil,
			"archive_root_name":    nil,
			"archive_root_mode":    nil,
			"archive_subroot":      nil,
			"installed_executable": "talosctl",
		},
		{
			"id":                   "talosctl-macos-x64",
			"version":              "1.14.6",
			"kind":                 "executable",
			"platform":             "macos-x64",
			"architecture":         "x64",
			"url":                  "https://github.com/siderolabs/talos/releases/download/v1.14.6/talosctl-darwin-amd64",
			"sha256":               "cb460e388de00628d7d42beb6ca037603025195c05115de9ec25442a870aa1ed",
			"size":                 float64(120_977_392),
			"archive":              nil,
			"archive_root_name":    nil,
			"archive_root_mode":    nil,
			"archive_subroot":      nil,
			"installed_executable": "talosctl",
		},
		{
			"id":                   "talosctl-windows-arm64",
			"version":              "1.14.6",
			"kind":                 "executable",
			"platform":             "windows-arm64",
			"architecture":         "arm64",
			"url":                  "https://github.com/siderolabs/talos/releases/download/v1.14.6/talosctl-windows-arm64.exe",
			"sha256":               "a24086ee01502a20a4607492aecf05e3d64204285ff2c44b084655913071ed86",
			"size":                 float64(109_062_144),
			"archive":              nil,
			"archive_root_name":    nil,
			"archive_root_mode":    nil,
			"archive_subroot":      nil,
			"installed_executable": "talosctl.exe",
		},
		{
			"id":                   "talosctl-windows-x64",
			"version":              "1.14.6",
			"kind":                 "executable",
			"platform":             "windows-x64",
			"architecture":         "x64",
			"url":                  "https://github.com/siderolabs/talos/releases/download/v1.14.6/talosctl-windows-amd64.exe",
			"sha256":               "5bd12fdf298fc4bd7bbcdf207d0ca200c620f9c169be31663ebca5f8a81a2d6b",
			"size":                 float64(118_048_256),
			"archive":              nil,
			"archive_root_name":    nil,
			"archive_root_mode":    nil,
			"archive_subroot":      nil,
			"installed_executable": "talosctl.exe",
		},
	}
	if !reflect.DeepEqual(gotArtifacts, wantArtifacts) {
		t.Fatalf("talosctl artifacts =\n%#v\nwant\n%#v", gotArtifacts, wantArtifacts)
	}
	if deps := provCatDependentPackages(t, raw, "talosctl"); len(deps) != 0 {
		t.Fatalf("unexpected packages depending on talosctl: %v", deps)
	}
	registry := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
	if provCatTalosctlQuoted.MatchString(registry) {
		t.Fatalf("registry.toml should not mention \"talosctl\"")
	}
}

func TestSccacheCatalogPinsOfficialArchivesThatWrapRustc(t *testing.T) {
	t.Parallel()
	raw := infratest.LoadCatalogRaw(t)
	sccache := provCatRawByID(t, raw, "packages", "sccache")
	version := provCatString(t, sccache["pin"], "sccache.pin")
	rust := provCatRawByID(t, raw, "packages", "rust")
	if !slices.Contains(provCatStringSlice(t, rust["dependencies"], "rust.dependencies"), "sccache") {
		t.Fatalf("rust dependencies %v missing sccache", rust["dependencies"])
	}
	if sccache["strategy"] != "direct-archive" || sccache["version_policy"] != "exact" {
		t.Fatalf("sccache strategy=%v version_policy=%v", sccache["strategy"], sccache["version_policy"])
	}
	if sccache["root_unit"] != "sccache" || sccache["install_unit"] != "sccache" {
		t.Fatalf("sccache root_unit=%v install_unit=%v", sccache["root_unit"], sccache["install_unit"])
	}
	allPlatforms := make([]string, 0)
	for _, entry := range provCatSlice(t, raw["platforms"], "platforms") {
		allPlatforms = append(allPlatforms, provCatString(t, provCatMap(t, entry, "platform")["id"], "platform.id"))
	}
	slices.Sort(allPlatforms)
	gotPlatforms := provCatStringSlice(t, sccache["platforms"], "sccache.platforms")
	slices.Sort(gotPlatforms)
	if !slices.Equal(gotPlatforms, allPlatforms) {
		t.Fatalf("sccache platforms = %v, want %v", gotPlatforms, allPlatforms)
	}
	probe := provCatMap(t, sccache["probe"], "sccache.probe")
	if probe["kind"] != "file-identity" {
		t.Fatalf("sccache probe.kind = %v, want file-identity", probe["kind"])
	}
	activations := map[string]struct{}{}
	for _, val := range provCatMap(t, sccache["platform_bindings"], "sccache.platform_bindings") {
		binding := provCatMap(t, val, "platform_binding")
		activations[provCatString(t, binding["environment_activation"], "environment_activation")] = struct{}{}
	}
	if !reflect.DeepEqual(activations, map[string]struct{}{"rustc-wrapper": {}}) {
		t.Fatalf("sccache environment activations = %v, want {rustc-wrapper}", activations)
	}
	for _, artifactID := range provCatStringSlice(t, sccache["artifacts"], "sccache.artifacts") {
		archive := provCatRawByID(t, raw, "artifacts", artifactID)
		plat := provCatString(t, archive["platform"], artifactID+".platform")
		executable := "sccache"
		if strings.HasPrefix(plat, "windows-") {
			executable = "sccache.exe"
		}
		ext := ".tar.gz"
		if archive["archive"] == "zip" {
			ext = ".zip"
		}
		if archive["version"] != version {
			t.Fatalf("%s version = %v, want %s", artifactID, archive["version"], version)
		}
		wantURL := fmt.Sprintf("https://github.com/mozilla/sccache/releases/download/v%s/%s%s",
			version, provCatString(t, archive["archive_root_name"], artifactID+".archive_root_name"), ext)
		if archive["url"] != wantURL {
			t.Fatalf("%s url = %v, want %s", artifactID, archive["url"], wantURL)
		}
		if archive["archive_root_mode"] != "implicit" {
			t.Fatalf("%s archive_root_mode = %v, want implicit", artifactID, archive["archive_root_mode"])
		}
		if archive["installed_executable"] != executable {
			t.Fatalf("%s installed_executable = %v, want %s", artifactID, archive["installed_executable"], executable)
		}
		var criticalPaths []string
		for _, item := range provCatSlice(t, archive["critical_files"], artifactID+".critical_files") {
			criticalPaths = append(criticalPaths, provCatString(t, provCatMap(t, item, "critical_file")["path"], "path"))
		}
		if !slices.Equal(criticalPaths, []string{executable}) {
			t.Fatalf("%s critical_files = %v, want [%s]", artifactID, criticalPaths, executable)
		}
	}
}

func TestGolangciLintCatalogPinsOfficialArchives(t *testing.T) {
	t.Parallel()
	raw := infratest.LoadCatalogRaw(t)
	golangci := provCatRawByID(t, raw, "packages", "golangci-lint")
	version := provCatString(t, golangci["pin"], "golangci-lint.pin")
	if golangci["strategy"] != "direct-archive" || golangci["version_policy"] != "exact" {
		t.Fatalf("golangci-lint strategy=%v version_policy=%v", golangci["strategy"], golangci["version_policy"])
	}
	if golangci["root_unit"] != "golangci-lint" || golangci["install_unit"] != "golangci-lint" {
		t.Fatalf("golangci-lint root_unit=%v install_unit=%v", golangci["root_unit"], golangci["install_unit"])
	}
	allPlatforms := make([]string, 0)
	for _, entry := range provCatSlice(t, raw["platforms"], "platforms") {
		allPlatforms = append(allPlatforms, provCatString(t, provCatMap(t, entry, "platform")["id"], "platform.id"))
	}
	slices.Sort(allPlatforms)
	gotPlatforms := provCatStringSlice(t, golangci["platforms"], "golangci-lint.platforms")
	slices.Sort(gotPlatforms)
	if !slices.Equal(gotPlatforms, allPlatforms) {
		t.Fatalf("golangci-lint platforms = %v, want %v", gotPlatforms, allPlatforms)
	}
	probe := provCatMap(t, golangci["probe"], "golangci-lint.probe")
	if probe["kind"] != "command-version" {
		t.Fatalf("golangci-lint probe.kind = %v, want command-version", probe["kind"])
	}
	for _, artifactID := range provCatStringSlice(t, golangci["artifacts"], "golangci-lint.artifacts") {
		archive := provCatRawByID(t, raw, "artifacts", artifactID)
		windows := strings.HasPrefix(provCatString(t, archive["platform"], artifactID+".platform"), "windows-")
		ext := ".tar.gz"
		wantExe := "golangci-lint"
		if windows {
			ext = ".zip"
			wantExe = "golangci-lint.exe"
		}
		if archive["version"] != version {
			t.Fatalf("%s version = %v, want %s", artifactID, archive["version"], version)
		}
		wantURL := fmt.Sprintf("https://github.com/golangci/golangci-lint/releases/download/v%s/%s%s",
			version, provCatString(t, archive["archive_root_name"], artifactID+".archive_root_name"), ext)
		if archive["url"] != wantURL {
			t.Fatalf("%s url = %v, want %s", artifactID, archive["url"], wantURL)
		}
		if archive["archive_root_mode"] != "implicit" {
			t.Fatalf("%s archive_root_mode = %v, want implicit", artifactID, archive["archive_root_mode"])
		}
		if archive["installed_executable"] != wantExe {
			t.Fatalf("%s installed_executable = %v, want %s", artifactID, archive["installed_executable"], wantExe)
		}
	}
}

func TestOpentofuCatalogPinsTheOfficialLinuxX64Archive(t *testing.T) {
	t.Parallel()
	raw := infratest.LoadCatalogRaw(t)
	tofuCap := provCatRawByID(t, raw, "capabilities", "tofu")
	if tofuCap["supplier"] != "opentofu" {
		t.Fatalf("tofu capability supplier = %v, want opentofu", tofuCap["supplier"])
	}
	if !reflect.DeepEqual(tofuCap["direct_platforms"], []any{"linux-x64"}) {
		t.Fatalf("tofu capability direct_platforms = %#v", tofuCap["direct_platforms"])
	}
	opentofu := provCatRawByID(t, raw, "packages", "opentofu")
	pin := provCatString(t, opentofu["pin"], "opentofu.pin")
	if opentofu["strategy"] != "direct-archive" || opentofu["version_policy"] != "exact" {
		t.Fatalf("opentofu strategy=%v version_policy=%v", opentofu["strategy"], opentofu["version_policy"])
	}
	if !provCatSemverPattern.MatchString(pin) {
		t.Fatalf("opentofu pin %q does not match semver", pin)
	}
	if !reflect.DeepEqual(opentofu["version_arguments"], map[string]any{"linux-x64": "exact-pin"}) {
		t.Fatalf("opentofu version_arguments = %#v", opentofu["version_arguments"])
	}
	if !reflect.DeepEqual(opentofu["capabilities"], []any{"tofu"}) {
		t.Fatalf("opentofu capabilities = %#v", opentofu["capabilities"])
	}
	if !reflect.DeepEqual(opentofu["platforms"], []any{"linux-x64"}) {
		t.Fatalf("opentofu platforms = %#v", opentofu["platforms"])
	}
	if opentofu["root_unit"] != "opentofu" || opentofu["install_unit"] != "opentofu" {
		t.Fatalf("opentofu root_unit=%v install_unit=%v", opentofu["root_unit"], opentofu["install_unit"])
	}
	if !reflect.DeepEqual(opentofu["artifacts"], []any{"opentofu-linux-x64"}) {
		t.Fatalf("opentofu artifacts = %#v", opentofu["artifacts"])
	}
	wantProbe := map[string]any{
		"kind":       "file-identity",
		"executable": "tofu",
		"expected":   []any{map[string]any{"name": "version", "value": pin}},
	}
	if !reflect.DeepEqual(opentofu["probe"], wantProbe) {
		t.Fatalf("opentofu probe = %#v, want %#v", opentofu["probe"], wantProbe)
	}
	wantUpstream := []any{
		map[string]any{
			"feed": map[string]any{
				"kind":       "github-releases",
				"repository": "opentofu/opentofu",
				"tag":        "v{version}",
			},
		},
	}
	if !reflect.DeepEqual(opentofu["upstream"], wantUpstream) {
		t.Fatalf("opentofu upstream = %#v, want %#v", opentofu["upstream"], wantUpstream)
	}
	archive := provCatRawByID(t, raw, "artifacts", "opentofu-linux-x64")
	sha := provCatString(t, archive["sha256"], "opentofu-linux-x64.sha256")
	delete(archive, "sha256")
	if !provCatSHA256Pattern.MatchString(sha) {
		t.Fatalf("opentofu-linux-x64 sha256 %q invalid", sha)
	}
	size := provCatFloat(t, archive["size"], "opentofu-linux-x64.size")
	delete(archive, "size")
	if size <= 0 {
		t.Fatalf("opentofu-linux-x64 size = %v, want > 0", size)
	}
	wantArchive := map[string]any{
		"id":                   "opentofu-linux-x64",
		"version":              pin,
		"kind":                 "archive",
		"platform":             "linux-x64",
		"architecture":         "x64",
		"url":                  fmt.Sprintf("https://github.com/opentofu/opentofu/releases/download/v%s/tofu_%s_linux_amd64.tar.gz", pin, pin),
		"archive":              "tar-gz",
		"archive_root_name":    "opentofu-release",
		"archive_root_mode":    "synthetic",
		"archive_subroot":      nil,
		"installed_executable": "tofu",
	}
	if !reflect.DeepEqual(archive, wantArchive) {
		t.Fatalf("opentofu-linux-x64 = %#v, want %#v", archive, wantArchive)
	}
}
