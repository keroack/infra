package strategy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestMain doubles as the verified engine stand-in. A published frontend, a copy of the test
// binary, recovers its fixed dispatch from the record beside it, as the engine's entrypoint does;
// the stand-in then reports the exact argv, standard input and inherited environment it received.
func TestMain(m *testing.M) {
	args := os.Args[1:]
	if executable, err := os.Executable(); err == nil {
		if _, err := os.Lstat(filepath.Join(filepath.Dir(executable), managedCommandsRecordName)); err == nil {
			if args, _, err = ManagedDispatch(executable, hostPlatform(), args); err != nil {
				_, _ = fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
		}
	}
	if len(args) > 3 && args[0] == "--infra" && args[3] == "--managed" {
		input, _ := io.ReadAll(os.Stdin)
		_ = json.NewEncoder(os.Stdout).Encode(struct {
			Argv   []string `json:"argv"`
			Stdin  string   `json:"stdin"`
			Marker string   `json:"marker"`
		}{args, string(input), os.Getenv("KEROACK_MANAGED_ENGINE_MARKER")})
		_, _ = fmt.Fprint(os.Stderr, "engine stderr marker")
		code := 0
		if value := os.Getenv("KEROACK_MANAGED_ENGINE_EXIT"); value != "" {
			code, _ = strconv.Atoi(value)
		}
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func writeManagedExecutable(t *testing.T, directory, name, payload string) ManagedExecutable {
	t.Helper()
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, []byte(payload), 0o755); err != nil {
		t.Fatal(err)
	}
	return ManagedExecutable{Path: path, SHA256: sha256Hex([]byte(payload))}
}

type managedCommandFixture struct {
	production *Production
	layout     Layout
	directory  string
	commands   []ManagedCommand
}

// newManagedCommandFixture describes the two required frontends, sccache and
// bare act, through the same interface with distinct raw executables.
func newManagedCommandFixture(t *testing.T) managedCommandFixture {
	t.Helper()
	layout := testLayout(t)
	stateParent, err := filepath.EvalSymlinks(filepath.Dir(layout.State))
	if err != nil {
		t.Fatal(err)
	}
	layout.State = filepath.Join(stateParent, filepath.Base(layout.State))
	toolRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tools := filepath.Join(toolRoot, "managed tools 世界")
	if err := os.Mkdir(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	engine := writeManagedExecutable(t, tools, "keroack-provision", "engine payload\n")
	fixture := managedCommandFixture{
		production: newTestProduction(nil, layout),
		layout:     layout,
		directory:  filepath.Join(layout.State, "bin"),
		commands: []ManagedCommand{
			{Name: "sccache", PlatformID: hostPlatform(), Engine: engine, Raw: writeManagedExecutable(t, tools, "sccache-raw", "raw sccache payload\n")},
			{Name: "act", PlatformID: hostPlatform(), Engine: engine, Raw: writeManagedExecutable(t, tools, "act-raw", "raw act payload\n")},
		},
	}
	for i := range fixture.commands {
		c := &fixture.commands[i]
		c.EngineArgs = []string{"--infra", tools, c.Name, "--managed", "--raw-executable", c.Raw.Path, "--", ""}
	}
	return fixture
}

func (f managedCommandFixture) command(name string) ManagedCommand {
	for _, command := range f.commands {
		if command.Name == name {
			return command
		}
	}
	panic("unknown managed command fixture: " + name)
}

func readManagedCommandsRecordFile(t *testing.T, directory string) managedCommandsRecord {
	t.Helper()
	var record managedCommandsRecord
	body, err := os.ReadFile(filepath.Join(directory, managedCommandsRecordName))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestManagedCommandFrontendsForBothCommands(t *testing.T) {
	t.Parallel()
	for _, command := range []struct{ name, platform string }{
		{"sccache", "linux-x64"}, {"act", "linux-arm64"},
		{"sccache", "macos-x64"}, {"act", "macos-arm64"},
	} {
		entrypoint, err := managedEntrypointName(ManagedCommand{Name: command.name, PlatformID: command.platform})
		if err != nil || entrypoint != command.name {
			t.Fatalf("POSIX frontend for %q on %s: %q %v", command.name, command.platform, entrypoint, err)
		}
	}
	for _, command := range []struct{ name, platform string }{
		{"sccache", "windows-x64"}, {"act", "windows-arm64"},
	} {
		entrypoint, err := managedEntrypointName(ManagedCommand{Name: command.name, PlatformID: command.platform})
		if err != nil || entrypoint != command.name+".exe" {
			t.Fatalf("Windows frontend for %q on %s: %q %v", command.name, command.platform, entrypoint, err)
		}
	}
}

func TestManagedCommandWindowsFrontendRejectsScriptNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"sccache.cmd", "act.bat", "sccache.exe", "act.ps1", "act.com"} {
		_, err := managedEntrypointName(ManagedCommand{Name: name, PlatformID: "windows-x64"})
		if err == nil || !strings.Contains(err.Error(), "native executable frontend") {
			t.Fatalf("Windows frontend accepted script or suffixed name %q: %v", name, err)
		}
	}
}

func TestManagedCommandFrontendRejectsUnsafeNamesAndPlatforms(t *testing.T) {
	t.Parallel()
	for _, command := range []ManagedCommand{
		{Name: "", PlatformID: "linux-x64"},
		{Name: "sccache/bin", PlatformID: "linux-x64"},
		{Name: `act\nested`, PlatformID: "linux-x64"},
		{Name: ".", PlatformID: "linux-x64"},
		{Name: "..", PlatformID: "macos-arm64"},
		{Name: "sccache\n", PlatformID: "linux-x64"},
		{Name: "sccache", PlatformID: "freebsd-x64"},
		{Name: "sccache", PlatformID: ""},
	} {
		if _, err := managedEntrypointName(command); err == nil {
			t.Fatalf("frontend accepted unsafe command %#v", command)
		}
	}
}

func TestManagedCommandDescribeValidatesVerifiedIdentities(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	unclean := fixture.layout.State + string(filepath.Separator) + ".." + string(filepath.Separator) + "engine"
	for _, command := range fixture.commands {
		invalid := []ManagedCommand{
			commandWith(command, func(c *ManagedCommand) { c.Engine.Path = filepath.Join("relative", "engine") }),
			commandWith(command, func(c *ManagedCommand) { c.Engine.Path = unclean }),
			commandWith(command, func(c *ManagedCommand) { c.Engine.SHA256 = "not-a-digest" }),
			commandWith(command, func(c *ManagedCommand) { c.Engine.SHA256 = strings.ToUpper(c.Engine.SHA256) }),
			commandWith(command, func(c *ManagedCommand) { c.Raw.SHA256 = "" }),
			commandWith(command, func(c *ManagedCommand) { c.EngineArgs = []string{"--flag", "bad\x00arg"} }),
		}
		for _, broken := range invalid {
			if _, err := fixture.production.DescribeManagedCommands(fixture.directory, []ManagedCommand{broken}); err == nil {
				t.Fatalf("%s: description accepted invalid identity %#v", command.Name, broken)
			}
		}
		empty := ManagedCommand{Name: command.Name, PlatformID: command.PlatformID}
		if _, err := fixture.production.DescribeManagedCommands(fixture.directory, []ManagedCommand{empty}); err == nil {
			t.Fatalf("%s: description accepted an empty command", command.Name)
		}
	}
	windows := ManagedCommand{Name: "sccache", PlatformID: "windows-x64", Engine: fixture.command("sccache").Engine, Raw: fixture.command("sccache").Raw, EngineArgs: []string{"--flag"}}
	if _, err := fixture.production.DescribeManagedCommands(fixture.directory, []ManagedCommand{windows}); err == nil {
		t.Fatal("a native executable frontend accepted incomplete dispatch")
	}
}

func TestManagedCommandSharedPathMustMatchEveryDeclaredDigest(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	shared := slices.Clone(fixture.commands)
	// Both commands share one physical engine; a stale digest declared for the
	// second command must fail closed instead of riding the first verification.
	shared[1].Engine.SHA256 = sha256Hex([]byte("engine payload v9\n"))
	if _, err := fixture.production.DescribeManagedCommands(fixture.directory, shared); err == nil || !strings.Contains(err.Error(), "unverified") {
		t.Fatalf("a stale digest for a shared physical engine was accepted: %v", err)
	}
	if _, err := os.Stat(fixture.directory); !os.IsNotExist(err) {
		t.Fatal("an unverified shared identity mutated the destination")
	}
}

func TestManagedCommandRefusesRawExecutableFallback(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	for _, name := range []string{"sccache", "act"} {
		command := fixture.command(name)
		samePath := command
		samePath.Raw = command.Engine
		sameDigest := command
		sameDigest.Raw.Path = command.Raw.Path + ".copy"
		sameDigest.EngineArgs = slices.Clone(sameDigest.EngineArgs)
		sameDigest.EngineArgs[5] = sameDigest.Raw.Path
		if _, err := fixture.production.DescribeManagedCommands(fixture.directory, []ManagedCommand{samePath}); err == nil || !strings.Contains(err.Error(), "raw executable") {
			t.Fatalf("%s: engine equal to raw by path was accepted: %v", name, err)
		}
		if _, err := fixture.production.DescribeManagedCommands(fixture.directory, []ManagedCommand{sameDigest}); err == nil || !strings.Contains(err.Error(), "raw executable") {
			t.Fatalf("%s: engine equal to raw by digest was accepted: %v", name, err)
		}
	}
}

func TestManagedCommandDescribeRejectsBadRequests(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	if _, err := fixture.production.DescribeManagedCommands(fixture.directory, nil); err == nil {
		t.Fatal("empty command set was accepted")
	}
	duplicate := slices.Clone(fixture.commands)
	duplicate = append(duplicate, fixture.command("sccache"))
	if _, err := fixture.production.DescribeManagedCommands(fixture.directory, duplicate); err == nil {
		t.Fatal("duplicate command names were accepted")
	}
}

func TestManagedCommandPrepareRejectsDestinationsOutsideStateAuthority(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	outside := filepath.Join(filepath.Dir(fixture.layout.State), "outside", "bin")
	for _, directory := range []string{outside, fixture.layout.State, "bin", filepath.Join(fixture.layout.State, "bin", ".."), fixture.layout.State + string(filepath.Separator)} {
		if _, err := fixture.production.DescribeManagedCommands(directory, fixture.commands); err == nil {
			t.Fatalf("destination %q outside the publication state authority was accepted", directory)
		}
	}
	if _, err := fixture.production.PrepareManagedCommands(outside, fixture.commands); err == nil {
		t.Fatal("preparation outside the publication state authority was accepted")
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatalf("refused destination was created: %v", err)
	}
}

func commandWith(command ManagedCommand, edit func(*ManagedCommand)) ManagedCommand {
	edited := command
	edit(&edited)
	return edited
}

func TestManagedCommandDescribeIsReadOnly(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	if _, err := fixture.production.DescribeManagedCommands(fixture.directory, fixture.commands); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(fixture.directory); !os.IsNotExist(err) {
		t.Fatalf("description created the destination directory: %v", err)
	}
	if err := os.MkdirAll(fixture.directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands); err != nil {
		t.Fatal(err)
	}
	before := directorySnapshot(t, fixture.directory)
	for range 3 {
		if _, err := fixture.production.DescribeManagedCommands(fixture.directory, fixture.commands); err != nil {
			t.Fatal(err)
		}
	}
	if after := directorySnapshot(t, fixture.directory); after != before {
		t.Fatalf("description changed published state:\n%s\n%s", before, after)
	}
}

func directorySnapshot(t *testing.T, directory string) string {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	parts := make([]string, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, fmt.Sprintf("%s mode=%v modtime=%v sha=%s", entry.Name(), info.Mode(), info.ModTime(), sha256Hex(body)))
	}
	return strings.Join(parts, "\n")
}

func TestManagedCommandPreparePublishesVerifiedEngineCopies(t *testing.T) {
	t.Parallel()
	for _, command := range newManagedCommandFixture(t).commands {
		fixture := newManagedCommandFixture(t)
		plan, err := fixture.production.PrepareManagedCommands(fixture.directory, []ManagedCommand{command})
		if err != nil {
			t.Fatal(err)
		}
		entry, err := managedPlanEntry(plan, command.Name)
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(entry.Path)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(entry.Path) != command.Name || string(body) != "engine payload\n" {
			t.Fatalf("%s frontend at %s is not the engine's copy:\n%s", command.Name, entry.Path, body)
		}
		info, err := os.Stat(entry.Path)
		if err != nil || info.Mode().Perm() != 0o755 {
			t.Fatalf("%s entrypoint is not executable: %v %v", command.Name, info, err)
		}
		record := readManagedCommandsRecordFile(t, fixture.directory)
		if len(record.Commands) != 1 || record.Commands[0].Name != command.Name ||
			record.Commands[0].Entrypoint != filepath.Base(entry.Path) ||
			record.Commands[0].ContentSHA != sha256Hex(body) ||
			record.Commands[0].Engine != command.Engine || record.Commands[0].Raw != command.Raw ||
			record.Commands[0].Platform != command.PlatformID {
			t.Fatalf("%s ownership record does not name the verified publication: %#v", command.Name, record)
		}
	}
}

func managedPlanEntry(plan ManagedCommandsPlan, name string) (ManagedEntrypoint, error) {
	for _, entry := range plan.Entries {
		if entry.Command.Name == name {
			return entry, nil
		}
	}
	return ManagedEntrypoint{}, fmt.Errorf("plan lacks managed command %q", name)
}

func TestManagedCommandPrepareIsIdempotent(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	if _, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands); err != nil {
		t.Fatal(err)
	}
	before := directorySnapshot(t, fixture.directory)
	plan, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands)
	if err != nil {
		t.Fatal(err)
	}
	if after := directorySnapshot(t, fixture.directory); after != before {
		t.Fatalf("second preparation rewrote published state:\n%s\n%s", before, after)
	}
	for _, command := range fixture.commands {
		entry, err := managedPlanEntry(plan, command.Name)
		if err != nil {
			t.Fatal(err)
		}
		if entry.State != ManagedEntrypointCurrent {
			t.Fatalf("%s is not current after idempotent preparation: %q", command.Name, entry.State)
		}
	}
}

func TestManagedCommandPrepareFailsClosedOnUnverifiedIdentities(t *testing.T) {
	t.Parallel()
	for _, command := range newManagedCommandFixture(t).commands {
		for _, role := range []string{"engine", "raw"} {
			fixture := newManagedCommandFixture(t)
			broken := fixture.command(command.Name)
			target := &broken.Engine
			if role == "raw" {
				target = &broken.Raw
			}
			if err := os.WriteFile(target.Path, []byte("tampered payload\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.production.PrepareManagedCommands(fixture.directory, []ManagedCommand{broken}); err == nil || !strings.Contains(err.Error(), role) {
				t.Fatalf("%s: tampered %s was accepted: %v", command.Name, role, err)
			}
			missing := fixture.command(command.Name)
			target = &missing.Engine
			if role == "raw" {
				target = &missing.Raw
			}
			if err := os.Remove(target.Path); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.production.PrepareManagedCommands(fixture.directory, []ManagedCommand{missing}); err == nil {
				t.Fatalf("%s: missing %s was accepted", command.Name, role)
			}
			if _, err := os.Stat(fixture.directory); !os.IsNotExist(err) {
				t.Fatalf("%s: refused %s preparation mutated the destination: %v", command.Name, role, err)
			}
		}
	}
}

func TestManagedCommandPreparePreservesForeignState(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	if err := os.MkdirAll(fixture.directory, 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := []byte("#!/bin/sh\nexit 9\n")
	if err := os.WriteFile(filepath.Join(fixture.directory, "sccache"), foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	plan, err := fixture.production.DescribeManagedCommands(fixture.directory, fixture.commands)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := managedPlanEntry(plan, "sccache")
	if err != nil {
		t.Fatal(err)
	}
	if entry.State != ManagedEntrypointForeign {
		t.Fatalf("foreign entrypoint reported as %q", entry.State)
	}
	if _, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands); err == nil || !strings.Contains(err.Error(), "preserving foreign") {
		t.Fatalf("foreign entrypoint was replaced: %v", err)
	}
	kept, err := os.ReadFile(filepath.Join(fixture.directory, "sccache"))
	if err != nil || !bytes.Equal(kept, foreign) {
		t.Fatalf("foreign entrypoint was not preserved: %q %v", kept, err)
	}
	if _, err := os.Lstat(filepath.Join(fixture.directory, "act")); !os.IsNotExist(err) {
		t.Fatal("a refused batch published another command")
	}
	if _, err := os.Lstat(filepath.Join(fixture.directory, managedCommandsRecordName)); !os.IsNotExist(err) {
		t.Fatal("a refused batch wrote its ownership record")
	}
}

func TestManagedCommandPreparePreservesTamperedPublication(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	if _, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands); err != nil {
		t.Fatal(err)
	}
	tampered := []byte("#!/bin/sh\nexit 7\n")
	if err := os.WriteFile(filepath.Join(fixture.directory, "act"), tampered, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands); err == nil || !strings.Contains(err.Error(), "preserving foreign") {
		t.Fatalf("tampered entrypoint was replaced: %v", err)
	}
	kept, err := os.ReadFile(filepath.Join(fixture.directory, "act"))
	if err != nil || !bytes.Equal(kept, tampered) {
		t.Fatalf("tampered entrypoint was not preserved: %q %v", kept, err)
	}
}

func TestManagedCommandPrepareFailsClosedOnUnreadableRecord(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	if err := os.MkdirAll(fixture.directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.directory, managedCommandsRecordName), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands); err == nil {
		t.Fatal("malformed ownership record was accepted")
	}
	if _, err := os.Lstat(filepath.Join(fixture.directory, "sccache")); !os.IsNotExist(err) {
		t.Fatal("a malformed record still published entrypoints")
	}
}

func TestManagedCommandPrepareRejectsInvalidOwnershipRecords(t *testing.T) {
	t.Parallel()
	valid := managedCommandRecordKey{
		Name:       "sccache",
		Platform:   "linux-x64",
		Entrypoint: "sccache",
		Engine:     ManagedExecutable{Path: "/engine", SHA256: strings.Repeat("b", 64)},
		Raw:        ManagedExecutable{Path: "/raw", SHA256: strings.Repeat("c", 64)},
		ContentSHA: strings.Repeat("a", 64),
	}
	invalid := []managedCommandsRecord{
		{Schema: 0, Commands: []managedCommandRecordKey{valid}},
		{Schema: 2, Commands: []managedCommandRecordKey{valid}},
		func() managedCommandsRecord {
			escaping := valid
			escaping.Entrypoint = ".." + string(filepath.Separator) + "elsewhere"
			return managedCommandsRecord{Schema: 1, Commands: []managedCommandRecordKey{escaping}}
		}(),
		func() managedCommandsRecord {
			upper := valid
			upper.ContentSHA = strings.Repeat("A", 64)
			return managedCommandsRecord{Schema: 1, Commands: []managedCommandRecordKey{upper}}
		}(),
		func() managedCommandsRecord {
			relative := valid
			relative.Engine = ManagedExecutable{Path: "relative" + string(filepath.Separator) + "engine", SHA256: valid.Engine.SHA256}
			return managedCommandsRecord{Schema: 1, Commands: []managedCommandRecordKey{relative}}
		}(),
		func() managedCommandsRecord {
			return managedCommandsRecord{Schema: 1, Commands: []managedCommandRecordKey{valid, valid}}
		}(),
	}
	for _, record := range invalid {
		fixture := newManagedCommandFixture(t)
		if err := os.MkdirAll(fixture.directory, 0o755); err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fixture.directory, managedCommandsRecordName), body, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands); err == nil {
			t.Fatalf("invalid ownership record %#v was accepted", record)
		}
		if _, err := os.Lstat(filepath.Join(fixture.directory, "sccache")); !os.IsNotExist(err) {
			t.Fatalf("record %#v still published entrypoints", record)
		}
	}
}

func TestManagedCommandRecordPreservesUnrequestedEntries(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	if _, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands); err != nil {
		t.Fatal(err)
	}
	actPath := filepath.Join(fixture.directory, "act")
	actBefore, err := os.ReadFile(actPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.commands[0].Engine.Path, []byte("engine payload v3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	updated := fixture.command("sccache")
	updated.Engine.SHA256 = sha256Hex([]byte("engine payload v3\n"))
	if _, err := fixture.production.PrepareManagedCommands(fixture.directory, []ManagedCommand{updated}); err != nil {
		t.Fatal(err)
	}
	record := readManagedCommandsRecordFile(t, fixture.directory)
	if len(record.Commands) != 2 {
		t.Fatalf("a partial preparation dropped untouched entries: %#v", record)
	}
	names := map[string]managedCommandRecordKey{}
	for _, entry := range record.Commands {
		names[entry.Name] = entry
	}
	if names["sccache"].Engine.SHA256 != updated.Engine.SHA256 {
		t.Fatalf("the reprepared command kept its stale engine identity: %#v", names["sccache"])
	}
	if names["act"].Engine.SHA256 != fixture.command("act").Engine.SHA256 {
		t.Fatalf("the untouched command's engine identity changed: %#v", names["act"])
	}
	actAfter, err := os.ReadFile(actPath)
	if err != nil || !bytes.Equal(actBefore, actAfter) {
		t.Fatalf("the untouched entrypoint was rewritten: %v", err)
	}
}

func TestManagedCommandPrepareReplacesStaleOwnEntrypoints(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	if _, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.commands[0].Engine.Path, []byte("engine payload v2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rebuilt := slices.Clone(fixture.commands)
	for i := range rebuilt {
		rebuilt[i].Engine.SHA256 = sha256Hex([]byte("engine payload v2\n"))
	}
	rebuilt[1].EngineArgs = append(slices.Clone(rebuilt[1].EngineArgs), "--fresh")
	plan, err := fixture.production.DescribeManagedCommands(fixture.directory, rebuilt)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sccache", "act"} {
		entry, err := managedPlanEntry(plan, name)
		if err != nil {
			t.Fatal(err)
		}
		if entry.State != ManagedEntrypointStale {
			t.Fatalf("%s was not reported stale after its engine changed: %q", name, entry.State)
		}
	}
	if _, err := fixture.production.PrepareManagedCommands(fixture.directory, rebuilt); err != nil {
		t.Fatal(err)
	}
	verified, err := fixture.production.DescribeManagedCommands(fixture.directory, rebuilt)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sccache", "act"} {
		entry, err := managedPlanEntry(verified, name)
		if err != nil {
			t.Fatal(err)
		}
		if entry.State != ManagedEntrypointCurrent {
			t.Fatalf("%s is not current after replacement: %q", name, entry.State)
		}
		body, err := os.ReadFile(entry.Path)
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != "engine payload v2\n" {
			t.Fatalf("%s entrypoint is not the rebuilt engine's copy:\n%s", name, body)
		}
	}
	record := readManagedCommandsRecordFile(t, fixture.directory)
	if len(record.Commands) != 2 {
		t.Fatalf("record does not hold both commands: %#v", record)
	}
}

// A frontend an earlier Infra published as a POSIX script, which its directory's record owns, is
// stale: describing it says so, which passive discovery refuses until the next install, and the
// next preparation republishes it as the native frontend, the engine's verified copy.
func TestManagedCommandPrepareRepublishesAnOwnedScriptFrontendNatively(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	command := fixture.command("sccache")
	words := []string{shellQuote(command.Engine.Path)}
	for _, argument := range command.EngineArgs {
		words = append(words, shellQuote(argument))
	}
	script := []byte("#!/bin/sh\n# Native gap: a published command name has no native exec-argv alias, so this\n" +
		"# generated trampoline execs the verified engine itself with the caller's exact arguments.\n" +
		"# keroack managed-command sccache engine-sha256=" + command.Engine.SHA256 + " raw-sha256=" + command.Raw.SHA256 + "\n" +
		"exec " + strings.Join(append(words, `"$@"`), " ") + "\n")
	entrypoint := filepath.Join(fixture.directory, "sccache")
	if err := os.MkdirAll(fixture.directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entrypoint, script, 0o755); err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(managedCommandsRecord{Schema: 1, Commands: []managedCommandRecordKey{
		managedCommandKey(ManagedEntrypoint{Command: command, Path: entrypoint}, sha256Hex(script))}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.directory, managedCommandsRecordName), record, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, want := range []ManagedEntrypointState{ManagedEntrypointStale, ManagedEntrypointCurrent} {
		plan, err := fixture.production.DescribeManagedCommands(fixture.directory, []ManagedCommand{command})
		if err != nil || plan.Entries[0].State != want {
			t.Fatalf("the published script frontend is %v, %v; want %s", plan.Entries, err, want)
		}
		if want == ManagedEntrypointStale {
			if _, err := fixture.production.PrepareManagedCommands(fixture.directory, []ManagedCommand{command}); err != nil {
				t.Fatal(err)
			}
		}
	}
	published, err := os.ReadFile(entrypoint)
	engine, engineErr := os.ReadFile(command.Engine.Path)
	if err != nil || engineErr != nil || !bytes.Equal(published, engine) {
		t.Fatalf("the republished frontend is not the engine's copy: %q %v %v", published, err, engineErr)
	}
	if owned := readManagedCommandsRecordFile(t, fixture.directory); owned.Commands[0].ContentSHA != command.Engine.SHA256 {
		t.Fatalf("the record names %s, not the engine's digest", owned.Commands[0].ContentSHA)
	}
}

// A publication interrupted after it replaced an entrypoint and before it rewrote the record
// leaves the engine's own bytes there beside a record naming the earlier ones: the entrypoint is
// still the record's, stale, and the next preparation completes it.
func TestManagedCommandPrepareCompletesAnInterruptedPublication(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	command := fixture.command("sccache")
	entrypoint := filepath.Join(fixture.directory, "sccache")
	if err := os.MkdirAll(fixture.directory, 0o755); err != nil {
		t.Fatal(err)
	}
	earlier := []byte("#!/bin/sh\nexec earlier frontend\n")
	record, err := json.Marshal(managedCommandsRecord{Schema: 1, Commands: []managedCommandRecordKey{
		managedCommandKey(ManagedEntrypoint{Command: command, Path: entrypoint}, sha256Hex(earlier))}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.directory, managedCommandsRecordName), record, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entrypoint, []byte("engine payload\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, want := range []ManagedEntrypointState{ManagedEntrypointStale, ManagedEntrypointCurrent} {
		plan, err := fixture.production.DescribeManagedCommands(fixture.directory, []ManagedCommand{command})
		if err != nil || plan.Entries[0].State != want {
			t.Fatalf("the interrupted publication is %v, %v; want %s", plan.Entries, err, want)
		}
		if want == ManagedEntrypointStale {
			if _, err := fixture.production.PrepareManagedCommands(fixture.directory, []ManagedCommand{command}); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestManagedCommandPrepareRefusesRecursiveFrontends(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	engine := fixture.command("sccache")
	if err := os.MkdirAll(fixture.directory, 0o755); err != nil {
		t.Fatal(err)
	}
	selfEngine := ManagedExecutable{Path: filepath.Join(fixture.directory, "sccache"), SHA256: engine.Engine.SHA256}
	if err := os.WriteFile(selfEngine.Path, []byte("engine payload\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	selfReference := commandWith(engine, func(c *ManagedCommand) { c.Engine = selfEngine })
	if _, err := fixture.production.DescribeManagedCommands(fixture.directory, []ManagedCommand{selfReference}); err == nil || !strings.Contains(err.Error(), "recursive") {
		t.Fatalf("entrypoint resolving to its own engine was accepted: %v", err)
	}
	chainedFrontend := fixture.command("act")
	chainedFrontend.Engine = ManagedExecutable{Path: filepath.Join(fixture.directory, "sccache"), SHA256: engine.Engine.SHA256}
	if _, err := fixture.production.DescribeManagedCommands(fixture.directory, []ManagedCommand{fixture.command("sccache"), chainedFrontend}); err == nil || !strings.Contains(err.Error(), "recursive") {
		t.Fatalf("engine resolving to another planned frontend was accepted: %v", err)
	}
	rawReference := fixture.command("act")
	rawReference.Raw = ManagedExecutable{Path: filepath.Join(fixture.directory, "sccache"), SHA256: engine.Raw.SHA256}
	rawReference.EngineArgs = slices.Clone(rawReference.EngineArgs)
	rawReference.EngineArgs[5] = rawReference.Raw.Path
	if _, err := fixture.production.DescribeManagedCommands(fixture.directory, []ManagedCommand{fixture.command("sccache"), rawReference}); err == nil || !strings.Contains(err.Error(), "recursive") {
		t.Fatalf("raw executable resolving to a planned frontend was accepted: %v", err)
	}
	if err := os.Remove(selfEngine.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands); err != nil {
		t.Fatal(err)
	}
	published := fixture.command("act")
	published.Engine = ManagedExecutable{Path: filepath.Join(fixture.directory, "sccache"), SHA256: engine.Engine.SHA256}
	if _, err := fixture.production.DescribeManagedCommands(fixture.directory, []ManagedCommand{published}); err == nil || !strings.Contains(err.Error(), "recursive") {
		t.Fatalf("engine resolving to an already published frontend was accepted: %v", err)
	}
}

func TestManagedCommandDestinationRacePreservesTheWinner(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	plan, err := fixture.production.DescribeManagedCommands(fixture.directory, fixture.commands)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fixture.directory, 0o755); err != nil {
		t.Fatal(err)
	}
	winner := []byte("#!/bin/sh\nexit 3\n")
	if err := os.WriteFile(filepath.Join(fixture.directory, "sccache"), winner, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fixture.production.applyManagedCommandPlan(plan); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("a raced destination was overwritten: %v", err)
	}
	kept, err := os.ReadFile(filepath.Join(fixture.directory, "sccache"))
	if err != nil || !bytes.Equal(kept, winner) {
		t.Fatalf("the racing writer's bytes were not preserved: %q %v", kept, err)
	}
	if _, err := os.Lstat(filepath.Join(fixture.directory, "act")); !os.IsNotExist(err) {
		t.Fatal("a refused batch published another command")
	}
	assertNoManagedCommandTemporaries(t, fixture.directory)
}

func TestManagedCommandPartialFailureCleansItsOwnTemporaries(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	plan, err := fixture.production.DescribeManagedCommands(fixture.directory, fixture.commands)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fixture.directory, "act"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fixture.production.applyManagedCommandPlan(plan); err == nil {
		t.Fatal("publication over an unusable destination succeeded")
	}
	published, err := os.ReadFile(filepath.Join(fixture.directory, "sccache"))
	if err != nil {
		t.Fatalf("the first entrypoint of a partially failed batch was not published: %v", err)
	}
	if want := []byte("engine payload\n"); !bytes.Equal(published, want) {
		t.Fatalf("partially published entrypoint does not hold the engine's copy:\n%s", published)
	}
	if _, err := os.Lstat(filepath.Join(fixture.directory, "act")); err != nil {
		t.Fatalf("the foreign directory was not preserved: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(fixture.directory, managedCommandsRecordName)); !os.IsNotExist(err) {
		t.Fatal("a partially failed batch still wrote its ownership record")
	}
	assertNoManagedCommandTemporaries(t, fixture.directory)
	if _, err := fixture.production.DescribeManagedCommands(fixture.directory, fixture.commands); err == nil {
		t.Fatal("an entrypoint replaced by a directory still prepares")
	}
}

func assertNoManagedCommandTemporaries(t *testing.T, directory string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".keroack-download-") || strings.HasPrefix(entry.Name(), ".keroack-publication-") {
			t.Fatalf("publication temporary %s was not cleaned up", entry.Name())
		}
	}
}

func TestManagedCommandPrepareSerializesThroughThePublicationLock(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	unlock, err := acquirePublicationLock(fixture.layout)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands); err == nil || !strings.Contains(err.Error(), "publication") {
		t.Fatalf("preparation ran beside a held publication lock: %v", err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands); err != nil {
		t.Fatal(err)
	}
}

func TestManagedCommandWindowsTargetFailsClosedOnPosixHosts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Windows publication is a later activation bridge")
	}
	fixture := newManagedCommandFixture(t)
	windows := []ManagedCommand{
		{Name: "sccache", PlatformID: "windows-x64", Engine: ManagedExecutable{Path: `C:\tools\keroack-provision.exe`, SHA256: fixture.command("sccache").Engine.SHA256}, Raw: ManagedExecutable{Path: `C:\tools\sccache.exe`, SHA256: fixture.command("sccache").Raw.SHA256}},
		{Name: "act", PlatformID: "windows-arm64", Engine: ManagedExecutable{Path: `C:\tools\keroack-provision.exe`, SHA256: fixture.command("act").Engine.SHA256}, Raw: ManagedExecutable{Path: `C:\tools\act.exe`, SHA256: fixture.command("act").Raw.SHA256}},
	}
	for _, command := range windows {
		if _, err := fixture.production.PrepareManagedCommands(fixture.directory, []ManagedCommand{command}); err == nil {
			t.Fatalf("Windows-target %s prepared on a POSIX host; no activation is claimed", command.Name)
		}
		if _, err := os.Lstat(fixture.directory); !os.IsNotExist(err) {
			t.Fatalf("Windows-target %s mutated the destination on a POSIX host", command.Name)
		}
	}
}

func TestManagedCommandNativeFrontendPublishesVerifiedEngineCopy(t *testing.T) {
	t.Parallel()
	fixture := newManagedCommandFixture(t)
	command := fixture.command("act")
	entry := ManagedEntrypoint{
		Command: commandWith(command, func(c *ManagedCommand) { c.PlatformID = "windows-x64" }),
		Path:    filepath.Join(fixture.directory, "act.exe"),
		State:   ManagedEntrypointAbsent,
	}
	if err := fixture.production.applyManagedCommandPlan(ManagedCommandsPlan{Directory: fixture.directory, Entries: []ManagedEntrypoint{entry}}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(entry.Path)
	if err != nil {
		t.Fatal(err)
	}
	engineBody, err := os.ReadFile(command.Engine.Path)
	if err != nil || !bytes.Equal(body, engineBody) {
		t.Fatalf("native frontend is not a copy of the verified engine: %v", err)
	}
	info, err := os.Stat(entry.Path)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("native frontend is not executable: %v %v", info, err)
	}
	record := readManagedCommandsRecordFile(t, fixture.directory)
	if len(record.Commands) != 1 || record.Commands[0].Entrypoint != "act.exe" || record.Commands[0].ContentSHA != command.Engine.SHA256 {
		t.Fatalf("record does not own the native frontend by its engine digest: %#v", record)
	}
	published, err := os.Stat(entry.Path)
	if err != nil {
		t.Fatal(err)
	}
	entry.State = ManagedEntrypointCurrent
	if err := fixture.production.applyManagedCommandPlan(ManagedCommandsPlan{Directory: fixture.directory, Entries: []ManagedEntrypoint{entry}}); err != nil {
		t.Fatal(err)
	}
	again, err := os.Stat(entry.Path)
	if err != nil || !os.SameFile(published, again) {
		t.Fatalf("current native frontend was rewritten: %v", err)
	}
}

func TestHeavyManagedFrontendsForwardExactArgumentsHandlesAndStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Windows frontend dispatch is a later activation bridge")
	}
	fixture := newManagedCommandFixture(t)
	engineBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	enginePayload, err := os.ReadFile(engineBinary)
	if err != nil {
		t.Fatal(err)
	}
	for i := range fixture.commands {
		fixture.commands[i].Engine = ManagedExecutable{Path: engineBinary, SHA256: sha256Hex(enginePayload)}
	}
	plan, err := fixture.production.PrepareManagedCommands(fixture.directory, fixture.commands)
	if err != nil {
		t.Fatal(err)
	}
	arguments := []string{
		"",
		"compile argument with spaces",
		`single 'quotes' embedded`,
		`double "quotes" and $dollar and $@`,
		"tab\tand\nnewline",
		"héllo→世界",
		"back\\slash",
		"*",
		strings.Repeat("long-", 512),
	}
	for _, command := range fixture.commands {
		entry, err := managedPlanEntry(plan, command.Name)
		if err != nil {
			t.Fatal(err)
		}
		run := exec.Command(entry.Path, arguments...)
		run.Stdin = strings.NewReader("piped standard input\n")
		run.Env = append(os.Environ(), "KEROACK_MANAGED_ENGINE_MARKER=forwarded marker", "KEROACK_MANAGED_ENGINE_EXIT=42")
		var stdout, stderr bytes.Buffer
		run.Stdout, run.Stderr = &stdout, &stderr
		err = run.Run()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatalf("%s frontend failed to exec: %v", command.Name, err)
		}
		if code := run.ProcessState.ExitCode(); code != 42 {
			t.Fatalf("%s frontend did not preserve the engine's exit status: %d", command.Name, code)
		}
		var report struct {
			Argv   []string `json:"argv"`
			Stdin  string   `json:"stdin"`
			Marker string   `json:"marker"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("%s frontend stdout is not the engine's report: %v\n%s", command.Name, err, stdout.String())
		}
		want := append(slices.Clone(command.EngineArgs), arguments...)
		if !slices.Equal(report.Argv, want) {
			t.Fatalf("%s frontend did not forward exact argv:\nwant %#v\ngot  %#v", command.Name, want, report.Argv)
		}
		if report.Stdin != "piped standard input\n" {
			t.Fatalf("%s frontend did not preserve standard input: %q", command.Name, report.Stdin)
		}
		if report.Marker != "forwarded marker" {
			t.Fatalf("%s frontend did not preserve the environment: %q", command.Name, report.Marker)
		}
		if !strings.Contains(stderr.String(), "engine stderr marker") {
			t.Fatalf("%s frontend did not preserve standard error: %q", command.Name, stderr.String())
		}
	}
}
