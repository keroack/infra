package contract_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/keroack/infra/internal/infratest"
)

const svcDockerBuildStateOwner = "io.keroack.service-fixture.builder"

var (
	svcDockerArgRe            = regexp.MustCompile(`(?m)^ARG (UV_IMAGE|PYTHON_IMAGE)=(\S+)$`)
	svcDockerHex64Re          = regexp.MustCompile(`^[0-9a-f]{64}$`)
	svcDockerExportManifestRe = regexp.MustCompile(`exporting manifest (sha256:[0-9a-f]{64})`)
	svcDockerExportConfigRe   = regexp.MustCompile(`exporting config (sha256:[0-9a-f]{64})`)
	svcDockerBuildctlZeroDuRe = regexp.MustCompile(`(?m)^Total:\s+0(?:\.0+)?B$`)
)

type svcDockerRunResult struct {
	args   []string
	status int
	stdout []byte
	stderr []byte
}

type svcDockerChainedError struct {
	err     error
	context error
}

func (e *svcDockerChainedError) Error() string {
	return e.err.Error()
}

func (e *svcDockerChainedError) Unwrap() []error {
	if e.context == nil {
		return []error{e.err}
	}
	return []error{e.err, e.context}
}

type svcDockerCleanupStack struct {
	callbacks []func() error
}

func (s *svcDockerCleanupStack) push(fn func() error) {
	s.callbacks = append(s.callbacks, fn)
}

func (s *svcDockerCleanupStack) close(baseErr error) error {
	current := baseErr
	for i := len(s.callbacks) - 1; i >= 0; i-- {
		if err := s.callbacks[i](); err != nil {
			if current != nil {
				current = &svcDockerChainedError{err: err, context: current}
			} else {
				current = err
			}
		}
	}
	return current
}

type svcDockerClient struct {
	root    string
	env     map[string]string
	runFn   func(args []string, stdin io.Reader) svcDockerRunResult
	sleepFn func(time.Duration)
}

func svcDockerNewClient(t *testing.T, root string) *svcDockerClient {
	t.Helper()
	socket := os.Getenv("DOCKER_HOST")
	if socket == "" {
		socket = "unix:///var/run/docker.sock"
	}
	if !strings.HasPrefix(socket, "unix:///") {
		t.Fatalf("The service fixture requires a Unix Docker socket, got %q", socket)
	}
	sockPath := strings.TrimPrefix(socket, "unix://")
	info, err := os.Stat(sockPath)
	if err != nil || info.Mode()&fs.ModeSocket == 0 {
		t.Fatalf("Docker socket missing: %s (err=%v)", socket, err)
	}
	configDir := filepath.Join(root, "docker")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("mkdir docker config: %v", err)
	}
	infratest.WriteText(t, filepath.Join(configDir, "config.json"), "{\"auths\":{\"keroack.invalid\":{\"auth\":\"\"}}}\n")
	env := map[string]string{
		"PATH":              os.Getenv("PATH"),
		"HOME":              root,
		"DOCKER_HOST":       socket,
		"DOCKER_CONFIG":     configDir,
		"BUILDKIT_PROGRESS": "plain",
		"GIT_CONFIG_GLOBAL": os.DevNull,
		"GIT_CONFIG_SYSTEM": os.DevNull,
		"LC_ALL":            "C",
	}
	client := &svcDockerClient{
		root:    root,
		env:     env,
		sleepFn: time.Sleep,
	}
	client.runFn = func(args []string, stdin io.Reader) svcDockerRunResult {
		ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Dir = client.root
		cmd.Env = infratest.EnvToSlice(client.env)
		cmd.Stdin = stdin
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		runErr := cmd.Run()
		status := 0
		if runErr != nil {
			var exitErr *exec.ExitError
			if errors.As(runErr, &exitErr) {
				status = exitErr.ExitCode()
			} else {
				status = 1
				stderr.WriteString(runErr.Error())
			}
		}
		return svcDockerRunResult{
			args:   args,
			status: status,
			stdout: stdout.Bytes(),
			stderr: stderr.Bytes(),
		}
	}
	return client
}

func (d *svcDockerClient) run(stdin io.Reader, args ...string) svcDockerRunResult {
	full := append([]string{"docker"}, args...)
	return d.runFn(full, stdin)
}

func svcDockerRequireSuccess(res svcDockerRunResult) error {
	if res.status != 0 {
		return fmt.Errorf("%q exited %d: %s", res.args, res.status, string(res.stderr))
	}
	return nil
}

func (d *svcDockerClient) callWithStdin(stdin io.Reader, args ...string) ([]byte, error) {
	res := d.run(stdin, args...)
	if err := svcDockerRequireSuccess(res); err != nil {
		return nil, err
	}
	if len(args) > 0 && args[0] == "logs" {
		return append(append([]byte(nil), res.stdout...), res.stderr...), nil
	}
	return res.stdout, nil
}

func (d *svcDockerClient) call(args ...string) ([]byte, error) {
	return d.callWithStdin(nil, args...)
}

func (d *svcDockerClient) createContainer(args ...string) (string, error) {
	out, err := d.call(append([]string{"container", "create"}, args...)...)
	if err != nil {
		return "", err
	}
	container := strings.TrimSpace(string(out))
	if !svcDockerHex64Re.MatchString(container) {
		return "", fmt.Errorf("Invalid Docker container ID: %q", container)
	}
	return container, nil
}

func (d *svcDockerClient) inspect(kind, name string) (map[string]any, error) {
	res := d.run(nil, kind, "inspect", "--", name)
	diagnostic := strings.TrimSpace(string(res.stderr))
	diagnostic = strings.TrimPrefix(diagnostic, "Error response from daemon: ")
	diagnostic = strings.TrimPrefix(diagnostic, "Error: ")
	missing := []string{
		fmt.Sprintf("No such %s: %s", kind, name),
		fmt.Sprintf("%s %s not found", kind, name),
		fmt.Sprintf("get %s: no such %s", name, kind),
	}
	trimmedOut := bytes.TrimSpace(res.stdout)
	if res.status > 0 && (len(trimmedOut) == 0 || bytes.Equal(trimmedOut, []byte("[]"))) {
		for _, m := range missing {
			if diagnostic == m {
				return nil, nil
			}
		}
	}
	if err := svcDockerRequireSuccess(res); err != nil {
		return nil, err
	}
	var records []any
	if len(trimmedOut) > 0 {
		if err := json.Unmarshal(trimmedOut, &records); err != nil {
			return nil, fmt.Errorf("expected one Docker object for %s %s: %q (%w)", kind, name, string(res.stdout), err)
		}
	}
	if len(records) == 1 {
		if record, ok := records[0].(map[string]any); ok {
			return record, nil
		}
	}
	return nil, fmt.Errorf("expected one Docker object for %s %s: %q", kind, name, string(res.stdout))
}

func (d *svcDockerClient) execWhenReady(container string, args ...string) ([]byte, error) {
	var res svcDockerRunResult
	sleep := d.sleepFn
	if sleep == nil {
		sleep = time.Sleep
	}
	execArgs := append([]string{"exec", container}, args...)
	for range 30 {
		res = d.run(nil, execArgs...)
		if res.status == 0 {
			return res.stdout, nil
		}
		sleep(200 * time.Millisecond)
	}
	if err := svcDockerRequireSuccess(res); err != nil {
		return nil, err
	}
	return res.stdout, nil
}

func (d *svcDockerClient) tags(repository string) ([]string, error) {
	out, err := d.call("image", "ls", "--filter", "reference="+repository+"/*", "--format", "{{.Repository}}:{{.Tag}}")
	if err != nil {
		return nil, err
	}
	text := strings.TrimSuffix(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n")
	if text == "" {
		return []string{}, nil
	}
	return strings.Split(text, "\n"), nil
}

func svcDockerStartRegistry(docker *svcDockerClient, cleanup *svcDockerCleanupStack, network, volume, image string) (string, error) {
	registry, err := docker.createContainer(
		"--pull=never",
		"--name", network+"-registry",
		"--network", network,
		"--read-only",
		"--user", "65534:65534",
		"--cap-drop=ALL",
		"--mount", fmt.Sprintf("type=volume,source=%s,target=/fixture,readonly", volume),
		image,
		"/fixture/registry.yml",
	)
	if err != nil {
		return "", err
	}
	cleanup.push(func() error {
		_, err := docker.call("container", "rm", "--force", "--volumes", registry)
		return err
	})
	if _, err := docker.call("start", registry); err != nil {
		return "", err
	}
	return registry, nil
}

type svcDockerBuilder struct {
	name          string
	workerID      string
	createdVolume string
}

func (b *svcDockerBuilder) worker() string {
	return fmt.Sprintf("buildx_buildkit_%s0", b.name)
}

func (b *svcDockerBuilder) state() string {
	return b.worker() + "_state"
}

func (b *svcDockerBuilder) inspectWorker(docker *svcDockerClient, reference string) (map[string]any, error) {
	record, err := docker.inspect("container", reference)
	if err != nil {
		return nil, err
	}
	if record != nil {
		id, _ := record["Id"].(string)
		if b.workerID == "" || id != b.workerID {
			return nil, fmt.Errorf("Cannot corroborate worker ID for %s", reference)
		}
		cfg, _ := record["Config"].(map[string]any)
		labels, _ := cfg["Labels"].(map[string]any)
		if labels[svcDockerBuildStateOwner] != b.name {
			return nil, fmt.Errorf("unexpected worker owner label for %s: %#v", reference, labels)
		}
	}
	return record, nil
}

func (b *svcDockerBuilder) inspectVolume(docker *svcDockerClient) (map[string]any, error) {
	record, err := docker.inspect("volume", b.state())
	if err != nil {
		return nil, err
	}
	if record != nil {
		if b.createdVolume != b.state() {
			return nil, fmt.Errorf("Cannot corroborate creation of %s", b.state())
		}
		if record["Name"] != b.createdVolume {
			return nil, fmt.Errorf("wrong volume identity for %s: %#v", b.state(), record["Name"])
		}
		labels, _ := record["Labels"].(map[string]any)
		if labels[svcDockerBuildStateOwner] != b.name {
			return nil, fmt.Errorf("unexpected volume owner label for %s: %#v", b.state(), labels)
		}
	}
	return record, nil
}

func svcDockerRemoveBuilder(docker *svcDockerClient, builder *svcDockerBuilder) error {
	removeWorker := func(workerID string) error {
		rec, err := builder.inspectWorker(docker, workerID)
		if err != nil {
			return err
		}
		if rec != nil {
			if _, err := docker.call("container", "rm", "--force", "--volumes", workerID); err != nil {
				return err
			}
			after, err := docker.inspect("container", workerID)
			if err != nil {
				return err
			}
			if after != nil {
				return fmt.Errorf("worker container %s still present after removal", workerID)
			}
		}
		return nil
	}
	removeVolume := func(name string) error {
		rec, err := builder.inspectVolume(docker)
		if err != nil {
			return err
		}
		if rec != nil {
			if _, err := docker.call("volume", "rm", name); err != nil {
				return err
			}
			after, err := docker.inspect("volume", name)
			if err != nil {
				return err
			}
			if after != nil {
				return fmt.Errorf("volume %s still present after removal", name)
			}
		}
		return nil
	}

	var remaining svcDockerCleanupStack
	if builder.createdVolume != "" {
		vol := builder.createdVolume
		remaining.push(func() error { return removeVolume(vol) })
	}
	if builder.workerID != "" {
		wid := builder.workerID
		remaining.push(func() error { return removeWorker(wid) })
	}
	var baseErr error
	if _, err := builder.inspectWorker(docker, builder.worker()); err != nil {
		baseErr = err
	} else if _, err := builder.inspectVolume(docker); err != nil {
		baseErr = err
	} else if _, err := docker.call("buildx", "rm", "--force", builder.name); err != nil {
		baseErr = err
	}
	return remaining.close(baseErr)
}

func svcDockerMockCLI(t *testing.T, queue *[]svcDockerRunResult) *svcDockerClient {
	t.Helper()
	return &svcDockerClient{
		root:    infratest.RepoRoot(t),
		env:     map[string]string{},
		sleepFn: func(time.Duration) {},
		runFn: func(args []string, _ io.Reader) svcDockerRunResult {
			t.Helper()
			if len(*queue) == 0 {
				t.Fatalf("unexpected docker invocation: %v", args)
			}
			next := (*queue)[0]
			*queue = (*queue)[1:]
			if !reflect.DeepEqual(args, next.args) {
				t.Fatalf("docker args mismatch:\ngot:  %#v\nwant: %#v", args, next.args)
			}
			return next
		},
	}
}

func svcDockerResult(status int, stdout, stderr string, args ...string) svcDockerRunResult {
	return svcDockerRunResult{
		args:   append([]string{"docker"}, args...),
		status: status,
		stdout: []byte(stdout),
		stderr: []byte(stderr),
	}
}

func svcDockerInspection(kind, reference string, record map[string]any) svcDockerRunResult {
	if record == nil {
		return svcDockerResult(1, "[]\n", fmt.Sprintf("Error: No such %s: %s\n", kind, reference), kind, "inspect", "--", reference)
	}
	b, _ := json.Marshal([]map[string]any{record})
	return svcDockerResult(0, string(b), "", kind, "inspect", "--", reference)
}

func TestSvcDockerBasesAreCatalogsPythonAndUvByDigest(t *testing.T) {
	t.Parallel()
	dockerfile := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "toolchain", "python-images", "Dockerfile"))
	imageArgs := func(recipe string) map[string]string {
		args := map[string]string{}
		for _, m := range svcDockerArgRe.FindAllStringSubmatch(recipe, -1) {
			args[m[1]] = m[2]
		}
		return args
	}
	arguments := imageArgs(dockerfile)
	cat := infratest.LoadCatalog(t)
	pythonPin := *cat.Package(t, "python").Pin
	uvPin := *cat.Package(t, "uv").Pin
	const digest = `@sha256:[0-9a-f]{64}`
	pyRe := regexp.MustCompile(`^docker\.io/library/python:` + regexp.QuoteMeta(pythonPin) + `-slim-[a-z]+` + digest + `$`)
	if !pyRe.MatchString(arguments["PYTHON_IMAGE"]) {
		t.Fatalf("PYTHON_IMAGE = %q does not match %s", arguments["PYTHON_IMAGE"], pyRe.String())
	}
	uvRe := regexp.MustCompile(`^ghcr\.io/astral-sh/uv:` + regexp.QuoteMeta(uvPin) + digest + `$`)
	if !uvRe.MatchString(arguments["UV_IMAGE"]) {
		t.Errorf("UV_IMAGE = %q does not match %s", arguments["UV_IMAGE"], uvRe.String())
	}
	ci := infratest.ReadText(t, infratest.RepoPath(t, "ci", "pytest.Dockerfile"))
	if !maps.Equal(imageArgs(ci), arguments) {
		t.Error("pytest CI and the Python service starter must use the same pinned image inputs")
	}
}

func TestSvcDockerFrontendIsCatalogsByDigest(t *testing.T) {
	t.Parallel()
	frontend := infratest.LoadCatalog(t).Artifact(t, "dockerfile-frontend-image-linux-x64").URL
	dockerfile := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "toolchain", "python-images", "Dockerfile"))
	first, _, _ := strings.Cut(strings.ReplaceAll(dockerfile, "\r\n", "\n"), "\n")
	want := "# syntax=" + strings.TrimPrefix(frontend, "oci://")
	if first != want {
		t.Fatalf("first line = %q, want %q", first, want)
	}
}

func TestSvcDockerInspectDistinguishesMissingObjectFromExistingOne(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind       string
		diagnostic string
	}{
		{"container", "Error: No such container: fixture"},
		{"image", "Error response from daemon: No such image: fixture"},
		{"volume", "Error response from daemon: get fixture: no such volume"},
		{"network", "Error response from daemon: network fixture not found"},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			queue := []svcDockerRunResult{
				svcDockerResult(1, "[]\n", tc.diagnostic+"\n", tc.kind, "inspect", "--", "fixture"),
				svcDockerResult(0, `[{"Id":"owned"}]`+"\n", "", tc.kind, "inspect", "--", "fixture"),
			}
			docker := svcDockerMockCLI(t, &queue)
			missing, err := docker.inspect(tc.kind, "fixture")
			if err != nil || missing != nil {
				t.Fatalf("missing inspect = (%#v, %v), want (nil, nil)", missing, err)
			}
			found, err := docker.inspect(tc.kind, "fixture")
			if err != nil || !reflect.DeepEqual(found, map[string]any{"Id": "owned"}) {
				t.Fatalf("found inspect = (%#v, %v), want ({Id: owned}, nil)", found, err)
			}
			if len(queue) != 0 {
				t.Fatalf("unconsumed mock docker calls: %d", len(queue))
			}
		})
	}
}

func TestSvcDockerInspectRejectsUnsuccessfulOrEmptyIdentity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		status     int
		output     string
		diagnostic string
		expected   string
	}{
		{"daemon-unreachable", 1, "", "cannot connect to the Docker daemon", "cannot connect to the Docker daemon"},
		{"permission-denied", 1, "[]\n", "permission denied", "permission denied"},
		{"wrong-container-name", 1, "[]\n", "Error: No such container: another", "No such container: another"},
		{"nonzero-with-body", 1, `[{"Id":"owned"}]`, "Error: No such container: fixture", "No such container: fixture"},
		{"empty-list-on-zero", 0, "[]\n", "", "expected one Docker object"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			queue := []svcDockerRunResult{
				svcDockerResult(tc.status, tc.output, tc.diagnostic, "container", "inspect", "--", "fixture"),
			}
			docker := svcDockerMockCLI(t, &queue)
			_, err := docker.inspect("container", "fixture")
			if err == nil || !strings.Contains(err.Error(), tc.expected) {
				t.Fatalf("inspect err = %v, want substring %q", err, tc.expected)
			}
			if len(queue) != 0 {
				t.Fatalf("unconsumed mock docker calls: %d", len(queue))
			}
		})
	}
}

func TestSvcDockerWaitingForExecUsesStatusEvenWithNoOutput(t *testing.T) {
	t.Parallel()
	queue := []svcDockerRunResult{
		svcDockerResult(1, "partial output", "starting", "exec", "fixture", "probe"),
		svcDockerResult(0, "", "", "exec", "fixture", "probe"),
	}
	docker := svcDockerMockCLI(t, &queue)
	out, err := docker.execWhenReady("fixture", "probe")
	if err != nil {
		t.Fatalf("execWhenReady err: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("execWhenReady output = %q, want empty", string(out))
	}
	if len(queue) != 0 {
		t.Fatalf("unconsumed mock docker calls: %d", len(queue))
	}
}

func TestSvcDockerRegistryCleanupRegisteredBeforeStart(t *testing.T) {
	t.Parallel()
	validID := strings.Repeat("a", 64)
	cases := []struct {
		name      string
		container string
		failure   string
	}{
		{"success", validID, ""},
		{"start-fault", validID, "start fault"},
		{"invalid-id", "unexpected", "Invalid Docker container ID"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			createArgs := strings.Fields("container create --pull=never --name net-registry --network net --read-only " +
				"--user 65534:65534 --cap-drop=ALL " +
				"--mount type=volume,source=data,target=/fixture,readonly image /fixture/registry.yml")
			queue := []svcDockerRunResult{
				svcDockerResult(0, tc.container+"\n", "", createArgs...),
			}
			if tc.container != "unexpected" {
				startStatus := 0
				startErr := ""
				if tc.failure != "" {
					startStatus = 1
					startErr = "start fault"
				}
				queue = append(queue,
					svcDockerResult(startStatus, "", startErr, "start", tc.container),
					svcDockerResult(0, "", "", "container", "rm", "--force", "--volumes", tc.container),
				)
			}
			docker := svcDockerMockCLI(t, &queue)
			var cleanup svcDockerCleanupStack
			got, err := svcDockerStartRegistry(docker, &cleanup, "net", "data", "image")
			if tc.failure != "" {
				err = cleanup.close(err)
				if err == nil || !strings.Contains(err.Error(), tc.failure) {
					t.Fatalf("expected error containing %q, got %v", tc.failure, err)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected start error: %v", err)
				}
				if got != tc.container {
					t.Fatalf("registry ID = %q, want %q", got, tc.container)
				}
				if len(queue) != 1 {
					t.Fatalf("expected 1 deferred cleanup call remaining, got %d", len(queue))
				}
				if err := cleanup.close(nil); err != nil {
					t.Fatalf("cleanup error: %v", err)
				}
			}
			if len(queue) != 0 {
				t.Fatalf("unconsumed mock docker calls: %d", len(queue))
			}
		})
	}
}

func TestSvcDockerBuilderCleansOwnedResourcesAndPreservesFailures(t *testing.T) {
	t.Parallel()
	validID := strings.Repeat("a", 64)
	cases := []struct {
		name           string
		workerID       string
		buildxFailed   bool
		remaining      bool
		workerRmFailed bool
	}{
		{"native removal", validID, false, false, false},
		{"orphan volume", "", false, true, false},
		{"failed buildx removal", validID, true, true, false},
		{"failed fallback", validID, true, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			builder := &svcDockerBuilder{
				name:          "builder",
				workerID:      tc.workerID,
				createdVolume: "",
			}
			builder.createdVolume = builder.state()
			labels := map[string]any{svcDockerBuildStateOwner: builder.name}
			var worker map[string]any
			if tc.workerID != "" {
				worker = map[string]any{"Id": tc.workerID, "Config": map[string]any{"Labels": labels}}
			}
			volume := map[string]any{"Name": builder.state(), "Labels": labels}

			buildxStatus := 0
			buildxErr := ""
			if tc.buildxFailed {
				buildxStatus = 1
				buildxErr = "native buildx failure"
			}
			queue := []svcDockerRunResult{
				svcDockerInspection("container", builder.worker(), worker),
				svcDockerInspection("volume", builder.state(), volume),
				svcDockerResult(buildxStatus, "", buildxErr, "buildx", "rm", "--force", builder.name),
			}
			if tc.workerID != "" {
				var remWorker map[string]any
				if tc.remaining {
					remWorker = worker
				}
				queue = append(queue, svcDockerInspection("container", tc.workerID, remWorker))
				if tc.remaining {
					rmStatus := 0
					rmErr := ""
					if tc.workerRmFailed {
						rmStatus = 1
						rmErr = "worker removal failure"
					}
					queue = append(queue, svcDockerResult(rmStatus, "", rmErr, "container", "rm", "--force", "--volumes", tc.workerID))
					if !tc.workerRmFailed {
						queue = append(queue, svcDockerInspection("container", tc.workerID, nil))
					}
				}
			}
			var remVol map[string]any
			if tc.remaining {
				remVol = volume
			}
			queue = append(queue, svcDockerInspection("volume", builder.state(), remVol))
			if tc.remaining {
				queue = append(queue,
					svcDockerResult(0, "", "", "volume", "rm", builder.state()),
					svcDockerInspection("volume", builder.state(), nil),
				)
			}

			docker := svcDockerMockCLI(t, &queue)
			if tc.buildxFailed {
				underlying := errors.New("underlying solve failure")
				var cleanup svcDockerCleanupStack
				cleanup.push(func() error { return svcDockerRemoveBuilder(docker, builder) })
				err := cleanup.close(underlying)
				wantMsg := "native buildx failure"
				if tc.workerRmFailed {
					wantMsg = "worker removal failure"
				}
				if err == nil || !strings.Contains(err.Error(), wantMsg) {
					t.Fatalf("err = %v, want substring %q", err, wantMsg)
				}
				var chained *svcDockerChainedError
				if !errors.As(err, &chained) {
					t.Fatalf("expected chained error, got %T: %v", err, err)
				}
				if tc.workerRmFailed {
					// Outer error is removeBuilder's worker removal failure -> inner context is buildx failure;
					// outer cleanup stack context is the underlying solve failure.
					var removeChained *svcDockerChainedError
					if !errors.As(chained.err, &removeChained) {
						t.Fatalf("expected inner chained buildx error, got %T: %v", chained.err, chained.err)
					}
					if !strings.Contains(removeChained.context.Error(), "native buildx failure") {
						t.Fatalf("expected native buildx failure in context, got %v", removeChained.context)
					}
					if !errors.Is(err, underlying) {
						t.Fatalf("expected underlying solve failure preserved in error chain: %v", err)
					}
				} else {
					if !strings.Contains(chained.err.Error(), "native buildx failure") {
						t.Fatalf("expected native buildx failure, got %v", chained.err)
					}
					if chained.context != underlying {
						t.Fatalf("expected underlying solve failure as context, got %v", chained.context)
					}
				}
			} else {
				if err := svcDockerRemoveBuilder(docker, builder); err != nil {
					t.Fatalf("removeBuilder failed: %v", err)
				}
			}
			if len(queue) != 0 {
				t.Fatalf("unconsumed mock docker calls: %d", len(queue))
			}
		})
	}
}

func TestSvcDockerBuilderDeclinesUncorroboratedOwnership(t *testing.T) {
	t.Parallel()
	reasons := []string{
		"unknown worker",
		"replaced worker",
		"unknown volume",
		"foreign volume",
		"wrong volume identity",
	}
	for _, reason := range reasons {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			builder := &svcDockerBuilder{name: "builder"}
			labels := map[string]any{svcDockerBuildStateOwner: builder.name}
			var queue []svcDockerRunResult
			if strings.HasSuffix(reason, "worker") {
				if reason == "replaced worker" {
					builder.workerID = strings.Repeat("a", 64)
				}
				replacement := map[string]any{"Id": strings.Repeat("b", 64), "Config": map[string]any{"Labels": labels}}
				queue = append(queue, svcDockerInspection("container", builder.worker(), replacement))
				if builder.workerID != "" {
					queue = append(queue, svcDockerInspection("container", builder.workerID, nil))
				}
				docker := svcDockerMockCLI(t, &queue)
				err := svcDockerRemoveBuilder(docker, builder)
				if err == nil || !strings.Contains(err.Error(), "Cannot corroborate worker ID") {
					t.Fatalf("expected worker corroboration error, got %v", err)
				}
			} else {
				volume := map[string]any{"Name": builder.state(), "Labels": labels}
				if reason != "unknown volume" {
					builder.createdVolume = builder.state()
				}
				if reason == "foreign volume" {
					labels[svcDockerBuildStateOwner] = "another"
				}
				if reason == "wrong volume identity" {
					volume["Name"] = "another"
				}
				queue = append(queue,
					svcDockerInspection("container", builder.worker(), nil),
					svcDockerInspection("volume", builder.state(), volume),
				)
				if builder.createdVolume != "" {
					queue = append(queue, svcDockerInspection("volume", builder.state(), volume))
				}
				docker := svcDockerMockCLI(t, &queue)
				err := svcDockerRemoveBuilder(docker, builder)
				if err == nil || !strings.Contains(err.Error(), builder.state()) {
					t.Fatalf("expected volume corroboration error naming %q, got %v", builder.state(), err)
				}
			}
			if len(queue) != 0 {
				t.Fatalf("unconsumed mock docker calls: %d", len(queue))
			}
		})
	}
}

func svcDockerPythonExecutable(t *testing.T) string {
	t.Helper()
	if py := os.Getenv("UV_PYTHON"); py != "" {
		return py
	}
	venvPy := infratest.RepoPath(t, ".venv", "bin", "python")
	if runtime.GOOS == "windows" {
		venvPy = infratest.RepoPath(t, ".venv", "Scripts", "python.exe")
	}
	if info, err := os.Stat(venvPy); err == nil && !info.IsDir() {
		return venvPy
	}
	for _, candidate := range []string{"python3", "python"} {
		if path, err := exec.LookPath(candidate); err == nil {
			return path
		}
	}
	t.Fatalf("no Python executable found for service dockerfile test")
	return ""
}

func svcDockerCommitService(t *testing.T, tmpDir string, offline bool) (string, string) {
	t.Helper()
	project := filepath.Join(tmpDir, "service")
	for _, pkgDir := range []string{"src/demo_service", "contracts/src/demo_contracts"} {
		if err := os.MkdirAll(filepath.Join(project, filepath.FromSlash(pkgDir)), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", pkgDir, err)
		}
	}
	dockerfileSrc := infratest.RepoPath(t, "scaffold", "templates", "toolchain", "python-images", "Dockerfile")
	dockerignoreSrc := infratest.RepoPath(t, "scaffold", "templates", "starter", "python-service", "Dockerfile.dockerignore")
	infratest.WriteText(t, filepath.Join(project, "Dockerfile"), infratest.ReadText(t, dockerfileSrc))
	infratest.WriteText(t, filepath.Join(project, "Dockerfile.dockerignore"), infratest.ReadText(t, dockerignoreSrc))

	fixtureDir := infratest.RepoPath(t, "provision", "internal", "contract", "testdata", "python-service")
	constraints := infratest.PrepareServiceWheelsFrom(t, fixtureDir, project, offline)
	var backends []string
	for _, req := range constraints {
		if strings.HasPrefix(req, "hatchling==") {
			backends = append(backends, req)
		}
	}
	if len(backends) != 1 {
		t.Fatalf("expected 1 hatchling constraint, got %v", backends)
	}
	constraintsJSON, err := json.Marshal(constraints)
	if err != nil {
		t.Fatalf("marshal constraints: %v", err)
	}
	hatchling := fmt.Sprintf("[build-system]\nrequires = [%q]\nbuild-backend = \"hatchling.build\"\n", backends[0])
	infratest.WriteText(t, filepath.Join(project, "pyproject.toml"),
		"[project]\nname = \"demo-service\"\nversion = \"0.1.0\"\nrequires-python = \">=3.14\"\n"+
			"dependencies = [\"demo-contracts\"]\n[project.scripts]\ndemo-service = \"demo_service:main\"\n"+
			"[tool.uv.sources]\ndemo-contracts = { path = \"contracts\" }\n"+
			hatchling+
			"\n[tool.uv]\nno-index = true\nfind-links = [\"fixture-wheels\"]\n"+
			"build-constraint-dependencies = "+string(constraintsJSON)+"\n")
	infratest.WriteText(t, filepath.Join(project, "contracts", "pyproject.toml"),
		"[project]\nname = \"demo-contracts\"\nversion = \"0.2.0\"\nrequires-python = \">=3.14\"\n"+hatchling)
	infratest.WriteText(t, filepath.Join(project, "contracts", "src", "demo_contracts", "__init__.py"), "GREETING = \"contracts\"\n")
	infratest.WriteText(t, filepath.Join(project, "src", "demo_service", "__init__.py"),
		"import os\n\nimport demo_contracts\n\n\ndef main() -> None:\n"+
			"    print(demo_contracts.GREETING, demo_contracts.__file__, os.getuid())\n")
	infratest.WriteText(t, filepath.Join(project, "version.txt"), "v0.1.0\n")

	bake := map[string]any{
		"target": map[string]any{
			"service": map[string]any{
				"context":    ".",
				"dockerfile": "Dockerfile",
				"args":       map[string]any{"ENTRYPOINT": "demo-service"},
			},
		},
	}
	infratest.WriteJSON(t, filepath.Join(project, "docker-bake.json"), bake)

	descriptor := map[string]any{
		"schema":    1,
		"bake_file": "docker-bake.json",
		"images": map[string]any{
			"service": map[string]any{
				"repository": "registry.example.invalid/test/python-service",
				"build_paths": []string{
					"Dockerfile",
					"Dockerfile.dockerignore",
					"pyproject.toml",
					"uv.lock",
					"fixture-wheels",
					"src",
					"contracts",
				},
			},
		},
	}
	infratest.WriteJSON(t, filepath.Join(project, ".keroack", "images.json"), descriptor)

	locked := infratest.TryCmd(t, infratest.CmdOptions{
		Dir:     project,
		Timeout: 120 * time.Second,
		FullEnv: map[string]string{
			"PATH":         os.Getenv("PATH"),
			"HOME":         tmpDir,
			"UV_CACHE_DIR": filepath.Join(tmpDir, "uv"),
		},
	}, "uv", "lock", "--offline", "--no-python-downloads", "--python", svcDockerPythonExecutable(t))
	if locked.ExitCode != 0 {
		t.Fatalf("uv lock failed (exit %d): %s", locked.ExitCode, locked.Stderr)
	}

	var lockDoc struct {
		Packages []struct {
			Name   string         `toml:"name"`
			Source map[string]any `toml:"source"`
		} `toml:"package"`
	}
	if _, err := toml.Decode(infratest.ReadText(t, filepath.Join(project, "uv.lock")), &lockDoc); err != nil {
		t.Fatalf("decode uv.lock: %v", err)
	}
	gotSources := map[string]map[string]any{}
	for _, pkg := range lockDoc.Packages {
		gotSources[pkg.Name] = pkg.Source
	}
	wantSources := map[string]map[string]any{
		"demo-contracts": {"directory": "contracts"},
		"demo-service":   {"editable": "."},
	}
	if !reflect.DeepEqual(gotSources, wantSources) {
		t.Fatalf("uv.lock package sources = %#v, want %#v", gotSources, wantSources)
	}
	infratest.Git(t, project, "init", "-q", "-b", "main")
	return project, infratest.GitCommitAll(t, project, "service")
}

func svcDockerDescriptorFromMap(t *testing.T, m map[string]any) infratest.OCIDescriptor {
	t.Helper()
	digest, _ := m["digest"].(string)
	sizeF, _ := m["size"].(float64)
	desc := infratest.OCIDescriptor{Digest: digest, Size: int64(sizeF)}
	if err := desc.Validate(); err != nil {
		t.Fatalf("invalid OCI descriptor %#v: %v", m, err)
	}
	return desc
}

func svcDockerVerifiedExport(t *testing.T, docker *svcDockerClient, tag, progress, archive string) infratest.OCIDescriptor {
	t.Helper()
	image, err := docker.inspect("image", tag)
	if err != nil || image == nil {
		t.Fatalf("inspect image %s: (%#v, %v)", tag, image, err)
	}
	rawDesc, ok := image["Descriptor"].(map[string]any)
	if !ok || len(rawDesc) == 0 {
		t.Fatalf("Docker must expose the loaded OCI descriptor: %#v", image)
	}
	nativeSet := map[string]bool{}
	for _, m := range svcDockerExportManifestRe.FindAllStringSubmatch(progress, -1) {
		nativeSet[m[1]] = true
	}
	descriptor := svcDockerDescriptorFromMap(t, rawDesc)
	if rawDesc["mediaType"] != infratest.OCIManifestMediaType {
		t.Fatalf("descriptor mediaType = %#v, want %q", rawDesc["mediaType"], infratest.OCIManifestMediaType)
	}
	if !reflect.DeepEqual(nativeSet, map[string]bool{descriptor.Digest: true}) {
		t.Fatalf("exported manifests %v != {%s}", nativeSet, descriptor.Digest)
	}
	imgCfg := image["Config"].(map[string]any)
	if imgCfg["User"] != "10001:10001" {
		t.Fatalf("image User = %#v, want 10001:10001", imgCfg["User"])
	}
	if _, err := docker.call("image", "save", "--platform", "linux/amd64", "--output", archive, tag); err != nil {
		t.Fatalf("docker image save: %v", err)
	}
	defer func() { _ = os.Remove(archive) }()

	// Read archive members indexed by path.
	f, err := os.Open(archive)
	if err != nil {
		t.Fatalf("open archive %s: %v", archive, err)
	}
	defer f.Close()
	members := map[string]struct {
		size   int64
		sha256 string
		data   []byte
	}{}
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read tar header: %v", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := strings.TrimPrefix(filepath.ToSlash(hdr.Name), "./")
		hasher := sha256.New()
		var buf bytes.Buffer
		var w io.Writer = hasher
		// Keep JSON index/manifests/configs in memory; stream large layers directly to sha256.
		if hdr.Size <= 4*1024*1024 {
			w = io.MultiWriter(hasher, &buf)
		}
		n, err := io.Copy(w, tr)
		if err != nil {
			t.Fatalf("read tar member %s: %v", name, err)
		}
		members[name] = struct {
			size   int64
			sha256 string
			data   []byte
		}{size: n, sha256: hex.EncodeToString(hasher.Sum(nil)), data: buf.Bytes()}
	}

	checkedBlob := func(record infratest.OCIDescriptor) []byte {
		t.Helper()
		key := "blobs/sha256/" + record.Hex()
		m, ok := members[key]
		if !ok {
			t.Fatalf("archive missing %s", key)
		}
		if m.size != record.Size {
			t.Fatalf("%s size = %d, want %d", key, m.size, record.Size)
		}
		if m.sha256 != record.Hex() {
			t.Fatalf("%s sha256 = %s, want %s", key, m.sha256, record.Hex())
		}
		return m.data
	}

	indexMember, ok := members["index.json"]
	if !ok {
		t.Fatalf("archive missing index.json")
	}
	var indexDoc struct {
		Manifests []map[string]any `json:"manifests"`
	}
	if err := json.Unmarshal(indexMember.data, &indexDoc); err != nil {
		t.Fatalf("unmarshal index.json: %v", err)
	}
	if len(indexDoc.Manifests) != 1 {
		t.Fatalf("expected 1 index manifest, got %d", len(indexDoc.Manifests))
	}
	entry := indexDoc.Manifests[0]
	if svcDockerDescriptorFromMap(t, entry) != descriptor {
		t.Fatalf("index entry %#v != %#v", entry, descriptor)
	}
	if entry["mediaType"] != infratest.OCIManifestMediaType {
		t.Fatalf("index entry mediaType = %#v, want %q", entry["mediaType"], infratest.OCIManifestMediaType)
	}

	manifestRaw := checkedBlob(descriptor)
	var manifestDoc map[string]any
	if err := json.Unmarshal(manifestRaw, &manifestDoc); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if manifestDoc["mediaType"] != infratest.OCIManifestMediaType {
		t.Fatalf("manifest mediaType = %#v", manifestDoc["mediaType"])
	}
	configDesc := svcDockerDescriptorFromMap(t, manifestDoc["config"].(map[string]any))
	configSet := map[string]bool{}
	for _, m := range svcDockerExportConfigRe.FindAllStringSubmatch(progress, -1) {
		configSet[m[1]] = true
	}
	if !reflect.DeepEqual(configSet, map[string]bool{configDesc.Digest: true}) {
		t.Fatalf("exported config digests %v != {%s}", configSet, configDesc.Digest)
	}
	configRaw := checkedBlob(configDesc)
	var configDoc map[string]any
	if err := json.Unmarshal(configRaw, &configDoc); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	if configDoc["config"].(map[string]any)["User"] != "10001:10001" {
		t.Fatalf("config User = %#v, want 10001:10001", configDoc["config"])
	}
	for _, rawLayer := range manifestDoc["layers"].([]any) {
		checkedBlob(svcDockerDescriptorFromMap(t, rawLayer.(map[string]any)))
	}
	return descriptor
}

func svcDockerAddTreeToTar(t *testing.T, tw *tar.Writer, src, arcRoot string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		arcName := arcRoot
		if rel != "." {
			arcName = arcRoot + "/" + filepath.ToSlash(rel)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = arcName
		if info.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		t.Fatalf("add %s to seed tar: %v", src, err)
	}
}

func TestHeavySvcDockerServiceImageBuildsAgainToOneDigestAndRunsScriptAsNonRoot(t *testing.T) {
	offline := os.Getenv("KEROACK_OFFLINE") == "1"
	_, dockerErr := exec.LookPath("docker")
	if dockerErr != nil && !offline {
		t.Skip("Docker is not installed")
	}
	if dockerErr != nil {
		t.Fatalf("The prepared offline service fixture requires Docker")
	}

	tmpDir := t.TempDir()
	docker := svcDockerNewClient(t, tmpDir)
	project, source := svcDockerCommitService(t, tmpDir, offline)
	images := infratest.ParseServiceImageInputs(t, infratest.ReadText(t, filepath.Join(project, "Dockerfile")))
	storage := filepath.Join(tmpDir, "registry")
	manifests := infratest.StageServiceRegistry(t, storage, infratest.DownloadCacheDir(t), images, offline)

	toolchain := infratest.ReadJSONMap(t, infratest.RepoPath(t, "tools", "internal", "images", "toolchain.json"))
	workerImage := toolchain["buildkit"].(string)
	registryImage := strings.TrimPrefix(infratest.LoadCatalog(t).Artifact(t, "registry-image-linux-x64").URL, "oci://")

	for _, ref := range []string{workerImage, registryImage} {
		img, err := docker.inspect("image", ref)
		if err != nil {
			t.Fatalf("inspect image %s: %v", ref, err)
		}
		if img == nil {
			if offline {
				t.Fatalf("Offline service fixture needs the pinned Docker image %s", ref)
			}
			if _, err := docker.call("image", "pull", "--platform", toolchain["platform"].(string), ref); err != nil {
				t.Fatalf("pull %s: %v", ref, err)
			}
			img, err = docker.inspect("image", ref)
			if err != nil || img == nil {
				t.Fatalf("inspect pulled image %s: (%#v, %v)", ref, img, err)
			}
		}
		desc, _ := img["Descriptor"].(map[string]any)
		_, wantDigest, _ := strings.Cut(ref, "@")
		if desc["digest"] != wantDigest {
			t.Fatalf("Expected Docker's containerd image store and pinned input %s, got %#v", ref, desc)
		}
	}

	var randBytes [12]byte
	if _, err := rand.Read(randBytes[:]); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	owner := "keroack-service-" + hex.EncodeToString(randBytes[:])
	volume := owner + "-inputs"

	type buildIdentity struct {
		sourceTree   string
		recipeSHA256 string
		descriptor   infratest.OCIDescriptor
	}
	var identities []buildIdentity

	var cleanup svcDockerCleanupStack
	defer func() {
		if err := cleanup.close(nil); err != nil {
			t.Errorf("cleanup failed: %v", err)
		}
	}()

	if _, err := docker.call("network", "create", "--internal", "--opt=com.docker.network.bridge.gateway_mode_ipv4=isolated", owner); err != nil {
		t.Fatalf("create network: %v", err)
	}
	cleanup.push(func() error {
		_, err := docker.call("network", "rm", owner)
		return err
	})
	network, err := docker.inspect("network", owner)
	if err != nil || network == nil || network["Internal"] != true {
		t.Fatalf("network %s not internal: (%#v, %v)", owner, network, err)
	}

	if _, err := docker.call("volume", "create", volume); err != nil {
		t.Fatalf("create volume: %v", err)
	}
	cleanup.push(func() error {
		_, err := docker.call("volume", "rm", volume)
		return err
	})

	infratest.WriteText(t, filepath.Join(storage, "registry.yml"), `version: 0.1
log:
  level: info
  accesslog:
    disabled: false
storage:
  filesystem:
    rootdirectory: /fixture
  maintenance:
    uploadpurging:
      enabled: false
    readonly:
      enabled: true
http:
  addr: 0.0.0.0:5000
`)
	seedPath := filepath.Join(tmpDir, "seed.tar")
	seedFile, err := os.Create(seedPath)
	if err != nil {
		t.Fatalf("create seed.tar: %v", err)
	}
	tw := tar.NewWriter(seedFile)
	svcDockerAddTreeToTar(t, tw, filepath.Join(storage, "docker"), "docker")
	svcDockerAddTreeToTar(t, tw, filepath.Join(storage, "registry.yml"), "registry.yml")
	if err := tw.Close(); err != nil {
		_ = seedFile.Close()
		t.Fatalf("close seed tar: %v", err)
	}
	if err := seedFile.Close(); err != nil {
		t.Fatalf("close seed.tar: %v", err)
	}
	seedIn, err := os.Open(seedPath)
	if err != nil {
		t.Fatalf("open seed.tar: %v", err)
	}
	_, seedErr := docker.callWithStdin(seedIn,
		"run", "--rm", "-i", "--pull=never", "--network=none", "--entrypoint=tar",
		"--mount", fmt.Sprintf("type=volume,source=%s,target=/fixture", volume),
		registryImage, "-xf", "-", "-C", "/fixture")
	_ = seedIn.Close()
	_ = os.Remove(seedPath)
	if seedErr != nil {
		t.Fatalf("seed registry volume: %v", seedErr)
	}

	registry, err := svcDockerStartRegistry(docker, &cleanup, owner, volume, registryImage)
	if err != nil {
		t.Fatalf("start registry: %v", err)
	}
	if _, err := docker.execWhenReady(registry, "wget", "-qO-", "http://127.0.0.1:5000/v2/"); err != nil {
		t.Fatalf("registry readiness: %v", err)
	}
	for _, m := range manifests {
		raw, err := docker.call("exec", registry, "wget", "-qO-",
			fmt.Sprintf("--header=Accept: %s, %s", infratest.OCIIndexMediaType, infratest.OCIManifestMediaType),
			fmt.Sprintf("http://127.0.0.1:5000/v2/%s/manifests/%s", m.Repository, m.Descriptor.Digest))
		if err != nil {
			t.Fatalf("verify staged manifest %s@%s: %v", m.Repository, m.Descriptor.Digest, err)
		}
		got := infratest.OCIDescriptor{Digest: "sha256:" + infratest.BytesSHA256(raw), Size: int64(len(raw))}
		want := infratest.OCIDescriptor{Digest: m.Descriptor.Digest, Size: m.Descriptor.Size}
		if got != want {
			t.Fatalf("staged manifest %s mismatch: got %+v, want %+v", m.Repository, got, want)
		}
	}

	container, err := docker.inspect("container", registry)
	if err != nil || container == nil {
		t.Fatalf("inspect registry container: (%#v, %v)", container, err)
	}
	address := container["NetworkSettings"].(map[string]any)["Networks"].(map[string]any)[owner].(map[string]any)["IPAddress"].(string) + ":5000"
	mirrors := filepath.Join(tmpDir, "buildkitd.toml")
	infratest.WriteText(t, mirrors, fmt.Sprintf(
		"[registry.\"docker.io\"]\nmirrors = [%q]\n[registry.\"ghcr.io\"]\nmirrors = [%q]\n[registry.%q]\nhttp = true\n",
		address, address, address))

	buildImagesScript := infratest.RepoPath(t, "tools", "cmd", "images", "build.sh")

	for _, attempt := range []int{1, 2} {
		name := fmt.Sprintf("%s-%d", owner, attempt)
		builder := &svcDockerBuilder{name: name}
		worker, state := builder.worker(), builder.state()
		localRepo := fmt.Sprintf("keroack.invalid/test/python-service/%s", name)
		receipt := filepath.Join(tmpDir, name+".json")

		if rec, err := docker.inspect("container", worker); err != nil || rec != nil {
			t.Fatalf("unexpected pre-existing worker %s: (%#v, %v)", worker, rec, err)
		}
		if rec, err := docker.inspect("volume", state); err != nil || rec != nil {
			t.Fatalf("unexpected pre-existing state volume %s: (%#v, %v)", state, rec, err)
		}
		if existingTags, err := docker.tags(localRepo); err != nil || len(existingTags) != 0 {
			t.Fatalf("unexpected pre-existing tags %v (err=%v)", existingTags, err)
		}

		if _, err := docker.call("buildx", "create", "--name", name, "--driver", "docker-container",
			"--driver-opt", "image="+workerImage, "--driver-opt", "network="+owner, "--buildkitd-config", mirrors); err != nil {
			t.Fatalf("buildx create: %v", err)
		}

		func() {
			defer func() {
				remErr := svcDockerRemoveBuilder(docker, builder)
				tags, tagErr := docker.tags(localRepo)
				if tagErr == nil {
					for _, tag := range tags {
						_, _ = docker.call("image", "rm", tag)
					}
				}
				if remErr != nil {
					t.Errorf("remove builder %s: %v", name, remErr)
				}
			}()

			label := fmt.Sprintf("%s=%s", svcDockerBuildStateOwner, name)
			createdOut, err := docker.call("volume", "create", "--label", label, state)
			if err != nil {
				t.Fatalf("create builder volume: %v", err)
			}
			createdVolume := strings.TrimSpace(string(createdOut))
			if createdVolume != state {
				t.Fatalf("created volume = %q, want %q", createdVolume, state)
			}
			builder.createdVolume = createdVolume

			workerID, err := docker.createContainer(
				"--pull=never",
				"--name", worker,
				"--network", owner,
				"--dns", "127.0.0.1",
				"--privileged",
				"--label", label,
				"--mount", fmt.Sprintf("type=volume,source=%s,target=/var/lib/buildkit,volume-nocopy", state),
				workerImage,
				"--config", "/fixture-buildkitd.toml",
			)
			if err != nil {
				t.Fatalf("create buildkit worker: %v", err)
			}
			builder.workerID = workerID
			if _, err := docker.call("cp", mirrors, workerID+":/fixture-buildkitd.toml"); err != nil {
				t.Fatalf("copy buildkitd.toml: %v", err)
			}
			if _, err := docker.call("start", workerID); err != nil {
				t.Fatalf("start worker: %v", err)
			}
			running, err := builder.inspectWorker(docker, worker)
			if err != nil || running == nil {
				t.Fatalf("inspect running worker: (%#v, %v)", running, err)
			}
			if running["HostConfig"].(map[string]any)["NetworkMode"] != owner {
				t.Fatalf("worker NetworkMode = %#v, want %q", running["HostConfig"], owner)
			}
			usageOut, err := docker.execWhenReady(workerID, "buildctl", "du")
			if err != nil {
				t.Fatalf("buildctl du: %v", err)
			}
			if !svcDockerBuildctlZeroDuRe.Match(usageOut) {
				t.Fatalf("expected 0B buildctl du:\n%s", string(usageOut))
			}

			now := time.Now()
			since := fmt.Sprintf("%d.%09d", now.Unix(), now.Nanosecond())
			built := infratest.TryBash(t, infratest.CmdOptions{
				Dir:     tmpDir,
				FullEnv: docker.env,
				Timeout: 300 * time.Second,
			}, buildImagesScript, "build",
				"--repository-root", project,
				"--commit-oid", source,
				"--git-ref", "refs/heads/main",
				"--builder", name,
				"--local-repository", localRepo,
				"--output", receipt,
			)
			if built.ExitCode != 0 {
				t.Fatalf("build.sh failed (exit %d):\nstdout:\n%s\nstderr:\n%s", built.ExitCode, built.Stdout, built.Stderr)
			}
			if rec, err := builder.inspectWorker(docker, worker); err != nil || rec == nil {
				t.Fatalf("worker missing after build: (%#v, %v)", rec, err)
			}
			logOut, err := docker.call("logs", "--since", since, registry)
			if err != nil {
				t.Fatalf("registry logs: %v", err)
			}
			logLines := strings.Split(strings.ReplaceAll(string(logOut), "\r\n", "\n"), "\n")
			for _, pin := range images {
				route := fmt.Sprintf("/v2/%s/manifests/%s", pin.Repository, pin.Index.Digest)
				matched := false
				for _, line := range logLines {
					if strings.Contains(line, route) && (strings.Contains(line, `" 200 `) || strings.Contains(line, "http.response.status=200")) {
						matched = true
						break
					}
				}
				if !matched {
					t.Fatalf("registry log missing 200 for %s:\n%s", route, string(logOut))
				}
			}

			recorded := infratest.ReadJSONMap(t, receipt)
			if recorded["source_commit"] != source {
				t.Fatalf("source_commit = %#v, want %q", recorded["source_commit"], source)
			}
			svc := recorded["images"].(map[string]any)["service"].(map[string]any)
			if svc["source"] != "built" || svc["published"] != false || svc["digest"] != nil {
				t.Fatalf("unexpected service receipt: %#v", svc)
			}
			tag := svc["build_input"].(string)
			gotTags, err := docker.tags(localRepo)
			if err != nil || !reflect.DeepEqual(gotTags, []string{tag}) {
				t.Fatalf("docker tags = (%v, %v), want [%s]", gotTags, err, tag)
			}
			exportedDesc := svcDockerVerifiedExport(t, docker, tag, built.Stderr, filepath.Join(tmpDir, "output.tar"))
			identities = append(identities, buildIdentity{
				sourceTree:   svc["source_tree"].(string),
				recipeSHA256: svc["recipe_sha256"].(string),
				descriptor:   exportedDesc,
			})

			runtimeName := name + "-runtime"
			runOut, runErr := func() ([]byte, error) {
				defer func() {
					rec, err := docker.inspect("container", runtimeName)
					if err == nil && rec != nil {
						labels, _ := rec["Config"].(map[string]any)["Labels"].(map[string]any)
						if labels[svcDockerBuildStateOwner] != name {
							t.Errorf("unexpected runtime owner label: %#v", labels)
						}
						_, _ = docker.call("container", "rm", "--force", "--volumes", runtimeName)
					}
				}()
				return docker.call("run", "--pull=never", "--rm", "--network=none", "--name", runtimeName, "--label", label, tag)
			}()
			if runErr != nil {
				t.Fatalf("run built service image: %v", runErr)
			}
			fields := strings.Fields(string(runOut))
			if len(fields) != 3 {
				t.Fatalf("unexpected runtime output %q", string(runOut))
			}
			greeting, location, uid := fields[0], fields[1], fields[2]
			if greeting != "contracts" || uid != "10001" {
				t.Fatalf("(greeting, uid) = (%q, %q), want (contracts, 10001)", greeting, uid)
			}
			if !strings.HasPrefix(location, "/opt/runtime/lib/python3.14/site-packages/demo_contracts/") {
				t.Fatalf("unexpected demo_contracts location %q", location)
			}
		}()
	}

	if len(identities) != 2 || identities[0] != identities[1] {
		t.Fatalf("rebuilt image identities differ:\n1: %+v\n2: %+v", identities[0], identities[1])
	}
}
