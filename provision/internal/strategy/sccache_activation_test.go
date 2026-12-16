package strategy

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

func TestRequireReadyPublishesEachRetainedRootWithoutChangingSDK(t *testing.T) {
	p, pkg, _, root := descriptorFixture(t, "sccache", false)
	home, err := filepath.EvalSymlinks(p.Layout.Home)
	if err != nil {
		t.Fatal(err)
	}
	p.Layout.State = filepath.Join(home, "state")
	executable := writeManagedExecutable(t, home, "ready engine", "engine must never execute\n")
	beforeSDK := directTree(t, root)
	var frontends []string
	for _, name := range []string{"original source", "retained source"} {
		infra := filepath.Join(home, name)
		if err := os.Mkdir(infra, 0o700); err != nil {
			t.Fatal(err)
		}
		p.Sccache = ManagedSccache{EnginePath: executable.Path, InfraRoot: infra}
		beforeEnv := directTree(t, home)
		passive, err := p.Environment([]catalog.Package{pkg}, descriptorPlatform(), nil)
		if err != nil || len(passive.Variables) != 0 || passive.ManagedSccache != nil || !reflect.DeepEqual(beforeEnv, directTree(t, home)) {
			t.Fatalf("unprepared retained root activated or wrote state: %+v %v", passive, err)
		}
		e := engine.Engine{Catalog: p.Catalog, Platform: descriptorPlatform(), Runtime: p, Stderr: &bytes.Buffer{}}
		result, err := e.Execute(engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackageID, Selection: "sccache", RequireReady: true})
		if err != nil || result.Failures != 0 || len(result.Installed) != 0 || !slices.Equal(result.Published, []string{"sccache"}) {
			t.Fatalf("ready publication: %+v %v %s", result, err, e.Stderr)
		}
		active, err := p.Environment([]catalog.Package{pkg}, descriptorPlatform(), nil)
		if err != nil || active.ManagedSccache == nil || active.ManagedSccache.Schema != 1 || active.ManagedSccache.State != engine.SccacheManaged || active.ManagedSccache.Bindings["RUSTC_WRAPPER"] != active.Variables["RUSTC_WRAPPER"] {
			t.Fatalf("retained root did not capture managed admission: %+v %v", active, err)
		}
		frontends = append(frontends, active.Variables["RUSTC_WRAPPER"])
		if !reflect.DeepEqual(beforeSDK, directTree(t, root)) {
			t.Fatal("ready publication changed SDK bytes")
		}
	}
	if frontends[0] == frontends[1] {
		t.Fatal("retained source reused another physical source's frontend")
	}
}

func TestManagedCompilerEnvironmentHashesItsWrapperOnceBeforeItsRecheck(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("read accounting uses /proc/self/io")
	}
	p, pkg, artifact, root := descriptorFixture(t, "sccache", false)
	payload := bytes.Repeat([]byte("sccache"), 1<<20)
	artifact.CriticalFiles[0].SHA256 = sha256Hex(payload)
	p.Catalog.Artifacts[artifact.ID] = artifact
	prepareEnvironmentPackage(t, p, pkg, descriptorPlatform(), nil)
	writeEnvironmentExecutableBytes(t, filepath.Join(root, *artifact.InstalledExecutable), payload)
	home, err := filepath.EvalSymlinks(p.Layout.Home)
	if err != nil {
		t.Fatal(err)
	}
	p.Layout.State = filepath.Join(home, "state")
	p.Sccache = ManagedSccache{EnginePath: writeManagedExecutable(t, home, "engine", "engine must never execute\n").Path, InfraRoot: home}
	e := engine.Engine{Catalog: p.Catalog, Platform: descriptorPlatform(), Runtime: p, Stderr: &bytes.Buffer{}}
	if result, err := e.Execute(engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackageID, Selection: "sccache", RequireReady: true}); err != nil || result.Failures != 0 {
		t.Fatalf("ready publication: %+v %v %s", result, err, e.Stderr)
	}
	// Activation verifies the wrapper, and describing it verifies it again: once, then the
	// deliberate recheck after its receipt.
	before := processReadBytes(t)
	environment, err := p.Environment([]catalog.Package{pkg}, descriptorPlatform(), nil)
	if err != nil || environment.ManagedSccache == nil || environment.ManagedSccache.State != engine.SccacheManaged {
		t.Fatalf("managed compiler did not activate: %+v %v", environment, err)
	}
	if read := processReadBytes(t) - before; read < 2*int64(len(payload)) || read >= 3*int64(len(payload)) {
		t.Fatalf("read %d bytes for a %d-byte wrapper: not one hash and one recheck", read, len(payload))
	}
}

func TestEnvironmentKeepsDefaultRawCompilerWrapper(t *testing.T) {
	defer func() {
		if failure := recover(); failure != nil {
			t.Fatalf("default compiler activation panicked: %v", failure)
		}
	}()
	p, pkg, artifact, root := descriptorFixture(t, "sccache", false)
	environment, err := p.Environment([]catalog.Package{pkg}, descriptorPlatform(), nil)
	if err != nil || environment.Variables["RUSTC_WRAPPER"] != filepath.Join(root, *artifact.InstalledExecutable) {
		t.Fatalf("default raw compiler contract changed: environment=%+v error=%v", environment, err)
	}
}

func TestEnvironmentPublishesManagedCompilerAndRepairWatchesReadOnly(t *testing.T) {
	for _, state := range []struct {
		name           string
		removeFrontend bool
	}{
		{"ready", false},
		{"missing frontend", true},
	} {
		t.Run(state.name, func(t *testing.T) {
			p, pkg, artifact, root := descriptorFixture(t, "sccache", false)
			home, err := filepath.EvalSymlinks(p.Layout.Home)
			if err != nil {
				t.Fatal(err)
			}
			p.Layout.State = filepath.Join(home, "state")
			engine := writeManagedExecutable(t, home, "activation engine", "engine is never executed\n")
			p.Sccache = ManagedSccache{EnginePath: engine.Path, InfraRoot: home}
			if err := p.Sccache.Prepare(p, pkg, descriptorPlatform(), nil, root); err != nil {
				t.Fatal(err)
			}
			frontends, err := filepath.Glob(filepath.Join(p.Layout.State, "managed-commands", "*", filepath.Base(*artifact.InstalledExecutable)))
			if err != nil || len(frontends) != 1 {
				t.Fatalf("explicit preparation did not publish one managed frontend: %v, %v", frontends, err)
			}
			frontend := frontends[0]
			if state.removeFrontend {
				if err := os.Remove(frontend); err != nil {
					t.Fatal(err)
				}
			}
			before := environmentTreeSnapshot(t, p.Layout.Home)
			got, err := p.Environment([]catalog.Package{pkg}, descriptorPlatform(), nil)
			if err != nil || got.Error != "" {
				t.Fatalf("passive compiler environment: %+v, %v", got, err)
			}
			if state.removeFrontend {
				if len(got.Variables) != 0 || len(got.Paths) != 0 {
					t.Fatalf("missing frontend exposed compiler activation: %+v", got)
				}
			} else if got.Variables["RUSTC_WRAPPER"] != frontend || !slices.Equal(got.Paths, []string{filepath.Dir(frontend)}) {
				t.Fatalf("managed compiler outside the SDK root was not activated: %+v; frontend=%s SDK=%s", got, frontend, root)
			}
			for _, watch := range []string{frontend, filepath.Join(filepath.Dir(frontend), managedCommandsRecordName), filepath.Join(filepath.Dir(frontend), filepath.Base(engine.Path))} {
				if !slices.Contains(got.WatchFiles, watch) {
					t.Fatalf("managed compiler repair watch missing %s: %v", watch, got.WatchFiles)
				}
			}
			if after := environmentTreeSnapshot(t, p.Layout.Home); !reflect.DeepEqual(before, after) {
				t.Fatal("passive compiler environment changed fixture state")
			}
		})
	}
}

func TestEnvironmentRejectedCompilerRootCannotAdmitNoService(t *testing.T) {
	p, pkg, _, root := descriptorFixture(t, "sccache", false)
	p.Sccache = ManagedSccache{}
	environment, err := p.Environment([]catalog.Package{pkg}, descriptorPlatform(), map[string]string{"sccache": filepath.Join(root, "nested")})
	if err != nil || len(environment.Variables) != 0 || environment.ManagedSccache != nil {
		t.Fatalf("rejected compiler root certified service: environment=%+v error=%v", environment, err)
	}
}

// managedSccacheFromCacheRoot prepares a frontend whose engine lies in an engine folder beneath
// a cache root, as install.sh builds it, and returns that folder and the preparation.
func managedSccacheFromCacheRoot(t *testing.T, payload []byte) (SccacheEnvironment, string, func() error) {
	t.Helper()
	p, pkg, _, root := descriptorFixture(t, "sccache", false)
	home, err := filepath.EvalSymlinks(p.Layout.Home)
	if err != nil {
		t.Fatal(err)
	}
	p.Layout.State = filepath.Join(home, "state")
	engines := filepath.Join(home, "cache root", "engine")
	if err := os.MkdirAll(filepath.Join(engines, "key"), 0o755); err != nil {
		t.Fatal(err)
	}
	engine := writeManagedExecutable(t, filepath.Join(engines, "key"), "keroack-provision", string(payload))
	p.Sccache = ManagedSccache{EnginePath: engine.Path, InfraRoot: home}
	prepare := func() error { return p.Sccache.Prepare(p, pkg, descriptorPlatform(), nil, root) }
	if err := prepare(); err != nil {
		t.Fatal(err)
	}
	environment, err := p.Sccache.Describe(p, pkg, descriptorPlatform(), nil, root)
	if err != nil {
		t.Fatal(err)
	}
	return environment, engines, prepare
}

// A published frontend runs its own verified copy of the engine, beside it, so nothing it runs
// lies in the cache root.
func TestManagedSccacheFrontendRunsItsOwnEngineCopy(t *testing.T) {
	payload := []byte("engine payload\n")
	environment, engines, prepare := managedSccacheFromCacheRoot(t, payload)
	record := readManagedCommandsRecordFile(t, environment.Root)
	engine := record.Commands[0].Engine
	copied, err := os.ReadFile(engine.Path)
	if err != nil || filepath.Dir(engine.Path) != environment.Root || !bytes.Equal(copied, payload) || engine.SHA256 != sha256Hex(payload) {
		t.Fatalf("the frontend's engine %+v is not its own verified copy: %v", engine, err)
	}
	frontend, err := os.ReadFile(environment.Wrapper)
	if dispatch, _ := json.Marshal(record.Commands[0]); err != nil || !bytes.Equal(frontend, payload) || bytes.Contains(dispatch, []byte(engines)) {
		t.Fatalf("the frontend is not the engine's own copy, dispatching to nothing in the cache root: %s %v", dispatch, err)
	}
	if !slices.Contains(environment.WatchFiles, engine.Path) {
		t.Fatalf("the frontend's repair watches miss its engine copy: %v", environment.WatchFiles)
	}
	published, err := os.Stat(engine.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepare(); err != nil {
		t.Fatal(err)
	}
	if again, err := os.Stat(engine.Path); err != nil || !os.SameFile(published, again) {
		t.Fatalf("preparing again replaced the current engine copy: %v", err)
	}
}

// A published sccache frontend keeps running after the cache root's engine folder is deleted.
func TestHeavyManagedSccacheFrontendOutlivesItsEngineFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Windows frontend dispatch is a later activation bridge")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	environment, engines, _ := managedSccacheFromCacheRoot(t, payload)
	if err := os.RemoveAll(engines); err != nil {
		t.Fatal(err)
	}
	run := exec.Command(environment.Wrapper, "rustc", "--version")
	var stdout, stderr bytes.Buffer
	run.Stdout, run.Stderr = &stdout, &stderr
	if err := run.Run(); err != nil {
		t.Fatalf("the frontend failed once its engine folder went: %v\n%s", err, stderr.String())
	}
	var report struct {
		Argv []string `json:"argv"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil || !slices.Equal(report.Argv[len(report.Argv)-2:], []string{"rustc", "--version"}) {
		t.Fatalf("the frontend did not reach its engine: %v %s", err, stdout.String())
	}
}
