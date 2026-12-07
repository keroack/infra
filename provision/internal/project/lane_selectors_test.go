package project_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

type laneSelModeGrant struct {
	mode    string
	granted bool
}

type laneSelRegistry struct {
	Toolchains map[string]laneSelToolchain `toml:"toolchains"`
	Reports    map[string]laneSelReport    `toml:"reports"`
}

type laneSelToolchain struct {
	Lane  laneSelLaneSpec            `toml:"lane"`
	Modes map[string]laneSelLaneSpec `toml:"modes"`
	Tests laneSelTestsSpec           `toml:"tests"`
}

type laneSelLaneSpec struct {
	Commands []string `toml:"commands"`
	Tests    []string `toml:"tests"`
	Select   string   `toml:"select"`
}

type laneSelTestsSpec struct {
	Report string `toml:"report"`
}

type laneSelReport struct {
	Record string `toml:"record"`
}

var laneSelNamedLanes = map[laneSelModeGrant][]string{
	{"light", false}:      {"light"},
	{"contract", false}:   {"contract"},
	{"heavy", false}:      {"heavy"},
	{"host", false}:       {"host"},
	{"e2e", false}:        {"e2e"},
	{"billable", true}:    {"billable"},
	{"quarantine", false}: {"quarantined"},
	{"quarantine", true}:  {"quarantined", "quarantined_billable"},
}

func laneSelLabeledLanes() map[laneSelModeGrant][]string {
	out := maps.Clone(laneSelNamedLanes)
	out[laneSelModeGrant{"heavy", false}] = []string{"heavy", "heavy_contract"}
	out[laneSelModeGrant{"host", false}] = []string{"host", "heavy_host", "contract_host"}
	out[laneSelModeGrant{"billable", true}] = []string{"billable", "both"}
	return out
}

func laneSelRustLanes() map[laneSelModeGrant][]string {
	out := maps.Clone(laneSelNamedLanes)
	out[laneSelModeGrant{"light", false}] = []string{"light", "light_in_host_module"}
	out[laneSelModeGrant{"host", false}] = []string{"host", "host_contract"}
	return out
}

var laneSelGoProbes = []struct {
	probe string
	name  string
}{
	{"light", "TestLight"},
	{"contract", "TestContractProbe"},
	{"heavy", "TestHeavyProbe"},
	{"host", "TestHostProbe"},
	{"e2e", "TestE2EProbe"},
	{"billable", "TestBillableProbe"},
	{"quarantined", "TestQuarantineProbe"},
	{"quarantined_billable", "TestQuarantineBillableProbe"},
}

var laneSelRustProbes = []struct {
	probe   string
	name    string
	ignored bool
}{
	{"light", "light", false},
	{"contract", "contract_probe", true},
	{"heavy", "slow_probe", true},
	{"host", "host_probe", true},
	{"host_contract", "host_contract_probe", true},
	{"e2e", "e2e_probe", true},
	{"billable", "billable_probe", true},
	{"quarantined", "quarantine_probe", true},
	{"quarantined_billable", "quarantine_billable_probe", true},
}

var laneSelNodeProbes = []struct {
	probe string
	name  string
}{
	{"light", "light"},
	{"contract", "contract: probe"},
	{"heavy", "heavy: probe"},
	{"host", "host: probe"},
	{"e2e", "e2e: probe"},
	{"billable", "billable: probe"},
	{"quarantined", "quarantine: probe"},
	{"quarantined_billable", "quarantine: billable: probe"},
}

var laneSelCTestProbes = []struct {
	probe  string
	labels []string
}{
	{"light", nil},
	{"contract", []string{"contract"}},
	{"heavy", []string{"heavy"}},
	{"heavy_contract", []string{"contract", "heavy"}},
	{"host", []string{"host"}},
	{"heavy_host", []string{"heavy", "host"}},
	{"contract_host", []string{"contract", "host"}},
	{"e2e", []string{"e2e"}},
	{"billable", []string{"billable"}},
	{"both", []string{"heavy", "billable"}},
	{"quarantined", []string{"heavy", "quarantine"}},
	{"quarantined_billable", []string{"billable", "quarantine"}},
}

func laneSelGoProject(t *testing.T, root, _ string, _ laneSelRegistry) {
	t.Helper()
	infratest.WriteText(t, filepath.Join(root, "go.mod"), "module probe\n\ngo 1.25\n")
	var src strings.Builder
	src.WriteString("package probe\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n\t\"testing\"\n)\n\n" +
		"func record(t *testing.T, name string) {\n" +
		"\tif err := os.WriteFile(filepath.Join(os.Getenv(\"PROBE_RECORD\"), name), nil, 0o644); err != nil {\n" +
		"\t\tt.Fatal(err)\n\t}\n}\n")
	for _, p := range laneSelGoProbes {
		fmt.Fprintf(&src, "\nfunc %s(t *testing.T) { record(t, %q) }\n", p.name, p.probe)
	}
	infratest.WriteText(t, filepath.Join(root, "probe_test.go"), src.String())
}

func laneSelRustProject(t *testing.T, root, _ string, _ laneSelRegistry) {
	t.Helper()
	infratest.WriteText(t, filepath.Join(root, "Cargo.toml"),
		"[package]\nname = \"probe\"\nversion = \"0.0.0\"\nedition = \"2024\"\n\n[lib]\npath = \"lib.rs\"\n")
	var src strings.Builder
	src.WriteString("#[cfg(test)]\nmod tests {\n    fn record(name: &str) {\n" +
		"        assert!(std::env::vars_os().all(|(key, _)| !key.to_string_lossy()\n" +
		"            .starts_with(\"SCCACHE_\")), \"selector probe inherited sccache controls\");\n" +
		"        let record = std::env::var(\"PROBE_RECORD\").unwrap();\n" +
		"        std::fs::write(std::path::Path::new(&record).join(name), b\"\").unwrap();\n    }\n")
	for _, p := range laneSelRustProbes {
		src.WriteString("\n    #[test]\n")
		if p.ignored {
			src.WriteString("    #[ignore]\n")
		}
		fmt.Fprintf(&src, "    fn %s() {\n        record(%q);\n    }\n", p.name, p.probe)
	}
	src.WriteString("\n    mod host_update {\n        #[test]\n        fn light_in_host_module() {\n" +
		"            super::record(\"light_in_host_module\");\n        }\n    }\n}\n")
	infratest.WriteText(t, filepath.Join(root, "lib.rs"), src.String())
	env := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
	infratest.RunCmd(t, infratest.CmdOptions{Dir: root, FullEnv: env}, "cargo", "generate-lockfile", "--offline")
}

func laneSelNodeProject(t *testing.T, root, _ string, _ laneSelRegistry) {
	t.Helper()
	var src strings.Builder
	src.WriteString("import { test } from 'node:test';\nimport { writeFileSync } from 'node:fs';\n" +
		"import { join } from 'node:path';\n\n" +
		"const record = (name) => writeFileSync(join(process.env.PROBE_RECORD, name), '');\n")
	for _, p := range laneSelNodeProbes {
		nameJSON, err := json.Marshal(p.name)
		if err != nil {
			t.Fatal(err)
		}
		probeJSON, err := json.Marshal(p.probe)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&src, "test(%s, () => record(%s));\n", nameJSON, probeJSON)
	}
	infratest.WriteText(t, filepath.Join(root, "probes.test.mjs"), src.String())
}

func laneSelCTestProject(t *testing.T, root, record string, registry laneSelRegistry) {
	t.Helper()
	var src strings.Builder
	src.WriteString("cmake_minimum_required(VERSION 3.25)\nproject(probe NONE)\nenable_testing()\n")
	for _, p := range laneSelCTestProbes {
		target := filepath.ToSlash(filepath.Join(record, p.probe))
		fmt.Fprintf(&src, "add_test(NAME %s COMMAND ${CMAKE_COMMAND} -E touch %q)\n", p.probe, target)
		if len(p.labels) > 0 {
			fmt.Fprintf(&src, "set_tests_properties(%s PROPERTIES LABELS %q)\n", p.probe, strings.Join(p.labels, ";"))
		}
	}
	infratest.WriteText(t, filepath.Join(root, "CMakeLists.txt"), src.String())
	presets := map[string]any{
		"version":          6,
		"configurePresets": []map[string]any{{"name": "default", "binaryDir": "build", "generator": "Ninja"}},
		"buildPresets":     []map[string]any{{"name": "default", "configurePreset": "default"}},
		"testPresets":      []map[string]any{{"name": "default", "configurePreset": "default"}},
	}
	infratest.WriteJSON(t, filepath.Join(root, "CMakePresets.json"), presets)
	bash := infratest.RequireBash(t)
	env := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
	for _, command := range registry.Toolchains["cmake"].Lane.Commands {
		infratest.RunCmd(t, infratest.CmdOptions{Dir: root, FullEnv: env}, bash, "-euo", "pipefail", "-c", command)
	}
}

type laneSelRunnerSpec struct {
	name      string
	toolchain string
	tools     []string
	layOut    func(t *testing.T, root, record string, registry laneSelRegistry)
	lanes     map[laneSelModeGrant][]string
}

func TestHeavyRustSelectorConfinementPreservesOptionalBuildDirectory(t *testing.T) {
	tmpDir := t.TempDir()
	target := filepath.Join(tmpDir, "target directory")
	prefix := filepath.Join(tmpDir, "build cache with spaces")

	cases := []struct {
		setValue bool
		value    string
		want     []string
	}{
		{true, prefix, []string{target, prefix}},
		{true, prefix + "/{workspace-path-hash}/build/{target-triple}", []string{target, prefix + "/"}},
		{true, "", []string{target}},
		{false, "", []string{target}},
	}
	for _, tc := range cases {
		env := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
		env["CARGO_TARGET_DIR"] = target
		delete(env, "CARGO_BUILD_BUILD_DIR")
		if tc.setValue {
			env["CARGO_BUILD_BUILD_DIR"] = tc.value
		}
		command := infratest.LaneConfinement(t, "rust", "light", tmpDir, env)
		var writable []string
		for i, word := range command {
			if word == "--writable" && i+1 < len(command) {
				writable = append(writable, command[i+1])
			}
		}
		if !slices.Equal(writable, tc.want) {
			t.Fatalf("CARGO_BUILD_BUILD_DIR=(set=%v, %q): writable=%v, want %v", tc.setValue, tc.value, writable, tc.want)
		}
		if !slices.Contains(command, "--read-only") {
			t.Fatalf("expected --read-only in confinement command %v", command)
		}
	}
}

func TestHeavyEachRunnersLanesShareItsTestsOutByTheirMarks(t *testing.T) {
	registry := infratest.ReadTOML[laneSelRegistry](t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
	runners := []laneSelRunnerSpec{
		{"go", "go", []string{"go"}, laneSelGoProject, laneSelNamedLanes},
		{"rust", "rust", []string{"cargo"}, laneSelRustProject, laneSelRustLanes()},
		{"node", "node-tests", []string{"node"}, laneSelNodeProject, laneSelNamedLanes},
		{"ctest", "cmake", []string{"cmake", "ctest", "ninja"}, laneSelCTestProject, laneSelLabeledLanes()},
	}
	modeOrder := []laneSelModeGrant{
		{"light", false},
		{"contract", false},
		{"heavy", false},
		{"host", false},
		{"e2e", false},
		{"billable", true},
		{"quarantine", false},
		{"quarantine", true},
	}

	for _, runner := range runners {
		t.Run(runner.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			persistent := filepath.Join(tmpDir, "persistent cargo family")
			if err := os.MkdirAll(persistent, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", persistent, err)
			}
			retained := filepath.Join(persistent, "retained")
			infratest.WriteText(t, retained, "existing cache")
			t.Setenv("CARGO_BUILD_BUILD_DIR", filepath.Join(persistent, "{workspace-path-hash}"))

			var missing []string
			for _, tool := range runner.tools {
				if _, err := exec.LookPath(tool); err != nil {
					missing = append(missing, tool)
				}
			}
			if len(missing) > 0 {
				t.Skipf("%s requires %s", runner.name, strings.Join(missing, ", "))
			}

			root := filepath.Join(tmpDir, "probe")
			record := filepath.Join(tmpDir, "record")
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", root, err)
			}
			if err := os.MkdirAll(record, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", record, err)
			}
			t.Setenv("CARGO_BUILD_BUILD_DIR", filepath.Join(tmpDir, "cargo-build"))

			runner.layOut(t, root, record, registry)
			definition := registry.Toolchains[runner.toolchain]
			recordTests := registry.Reports[definition.Tests.Report].Record
			reports := filepath.Join(tmpDir, "reports")
			if err := os.MkdirAll(reports, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", reports, err)
			}
			bash := infratest.RequireBash(t)

			for _, mg := range modeOrder {
				expected := slices.Clone(runner.lanes[mg])
				slices.Sort(expected)

				testsSpec := definition.Lane
				if mg.mode != "light" {
					testsSpec = definition.Modes[mg.mode]
				}
				entries, err := os.ReadDir(record)
				if err != nil {
					t.Fatalf("readdir %s: %v", record, err)
				}
				for _, entry := range entries {
					if err := os.Remove(filepath.Join(record, entry.Name())); err != nil {
						t.Fatalf("remove %s: %v", entry.Name(), err)
					}
				}

				env := infratest.StripRawCompilers(infratest.SliceToEnv(os.Environ()))
				env["PROBE_RECORD"] = record
				env["GOFLAGS"] = "-count=1"
				delete(env, "KEROACK_BILLABLE_TESTS")
				if mg.granted {
					env["KEROACK_BILLABLE_TESTS"] = "1"
				}
				env["KEROACK_REPORT"] = filepath.Join(reports, mg.mode+".json")

				for _, command := range testsSpec.Tests {
					cmdStr := strings.ReplaceAll(command, "{select}", testsSpec.Select)
					cmdStr = strings.ReplaceAll(cmdStr, "{selected}", "")
					cmdStr = strings.ReplaceAll(cmdStr, "{report}", recordTests)
					confine := infratest.LaneConfinement(t, runner.toolchain, mg.mode, root, env, record, reports)
					argv := append(confine, bash, "-euo", "pipefail", "-c", cmdStr)
					res := infratest.TryCmd(t, infratest.CmdOptions{
						Dir:     root,
						FullEnv: env,
						Timeout: 5 * time.Minute,
					}, argv[0], argv[1:]...)
					if res.ExitCode != 0 {
						t.Fatalf("mode=%s granted=%v command failed (exit %d): %s\nstdout:\n%s\nstderr:\n%s",
							mg.mode, mg.granted, res.ExitCode, cmdStr, res.Stdout, res.Stderr)
					}
				}

				after, err := os.ReadDir(record)
				if err != nil {
					t.Fatalf("readdir %s: %v", record, err)
				}
				var ran []string
				for _, entry := range after {
					ran = append(ran, entry.Name())
				}
				slices.Sort(ran)
				if !slices.Equal(ran, expected) {
					t.Fatalf("runner=%s mode=%s granted=%v: ran=%v, want %v (tests=%v)",
						runner.name, mg.mode, mg.granted, ran, expected, testsSpec.Tests)
				}
			}

			persEntries, err := os.ReadDir(persistent)
			if err != nil {
				t.Fatalf("readdir %s: %v", persistent, err)
			}
			var persNames []string
			for _, e := range persEntries {
				persNames = append(persNames, e.Name())
			}
			if !slices.Equal(persNames, []string{"retained"}) {
				t.Fatalf("temporary Rust fixture grew the caller's cache: %v", persNames)
			}
		})
	}
}
