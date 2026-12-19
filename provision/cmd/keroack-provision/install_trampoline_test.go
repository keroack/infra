package main_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

const trampFakeGo = `#!/bin/sh
set -eu
printf 'go %s\n' "$*" >> "$GO_LOG"
for name in CGO_ENABLED GOTOOLCHAIN GOWORK GOENV GOFLAGS GOCACHE GOMODCACHE GOOS GOARCH; do
  eval "value=\${$name-unset}"
  printf '%s=%s\n' "$name" "$value" >> "$GO_LOG"
done
printf 'PWD=%s\n' "$(pwd -P)" >> "$GO_LOG"
out=''
while [ $# -gt 0 ]; do
  if [ "$1" = -o ]; then out=$2; fi
  shift
done
[ -n "$out" ] || exit 2
if [ "${WINDOWS_SIMULATION-}" = 1 ]; then out=$(cygpath -u "$out"); fi
cat > "$out" << 'ENGINE'
#!/bin/sh
printf "%s\0" "$@" > "$CAPTURE_PATH"
if [ -n "${LAUNCHER_CAPTURE-}" ]; then
  printf "%s\n" "${KEROACK_PROVISION_LAUNCHER-}" > "$LAUNCHER_CAPTURE"
fi
if [ -n "${ENGINE_ENV_CAPTURE-}" ]; then
  printf '%s\n' "${GOOS-unset}" "${CGO_ENABLED-unset}" \
    "${MSYS2_ARG_CONV_EXCL-unset}" "${MSYS_NO_PATHCONV-unset}" > "$ENGINE_ENV_CAPTURE"
fi
if [ -n "${DOWNLOAD_CACHE_CAPTURE-}" ]; then
  printf '%s\n' "${KEROACK_DOWNLOAD_CACHE-unset}" > "$DOWNLOAD_CACHE_CAPTURE"
fi
exit "${ENGINE_STATUS:-0}"
ENGINE
chmod +x "$out"
`

const trampPlacementRel = ".local/state/keroack/infra/cache-placement.env"

func trampShPosix(path string) string {
	text := infratest.PosixPath(path)
	if runtime.GOOS == "windows" && len(text) >= 2 && text[1] == ':' {
		return "/" + strings.ToLower(text[:1]) + text[2:]
	}
	return text
}

func trampResolveSh() string {
	if runtime.GOOS != "windows" {
		p, err := exec.LookPath("sh")
		if err != nil {
			return ""
		}
		return p
	}
	bash := infratest.ResolveBash()
	if bash == "" {
		return ""
	}
	candidate := filepath.Join(filepath.Dir(bash), "sh.exe")
	if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
		return candidate
	}
	return bash
}

func trampRequireSh(t testing.TB) string {
	t.Helper()
	sh := trampResolveSh()
	if sh == "" {
		t.Skip("POSIX sh is not installed")
	}
	return sh
}

func trampPowerShellHosts() []string {
	var hosts []string
	for _, name := range []string{"pwsh", "nativepowershell", "powershell.exe"} {
		if _, err := exec.LookPath(name); err == nil {
			hosts = append(hosts, name)
		}
	}
	return hosts
}

func trampRequireWindowsSimulation(t testing.TB) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("synthetic Windows OS adapters")
	}
}

func trampRequireLinuxLayers(t testing.TB) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the Linux configuration layers")
	}
}

func trampCopyFile(t testing.TB, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	info, err := os.Stat(src)
	if err != nil {
		t.Fatalf("stat %s: %v", src, err)
	}
	infratest.WriteFile(t, dst, data, info.Mode().Perm())
}

func trampIsolateEnv(home string, extra map[string]string) map[string]string {
	env := map[string]string{}
	for k, v := range infratest.SliceToEnv(os.Environ()) {
		if strings.HasPrefix(k, "KEROACK_CACHE_") ||
			strings.HasPrefix(k, "KEROACK_CONFIG") ||
			strings.HasPrefix(k, "KEROACK_JOB_IMAGE_") {
			continue
		}
		env[k] = v
	}
	for _, name := range []string{
		"KEROACK_PROVISION_LAUNCHER",
		"KEROACK_ENGINE_CACHE",
		"GITHUB_ACTIONS",
		"XDG_CONFIG_HOME",
		"XDG_STATE_HOME",
	} {
		delete(env, name)
	}
	env["HOME"] = home
	env["XDG_CACHE_HOME"] = filepath.Join(home, "cache")
	env["CAPTURE_PATH"] = filepath.Join(home, "captured arguments")
	env["ENGINE_STATUS"] = "0"
	maps.Copy(env, extra)
	return env
}

func trampArtifactForSh(t testing.TB) string {
	t.Helper()
	sh := trampRequireSh(t)
	probe := infratest.TryCmd(t, infratest.CmdOptions{}, sh, "-c", `printf "%s:%s\n" "$(command -p uname -s)" "$(command -p uname -m)"`)
	if probe.ExitCode != 0 {
		t.Skip("uname is unavailable to the POSIX trampoline")
	}
	identity := strings.TrimSpace(probe.Stdout)
	osName, archRaw, _ := strings.Cut(identity, ":")
	var arch string
	switch archRaw {
	case "x86_64", "amd64":
		arch = "x64"
	case "arm64", "aarch64":
		arch = "arm64"
	default:
		t.Skipf("unsupported trampoline platform: %s", identity)
	}
	switch {
	case osName == "Linux":
		return "keroack-provision-linux-" + arch
	case osName == "Darwin":
		return "keroack-provision-macos-" + arch
	case strings.HasPrefix(osName, "MINGW") || strings.HasPrefix(osName, "MSYS") || strings.HasPrefix(osName, "CYGWIN"):
		return "keroack-provision-windows-" + arch + ".exe"
	default:
		t.Skipf("unsupported trampoline platform: %s", identity)
		return ""
	}
}

func trampPlatformForSh(t testing.TB) string {
	t.Helper()
	art := trampArtifactForSh(t)
	art = strings.TrimPrefix(art, "keroack-provision-")
	return strings.TrimSuffix(art, ".exe")
}

func trampLauncherKindForSh(t testing.TB) string {
	t.Helper()
	if strings.HasSuffix(trampArtifactForSh(t), ".exe") {
		return "git-bash"
	}
	return "sh"
}

func trampWriteForbiddenCurl(t testing.TB, binDir string) {
	t.Helper()
	script := "#!/bin/sh\nprintf 'error: network is forbidden in this test: %s\\n' \"$*\" >&2\nexit 91\n"
	for _, name := range []string{"curl", "wget"} {
		infratest.WriteStub(t, binDir, name, script)
	}
}

func trampWriteFixtureDownloader(t testing.TB, binDir, fixture, logPath, executable string) {
	t.Helper()
	script := `#!/bin/sh
set -eu
: "${CURL_LOG:?}"
: "${CURL_FIXTURE:?}"
url=''
for argument in "$@"; do
  case $argument in
    https://*) url=$argument ;;
  esac
done
[ -n "$url" ] || exit 92
printf "%s\n" "$url" >> "$CURL_LOG"
base=${url##*/}
if [ "${CURL_STREAM_FOREVER-}" = 1 ]; then
  printf "%s\n" "$$" > "$CURL_PID_MARKER"
  printf "started\n" > "$CURL_STARTED_MARKER"
  trap 'printf "terminated\n" > "$CURL_TERM_MARKER"; exit 143' TERM
  trap '' PIPE
  while :; do
    printf "0000000000000000000000000000000000000000000000000000000000000000" 2> /dev/null || :
  done
fi
if [ "${CURL_WAIT_FOREVER-}" = 1 ]; then
  printf "%s\n" "$$" > "$CURL_PID_MARKER"
  printf "started\n" > "$CURL_STARTED_MARKER"
  trap 'printf "terminated\n" > "$CURL_TERM_MARKER"; exit 143' TERM
  while :; do :; done
fi
if [ "${CURL_EMPTY-}" = 1 ]; then exit 0; fi
cat "$CURL_FIXTURE/$base"
exit "${CURL_STATUS:-0}"
`
	infratest.WriteStub(t, binDir, executable, script)
	infratest.WriteText(t, logPath, "")
	if info, err := os.Stat(fixture); err != nil || !info.IsDir() {
		t.Fatalf("curl fixture directory %s is missing", fixture)
	}
}

func trampWriteFixtureCurl(t testing.TB, binDir, fixture, logPath string) {
	t.Helper()
	trampWriteFixtureDownloader(t, binDir, fixture, logPath, "curl")
}

func trampIsolatedPosixToolPath(t testing.TB, binDir string) string {
	t.Helper()
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", binDir, err)
	}
	tools := []string{
		"awk", "basename", "cat", "chmod", "cp", "dd", "dirname", "find",
		"head", "mkdir", "mkfifo", "mktemp", "mv", "od", "rm",
		"shasum", "sha256sum", "sort", "tr", "wc",
	}
	for _, name := range tools {
		target, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		dst := filepath.Join(binDir, name)
		if _, err := os.Lstat(dst); errors.Is(err, os.ErrNotExist) {
			if err := os.Symlink(target, dst); err != nil {
				t.Fatalf("symlink %s -> %s: %v", dst, target, err)
			}
		}
	}
	return trampShPosix(binDir)
}

func trampWriteFailingHead(t testing.TB, binDir string) {
	t.Helper()
	infratest.WriteStub(t, binDir, "head", "#!/bin/sh\ndd bs=1 count=1 >/dev/null 2>&1 || :\nexit 74\n")
}

func trampWriteRecordingWc(t testing.TB, binDir, logPath string) {
	t.Helper()
	realWc, err := exec.LookPath("wc")
	if err != nil {
		t.Skip("wc is unavailable")
	}
	script := fmt.Sprintf("#!/bin/sh\nresult=$(\"%s\" -c)\nprintf \"%%s\\n\" \"$result\" >> \"$WC_LOG\"\nprintf \"%%s\\n\" \"$result\"\n",
		trampShPosix(realWc))
	infratest.WriteStub(t, binDir, "wc", script)
	infratest.WriteText(t, logPath, "")
}

func trampRunSh(t testing.TB, cwd string, env map[string]string, stdin []byte, args ...string) infratest.CmdResult {
	t.Helper()
	sh := trampRequireSh(t)
	var cmdArgs []string
	if stdin == nil {
		cmdArgs = append(cmdArgs, args...)
	} else {
		cmdArgs = append(cmdArgs, "-s", "--")
		cmdArgs = append(cmdArgs, args...)
	}
	res := infratest.TryCmd(t, infratest.CmdOptions{
		Dir:        cwd,
		FullEnv:    env,
		StdinBytes: stdin,
		Timeout:    15 * time.Second,
	}, sh, cmdArgs...)
	if runtime.GOOS == "windows" && res.ExitCode != 0 && strings.Contains(res.Stderr, "WSL (") {
		t.Skip("POSIX sh is not functional on this Windows host")
	}
	return res
}

func trampWriteGoArchive(t testing.TB, path, platform string, valid bool, toolchain string) string {
	t.Helper()
	if platform == "" {
		platform = trampPlatformForSh(t)
	}
	if toolchain == "" {
		toolchain = trampFakeGo
	}
	scriptBytes := []byte(toolchain)
	if strings.HasPrefix(platform, "windows-") {
		name := "go/bin/go.exe"
		if !valid {
			name = "go/bin/other.exe"
		}
		infratest.WriteZip(t, path, infratest.ArchiveEntry{Name: name, Body: scriptBytes, Mode: 0o755})
		return infratest.FileSHA256(t, path)
	}
	infratest.WriteTarGz(t, path,
		infratest.ArchiveEntry{Name: "go", Dir: true, Mode: 0o755},
		infratest.ArchiveEntry{Name: "go/bin", Dir: true, Mode: 0o755},
		infratest.ArchiveEntry{Name: "go/bin/go", Body: scriptBytes, Mode: 0o755},
	)
	return infratest.FileSHA256(t, path)
}

type trampSyntheticArtifact struct {
	ID                  string `json:"id"`
	Version             string `json:"version"`
	Kind                string `json:"kind"`
	Platform            string `json:"platform"`
	URL                 string `json:"url"`
	SHA256              string `json:"sha256"`
	Size                *int64 `json:"size"`
	Archive             string `json:"archive"`
	ArchiveRootName     string `json:"archive_root_name"`
	InstalledExecutable string `json:"installed_executable"`
}

type trampSyntheticCatalog struct {
	Schema    int                      `json:"schema"`
	Artifacts []trampSyntheticArtifact `json:"artifacts"`
}

func trampUpdateCatalogSHA256(t testing.TB, root, sha256 string) {
	t.Helper()
	catPath := filepath.Join(root, "provision", "catalog.json")
	cat := infratest.ReadJSON[trampSyntheticCatalog](t, catPath)
	cat.Artifacts[0].SHA256 = sha256
	infratest.WriteJSON(t, catPath, cat)
}

func trampWriteInfraCheckout(t testing.TB, root, goSHA256, artifactPlatform string, size *int64) {
	t.Helper()
	plat := artifactPlatform
	if plat == "" {
		plat = trampPlatformForSh(t)
	}
	windows := strings.HasPrefix(plat, "windows-")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", root, err)
	}
	trampCopyFile(t, infratest.RepoPath(t, "install.sh"), filepath.Join(root, "install.sh"))
	urlSuffix := "go.tar.gz"
	archiveKind := "tar-gz"
	installedExe := "bin/go"
	if windows {
		urlSuffix = "go.zip"
		archiveKind = "zip"
		installedExe = "bin/go.exe"
	}
	cat := trampSyntheticCatalog{
		Schema: 1,
		Artifacts: []trampSyntheticArtifact{
			{
				ID:                  "go-" + plat,
				Version:             "1.27.1",
				Kind:                "archive",
				Platform:            plat,
				URL:                 "https://go.example.test/" + urlSuffix,
				SHA256:              goSHA256,
				Size:                size,
				Archive:             archiveKind,
				ArchiveRootName:     "go",
				InstalledExecutable: installedExe,
			},
		},
	}
	infratest.WriteJSON(t, filepath.Join(root, "provision", "catalog.json"), cat)
	files := map[string]string{
		"provision/cmd/keroack-provision/main.go":   "package main\n\nfunc main() {}\n",
		"provision/internal/part/part.go":           "package part\n",
		"provision/internal/part/part_test.go":      "package part\n",
		"provision/internal/part/testdata/case.txt": "case\n",
		"go.mod": "module example.test/infra\n\ngo 1.27.1\n",
		"go.sum": "",
	}
	for rel, text := range files {
		infratest.WriteText(t, filepath.Join(root, filepath.FromSlash(rel)), text)
	}
}

func trampBootstrapEnvironment(t testing.TB, tmpDir string) map[string]string {
	t.Helper()
	home := filepath.Join(tmpDir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", home, err)
	}
	forbidden := filepath.Join(tmpDir, "forbidden-bin")
	trampWriteForbiddenCurl(t, forbidden)
	env := trampIsolateEnv(home, nil)
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOFLAGS", "GOROOT", "KEROACK_CACHE_ROOT"} {
		delete(env, name)
	}
	env["KEROACK_DOWNLOAD_CACHE"] = filepath.Join(tmpDir, "downloads")
	env["GO_LOG"] = filepath.Join(tmpDir, "go.log")
	env["PATH"] = forbidden + string(os.PathListSeparator) + env["PATH"]
	return env
}

func trampSeedGo(t testing.TB, env map[string]string, archive, sha256 string) string {
	t.Helper()
	cached := filepath.Join(env["KEROACK_DOWNLOAD_CACHE"], fmt.Sprintf("go-%s-%s", trampPlatformForSh(t), sha256))
	trampCopyFile(t, archive, cached)
	return cached
}

func trampBuilds(t testing.TB, env map[string]string) int {
	t.Helper()
	logPath := env["GO_LOG"]
	data, err := os.ReadFile(logPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		t.Fatalf("read %s: %v", logPath, err)
	}
	return strings.Count(string(data), "go build ")
}

func trampCaptured(t testing.TB, env map[string]string) [][]byte {
	t.Helper()
	data, err := os.ReadFile(env["CAPTURE_PATH"])
	if err != nil {
		t.Fatalf("read capture %s: %v", env["CAPTURE_PATH"], err)
	}
	return bytes.Split(data, []byte{0})
}

type trampRecord struct {
	tag   string
	value string
}

func trampEngineInfoRecords(t testing.TB, raw []byte) []trampRecord {
	t.Helper()
	fields := bytes.Split(raw, []byte{0})
	if len(fields) == 0 || len(fields[len(fields)-1]) != 0 {
		t.Fatalf("the record stream must end with NUL: %q", string(raw))
	}
	fields = fields[:len(fields)-1]
	if len(fields)%2 != 0 {
		t.Fatalf("the record stream must pair each tag with one value: %d fields", len(fields))
	}
	out := make([]trampRecord, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		out = append(out, trampRecord{tag: string(fields[i]), value: string(fields[i+1])})
	}
	return out
}

func trampSplitLines(text string) []string {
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

func trampWindowsBootstrap(t testing.TB, tmpDir, machine string, valid bool) (string, map[string]string, string) {
	t.Helper()
	if machine == "" {
		machine = "34404"
	}
	plat := "windows-x64"
	if machine == "43620" {
		plat = "windows-arm64"
	}
	archive := filepath.Join(tmpDir, "fixture", "go.zip")
	digest := trampWriteGoArchive(t, archive, plat, valid, "")
	root := filepath.Join(tmpDir, "checkout with spaces")
	trampWriteInfraCheckout(t, root, digest, plat, nil)
	launcher := filepath.Join(root, "install.sh")
	infratest.WriteText(t, launcher, strings.ReplaceAll(infratest.ReadText(t, launcher), "command -p uname", "uname"))
	env := trampBootstrapEnvironment(t, tmpDir)
	adapters := filepath.Join(tmpDir, "adapters")
	if err := os.MkdirAll(adapters, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", adapters, err)
	}
	infratest.WriteStub(t, adapters, "uname", "#!/bin/sh\ncase $1 in -s) echo MINGW64_NT-10.0 ;; -m) echo x86_64 ;; esac\n")

	bash := infratest.RequireBash(t)
	cygpathScript := fmt.Sprintf(`#!%s
mode="$1"
value="${2//\\//}"
if [[ "$mode" == "-F" && "$value" == "35" ]]; then
  value="$KNOWN_SHARED"
elif [[ "$mode" == "-u" ]]; then
  if [[ "$value" == "W:/" ]]; then
    value=%s"/"
  elif [[ "${#value}" -gt 2 && "${value:1:2}" == ":/" ]]; then
    value="${value:2}"
  fi
  if [[ "$value" == /w/* ]]; then
    value="${value:2}"
  fi
  trailing=""
  if [[ "$value" == */ ]]; then
    trailing="/"
  fi
  if [[ -z "$value" ]]; then
    value="."
  else
    initial=""
    if [[ "$value" == /* ]]; then
      if [[ "$value" == //* && "$value" != ///* ]]; then
        initial="//"
      else
        initial="/"
      fi
    fi
    IFS='/' read -r -d '' -a parts < <(printf '%%s' "$value") || true
    out=()
    for part in "${parts[@]}"; do
      if [[ -z "$part" || "$part" == "." ]]; then
        continue
      elif [[ "$part" == ".." ]]; then
        if [[ "${#out[@]}" -gt 0 && "${out[${#out[@]}-1]}" != ".." ]]; then
          out=("${out[@]:0:${#out[@]}-1}")
        elif [[ -z "$initial" ]]; then
          out+=("..")
        fi
      else
        out+=("$part")
      fi
    done
    joined=""
    for part in "${out[@]}"; do
      if [[ -n "$joined" ]]; then joined+="/"; fi
      joined+="$part"
    done
    value="${initial}${joined}"
    if [[ -z "$value" ]]; then value="."; fi
    value+="$trailing"
  fi
else
  value="W:${value}"
fi
printf '%%s\n' "$value"
`, bash, infratest.ShellQuote(tmpDir))
	infratest.WriteStub(t, adapters, "cygpath", cygpathScript)

	psScript := fmt.Sprintf(`#!%s
code="${!#}"
if [[ "$code" == *IsWow64Process2* ]]; then
  if [[ -n "${FACTS_FAIL:-}" ]]; then exit 1; fi
  printf '%%s\n' "$NATIVE_MACHINE"
  if [[ "$code" == *GetFolderPath* ]]; then printf '%%s\n' "$KNOWN_LOCAL"; fi
elif [[ "$code" == *ReparsePoint* ]]; then
  if [[ "$KEROACK_INSTALL_PATH" == *"${REPARSE_PATH:-!}"* ]]; then exit 1; fi
else
  printf 'unexpected PowerShell operation\n' >&2
  exit 1
fi
`, bash)
	infratest.WriteStub(t, adapters, "powershell.exe", psScript)

	trampWriteFixtureCurl(t, adapters, filepath.Dir(archive), filepath.Join(tmpDir, "download-urls"))
	for _, name := range []string{"MSYS2_ARG_CONV_EXCL", "MSYS_NO_PATHCONV", "GOOS", "CGO_ENABLED"} {
		delete(env, name)
	}
	staging := filepath.Join(tmpDir, "staging")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", staging, err)
	}
	env["PATH"] = adapters + string(os.PathListSeparator) + env["PATH"]
	env["WINDOWS_SIMULATION"] = "1"
	env["NATIVE_MACHINE"] = machine
	env["KNOWN_LOCAL"] = "W:" + tmpDir + "/Known Földers/Local"
	env["KNOWN_SHARED"] = "/w" + tmpDir + "/Known Földers/Shared"
	env["LOCALAPPDATA"] = filepath.Join(tmpDir, "untrusted ambient")
	env["CURL_LOG"] = filepath.Join(tmpDir, "download-urls")
	env["CURL_FIXTURE"] = filepath.Dir(archive)
	env["ENGINE_ENV_CAPTURE"] = filepath.Join(tmpDir, "engine-env")
	env["TMPDIR"] = staging
	return root, env, digest
}

func trampMacosBootstrap(t testing.TB, tmpDir string) (string, map[string]string) {
	t.Helper()
	archive := filepath.Join(tmpDir, "go.tar.gz")
	digest := trampWriteGoArchive(t, archive, "macos-arm64", true, "")
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, digest, "macos-arm64", nil)
	launcher := filepath.Join(root, "install.sh")
	infratest.WriteText(t, launcher, strings.ReplaceAll(infratest.ReadText(t, launcher), "command -p uname", "uname"))
	env := trampBootstrapEnvironment(t, tmpDir)
	adapters := filepath.Join(tmpDir, "adapters")
	infratest.WriteStub(t, adapters, "uname", "#!/bin/sh\ncase $1 in -s) echo Darwin ;; -m) echo arm64 ;; esac\n")
	env["PATH"] = adapters + string(os.PathListSeparator) + env["PATH"]
	cached := filepath.Join(env["KEROACK_DOWNLOAD_CACHE"], "go-macos-arm64-"+digest)
	trampCopyFile(t, archive, cached)
	return root, env
}

func trampPlace(t testing.TB, path string, folders map[string]string) {
	t.Helper()
	keys := make([]string, 0, len(folders))
	for k := range folders {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	b.WriteString("# Written by keroack-provision config apply\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s\n", k, folders[k])
	}
	infratest.WriteFile(t, path, []byte(b.String()), 0o644)
}

func trampPlacementCheckout(t testing.TB, tmpDir string) (string, map[string]string) {
	t.Helper()
	archive := filepath.Join(tmpDir, "go.tar.gz")
	sha256 := trampWriteGoArchive(t, archive, "", true, "")
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	delete(env, "XDG_CACHE_HOME")
	trampSeedGo(t, env, archive, sha256)
	return root, env
}

type trampDownloadOpts struct {
	downloader string
	size       *int64
	sizesLog   string
	extra      map[string]string
}

func trampDownloading(t testing.TB, tmpDir string, opts trampDownloadOpts) (string, map[string]string, string, string) {
	t.Helper()
	downloader := opts.downloader
	if downloader == "" {
		downloader = "curl"
	}
	fixture := filepath.Join(tmpDir, "fixture")
	sha256 := trampWriteGoArchive(t, filepath.Join(fixture, "go.tar.gz"), "", true, "")
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha256, "", opts.size)
	env := trampBootstrapEnvironment(t, tmpDir)
	binDir := filepath.Join(tmpDir, "bin")
	logPath := filepath.Join(tmpDir, "download-urls")
	trampWriteFixtureDownloader(t, binDir, fixture, logPath, downloader)
	if opts.sizesLog != "" {
		trampWriteRecordingWc(t, binDir, opts.sizesLog)
		env["WC_LOG"] = trampShPosix(opts.sizesLog)
	}
	staging := filepath.Join(tmpDir, "staging")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", staging, err)
	}
	if downloader == "wget" {
		env["PATH"] = trampIsolatedPosixToolPath(t, binDir)
	} else {
		env["PATH"] = trampShPosix(binDir) + ":/usr/bin:/bin"
	}
	env["TMPDIR"] = trampShPosix(staging)
	env["CURL_LOG"] = trampShPosix(logPath)
	env["CURL_FIXTURE"] = trampShPosix(fixture)
	env["CURL_PID_MARKER"] = trampShPosix(filepath.Join(tmpDir, "downloader-pid"))
	env["CURL_STARTED_MARKER"] = trampShPosix(filepath.Join(tmpDir, "downloader-started"))
	env["CURL_TERM_MARKER"] = trampShPosix(filepath.Join(tmpDir, "downloader-terminated"))
	maps.Copy(env, opts.extra)
	return root, env, staging, binDir
}

func trampAssertNothingKept(t testing.TB, env map[string]string, staging string) {
	t.Helper()
	entries, err := os.ReadDir(staging)
	if err != nil {
		t.Fatalf("readdir %s: %v", staging, err)
	}
	if len(entries) != 0 {
		t.Fatalf("staging dir not empty: %v", entries)
	}
	if _, err := os.Stat(env["KEROACK_DOWNLOAD_CACHE"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("download cache should not exist")
	}
	if _, err := os.Stat(filepath.Join(env["XDG_CACHE_HOME"], "keroack")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("XDG_CACHE_HOME/keroack should not exist")
	}
	if got := trampBuilds(t, env); got != 0 {
		t.Fatalf("builds = %d, want 0", got)
	}
}

func trampGlobIn(t testing.TB, dir, pattern string) []string {
	t.Helper()
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	relMatches, err := fs.Glob(os.DirFS(dir), pattern)
	if err != nil {
		t.Fatalf("glob %s in %s: %v", pattern, dir, err)
	}
	out := make([]string, len(relMatches))
	for i, rel := range relMatches {
		out[i] = filepath.Join(dir, filepath.FromSlash(rel))
	}
	return out
}

func trampIsZipFile(path string) bool {
	r, err := zip.OpenReader(path)
	if err != nil {
		return false
	}
	_ = r.Close()
	return true
}

func TestHeavyTrampWindowsColdZipBuildUsesNativeFactsAndPreservesBoundaries(t *testing.T) {
	trampRequireSh(t)
	trampRequireWindowsSimulation(t)
	cases := []struct {
		machine string
		arch    string
	}{
		{"34404", "amd64"},
		{"43620", "arm64"},
	}
	for _, tc := range cases {
		t.Run(tc.machine+"-"+tc.arch, func(t *testing.T) {
			tmpDir := t.TempDir()
			root, env, digest := trampWindowsBootstrap(t, tmpDir, tc.machine, true)
			arguments := []string{"project", "--root", "W:/project path", "", `a"b`, `tail\`, "雪"}
			env["ENGINE_STATUS"] = "194"

			args := append([]string{filepath.Join(root, "install.sh")}, arguments...)
			res := trampRunSh(t, root, env, nil, args...)
			if res.ExitCode != 194 {
				t.Fatalf("exit = %d, want 194 (stderr=%q)", res.ExitCode, res.Stderr)
			}
			cache := filepath.Join(tmpDir, "Known Földers", "Local", "Keroack", "Cache")
			engines := trampGlobIn(t, filepath.Join(cache, "engine"), "*/keroack-provision.exe")
			if len(engines) != 1 {
				t.Fatalf("engines = %v, want 1", engines)
			}
			if _, err := os.Stat(filepath.Join(tmpDir, "untrusted ambient")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("untrusted ambient should not exist")
			}
			wantCap := [][]byte{[]byte("--infra"), []byte("W:" + root)}
			for _, a := range arguments {
				wantCap = append(wantCap, []byte(a))
			}
			wantCap = append(wantCap, []byte{})
			if got := trampCaptured(t, env); !reflect.DeepEqual(got, wantCap) {
				t.Fatalf("captured = %q, want %q", got, wantCap)
			}
			logLines := trampSplitLines(infratest.ReadText(t, env["GO_LOG"]))
			for _, setting := range []string{
				"GOOS=windows",
				"GOARCH=" + tc.arch,
				"CGO_ENABLED=0",
				"GOENV=off",
				"GOWORK=off",
				"GOTOOLCHAIN=local",
				fmt.Sprintf("GOCACHE=W:%s/go-build", cache),
				fmt.Sprintf("GOMODCACHE=W:%s/go-mod", cache),
			} {
				if !slices.Contains(logLines, setting) {
					t.Fatalf("GO_LOG missing %q:\n%v", setting, logLines)
				}
			}
			if got := trampSplitLines(infratest.ReadText(t, filepath.Join(tmpDir, "engine-env"))); !slices.Equal(got, []string{"unset", "unset", "unset", "unset"}) {
				t.Fatalf("engine-env = %v, want 4 unsets", got)
			}
			platArch := tc.arch
			if platArch == "amd64" {
				platArch = "x64"
			}
			cached := filepath.Join(env["KEROACK_DOWNLOAD_CACHE"], fmt.Sprintf("go-windows-%s-%s", platArch, digest))
			if !trampIsZipFile(cached) {
				t.Fatalf("cached %s is not a valid zip file", cached)
			}
			if filepath.Ext(cached) != "" {
				t.Fatalf("cached %s should have no extension", cached)
			}
			if leftovers, _ := os.ReadDir(filepath.Join(tmpDir, "staging")); len(leftovers) != 0 {
				t.Fatalf("staging not empty: %v", leftovers)
			}

			env["ENGINE_STATUS"] = "0"
			res = trampRunSh(t, root, env, nil, filepath.Join(root, "install.sh"), "engine-path")
			if res.ExitCode != 0 {
				t.Fatalf("engine-path failed (%d): %s", res.ExitCode, res.Stderr)
			}
			if res.Stdout != engines[0]+"\n" {
				t.Fatalf("engine-path = %q, want %q", res.Stdout, engines[0]+"\n")
			}
			if trampBuilds(t, env) != 1 {
				t.Fatalf("builds = %d, want 1", trampBuilds(t, env))
			}

			installBytes, err := os.ReadFile(filepath.Join(root, "install.sh"))
			if err != nil {
				t.Fatalf("read install.sh: %v", err)
			}
			res = trampRunSh(t, tmpDir, env, installBytes, "--checkout", "W:/", "plan", "all")
			if res.ExitCode != 1 || !strings.Contains(res.Stderr, "provision catalog") {
				t.Fatalf("expected catalog refusal for W:/, got exit=%d stderr=%q", res.ExitCode, res.Stderr)
			}
			if count := strings.Count(infratest.ReadText(t, filepath.Join(tmpDir, "download-urls")), "https:"); count != 1 {
				t.Fatalf("download count = %d, want 1", count)
			}
		})
	}
}

func TestHeavyTrampWindowsNormalizesCheckoutAndAllCacheOverrides(t *testing.T) {
	trampRequireSh(t)
	trampRequireWindowsSimulation(t)
	for _, spelling := range []string{"drive", "mixed", "git-bash", "unc", "unc-backslash"} {
		t.Run(spelling, func(t *testing.T) {
			tmpDir := t.TempDir()
			root, env, _ := trampWindowsBootstrap(t, tmpDir, "34404", true)
			spell := func(p string) string {
				switch spelling {
				case "drive":
					return strings.ReplaceAll("W:"+p, "/", "\\")
				case "mixed":
					return "W:" + p
				case "git-bash":
					return "/w" + p
				case "unc":
					return "/" + p
				case "unc-backslash":
					return strings.ReplaceAll("/"+p, "/", "\\")
				default:
					t.Fatalf("unknown spelling %q", spelling)
					return ""
				}
			}
			cache := filepath.Join(tmpDir, "explicit cache")
			downloads := filepath.Join(tmpDir, "explicit downloads")
			engines := filepath.Join(tmpDir, "explicit engines")
			env["KEROACK_CACHE_ROOT"] = spell(cache)
			env["KEROACK_DOWNLOAD_CACHE"] = spell(downloads)
			env["KEROACK_ENGINE_CACHE"] = spell(engines)

			installBytes, err := os.ReadFile(filepath.Join(root, "install.sh"))
			if err != nil {
				t.Fatalf("read install.sh: %v", err)
			}
			res := trampRunSh(t, tmpDir, env, installBytes, "--checkout", spell(root), "engine-path")
			if res.ExitCode != 0 {
				t.Fatalf("engine-path failed (%d): %s", res.ExitCode, res.Stderr)
			}
			if len(trampGlobIn(t, engines, "*/keroack-provision.exe")) != 1 {
				t.Fatalf("expected 1 engine in %s", engines)
			}
			wantPrefix := "/"
			if strings.HasPrefix(spelling, "unc") {
				wantPrefix = "//"
			}
			if !strings.HasPrefix(res.Stdout, wantPrefix) {
				t.Fatalf("stdout %q does not start with %q", res.Stdout, wantPrefix)
			}
			if info, err := os.Stat(strings.TrimSpace(res.Stdout)); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("engine-path %q is not a regular file", strings.TrimSpace(res.Stdout))
			}
			if len(trampGlobIn(t, downloads, "go-windows-*")) != 1 {
				t.Fatalf("expected 1 go archive in %s", downloads)
			}
			uncSlash := ""
			if strings.HasPrefix(spelling, "unc") {
				uncSlash = "/"
			}
			wantGoCache := fmt.Sprintf("GOCACHE=W:%s%s/go-build", uncSlash, cache)
			if !strings.Contains(infratest.ReadText(t, env["GO_LOG"]), wantGoCache) {
				t.Fatalf("GO_LOG missing %q:\n%s", wantGoCache, infratest.ReadText(t, env["GO_LOG"]))
			}

			installText := string(installBytes)
			for _, selfPath := range []string{spell(filepath.Join(root, "install.sh")), "./checkout with spaces/install.sh"} {
				res = trampRunSh(t, tmpDir, env, nil, "-c", installText, selfPath, "engine-path")
				if res.ExitCode != 0 {
					t.Fatalf("sh -c %s failed (%d): %s", selfPath, res.ExitCode, res.Stderr)
				}
				if info, err := os.Stat(strings.TrimSpace(res.Stdout)); err != nil || !info.Mode().IsRegular() {
					t.Fatalf("selfPath %s engine-path %q is not a regular file", selfPath, strings.TrimSpace(res.Stdout))
				}
			}
			if trampBuilds(t, env) != 1 {
				t.Fatalf("builds = %d, want 1", trampBuilds(t, env))
			}
		})
	}
}

func TestHeavyTrampWindowsUnsafePathsFailBeforeDownloadOrMutation(t *testing.T) {
	trampRequireSh(t)
	trampRequireWindowsSimulation(t)
	for _, target := range []string{"checkout", "cache", "downloads", "engines"} {
		t.Run(target, func(t *testing.T) {
			tmpDir := t.TempDir()
			root, env, _ := trampWindowsBootstrap(t, tmpDir, "34404", true)
			base := filepath.Join(tmpDir, "never-created")
			if target == "checkout" {
				base = root
			}
			var paths []string
			for _, suffix := range []string{"/bad:stream", "/bad.", "/../other", "/./other", "//other", "\n"} {
				paths = append(paths, "W:"+base+suffix)
			}
			paths = append(paths, "W:relative", `\root-relative`, `/\root-relative`, "//server", "//?/C:/cache")

			envVarFor := map[string]string{
				"cache":     "KEROACK_CACHE_ROOT",
				"downloads": "KEROACK_DOWNLOAD_CACHE",
				"engines":   "KEROACK_ENGINE_CACHE",
			}
			for _, unsafe := range paths {
				invArgs := []string{filepath.Join(root, "install.sh")}
				if target == "checkout" {
					invArgs = append(invArgs, "--checkout", unsafe)
				} else {
					env[envVarFor[target]] = unsafe
				}
				invArgs = append(invArgs, "plan", "all")
				res := trampRunSh(t, root, env, nil, invArgs...)
				if res.ExitCode != 1 {
					t.Fatalf("unsafe %q exit = %d, want 1 (stderr=%q)", unsafe, res.ExitCode, res.Stderr)
				}
				if !strings.Contains(res.Stderr, "unsafe component") && !strings.Contains(res.Stderr, "absolute") {
					t.Fatalf("unsafe %q stderr = %q", unsafe, res.Stderr)
				}
				if got := infratest.ReadText(t, filepath.Join(tmpDir, "download-urls")); got != "" {
					t.Fatalf("unsafe %q downloaded %q", unsafe, got)
				}
				if _, err := os.Stat(filepath.Join(tmpDir, "never-created")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unsafe %q created never-created", unsafe)
				}
				if leftovers, _ := os.ReadDir(filepath.Join(tmpDir, "staging")); len(leftovers) != 0 {
					t.Fatalf("unsafe %q left staging files: %v", unsafe, leftovers)
				}
			}
			if target == "checkout" {
				res := trampRunSh(t, root, trampIsolateEnv(tmpDir, nil), nil,
					infratest.PosixPath(infratest.RepoPath(t, "install.sh")),
					"--checkout", "/"+filepath.ToSlash(root), "plan", "all")
				if res.ExitCode != 1 || !strings.Contains(res.Stderr, "unsafe component") {
					t.Fatalf("leading double slash checkout exit=%d stderr=%q", res.ExitCode, res.Stderr)
				}
			}
		})
	}
}

func TestHeavyTrampWindowsRefusesLinkedAncestorsBeforeResolution(t *testing.T) {
	trampRequireSh(t)
	trampRequireWindowsSimulation(t)
	cases := []struct {
		kind   string
		target string
	}{
		{"symlink", "checkout"},
		{"symlink", "cache"},
		{"reparse", "launcher"},
		{"reparse", "checkout"},
		{"reparse", "cache"},
	}
	for _, tc := range cases {
		t.Run(tc.kind+"/"+tc.target, func(t *testing.T) {
			tmpDir := t.TempDir()
			root, env, _ := trampWindowsBootstrap(t, tmpDir, "34404", true)
			linked := filepath.Join(tmpDir, "linked ancestor")
			if tc.kind == "symlink" {
				if err := os.Symlink(root, linked); err != nil {
					t.Fatalf("symlink: %v", err)
				}
			} else {
				infratest.CopyTree(t, root, linked)
				env["REPARSE_PATH"] = linked
			}
			launcher := filepath.Join(root, "install.sh")
			if tc.target == "launcher" {
				launcher = filepath.Join(linked, "install.sh")
			}
			args := []string{launcher}
			if tc.target == "checkout" {
				args = append(args, "--checkout", "W:"+linked)
			}
			if tc.target == "cache" {
				env["KEROACK_DOWNLOAD_CACHE"] = "W:" + filepath.Join(linked, "downloads")
			}
			args = append(args, "plan", "all")
			res := trampRunSh(t, root, env, nil, args...)
			if res.ExitCode != 1 {
				t.Fatalf("exit = %d, want 1 (stderr=%q)", res.ExitCode, res.Stderr)
			}
			if !strings.Contains(res.Stderr, "symbolic link") && !strings.Contains(res.Stderr, "reparse") {
				t.Fatalf("stderr = %q", res.Stderr)
			}
			if got := infratest.ReadText(t, filepath.Join(tmpDir, "download-urls")); got != "" {
				t.Fatalf("unexpected download: %q", got)
			}
			if _, err := os.Stat(filepath.Join(linked, "downloads")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("linked/downloads should not exist")
			}
		})
	}
}

func TestHeavyTrampWindowsZipFailuresNeverPromoteToolchain(t *testing.T) {
	trampRequireSh(t)
	trampRequireWindowsSimulation(t)
	wantDiag := map[string]string{
		"missing-go":    "holds no go/bin/go.exe",
		"linked-go":     "holds no go/bin/go.exe",
		"directory-go":  "holds no go/bin/go.exe",
		"missing-unzip": "unzip is required",
	}
	for _, failure := range []string{"missing-go", "missing-unzip", "linked-go", "directory-go"} {
		t.Run(failure, func(t *testing.T) {
			tmpDir := t.TempDir()
			root, env, digest := trampWindowsBootstrap(t, tmpDir, "34404", failure != "missing-go")
			switch failure {
			case "missing-unzip":
				env["PATH"] = trampIsolatedPosixToolPath(t, filepath.Join(tmpDir, "adapters"))
			case "linked-go", "directory-go":
				archive := filepath.Join(tmpDir, "fixture", "go.zip")
				if failure == "linked-go" {
					infratest.WriteZip(t, archive,
						infratest.ArchiveEntry{Name: "go/bin/real-go.exe", Content: trampFakeGo, Mode: 0o755},
						infratest.ArchiveEntry{Name: "go/bin/go.exe", Symlink: "real-go.exe", Mode: 0o777},
					)
				} else {
					infratest.WriteZip(t, archive,
						infratest.ArchiveEntry{Name: "go/bin/go.exe/", Dir: true, Mode: 0o755},
					)
				}
				digest = infratest.FileSHA256(t, archive)
				trampUpdateCatalogSHA256(t, root, digest)
			}
			res := trampRunSh(t, root, env, nil, filepath.Join(root, "install.sh"), "plan", "all")
			if res.ExitCode != 1 {
				t.Fatalf("exit = %d, want 1 (stderr=%q)", res.ExitCode, res.Stderr)
			}
			if !strings.Contains(res.Stderr, wantDiag[failure]) {
				t.Fatalf("stderr %q missing %q", res.Stderr, wantDiag[failure])
			}
			if err := filepath.WalkDir(tmpDir, func(p string, d os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.Name() == "go-"+digest {
					t.Fatalf("promoted go-%s at %s", digest, p)
				}
				return nil
			}); err != nil {
				t.Fatalf("walk %s: %v", tmpDir, err)
			}
			if trampBuilds(t, env) != 0 {
				t.Fatalf("builds = %d, want 0", trampBuilds(t, env))
			}
			if leftovers, _ := os.ReadDir(filepath.Join(tmpDir, "staging")); len(leftovers) != 0 {
				t.Fatalf("staging not empty: %v", leftovers)
			}
		})
	}
}

func TestHeavyTrampWindowsNativeFactsFailBeforeDownload(t *testing.T) {
	trampRequireSh(t)
	trampRequireWindowsSimulation(t)
	tmpDir := t.TempDir()
	root, env, _ := trampWindowsBootstrap(t, tmpDir, "34404", true)
	for _, overrides := range []map[string]string{
		{"KNOWN_LOCAL": ""},
		{"NATIVE_MACHINE": "0"},
		{"FACTS_FAIL": "1"},
	} {
		merged := infratest.MergeEnv(env, overrides)
		res := trampRunSh(t, root, merged, nil, filepath.Join(root, "install.sh"), "plan", "all")
		if res.ExitCode != 1 {
			t.Fatalf("overrides %v exit = %d, want 1", overrides, res.ExitCode)
		}
		if !strings.Contains(res.Stderr, "native Windows") && !strings.Contains(res.Stderr, "LocalApplicationData") {
			t.Fatalf("overrides %v stderr = %q", overrides, res.Stderr)
		}
		if got := infratest.ReadText(t, filepath.Join(tmpDir, "download-urls")); got != "" {
			t.Fatalf("overrides %v downloaded %q", overrides, got)
		}
	}
}

func TestHeavyTrampCheckoutBuildsEngineWithCatalogsGoAndRunsIt(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	archive := filepath.Join(tmpDir, "go.tar.gz")
	sha256 := trampWriteGoArchive(t, archive, "", true, "")
	root := filepath.Join(tmpDir, "checkout with spaces")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	trampSeedGo(t, env, archive, sha256)
	env["KEROACK_PROVISION_LAUNCHER"] = "powershell"
	env["LAUNCHER_CAPTURE"] = filepath.Join(tmpDir, "captured launcher")

	res := trampRunSh(t, root, env, nil,
		infratest.PosixPath(filepath.Join(root, "install.sh")),
		"install", "--root", "python=/root with spaces", "python", "3.14.7")
	if res.ExitCode != 0 {
		t.Fatalf("install.sh failed (%d): %s", res.ExitCode, res.Stderr)
	}
	wantCap := [][]byte{
		[]byte("--infra"), []byte(trampShPosix(root)),
		[]byte("install"), []byte("--root"), []byte("python=/root with spaces"),
		[]byte("python"), []byte("3.14.7"), []byte{},
	}
	if got := trampCaptured(t, env); !reflect.DeepEqual(got, wantCap) {
		t.Fatalf("captured = %q, want %q", got, wantCap)
	}
	if got := strings.TrimSpace(infratest.ReadText(t, filepath.Join(tmpDir, "captured launcher"))); got != trampLauncherKindForSh(t) {
		t.Fatalf("launcher = %q, want %q", got, trampLauncherKindForSh(t))
	}
	log := infratest.ReadText(t, env["GO_LOG"])
	cache := filepath.Join(env["XDG_CACHE_HOME"], "keroack")
	if built := trampGlobIn(t, filepath.Join(cache, "engine"), "*/keroack-provision"); len(built) != 1 {
		t.Fatalf("built engines = %v, want 1", built)
	}
	if !strings.Contains(log, "go build -trimpath -buildvcs=false -ldflags -s -w -buildid= -o ") {
		t.Fatalf("GO_LOG missing build flags:\n%s", log)
	}
	lines := trampSplitLines(log)
	if !strings.HasSuffix(lines[0], " ./provision/cmd/keroack-provision") {
		t.Fatalf("GO_LOG line 0 = %q", lines[0])
	}
	for _, setting := range []string{
		"CGO_ENABLED=0",
		"GOTOOLCHAIN=local",
		"GOWORK=off",
		"GOENV=off",
		"GOFLAGS=unset",
		"GOCACHE=" + trampShPosix(filepath.Join(cache, "go-build")),
		"GOMODCACHE=" + trampShPosix(filepath.Join(cache, "go-mod")),
		"PWD=" + trampShPosix(root),
	} {
		if !slices.Contains(lines, setting) {
			t.Fatalf("GO_LOG missing %q:\n%s", setting, log)
		}
	}
}

func TestHeavyTrampJobImageExistingUnusableEngineIsNotRebuilt(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions and symlink fixtures")
	}
	for _, kind := range []string{"non-executable", "directory", "symlink", "dangling-symlink"} {
		t.Run(kind, func(t *testing.T) {
			tmpDir := t.TempDir()
			archive := filepath.Join(tmpDir, "go.tar.gz")
			sha256 := trampWriteGoArchive(t, archive, "", true, "")
			root := filepath.Join(tmpDir, "checkout")
			trampWriteInfraCheckout(t, root, sha256, "", nil)
			env := trampBootstrapEnvironment(t, tmpDir)
			trampSeedGo(t, env, archive, sha256)
			launcher := infratest.PosixPath(filepath.Join(root, "install.sh"))

			built := trampRunSh(t, root, env, nil, launcher, "engine-path")
			if built.ExitCode != 0 {
				t.Fatalf("engine-path failed (%d): %s", built.ExitCode, built.Stderr)
			}
			engine := strings.TrimSpace(built.Stdout)
			if kind == "non-executable" {
				if err := os.Chmod(engine, 0o644); err != nil {
					t.Fatalf("chmod 0644: %v", err)
				}
			} else {
				moved := filepath.Join(filepath.Dir(engine), "moved-engine")
				if err := os.Rename(engine, moved); err != nil {
					t.Fatalf("rename: %v", err)
				}
				switch kind {
				case "directory":
					if err := os.MkdirAll(engine, 0o755); err != nil {
						t.Fatalf("mkdir: %v", err)
					}
				case "symlink":
					if err := os.Symlink(moved, engine); err != nil {
						t.Fatalf("symlink: %v", err)
					}
				case "dangling-symlink":
					if err := os.Symlink(filepath.Join(filepath.Dir(engine), "missing"), engine); err != nil {
						t.Fatalf("symlink: %v", err)
					}
				}
			}

			env["KEROACK_JOB_IMAGE_CATALOG"] = strings.Repeat("a", 64)
			res := trampRunSh(t, root, env, nil, launcher, "install", "go")
			wantDiag := "cached provision engine"
			if strings.HasSuffix(kind, "symlink") {
				wantDiag = "symbolic link"
			}
			if res.ExitCode != 1 || !strings.Contains(res.Stderr, wantDiag) {
				t.Fatalf("kind=%s exit=%d stderr=%q, want %q", kind, res.ExitCode, res.Stderr, wantDiag)
			}
			if trampBuilds(t, env) != 1 {
				t.Fatalf("builds = %d, want 1", trampBuilds(t, env))
			}
			if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("capture path should not exist")
			}
		})
	}
}

func TestHeavyTrampJobImageEngineBuildNoticeIsPhaseScoped(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	archive := filepath.Join(tmpDir, "go.tar.gz")
	goSrc := strings.Replace(trampFakeGo, "out=''", "test \"${FAIL_BUILD:-0}\" != 1 || exit 33\nout=''", 1)
	sha256 := trampWriteGoArchive(t, archive, "", true, goSrc)
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	trampSeedGo(t, env, archive, sha256)
	launcher := infratest.PosixPath(filepath.Join(root, "install.sh"))
	const notice = "::notice::provision engine built in this job: its image holds none for this key"

	ordinary := trampRunSh(t, root, env, nil, launcher, "install", "go")
	if ordinary.ExitCode != 0 || strings.Contains(ordinary.Stderr, notice) {
		t.Fatalf("ordinary exit=%d stderr=%q", ordinary.ExitCode, ordinary.Stderr)
	}

	env["KEROACK_JOB_IMAGE_CATALOG"] = strings.Repeat("a", 64)
	source := filepath.Join(root, "provision", "internal", "part", "part.go")
	infratest.WriteText(t, source, "package part\n// different engine key\n")
	built := trampRunSh(t, root, env, nil, launcher, "install", "go")
	if built.ExitCode != 0 || trampBuilds(t, env) != 2 {
		t.Fatalf("built exit=%d builds=%d stderr=%q", built.ExitCode, trampBuilds(t, env), built.Stderr)
	}
	noticeCount := 0
	for _, line := range trampSplitLines(built.Stderr) {
		if line == notice {
			noticeCount++
		}
	}
	if noticeCount != 1 {
		t.Fatalf("notice count = %d, want 1 in %q", noticeCount, built.Stderr)
	}

	reused := trampRunSh(t, root, env, nil, launcher, "install", "go")
	if reused.ExitCode != 0 || trampBuilds(t, env) != 2 || strings.Contains(reused.Stderr, notice) {
		t.Fatalf("reused exit=%d builds=%d stderr=%q", reused.ExitCode, trampBuilds(t, env), reused.Stderr)
	}

	infratest.WriteText(t, source, "package part\n// failing engine key\n")
	failEnv := infratest.MergeEnv(env, map[string]string{"FAIL_BUILD": "1"})
	failed := trampRunSh(t, root, failEnv, nil, launcher, "install", "go")
	if failed.ExitCode != 1 || trampBuilds(t, env) != 3 ||
		!strings.Contains(failed.Stderr, "could not build the provision engine") ||
		strings.Contains(failed.Stderr, notice) {
		t.Fatalf("failed exit=%d builds=%d stderr=%q", failed.ExitCode, trampBuilds(t, env), failed.Stderr)
	}
}

func TestHeavyTrampJobImageFailingExecutableEngineIsRunOnce(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	archive := filepath.Join(tmpDir, "go.tar.gz")
	sha256 := trampWriteGoArchive(t, archive, "", true, "")
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	trampSeedGo(t, env, archive, sha256)
	launcher := infratest.PosixPath(filepath.Join(root, "install.sh"))

	built := trampRunSh(t, root, env, nil, launcher, "engine-path")
	if built.ExitCode != 0 {
		t.Fatalf("engine-path failed: %s", built.Stderr)
	}
	engine := strings.TrimSpace(built.Stdout)
	infratest.WriteExecutable(t, engine, "#!/bin/sh\nprintf \"ran\\n\" >> \"$CAPTURE_PATH\"\nexit 43\n")
	env["KEROACK_JOB_IMAGE_CATALOG"] = strings.Repeat("a", 64)

	res := trampRunSh(t, root, env, nil, launcher, "install", "go")
	if res.ExitCode != 43 {
		t.Fatalf("exit = %d, want 43", res.ExitCode)
	}
	if got := trampSplitLines(infratest.ReadText(t, env["CAPTURE_PATH"])); !slices.Equal(got, []string{"ran"}) {
		t.Fatalf("capture = %v, want [ran]", got)
	}
	if trampBuilds(t, env) != 1 || strings.Contains(res.Stderr, "::notice::provision engine") {
		t.Fatalf("builds=%d stderr=%q", trampBuilds(t, env), res.Stderr)
	}
}

func TestHeavyTrampBuiltEngineServesUntilAnInputChanges(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	archive := filepath.Join(tmpDir, "go.tar.gz")
	sha256 := trampWriteGoArchive(t, archive, "", true, "")
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	trampSeedGo(t, env, archive, sha256)

	runOnce := func() int {
		res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
		if res.ExitCode != 0 {
			t.Fatalf("plan all failed (%d): %s", res.ExitCode, res.Stderr)
		}
		return trampBuilds(t, env)
	}
	if runOnce() != 1 || runOnce() != 1 {
		t.Fatalf("expected 1 build")
	}
	infratest.WriteText(t, filepath.Join(root, "provision", "internal", "part", "part_test.go"), "package part // changed\n")
	infratest.WriteText(t, filepath.Join(root, "provision", "internal", "part", "testdata", "case.txt"), "changed\n")
	if runOnce() != 1 {
		t.Fatalf("tests and their data should build nothing")
	}
	infratest.WriteText(t, filepath.Join(root, "provision", "internal", "part", "part.go"), "package part // changed\n")
	if runOnce() != 2 {
		t.Fatalf("expected 2 builds after part.go change")
	}
	infratest.WriteText(t, filepath.Join(root, "go.sum"), "example.test/dependency v1.0.0 h1:x\n")
	if runOnce() != 3 {
		t.Fatalf("expected 3 builds after go.sum change")
	}
}

func TestHeavyTrampEnginePathPrintsEngineCheckoutBuildsWithoutRunningIt(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	archive := filepath.Join(tmpDir, "go.tar.gz")
	sha256 := trampWriteGoArchive(t, archive, "", true, "")
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	trampSeedGo(t, env, archive, sha256)

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "engine-path")
	if res.ExitCode != 0 {
		t.Fatalf("engine-path failed (%d): %s", res.ExitCode, res.Stderr)
	}
	built := trampGlobIn(t, filepath.Join(env["XDG_CACHE_HOME"], "keroack", "engine"), "*/keroack-provision")
	if len(built) != 1 || res.Stdout != trampShPosix(built[0])+"\n" {
		t.Fatalf("stdout = %q, built = %v", res.Stdout, built)
	}
	if trampBuilds(t, env) != 1 {
		t.Fatalf("builds = %d, want 1", trampBuilds(t, env))
	}
	if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("engine should not have executed")
	}
	extra := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "engine-path", "x")
	if extra.ExitCode != 1 {
		t.Fatalf("engine-path x exit = %d, want 1", extra.ExitCode)
	}
}

func TestHeavyTrampEngineInfoReportsEnginesPathKeyPlatformToolchainAndInputs(t *testing.T) {
	trampRequireSh(t)
	cases := []struct {
		label string
		name  string
	}{
		{"unicode", "asset ünicode.txt"},
		{"backslash", `asset ünicode\path.txt`},
		{"newline", "asset ünicode\npath.txt"},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			if runtime.GOOS == "windows" && (strings.Contains(tc.name, `\`) || strings.Contains(tc.name, "\n")) {
				t.Skip("POSIX filenames containing backslash or newline")
			}
			tmpDir := t.TempDir()
			archive := filepath.Join(tmpDir, "go.tar.gz")
			sha256 := trampWriteGoArchive(t, archive, "", true, "")
			root := filepath.Join(tmpDir, "checkout ünicode with spaces")
			trampWriteInfraCheckout(t, root, sha256, "", nil)
			relative := "provision/internal/part/" + tc.name
			infratest.WriteText(t, filepath.Join(root, "provision", "internal", "part", tc.name), "embedded input\n")
			env := trampBootstrapEnvironment(t, tmpDir)
			if checksum, err := exec.LookPath("sha256sum"); err == nil {
				infratest.WriteStub(t, filepath.Join(tmpDir, "forbidden-bin"), "sha256sum",
					fmt.Sprintf("#!/bin/sh\nexec \"%s\" -b \"$@\"\n", trampShPosix(checksum)))
			}
			trampSeedGo(t, env, archive, sha256)

			res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "engine-info")
			if res.ExitCode != 0 {
				t.Fatalf("engine-info failed (%d): %s", res.ExitCode, res.Stderr)
			}
			built := trampGlobIn(t, filepath.Join(env["XDG_CACHE_HOME"], "keroack", "engine"), "*/keroack-provision")
			if len(built) != 1 {
				t.Fatalf("built = %v, want 1", built)
			}
			records := trampEngineInfoRecords(t, []byte(res.Stdout))
			want := []trampRecord{
				{"engine", trampShPosix(built[0])},
				{"key", filepath.Base(filepath.Dir(built[0]))},
				{"platform", trampPlatformForSh(t)},
				{"go", sha256},
				{"input", "go.mod"},
				{"input", "go.sum"},
				{"input", "provision/cmd/keroack-provision/main.go"},
				{"input", relative},
				{"input", "provision/internal/part/part.go"},
			}
			if !reflect.DeepEqual(records, want) {
				t.Fatalf("records =\n%#v\nwant\n%#v", records, want)
			}
			var reencoded bytes.Buffer
			for _, rec := range records {
				reencoded.WriteString(rec.tag)
				reencoded.WriteByte(0)
				reencoded.WriteString(rec.value)
				reencoded.WriteByte(0)
			}
			if reencoded.String() != res.Stdout {
				t.Fatalf("raw stream mismatch")
			}
			if trampBuilds(t, env) != 1 {
				t.Fatalf("builds = %d, want 1", trampBuilds(t, env))
			}
			if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("engine ran unexpectedly")
			}

			warm := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "engine-info")
			if warm.ExitCode != 0 || warm.Stdout != res.Stdout || trampBuilds(t, env) != 1 {
				t.Fatalf("warm mismatch: exit=%d builds=%d", warm.ExitCode, trampBuilds(t, env))
			}
			ep := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "engine-path")
			if ep.Stdout != trampShPosix(built[0])+"\n" || trampBuilds(t, env) != 1 {
				t.Fatalf("engine-path = %q builds=%d", ep.Stdout, trampBuilds(t, env))
			}
			if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("engine ran unexpectedly")
			}

			grammar := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "--help")
			if grammar.ExitCode != 0 ||
				!strings.Contains(grammar.Stdout, "engine-info (NUL tag/value pairs: engine, key, platform, go, repeated relative input)") ||
				trampBuilds(t, env) != 1 {
				t.Fatalf("help mismatch: exit=%d builds=%d", grammar.ExitCode, trampBuilds(t, env))
			}
		})
	}
}

func TestHeavyTrampEngineInfoIdentityFollowsInputsAndToolchainNotTestsOrLocation(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	archive := filepath.Join(tmpDir, "go.tar.gz")
	sha256 := trampWriteGoArchive(t, archive, "", true, "")
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	trampSeedGo(t, env, archive, sha256)

	query := func(checkout string) (map[string]string, []string) {
		res := trampRunSh(t, checkout, env, nil, infratest.PosixPath(filepath.Join(checkout, "install.sh")), "engine-info")
		if res.ExitCode != 0 {
			t.Fatalf("engine-info failed (%d): %s", res.ExitCode, res.Stderr)
		}
		head := map[string]string{}
		var inputs []string
		for _, rec := range trampEngineInfoRecords(t, []byte(res.Stdout)) {
			if rec.tag == "input" {
				inputs = append(inputs, rec.value)
			} else {
				head[rec.tag] = rec.value
			}
		}
		return head, inputs
	}

	cold, coldInputs := query(root)

	infratest.WriteText(t, filepath.Join(root, "provision", "internal", "part", "part_test.go"), "package part // changed\n")
	infratest.WriteText(t, filepath.Join(root, "provision", "internal", "part", "testdata", "case.txt"), "changed\n")
	excluded, excludedInputs := query(root)
	if !maps.Equal(excluded, cold) || !slices.Equal(excludedInputs, coldInputs) || trampBuilds(t, env) != 1 {
		t.Fatalf("tests changed identity: %v vs %v, builds=%d", excluded, cold, trampBuilds(t, env))
	}

	infratest.WriteText(t, filepath.Join(root, "provision", "internal", "part", "part.go"), "package part // changed\n")
	changed, changedInputs := query(root)
	if changed["key"] == cold["key"] || changed["engine"] == cold["engine"] ||
		filepath.Base(filepath.Dir(changed["engine"])) != changed["key"] ||
		!slices.Equal(changedInputs, coldInputs) || trampBuilds(t, env) != 2 {
		t.Fatalf("part.go change unexpected: %v", changed)
	}

	relocatedRoot := filepath.Join(tmpDir, "relocated with spaces")
	infratest.CopyTree(t, root, relocatedRoot)
	relocated, relocatedInputs := query(relocatedRoot)
	if !maps.Equal(relocated, changed) || !slices.Equal(relocatedInputs, changedInputs) || trampBuilds(t, env) != 2 {
		t.Fatalf("relocated changed identity: %v vs %v", relocated, changed)
	}

	otherArchive := filepath.Join(tmpDir, "other.tar.gz")
	otherSHA := trampWriteGoArchive(t, otherArchive, "", true, trampFakeGo+"# a second toolchain\n")
	trampUpdateCatalogSHA256(t, root, otherSHA)
	trampSeedGo(t, env, otherArchive, otherSHA)
	retooled, retooledInputs := query(root)
	if retooled["go"] != otherSHA || retooled["key"] == changed["key"] ||
		retooled["platform"] != changed["platform"] ||
		filepath.Base(filepath.Dir(retooled["engine"])) != retooled["key"] ||
		!slices.Equal(retooledInputs, changedInputs) || trampBuilds(t, env) != 3 {
		t.Fatalf("retooled unexpected: %v", retooled)
	}
}

func TestHeavyTrampEngineInfoRejectsExtraArgumentsBeforeBootstrapSideEffects(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	sha256 := trampWriteGoArchive(t, filepath.Join(tmpDir, "go.tar.gz"), "", true, "")
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "engine-info", "extra")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "engine-info does not take additional arguments") || res.Stdout != "" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}
	if trampBuilds(t, env) != 0 {
		t.Fatalf("builds = %d, want 0", trampBuilds(t, env))
	}
	if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("capture path exists")
	}
	if _, err := os.Stat(filepath.Join(env["XDG_CACHE_HOME"], "keroack")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("keroack cache dir created")
	}
}

func TestHeavyTrampEngineInfoFailsWithNothingOnStdoutWhenCheckoutLacksEngineInputs(t *testing.T) {
	trampRequireSh(t)
	for _, failure := range []string{"missing", "enumeration"} {
		t.Run(failure, func(t *testing.T) {
			tmpDir := t.TempDir()
			archive := filepath.Join(tmpDir, "go.tar.gz")
			sha256 := trampWriteGoArchive(t, archive, "", true, "")
			root := filepath.Join(tmpDir, "checkout")
			trampWriteInfraCheckout(t, root, sha256, "", nil)
			if failure == "missing" {
				if err := os.Remove(filepath.Join(root, "go.sum")); err != nil {
					t.Fatalf("remove go.sum: %v", err)
				}
			}
			env := trampBootstrapEnvironment(t, tmpDir)
			if failure == "enumeration" {
				infratest.WriteStub(t, filepath.Join(tmpDir, "forbidden-bin"), "find", "#!/bin/sh\nexit 1\n")
			}
			trampSeedGo(t, env, archive, sha256)

			res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "engine-info")
			wantDiag := "could not read engine inputs"
			if failure == "missing" {
				wantDiag = "lacks the engine's go.sum"
			}
			if res.ExitCode != 1 || !strings.Contains(res.Stderr, wantDiag) || res.Stdout != "" {
				t.Fatalf("exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
			}
			if trampBuilds(t, env) != 0 {
				t.Fatalf("builds = %d, want 0", trampBuilds(t, env))
			}
			if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("capture path exists")
			}
		})
	}
}

func TestHeavyTrampWindowsEngineInfoSeparatesIdentityByNativePlatform(t *testing.T) {
	trampRequireSh(t)
	trampRequireWindowsSimulation(t)
	tmpDir := t.TempDir()
	shared := filepath.Join(tmpDir, "shared engines")
	identities := map[string]map[string]string{}
	for _, tc := range []struct {
		machine  string
		platform string
	}{
		{"34404", "windows-x64"},
		{"43620", "windows-arm64"},
	} {
		base := filepath.Join(tmpDir, "windows "+tc.machine)
		root, env, digest := trampWindowsBootstrap(t, base, tc.machine, true)
		env["KEROACK_ENGINE_CACHE"] = "W:" + shared

		res := trampRunSh(t, root, env, nil, filepath.Join(root, "install.sh"), "engine-info")
		if res.ExitCode != 0 {
			t.Fatalf("engine-info failed (%d): %s", res.ExitCode, res.Stderr)
		}
		records := trampEngineInfoRecords(t, []byte(res.Stdout))
		if len(records) < 4 {
			t.Fatalf("too few records: %#v", records)
		}
		var headTags []string
		head := map[string]string{}
		for _, rec := range records[:4] {
			headTags = append(headTags, rec.tag)
			head[rec.tag] = rec.value
		}
		if !slices.Equal(headTags, []string{"engine", "key", "platform", "go"}) {
			t.Fatalf("head tags = %v", headTags)
		}
		var inputs []string
		for _, rec := range records[4:] {
			if rec.tag != "input" {
				t.Fatalf("unexpected tag %q", rec.tag)
			}
			inputs = append(inputs, rec.value)
		}
		if head["platform"] != tc.platform || head["go"] != digest {
			t.Fatalf("head = %v, want platform=%s go=%s", head, tc.platform, digest)
		}
		if info, err := os.Stat(head["engine"]); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("engine %s not regular file", head["engine"])
		}
		if filepath.Base(filepath.Dir(head["engine"])) != head["key"] {
			t.Fatalf("engine parent != key: %v", head)
		}
		wantInputs := []string{"go.mod", "go.sum", "provision/cmd/keroack-provision/main.go", "provision/internal/part/part.go"}
		if !slices.Equal(inputs, wantInputs) {
			t.Fatalf("inputs = %v, want %v", inputs, wantInputs)
		}

		warm := trampRunSh(t, root, env, nil, filepath.Join(root, "install.sh"), "engine-info")
		if warm.ExitCode != 0 || warm.Stdout != res.Stdout || trampBuilds(t, env) != 1 {
			t.Fatalf("warm mismatch: exit=%d builds=%d", warm.ExitCode, trampBuilds(t, env))
		}
		identities[tc.platform] = head
	}
	if identities["windows-x64"]["go"] != identities["windows-arm64"]["go"] {
		t.Fatalf("go digests differ")
	}
	if identities["windows-x64"]["key"] == identities["windows-arm64"]["key"] {
		t.Fatalf("x64 and arm64 keys should differ")
	}
	keys := map[string]struct{}{}
	for _, head := range identities {
		keys[head["key"]] = struct{}{}
	}
	onDisk := map[string]struct{}{}
	for _, p := range trampGlobIn(t, shared, "*/keroack-provision.exe") {
		onDisk[filepath.Base(filepath.Dir(p))] = struct{}{}
	}
	if !reflect.DeepEqual(keys, onDisk) {
		t.Fatalf("keys = %v, onDisk = %v", keys, onDisk)
	}
}

func TestHeavyTrampEnginesLiveWhereKeroackEngineCacheNamesWhateverTheHome(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	archive := filepath.Join(tmpDir, "go.tar.gz")
	sha256 := trampWriteGoArchive(t, archive, "", true, "")
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	trampSeedGo(t, env, archive, sha256)
	env["KEROACK_ENGINE_CACHE"] = filepath.Join(tmpDir, "engines")
	if res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all"); res.ExitCode != 0 {
		t.Fatalf("first plan failed: %s", res.Stderr)
	}
	otherHome := filepath.Join(tmpDir, "other home")
	if err := os.MkdirAll(otherHome, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", otherHome, err)
	}
	env["HOME"] = otherHome
	env["XDG_CACHE_HOME"] = filepath.Join(otherHome, "cache")

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
	if res.ExitCode != 0 {
		t.Fatalf("second plan failed: %s", res.Stderr)
	}
	if trampBuilds(t, env) != 1 {
		t.Fatalf("builds = %d, want 1", trampBuilds(t, env))
	}
	if len(trampGlobIn(t, filepath.Join(tmpDir, "engines"), "*/keroack-provision")) != 1 {
		t.Fatalf("expected 1 engine in engines dir")
	}
	if _, err := os.Stat(filepath.Join(otherHome, "cache")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("otherHome/cache should not exist")
	}
}

func TestHeavyTrampBuildRetiresSupersededGoAndWhereNoTmpfilesRunsOtherEngines(t *testing.T) {
	trampRequireSh(t)
	trampRequireWindowsSimulation(t)
	for _, plat := range []string{"linux", "macos", "windows"} {
		t.Run(plat, func(t *testing.T) {
			tmpDir := t.TempDir()
			var root string
			var env map[string]string
			switch plat {
			case "windows":
				root, env, _ = trampWindowsBootstrap(t, tmpDir, "34404", true)
			case "macos":
				root, env = trampMacosBootstrap(t, tmpDir)
			case "linux":
				archive := filepath.Join(tmpDir, "go.tar.gz")
				sha256 := trampWriteGoArchive(t, archive, "", true, "")
				root = filepath.Join(tmpDir, "checkout")
				trampWriteInfraCheckout(t, root, sha256, "", nil)
				env = trampBootstrapEnvironment(t, tmpDir)
				trampSeedGo(t, env, archive, sha256)
			}
			engines := filepath.Join(tmpDir, "engines")
			prefix := ""
			if plat == "windows" {
				prefix = "W:"
			}
			env["KEROACK_ENGINE_CACHE"] = prefix + engines
			otherEngine := filepath.Join(engines, strings.Repeat("e", 64), "keroack-provision")
			supersededGo := filepath.Join(engines, "go-"+strings.Repeat("f", 64), "go", "bin", "go")
			monthAgo := time.Now().Add(-30 * 24 * time.Hour)
			for _, p := range []string{otherEngine, supersededGo} {
				infratest.WriteFile(t, p, nil, 0o644)
				for curr := p; ; curr = filepath.Dir(curr) {
					if err := os.Chtimes(curr, monthAgo, monthAgo); err != nil {
						t.Fatalf("chtimes %s: %v", curr, err)
					}
					if curr == engines {
						break
					}
				}
			}

			res := trampRunSh(t, root, env, nil, filepath.Join(root, "install.sh"), "plan", "all")
			if res.ExitCode != 0 {
				t.Fatalf("plan failed (%d): %s", res.ExitCode, res.Stderr)
			}
			if trampBuilds(t, env) != 1 {
				t.Fatalf("builds = %d, want 1", trampBuilds(t, env))
			}
			_, err := os.Stat(otherEngine)
			otherExists := err == nil
			if otherExists != (plat == "linux") {
				t.Fatalf("plat=%s otherEngine exists=%v, want %v", plat, otherExists, plat == "linux")
			}
			supersededRoot := filepath.Join(engines, "go-"+strings.Repeat("f", 64))
			if _, err := os.Stat(supersededRoot); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("superseded go dir %s still exists", supersededRoot)
			}
		})
	}
}

func TestHeavyTrampCachePlacementHoldsEngineItsGoAndTheirCaches(t *testing.T) {
	trampRequireSh(t)
	trampRequireLinuxLayers(t)
	for _, families := range []string{"beneath the root", "placed apart", "named verbatim"} {
		t.Run(families, func(t *testing.T) {
			tmpDir := t.TempDir()
			root, env, staging, _ := trampDownloading(t, tmpDir, trampDownloadOpts{})
			delete(env, "XDG_CACHE_HOME")
			delete(env, "KEROACK_DOWNLOAD_CACHE")

			placed := filepath.Join(tmpDir, "placed root")
			if families == "named verbatim" {
				placed = filepath.Join(tmpDir, `root #"' \`)
			}
			goCaches := placed
			switch families {
			case "placed apart":
				goCaches = filepath.Join(tmpDir, "apart")
			case "named verbatim":
				goCaches = filepath.Join(tmpDir, "go =x")
			}
			enginesBase := placed
			if families == "placed apart" {
				enginesBase = filepath.Join(tmpDir, "apart")
			}
			engines := filepath.Join(enginesBase, "engine")
			home := env["HOME"]
			trampPlace(t, filepath.Join(home, filepath.FromSlash(trampPlacementRel)), map[string]string{
				"KEROACK_CACHE_ROOT":           placed,
				"KEROACK_CACHE_DOWNLOADS_PATH": filepath.Join(placed, "infra"),
				"KEROACK_CACHE_GO_MOD_PATH":    filepath.Join(goCaches, "go-mod"),
				"KEROACK_CACHE_GO_BUILD_PATH":  filepath.Join(goCaches, "go-build"),
				"KEROACK_ENGINE_CACHE":         engines,
			})
			env["DOWNLOAD_CACHE_CAPTURE"] = filepath.Join(tmpDir, "engine download cache")

			for range 2 {
				res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
				if res.ExitCode != 0 {
					t.Fatalf("plan failed (%d): %s", res.ExitCode, res.Stderr)
				}
			}
			if _, err := os.Stat(filepath.Join(home, ".cache")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("home/.cache should not exist")
			}
			if trampBuilds(t, env) != 1 {
				t.Fatalf("builds = %d, want 1", trampBuilds(t, env))
			}
			if len(trampGlobIn(t, engines, "*/keroack-provision")) != 1 {
				t.Fatalf("expected 1 engine in %s", engines)
			}
			if len(trampGlobIn(t, engines, "go-*/go/bin/go")) != 1 {
				t.Fatalf("expected 1 go binary in %s", engines)
			}
			if len(trampGlobIn(t, filepath.Join(placed, "infra"), fmt.Sprintf("go-%s-*", trampPlatformForSh(t)))) != 1 {
				t.Fatalf("expected 1 go archive in %s/infra", placed)
			}
			logLines := trampSplitLines(infratest.ReadText(t, env["GO_LOG"]))
			if !slices.Contains(logLines, "GOCACHE="+filepath.Join(goCaches, "go-build")) {
				t.Fatalf("GO_LOG missing GOCACHE: %v", logLines)
			}
			if !slices.Contains(logLines, "GOMODCACHE="+filepath.Join(goCaches, "go-mod")) {
				t.Fatalf("GO_LOG missing GOMODCACHE: %v", logLines)
			}
			if got := infratest.ReadText(t, filepath.Join(tmpDir, "engine download cache")); got != "unset\n" {
				t.Fatalf("engine download cache = %q, want unset\\n", got)
			}
			if leftovers, _ := os.ReadDir(staging); len(leftovers) != 0 {
				t.Fatalf("staging not empty: %v", leftovers)
			}
		})
	}
}

func TestHeavyTrampExportedRootSetsAsidePlacementForAnotherRoot(t *testing.T) {
	trampRequireSh(t)
	trampRequireLinuxLayers(t)
	cases := []struct {
		id         string
		placedRoot string
		chosen     string
		goBuild    string
	}{
		{"the placement's own root", "{tmp}/exported", "exported", "{tmp}/apart go"},
		{"another root", "{tmp}/placed", "exported", "{tmp}/exported/go-build"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			tmpDir := t.TempDir()
			root, env := trampPlacementCheckout(t, tmpDir)
			placed := strings.ReplaceAll(tc.placedRoot, "{tmp}", tmpDir)
			trampPlace(t, filepath.Join(tmpDir, "home", filepath.FromSlash(trampPlacementRel)), map[string]string{
				"KEROACK_CACHE_ROOT":          placed,
				"KEROACK_CACHE_GO_BUILD_PATH": filepath.Join(tmpDir, "apart go"),
				"KEROACK_ENGINE_CACHE":        filepath.Join(placed, "engine"),
			})
			env["KEROACK_CACHE_ROOT"] = filepath.Join(tmpDir, "exported")

			res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "engine-path")
			if res.ExitCode != 0 {
				t.Fatalf("engine-path failed (%d): %s", res.ExitCode, res.Stderr)
			}
			engineRoot := filepath.Dir(filepath.Dir(filepath.Dir(strings.TrimSpace(res.Stdout))))
			if engineRoot != filepath.Join(tmpDir, tc.chosen) {
				t.Fatalf("engine root = %q, want %q", engineRoot, filepath.Join(tmpDir, tc.chosen))
			}
			logLines := trampSplitLines(infratest.ReadText(t, env["GO_LOG"]))
			wantGoCache := "GOCACHE=" + strings.ReplaceAll(tc.goBuild, "{tmp}", tmpDir)
			if !slices.Contains(logLines, wantGoCache) {
				t.Fatalf("GO_LOG missing %q: %v", wantGoCache, logLines)
			}
		})
	}
}

func TestHeavyTrampEachPlatformReadsItsOwnCachePlacement(t *testing.T) {
	trampRequireSh(t)
	trampRequireWindowsSimulation(t)
	for _, plat := range []string{"macos", "windows"} {
		t.Run(plat, func(t *testing.T) {
			tmpDir := t.TempDir()
			placed := filepath.Join(tmpDir, "placed")
			var root, dir, spelling string
			var env map[string]string
			if plat == "macos" {
				root, env = trampMacosBootstrap(t, tmpDir)
				dir = filepath.Join(env["HOME"], "Library", "Application Support", "xyz.keroack.infra")
				spelling = placed
			} else {
				root, env, _ = trampWindowsBootstrap(t, tmpDir, "34404", true)
				dir = filepath.Join(tmpDir, "Known Földers", "Local", "Keroack", "State")
				spelling = strings.ReplaceAll("W:"+placed, "/", "\\")
			}
			trampPlace(t, filepath.Join(dir, "cache-placement.env"), map[string]string{"KEROACK_CACHE_ROOT": spelling})
			res := trampRunSh(t, root, env, nil, filepath.Join(root, "install.sh"), "plan", "all")
			if res.ExitCode != 0 {
				t.Fatalf("plan failed (%d): %s", res.ExitCode, res.Stderr)
			}
			if len(trampGlobIn(t, filepath.Join(placed, "engine"), "*/keroack-provision*")) != 1 {
				t.Fatalf("expected 1 engine under %s/engine", placed)
			}
		})
	}
}

func TestHeavyTrampDownloadsArePlacementsElseVariablesElseRootsInfra(t *testing.T) {
	trampRequireSh(t)
	trampRequireLinuxLayers(t)
	cases := []struct {
		id         string
		placement  bool
		variables  map[string]string
		downloads  string
		engineSees string
	}{
		{"neither", false, nil, "{tmp}/home/cache/keroack/infra", ""},
		{"KEROACK_CACHE_ROOT", false, map[string]string{"KEROACK_CACHE_ROOT": "{tmp}/root"}, "{tmp}/root/infra", ""},
		{"KEROACK_DOWNLOAD_CACHE", false, map[string]string{"KEROACK_DOWNLOAD_CACHE": "{tmp}/named"}, "{tmp}/named", ""},
		{"a placement", true, nil, "{tmp}/placed", "unset"},
		{"a placement and KEROACK_DOWNLOAD_CACHE", true, map[string]string{"KEROACK_DOWNLOAD_CACHE": "{tmp}/named"}, "{tmp}/placed", "{tmp}/named"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			tmpDir := t.TempDir()
			root, env, _, _ := trampDownloading(t, tmpDir, trampDownloadOpts{})
			delete(env, "KEROACK_DOWNLOAD_CACHE")
			if tc.placement {
				trampPlace(t, filepath.Join(tmpDir, "home", filepath.FromSlash(trampPlacementRel)), map[string]string{
					"KEROACK_CACHE_DOWNLOADS_PATH": filepath.Join(tmpDir, "placed"),
				})
			}
			for k, v := range tc.variables {
				env[k] = strings.ReplaceAll(v, "{tmp}", tmpDir)
			}
			env["DOWNLOAD_CACHE_CAPTURE"] = filepath.Join(tmpDir, "engine download cache")

			res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
			if res.ExitCode != 0 {
				t.Fatalf("plan failed (%d): %s", res.ExitCode, res.Stderr)
			}
			expected := strings.ReplaceAll(tc.downloads, "{tmp}", tmpDir)
			if len(trampGlobIn(t, expected, fmt.Sprintf("go-%s-*", trampPlatformForSh(t)))) != 1 {
				t.Fatalf("expected 1 go archive in %s", expected)
			}
			seen := expected
			if tc.engineSees != "" {
				seen = strings.ReplaceAll(tc.engineSees, "{tmp}", tmpDir)
			}
			if got := infratest.ReadText(t, filepath.Join(tmpDir, "engine download cache")); got != seen+"\n" {
				t.Fatalf("engine download cache = %q, want %q", got, seen+"\n")
			}
		})
	}
}

func TestHeavyTrampOnMacosAndWindowsDownloadsAreRootsInfra(t *testing.T) {
	trampRequireSh(t)
	trampRequireWindowsSimulation(t)
	for _, plat := range []string{"macos", "windows"} {
		t.Run(plat, func(t *testing.T) {
			tmpDir := t.TempDir()
			configured := filepath.Join(tmpDir, "configured")
			downloads := filepath.Join(configured, "infra")
			var root, spelling, engineSpelling string
			var env map[string]string
			if plat == "macos" {
				root, env = trampMacosBootstrap(t, tmpDir)
				spelling = configured
				engineSpelling = downloads
				if err := os.MkdirAll(downloads, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", downloads, err)
				}
				oldDownloads := env["KEROACK_DOWNLOAD_CACHE"]
				delete(env, "KEROACK_DOWNLOAD_CACHE")
				for _, arch := range trampGlobIn(t, oldDownloads, "go-*") {
					if err := os.Rename(arch, filepath.Join(downloads, filepath.Base(arch))); err != nil {
						t.Fatalf("rename %s: %v", arch, err)
					}
				}
			} else {
				root, env, _ = trampWindowsBootstrap(t, tmpDir, "34404", true)
				delete(env, "KEROACK_DOWNLOAD_CACHE")
				spelling = strings.ReplaceAll("W:"+configured, "/", "\\")
				engineSpelling = "W:" + downloads
			}
			env["KEROACK_CACHE_ROOT"] = spelling
			env["DOWNLOAD_CACHE_CAPTURE"] = filepath.Join(tmpDir, "engine download cache")

			res := trampRunSh(t, root, env, nil, filepath.Join(root, "install.sh"), "plan", "all")
			if res.ExitCode != 0 {
				t.Fatalf("plan failed (%d): %s", res.ExitCode, res.Stderr)
			}
			if len(trampGlobIn(t, downloads, "go-*")) != 1 {
				t.Fatalf("expected 1 go archive in %s", downloads)
			}
			if got := infratest.ReadText(t, filepath.Join(tmpDir, "engine download cache")); got != engineSpelling+"\n" {
				t.Fatalf("engine download cache = %q, want %q", got, engineSpelling+"\n")
			}
		})
	}
}

func TestHeavyTrampCopyOfInputsElsewhereRunsSameBuild(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	archive := filepath.Join(tmpDir, "go.tar.gz")
	sha256 := trampWriteGoArchive(t, archive, "", true, "")
	first := filepath.Join(tmpDir, "first")
	trampWriteInfraCheckout(t, first, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	trampSeedGo(t, env, archive, sha256)
	if res := trampRunSh(t, first, env, nil, infratest.PosixPath(filepath.Join(first, "install.sh")), "plan", "all"); res.ExitCode != 0 {
		t.Fatalf("first plan failed: %s", res.Stderr)
	}
	second := filepath.Join(tmpDir, "second")
	infratest.CopyTree(t, first, second)

	res := trampRunSh(t, second, env, nil, infratest.PosixPath(filepath.Join(second, "install.sh")), "plan", "all")
	if res.ExitCode != 0 {
		t.Fatalf("second plan failed: %s", res.Stderr)
	}
	if trampBuilds(t, env) != 1 {
		t.Fatalf("builds = %d, want 1", trampBuilds(t, env))
	}
	gotCap := trampCaptured(t, env)
	if len(gotCap) < 2 || string(gotCap[0]) != "--infra" || string(gotCap[1]) != trampShPosix(second) {
		t.Fatalf("captured[:2] = %q", gotCap[:min(2, len(gotCap))])
	}
}

func TestHeavyTrampGoIsDownloadedVerifiedAndKeptWhereEngineKeepsArchives(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("Git Bash keeps mingw curl ahead of PATH stubs")
	}
	tmpDir := t.TempDir()
	fixture := filepath.Join(tmpDir, "fixture")
	archive := filepath.Join(fixture, "go.tar.gz")
	sha256 := trampWriteGoArchive(t, archive, "", true, "")
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	downloader := filepath.Join(tmpDir, "downloader-bin")
	logPath := filepath.Join(tmpDir, "curl.log")
	trampWriteFixtureCurl(t, downloader, fixture, logPath)
	env["PATH"] = downloader + string(os.PathListSeparator) + env["PATH"]
	env["CURL_LOG"] = logPath
	env["CURL_FIXTURE"] = fixture

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
	if res.ExitCode != 0 {
		t.Fatalf("plan failed (%d): %s", res.ExitCode, res.Stderr)
	}
	if got := infratest.ReadText(t, logPath); got != "https://go.example.test/go.tar.gz\n" {
		t.Fatalf("curl.log = %q", got)
	}
	cached := filepath.Join(env["KEROACK_DOWNLOAD_CACHE"], fmt.Sprintf("go-%s-%s", trampPlatformForSh(t), sha256))
	wantBytes, _ := os.ReadFile(archive)
	gotBytes, err := os.ReadFile(cached)
	if err != nil || !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("cached bytes mismatch: err=%v", err)
	}
	if trampBuilds(t, env) != 1 {
		t.Fatalf("builds = %d, want 1", trampBuilds(t, env))
	}
}

func TestHeavyTrampCorruptCachedGoArchiveIsReplacedOnce(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("Git Bash keeps mingw curl ahead of PATH stubs")
	}
	for _, fresh := range []string{"correct", "wrong-digest", "download-failure"} {
		t.Run(fresh, func(t *testing.T) {
			tmpDir := t.TempDir()
			fixture := filepath.Join(tmpDir, "fixture")
			archive := filepath.Join(fixture, "go.tar.gz")
			sha256 := trampWriteGoArchive(t, archive, "", true, "")
			expected, _ := os.ReadFile(archive)
			sz := int64(len(expected))
			root := filepath.Join(tmpDir, "checkout")
			trampWriteInfraCheckout(t, root, sha256, "", &sz)
			env := trampBootstrapEnvironment(t, tmpDir)
			cached := trampSeedGo(t, env, archive, sha256)
			infratest.WriteFile(t, cached, []byte("corrupt cached archive"), 0o644)
			if fresh == "wrong-digest" {
				infratest.WriteFile(t, archive, []byte("wrong fresh archive"), 0o644)
			}
			downloader := filepath.Join(tmpDir, "downloader-bin")
			logPath := filepath.Join(tmpDir, "curl.log")
			trampWriteFixtureCurl(t, downloader, fixture, logPath)
			env["PATH"] = downloader + string(os.PathListSeparator) + env["PATH"]
			env["CURL_LOG"] = logPath
			env["CURL_FIXTURE"] = fixture
			if fresh == "download-failure" {
				env["CURL_STATUS"] = "22"
			} else {
				env["CURL_STATUS"] = "0"
			}

			res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
			wantWarn := fmt.Sprintf("cached Go archive failed SHA-256 verification: %s; downloading once", cached)
			if !strings.Contains(res.Stderr, wantWarn) {
				t.Fatalf("stderr %q missing %q", res.Stderr, wantWarn)
			}
			if got := trampSplitLines(infratest.ReadText(t, logPath)); !slices.Equal(got, []string{"https://go.example.test/go.tar.gz"}) {
				t.Fatalf("curl.log = %v", got)
			}
			if fresh == "correct" {
				if res.ExitCode != 0 {
					t.Fatalf("exit = %d, stderr=%q", res.ExitCode, res.Stderr)
				}
				if got, _ := os.ReadFile(cached); !bytes.Equal(got, expected) {
					t.Fatalf("cached bytes not restored")
				}
				if trampBuilds(t, env) != 1 {
					t.Fatalf("builds = %d, want 1", trampBuilds(t, env))
				}
				wantCap := [][]byte{[]byte("--infra"), []byte(trampShPosix(root)), []byte("plan"), []byte("all"), []byte{}}
				if got := trampCaptured(t, env); !reflect.DeepEqual(got, wantCap) {
					t.Fatalf("captured = %q", got)
				}
			} else {
				if res.ExitCode == 0 {
					t.Fatalf("expected failure for %s", fresh)
				}
				diag := "downloaded Go archive failed SHA-256 verification:"
				if fresh == "download-failure" {
					diag = "could not download:"
				}
				if !strings.Contains(res.Stderr, diag+" https://go.example.test/go.tar.gz") {
					t.Fatalf("stderr %q missing %q", res.Stderr, diag)
				}
				if got, _ := os.ReadFile(cached); string(got) != "corrupt cached archive" {
					t.Fatalf("cached was overwritten on failure")
				}
				if trampBuilds(t, env) != 0 {
					t.Fatalf("builds = %d, want 0", trampBuilds(t, env))
				}
				if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("capture path exists")
				}
			}
		})
	}
}

func TestHeavyTrampGoExtractionUsesPrivateVerifiedArchive(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("Git Bash keeps checksum tools ahead of PATH stubs")
	}
	realSha256, err := exec.LookPath("sha256sum")
	if err != nil {
		t.Skip("sha256sum is unavailable")
	}
	cases := []struct {
		name     string
		trailing []byte
	}{
		{"exact", nil},
		{"trailing", []byte("bytes outside the catalog bound")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			archive := filepath.Join(tmpDir, "go.tar.gz")
			sha256 := trampWriteGoArchive(t, archive, "", true, "")
			info, err := os.Stat(archive)
			if err != nil {
				t.Fatalf("stat archive: %v", err)
			}
			sz := info.Size()
			root := filepath.Join(tmpDir, "checkout")
			trampWriteInfraCheckout(t, root, sha256, "", &sz)
			env := trampBootstrapEnvironment(t, tmpDir)
			cached := trampSeedGo(t, env, archive, sha256)
			if len(tc.trailing) > 0 {
				f, err := os.OpenFile(cached, os.O_APPEND|os.O_WRONLY, 0o644)
				if err != nil {
					t.Fatalf("open cached: %v", err)
				}
				_, _ = f.Write(tc.trailing)
				_ = f.Close()
			}
			replacement := filepath.Join(tmpDir, "replacement.tar.gz")
			trampWriteGoArchive(t, replacement, "", true, strings.Replace(trampFakeGo, "printf 'go %s", "printf 'replacement %s", 1))
			replacementBytes, _ := os.ReadFile(replacement)
			barrier := filepath.Join(tmpDir, "verification-barrier")
			checksumDir := filepath.Join(tmpDir, "checksums")
			bash := infratest.RequireBash(t)
			stubScript := fmt.Sprintf(`#!%s
set -euo pipefail
tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT
cat > "$tmp"
digest="$(%s < "$tmp" | awk '{print $1}')"
if [[ "$digest" == %s && ! -e %s ]]; then
  mv -f %s %s
  wc -c < "$tmp" | tr -d '[:space:]' > %s
fi
printf '%%s  -\n' "$digest"
`, bash, infratest.ShellQuote(realSha256), infratest.ShellQuote(sha256),
				infratest.ShellQuote(barrier), infratest.ShellQuote(replacement),
				infratest.ShellQuote(cached), infratest.ShellQuote(barrier))
			infratest.WriteStub(t, checksumDir, "sha256sum", stubScript)
			env["PATH"] = checksumDir + string(os.PathListSeparator) + env["PATH"]

			res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
			if res.ExitCode != 0 {
				t.Fatalf("plan failed (%d): %s", res.ExitCode, res.Stderr)
			}
			if _, err := os.Stat(barrier); err != nil {
				t.Fatalf("the cache replacement must happen after hashing the selected archive")
			}
			gotLen, err := strconv.ParseInt(strings.TrimSpace(infratest.ReadText(t, barrier)), 10, 64)
			if err != nil || gotLen != sz {
				t.Fatalf("hashed size = %d, want %d", gotLen, sz)
			}
			if got, _ := os.ReadFile(cached); !bytes.Equal(got, replacementBytes) {
				t.Fatalf("cached was not replaced")
			}
			if trampBuilds(t, env) != 1 {
				t.Fatalf("extraction consumed the replacement shared pathname (builds=%d)", trampBuilds(t, env))
			}
			gotCap := trampCaptured(t, env)
			tail := gotCap[len(gotCap)-3:]
			if !reflect.DeepEqual(tail, [][]byte{[]byte("plan"), []byte("all"), []byte{}}) {
				t.Fatalf("captured tail = %q", tail)
			}
		})
	}
}

func TestHeavyTrampGoCachePublicationNeverFollowsStagingSymlink(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("Git Bash keeps mingw curl ahead of PATH stubs")
	}
	tmpDir := t.TempDir()
	archive := filepath.Join(tmpDir, "fixture", "go.tar.gz")
	sha256 := trampWriteGoArchive(t, archive, "", true, "")
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	downloads := env["KEROACK_DOWNLOAD_CACHE"]
	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", downloads, err)
	}
	victim := filepath.Join(tmpDir, "unrelated")
	infratest.WriteFile(t, victim, []byte("must survive"), 0o644)
	downloader := filepath.Join(tmpDir, "downloader-bin")
	logPath := filepath.Join(tmpDir, "curl.log")
	trampWriteFixtureCurl(t, downloader, filepath.Dir(archive), logPath)
	curlPath := filepath.Join(downloader, "curl")
	stage := filepath.Join(downloads, fmt.Sprintf("go-%s-%s.keroack-", trampPlatformForSh(t), sha256))
	infratest.WriteExecutable(t, curlPath, strings.Replace(
		infratest.ReadText(t, curlPath),
		"set -eu\n",
		fmt.Sprintf("set -eu\nln -s \"%s\" \"%s$PPID\"\n", victim, stage),
		1,
	))
	env["PATH"] = downloader + string(os.PathListSeparator) + env["PATH"]
	env["CURL_LOG"] = logPath
	env["CURL_FIXTURE"] = filepath.Dir(archive)

	_ = trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
	if len(trampGlobIn(t, downloads, "*.keroack-*")) == 0 && len(trampGlobIn(t, downloads, "go-*")) == 0 {
		t.Fatalf("the staging collision must occur")
	}
	if got, _ := os.ReadFile(victim); string(got) != "must survive" {
		t.Fatalf("victim corrupted: %q", string(got))
	}
}

func TestHeavyTrampGoCachePublicationReplacesStagingObjectByRename(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("Git Bash keeps mingw curl ahead of PATH stubs")
	}
	mkfifo, mkfifoErr := exec.LookPath("mkfifo")
	for _, stagingKind := range []string{"fifo", "fifo link", "regular link", "dangling link"} {
		t.Run(stagingKind, func(t *testing.T) {
			if (stagingKind == "fifo" || stagingKind == "fifo link") && mkfifoErr != nil {
				t.Skip("mkfifo is unavailable")
			}
			tmpDir := t.TempDir()
			archive := filepath.Join(tmpDir, "fixture", "go.tar.gz")
			sha256 := trampWriteGoArchive(t, archive, "", true, "")
			expected, _ := os.ReadFile(archive)
			root := filepath.Join(tmpDir, "checkout")
			trampWriteInfraCheckout(t, root, sha256, "", nil)
			env := trampBootstrapEnvironment(t, tmpDir)
			downloads := env["KEROACK_DOWNLOAD_CACHE"]
			if err := os.MkdirAll(downloads, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", downloads, err)
			}
			victim := filepath.Join(tmpDir, "unrelated")
			infratest.WriteFile(t, victim, []byte("must survive"), 0o644)
			fifo := filepath.Join(tmpDir, "unrelated-fifo")
			dangling := filepath.Join(tmpDir, "absent-victim")
			if stagingKind == "fifo link" {
				infratest.RunCmd(t, infratest.CmdOptions{Dir: tmpDir}, mkfifo, fifo)
			}
			downloader := filepath.Join(tmpDir, "downloader-bin")
			logPath := filepath.Join(tmpDir, "curl.log")
			trampWriteFixtureCurl(t, downloader, filepath.Dir(archive), logPath)
			marker := filepath.Join(tmpDir, "staging-collision")
			cached := filepath.Join(downloads, fmt.Sprintf("go-%s-%s", trampPlatformForSh(t), sha256))
			var cmdLine string
			switch stagingKind {
			case "fifo":
				cmdLine = `mkfifo "$cache_staging"`
			case "fifo link":
				cmdLine = fmt.Sprintf(`ln -s %s "$cache_staging"`, infratest.ShellQuote(fifo))
			case "regular link":
				cmdLine = fmt.Sprintf(`ln -s %s "$cache_staging"`, infratest.ShellQuote(victim))
			case "dangling link":
				cmdLine = fmt.Sprintf(`ln -s %s "$cache_staging"`, infratest.ShellQuote(dangling))
			}
			collision := fmt.Sprintf("cache_staging=%s$PPID\n%s\nprintf \"%%s\\n\" \"$cache_staging\" > %s\n",
				infratest.ShellQuote(cached+".keroack-"), cmdLine, infratest.ShellQuote(marker))
			curlPath := filepath.Join(downloader, "curl")
			infratest.WriteExecutable(t, curlPath, strings.Replace(infratest.ReadText(t, curlPath), "set -eu\n", "set -eu\n"+collision, 1))
			env["PATH"] = downloader + string(os.PathListSeparator) + env["PATH"]
			env["CURL_LOG"] = logPath
			env["CURL_FIXTURE"] = filepath.Dir(archive)

			res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
			if res.ExitCode != 0 {
				t.Fatalf("Go archive publication failed or timed out for %s (exit=%d, err=%v): %s", stagingKind, res.ExitCode, res.Err, res.Stderr)
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("the downloader must construct the staging collision")
			}
			if got, _ := os.ReadFile(victim); string(got) != "must survive" {
				t.Fatalf("victim corrupted")
			}
			if _, err := os.Stat(dangling); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("dangling target was created")
			}
			if stagingKind == "fifo link" {
				info, err := os.Stat(fifo)
				if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
					t.Fatalf("fifo damaged: %v", err)
				}
			}
			if got, _ := os.ReadFile(cached); !bytes.Equal(got, expected) {
				t.Fatalf("cached bytes mismatch")
			}
			if trampBuilds(t, env) != 1 {
				t.Fatalf("builds = %d, want 1", trampBuilds(t, env))
			}
			stagePath := strings.TrimSpace(infratest.ReadText(t, marker))
			if _, err := os.Lstat(stagePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stage %s still exists", stagePath)
			}
		})
	}
}

func TestHeavyTrampGoDownloadThatFailsItsDigestBuildsNothing(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("Git Bash keeps mingw curl ahead of PATH stubs")
	}
	tmpDir := t.TempDir()
	fixture := filepath.Join(tmpDir, "fixture")
	sha256 := trampWriteGoArchive(t, filepath.Join(tmpDir, "go.tar.gz"), "", true, "")
	infratest.WriteFile(t, filepath.Join(fixture, "go.tar.gz"), []byte("tampered archive"), 0o644)
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	downloader := filepath.Join(tmpDir, "downloader-bin")
	logPath := filepath.Join(tmpDir, "curl.log")
	trampWriteFixtureCurl(t, downloader, fixture, logPath)
	env["PATH"] = downloader + string(os.PathListSeparator) + env["PATH"]
	env["CURL_LOG"] = logPath
	env["CURL_FIXTURE"] = fixture

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "failed SHA-256 verification") {
		t.Fatalf("exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
	if len(trampGlobIn(t, env["KEROACK_DOWNLOAD_CACHE"], "go-*")) != 0 {
		t.Fatalf("corrupt archive kept in download cache")
	}
	if trampBuilds(t, env) != 0 {
		t.Fatalf("builds = %d, want 0", trampBuilds(t, env))
	}
	if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("capture path exists")
	}
}

func TestHeavyTrampCatalogWithoutHostsGoIsRefused(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, strings.Repeat("0", 64), "plan9-x64", nil)
	env := trampBootstrapEnvironment(t, tmpDir)

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "go-"+trampPlatformForSh(t)) {
		t.Fatalf("exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
	if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("capture path exists")
	}
}

var trampPSProbeRe = regexp.MustCompile(`powershell\.exe -NoProfile -NonInteractive -Command '([^']+)'`)
var trampPSAddTypeRe = regexp.MustCompile(`Add-Type -MemberDefinition [^\n]+`)

func TestTrampBashNativeArchitectureProbeRunsOnWindowsPowerShell(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("native PowerShell 5.1 trampoline contract")
	}
	text := infratest.ReadText(t, infratest.RepoPath(t, "install.sh"))
	var probes []string
	for _, m := range trampPSProbeRe.FindAllStringSubmatch(text, -1) {
		if strings.Contains(m[1], "IsWow64Process2") {
			probes = append(probes, m[1])
		}
	}
	if len(probes) != 1 {
		t.Fatalf("found %d IsWow64Process2 probes, want 1", len(probes))
	}
	tmpDir := t.TempDir()
	res := infratest.TryCmd(t, infratest.CmdOptions{
		Dir:     tmpDir,
		FullEnv: trampIsolateEnv(tmpDir, nil),
		Timeout: 30 * time.Second,
	}, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", probes[0])
	if res.ExitCode != 0 {
		t.Fatalf("powershell probe failed (%d): %s%s", res.ExitCode, res.Stderr, res.Stdout)
	}
	lines := trampSplitLines(res.Stdout)
	if len(lines) != 2 || (lines[0] != "34404" && lines[0] != "43620") {
		t.Fatalf("unexpected probe lines: %v", lines)
	}
	if !filepath.IsAbs(lines[1]) || strings.ContainsRune(lines[1], '\ufffd') {
		t.Fatalf("invalid LocalApplicationData path: %q", lines[1])
	}
}

func TestHeavyTrampNativeFactsProbeEmitsUtf8KnownFolderWithEmulatedNativeArm64(t *testing.T) {
	hosts := trampPowerShellHosts()
	if len(hosts) == 0 {
		t.Skip("no PowerShell host available")
	}
	text := infratest.ReadText(t, infratest.RepoPath(t, "install.sh"))
	var probe string
	for _, m := range trampPSProbeRe.FindAllStringSubmatch(text, -1) {
		if strings.Contains(m[1], "IsWow64Process2") {
			probe = m[1]
			break
		}
	}
	if probe == "" {
		t.Fatalf("IsWow64Process2 probe not found in install.sh")
	}
	mockAddType := `Add-Type -TypeDefinition @"
namespace KeroackInstall {
  public static class NativeArchitecture {
    public static bool IsWow64Process2(System.IntPtr process, out ushort current,
                                      out ushort native) {
      current = 34404; native = 43620; return true;
    }
  }
}
"@`
	probe = trampPSAddTypeRe.ReplaceAllString(probe, mockAddType)
	probe = strings.ReplaceAll(probe, `[Environment]::GetFolderPath("LocalApplicationData")`, "$env:KNOWN_LOCAL")

	for _, psHost := range hosts {
		t.Run(psHost, func(t *testing.T) {
			tmpDir := t.TempDir()
			knownLocal := `C:\Users\雪 Földers\Local`
			env := trampIsolateEnv(tmpDir, map[string]string{"KNOWN_LOCAL": knownLocal})
			res := infratest.TryCmd(t, infratest.CmdOptions{
				Dir:     tmpDir,
				FullEnv: env,
				Timeout: 30 * time.Second,
			}, psHost, "-NoProfile", "-NonInteractive", "-Command",
				probe+"\n[Console]::Error.Write([Console]::OutputEncoding.CodePage)")
			if res.ExitCode != 0 {
				t.Fatalf("%s failed (%d): %s", psHost, res.ExitCode, res.Stderr)
			}
			if got := trampSplitLines(res.Stdout); !slices.Equal(got, []string{"43620", knownLocal}) {
				t.Fatalf("stdout lines = %v, want [43620 %s]", got, knownLocal)
			}
			if res.Stderr != "65001" {
				t.Fatalf("stderr = %q, want 65001", res.Stderr)
			}
		})
	}
}

func TestHeavyTrampFileBackedTrampolineRefusesCheckoutWithoutCatalogWithoutNetwork(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "empty checkout")
	launcher := filepath.Join(root, "install.sh")
	trampCopyFile(t, infratest.RepoPath(t, "install.sh"), launcher)
	env := trampBootstrapEnvironment(t, tmpDir)

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(launcher), "install", "--capability", "python")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "provision catalog") {
		t.Fatalf("exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
	if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("capture path exists")
	}
}

func TestHeavyTrampPipedTrampolineNeedsCheckout(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	env := trampBootstrapEnvironment(t, tmpDir)
	installBytes, _ := os.ReadFile(infratest.RepoPath(t, "install.sh"))

	res := trampRunSh(t, tmpDir, env, installBytes, "plan", "all")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "pass --checkout PATH") {
		t.Fatalf("exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
	if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("capture path exists")
	}
}

func TestHeavyTrampPipedTrampolineWithoutArgumentsRequiresExplicitSelection(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	forbidden := filepath.Join(tmpDir, "forbidden-bin")
	trampWriteForbiddenCurl(t, forbidden)
	home := filepath.Join(tmpDir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", home, err)
	}
	env := trampIsolateEnv(home, nil)
	env["PATH"] = forbidden + string(os.PathListSeparator) + env["PATH"]
	installBytes, _ := os.ReadFile(infratest.RepoPath(t, "install.sh"))

	res := trampRunSh(t, tmpDir, env, installBytes)
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "requires an explicit package, capability, or all selection") {
		t.Fatalf("exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
	if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("capture path exists")
	}
}

func TestHeavyTrampGoDownloadIsBoundedByCatalogSizeForEachDownloader(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("Git Bash keeps mingw curl ahead of PATH stubs")
	}
	for _, downloader := range []string{"curl", "wget"} {
		t.Run(downloader, func(t *testing.T) {
			tmpDir := t.TempDir()
			sz := int64(1024)
			sizesLog := filepath.Join(tmpDir, "sizes")
			root, env, staging, _ := trampDownloading(t, tmpDir, trampDownloadOpts{
				downloader: downloader,
				size:       &sz,
				sizesLog:   sizesLog,
				extra:      map[string]string{"CURL_STREAM_FOREVER": "1"},
			})

			res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
			if res.ExitCode != 1 || !strings.Contains(res.Stderr, "download size is outside the allowed bound") {
				t.Fatalf("exit=%d stderr=%q", res.ExitCode, res.Stderr)
			}
			if got := trampSplitLines(infratest.ReadText(t, filepath.Join(tmpDir, "download-urls"))); !slices.Equal(got, []string{"https://go.example.test/go.tar.gz"}) {
				t.Fatalf("download-urls = %v", got)
			}
			sizeLines := trampSplitLines(infratest.ReadText(t, sizesLog))
			if len(sizeLines) == 0 {
				t.Fatalf("sizes log empty")
			}
			n, err := strconv.Atoi(strings.TrimSpace(sizeLines[0]))
			if err != nil || n != 1025 {
				t.Fatalf("recorded size = %q, want 1025", sizeLines[0])
			}
			if _, err := os.Stat(filepath.Join(tmpDir, "downloader-terminated")); err != nil {
				t.Fatalf("downloader-terminated marker missing")
			}
			trampAssertNothingKept(t, env, staging)
		})
	}
}

func TestHeavyTrampFailedConsumerTerminatesDownloadAndCleansStaging(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("Git Bash keeps mingw curl ahead of PATH stubs")
	}
	tmpDir := t.TempDir()
	root, env, staging, binDir := trampDownloading(t, tmpDir, trampDownloadOpts{
		extra: map[string]string{"CURL_STREAM_FOREVER": "1"},
	})
	trampWriteFailingHead(t, binDir)

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "download could not be bounded") {
		t.Fatalf("exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(tmpDir, "downloader-terminated")); err != nil {
		t.Fatalf("downloader-terminated marker missing")
	}
	trampAssertNothingKept(t, env, staging)
}

func TestHeavyTrampEmptyGoDownloadIsRejectedAndCleansStaging(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("Git Bash keeps mingw curl ahead of PATH stubs")
	}
	tmpDir := t.TempDir()
	root, env, staging, _ := trampDownloading(t, tmpDir, trampDownloadOpts{
		extra: map[string]string{"CURL_EMPTY": "1"},
	})

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "download size is outside the allowed bound") {
		t.Fatalf("exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
	trampAssertNothingKept(t, env, staging)
}

func TestHeavyTrampTermToTrampolinePidReapsTransferAndCleansStaging(t *testing.T) {
	sh := trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process signaling contract")
	}
	tmpDir := t.TempDir()
	root, env, staging, _ := trampDownloading(t, tmpDir, trampDownloadOpts{
		extra: map[string]string{"CURL_WAIT_FOREVER": "1"},
	})
	started := filepath.Join(tmpDir, "downloader-started")
	stderrPath := filepath.Join(tmpDir, "trampoline-stderr")
	stderrFile, err := os.Create(stderrPath)
	if err != nil {
		t.Fatalf("create stderr file: %v", err)
	}
	cmd := exec.Command(sh, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
	cmd.Dir = root
	cmd.Env = infratest.EnvToSlice(env)
	cmd.Stderr = stderrFile
	if err := cmd.Start(); err != nil {
		_ = stderrFile.Close()
		t.Fatalf("start install.sh: %v", err)
	}
	var waitErr error
	done := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	var downloaderPID int
	defer func() {
		select {
		case <-done:
		default:
			_ = cmd.Process.Kill()
			<-done
		}
		_ = stderrFile.Close()
		if downloaderPID > 0 {
			if p, err := os.FindProcess(downloaderPID); err == nil {
				_ = p.Signal(syscall.SIGKILL)
			}
		}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(started); err != nil {
		_ = stderrFile.Sync()
		t.Fatalf("downloader never started: %s", infratest.ReadText(t, stderrPath))
	}
	downloaderPID, err = strconv.Atoi(strings.TrimSpace(infratest.ReadText(t, filepath.Join(tmpDir, "downloader-pid"))))
	if err != nil {
		t.Fatalf("parse downloader pid: %v", err)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for trampoline after SIGTERM")
	}
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 143 {
		t.Fatalf("expected exit 143, got waitErr=%v", waitErr)
	}
	if proc, err := os.FindProcess(downloaderPID); err == nil {
		if sigErr := proc.Signal(syscall.Signal(0)); sigErr == nil {
			t.Fatalf("downloader pid %d still alive after SIGTERM", downloaderPID)
		}
	}
	if _, err := os.Stat(filepath.Join(tmpDir, "downloader-terminated")); err != nil {
		t.Fatalf("downloader-terminated marker missing")
	}
	trampAssertNothingKept(t, env, staging)
}

func TestHeavyTrampDownloaderFailureAfterBodyFailsDownload(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("Git Bash keeps mingw curl ahead of PATH stubs")
	}
	tmpDir := t.TempDir()
	root, env, staging, _ := trampDownloading(t, tmpDir, trampDownloadOpts{
		extra: map[string]string{"CURL_STATUS": "73"},
	})

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "could not download") {
		t.Fatalf("exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
	trampAssertNothingKept(t, env, staging)
}

func TestHeavyTrampUnsafeDownloadCacheIsRefusedBeforeDownloadOrMutation(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("Git Bash keeps mingw curl ahead of PATH stubs")
	}
	for _, cacheKind := range []string{"relative", "symlink"} {
		t.Run(cacheKind, func(t *testing.T) {
			tmpDir := t.TempDir()
			root, env, staging, _ := trampDownloading(t, tmpDir, trampDownloadOpts{})
			var forbiddenRoot string
			if cacheKind == "relative" {
				env["KEROACK_DOWNLOAD_CACHE"] = "relative-cache"
				forbiddenRoot = filepath.Join(root, "relative-cache")
			} else {
				physical := filepath.Join(tmpDir, "physical cache")
				if err := os.MkdirAll(physical, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", physical, err)
				}
				linked := filepath.Join(tmpDir, "linked cache")
				if err := os.Symlink(physical, linked); err != nil {
					t.Skipf("symlinks are unavailable: %v", err)
				}
				env["KEROACK_DOWNLOAD_CACHE"] = filepath.ToSlash(filepath.Join(linked, "downloads"))
				forbiddenRoot = filepath.Join(physical, "downloads")
			}

			res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "plan", "all")
			if res.ExitCode != 1 || (!strings.Contains(res.Stderr, "absolute") && !strings.Contains(res.Stderr, "symbolic link")) {
				t.Fatalf("exit=%d stderr=%q", res.ExitCode, res.Stderr)
			}
			if got := infratest.ReadText(t, filepath.Join(tmpDir, "download-urls")); got != "" {
				t.Fatalf("unexpected download: %q", got)
			}
			if _, err := os.Stat(forbiddenRoot); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("forbiddenRoot %s was created", forbiddenRoot)
			}
			if leftovers, _ := os.ReadDir(staging); len(leftovers) != 0 {
				t.Fatalf("staging not empty: %v", leftovers)
			}
		})
	}
}

func TestHeavyTrampInternalRunnerContractStaysPrivate(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "checkout")
	trampCopyFile(t, infratest.RepoPath(t, "install.sh"), filepath.Join(root, "install.sh"))
	env := trampBootstrapEnvironment(t, tmpDir)

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "runner-contract")
	want := "public package action must be install, verify, plan, env, config, cache, lock, confine, hook, project, act, or catalog"
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, want) {
		t.Fatalf("exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
	if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("capture path exists")
	}
}

func TestHeavyTrampHelpWithoutEnginePrintsGrammarOnly(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "checkout")
	launcher := filepath.Join(root, "install.sh")
	trampCopyFile(t, infratest.RepoPath(t, "install.sh"), launcher)
	forbidden := filepath.Join(tmpDir, "forbidden-bin")
	trampWriteForbiddenCurl(t, forbidden)
	home := filepath.Join(tmpDir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", home, err)
	}
	env := trampIsolateEnv(home, nil)
	env["PATH"] = forbidden + string(os.PathListSeparator) + env["PATH"]

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(launcher), "--help")
	if res.ExitCode != 0 || !strings.HasPrefix(res.Stdout, "Package provisioning trampoline\n") || !strings.Contains(res.Stdout, "install|verify") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}
	if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("capture path exists")
	}
}

func TestHeavyTrampHelpInBuildableCheckoutPrintsGrammarAndBuildsNothing(t *testing.T) {
	trampRequireSh(t)
	tmpDir := t.TempDir()
	archive := filepath.Join(tmpDir, "go.tar.gz")
	sha256 := trampWriteGoArchive(t, archive, "", true, "")
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha256, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	trampSeedGo(t, env, archive, sha256)

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "--help")
	if res.ExitCode != 0 || !strings.HasPrefix(res.Stdout, "Package provisioning trampoline\n") || !strings.Contains(res.Stdout, "install|verify") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}
	if trampBuilds(t, env) != 0 {
		t.Fatalf("builds = %d, want 0", trampBuilds(t, env))
	}
	if _, err := os.Stat(env["CAPTURE_PATH"]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("capture path exists")
	}
}

func TestHeavyTrampSymlinkTrampolineIsRefused(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("Windows follows trampoline $0 through the symlink")
	}
	tmpDir := t.TempDir()
	root := filepath.Join(tmpDir, "checkout")
	physical := filepath.Join(root, "install.sh")
	linked := filepath.Join(root, "link-dir", "install.sh")
	if err := os.MkdirAll(filepath.Dir(linked), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(linked), err)
	}
	trampCopyFile(t, infratest.RepoPath(t, "install.sh"), physical)
	if err := os.Symlink(physical, linked); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	home := filepath.Join(tmpDir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", home, err)
	}
	env := trampIsolateEnv(home, nil)

	invoked := infratest.PosixPath(filepath.Dir(linked)) + "/" + filepath.Base(linked)
	res := trampRunSh(t, root, env, nil, invoked, "install")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "physical regular file") {
		t.Fatalf("exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
}

func TestHeavyTrampCheckoutFlagUsesNamedTree(t *testing.T) {
	trampRequireSh(t)
	cases := []struct {
		id   string
		args []string
	}{
		{"install", []string{"install", "all"}},
		{"confine", []string{"confine", "--network", "off", "--", "true"}},
	}
	installBytes, err := os.ReadFile(infratest.RepoPath(t, "install.sh"))
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			tmpDir := t.TempDir()
			archive := filepath.Join(tmpDir, "go.tar.gz")
			sha256 := trampWriteGoArchive(t, archive, "", true, "")
			checkout := filepath.Join(tmpDir, "named checkout")
			trampWriteInfraCheckout(t, checkout, sha256, "", nil)
			env := trampBootstrapEnvironment(t, tmpDir)
			trampSeedGo(t, env, archive, sha256)

			allArgs := append([]string{"--checkout", infratest.PosixPath(checkout)}, tc.args...)
			res := trampRunSh(t, tmpDir, env, installBytes, allArgs...)
			if res.ExitCode != 0 {
				t.Fatalf("failed (%d): %s", res.ExitCode, res.Stderr)
			}
			wantCap := [][]byte{[]byte("--infra"), []byte(trampShPosix(checkout))}
			for _, a := range tc.args {
				wantCap = append(wantCap, []byte(a))
			}
			wantCap = append(wantCap, []byte{})
			if got := trampCaptured(t, env); !reflect.DeepEqual(got, wantCap) {
				t.Fatalf("captured = %q, want %q", got, wantCap)
			}
		})
	}
}

func TestTrampInstallScriptIsPosixSh(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(infratest.RepoPath(t, "install.sh"))
	if err != nil {
		t.Fatalf("read install.sh: %v", err)
	}
	for i, b := range data {
		if b > 0x7f {
			t.Fatalf("install.sh contains non-ASCII byte 0x%02x at offset %d", b, i)
		}
	}
	script := string(data)
	lines := trampSplitLines(script)
	if len(lines) == 0 || lines[0] != "#!/bin/sh" {
		t.Fatalf("first line = %q, want #!/bin/sh", lines)
	}
	for _, forbidden := range []string{"#!/bin/bash", "bootstrap.lock", "github.com"} {
		if strings.Contains(script, forbidden) {
			t.Fatalf("install.sh should not contain %q", forbidden)
		}
	}
}

func TestHeavyTrampExtractGoConcurrentPlacementNeverNests(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("POSIX tar wrapper simulates concurrent extraction race")
	}
	realTar, err := exec.LookPath("tar")
	if err != nil {
		t.Skip("tar is unavailable")
	}
	for _, tc := range []struct {
		name     string
		holdLock bool
	}{
		{"peer finishes first", false},
		{"peer holds placement lock briefly", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			archive := filepath.Join(tmpDir, "go.tar.gz")
			sha := trampWriteGoArchive(t, archive, "", true, "")
			root := filepath.Join(tmpDir, "checkout")
			trampWriteInfraCheckout(t, root, sha, "", nil)
			env := trampBootstrapEnvironment(t, tmpDir)
			trampSeedGo(t, env, archive, sha)

			enginesDir := filepath.Join(tmpDir, "engines")
			env["KEROACK_ENGINE_CACHE"] = enginesDir
			toolchainDir := filepath.Join(enginesDir, "go-"+sha)

			wrappers := filepath.Join(tmpDir, "wrappers")
			var tarWrapper string
			if tc.holdLock {
				tarWrapper = fmt.Sprintf(`#!/bin/sh
set -eu
"%s" "$@"
mkdir -p "%s"
if [ ! -e "%s" ] && mkdir "%s.lock" 2>/dev/null; then
  (
    sleep 0.2
    mkdir -p "%s"
    "%s" -xzf "%s" -C "%s"
    rm -rf -- "%s.lock"
  ) >/dev/null 2>&1 &
fi
`, trampShPosix(realTar), trampShPosix(enginesDir), trampShPosix(toolchainDir), trampShPosix(toolchainDir),
					trampShPosix(toolchainDir), trampShPosix(realTar), trampShPosix(archive),
					trampShPosix(toolchainDir), trampShPosix(toolchainDir))
			} else {
				tarWrapper = fmt.Sprintf(`#!/bin/sh
set -eu
"%s" "$@"
if [ ! -e "%s" ]; then
  mkdir -p "%s"
  "%s" -xzf "%s" -C "%s"
fi
`, trampShPosix(realTar), trampShPosix(toolchainDir), trampShPosix(toolchainDir),
					trampShPosix(realTar), trampShPosix(archive), trampShPosix(toolchainDir))
			}
			infratest.WriteStub(t, wrappers, "tar", tarWrapper)
			env["PATH"] = wrappers + string(os.PathListSeparator) + env["PATH"]

			res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "engine-path")
			if res.ExitCode != 0 {
				t.Fatalf("install.sh failed (%d): %s", res.ExitCode, res.Stderr)
			}
			entries, err := os.ReadDir(toolchainDir)
			if err != nil {
				t.Fatalf("read toolchain dir: %v", err)
			}
			var names []string
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			if !slices.Equal(names, []string{"go"}) {
				t.Fatalf("extract_go nested extra entries inside %s: got %v, want [go]", toolchainDir, names)
			}
			engineEntries, err := os.ReadDir(enginesDir)
			if err != nil {
				t.Fatalf("read engines dir: %v", err)
			}
			for _, entry := range engineEntries {
				if strings.Contains(entry.Name(), ".keroack-") || strings.HasSuffix(entry.Name(), ".lock") {
					t.Fatalf("extract_go left stale staging/lock entry in %s: %s", enginesDir, entry.Name())
				}
			}
		})
	}
}

func TestHeavyTrampEngineConcurrentReplaceFallsBackCleanly(t *testing.T) {
	trampRequireSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mv wrapper simulates Windows EACCES/EBUSY concurrent engine replacement")
	}
	realMv, err := exec.LookPath("mv")
	if err != nil {
		t.Skip("mv is unavailable")
	}
	tmpDir := t.TempDir()
	archive := filepath.Join(tmpDir, "go.tar.gz")
	sha := trampWriteGoArchive(t, archive, "", true, "")
	root := filepath.Join(tmpDir, "checkout")
	trampWriteInfraCheckout(t, root, sha, "", nil)
	env := trampBootstrapEnvironment(t, tmpDir)
	trampSeedGo(t, env, archive, sha)

	enginesDir := filepath.Join(tmpDir, "engines")
	env["KEROACK_ENGINE_CACHE"] = enginesDir

	// Wrap mv so moving .keroack-build-* into the final keroack-provision path simulates a peer
	// already executing $ENGINE (as on Windows EBUSY/EACCES): create executable $ENGINE and fail mv.
	wrappers := filepath.Join(tmpDir, "wrappers")
	mvWrapper := fmt.Sprintf(`#!/bin/sh
set -eu
for last in "$@"; do :; done
case $last in
  */keroack-provision|*/keroack-provision.exe)
    for src in "$@"; do
      case $src in
        */.keroack-build-*)
          cp "$src" "$last"
          chmod +x "$last"
          exit 1
          ;;
      esac
    done
    ;;
esac
exec "%s" "$@"
`, trampShPosix(realMv))
	infratest.WriteStub(t, wrappers, "mv", mvWrapper)
	env["PATH"] = wrappers + string(os.PathListSeparator) + env["PATH"]

	res := trampRunSh(t, root, env, nil, infratest.PosixPath(filepath.Join(root, "install.sh")), "engine-path")
	if res.ExitCode != 0 {
		t.Fatalf("install.sh failed when concurrent engine mv returned EBUSY/EACCES (%d): %s", res.ExitCode, res.Stderr)
	}
	enginePath := strings.TrimSpace(res.Stdout)
	if enginePath == "" {
		t.Fatalf("expected engine path on stdout")
	}
	keyEntries, err := os.ReadDir(filepath.Dir(enginePath))
	if err != nil {
		t.Fatalf("read engine key dir: %v", err)
	}
	for _, entry := range keyEntries {
		if strings.HasPrefix(entry.Name(), ".keroack-build-") {
			t.Fatalf("leaked temporary build artifact %s after concurrent mv fallback", entry.Name())
		}
	}
}
