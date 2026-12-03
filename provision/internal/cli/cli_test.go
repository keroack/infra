package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

type readyInstallRuntime struct{ *engine.RecordingRuntime }

func (*readyInstallRuntime) BeginInstall(engine.Request) (func() error, error) {
	return func() error { return nil }, nil
}

// CLI tests opt into synthetic image facts explicitly, even when run inside a job image.
func init() {
	_ = os.Unsetenv("KEROACK_JOB_IMAGE_CATALOG")
}

type imageInstallRuntime struct {
	*engine.RecordingRuntime
	admissions, sessions, roots int
	publicationErr, releaseErr  error
	handoff                     engine.InstallResult
}

func (r *imageInstallRuntime) AdmitPackages([]catalog.Package, string) error {
	r.admissions++
	return nil
}

func (r *imageInstallRuntime) BeginInstall(engine.Request) (func() error, error) {
	r.sessions++
	return func() error { return r.releaseErr }, nil
}

func (r *imageInstallRuntime) ResolveRoots(pkgs []catalog.Package, platform string, roots map[string]string) (map[string]string, error) {
	r.roots++
	return r.RecordingRuntime.ResolveRoots(pkgs, platform, roots)
}

func (r *imageInstallRuntime) Install(pkg catalog.Package, platform string, version *string, roots map[string]string) engine.InstallResult {
	if r.handoff.RebootRequired || r.handoff.SessionRefreshRequired {
		return r.handoff
	}
	return r.RecordingRuntime.Install(pkg, platform, version, roots)
}

func (r *imageInstallRuntime) PublishEnv(pkg catalog.Package, platform string, roots map[string]string) error {
	if r.publicationErr != nil {
		return r.publicationErr
	}
	return r.RecordingRuntime.PublishEnv(pkg, platform, roots)
}

func TestJobImageCatalogRefusesBeforeRuntime(t *testing.T) {
	digest := loadCatalog(t).Digest
	for _, row := range []struct{ name, image, diagnostic string }{
		{"different", strings.Repeat("0", 64), ""},
		{"same-prefix", digest[:16] + strings.Repeat("0", 48), ""},
		{"empty", "", "KEROACK_JOB_IMAGE_CATALOG"},
		{"short", digest[:16], "KEROACK_JOB_IMAGE_CATALOG"},
		{"uppercase", strings.ToUpper(digest), "KEROACK_JOB_IMAGE_CATALOG"},
		{"non-hex", strings.Repeat("g", 64), "KEROACK_JOB_IMAGE_CATALOG"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("KEROACK_JOB_IMAGE_CATALOG", row.image)
			r := &imageInstallRuntime{RecordingRuntime: engine.NewRecordingRuntime()}
			var out, stderr bytes.Buffer
			status := RunWith([]string{"install", "python"}, &out, &stderr, testOptions(t, r))
			diagnostic := row.diagnostic
			if diagnostic == "" {
				diagnostic = fmt.Sprintf("the job image was built for catalog %s and this checkout pins catalog %s: pin an Infra commit that selects an image for it", row.image[:16], digest[:16])
			}
			if status != 1 || !strings.Contains(stderr.String(), diagnostic) {
				t.Errorf("catalog refusal: status=%d want=%q stderr=%s", status, diagnostic, &stderr)
			}
			if r.admissions+r.sessions+r.roots+len(r.Probes)+len(r.Installs)+len(r.Publications) != 0 {
				t.Errorf("runtime reached: admissions=%d sessions=%d roots=%d probes=%v installs=%v publications=%v", r.admissions, r.sessions, r.roots, r.Probes, r.Installs, r.Publications)
			}
		})
	}
}

func TestJobImageCatalogDoesNotRefuseReadOnlyCommands(t *testing.T) {
	t.Setenv("KEROACK_JOB_IMAGE_CATALOG", "")
	for _, args := range [][]string{{"help"}, {"plan", "uv"}, {"env"}, {"verify", "uv"}} {
		r := engine.NewRecordingRuntime()
		r.ProbeStates["uv"] = engine.ProbeReady
		var out, stderr bytes.Buffer
		if status := RunWith(args, &out, &stderr, testOptions(t, r)); status != 0 || strings.Contains(stderr.String(), "::notice::job image:") {
			t.Errorf("%v: status=%d stderr=%s", args, status, &stderr)
		}
	}
}

func TestJobImageToolsNoticeDescribesOnlySuccessfulProvisioning(t *testing.T) {
	cat := loadCatalog(t)
	versions := "git " + cat.Packages["git"].Baselines["linux-x64"] +
		", uv " + *cat.Packages["uv"].EffectivePin("linux-x64") +
		", python " + *cat.Packages["python"].EffectivePin("linux-x64")
	for _, row := range []struct {
		name, notice, diagnostic   string
		ready                      []string
		probe                      engine.ProbeState
		installBlocked             bool
		publicationErr, releaseErr error
		handoff                    engine.InstallResult
	}{
		{name: "all-ready", ready: []string{"git", "uv", "python"}, notice: "3 of 3 tools reused; installed here: none"},
		{name: "mixed", ready: []string{"git", "uv"}, notice: "2 of 3 tools reused; installed here: python " + *cat.Packages["python"].EffectivePin("linux-x64")},
		{name: "all-installed", notice: "0 of 3 tools reused; installed here: " + versions},
		{name: "blocked", probe: engine.ProbeBlocked, diagnostic: "blocked: git"},
		{name: "install-failure", installBlocked: true, diagnostic: "blocked: git"},
		{name: "publication-failure", publicationErr: errors.New("publication failed"), diagnostic: "environment: git publication failed"},
		{name: "release-failure", releaseErr: errors.New("release failed"), diagnostic: "release failed"},
		{name: "reboot", handoff: engine.InstallResult{Installed: true, RebootRequired: true}, diagnostic: "reboot-required"},
		{name: "session-refresh", handoff: engine.InstallResult{Installed: true, SessionRefreshRequired: true}, diagnostic: "session-refresh-required"},
		{name: "ordinary"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.name != "ordinary" {
				t.Setenv("KEROACK_JOB_IMAGE_CATALOG", cat.Digest)
			}
			r := &imageInstallRuntime{RecordingRuntime: engine.NewRecordingRuntime(), publicationErr: row.publicationErr, releaseErr: row.releaseErr, handoff: row.handoff}
			r.ProbeStates["git"] = row.probe
			r.InstallBlocked["git"] = row.installBlocked
			for _, id := range row.ready {
				r.ProbeStates[id] = engine.ProbeReady
			}
			args := []string{"install", "--capability", "git", "--capability", "python", "--capability", "uv"}
			var out, stderr bytes.Buffer
			status := RunWith(args, &out, &stderr, testOptions(t, r))
			const prefix = "::notice::job image: "
			if row.diagnostic != "" {
				if status != 1 || !strings.Contains(stderr.String(), row.diagnostic) {
					t.Errorf("native failure: status=%d want=%q stderr=%s", status, row.diagnostic, &stderr)
				}
			} else if status != 0 {
				t.Errorf("installation failed: status=%d stderr=%s", status, &stderr)
			}
			if row.notice != "" {
				if strings.Count(stderr.String(), prefix) != 1 || !strings.Contains(stderr.String(), prefix+row.notice+"\n") {
					t.Errorf("package notice: want=%q stderr=%s", prefix+row.notice, &stderr)
				}
			} else if strings.Contains(stderr.String(), prefix) {
				t.Errorf("unexpected package notice: %s", &stderr)
			}
		})
	}
}

func TestRequireReadyPublishesOnlyReadyClosure(t *testing.T) {
	rows := []struct {
		pkg   string
		state engine.ProbeState
	}{{"python", engine.ProbeReady}}
	for _, pkg := range []string{"uv", "python"} {
		for _, state := range []engine.ProbeState{engine.ProbeAbsent, engine.ProbeMismatch, engine.ProbeBlocked} {
			rows = append(rows, struct {
				pkg   string
				state engine.ProbeState
			}{pkg, state})
		}
	}
	for _, row := range rows {
		t.Run(row.pkg+"/"+string(row.state), func(t *testing.T) {
			r := &readyInstallRuntime{engine.NewRecordingRuntime()}
			r.ProbeStates["uv"], r.ProbeStates["python"] = engine.ProbeReady, engine.ProbeReady
			r.ProbeStates[row.pkg] = row.state
			var stdout, stderr bytes.Buffer
			code := RunWith([]string{"install", "python", "--require-ready"}, &stdout, &stderr, testOptions(t, r))
			if row.state == engine.ProbeReady {
				if code != 0 || !slices.Equal(r.Publications, []string{"uv", "python"}) {
					t.Fatalf("ready closure did not publish: code=%d publications=%v stderr=%s", code, r.Publications, &stderr)
				}
			} else if code != 1 || len(r.Publications) != 0 || !strings.Contains(stderr.String(), "require-ready") {
				t.Fatalf("nonready closure was not refused before publication: code=%d publications=%v stderr=%s", code, r.Publications, &stderr)
			}
			if len(r.Installs) != 0 {
				t.Fatalf("ready-only request installed %v", r.Installs)
			}
		})
	}
}

func TestRequireReadyGrammar(t *testing.T) {
	for _, args := range [][]string{
		{"verify", "sccache", "--require-ready"},
		{"plan", "sccache", "--require-ready"},
		{"env", "--require-ready"},
		{"install", "sccache", "--require-ready", "--require-ready"},
		{"install", "sccache", "0.19.0", "--require-ready"},
		{"install", "sccache", "--repair-extraction-metadata", "--require-ready"},
		{"install", "flutter", "--root", "flutter=/tmp/frozen", "--elevation", "never", "--fresh-frozen-flutter", "--require-ready"},
	} {
		if _, err := ParseCommand(args, "linux-x64"); err == nil {
			t.Fatalf("incompatible ready-only grammar accepted: %v", args)
		}
	}
	var stdout, stderr bytes.Buffer
	if code := RunWith([]string{"help"}, &stdout, &stderr, testOptions(t, engine.NewRecordingRuntime())); code != 0 || !strings.Contains(stdout.String(), "--require-ready") {
		t.Fatalf("ready-only installation missing from public grammar: code=%d %s", code, &stdout)
	}
}

func TestRequireReadyNeedsInstallationSession(t *testing.T) {
	r := engine.NewRecordingRuntime()
	r.ProbeStates["sccache"] = engine.ProbeReady
	var stdout, stderr bytes.Buffer
	if code := RunWith([]string{"install", "sccache", "--require-ready"}, &stdout, &stderr, testOptions(t, r)); code != 1 || !strings.Contains(stderr.String(), "installation session runtime") || len(r.Publications) != 0 {
		t.Fatalf("unguarded ready publication: code=%d publications=%v stderr=%s", code, r.Publications, &stderr)
	}
}

func TestPlanAndElevationGrammar(t *testing.T) {
	for _, args := range [][]string{
		{"plan", "jq", "--format", "json"},
		{"plan", "--capability", "python", "--format=human"},
		{"install", "jq", "--elevation", "never"},
		{"install", "jq", "--elevation=ask"},
		{"install", "jq", "--elevation=allow"},
	} {
		if _, err := ParseCommand(args, "linux-x64"); err != nil {
			t.Fatalf("valid grammar %v: %v", args, err)
		}
	}
	for _, args := range [][]string{
		{"plan", "jq", "--elevation=allow"},
		{"verify", "jq", "--elevation=allow"},
		{"install", "jq", "--elevation=always"},
		{"install", "jq", "--elevation=allow", "--elevation=never"},
		{"plan", "jq", "--format=nul"},
		{"install", "jq", "--format=json"},
	} {
		if _, err := ParseCommand(args, "linux-x64"); err == nil {
			t.Fatalf("invalid grammar accepted: %v", args)
		}
	}
}

func TestPlanJSONDoesNotInstallOrPublish(t *testing.T) {
	runtime := engine.NewRecordingRuntime()
	var stdout, stderr bytes.Buffer
	code := RunWith([]string{"plan", "jq", "--format=json"}, &stdout, &stderr, Options{Runtime: runtime, GOOS: "linux", GOARCH: "amd64"})
	var plan engine.Plan
	if err := json.Unmarshal(stdout.Bytes(), &plan); err != nil || code != 0 || len(plan.Packages) != 1 || !plan.Packages[0].Mutation {
		t.Fatalf("plan output=%q status=%d stderr=%q error=%v", stdout.String(), code, stderr.String(), err)
	}
	if len(runtime.Installs) != 0 || len(runtime.Publications) != 0 {
		t.Fatal("plan executed mutations")
	}
}

func TestHelpPrintsPublicGrammar(t *testing.T) {
	t.Parallel()
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	code := RunWith([]string{"--help"}, stdout, stderr, testOptions(t, engine.NewRecordingRuntime()))
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr: %s", stderr.String())
	}
	if !strings.HasPrefix(stdout.String(), "Package provisioning tasks\n") || !strings.Contains(stdout.String(), "install|verify") || !strings.Contains(stdout.String(), "--capability NAME") || !strings.Contains(stdout.String(), "--repair-extraction-metadata") || !strings.Contains(stdout.String(), "--fresh-frozen-flutter") || !strings.Contains(stdout.String(), "  flutter-native\n") {
		t.Fatalf("usage missing grammar: %s", stdout.String())
	}
}

func TestHelpDescribesPackageExecutionForEachCommand(t *testing.T) {
	t.Parallel()
	for _, command := range []struct{ name, start, end string }{
		{"install", "Usage: keroack-provision install|verify|plan ", "       install accepts "},
		{"env", "       keroack-provision env ", "       keroack-provision config|cache "},
	} {
		t.Run(command.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := RunWith([]string{"--help"}, &stdout, &stderr, testOptions(t, engine.NewRecordingRuntime()))
			_, after, found := strings.Cut(stdout.String(), command.start)
			grammar, _, bounded := strings.Cut(after, command.end)
			if status != 0 || stderr.Len() != 0 || !found || !bounded || !strings.Contains(grammar, "[--package-execution host|ci]") {
				t.Fatalf("%s help omitted its package execution grammar: status=%d stdout=%q stderr=%q", command.name, status, &stdout, &stderr)
			}
		})
	}
}

type cachedCompilerSupplyOnly struct{}

func (cachedCompilerSupplyOnly) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("the compiler fixture permits cached SDK supply only")
}

func TestProductionPackagePolicyKeepsRawSDKOutOfHostActivation(t *testing.T) {
	home := configHome(t)
	downloads := filepath.Join(home, "downloads")
	t.Setenv("KEROACK_DOWNLOAD_CACHE", downloads)
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_ENV", filepath.Join(home, "install.env"))
	t.Setenv("GITHUB_PATH", filepath.Join(home, "install.path"))
	transport := http.DefaultTransport
	http.DefaultTransport = cachedCompilerSupplyOnly{}
	t.Cleanup(func() { http.DefaultTransport = transport })
	body, err := os.ReadFile(repoCatalogPath(t))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	var artifact map[string]any
	for _, entry := range document["artifacts"].([]any) {
		if entry.(map[string]any)["id"] == "sccache-linux-x64" {
			artifact = entry.(map[string]any)
		}
	}
	payload := []byte("synthetic ready sccache payload\n")
	var archive bytes.Buffer
	compressed := gzip.NewWriter(&archive)
	files := tar.NewWriter(compressed)
	if err := files.WriteHeader(&tar.Header{Name: artifact["archive_root_name"].(string) + "/sccache", Mode: 0o755, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := files.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(archive.Bytes()))
	artifact["sha256"], artifact["size"] = digest, archive.Len()
	artifact["url"] = "https://compiler-fixture.invalid/sccache.tar.gz"
	artifact["critical_files"] = []any{map[string]any{"path": "sccache", "sha256": fmt.Sprintf("%x", sha256.Sum256(payload))}}
	infra := filepath.Join(home, "infra")
	if err := os.MkdirAll(filepath.Join(infra, "provision"), 0o755); err != nil {
		t.Fatal(err)
	}
	body, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	catalogPath := filepath.Join(infra, "provision", "catalog.json")
	if err := os.WriteFile(catalogPath, append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(downloads, "sccache-linux-x64-"+digest), archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	options := testOptions(t, nil)
	options.CatalogPath, options.RepositoryRoot = catalogPath, infra
	if status, _, stderr := run(t, options, "install", "sccache", "--package-execution", "ci", "--elevation", "never"); status != 0 {
		t.Fatalf("cached fixture SDK installation failed: status=%d stderr=%s", status, stderr)
	}
	installed, err := os.ReadFile(filepath.Join(home, "install.env"))
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.TrimPrefix(strings.TrimSpace(string(installed)), "RUSTC_WRAPPER=")
	for _, policy := range []struct {
		name string
		args []string
		raw  bool
	}{{"ci", []string{"--package-execution", "ci"}, true}, {"default", nil, false}, {"host", []string{"--package-execution", "host"}, false}} {
		t.Run(policy.name, func(t *testing.T) {
			status, stdout, stderr := run(t, options, append([]string{"env", "--format", "json"}, policy.args...)...)
			var environment engine.Environment
			if err := json.Unmarshal([]byte(stdout), &environment); err != nil || status != 0 || stderr != "" {
				t.Fatalf("production activation failed: status=%d stdout=%s stderr=%s error=%v", status, stdout, stderr, err)
			}
			if policy.raw {
				if environment.Variables["RUSTC_WRAPPER"] != raw || !slices.Contains(environment.Paths, filepath.Dir(raw)) {
					t.Fatalf("CI lost its ready raw SDK: %+v; raw=%s", environment, raw)
				}
				return
			}
			if environment.Variables["RUSTC_WRAPPER"] != "" || slices.Contains(environment.Paths, filepath.Dir(raw)) {
				t.Fatalf("production HOST activation exposed raw SDK without its private frontend: %+v", environment)
			}
			if !slices.ContainsFunc(environment.WatchFiles, func(path string) bool {
				return strings.HasPrefix(path, home+string(filepath.Separator)) && filepath.Base(path) == ".keroack-managed-commands.json"
			}) {
				t.Fatalf("production HOST activation lost its frontend repair watch: %+v", environment)
			}
		})
	}
}

type extractionMetadataRuntime struct {
	*engine.RecordingRuntime
	repaired []string
}

func (r *extractionMetadataRuntime) RepairExtractionMetadata(pkg catalog.Package, _ string, roots map[string]string) engine.InstallResult {
	r.repaired = append(r.repaired, pkg.ID)
	r.SeenRoots = append(r.SeenRoots, roots)
	return engine.InstallResult{PackageID: pkg.ID, Installed: true}
}

func TestCommandDispatchesExplicitExtractionMetadataRepair(t *testing.T) {
	r := &extractionMetadataRuntime{RecordingRuntime: engine.NewRecordingRuntime()}
	r.ProbeStates["go"] = engine.ProbeReady
	var stdout, stderr bytes.Buffer
	status := RunWith([]string{"install", "go", "--root", "go=/owned/sdk", "--repair-extraction-metadata", "--elevation=never"}, &stdout, &stderr, testOptions(t, r))
	if status != 0 || !slices.Equal(r.repaired, []string{"go"}) || len(r.Installs) != 0 || len(r.SeenRoots) != 1 || r.SeenRoots[0]["go"] != "/owned/sdk" {
		t.Fatalf("repair dispatch: status=%d runtime=%#v stderr=%s", status, r, &stderr)
	}
}

func legacyRepairCatalogue(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(repoCatalogPath(t))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	document["schema"] = 4
	delete(document, "actions")
	delete(document, "apt_snapshot_lag")
	for _, section := range []string{"packages", "artifacts"} {
		for _, entry := range document[section].([]any) {
			delete(entry.(map[string]any), "upstream")
		}
	}
	body, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "provision"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "provision/catalog.json"), append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestExtractionMetadataRepairSelectsLegacyCatalogue(t *testing.T) {
	root := legacyRepairCatalogue(t)
	cat, err := catalog.LoadForExtractionMetadataRepair(filepath.Join(root, "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--infra", root, "install", "go", "--root", "go=/owned/sdk", "--repair-extraction-metadata"}
	r := &extractionMetadataRuntime{RecordingRuntime: engine.NewRecordingRuntime()}
	options := Options{Runtime: r, GOOS: "linux", GOARCH: "amd64", Launcher: "sh"}
	var stdout, stderr bytes.Buffer

	t.Setenv("KEROACK_JOB_IMAGE_CATALOG", loadCatalog(t).Digest)
	status := RunWith(args, &stdout, &stderr, options)
	if status != 1 || !strings.Contains(stderr.String(), "this checkout pins catalog "+cat.Digest[:16]) || len(r.Probes)+len(r.repaired)+len(r.Publications) != 0 {
		t.Errorf("legacy mismatch: status=%d runtime=%#v stderr=%s", status, r, &stderr)
	}

	r = &extractionMetadataRuntime{RecordingRuntime: engine.NewRecordingRuntime()}
	r.ProbeStates["go"] = engine.ProbeReady
	options.Runtime = r
	stderr.Reset()
	t.Setenv("KEROACK_JOB_IMAGE_CATALOG", cat.Digest)
	status = RunWith(args, &stdout, &stderr, options)
	want := "::notice::job image: 1 of 1 tools reused; installed here: none\n"
	if status != 0 || !slices.Equal(r.repaired, []string{"go"}) || len(r.Installs) != 0 || !strings.Contains(stderr.String(), want) {
		t.Fatalf("legacy repair dispatch: status=%d runtime=%#v stderr=%s", status, r, &stderr)
	}
}

func TestLegacyCatalogueRejectedOutsideMetadataRepair(t *testing.T) {
	root := legacyRepairCatalogue(t)
	for _, args := range [][]string{
		{"install", "go"}, {"verify", "go"}, {"plan", "go"}, {"env"}, {"help"},
		{"install", "go", "--root", "go=/owned/sdk", "--repair-extraction-metadata", "--repair-extraction-metadata"},
		{"install", "jq", "--root", "jq=/owned/jq", "--repair-extraction-metadata"},
		{"install", "all", "--repair-extraction-metadata"},
		{"install", "--capability", "go", "--repair-extraction-metadata"},
		{"install", "go", "--repair-extraction-metadata"},
	} {
		r := &extractionMetadataRuntime{RecordingRuntime: engine.NewRecordingRuntime()}
		r.ProbeStates["go"] = engine.ProbeReady
		var stdout, stderr bytes.Buffer
		status := RunWith(append([]string{"--infra", root}, args...), &stdout, &stderr, Options{Runtime: r, GOOS: "linux", GOARCH: "amd64", Launcher: "sh"})
		if status != 1 || len(r.Probes) != 0 || len(r.Installs) != 0 || len(r.repaired) != 0 || len(r.Publications) != 0 {
			t.Fatalf("legacy command reached runtime: args=%v status=%d runtime=%#v stderr=%s", args, status, r, &stderr)
		}
	}
}

func TestEnvironmentGrammarAndBufferedFormats(t *testing.T) {
	t.Parallel()
	for _, arguments := range [][]string{
		{"env", "go"}, {"env", "--root", "go=/opt/go"}, {"env", "--capability", "go"},
		{"env", "--format"}, {"env", "--format", "yaml"}, {"env", "--format=xml"},
	} {
		stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
		if code := RunWith(arguments, stdout, stderr, testOptions(t, engine.NewRecordingRuntime())); code != 1 || stdout.Len() != 0 {
			t.Fatalf("arguments %v: exit=%d stdout=%q stderr=%q", arguments, code, stdout.String(), stderr.String())
		}
	}

	environment := engine.Environment{
		Variables:  map[string]string{"JAVA_HOME": "/managed/jdk", "CARGO_HOME": "/managed/cargo"},
		Paths:      []string{"/managed/a", "/managed/b"},
		WatchFiles: []string{"/state/roots.json", "/managed/a/receipt"},
	}
	jsonRuntime := engine.NewRecordingRuntime()
	jsonRuntime.EnvironmentOut = environment
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if code := RunWith([]string{"env"}, stdout, stderr, testOptions(t, jsonRuntime)); code != 0 || stderr.Len() != 0 {
		t.Fatalf("json exit=%d stderr=%q", code, stderr.String())
	}
	if got, want := stdout.String(), "{\"variables\":{\"CARGO_HOME\":\"/managed/cargo\",\"JAVA_HOME\":\"/managed/jdk\"},\"paths\":[\"/managed/a\",\"/managed/b\"],\"watch_files\":[\"/state/roots.json\",\"/managed/a/receipt\"]}\n"; got != want {
		t.Fatalf("json output %q; want %q", got, want)
	}
	if len(jsonRuntime.EnvironmentIDs) == 0 || !slices.IsSorted(jsonRuntime.EnvironmentIDs) {
		t.Fatalf("environment package order is not the full sorted native catalog: %v", jsonRuntime.EnvironmentIDs)
	}

	nulRuntime := engine.NewRecordingRuntime()
	nulRuntime.EnvironmentOut = environment
	stdout.Reset()
	if code := RunWith([]string{"env", "--format", "nul"}, stdout, &bytes.Buffer{}, testOptions(t, nulRuntime)); code != 0 {
		t.Fatalf("nul exit=%d", code)
	}
	wantNUL := "PATH\x00/managed/a\x00PATH\x00/managed/b\x00" +
		"WATCH_FILE\x00/state/roots.json\x00WATCH_FILE\x00/managed/a/receipt\x00" +
		"CARGO_HOME\x00/managed/cargo\x00JAVA_HOME\x00/managed/jdk\x00DONE\x00\x00"
	if stdout.String() != wantNUL {
		t.Fatalf("nul output %q; want %q", stdout.String(), wantNUL)
	}
}

func TestEnvironmentFailureWritesNoPartialStandardOutput(t *testing.T) {
	t.Parallel()
	runtime := engine.NewRecordingRuntime()
	runtime.EnvironmentErr = errors.New("unsafe state")
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if code := RunWith([]string{"env", "--format=nul"}, stdout, stderr, testOptions(t, runtime)); code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "unsafe state") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestEnvironmentRootStateFailureEmitsWatchOnlySnapshot(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		arguments []string
		want      string
	}{
		{[]string{"env"}, "{\"variables\":{},\"paths\":[],\"watch_files\":[\"/state/root-overrides-linux-x64.json\"],\"error\":\"invalid remembered roots\"}\n"},
		{[]string{"env", "--format=nul"}, "WATCH_FILE\x00/state/root-overrides-linux-x64.json\x00ERROR\x00invalid remembered roots\x00"},
	} {
		runtime := engine.NewRecordingRuntime()
		runtime.ResolveRootsErr = errors.New("invalid remembered roots")
		runtime.FailureOut = engine.Environment{
			Variables:  map[string]string{},
			Paths:      []string{},
			WatchFiles: []string{"/state/root-overrides-linux-x64.json"},
		}
		stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
		if code := RunWith(test.arguments, stdout, stderr, testOptions(t, runtime)); code != 0 {
			t.Fatalf("%v exit=%d stderr=%q", test.arguments, code, stderr.String())
		}
		if stdout.String() != test.want || stderr.String() != "error: invalid remembered roots\n" {
			t.Fatalf("%v stdout=%q stderr=%q", test.arguments, stdout.String(), stderr.String())
		}
		if len(runtime.EnvironmentIDs) != 0 {
			t.Fatalf("%v performed package discovery: %v", test.arguments, runtime.EnvironmentIDs)
		}
	}
}

func TestEnvironmentFailureCannotCertifyCompilerService(t *testing.T) {
	t.Parallel()
	runtime := engine.NewRecordingRuntime()
	runtime.ResolveRootsErr = errors.New("invalid remembered roots")
	runtime.FailureOut = engine.Environment{
		Variables: map[string]string{}, Paths: []string{}, WatchFiles: []string{"/state/roots.json"},
		ManagedSccache: &engine.ManagedSccache{State: engine.SccacheNone},
	}
	var stdout, stderr bytes.Buffer
	if status := RunWith([]string{"env"}, &stdout, &stderr, testOptions(t, runtime)); status != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "failure snapshot is structurally invalid") {
		t.Fatalf("failed activation certified compiler service: status=%d stdout=%q stderr=%q", status, &stdout, &stderr)
	}
}

func TestRequiredHandoffExitStatusMatchesLauncher(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, launcher string
		summary        engine.Summary
		status         int
		diagnostic     string
	}{
		{"powershell-reboot", "powershell", engine.Summary{RebootRequired: true}, 3010, ""},
		{"git-bash-reboot", "git-bash", engine.Summary{RebootRequired: true}, 194, ""},
		{"posix-reboot", "sh", engine.Summary{RebootRequired: true}, 1, "reboot-required: reboot and rerun provisioning\n"},
		{"session-refresh", "sh", engine.Summary{SessionRefreshRequired: true}, 1, "session-refresh-required: complete the reported application or login-session handoff, then rerun provisioning\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			stderr := &bytes.Buffer{}
			if code := ExitStatus(test.summary, test.launcher, stderr); code != test.status || stderr.String() != test.diagnostic {
				t.Fatalf("handoff exit=%d stderr=%q; want %d %q", code, stderr.String(), test.status, test.diagnostic)
			}
		})
	}
}

func TestInfraOptionNamesTheCheckoutAnEngineOutsideItServes(t *testing.T) {
	options := testOptions(t, engine.NewRecordingRuntime())
	options.CatalogPath = ""
	options.RepositoryRoot = ""
	t.Chdir(t.TempDir())
	stderr := &bytes.Buffer{}
	if code := RunWith([]string{"install", "git"}, &bytes.Buffer{}, stderr, options); code != 1 || !strings.Contains(stderr.String(), "repository root is required") {
		t.Fatalf("without --infra: exit %d stderr %s", code, stderr.String())
	}
	stderr.Reset()
	if code := RunWith([]string{"--infra", repoRoot(t), "install", "git"}, &bytes.Buffer{}, stderr, options); code != 0 {
		t.Fatalf("with --infra: exit %d stderr %s", code, stderr.String())
	}
}

func TestInfraOptionTakesOneAbsoluteInfraCheckout(t *testing.T) {
	t.Parallel()
	for _, arguments := range [][]string{
		{"--infra"},
		{"--infra", "provision", "verify", "git"},
		{"--infra", t.TempDir(), "verify", "git"},
		{"--infra", repoRoot(t), "--infra", repoRoot(t), "verify", "git"},
	} {
		stderr := &bytes.Buffer{}
		options := testOptions(t, engine.NewRecordingRuntime())
		options.CatalogPath = ""
		options.RepositoryRoot = ""
		if code := RunWith(arguments, &bytes.Buffer{}, stderr, options); code != 1 {
			t.Fatalf("arguments %v exited %d: %s", arguments, code, stderr.String())
		}
	}
}

func TestDartHasItsOwnOverridableRoot(t *testing.T) {
	t.Parallel()
	stderr := &bytes.Buffer{}
	runtime := engine.NewRecordingRuntime()
	code := RunWith(
		[]string{"install", "--root", "dart=/opt/dart", "dart"},
		&bytes.Buffer{},
		stderr,
		testOptions(t, runtime),
	)
	if code != 0 || !slices.Equal(runtime.Installs, []string{"dart"}) {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	for _, roots := range runtime.SeenRoots {
		if roots["dart"] != "/opt/dart" {
			t.Fatalf("Dart root was not carried to its installation: %v", roots)
		}
	}
}

func TestEmptyAndBareActionsRequireExplicitSelection(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"install"}, {"verify"}} {
		stderr := &bytes.Buffer{}
		code := RunWith(args, &bytes.Buffer{}, stderr, testOptions(t, engine.NewRecordingRuntime()))
		if code != 1 || !strings.Contains(stderr.String(), "required") {
			t.Fatalf("args %v: exit %d stderr %s", args, code, stderr.String())
		}
	}
}

func TestInstallValidatesPublisherBeforeExecution(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "false")
	stderr := &bytes.Buffer{}
	options := testOptions(t, nil)
	code := RunWith([]string{"install", "git"}, &bytes.Buffer{}, stderr, options)
	if code != 1 || !strings.Contains(stderr.String(), "GITHUB_ACTIONS must be exactly true") {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
}

func TestRunnerCommandFilesRequireAnActionsInstall(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"install", "--runner-command-files", "jq"}, "GITHUB_ACTIONS must be exactly true"},
		{[]string{"install", "--runner-command-files", "--runner-command-files", "jq"}, "install accepts one --runner-command-files"},
		{[]string{"verify", "--runner-command-files", "jq"}, "install accepts one --runner-command-files"},
		{[]string{"env", "--runner-command-files"}, "env accepts only --format"},
	} {
		if code, _, stderr := run(t, testOptions(t, nil), test.args...); code != 1 || !strings.Contains(stderr, test.want) {
			t.Errorf("%v: exit %d stderr %s", test.args, code, stderr)
		}
	}
}

func TestRunRejectsUnsupportedNativePlatform(t *testing.T) {
	t.Parallel()
	options := testOptions(t, engine.NewRecordingRuntime())
	options.GOARCH = "s390x"
	stderr := &bytes.Buffer{}
	code := RunWith([]string{"verify", "git"}, &bytes.Buffer{}, stderr, options)
	if code != 1 || !strings.Contains(stderr.String(), "unsupported host platform: linux/s390x") {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
}

func TestInstallAllIsCatalogProfile(t *testing.T) {
	t.Parallel()
	command, err := ParseCommand([]string{"install", "all"}, "linux-x64")
	if err != nil {
		t.Fatal(err)
	}
	if command.SelectionKind != engine.SelectionAll || command.Selection != "all" {
		t.Fatalf("%s %s", command.SelectionKind, command.Selection)
	}
}

func TestParserPreservesCapabilitySelectionForEngineResolution(t *testing.T) {
	t.Parallel()
	command, err := ParseCommand([]string{"install", "dart", "--root", "dart=/opt/dart"}, "linux-x64")
	if err != nil {
		t.Fatal(err)
	}
	if command.Selection != "dart" || command.SelectionKind != engine.SelectionPackage {
		t.Fatalf("%s %s", command.Selection, command.SelectionKind)
	}
}

func TestCatalogCommandRejectsUnselectedRoot(t *testing.T) {
	request, err := ParseCommand([]string{"install", "go", "--root", "jq=/tmp/unselected-root"}, "linux-x64")
	if err == nil {
		_, err = (&engine.Engine{Catalog: loadCatalog(t), Platform: "linux-x64"}).ResolveSelection(request)
	}
	if err == nil || !strings.Contains(err.Error(), "outside the selected packages") {
		t.Fatalf("unselected root was not rejected: %v", err)
	}
}

func TestEngineRejectsUnknownPlatform(t *testing.T) {
	t.Parallel()
	request, err := ParseCommand([]string{"install", "go"}, "linux-s390x")
	if err == nil {
		_, err = (&engine.Engine{Catalog: loadCatalog(t), Platform: "linux-s390x"}).ResolveSelection(request)
	}
	if err == nil || !strings.Contains(err.Error(), "unknown platform") {
		t.Fatalf("got %v", err)
	}
}

func TestExactVersionAndInvalidGrammar(t *testing.T) {
	t.Parallel()
	cat := loadCatalog(t)
	resolve := func(arguments ...string) error {
		request, err := ParseCommand(arguments, "linux-x64")
		if err != nil {
			return err
		}
		_, err = (&engine.Engine{Catalog: cat, Platform: "linux-x64"}).ResolveSelection(request)
		return err
	}
	if err := resolve("install", "go", *cat.Packages["go"].Pin); err != nil {
		t.Fatal(err)
	}
	if err := resolve("install", "go", "1.26.4"); err == nil || !strings.Contains(err.Error(), "only the catalog version") {
		t.Fatalf("got %v", err)
	}
	if err := resolve("install", "flutter", "3.47.4"); err == nil || !strings.Contains(err.Error(), "takes no version") {
		t.Fatalf("got %v", err)
	}
	if err := resolve("verify", "go", "1.27.1"); err == nil || !strings.Contains(err.Error(), "unexpected argument") {
		t.Fatalf("got %v", err)
	}
	if err := resolve("install", "git", "2.56.1"); err == nil || !strings.Contains(err.Error(), "takes no version") {
		t.Fatalf("got %v", err)
	}
}

func TestWindowsObservationalVersion(t *testing.T) {
	t.Parallel()
	command, err := ParseCommand([]string{"install", "docker", "4.85.0,235549"}, "windows-x64")
	if err != nil {
		t.Fatal(err)
	}
	if command.Selection != "docker" || command.RequestedVersion == nil || *command.RequestedVersion != "4.85.0,235549" {
		t.Fatalf("%#v", command)
	}
}

func TestRootDotDotRefused(t *testing.T) {
	t.Parallel()
	_, err := ParseCommand([]string{"install", "go", "--root", "go=/opt/../etc"}, "linux-x64")
	if err == nil || !strings.Contains(err.Error(), "..") {
		t.Fatalf("got %v", err)
	}
}

func TestRootOverrideReachesRuntime(t *testing.T) {
	t.Parallel()
	runtime := engine.NewRecordingRuntime()
	code := RunWith(
		[]string{"install", "go", "--root", "go=/opt/custom-go"},
		&bytes.Buffer{},
		&bytes.Buffer{},
		testOptions(t, runtime),
	)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if len(runtime.Installs) == 0 {
		t.Fatal("install did not run")
	}
	found := false
	for _, roots := range runtime.SeenRoots {
		if roots["go"] == "/opt/custom-go" {
			found = true
		}
	}
	if !found {
		t.Fatalf("root override dropped: %#v", runtime.SeenRoots)
	}
}

func TestMainRefusesRelativeRootBeforeExecute(t *testing.T) {
	t.Parallel()
	runtime := engine.NewRecordingRuntime()
	stderr := &bytes.Buffer{}
	code := RunWith([]string{"install", "go", "--root", "go=relative"}, &bytes.Buffer{}, stderr, testOptions(t, runtime))
	if code != 1 || !strings.Contains(stderr.String(), "the go root must be absolute") {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	if len(runtime.Installs) != 0 {
		t.Fatalf("executor ran: %v", runtime.Installs)
	}
}

func testOptions(t *testing.T, runtime engine.Runtime) Options {
	t.Helper()
	return Options{
		CatalogPath:    repoCatalogPath(t),
		RepositoryRoot: repoRoot(t),
		Launcher:       "sh",
		Runtime:        runtime,
		GOOS:           "linux",
		GOARCH:         "amd64",
	}
}

func loadCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	cat, err := catalog.Load(repoCatalogPath(t))
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

func repoCatalogPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(repoRoot(t), "provision", "catalog.json")
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("caller")
	}
	dir := filepath.Dir(file)
	for i := 0; i < 8; i++ {
		if _, err := os.Lstat(filepath.Join(dir, "provision", "catalog.json")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("repository root not found")
	return ""
}

func TestRepeatedCapabilityGrammar(t *testing.T) {
	for _, action := range []string{"install", "plan", "verify"} {
		for _, args := range [][]string{
			{action, "--capability", "dart", "--capability=flutter-native"},
			{action, "--capability=dart", "--capability", "dart"},
		} {
			request, err := ParseCommand(args, "linux-x64")
			if err != nil || len(request.Capabilities) == 0 {
				t.Fatalf("%v: %#v %v", args, request, err)
			}
		}
	}
	for _, args := range [][]string{
		{"install", "--capability"}, {"install", "--capability="},
		{"install", "--capability", "dart", "all"},
		{"install", "--capability", "dart", "jq"},
		{"install", "--capability", "dart", "3.13.3"},
		{"verify", "--profile", "dev-dart"},
		{"env", "--capability", "dart"},
	} {
		if _, err := ParseCommand(args, "linux-x64"); err == nil {
			t.Fatalf("invalid composition accepted: %v", args)
		}
	}
}

func TestHookAnswersAnEventForTheProjectRoot(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer
	infra := t.TempDir()
	if _, err := runHook([]string{"codex", "--root", "relative"}, strings.NewReader("{}"), &stdout, &stderr, "linux-x64", infra); err == nil {
		t.Fatal("a relative root was accepted")
	}
	root := t.TempDir()
	rules := filepath.Join(root, ".agents", "rules")
	if err := os.MkdirAll(rules, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rules, "python.md"), []byte("---\npaths: \"**/*.py\"\n---\n\nType everything.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cwd, _ := json.Marshal(root)
	event := `{"session_id":"s","hook_event_name":"PreToolUse","cwd":` + string(cwd) + `,"tool_name":"Bash","tool_input":{"command":"cat tools/x.py"}}`
	status, err := runHook([]string{"codex", "--root", root}, strings.NewReader(event), &stdout, &stderr, "linux-x64", infra)
	if err != nil || status != 0 || !strings.Contains(stdout.String(), "Type everything.") {
		t.Fatalf("status %d err %v stdout %q stderr %q", status, err, stdout.String(), stderr.String())
	}
}

// An engine elsewhere answers even when the project's nested path links to that view.
func TestHookAnswersWithAnEngineStartedElsewhere(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	base := t.TempDir()
	other := filepath.Join(base, "other")
	writeFixture(t, filepath.Join(other, "provision", "catalog.json"), nil)
	consumer := filepath.Join(base, "consumer")
	nested := filepath.Join(consumer, "third_party", "keroack", "infra")
	if err := os.MkdirAll(filepath.Dir(nested), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, nested); err != nil {
		t.Fatal(err)
	}
	event := filepath.Join(base, "event")
	writeFixture(t, event, []byte("{}"))
	input, err := os.Open(event)
	if err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	os.Stdin = input
	t.Cleanup(func() { os.Stdin = stdin; _ = input.Close() })
	var stdout, stderr bytes.Buffer
	status := RunWith([]string{"--infra", other, "hook", "codex", "--root", consumer}, &stdout, &stderr, Options{})
	if status != 0 {
		t.Errorf("status %d stderr %q, want 0", status, stderr.String())
	}
}

type frozenFlutterRuntime struct {
	*engine.RecordingRuntime
	request         engine.Request
	began, released bool
}

func (r *frozenFlutterRuntime) BeginInstall(request engine.Request) (func() error, error) {
	r.request, r.began = request, true
	return func() error { r.released = true; return nil }, nil
}
func TestFrozenFlutterFreshInstallSelectsOriginalProjection(t *testing.T) {
	tree := filepath.Join(t.TempDir(), "original Infra projection")
	if err := os.MkdirAll(filepath.Join(tree, "provision"), 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile("../catalog/testdata/frozen_flutter_catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	catalogue := filepath.Join(tree, "provision", "catalog.json")
	if err := os.WriteFile(catalogue, body, 0o600); err != nil {
		t.Fatal(err)
	}
	valid := []string{"install", "flutter", "--root", "flutter=/owned path/flutter", "--fresh-frozen-flutter", "--elevation=never"}
	args := append([]string{"--infra", tree}, valid...)
	r := &frozenFlutterRuntime{RecordingRuntime: engine.NewRecordingRuntime()}
	r.ProbeStates["git"] = engine.ProbeReady
	var stdout, stderr bytes.Buffer
	options := Options{Runtime: r, GOOS: "linux", GOARCH: "amd64", Launcher: "sh"}
	t.Setenv("KEROACK_JOB_IMAGE_CATALOG", loadCatalog(t).Digest)
	status := RunWith(args, &stdout, &stderr, options)
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	if status != 1 || r.began || len(r.Probes) != 0 || !strings.Contains(stderr.String(), "this checkout pins catalog "+digest[:16]) {
		t.Errorf("frozen mismatch: status=%d runtime=%#v stderr=%s", status, r, &stderr)
	}

	r = &frozenFlutterRuntime{RecordingRuntime: engine.NewRecordingRuntime()}
	r.ProbeStates["git"] = engine.ProbeReady
	options.Runtime = r
	stderr.Reset()
	t.Setenv("KEROACK_JOB_IMAGE_CATALOG", digest)
	status = RunWith(args, &stdout, &stderr, options)
	if status != 0 || !r.began || !r.released || !r.request.FreshFrozenFlutter || r.request.Roots["flutter"] != "/owned path/flutter" || !slices.Equal(r.Installs, []string{"flutter"}) || !slices.Equal(r.Publications, []string{"flutter"}) {
		t.Fatalf("frozen dispatch status=%d runtime=%#v stderr=%s", status, r, &stderr)
	}
	cat, err := catalog.LoadForFrozenFlutterFreshInstall(catalogue)
	if err != nil {
		t.Fatal(err)
	}
	want := "::notice::job image: 1 of 2 tools reused; installed here: flutter " + *cat.Packages["flutter"].EffectivePin("linux-x64") + "\n"
	if !strings.Contains(stderr.String(), want) {
		t.Errorf("frozen notice: want=%q stderr=%s", want, &stderr)
	}

	for _, args := range [][]string{{"help"}, {"env"}, {"verify", "flutter"}, {"plan", "flutter"}, {"install", "flutter"}, append(append([]string{}, valid...), "--repair-extraction-metadata")} {
		r := &frozenFlutterRuntime{RecordingRuntime: engine.NewRecordingRuntime()}
		var stdout, stderr bytes.Buffer
		status := RunWith(append([]string{"--infra", tree}, args...), &stdout, &stderr, Options{Runtime: r, GOOS: "linux", GOARCH: "amd64"})
		if status != 1 || r.began || len(r.Probes)+len(r.Installs)+len(r.Publications) != 0 || stdout.Len() != 0 {
			t.Fatalf("ordinary command reached frozen runtime: %v %d %#v %s", args, status, r, &stderr)
		}
	}
	for _, path := range []string{repoCatalogPath(t), filepath.Join(legacyRepairCatalogue(t), "provision", "catalog.json")} {
		r := &frozenFlutterRuntime{RecordingRuntime: engine.NewRecordingRuntime()}
		var stdout, stderr bytes.Buffer
		if status := RunWith(valid, &stdout, &stderr, Options{CatalogPath: path, Runtime: r, GOOS: "linux", GOARCH: "amd64"}); status != 1 || r.began || len(r.Probes) != 0 {
			t.Fatalf("other catalogue reached runtime: %s %d %s", path, status, &stderr)
		}
	}
	after, err := os.ReadFile(catalogue)
	if err != nil || !bytes.Equal(body, after) {
		t.Fatal("original catalogue changed")
	}
}

func TestHeavyWindowsTargetUsesLexicalRootsOnPOSIXProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("foreign target on POSIX")
	}
	recording := engine.NewRecordingRuntime()
	options := testOptions(t, recording)
	options.GOOS, options.GOARCH, options.Launcher = "windows", "amd64", ""
	t.Setenv("KEROACK_PROVISION_LAUNCHER", "")
	var output, diagnostic bytes.Buffer
	status := RunWith([]string{"install", "go", "--root", `go=C:\SDK\go`}, &output, &diagnostic, options)
	if status != 0 {
		t.Fatalf("foreign root rejected: %d %s", status, diagnostic.String())
	}
	found := false
	for _, roots := range recording.SeenRoots {
		if roots["go"] == `C:\SDK\go` {
			found = true
		}
	}
	if !found {
		t.Fatalf("foreign lexical root became a native path: %v", recording.SeenRoots)
	}
}
