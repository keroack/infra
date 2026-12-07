package strategy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

func directFixture(t *testing.T, id string) (*Production, catalog.Package, catalog.Artifact, string) {
	t.Helper()
	artifact, server := serveBytes(t, []byte("pinned executable"))
	name := id
	if hostIsWindows() {
		name += ".exe"
	}
	artifact.ID, artifact.InstalledExecutable = id, &name
	layout := testLayout(t)
	layout.Packages = filepath.Join(layout.Home, "-packages")
	pkg := catalog.Package{ID: id, Strategy: "direct-executable", Artifacts: []string{id}, Pin: ptr("2.37.1"), RootUnit: ptr(id), Probe: catalog.Probe{Kind: catalog.ProbeCommandVersion, Executable: id}}
	pkg = validTestPackage(pkg, artifact.Platform)
	cat := &catalog.Catalog{
		Artifacts: map[string]catalog.Artifact{id: artifact},
		Packages:  map[string]catalog.Package{id: pkg},
		RootUnits: map[string]catalog.RootUnit{id: {ID: id}},
	}
	production := newTestProduction(cat, layout)
	production.HTTP = server.Client()
	production.RunProbe = func(context.Context, string, []string) (CommandResult, error) {
		return CommandResult{Stdout: "2.37.1\n"}, nil
	}
	root, err := layout.packageRoot(cat, pkg, hostPlatform(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result := production.installPackage(pkg, hostPlatform(), nil, nil); !result.Installed {
		t.Fatalf("install fixture: %#v", result)
	}
	return production, pkg, artifact, root
}

func TestDirectExecutableRejectsUnverifiedStateWithoutExecutionOrMutation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(*testing.T, string, string)
		state  engine.ProbeState
		detail string
	}{
		{"missing receipt", func(t *testing.T, root, _ string) { mustRemove(t, filepath.Join(root, "receipt")) }, engine.ProbeMismatch, "receipt"},
		{"wrong receipt", func(t *testing.T, root, _ string) {
			writeDirectTest(t, filepath.Join(root, "receipt"), strings.Repeat("0", 64)+"\n")
		}, engine.ProbeMismatch, "receipt"},
		{"extra receipt bytes", func(t *testing.T, root, _ string) {
			body, err := os.ReadFile(filepath.Join(root, "receipt"))
			if err != nil {
				t.Fatal(err)
			}
			writeDirectTest(t, filepath.Join(root, "receipt"), string(body)+"extra")
		}, engine.ProbeMismatch, "receipt"},
		{"changed owned executable", func(t *testing.T, root, name string) { writeDirectTest(t, filepath.Join(root, name), "tampered") }, engine.ProbeMismatch, "checksum"},
		{"unowned executable", func(t *testing.T, root, name string) {
			writeDirectTest(t, filepath.Join(root, name), "user file")
			mustRemove(t, filepath.Join(root, "receipt"))
		}, engine.ProbeBlocked, "unowned"},
		{"unowned receipt", func(t *testing.T, root, name string) {
			mustRemove(t, filepath.Join(root, name))
			writeDirectTest(t, filepath.Join(root, "receipt"), "user file")
		}, engine.ProbeBlocked, "unowned"},
		{"nonregular receipt", func(t *testing.T, root, _ string) {
			mustRemove(t, filepath.Join(root, "receipt"))
			if err := os.Mkdir(filepath.Join(root, "receipt"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, engine.ProbeBlocked, "unsafe"},
	} {
		t.Run(test.name, func(t *testing.T) {
			production, pkg, artifact, root := directFixture(t, "direnv")
			test.change(t, root, *artifact.InstalledExecutable)
			before := directTree(t, root)
			production.RunProbe = func(context.Context, string, []string) (CommandResult, error) {
				t.Fatal("unverified executable was run")
				return CommandResult{}, nil
			}
			probe := production.probePackage(pkg, hostPlatform(), nil)
			if probe.State != test.state || !strings.Contains(probe.Detail, test.detail) {
				t.Fatalf("probe = %#v", probe)
			}
			if after := directTree(t, root); !reflect.DeepEqual(before, after) {
				t.Fatalf("verification mutated files: before=%v after=%v", before, after)
			}
			if test.state == engine.ProbeBlocked {
				result := production.installPackage(pkg, hostPlatform(), nil, nil)
				if !result.Blocked || !reflect.DeepEqual(before, directTree(t, root)) {
					t.Fatalf("install did not preserve blocked state: %#v", result)
				}
			}
		})
	}
}

// Compose installs, through the engine's transaction and publication, its pinned bytes alone: a
// wrong or truncated response leaves a clean install without an executable, a receipt or a
// published path, and an earlier verified installation in the root it would replace as it was; a
// retry that receives the pinned bytes installs and publishes them.
func TestOptInDirectExecutablesInstallAndPublishOnlyPinnedBytes(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux-x64 direct-executable catalog check")
	}
	const platform = "linux-x64"
	for _, tool := range []struct {
		id, pin, earlierPin string
	}{
		{"docker-compose", "5.7.0", "5.6.0"},
		{"b2", "5.0.4", "5.0.3"},
		{"talosctl", "1.14.6", "1.14.5"},
	} {
		t.Run(tool.id, func(t *testing.T) {
			pinned := []byte("synthetic " + tool.id + " " + tool.pin + ", never run")
			earlierBytes := []byte("synthetic earlier " + tool.id)
			for _, earlier := range []bool{false, true} {
				for _, response := range []string{"wrong", "truncated"} {
					t.Run(fmt.Sprintf("%s, earlier %v", response, earlier), func(t *testing.T) {
						var answer atomic.Value
						answer.Store("pinned")
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
							switch answer.Load() {
							case "earlier":
								_, _ = w.Write(earlierBytes)
							case "wrong":
								_, _ = w.Write(bytes.Repeat([]byte("x"), len(pinned)))
							case "truncated":
								w.Header().Set("Content-Length", strconv.Itoa(len(pinned)))
								_, _ = w.Write(pinned[:len(pinned)/2])
							default:
								_, _ = w.Write(pinned)
							}
						}))
						defer server.Close()
						cat, err := catalog.Load("../../catalog.json")
						if err != nil {
							t.Fatal(err)
						}
						pkg, ok := cat.Packages[tool.id]
						if !ok {
							t.Fatalf("catalog lacks package %q", tool.id)
						}
						artifact := cat.Artifacts[tool.id+"-"+platform]
						artifact.URL = server.URL
						p := newTestProduction(cat, testLayout(t))
						p.HTTP = server.Client()
						pathFile := filepath.Join(p.Layout.Home, "github-path")
						t.Setenv("GITHUB_ENV", filepath.Join(p.Layout.Home, "github-env"))
						t.Setenv("GITHUB_PATH", pathFile)
						p.Publisher.Target = PublisherGitHub
						diagnostics := &bytes.Buffer{}
						e := engine.Engine{Catalog: cat, Platform: platform, Runtime: p, Stderr: diagnostics}
						request := engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionCapabilities, Capabilities: []string{tool.id}}
						install := func(payload []byte, pin string) (engine.Summary, error) {
							artifact.SHA256, pkg.Pin = sha256Hex(payload), &pin
							cat.Artifacts[artifact.ID], cat.Packages[pkg.ID] = artifact, pkg
							return e.Execute(request)
						}
						if earlier {
							request.Roots = map[string]string{tool.id: filepath.Join(p.Layout.Home, tool.id)}
							answer.Store("earlier")
							if result, err := install(earlierBytes, tool.earlierPin); err != nil || result.Failures != 0 {
								t.Fatalf("earlier install: %#v %v %s", result, err, e.Stderr)
							}
						}
						root, err := p.Layout.packageRoot(cat, pkg, platform, request.Roots)
						if err != nil {
							t.Fatal(err)
						}
						before, published := map[string]string{}, readOptional(t, pathFile)
						if earlier {
							before = directTree(t, root)
						}
						answer.Store(response)
						want := map[string]string{"wrong": "checksum mismatch", "truncated": "unexpected EOF"}[response]
						if result, err := install(pinned, tool.pin); err == nil && result.Failures == 0 || !strings.Contains(diagnostics.String(), want) {
							t.Fatalf("%s response: %#v %v %s", response, result, err, diagnostics)
						}
						if earlier && !reflect.DeepEqual(directTree(t, root), before) {
							t.Fatalf("the earlier installation changed: %v", directTree(t, root))
						}
						for _, name := range []string{tool.id, "receipt"} {
							if _, err := os.Lstat(filepath.Join(root, name)); !earlier && !errors.Is(err, os.ErrNotExist) {
								t.Fatalf("a refused response left an entry at %s: %v", name, err)
							}
						}
						if readOptional(t, pathFile) != published {
							t.Fatalf("a refused response published %q", readOptional(t, pathFile))
						}
						answer.Store("pinned")
						if result, err := install(pinned, tool.pin); err != nil || result.Failures != 0 {
							t.Fatalf("retry: %#v %v %s", result, err, e.Stderr)
						}
						body, _ := os.ReadFile(filepath.Join(root, tool.id))
						// The retry's own record: what it appended, not a line an earlier install left.
						appended, recorded := strings.CutPrefix(readOptional(t, pathFile), published)
						if string(body) != string(pinned) || p.Probe(pkg, platform, request.Roots).State != engine.ProbeReady || !recorded || appended != root+"\n" {
							t.Fatalf("retry installed %q, published %q after %q", body, appended, published)
						}
					})
				}
			}
		})
	}
}

// readOptional is path's text, empty where it is absent.
func readOptional(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(body)
}

func TestDirectExecutableRepairsOwnedBytesAndReceipt(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"buf", "direnv", "jq", "kubectl"} {
		t.Run(id, func(t *testing.T) {
			production, pkg, artifact, root := directFixture(t, id)
			writeDirectTest(t, filepath.Join(root, *artifact.InstalledExecutable), "corrupted")
			if result := production.installPackage(pkg, hostPlatform(), nil, nil); !result.Installed {
				t.Fatalf("owned repair failed: %#v", result)
			}
			writeDirectTest(t, filepath.Join(root, "receipt"), "corrupted receipt")
			production.HTTP = &http.Client{Transport: directRejectNetwork{}}
			if result := production.installPackage(pkg, hostPlatform(), nil, nil); !result.Installed {
				t.Fatalf("offline receipt repair failed: %#v", result)
			}
			if probe := production.probePackage(pkg, hostPlatform(), nil); probe.State != engine.ProbeReady {
				t.Fatalf("repaired probe: %#v", probe)
			}
		})
	}
}

func TestDirectExecutableRepairsPermissionsWithoutChangingLinkedFile(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable permissions do not apply on Windows")
	}
	for _, mode := range []os.FileMode{0o644, 0o641} {
		t.Run(fmt.Sprintf("%o", mode), func(t *testing.T) {
			production, pkg, artifact, root := directFixture(t, "direnv")
			path := filepath.Join(root, *artifact.InstalledExecutable)
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(production.Layout.Home, "user hardlink")
			if err := os.Link(path, link); err != nil {
				t.Fatal(err)
			}
			before := directTree(t, production.Layout.Home)
			probe := production.probePackage(pkg, hostPlatform(), nil)
			executableForRoot := mode == 0o641 && os.Geteuid() == 0
			if executableForRoot {
				if probe.State != engine.ProbeReady {
					t.Fatalf("root execute access probe: %#v", probe)
				}
			} else if probe.State != engine.ProbeMismatch || !strings.Contains(probe.Detail, "permission") {
				t.Fatalf("permission probe: %#v", probe)
			}
			if !reflect.DeepEqual(before, directTree(t, production.Layout.Home)) {
				t.Fatal("verify repaired permissions")
			}
			production.HTTP = &http.Client{Transport: directRejectNetwork{}}
			if result := production.installPackage(pkg, hostPlatform(), nil, nil); !result.Installed {
				t.Fatalf("permission repair: %#v", result)
			}
			info, err := os.Stat(link)
			if err != nil || info.Mode().Perm() != mode {
				t.Fatalf("permission repair modified another hardlink: %v %v", info, err)
			}
			if probe := production.probePackage(pkg, hostPlatform(), nil); probe.State != engine.ProbeReady {
				t.Fatalf("repaired permissions: %#v", probe)
			}
		})
	}
}

func TestDirectExecutableRechecksReceiptOwnershipAfterProbe(t *testing.T) {
	t.Parallel()
	production, pkg, artifact, root := directFixture(t, "direnv")
	path := filepath.Join(root, *artifact.InstalledExecutable)
	production.RunProbe = func(context.Context, string, []string) (CommandResult, error) {
		mustRemove(t, path)
		writeDirectTest(t, filepath.Join(root, "receipt"), "concurrent unowned receipt")
		return CommandResult{Stdout: "2.37.1\n"}, nil
	}
	production.HTTP = &http.Client{Transport: directRejectNetwork{}}
	result := production.installPackage(pkg, hostPlatform(), nil, nil)
	if !result.Blocked || !strings.Contains(result.Detail, "unowned") {
		t.Fatalf("fresh unowned receipt was not rejected: %#v", result)
	}
	if body := readText(t, filepath.Join(root, "receipt")); body != "concurrent unowned receipt" {
		t.Fatalf("concurrent receipt was replaced: %q", body)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an executable was installed over unowned state: %v", err)
	}
}

type directRejectNetwork struct{}

func (directRejectNetwork) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected download")
}

func TestDirenvProbeRequiresPinnedVersionFromVerifiedCopy(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		result CommandResult
		err    error
		ready  bool
	}{
		{"pinned", CommandResult{Stdout: "2.37.1\n"}, nil, true},
		{"wrong version", CommandResult{Stdout: "2.0.0\n"}, nil, false},
		{"noop", CommandResult{}, nil, false},
		{"nonzero", CommandResult{Stdout: "2.37.1\n", ExitCode: 1}, nil, false},
		{"timeout", CommandResult{}, context.DeadlineExceeded, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			production, pkg, artifact, root := directFixture(t, "direnv")
			var copiedPath string
			production.RunProbe = func(ctx context.Context, name string, args []string) (CommandResult, error) {
				copiedPath = name
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > 10*time.Second || time.Until(deadline) <= 0 {
					t.Fatalf("probe has no bounded deadline")
				}
				if name == filepath.Join(root, *artifact.InstalledExecutable) || !reflect.DeepEqual(args, []string{"version"}) {
					t.Fatalf("unsafe probe invocation: %s %v", name, args)
				}
				body, err := os.ReadFile(name)
				if err != nil || sha256Hex(body) != artifact.SHA256 {
					t.Fatalf("unverified probe copy")
				}
				return test.result, test.err
			}
			probe := production.probePackage(pkg, hostPlatform(), nil)
			if (probe.State == engine.ProbeReady) != test.ready {
				t.Fatalf("probe = %#v", probe)
			}
			if copiedPath == "" {
				t.Fatal("semantic probe was skipped")
			}
			if _, err := os.Lstat(filepath.Dir(copiedPath)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("probe temporary directory retained: %v", err)
			}
		})
	}
}

func TestDirectExecutablePreservesSymlinkDestinations(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"executable", "receipt", "version", "unit", "authority"} {
		t.Run(target, func(t *testing.T) {
			production, pkg, artifact, root := directFixture(t, "jq")
			path := filepath.Join(root, *artifact.InstalledExecutable)
			switch target {
			case "receipt":
				path = filepath.Join(root, "receipt")
			case "version":
				path = root
			case "unit":
				path = filepath.Dir(root)
			case "authority":
				path = production.Layout.Packages
			}
			moved := path + "-preserved"
			if err := os.Rename(path, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, path); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink privileges unavailable: %v", err)
				}
				t.Fatal(err)
			}
			before := directTree(t, production.Layout.Home)
			if probe := production.probePackage(pkg, hostPlatform(), nil); probe.State != engine.ProbeBlocked {
				t.Fatalf("unsafe probe: %#v", probe)
			}
			if result := production.installPackage(pkg, hostPlatform(), nil, nil); !result.Blocked {
				t.Fatalf("unsafe install: %#v", result)
			}
			if !reflect.DeepEqual(before, directTree(t, production.Layout.Home)) {
				t.Fatal("symlink rejection changed state")
			}
		})
	}
}

func TestDirectExecutablePreservesConcurrentReplacementAndFailedDownload(t *testing.T) {
	t.Parallel()
	for _, concurrent := range []bool{false, true} {
		t.Run(fmt.Sprint(concurrent), func(t *testing.T) {
			production, pkg, artifact, root := directFixture(t, "jq")
			path := filepath.Join(root, *artifact.InstalledExecutable)
			writeDirectTest(t, path, "broken owned file")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if concurrent {
					replacement := path + ".user"
					if err := os.WriteFile(replacement, []byte("concurrent user file"), 0o644); err != nil {
						t.Error(err)
					}
					if err := os.Rename(replacement, path); err != nil {
						t.Error(err)
					}
					_, _ = w.Write([]byte("pinned executable"))
				} else {
					_, _ = w.Write([]byte("wrong artifact"))
				}
			}))
			defer server.Close()
			artifact.URL = server.URL
			production.Catalog.Artifacts[pkg.ID] = artifact
			result := production.installPackage(pkg, hostPlatform(), nil, nil)
			if !result.Blocked {
				t.Fatalf("unsafe install succeeded: %#v", result)
			}
			expected := "broken owned file"
			if concurrent {
				expected = "concurrent user file"
			}
			body, err := os.ReadFile(path)
			if err != nil || string(body) != expected {
				t.Fatalf("existing bytes lost: %q %v", body, err)
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 2 {
				t.Fatalf("temporary download retained: %v %v", entries, err)
			}
		})
	}
}

func TestDirectExecutableRejectsOversizeWithoutPublishing(t *testing.T) {
	t.Parallel()
	payload := []byte("oversize")
	artifact, server := serveBytes(t, payload)
	limit := int64(3)
	artifact.Size = &limit
	layout := testLayout(t)
	cat := &catalog.Catalog{
		Artifacts: map[string]catalog.Artifact{"jq": artifact},
		RootUnits: map[string]catalog.RootUnit{"jq": {ID: "jq"}},
	}
	production := newTestProduction(cat, layout)
	production.HTTP = server.Client()
	pkg := catalog.Package{ID: "jq", Strategy: "direct-executable", Artifacts: []string{"jq"}, Pin: ptr("1.8.2"), RootUnit: ptr("jq")}
	pkg = validTestPackage(pkg, artifact.Platform)
	cat.Packages = map[string]catalog.Package{pkg.ID: pkg}
	result := production.installPackage(pkg, artifact.Platform, nil, nil)
	if !result.Blocked || !strings.Contains(result.Detail, "size limit") {
		t.Fatalf("oversize executable install result: %#v", result)
	}
	root, err := production.Layout.packageRoot(cat, pkg, artifact.Platform, nil)
	if err != nil {
		t.Fatal(err)
	}
	if physicalFile(filepath.Join(root, *artifact.InstalledExecutable)) || physicalFile(filepath.Join(root, "receipt")) {
		t.Fatal("oversize executable or receipt was published")
	}
}

func TestBoundedProbeLimitsOutputAndTerminates(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := boundedProbe(ctx, os.Args[0], []string{"-test.run=^TestDirectProbeProcess$", "--", "output"})
	if err != nil || len(result.Stdout) != 4096 || len(result.Stderr) != 4096 {
		t.Fatalf("unbounded or failed output: stdout=%d stderr=%d err=%v", len(result.Stdout), len(result.Stderr), err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = boundedProbe(ctx, os.Args[0], []string{"-test.run=^TestDirectProbeProcess$", "--", "wait"})
	if err == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("probe did not terminate on deadline: %v", err)
	}
}

func TestDefaultRunBoundsOutputAndReportsCompletion(t *testing.T) {
	t.Parallel()
	result, err := defaultRun(os.Args[0], []string{"-test.run=^TestDirectProbeProcess$", "--", "output"}, nil)
	if err != nil || len(result.Stdout) != 4096 || len(result.Stderr) != 4096 {
		t.Fatalf("unbounded or failed output: stdout=%d stderr=%d err=%v", len(result.Stdout), len(result.Stderr), err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err = runCommandInput(ctx, os.Args[0], []string{"-test.run=^TestDirectProbeProcess$", "--", "exit1"}, nil, nil)
	if err != nil || result.ExitCode != 1 {
		t.Fatalf("completed nonzero exit changed: %#v %v", result, err)
	}
	timeoutCtx, timeoutCancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer timeoutCancel()
	_, err = runCommandInput(timeoutCtx, os.Args[0], []string{"-test.run=^TestDirectProbeProcess$", "--", "wait"}, nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("command deadline was reduced to a completed exit: %v", err)
	}
}

func TestDirectProbeProcess(t *testing.T) {
	if len(os.Args) < 2 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	switch os.Args[len(os.Args)-1] {
	case "output":
		fmt.Fprint(os.Stdout, strings.Repeat("o", 8192))
		// Mirrored stderr must finish its line before Go emits the next test result.
		fmt.Fprintln(os.Stderr, strings.Repeat("e", 8192))
	case "wait":
		time.Sleep(time.Hour)
	case "exit1":
		os.Exit(1)
	case "exit2":
		os.Exit(2)
	case "installed-package":
		fmt.Fprint(os.Stdout, "ii ")
		os.Exit(0)
	}
}

func writeDirectTest(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustRemove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func directTree(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		value := info.Mode().String()
		if info.Mode().IsRegular() {
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			value += ":" + string(body)
		} else if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			value += ":" + link
		}
		tree[path] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}
