package infratest

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ulikunitz/xz"
)

func TestRepoRootAndPaths(t *testing.T) {
	t.Parallel()
	root := RepoRoot(t)
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("RepoRoot missing go.mod: %v", err)
	}
	if _, err := os.Stat(RepoPath(t, "provision", "catalog.json")); err != nil {
		t.Fatalf("RepoPath missing catalog.json: %v", err)
	}
	spaced := TempDirWithSpaces(t)
	if !strings.Contains(spaced, " ") {
		t.Fatalf("TempDirWithSpaces(%q) has no space", spaced)
	}
	if got := PosixPath(spaced); strings.Contains(got, `\`) {
		t.Fatalf("PosixPath(%q) = %q contains backslash", spaced, got)
	}
}

func TestOutsideTheRunAndStripRawCompilers(t *testing.T) {
	t.Parallel()
	in := map[string]string{
		"PATH":                    "/usr/bin",
		"ACT":                     "true",
		"GITHUB_ACTIONS":          "true",
		"KEROACK_LANE":            "go",
		"KEROACK_BILLABLE_TESTS":  "1",
		"KEROACK_DOWNLOAD_CACHE":  "/cache",
		"RUSTC_WRAPPER":           "/usr/bin/sccache",
		"RUSTC_WORKSPACE_WRAPPER": "/usr/bin/sccache",
		"SCCACHE_DIR":             "/tmp/sccache",
		"KEEP_ME":                 "yes",
	}
	outside := OutsideTheRun(in)
	for _, dropped := range []string{"ACT", "GITHUB_ACTIONS", "KEROACK_LANE", "KEROACK_BILLABLE_TESTS"} {
		if _, ok := outside[dropped]; ok {
			t.Errorf("OutsideTheRun kept %s", dropped)
		}
	}
	if outside["KEROACK_DOWNLOAD_CACHE"] != "/cache" || outside["KEEP_ME"] != "yes" {
		t.Errorf("OutsideTheRun dropped unrelated keys: %v", outside)
	}
	raw := StripRawCompilers(outside)
	for _, dropped := range []string{"RUSTC_WRAPPER", "RUSTC_WORKSPACE_WRAPPER", "SCCACHE_DIR"} {
		if _, ok := raw[dropped]; ok {
			t.Errorf("StripRawCompilers kept %s", dropped)
		}
	}
	if raw["KEEP_ME"] != "yes" {
		t.Errorf("StripRawCompilers dropped KEEP_ME")
	}
}

func TestNewTestEnvIsolationAndSpaces(t *testing.T) {
	t.Setenv("ACT", "true")
	t.Setenv("KEROACK_LANE", "poison")
	t.Setenv("SCCACHE_SERVER_PORT", "4226")
	t.Setenv("RUSTC_WRAPPER", "sccache")
	t.Setenv("GOROOT", "/fake/goroot")

	testEnv := NewTestEnv(t,
		WithSpaces(),
		WithVar("CUSTOM_FLAG", "on"),
		WithoutVars("NONEXISTENT_UNSET"),
	)
	if !strings.Contains(testEnv.Root, " ") {
		t.Fatalf("expected spaces in TestEnv.Root, got %q", testEnv.Root)
	}
	for _, pair := range [][2]string{
		{"HOME", testEnv.Home},
		{"XDG_CONFIG_HOME", testEnv.XDGConfigHome},
		{"XDG_DATA_HOME", testEnv.XDGDataHome},
		{"XDG_STATE_HOME", testEnv.XDGStateHome},
		{"XDG_CACHE_HOME", testEnv.XDGCacheHome},
		{"KEROACK_DOWNLOAD_CACHE", testEnv.DownloadCache},
		{"GITHUB_ENV", testEnv.GitHubEnv},
		{"GITHUB_PATH", testEnv.GitHubPath},
		{"GITHUB_OUTPUT", testEnv.GitHubOutput},
		{"GIT_CONFIG_NOSYSTEM", "1"},
		{"GIT_CONFIG_GLOBAL", os.DevNull},
		{"CUSTOM_FLAG", "on"},
	} {
		if got := testEnv.Env[pair[0]]; got != pair[1] {
			t.Errorf("Env[%s] = %q, want %q", pair[0], got, pair[1])
		}
	}
	for _, dropped := range []string{"ACT", "KEROACK_LANE", "SCCACHE_SERVER_PORT", "RUSTC_WRAPPER", "GOROOT"} {
		if _, ok := testEnv.Env[dropped]; ok {
			t.Errorf("TestEnv leaked %s=%q", dropped, testEnv.Env[dropped])
		}
	}
	stubPath := testEnv.WriteStub(t, "fake-tool", "#!/bin/sh\necho ok\n")
	info, err := os.Stat(stubPath)
	if err != nil {
		t.Fatalf("stat stub: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("stub %s not executable: %v", stubPath, info.Mode())
	}
	if !strings.HasPrefix(testEnv.Env["PATH"], testEnv.BinDir+string(os.PathListSeparator)) {
		t.Fatalf("BinDir %q not prepended to PATH %q", testEnv.BinDir, testEnv.Env["PATH"])
	}
}

func TestConfigLoadersYAMLJSONTOMLAndGitHubFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	jsonPath := filepath.Join(dir, "doc.json")
	WriteJSON(t, jsonPath, map[string]any{"name": "infra", "schema": 1})
	gotJSON := ReadJSONMap(t, jsonPath)
	if gotJSON["name"] != "infra" || gotJSON["schema"] != float64(1) {
		t.Fatalf("unexpected JSON: %#v", gotJSON)
	}

	yamlPath := filepath.Join(dir, "doc.yaml")
	WriteText(t, yamlPath, "name: test\nitems:\n  - one\n  - two\n")
	type yamlDoc struct {
		Name  string   `yaml:"name"`
		Items []string `yaml:"items"`
	}
	gotYAML := ReadYAML[yamlDoc](t, yamlPath)
	if gotYAML.Name != "test" || len(gotYAML.Items) != 2 || gotYAML.Items[1] != "two" {
		t.Fatalf("unexpected YAML: %+v", gotYAML)
	}

	tomlPath := filepath.Join(dir, "doc.toml")
	WriteText(t, tomlPath, "[project]\nschema = 1\nname = \"demo\"\n")
	gotTOML := ReadTOMLMap(t, tomlPath)
	proj := gotTOML["project"].(map[string]any)
	if proj["name"] != "demo" {
		t.Fatalf("unexpected TOML: %#v", gotTOML)
	}

	ghPath := filepath.Join(dir, "github_output")
	WriteText(t, ghPath, "SIMPLE=hello=world\nMULTI<<EOF_MARK\nline 1\nline 2\nEOF_MARK\n")
	parsed := ParseGitHubFile(t, ghPath)
	if parsed["SIMPLE"] != "hello=world" || parsed["MULTI"] != "line 1\nline 2" {
		t.Fatalf("unexpected GitHub file parse: %#v", parsed)
	}
}

func TestSyntheticArchivesTarGzTarXzZip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	entries := []ArchiveEntry{
		{Name: "tool/", Dir: true, Mode: 0o755},
		{Name: "tool/bin/run", Content: "#!/bin/sh\necho hi\n", Mode: 0o755},
		{Name: "tool/current", Symlink: "bin/run"},
		{Name: "../escape.txt", Content: "traversal-witness", Mode: 0o644},
	}

	t.Run("tar.gz", func(t *testing.T) {
		t.Parallel()
		path := WriteTarGz(t, filepath.Join(dir, "sample.tar.gz"), entries...)
		if sum := FileSHA256(t, path); len(sum) != 64 {
			t.Fatalf("bad sha256 %q", sum)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		defer gr.Close()
		verifyTarEntries(t, tar.NewReader(gr))
	})

	t.Run("tar.xz", func(t *testing.T) {
		t.Parallel()
		path := WriteTarXz(t, filepath.Join(dir, "sample.tar.xz"), entries...)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		xr, err := xz.NewReader(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		verifyTarEntries(t, tar.NewReader(xr))
	})

	t.Run("zip", func(t *testing.T) {
		t.Parallel()
		path := WriteZip(t, filepath.Join(dir, "sample.zip"), entries...)
		zr, err := zip.OpenReader(path)
		if err != nil {
			t.Fatal(err)
		}
		defer zr.Close()
		found := map[string]*zip.File{}
		for _, f := range zr.File {
			found[f.Name] = f
		}
		if f := found["tool/bin/run"]; f == nil || f.Mode().Perm() != 0o755 {
			t.Fatalf("zip executable missing or wrong mode: %v", f)
		}
		if f := found["tool/current"]; f == nil || f.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("zip symlink missing or wrong mode: %v", f)
		} else {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(rc)
			_ = rc.Close()
			if string(body) != "bin/run" {
				t.Fatalf("zip symlink target = %q, want %q", string(body), "bin/run")
			}
		}
		if f := found["../escape.txt"]; f == nil {
			t.Fatalf("zip traversal entry ../escape.txt missing")
		}
	})
}

func verifyTarEntries(t *testing.T, tr *tar.Reader) {
	t.Helper()
	seen := map[string]tar.Header{}
	bodies := map[string]string{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		seen[hdr.Name] = *hdr
		if hdr.Typeflag == tar.TypeReg {
			b, err := io.ReadAll(tr)
			if err != nil {
				t.Fatalf("tar read %s: %v", hdr.Name, err)
			}
			bodies[hdr.Name] = string(b)
		}
	}
	if h, ok := seen["tool/bin/run"]; !ok || h.Mode != 0o755 || bodies["tool/bin/run"] != "#!/bin/sh\necho hi\n" {
		t.Fatalf("unexpected executable tar entry: %+v %q", h, bodies["tool/bin/run"])
	}
	if h, ok := seen["tool/current"]; !ok || h.Typeflag != tar.TypeSymlink || h.Linkname != "bin/run" {
		t.Fatalf("unexpected symlink tar entry: %+v", h)
	}
	if h, ok := seen["../escape.txt"]; !ok || bodies["../escape.txt"] != "traversal-witness" {
		t.Fatalf("traversal entry ../escape.txt missing or altered: %+v", h)
	}
}

func TestCatalogHelpers(t *testing.T) {
	t.Parallel()
	cat := LoadCatalog(t)
	if cat.Schema < 5 {
		t.Fatalf("expected catalog schema >= 5, got %d", cat.Schema)
	}
	goPkg := cat.Package(t, "go")
	if goPkg.EffectivePin("linux-x64") == "" {
		t.Fatalf("expected non-empty pin for go package")
	}
	expected := goPkg.ProbeExpected()
	if len(expected) == 0 {
		t.Fatalf("expected non-empty ProbeExpected for go package")
	}
	frontend := cat.Artifact(t, "dockerfile-frontend-image-linux-x64")
	if !strings.HasPrefix(frontend.URL, "oci://") {
		t.Fatalf("unexpected frontend URL %q", frontend.URL)
	}
	checkout := cat.Action(t, "actions/checkout")
	if len(checkout.SHA) != 40 {
		t.Fatalf("unexpected actions/checkout SHA %q", checkout.SHA)
	}
	ids := cat.Identities()
	for _, kind := range []string{"package", "capability", "root_unit", "artifact", "agreement"} {
		if _, ok := ids[kind]; !ok {
			t.Errorf("Identities missing key %q", kind)
		}
	}
}

func TestServiceImageInputsParsingAndDescriptor(t *testing.T) {
	t.Parallel()
	dockerfile := ReadText(t, RepoPath(t, "scaffold", "templates", "toolchain", "python-images", "Dockerfile"))
	images := ParseServiceImageInputs(t, dockerfile)
	if len(images) != len(ServicePublishers) {
		t.Fatalf("got %d service images, want %d", len(images), len(ServicePublishers))
	}

	dir := t.TempDir()
	blobPath := filepath.Join(dir, "blob.bin")
	payload := []byte("oci-blob-payload")
	WriteFile(t, blobPath, payload, 0o644)
	desc := OCIDescriptor{
		Digest: "sha256:" + BytesSHA256(payload),
		Size:   int64(len(payload)),
	}
	desc.VerifyFile(t, blobPath)
	if desc.Hex() != BytesSHA256(payload) {
		t.Fatalf("desc.Hex() mismatch")
	}
	if err := (OCIDescriptor{Digest: "not-a-digest", Size: 1}).Validate(); err == nil {
		t.Fatalf("expected invalid digest error")
	}
	if err := (OCIDescriptor{Digest: desc.Digest, Size: 0}).Validate(); err == nil {
		t.Fatalf("expected non-positive size error")
	}
}

func TestTreeDigestFramingSymlinksAndErrors(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	split := filepath.Join(root, "split")
	joined := filepath.Join(root, "joined")
	WriteFile(t, filepath.Join(split, "a"), []byte("left"), 0o644)
	WriteFile(t, filepath.Join(split, "b"), []byte("right"), 0o644)
	WriteFile(t, filepath.Join(joined, "a"), []byte("leftb\x00644\x00file\x00right"), 0o644)

	if TreeDigest(t, split) == TreeDigest(t, joined) {
		t.Fatalf("tree digest framing collision between split and joined trees")
	}
	missingA := TreeDigest(t, filepath.Join(root, "missing-a"))
	missingB := TreeDigest(t, filepath.Join(root, "missing-b"))
	const wantMissing = "84603d6a99c034e8430d9726c824ddad5394aa871a2ff33627d122f80835bb99"
	if missingA != wantMissing || missingB != wantMissing {
		t.Fatalf("missing paths digest = %q / %q, want %q", missingA, missingB, wantMissing)
	}

	// Error propagation from custom ReadDir.
	if err := os.MkdirAll(filepath.Join(split, "blocked"), 0o755); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected readdir denial")
	_, err := ComputeTreeDigestWith(split, func(p string) ([]os.DirEntry, error) {
		if filepath.Base(p) == "blocked" {
			return nil, injected
		}
		return os.ReadDir(p)
	})
	if !errors.Is(err, injected) {
		t.Fatalf("expected injected error, got %v", err)
	}

	if runtime.GOOS != "windows" {
		// Symlinks are recorded by target without following outside content, even when dangling.
		tree := filepath.Join(root, "symlink-tree")
		outsideA := filepath.Join(root, "outside-a")
		outsideB := filepath.Join(root, "outside-b")
		WriteText(t, filepath.Join(outsideA, "v"), "same")
		WriteText(t, filepath.Join(outsideB, "v"), "same")
		if err := os.MkdirAll(tree, 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(tree, "ext")
		if err := os.Symlink("../outside-a", link); err != nil {
			t.Fatal(err)
		}
		before := TreeDigest(t, tree)
		WriteText(t, filepath.Join(outsideA, "v"), "mutated outside")
		if after := TreeDigest(t, tree); after != before {
			t.Fatalf("mutating symlink target outside tree changed digest")
		}
		_ = os.RemoveAll(outsideA)
		if dangling := TreeDigest(t, tree); dangling != before {
			t.Fatalf("removing symlink target changed digest")
		}
		_ = os.Remove(link)
		if err := os.Symlink("../outside-b", link); err != nil {
			t.Fatal(err)
		}
		if repointed := TreeDigest(t, tree); repointed == before {
			t.Fatalf("repointing symlink did not change digest")
		}

		// Concurrent directory-to-symlink race detection.
		raced := filepath.Join(tree, "raced")
		if err := os.MkdirAll(raced, 0o755); err != nil {
			t.Fatal(err)
		}
		_, raceErr := ComputeTreeDigestWith(tree, func(p string) ([]os.DirEntry, error) {
			if filepath.Base(p) == "raced" {
				if err := os.Remove(raced); err != nil {
					return nil, err
				}
				if err := os.Symlink(outsideB, raced); err != nil {
					return nil, err
				}
				return nil, nil
			}
			return os.ReadDir(p)
		})
		if raceErr == nil || !strings.Contains(raceErr.Error(), "filesystem entry changed while hashing") {
			t.Fatalf("expected race error, got %v", raceErr)
		}
	}
}

func TestStartedFilesAndToolchainFiles(t *testing.T) {
	t.Parallel()
	for _, starter := range GeneratedStarters {
		files := StartedFiles(t, starter, "linux web", "demo_pkg")
		if len(files) == 0 {
			t.Errorf("StartedFiles(%q) returned empty map", starter)
		}
	}
	flutter := StartedFiles(t, "flutter-app", "linux macos", "my_app")
	if _, ok := flutter["linux/.gitkeep"]; !ok {
		t.Errorf("flutter-app missing linux/.gitkeep: %v", flutter)
	}
	if !strings.Contains(flutter["pubspec.yaml"], "name: my_app") {
		t.Errorf("flutter-app pubspec missing package name: %q", flutter["pubspec.yaml"])
	}
	for _, tc := range []string{"python", "dart", "flutter", "go", "rust", "cmake"} {
		if len(ToolchainFiles(t, tc)) == 0 {
			t.Errorf("ToolchainFiles(%q) empty", tc)
		}
	}
}

func TestShellQuote(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want string
	}{
		{"", "''"},
		{"simple/path-1.txt", "simple/path-1.txt"},
		{"dir with spaces", "'dir with spaces'"},
		{"it's quoted", `'it'"'"'s quoted'`},
	}
	for _, tc := range cases {
		if got := ShellQuote(tc.in); got != tc.want {
			t.Errorf("ShellQuote(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRequireExecutableLookPath(t *testing.T) {
	t.Setenv("ACT", "")
	t.Setenv("GITHUB_ACTIONS", "")
	got := RequireExecutableWith(t, "tool", "missing", func(string) (string, error) {
		return "/usr/bin/tool", nil
	})
	if got != "/usr/bin/tool" {
		t.Fatalf("got %q, want /usr/bin/tool", got)
	}
}

func TestHeavyHostEngineOnceAndRun(t *testing.T) {
	bin1 := HostEngine(t)
	bin2 := HostEngine(t)
	if bin1 == "" || bin1 != bin2 {
		t.Fatalf("HostEngine did not memoize binary path: %q vs %q", bin1, bin2)
	}
	res := RunEngine(t, nil, RepoRoot(t), "help")
	if !strings.Contains(res.Stdout, "Package provisioning tasks") {
		t.Fatalf("unexpected engine help output:\n%s", res.Stdout)
	}
	failed := TryEngine(t, nil, RepoRoot(t), "no-such-subcommand")
	AssertFailure(t, failed, 0, "no-such-subcommand")
}

func TestHeavyRunCmdStubsAndJQWindowsStdout(t *testing.T) {
	testEnv := NewTestEnv(t, WithSpaces())
	testEnv.WriteStub(t, "greet-stub", "#!/bin/sh\nread -r who\necho \"hello $who from $CUSTOM_WHO\"\n")
	testEnv.Env["CUSTOM_WHO"] = "infratest"

	opts := testEnv.CmdOptions(testEnv.Root)
	opts.Stdin = "world\n"
	res := RunCmd(t, opts, "greet-stub")
	if strings.TrimSpace(res.Stdout) != "hello world from infratest" {
		t.Fatalf("unexpected stub output: %q", res.Stdout)
	}

	bash := RequireBash(t)
	timedOut := TryCmd(t, CmdOptions{Dir: testEnv.Root, Timeout: 100 * time.Millisecond}, bash, "-c", "sleep 5")
	if timedOut.Err == nil {
		t.Fatalf("expected timeout error from bounded RunCmd")
	}

	if pwd := BashPwd(t, testEnv.Root); !strings.Contains(pwd, "dir with spaces") {
		t.Fatalf("BashPwd(%q) = %q", testEnv.Root, pwd)
	}

	if _, err := os.Stat(RequireExecutable(t, "jq", "jq not installed")); err == nil && runtime.GOOS != "windows" {
		jqEnv := JQWindowsStdoutEnv(t, testEnv.Root, testEnv.Env)
		out := RunCmd(t, CmdOptions{Dir: testEnv.Root, FullEnv: jqEnv}, "jq", "-n", "-r", `["a","b"][]`)
		if out.Stdout != "a\r\nb\r\n" {
			t.Fatalf("expected CRLF from JQWindowsStdoutEnv, got %q", out.Stdout)
		}
		if _, err := os.Stat(filepath.Join(testEnv.Root, "jq text output", "translated")); err != nil {
			t.Fatalf("expected translated marker next to jq stub: %v", err)
		}
		binOut := RunCmd(t, CmdOptions{Dir: testEnv.Root, FullEnv: jqEnv}, "jq", "-n", "-br", `["a","b"][]`)
		if binOut.Stdout != "a\nb\n" {
			t.Fatalf("expected untouched LF with -b, got %q", binOut.Stdout)
		}
	}
}

func TestHeavyInitGitRepoAndCommitAll(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo with spaces")
	firstSHA := InitGitRepo(t, dir, map[string]string{"hello.txt": "v1\n"})
	if len(firstSHA) != 40 {
		t.Fatalf("expected 40-char commit SHA, got %q", firstSHA)
	}
	WriteText(t, filepath.Join(dir, "hello.txt"), "v2\n")
	trace := filepath.Join(t.TempDir(), "git.trace")
	GitWithEnv(t, dir, map[string]string{"GIT_TRACE": trace}, "add", "--all")
	GitWithEnv(t, dir, map[string]string{"GIT_TRACE": trace}, "commit", "-q", "-m", "second")
	if strings.Contains(ReadText(t, trace), "maintenance") {
		t.Fatalf("fixture git started background maintenance:\n%s", ReadText(t, trace))
	}
	WriteText(t, filepath.Join(dir, "hello.txt"), "v3\n")
	thirdSHA := GitCommitAll(t, dir, "third")
	if thirdSHA == firstSHA || len(thirdSHA) != 40 {
		t.Fatalf("unexpected third SHA %q", thirdSHA)
	}
	branch := strings.TrimSpace(Git(t, dir, "branch", "--show-current").Stdout)
	if branch != "main" {
		t.Fatalf("branch = %q, want main", branch)
	}
}

func TestHeavyFakeOCIRegistry(t *testing.T) {
	reg := NewFakeOCIRegistry(t)
	blobData := []byte("layer-bytes")
	blobDesc := reg.PutBlob(blobData)
	manifestBody := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}`)
	manDesc := reg.PutManifest("org/app", "v1", OCIManifestMediaType, manifestBody)

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(reg.URL() + "/v2/org/app/manifests/v1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Docker-Content-Digest") != manDesc.Digest || !bytes.Equal(body, manifestBody) {
		t.Fatalf("unexpected manifest GET: status=%d digest=%q body=%q", resp.StatusCode, resp.Header.Get("Docker-Content-Digest"), string(body))
	}

	resp, err = client.Get(reg.URL() + "/v2/org/app/blobs/" + blobDesc.Digest)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, blobData) {
		t.Fatalf("unexpected blob GET: status=%d body=%q", resp.StatusCode, string(body))
	}

	resp, err = client.Get(reg.URL() + "/v2/org/app/tags/list")
	if err != nil {
		t.Fatal(err)
	}
	var tagsResp struct {
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tagsResp); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if tagsResp.Name != "org/app" || len(tagsResp.Tags) != 1 || tagsResp.Tags[0] != "v1" {
		t.Fatalf("unexpected tags list: %+v", tagsResp)
	}

	// Verify Bearer auth enforcement.
	reg.SetAuth("user", "pass", "secret-token")
	resp, err = client.Get(reg.URL() + "/v2/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodGet, reg.URL()+"/v2/", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with bearer token, got %d", resp.StatusCode)
	}
	if len(reg.Requests()) < 5 {
		t.Fatalf("expected recorded requests, got %d", len(reg.Requests()))
	}
}

func TestHeavyRenderedPreCommit(t *testing.T) {
	first := RenderedPreCommit(t, "go")
	second := RenderedPreCommit(t, "go")
	if first != second {
		t.Fatalf("RenderedPreCommit did not memoize: %q vs %q", first, second)
	}
	doc := ReadYAML[map[string]any](t, first)
	if _, ok := doc["repos"]; !ok {
		t.Fatalf("rendered pre-commit missing repos key")
	}
}

func TestHeavyInterruptBash(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "cleaned")
	script := filepath.Join(dir, "worker.sh")
	WriteExecutable(t, script, "#!/bin/bash\nset -euo pipefail\ncleanup() { : > "+ShellQuote(PosixPath(marker))+"; }\ntrap cleanup EXIT\ntrap 'exit 143' TERM\ninterrupt_at_handoff\n")

	observed := false
	InterruptBash(t, script, nil, dir, BaseEnv(t), 143, func() {
		observed = true
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("cleanup ran before TERM")
		}
	})
	if !observed {
		t.Fatalf("onHandoff callback did not run")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("cleanup did not run on TERM: %v", err)
	}
}
