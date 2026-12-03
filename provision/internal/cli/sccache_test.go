package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/sccache"
)

type frontendLauncher struct {
	run    func(context.Context, bool, sccache.Invocation) (int, error)
	ensure func(context.Context, bool, []string) error
	stop   func(context.Context, []string) error
}

func (l frontendLauncher) Run(ctx context.Context, guest bool, in sccache.Invocation) (int, error) {
	return l.run(ctx, guest, in)
}
func (l frontendLauncher) Ensure(ctx context.Context, guest bool, env []string) error {
	return l.ensure(ctx, guest, env)
}
func (l frontendLauncher) Stop(ctx context.Context, env []string) error {
	return l.stop(ctx, env)
}

func TestSccacheLifecycleUsesManagedOwnerOperations(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env := []string{"CALLER=λ", "SCCACHE_CACHE_SIZE=ignored-by-launcher"}
	for _, operation := range []string{"--start-server", "--stop-server"} {
		t.Run(operation, func(t *testing.T) {
			calls := 0
			control := func(got context.Context, gotEnv []string) error {
				calls++
				if got != ctx || !slices.Equal(gotEnv, env) {
					t.Fatalf("lifecycle lost caller context/environment: %v", gotEnv)
				}
				return nil
			}
			l := frontendLauncher{}
			if operation == "--start-server" {
				l.ensure = func(ctx context.Context, guest bool, env []string) error {
					if guest {
						t.Fatal("owner ensure became guest attachment")
					}
					return control(ctx, env)
				}
			} else {
				l.stop = control
			}
			status, err := runSccache(ctx, l, false, sccache.Invocation{Args: []string{operation}, Env: env})
			if status != 0 || err != nil || calls != 1 {
				t.Fatalf("managed lifecycle: status=%d err=%v calls=%d", status, err, calls)
			}
		})
	}
}

func TestSccacheGuestLifecycleRefusedBeforeLauncherEffects(t *testing.T) {
	for _, operation := range []string{"--start-server", "--stop-server"} {
		status, err := runSccache(context.Background(), frontendLauncher{}, true, sccache.Invocation{Args: []string{operation}})
		var refusal Error
		if status != 1 || !errors.As(err, &refusal) || !strings.Contains(err.Error(), "guest") {
			t.Fatalf("guest %s: status=%d err=%v", operation, status, err)
		}
	}
}

func TestSccacheCompilerBoundaryStreamsAndChildStatus(t *testing.T) {
	for _, args := range [][]string{
		{"cc", "--start-server", "", "雪", "--", "--stop-server"},
		{"--", "--stop-server", "", "λ"},
		{"", "--start-server"},
		{"--show-stats", "--stats-format", "json"},
	} {
		for _, guest := range []bool{false, true} {
			ctx, cancel := context.WithCancel(context.Background())
			var stdout, stderr bytes.Buffer
			in := sccache.Invocation{Args: args, Env: []string{"CALLER=雪", "EMPTY="}, Stdin: strings.NewReader("stdin\x00λ\n"), Stdout: &stdout, Stderr: &stderr}
			calls := 0
			l := frontendLauncher{run: func(got context.Context, gotGuest bool, request sccache.Invocation) (int, error) {
				calls++
				if got != ctx || gotGuest != guest || !reflect.DeepEqual(request, in) {
					t.Fatalf("changed client invocation: %#v", request)
				}
				_, err := io.Copy(request.Stdout, request.Stdin)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = io.WriteString(request.Stderr, "compiler diagnostic λ\n")
				return 23, nil
			}}
			status, err := runSccache(ctx, l, guest, in)
			cancel()
			if status != 23 || err != nil || calls != 1 || stdout.String() != "stdin\x00λ\n" || stderr.String() != "compiler diagnostic λ\n" {
				t.Fatalf("client %q: status=%d err=%v calls=%d stdout=%q stderr=%q", args, status, err, calls, &stdout, &stderr)
			}
		}
	}
}

func TestSccacheLauncherErrorsRemainVisible(t *testing.T) {
	failure := errors.New("managed server unavailable")
	for _, cause := range []error{failure, context.Canceled, context.DeadlineExceeded} {
		for _, args := range [][]string{{"cc"}, {"--start-server"}, {"--stop-server"}} {
			l := frontendLauncher{
				run:    func(context.Context, bool, sccache.Invocation) (int, error) { return 0, cause },
				ensure: func(context.Context, bool, []string) error { return cause },
				stop:   func(context.Context, []string) error { return cause },
			}
			status, err := runSccache(context.Background(), l, false, sccache.Invocation{Args: args})
			if status != 1 || !errors.Is(err, cause) {
				t.Fatalf("%q failure: status=%d err=%v", args, status, err)
			}
		}
	}
}

func TestSccacheFailurePreservesReportedStatus(t *testing.T) {
	failure := errors.New("client failed after reporting status")
	l := frontendLauncher{run: func(context.Context, bool, sccache.Invocation) (int, error) {
		return 47, failure
	}}
	status, err := runSccache(context.Background(), l, false, sccache.Invocation{Args: []string{"cc"}})
	if status != 47 || !errors.Is(err, failure) {
		t.Fatalf("reported child failure changed: status=%d err=%v", status, err)
	}
}

func TestSccacheMalformedLifecycleUsesLauncherValidationBeforeAdmission(t *testing.T) {
	for _, args := range [][]string{
		{"--start-server", "cc"}, {"--stop-server", "--start-server"},
		{"--start-server", "--start-server"}, {"--stop-server", ""},
		{"--show-stats", "--stop-server"}, {"--start-server=true"},
		{"--stop-server=true"}, {"--dist-auth"}, {"--restart-server"},
	} {
		status, err := runSccache(context.Background(), sccache.Launcher{}, false, sccache.Invocation{Args: args})
		if status != 1 || err == nil || !strings.Contains(err.Error(), "unsupported managed sccache option") {
			t.Fatalf("malformed request %q reached admission: status=%d err=%v", args, status, err)
		}
	}
	for _, test := range []struct {
		args []string
		want string
	}{
		{nil, "missing sccache client arguments"},
		{[]string{"--"}, "missing sccache compiler after --"},
		{[]string{"--show-stats", "--stats-format", "xml"}, "invalid managed statistics format"},
	} {
		status, err := runSccache(context.Background(), sccache.Launcher{}, false, sccache.Invocation{Args: test.args})
		if status != 1 || err == nil || err.Error() != test.want {
			t.Fatalf("client validation lost: %q status=%d err=%v", test.args, status, err)
		}
	}
}

func TestSccacheServerHelperDispatchPrecedesPlatformAndCatalogAdmission(t *testing.T) {
	t.Setenv("SCCACHE_START_SERVER", "")
	var stdout, stderr bytes.Buffer
	status := RunWith([]string{"sccache-server", "/missing/raw"}, &stdout, &stderr,
		Options{GOOS: "unsupported", GOARCH: "unsupported", CatalogPath: "/missing/catalog.json"})
	if status != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "invalid sccache server helper invocation") {
		t.Fatalf("helper entered provisioning admission: status=%d stdout=%q stderr=%q", status, &stdout, &stderr)
	}
}

func TestSccacheServerHelperRequiresExactlyOneExecutable(t *testing.T) {
	defer func() {
		if failure := recover(); failure != nil {
			t.Fatalf("malformed server helper panicked: %v", failure)
		}
	}()
	for _, args := range [][]string{{"sccache-server"}, {"sccache-server", "/missing/raw", "extra"}} {
		var stdout, stderr bytes.Buffer
		status := RunWith(args, &stdout, &stderr, Options{GOOS: "unsupported", GOARCH: "unsupported"})
		if status != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "exactly one executable path") {
			t.Fatalf("malformed server helper was not rejected: args=%q status=%d stderr=%q", args, status, &stderr)
		}
	}
}

func TestSccacheManagedDispatchRequiresFixedFrontendArguments(t *testing.T) {
	runtime := engine.NewRecordingRuntime()
	var stdout, stderr bytes.Buffer
	status := RunWith([]string{"sccache", "--wrong", "--raw-executable", "/not-selected", "--", "compiler"}, &stdout, &stderr, testOptions(t, runtime))
	if status != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "requires verified --managed --raw-executable PATH -- dispatch") || len(runtime.Probes) != 0 {
		t.Fatalf("unverified frontend dispatch was not rejected: status=%d stderr=%q", status, &stderr)
	}
}

func TestSccachePackageExecutionIsExplicitAndValidated(t *testing.T) {
	for _, policy := range []string{"host", "ci"} {
		runtime := engine.NewRecordingRuntime()
		var stdout, stderr bytes.Buffer
		status := RunWith([]string{"install", "sccache", "--package-execution", policy}, &stdout, &stderr, testOptions(t, runtime))
		if status != 0 || !slices.Equal(runtime.Publications, []string{"sccache"}) {
			t.Fatalf("%s policy lost provisioning: status=%d publications=%v stderr=%s", policy, status, runtime.Publications, &stderr)
		}
	}
	for _, policy := range []string{"", "act", "HOST", "native-linux"} {
		runtime := engine.NewRecordingRuntime()
		var stdout, stderr bytes.Buffer
		status := RunWith([]string{"install", "sccache", "--package-execution", policy}, &stdout, &stderr, testOptions(t, runtime))
		if status != 1 || len(runtime.Probes) != 0 || len(runtime.Publications) != 0 || !strings.Contains(stderr.String(), "package") {
			t.Fatalf("invalid %q policy reached runtime: status=%d stderr=%s", policy, status, &stderr)
		}
	}
}

func TestSccachePackageExecutionRejectsDuplicatesBeforeRuntime(t *testing.T) {
	for _, args := range [][]string{
		{"install", "sccache", "--package-execution", "host", "--package-execution", "ci"},
		{"verify", "sccache", "--package-execution=host", "--package-execution=host"},
		{"plan", "sccache", "--package-execution=ci", "--package-execution", "host"},
		{"env", "--package-execution", "ci", "--package-execution=ci"},
	} {
		runtime := engine.NewRecordingRuntime()
		var stdout, stderr bytes.Buffer
		status := RunWith(args, &stdout, &stderr, testOptions(t, runtime))
		if status != 1 || stdout.Len() != 0 || len(runtime.Probes) != 0 || len(runtime.Publications) != 0 || len(runtime.EnvironmentIDs) != 0 || !strings.Contains(stderr.String(), "package execution accepts one") {
			t.Fatalf("duplicate package policy reached runtime: args=%q status=%d runtime=%+v stdout=%q stderr=%q", args, status, runtime, &stdout, &stderr)
		}
	}
}
