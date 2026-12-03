package act

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/keroack/infra/provision/internal/gittest"
)

func desktopImageInputs() map[string][]byte {
	catalog := `{"artifacts":[{"id":"sccache-linux-x64","version":"0.19.0","critical_files":[{"path":"sccache","sha256":"` + strings.Repeat("b", 64) + `"}]}]}`
	return map[string][]byte{"install.sh": []byte("#!/bin/sh\n# Native gap: bootstrap\n"), "go.mod": []byte("module example\n"), "go.sum": {}, "version.txt": []byte("v1.2.3\n"), "provision/catalog.json": []byte(catalog), "provision/cmd/keroack-provision/main.go": []byte("package main\n"), "provision/internal/sccache/launcher.go": []byte("package sccache\n")}
}
func planDesktopTestImage(t *testing.T, inputs map[string][]byte) DesktopImage {
	t.Helper()
	image, err := PlanDesktopImage("runner@sha256:"+strings.Repeat("1", 64), "frontend@sha256:"+strings.Repeat("2", 64), "linux/amd64", "0.19.0", "checkout", inputs)
	if err != nil {
		t.Fatal(err)
	}
	return image
}
func TestDesktopImageUsesPinnedInstallerAndExplicitInputs(t *testing.T) {
	inputs := desktopImageInputs()
	image := planDesktopTestImage(t, inputs)
	files := map[string]string{}
	tr := tar.NewReader(bytes.NewReader(image.context))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[h.Name] = string(body)
	}
	if len(files) != len(inputs)+1 || files["provision/catalog.json"] != string(inputs["provision/catalog.json"]) || files["install.sh"] != string(inputs["install.sh"]) {
		t.Fatalf("inputs were not explicit: %v", files)
	}
	recipe := files["Dockerfile"]
	for _, want := range []string{"# syntax=frontend@sha256:", "FROM runner@sha256:", "COPY . /opt/keroack/infra/", "sh install.sh --checkout /opt/keroack/infra install sccache --elevation never --root sccache=/opt/keroack/sccache", "sh install.sh --checkout /opt/keroack/infra engine-path", "/opt/keroack/engine", "--mount=type=cache"} {
		if !strings.Contains(recipe, want) {
			t.Fatalf("installer/BuildKit facility missing %q:\n%s", want, recipe)
		}
	}
	for _, forbidden := range []string{"curl ", "wget ", "go install ", "go build ", "FROM golang", "ADD https:"} {
		if strings.Contains(recipe, forbidden) {
			t.Fatalf("independent toolchain/downloader: %s", recipe)
		}
	}
	same := planDesktopTestImage(t, maps.Clone(inputs))
	if !bytes.Equal(image.context, same.context) || image.key != same.key {
		t.Fatal("image input ordering is nondeterministic")
	}
	inputs["provision/internal/sccache/launcher.go"] = []byte("package changed\n")
	if changed := planDesktopTestImage(t, inputs); changed.key == image.key {
		t.Fatal("controller source change reused old image")
	}
}
func TestDesktopImageRejectsUnpinnedIncompleteOrForeignInputs(t *testing.T) {
	for _, change := range []struct {
		name                                string
		mutate                              func(map[string][]byte)
		runner, frontend, platform, version string
	}{
		{name: "missing input", mutate: func(m map[string][]byte) { delete(m, "go.mod") }},
		{name: "untracked context escape", mutate: func(m map[string][]byte) { m["../escape"] = []byte("bad") }},
		{name: "secret input", mutate: func(m map[string][]byte) { m[".env"] = []byte("fake") }},
		{name: "test input", mutate: func(m map[string][]byte) { m["provision/internal/act/example_test.go"] = []byte("bad") }},
		{name: "unqualified platform", platform: "linux/arm64"},
		{name: "version mismatch", version: "0.20.0"},
		{name: "unpinned runner", runner: "runner:latest"},
		{name: "unpinned frontend", frontend: "frontend:latest"},
	} {
		t.Run(change.name, func(t *testing.T) {
			inputs := desktopImageInputs()
			if change.mutate != nil {
				change.mutate(inputs)
			}
			runner := "runner@sha256:" + strings.Repeat("1", 64)
			frontend := "frontend@sha256:" + strings.Repeat("2", 64)
			platform := "linux/amd64"
			version := "0.19.0"
			if change.runner != "" {
				runner = change.runner
			}
			if change.frontend != "" {
				frontend = change.frontend
			}
			if change.platform != "" {
				platform = change.platform
			}
			if change.version != "" {
				version = change.version
			}
			if _, err := PlanDesktopImage(runner, frontend, platform, version, "checkout", inputs); err == nil {
				t.Fatal("accepted unsafe or incomplete image plan")
			}
		})
	}
}

// The controller image's tag names the scope it serves, as act's prerequisites image's does: a
// scope's next build moves its tag, leaving the image before dangling, labelled as act's, for the
// cache cleanup's own prune of act's dangling images, while another scope keeps its own tag.
// Offline, a tag holding another build is refused rather than rebuilt.
func TestDesktopImageIsTaggedForTheScopeItServes(t *testing.T) {
	inputs := desktopImageInputs()
	image := planDesktopTestImage(t, inputs)
	inputs["provision/internal/sccache/launcher.go"] = []byte("package changed\n")
	next := planDesktopTestImage(t, inputs)
	if next.tag != image.tag || next.key == image.key {
		t.Errorf("a scope's next build is not tagged as its scope: %s %s", image.tag, next.tag)
	}
	other, err := PlanDesktopImage("runner@sha256:"+strings.Repeat("1", 64), "frontend@sha256:"+strings.Repeat("2", 64), "linux/amd64", "0.19.0", "other checkout", inputs)
	if err != nil || other.tag == next.tag || other.key != next.key {
		t.Errorf("another scope shares a tag: %s %s %v", other.tag, next.tag, err)
	}
	if _, err := PlanDesktopImage("runner@sha256:"+strings.Repeat("1", 64), "frontend@sha256:"+strings.Repeat("2", 64), "linux/amd64", "0.19.0", "", inputs); err == nil {
		t.Error("an image without a scope was planned")
	}
	p, _ := PlanDesktopSccache("physical-cache", "0.19.0")
	f := newDesktopFake(p, next)
	f.image.Config.Labels[desktopImageLabel] = image.key
	d := DesktopSccache{Docker: func(ctx context.Context, args []string, body []byte) ([]byte, error) {
		if len(args) > 3 && slices.Equal(args[2:4], []string{"build", "-q"}) {
			if i := slices.Index(args, "-t"); i < 0 || args[i+1] != next.tag || !slices.Contains(args, "io.keroack.cache.family=act") {
				t.Errorf("the build is not tagged for its scope and labelled as act's: %v", args)
			}
			f.image.Config.Labels[desktopImageLabel] = next.key
			f.builds++
			return nil, nil
		}
		return f.run(ctx, args, body)
	}, Admission: desktopTestAdmission(), Timeout: time.Second}
	if _, err := d.Prepare(context.Background(), p, next, true); err == nil || f.builds != 0 {
		t.Errorf("offline, a superseded build was used or rebuilt: %v, builds %d", err, f.builds)
	}
	if _, err := d.Prepare(context.Background(), p, next, false); err != nil || f.builds != 1 {
		t.Errorf("a superseded build was not replaced under the scope's tag: %v, builds %d", err, f.builds)
	}
}

func TestDesktopOnlineBuildIsExplicitAndFailsClosed(t *testing.T) {
	p, _ := PlanDesktopSccache("physical-cache", "0.19.0")
	image := planDesktopTestImage(t, desktopImageInputs())
	f := newDesktopFake(p, image)
	f.missingImage = true
	d := DesktopSccache{Docker: f.run, Admission: desktopTestAdmission(), Timeout: time.Second}
	if _, err := d.Prepare(context.Background(), p, image, false); err == nil || f.builds != 1 || f.created != 0 {
		t.Fatalf("failed image build had fallback: err=%v builds=%d controllers=%d", err, f.builds, f.created)
	}
	f.builds = 0
	d.Docker = func(ctx context.Context, args []string, body []byte) ([]byte, error) {
		if len(args) > 3 && slices.Equal(args[2:4], []string{"build", "-q"}) {
			if !bytes.Equal(body, image.context) || !slices.Contains(args, "--platform") || !slices.Contains(args, image.tag) {
				t.Errorf("build did not consume pinned inputs: %v", args)
			}
			f.missingImage = false
			f.builds++
			return nil, nil
		}
		return f.run(ctx, args, body)
	}
	if _, err := d.Prepare(context.Background(), p, image, false); err != nil || f.builds != 1 {
		t.Fatalf("prepared build unusable: %v builds=%d", err, f.builds)
	}
}

func TestHeavyDesktopImageReadsOnlyTrackedPhysicalRuntimeSources(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	write := func(name string, body []byte) {
		t.Helper()
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	inputs := desktopImageInputs()
	for name, body := range inputs {
		write(name, body)
	}
	write("provision/internal/act/example_test.go", []byte("package act"))
	write("provision/internal/act/testdata/ignored.json", []byte("{}"))
	write("README.md", []byte("ignored"))
	run("init", "-q")
	run("add", ".")
	write("provision/internal/act/untracked.go", []byte("package ignored"))
	got, err := ReadDesktopImageInputs(root)
	if err != nil || !maps.EqualFunc(got, inputs, bytes.Equal) {
		t.Fatalf("tracked input boundary: got=%v err=%v", got, err)
	}
	link := "provision/internal/act/alias.go"
	if err := os.Symlink(filepath.Join(root, "go.mod"), filepath.Join(root, filepath.FromSlash(link))); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	run("add", link)
	if _, err := ReadDesktopImageInputs(root); err == nil {
		t.Fatal("tracked source alias accepted")
	}
}

func TestDesktopControllerUsesLauncherForEveryRecovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := make(chan bool, 3)
	expected := errors.New("bounded lifetime repair failed")
	owner := desktopOwnerFunc(func(ctx context.Context, guest bool, env []string) error {
		if !slices.Equal(env, []string{"PATH=/usr/bin:/bin"}) {
			t.Error("controller changed launcher environment")
		}
		calls <- guest
		if len(calls) == 3 {
			return expected
		}
		return nil
	})
	if err := ServeDesktopController(ctx, owner, time.Millisecond, []string{"PATH=/usr/bin:/bin"}); !errors.Is(err, expected) {
		t.Fatalf("controller hid repair failure: %v", err)
	}
	for range 3 {
		if <-calls {
			t.Fatal("persistent controller attached as a guest")
		}
	}
	count := 0
	owner = func(context.Context, bool, []string) error { count++; return nil }
	if err := ServeDesktopController(ctx, owner, 0, nil); err == nil || count != 0 {
		t.Fatal("unbounded controller poll admitted")
	}
	cancel()
	if err := ServeDesktopController(ctx, owner, time.Second, nil); !errors.Is(err, context.Canceled) || count != 0 {
		t.Fatalf("cancelled controller started server: %v count=%d", err, count)
	}
}

type desktopOwnerFunc func(context.Context, bool, []string) error

func (f desktopOwnerFunc) Ensure(ctx context.Context, guest bool, env []string) error {
	return f(ctx, guest, env)
}

func TestDesktopControllerCancellationDuringWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	owner := desktopOwnerFunc(func(context.Context, bool, []string) error { cancel(); return nil })
	if err := ServeDesktopController(ctx, owner, time.Hour, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("controller did not cancel bounded wait: %v", err)
	}
}

func TestHeavyDesktopDockerRunnerForwardsAndCancelsTheCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake CLI fixture; Desktop services remain qualification-gated")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\"\nwhile IFS= read -r line; do printf '%s\\n' \"$line\"; done\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	args := []string{"--host", "unix:///fake.sock", "image", "inspect"}
	body, err := RunDesktopDocker(context.Background(), args, []byte("tracked payload\n"))
	if err != nil || string(body) != strings.Join(args, "\n")+"\ntracked payload\n" {
		t.Fatalf("Docker argument/input forwarding: %q %v", body, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := RunDesktopDocker(ctx, args, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Docker CLI started: %v", err)
	}
}
