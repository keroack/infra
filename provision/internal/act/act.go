// Package act renders act's configuration from the catalog and the machine's configuration:
// the machine's, which a bare act reads, and a checkout's, in its Git directory, which git act
// names act's configuration home, so act never reads the machine's under it.
// act reads the file as its own command line, one flag a line, expanding ${VAR} from its
// caller's environment.
package act

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/keroack/infra/provision/internal/config"
)

// Machine is the scope a bare act shares; a checkout's scope is the key of its Git directory.
const Machine = "machine"

const jobPlatform = "linux/amd64"

var jobRunners = []string{"ubuntu-24.04", "ubuntu-latest"}

// Layout is where act keeps one scope's state in the act family, and the directory, Temporary,
// beneath which its jobs and their Docker daemon share files at one path, where its host has one.
type Layout struct{ Family, Scope, Runtime, Temporary string }

func (l Layout) State() string       { return filepath.Join(l.Family, "servers", l.Scope) }
func (l Layout) CacheServer() string { return filepath.Join(l.State(), "cache-server") }
func (l Layout) Actions() string     { return filepath.Join(l.Family, "actions", l.Scope) }
func (l Layout) AptLists() string    { return filepath.Join(l.Family, "apt-lists", l.Runtime) }
func (l Layout) AptSandbox() string  { return filepath.Join(l.Family, "apt-sandbox.conf") }
func (l Layout) Empty() string       { return filepath.Join(l.State(), "empty-policy") }

// TemporaryFor is the directory in the host's /tmp that uid's jobs share with their Docker
// daemon, short enough that any uid's, with a scope's directory beneath it, keeps to 32 bytes.
func TemporaryFor(uid int) string { return fmt.Sprintf("/tmp/kdt-%d", uid) }

// DockerTemporary is the scope's directory beneath Temporary, which a job's Docker daemon sees at
// the same path, none where its host has no Temporary.
func (l Layout) DockerTemporary() string {
	if l.Temporary == "" {
		return ""
	}
	return path.Join(l.Temporary, l.Scope[:min(12, len(l.Scope))])
}

// Settings are what a configuration is rendered from.
type Settings struct {
	// Image runs every job: the catalog's runner image, or the one with its apt prerequisites.
	Image string
	// Env is the container's cache families, mounted at their own paths.
	Env config.Environment
	// Borrowed are the object stores the checkout borrows, which jobs read at their own paths.
	Borrowed []string
	// ExternalGit is the checkout's Git directory outside it, which jobs use at its own path.
	ExternalGit string
	// SelfHosted are the runners whose jobs run on this machine rather than in a container.
	SelfHosted []string
	// Checkout is the root of the checkout the configuration is for, which a self-hosted job's
	// workspace links to; act gives that job an empty one of its own.
	Checkout string
	// LocalRepository maps owner/repo@commit=path for act so workflows resolve Infra locally.
	LocalRepository string
}

// UsesJobImage reports whether act maps the runner to the Ubuntu job image.
func (s Settings) UsesJobImage(runner string) bool {
	return slices.Contains(jobRunners, runner) && !slices.Contains(s.SelfHosted, runner)
}

const header = "# Written by keroack-provision act config from Infra's catalog and the machine's\n" +
	"# configuration; it rewrites the file whole, so edits belong in config.toml.\n"

// Forwarded are what one run varies, which act expands from its caller's environment, empty
// where unset: the trigger and base the plan selects lanes by, the one lane a run names, the
// impact map a caller supplies (within the checkout, which jobs bind at its own path), the
// executors that bound its Chrome entries, the user's billable grant, budget and the run's
// ledger, its pytest worker allocation, the run's name (git act names each), and its jobs'
// cgroup parent,
// beneath which a caller that measures the run's CPU finds its containers.
var forwarded = []string{
	"--env KEROACK_TRIGGER=${KEROACK_TRIGGER}",
	"--env KEROACK_BASE=${KEROACK_BASE}",
	"--env KEROACK_LANE=${KEROACK_LANE}",
	"--env KEROACK_IMPACT_MAP=${KEROACK_IMPACT_MAP}",
	"--env KEROACK_EXECUTORS=${KEROACK_EXECUTORS}",
	"--env KEROACK_BILLABLE_TESTS=${KEROACK_BILLABLE_TESTS}",
	"--env KEROACK_BILLABLE_BUDGET_USD=${KEROACK_BILLABLE_BUDGET_USD}",
	"--env KEROACK_BILLABLE_LEDGER=${KEROACK_BILLABLE_LEDGER}",
	"--env PYTEST_XDIST_AUTO_NUM_WORKERS=${PYTEST_XDIST_AUTO_NUM_WORKERS}",
	"--var KEROACK_RUN=${KEROACK_RUN}",
}

// Render writes the configuration: one flag and its value a line, with no value of the
// machine's that act would expand ($), trim or split, then what act expands from the run's.
func Render(s Settings, l Layout) (string, error) {
	options, writable := []string{}, []string{}
	for _, mount := range s.Env.Mounts {
		options = append(options, "-v", mount.Source+":"+mount.Target)
		writable = append(writable, mount.Target)
	}
	for _, store := range s.Borrowed {
		options = append(options, "-v", store+":"+store+":ro")
	}
	if s.ExternalGit != "" {
		options = append(options, "-v", s.ExternalGit+":"+s.ExternalGit)
		writable = append(writable, s.ExternalGit)
	}
	// A browser's socket beneath it fits within the 108 bytes a socket's path holds.
	temporary := l.DockerTemporary()
	if len(temporary) > 32 {
		return "", fmt.Errorf("the jobs' temporary directory %s is past the 32 bytes a socket beneath it allows", temporary)
	}
	if temporary != "" {
		options = append(options, "-v", temporary+":"+temporary)
		writable = append(writable, temporary)
	}
	writable = append(writable, "/var/lib/apt/lists")
	options = append(options,
		"-v", l.AptLists()+":/var/lib/apt/lists",
		"-v", l.AptSandbox()+":/etc/apt/apt.conf.d/99keroack-cache:ro",
		"-v", "/tmp/keroack-docker-config",
		// Hosted runners give /dev/shm far more than Docker's 64 MB default; Chrome passes
		// loaded scripts through it, and a Flutter web suite stalls once it runs out.
		"--shm-size=2g",
		// A lane's light tests run in a network namespace of their own (keroack-provision
		// confine): Docker's seccomp profile allows its namespaces only with CAP_SYS_ADMIN, and
		// Docker's docker-default AppArmor profile refuses its mounts whatever the capability. A
		// job already holds the Docker socket act binds, the machine's root, so running it
		// unconfined gives it no reach it lacks; a host without AppArmor ignores the option.
		"--cap-add", "SYS_ADMIN", "--security-opt", "apparmor=unconfined")
	var lines []string
	for _, runner := range jobRunners {
		lines = append(lines, "--platform "+runner+"="+s.Image)
	}
	lines = append(lines,
		"--container-architecture "+jobPlatform,
		"--pull=false",
		"--bind",
		"--rm",
		"--concurrent-jobs 1",
	)
	for _, runner := range s.SelfHosted {
		lines = append(lines, "--platform "+runner+"=-self-hosted")
	}
	for _, record := range s.Env.Records() {
		lines = append(lines, "--env "+record[0]+"="+record[1])
	}
	if s.Checkout != "" {
		lines = append(lines, "--env KEROACK_CHECKOUT="+s.Checkout)
		// A coordinator finds the checkout's containers by its physical root's digest.
		options = append(options, "--label=kagents.checkout="+hash(s.Checkout))
	}
	if temporary != "" {
		lines = append(lines, "--env KEROACK_DOCKER_TMP="+temporary)
	}
	lines = append(lines,
		// The host's directories a job writes into, at the paths it sees them, which a container
		// lane gives back to the checkout's owner.
		"--env KEROACK_HOST_DIRECTORIES="+strings.Join(writable, ":"),
		"--env UV_PROJECT_ENVIRONMENT=/tmp/keroack-uv-project",
		// The uv cache is a bind mount, another filesystem than the job's project environment,
		// so uv copies instead of failing to hardlink and saying so on every sync.
		"--env UV_LINK_MODE=copy",
		// Jobs share the host's network, where sccache's default port joins a job to another's
		// server, which cannot see its files; a socket in the job's own /tmp keeps it its own.
		"--env SCCACHE_SERVER_UDS=/tmp/keroack-sccache.sock",
		"--env DOCKER_CONFIG=/tmp/keroack-docker-config",
		// No checkout's .env, .secrets, .vars or .input reaches a job, nor a token.
		"--env-file "+l.Empty(),
		"--secret-file "+l.Empty(),
		"--var-file "+l.Empty(),
		"--input-file "+l.Empty(),
		"--secret GITHUB_TOKEN=",
		"--action-cache-path "+l.Actions(),
		"--use-new-action-cache",
		"--cache-server-path "+l.CacheServer(),
		// A job's condition cannot read env.ACT; jobs that run hosted only test vars.ACT.
		"--var ACT=true")
	if s.LocalRepository != "" {
		lines = append(lines, "--local-repository "+s.LocalRepository)
	}
	if s.Env.Offline {
		lines = append(lines, "--network none", "--action-offline-mode")
	}
	lines = append(lines, "--container-options "+quote(options))
	for _, line := range lines {
		if strings.ContainsAny(line, "$\r\n") || strings.TrimSpace(line) != line {
			return "", fmt.Errorf("act cannot read this configuration value as written: %s", line)
		}
	}
	lines[len(lines)-1] += " '--cgroup-parent=${KEROACK_ACT_CGROUP_PARENT}'"
	return header + strings.Join(append(lines, forwarded...), "\n") + "\n", nil
}

// quote joins words the way act splits container options, as a POSIX shell would.
func quote(words []string) string {
	quoted := make([]string, len(words))
	for index, word := range words {
		quoted[index] = "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}

// RuntimeKey names a runner image's runtime, which keys the families jobs keep apart.
func RuntimeKey(image string) string { return hash("linux/amd64:" + image)[:16] }

func hash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// Checkout is a repository root local CI runs in, physical, with its own Git directory, its
// repository's (Common: the same unless the checkout is a linked worktree) and the latter's key.
type Checkout struct{ Root, Git, Common, Key string }

// Open finds the checkout root dir names, which local CI runs from.
func Open(dir string) (Checkout, error) {
	top, err := git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return Checkout{}, fmt.Errorf("not inside a Git worktree: %w", err)
	}
	root, err := filepath.EvalSymlinks(top)
	if err != nil {
		return Checkout{}, err
	}
	if here, err := filepath.Abs(dir); err != nil {
		return Checkout{}, err
	} else if here, err = filepath.EvalSymlinks(here); err != nil || here != root {
		return Checkout{}, fmt.Errorf("local CI runs from the checkout root: %s", root)
	}
	directories, err := git(dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return Checkout{}, err
	}
	own, common, _ := strings.Cut(directories, "\n")
	if own, err = filepath.EvalSymlinks(own); err != nil {
		return Checkout{}, err
	}
	if common, err = filepath.EvalSymlinks(common); err != nil {
		return Checkout{}, err
	}
	return Checkout{Root: root, Git: own, Common: common, Key: hash("keroack-act-repository:" + common)[:32]}, nil
}

// ExternalGit is the repository's Git directory when it lies outside the checkout, as a linked
// worktree's or a submodule's does; empty otherwise.
func (c Checkout) ExternalGit() string {
	if within(c.Common, c.Root) {
		return ""
	}
	return c.Common
}

// Admit refuses what would put a cache inside the checkout or its Git metadata, a state path
// that is not a real directory, and ambient act configuration: act reads ~/.actrc and ./.actrc
// too, and their container options, secrets or env file would reach jobs past any flag.
func (c Checkout) Admit(env config.Environment, l Layout, home string) error {
	paths := []string{l.Family}
	for _, mount := range env.Mounts {
		paths = append(paths, mount.Source)
	}
	if env.Root != "" {
		paths = append(paths, env.Root)
	}
	for _, family := range env.Families {
		paths = append(paths, family.Path)
	}
	checkouts := []string{}
	for _, directory := range []string{c.Root, c.Git, c.Common} {
		if directory != "" {
			checkouts = append(checkouts, directory)
		}
	}
	if err := config.AdmitCachePaths(paths, checkouts...); err != nil {
		return err
	}
	for _, path := range []string{l.State(), l.Actions(), l.AptLists(), l.CacheServer()} {
		if err := realDirectories(path); err != nil {
			return err
		}
	}
	ambient := []string{filepath.Join(home, ".actrc")}
	if c.Root != "" {
		ambient = append(ambient, filepath.Join(c.Root, ".actrc"))
	}
	for _, path := range ambient {
		if err := commentsOnly(path); err != nil {
			return err
		}
	}
	return nil
}

// kept are the caller's variables act and a host lane's job need beside what a run varies: the
// user's, their tools' search path, locale and terminal; the Docker client's daemon, TLS and API
// version, which act's client reads from its environment, and the SSH agent its ssh:// daemon
// connection runs ssh with; the user's systemd; the orchestrator runner's job marker, by which it
// stops what a check leaves running, and the pytest-xdist worker budget a coordinator gives a lane.
// Windows' own, which a native lane's tools there need, are kept too.
var kept = []string{"HOME", "USER", "LOGNAME", "PATH", "LANG", "LC_ALL", "TERM", "TMPDIR",
	"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY", "DOCKER_API_VERSION",
	"SSH_AUTH_SOCK", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "KAGENTS_RUNNER_JOB", "PYTEST_XDIST_AUTO_NUM_WORKERS",
	"SYSTEMROOT", "COMSPEC", "PATHEXT", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "PROGRAMDATA", "TEMP", "TMP"}

// inherited are the names of the caller's variables a lane sees: those a run varies and kept.
var inherited = func() []string {
	names := []string{"KEROACK_ACT_CGROUP_PARENT"}
	for _, line := range forwarded {
		_, name, _ := strings.Cut(line, "${")
		if name, _, _ = strings.Cut(name, "}"); name != "KEROACK_RUN" {
			names = append(names, name)
		}
	}
	return append(names, kept...)
}()

// Inherited is what of environ a lane sees, as git act passes it: no other of the caller's
// variables, such as a credential or BASH_ENV. Windows spells a name in any case.
func Inherited(environ []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return !slices.ContainsFunc(inherited, func(kept string) bool { return strings.EqualFold(kept, name) })
	})
}

// Alias is git act: act reading its configuration from the checkout's Git directory, under the
// repository's lock, which a run that finds it held leaves at once with status 75, its jobs
// named apart from those of a run Docker is still removing. act, and a self-hosted job, which
// inherits act's environment, see the variables a run varies and kept, each only where the
// caller sets it, and no other of the caller's, such as a credential or BASH_ENV. A nonempty
// KEROACK_ARTIFACT_SERVER_PATH is where act stores the run's uploaded artifacts, one argument.
var Alias = func() string {
	alias := `!flock -F -E 75 -w 0 "$(git rev-parse --path-format=absolute --git-common-dir)" env -i ` +
		`KEROACK_RUN=" $$" XDG_CONFIG_HOME="$(git rev-parse --absolute-git-dir)/keroack"`
	for _, name := range inherited {
		alias += ` ${` + name + `+"` + name + `=$` + name + `"}`
	}
	return alias + ` act ${KEROACK_ARTIFACT_SERVER_PATH:+--artifact-server-path "$KEROACK_ARTIFACT_SERVER_PATH"}`
}()

// Configuration is where git act's act reads the checkout's configuration.
func (c Checkout) Configuration() string {
	return filepath.Join(c.Git, "keroack", "act", "actrc")
}

// Configure writes the checkout's configuration and git act.
func (c Checkout) Configure(content string) error {
	if err := Write(c.Configuration(), content); err != nil {
		return err
	}
	if current, _ := git(c.Root, "config", "--get", "alias.act"); current == Alias {
		return nil
	}
	_, err := git(c.Root, "config", "--local", "alias.act", Alias)
	return err
}

func within(path, root string) bool {
	return path == root || strings.HasPrefix(path, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator))
}

// realDirectories fails unless every existing component of path is a directory, not a link.
func realDirectories(path string) error {
	for current := path; ; current = filepath.Dir(current) {
		if info, err := os.Lstat(current); err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
			return fmt.Errorf("act state path is symlinked or not a directory: %s", current)
		} else if err != nil && !os.IsNotExist(err) {
			return err
		}
		if filepath.Dir(current) == current {
			return nil
		}
	}
}

func commentsOnly(path string) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		if _, lerr := os.Lstat(path); lerr != nil {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("act configuration is not a readable file: %s", path)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			return fmt.Errorf("act configuration outside Infra's must be empty or comments only: %s", path)
		}
	}
	return nil
}

// Borrowed are the object stores the checkout and its submodules borrow through Git
// alternates, and those the stores borrow in turn, each once. A linked worktree keeps its
// submodules' Git directories in its own.
func (c Checkout) Borrowed() []string {
	queue := []string{filepath.Join(c.Common, "objects")}
	for _, modules := range slices.Compact([]string{filepath.Join(c.Common, "modules"), filepath.Join(c.Git, "modules")}) {
		_ = filepath.WalkDir(modules, func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.IsDir() && entry.Name() == "objects" {
				queue = append(queue, path)
				return filepath.SkipDir
			}
			return nil
		})
	}
	seen, stores := map[string]bool{}, []string{}
	for len(queue) > 0 {
		directory := queue[0]
		queue = queue[1:]
		data, err := os.ReadFile(filepath.Join(directory, "info", "alternates"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if !filepath.IsAbs(line) {
				line = filepath.Join(directory, line)
			}
			store, err := filepath.EvalSymlinks(line)
			if err != nil || seen[store] {
				continue
			}
			seen[store] = true
			stores = append(stores, store)
			queue = append(queue, store)
		}
	}
	sort.Strings(stores)
	return stores
}

// Write replaces path whole with content, unless it already holds it.
func Write(path, content string) error {
	if current, err := os.ReadFile(path); err == nil && string(current) == content {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.WriteString(content); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Chmod(temporary.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}

func git(dir string, args ...string) (string, error) {
	command := exec.Command("git", append([]string{"-C", dir}, args...)...)
	command.Env = slices.DeleteFunc(os.Environ(), func(value string) bool { return strings.HasPrefix(value, "GIT_") })
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(output)), nil
}

// Private makes each of dirs in turn a directory of this user's alone: made 0700, or narrowed to
// it, through a handle on the directory itself; a link, a file or another's, even to the
// superuser, is refused.
func Private(dirs ...string) error {
	for _, dir := range dirs {
		if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
			return err
		}
		if err := narrow(dir); err != nil {
			return fmt.Errorf("the jobs' temporary directory must be this user's own directory, not a link: %s: %w", dir, err)
		}
	}
	return nil
}
