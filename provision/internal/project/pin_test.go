package project

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// pinnedProject is an impact project that pins an Infra checkout holding files, its map
// recorded at the commit that adds the pin.
func pinnedProject(t *testing.T, files ...string) *impactProject {
	t.Helper()
	p := newImpactProject(t)
	p.git("init", "-q", "-b", "main", infraPath)
	for _, file := range files {
		p.write(infraPath+"/"+file, "")
	}
	p.git("-C", infraPath, "add", "-A")
	p.git("-C", infraPath, "commit", "-q", "--allow-empty", "-m", "pin")
	p.commit()
	return p
}

// movePin commits Infra's files changed, then the consumer's move of its pin there.
func (p *impactProject) movePin(files ...string) {
	p.t.Helper()
	for _, file := range files {
		p.write(infraPath+"/"+file, "changed\n")
	}
	p.git("-C", infraPath, "add", "-A")
	p.git("-C", infraPath, "commit", "-q", "--allow-empty", "-m", "move")
	p.commit()
}

// A move of the Infra pin runs what the widest of the Infra paths it changes reaches, by the
// registry's first row matching each: suites runs every test, as any other gitlink does; plan
// and rendered leave the pin out of the change, its re-rendered files selecting as any change.
func TestAnInfraPinMoveRunsWhatItsInfraDiffReaches(t *testing.T) {
	files := []string{
		"docs/caching.md", "provision/internal/act/run.go", ".github/actions/pin.sh",
		"scaffold/agents/base.md", "scaffold/templates/registry.toml", "provision/internal/cli/cli.go",
		"tools/pytest/keroack_pytest_modes.py", ".github/actions/images/action.yaml", ".github/actions/bake/bake.sh", "provision/internal/act/act.go",
		".github/actions/provision-tools/install.sh", ".github/actions/plan/plan.sh",
		".github/actions/cache-project-dependencies/identity.sh", "provision/internal/act/images.go",
		"provision/internal/cli/act.go",
	}
	none := `"map":{"tree":"map","drift":0},"parts":{"":{"units":[],"modes":{"contract":[],"e2e":[],"heavy":[],"host":[],"light":[]}},"engine":{"units":[]}},` +
		`"selected":0,"total":9,"units":[0,2],"new":[],"uncounted":["engine"]}`
	every := `"map":{"tree":"map","drift":0},"parts":{"":{"units":null},"engine":{"units":null}},` +
		`"selected":9,"total":9,"units":[2,2],"new":[],"uncounted":["engine"]}`
	for _, test := range []struct {
		name    string
		changed []string
		want    string
	}{
		{"docs", []string{"docs/caching.md"}, `{"why":"map","pin":{"reach":"plan","by":"docs/caching.md"},` + none},
		{"act", []string{"provision/internal/act/run.go"}, `{"why":"map","pin":{"reach":"plan","by":"provision/internal/act/run.go"},` + none},
		{"actions", []string{".github/actions/images/action.yaml"}, `{"why":"map","pin":{"reach":"plan","by":".github/actions/images/action.yaml"},` + none},
		{"nothing", nil, `{"why":"map","pin":{"reach":"plan"},` + none},
		{"templates", []string{"scaffold/agents/base.md", "docs/caching.md"},
			`{"why":"map","pin":{"reach":"rendered","by":"scaffold/agents/base.md"},` + none},
		{"registry", []string{"scaffold/templates/registry.toml"},
			`{"why":"global: third_party/keroack/infra","pin":{"reach":"suites","by":"scaffold/templates/registry.toml"},` + every},
		{"tools", []string{"docs/caching.md", "scaffold/agents/base.md", "tools/pytest/keroack_pytest_modes.py"},
			`{"why":"global: third_party/keroack/infra","pin":{"reach":"suites","by":"tools/pytest/keroack_pytest_modes.py"},` + every},
		{"bake action", []string{".github/actions/bake/bake.sh"},
			`{"why":"global: third_party/keroack/infra","pin":{"reach":"suites","by":".github/actions/bake/bake.sh"},` + every},
		{"pin guard", []string{".github/actions/pin.sh"},
			`{"why":"global: third_party/keroack/infra","pin":{"reach":"suites","by":".github/actions/pin.sh"},` + every},
		{"lane tools", []string{".github/actions/provision-tools/install.sh"},
			`{"why":"global: third_party/keroack/infra","pin":{"reach":"suites","by":".github/actions/provision-tools/install.sh"},` + every},
		{"plan action", []string{".github/actions/plan/plan.sh"},
			`{"why":"global: third_party/keroack/infra","pin":{"reach":"suites","by":".github/actions/plan/plan.sh"},` + every},
		{"lane dependencies", []string{".github/actions/cache-project-dependencies/identity.sh"},
			`{"why":"global: third_party/keroack/infra","pin":{"reach":"suites","by":".github/actions/cache-project-dependencies/identity.sh"},` + every},
		{"act's image", []string{"provision/internal/act/images.go"},
			`{"why":"global: third_party/keroack/infra","pin":{"reach":"suites","by":"provision/internal/act/images.go"},` + every},
		{"act's caches, mounts and images", []string{"provision/internal/cli/act.go"},
			`{"why":"global: third_party/keroack/infra","pin":{"reach":"suites","by":"provision/internal/cli/act.go"},` + every},
		{"act's jobs", []string{"provision/internal/act/act.go"},
			`{"why":"global: third_party/keroack/infra","pin":{"reach":"suites","by":"provision/internal/act/act.go"},` + every},
		{"engine", []string{"provision/internal/cli/cli.go"},
			`{"why":"global: third_party/keroack/infra","pin":{"reach":"suites","by":"provision/internal/cli/cli.go"},` + every},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := pinnedProject(t, files...)
			p.record("HEAD", nil)
			p.movePin(test.changed...)
			if got := p.selection("HEAD~1"); got != test.want {
				t.Errorf("got\n%s, want\n%s", got, test.want)
			}
		})
	}
}

// A file the move renames reaches as both its old path and its new one.
func TestAnInfraPinMoveThatMovesAFileReachesItsOldPath(t *testing.T) {
	p := pinnedProject(t, "docs/caching.md")
	p.movePin("provision/internal/cli/cli.go")
	p.record("HEAD", nil)
	p.git("-C", infraPath, "mv", "provision/internal/cli/cli.go", "docs/cli.go")
	p.movePin()
	want := `{"why":"global: third_party/keroack/infra","pin":{"reach":"suites","by":"provision/internal/cli/cli.go"},` +
		`"map":{"tree":"map","drift":0},"parts":{"":{"units":null},"engine":{"units":null}},` +
		`"selected":9,"total":9,"units":[2,2],"new":[],"uncounted":["engine"]}`
	if got := p.selection("HEAD~1"); got != want {
		t.Errorf("got\n%s, want\n%s", got, want)
	}
}

// Without both pins' commits, the move's Infra diff is unknown: it runs every test.
func TestAnInfraPinMoveWithoutItsDiffRunsEveryTest(t *testing.T) {
	p := pinnedProject(t, "docs/caching.md")
	p.git("update-index", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+","+infraPath)
	p.git("commit", "-qm", "an unknown pin")
	p.record("HEAD", nil)
	p.movePin("docs/caching.md")
	want := `{"why":"global: third_party/keroack/infra","pin":{"reach":"suites","by":"no diff between the pins"},` +
		`"map":{"tree":"map","drift":0},"parts":{"":{"units":null},"engine":{"units":null}},` +
		`"selected":9,"total":9,"units":[2,2],"new":[],"uncounted":["engine"]}`
	if got := p.selection("HEAD~1"); got != want {
		t.Errorf("got\n%s, want\n%s", got, want)
	}
}

// Every reach is plan, rendered or suites, and the last row reaches every path, so no Infra path
// goes without one.
func TestThePinReachTableNamesKnownReachesAndEndsWithEveryPath(t *testing.T) {
	data, err := os.ReadFile(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	registry := string(data)
	if _, err := ReadRegistry(strings.NewReader(registry)); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct{ old, new, want string }{
		"an unknown reach": {`reach = "rendered"`, `reach = "nearby"`, `pin reach "nearby" is none of plan, rendered and suites`},
		"no last row for every path": {`paths = ["**"]`, `paths = ["provision/**"]`,
			`the last pin-reach row reaches every path ("**")`},
		"a suites row without modes": {"reach = \"suites\"\nmodes = [\"light\", \"contract\", \"heavy\", \"host\", \"e2e\"]\n", "reach = \"suites\"\n",
			`a suites pin-reach row names the modes it reaches, another none`},
		"an unknown mode": {`modes = ["light", "contract", "heavy", "host", "e2e"]`, `modes = ["light", "nearby"]`,
			`a suites pin-reach row names the modes it reaches, another none`},
		"a plan row with modes": {"reach = \"plan\"\n", "reach = \"plan\"\nmodes = [\"light\"]\n",
			`a suites pin-reach row names the modes it reaches, another none`},
	} {
		if !strings.Contains(registry, test.old) {
			t.Fatalf("%s: the registry holds no %s", name, test.old)
		}
		_, err := ReadRegistry(strings.NewReader(strings.Replace(registry, test.old, test.new, 1)))
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
}

// A consumer's commands that run its pinned engine first refuse a pinned Infra other than its
// gitlink, or holding a change, whose engine would choose how the pinned one runs.
func TestAConsumersCommandsRunTheEngineOnlyAtItsGitlink(t *testing.T) {
	p := pinnedProject(t, "provision/packages.sh")
	p.write(infraPath+"/provision/packages.sh", "touch ran\n")
	p.git("-C", infraPath, "commit", "-qam", "an engine")
	p.commit()
	plan, err := p.registry.Plan(p.root, p.engine(), "host", "linux")
	if err != nil {
		t.Fatal(err)
	}
	run := func(command string) (bool, string) {
		t.Helper()
		_ = os.Remove(p.root + "/ran")
		shell := exec.Command("bash", "-c", strings.SplitN(command, "&&", 2)[0])
		shell.Dir = p.root
		output, _ := shell.CombinedOutput()
		_, err := os.Stat(p.root + "/ran")
		return err == nil, string(output)
	}
	lane := plan.Lanes[0].Run
	for _, command := range []string{plan.Commands.CI, plan.Commands.Test + " tests/test_a.py", lane} {
		if ran, output := run(command); !ran {
			t.Errorf("at its gitlink %q runs no engine: %s", command, output)
		}
	}
	p.git("-C", infraPath, "commit", "-q", "--allow-empty", "-m", "moved")
	for _, command := range []string{plan.Commands.CI, plan.Commands.Test + " tests/test_a.py", lane} {
		if ran, output := run(command); ran || !strings.Contains(output, "the pinned Infra differs from its gitlink") {
			t.Errorf("a moved pin's %q runs its engine: %s", command, output)
		}
	}
}

// Each lane of a consumer's plan names the Infra commit its gitlink pins, which planned it and
// which the lane action checks.
func TestEachLaneNamesThePinThatPlannedIt(t *testing.T) {
	p := pinnedProject(t)
	// Another Infra's engine plans no lanes it would label with the consumer's pin.
	if _, err := p.registry.Plan(p.root, infraRoot, "hosted", "linux"); err == nil || !strings.Contains(err.Error(), "is not the pinned Infra") {
		t.Fatalf("another Infra planned the consumer: %v", err)
	}
	head := p.git("rev-parse", ":"+infraPath)
	// Nor does a hook's Git context name another repository's pin.
	t.Setenv("GIT_DIR", filepath.Join(p.root, infraPath, ".git"))
	plan, err := p.registry.Plan(p.root, filepath.Join(p.root, infraPath), "hosted", "linux")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Preview {
		t.Error("a pinned plan is a preview")
	}
	for _, lane := range plan.Lanes {
		if lane.Pin != head {
			t.Errorf("%s names pin %q, want %s", lane.ID, lane.Pin, head)
		}
	}
}

// The pinned Infra plans its consumer only as its commit holds it: a registry it changes, staged
// or not, or a file it adds would plan lanes the pin never names.
func TestAChangedPinnedInfraPlansNoLanes(t *testing.T) {
	p := pinnedProject(t, "scaffold/templates/registry.toml")
	engine := filepath.Join(p.root, infraPath)
	if _, err := p.registry.Plan(p.root, engine, "hosted", "linux"); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(){
		func() { p.write(infraPath+"/scaffold/templates/registry.toml", "changed\n") },
		func() { p.git("-C", infraPath, "add", "-A") },
		func() {
			p.git("-C", infraPath, "reset", "-q", "--hard")
			p.git("-C", infraPath, "config", "status.showUntrackedFiles", "no")
			p.write(infraPath+"/scaffold/templates/layer.toml", "")
		},
	} {
		change()
		if _, err := p.registry.Plan(p.root, engine, "hosted", "linux"); err == nil || !strings.Contains(err.Error(), "holds changes its commit does not") {
			t.Errorf("a changed pinned Infra planned the consumer: %v", err)
		}
	}
}

func TestSelectedPinRefusesMissingOrInvalidGitlinkWhenConsumerInfraExists(t *testing.T) {
	t.Run("unrecorded gitlink with existing consumer directory", func(t *testing.T) {
		p := pinnedProject(t)
		p.git("update-index", "--force-remove", infraPath)
		if _, err := SelectedPin(p.root, filepath.Join(p.root, infraPath)); err == nil || !strings.Contains(err.Error(), "stage-zero gitlink") {
			t.Fatalf("missing gitlink accepted as preview: %v", err)
		}
	})
	t.Run("non-160000 index entry", func(t *testing.T) {
		p := newImpactProject(t)
		p.write(infraPath, "not a gitlink\n")
		p.git("add", infraPath)
		if _, err := SelectedPin(p.root, infraRoot); err == nil || !strings.Contains(err.Error(), "stage-zero gitlink") {
			t.Fatalf("non-160000 entry accepted: %v", err)
		}
	})
	t.Run("unmerged index entry", func(t *testing.T) {
		p := pinnedProject(t)
		blob := p.git("hash-object", "-w", ".keroack/project.toml")
		p.git("update-index", "--force-remove", infraPath)
		cmd := exec.Command("git", "-C", p.root, "update-index", "--index-info")
		cmd.Stdin = strings.NewReader("160000 " + blob + " 1\t" + infraPath + "\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("seed unmerged gitlink: %v: %s", err, out)
		}
		if _, err := SelectedPin(p.root, filepath.Join(p.root, infraPath)); err == nil || !strings.Contains(err.Error(), "stage-zero gitlink") {
			t.Fatalf("unmerged gitlink accepted: %v", err)
		}
	})
}

// engine is the Infra checkout that plans the project: the one it pins, where it pins one.
func (p *impactProject) engine() string {
	if _, err := os.Stat(filepath.Join(p.root, infraPath, ".git")); err == nil {
		return filepath.Join(p.root, infraPath)
	}
	return infraRoot
}

// A move of the pin that reaches the suites runs every test of the modes its row names, here light
// and contract, while a heavy lane runs what the consumer's own change reaches by the map.
func TestAPinMoveReachesTheSuitesOfItsRowsModesAlone(t *testing.T) {
	p := pinnedProject(t, "provision/internal/cli/cli.go")
	p.registry.PinReach = []PinReach{{Reach: ReachSuites, Modes: []string{"light", "contract"}, Paths: []string{"**"}}}
	p.declare("heavy")
	p.write("tests/test_b.py", "import pytest\n\n@pytest.mark.heavy\ndef test_h():\n    pass\n")
	p.commit()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "uv"), []byte(collectingUv), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KEROACK_IMPACT_COLLECTION", "")
	p.record("HEAD", func(m *ImpactMap) {
		fresh(m)
		m.Modes = []string{"light", "contract", "heavy", "host", "e2e"}
		m.Parts[""].Units["tests/test_b.py"]["heavy"] = 1
	})
	p.movePin("provision/internal/cli/cli.go")
	for id, want := range map[string][]string{"quality-python": nil, "test-python-heavy": {}} {
		lane := p.lane(id)
		p.collect(lane, "candidate")
		selected, err := p.registry.SelectLane(p.root, p.maps, lane, "candidate", "HEAD~1", os.Stderr)
		if err != nil {
			t.Fatal(err)
		}
		if (selected.Run == nil) != (want == nil) || !slices.Equal(selected.Run, want) {
			t.Errorf("%s runs %v, want %v", id, selected.Run, want)
		}
	}
}

// A move of the pin that changes what runs a consumer's lanes reaches, by the shipped registry,
// every test of every mode a candidate runs, whichever of its suites rows the changed path
// matches: each mode's lane runs whole, though the map covers its mode, and says the move is
// why. A lane whose collection is unusable runs whole too, for another reason.
func TestAPinMoveReachingSuitesRunsEveryCandidateModeWhole(t *testing.T) {
	for _, path := range []string{".github/actions/lane/action.yaml", "provision/internal/cli/cli.go"} {
		t.Run(path, func(t *testing.T) {
			p := pinnedProject(t, path)
			p.declare("heavy", "host", "e2e")
			p.write("tests/test_b.py", "import pytest\n\n@pytest.mark.heavy\ndef test_h():\n    pass\n")
			p.commit()
			t.Setenv("KEROACK_IMPACT_COLLECTION", "")
			p.record("HEAD", func(m *ImpactMap) {
				fresh(m)
				m.Modes = []string{"light", "contract", "heavy", "host", "e2e"}
				m.Parts[""].Units["tests/test_b.py"]["heavy"] = 1
			})
			p.movePin(path)
			why, moved := `"why":"global: `+infraPath+`"`, `"pin":{"reach":"suites","by":"`+path+`"}`
			for _, id := range []string{"quality-python", "test-python-contract", "test-python-heavy", "test-python-host", "test-python-e2e"} {
				var reported strings.Builder
				selected, err := p.registry.SelectLane(p.root, p.maps, p.lane(id), "candidate", "HEAD~1", &reported)
				if err != nil || selected.Run != nil || !strings.Contains(reported.String(), why) || !strings.Contains(reported.String(), moved) {
					t.Errorf("%s runs %+v, %v: %s", id, selected, err, reported.String())
				}
			}
		})
	}
}

// A move whose changed paths match suites rows of different modes reaches the suites of every
// mode they name.
func TestAPinMoveReachesTheModesOfEverySuitesRowItMatches(t *testing.T) {
	p := pinnedProject(t, "light/a.go", "heavy/b.go")
	p.registry.PinReach = []PinReach{{Reach: ReachSuites, Modes: []string{"light"}, Paths: []string{"light/**"}},
		{Reach: ReachSuites, Modes: []string{"heavy"}, Paths: []string{"heavy/**"}}, {Reach: ReachPlan, Paths: []string{"**"}}}
	p.movePin("light/a.go", "heavy/b.go")
	changes, err := Changes(p.root, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	if move := p.registry.pinMove(p.root, changes[0]); move.Reach != ReachSuites || !slices.Equal(slices.Sorted(slices.Values(move.Modes)), []string{"heavy", "light"}) {
		t.Errorf("the move reaches %+v", move)
	}
}

// A move that reaches a mode's suites runs its every test, though its map does not cover the mode,
// as one whose pins' diff is unknown does.
func TestAPinMoveReachingAnUncoveredModesSuitesRunsItWhole(t *testing.T) {
	heavy := "import pytest\n\n@pytest.mark.heavy\ndef test_h():\n    pass\n"
	for name, move := range map[string]func(p *impactProject){
		"a heavy row": func(p *impactProject) {
			p.registry.PinReach = []PinReach{{Reach: ReachSuites, Modes: []string{"light", "contract", "heavy"}, Paths: []string{"**"}}}
			p.movePin("provision/internal/cli/cli.go")
		},
		"an unknown diff": func(p *impactProject) {
			p.git("update-index", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+","+infraPath)
			p.git("commit", "-qm", "an unknown pin")
			p.movePin("provision/internal/cli/cli.go")
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := pinnedProject(t, "provision/internal/cli/cli.go")
			p.declare("heavy")
			p.write("tests/test_b.py", heavy)
			p.commit()
			lane := p.lane("test-python-heavy")
			move(p)
			selected, err := p.registry.SelectLane(p.root, p.maps, lane, "candidate", "HEAD~1", io.Discard)
			if err != nil || selected.Run != nil {
				t.Errorf("the heavy lane runs %v, %v", selected, err)
			}
		})
	}
}
