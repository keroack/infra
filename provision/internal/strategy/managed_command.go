package strategy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/keroack/infra/provision/internal/host"
	"github.com/keroack/infra/provision/internal/platform"
)

// ManagedExecutable names one physical executable file by its absolute path and
// SHA-256 digest. The file is verified against both fields before any mutation;
// a missing, tampered or stale file fails closed.
type ManagedExecutable struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// ManagedCommand describes one managed command entrypoint: a published frontend,
// a verified copy of the engine, that recovers its fixed leading arguments from
// its directory's record and runs with them before the caller's exact argv, in
// the caller's whole environment. The engine, never the entrypoint, launches the
// verified raw executable: the frontend neither searches PATH nor interpolates a
// shell nor falls back to the raw executable, and it may not resolve to itself or
// to another published frontend.
type ManagedCommand struct {
	Name       string
	PlatformID string
	Engine     ManagedExecutable
	// EngineArgs starts with --infra ROOT NAME --managed --raw-executable RAW --.
	// Subsequent fixed arguments precede the caller's exact argv.
	EngineArgs []string
	Raw        ManagedExecutable
}

// ManagedEntrypointState reports what a description found at one entrypoint.
// Foreign files are always preserved; only proven-own entrypoints are replaced.
type ManagedEntrypointState string

const (
	ManagedEntrypointAbsent  ManagedEntrypointState = "absent"
	ManagedEntrypointCurrent ManagedEntrypointState = "current"
	ManagedEntrypointStale   ManagedEntrypointState = "stale"
	ManagedEntrypointForeign ManagedEntrypointState = "foreign"
)

// ManagedEntrypoint is the planned publication of one managed command.
type ManagedEntrypoint struct {
	Command  ManagedCommand
	Path     string
	State    ManagedEntrypointState
	observed directSnapshot
}

// ManagedCommandsPlan is the read-only result of describing managed commands in
// one directory; applying it is a separate, mutating step.
type ManagedCommandsPlan struct {
	Directory string
	Entries   []ManagedEntrypoint
}

const (
	managedCommandsRecordName     = ".keroack-managed-commands.json"
	maxManagedCommandsRecordBytes = 64 << 10
	maxManagedCommandEntrypoints  = 64
)

// managedCommandsRecord owns the entrypoints of one directory: preparation
// replaces only files whose bytes a record entry proves it published.
type managedCommandsRecord struct {
	Schema   int                       `json:"schema"`
	Commands []managedCommandRecordKey `json:"commands"`
}

type managedCommandRecordKey struct {
	Name       string            `json:"name"`
	Platform   string            `json:"platform"`
	Entrypoint string            `json:"entrypoint"`
	Engine     ManagedExecutable `json:"engine"`
	EngineArgs []string          `json:"engine_args,omitempty"`
	Raw        ManagedExecutable `json:"raw"`
	ContentSHA string            `json:"content_sha256"`
}

var managedCommandDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func managedCommandText(value string) bool {
	return utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n")
}

func managedCommandName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`) && managedCommandText(name)
}

// managedEntrypointName names the native executable frontend of one command on a
// platform, the engine's own copy on every platform: a POSIX script would stand
// between the caller and the engine and drop environment names that are not
// shell identifiers, such as Cargo's CARGO_BIN_EXE_<bin> for a hyphenated
// binary. On Windows the helper owns the .exe suffix and refuses script names
// such as .cmd and any explicit suffix.
func managedEntrypointName(command ManagedCommand) (string, error) {
	if !managedCommandName(command.Name) {
		return "", fmt.Errorf("managed command requires a bare command name")
	}
	if _, err := host.ArtifactName(command.PlatformID); err != nil {
		return "", err
	}
	switch {
	case strings.HasPrefix(command.PlatformID, "windows-"):
		if strings.Contains(command.Name, ".") {
			return "", fmt.Errorf("managed command %q on %s publishes only a native executable frontend: script names such as .cmd and explicit suffixes are refused", command.Name, command.PlatformID)
		}
		return command.Name + ".exe", nil
	case strings.HasPrefix(command.PlatformID, "linux-"), strings.HasPrefix(command.PlatformID, "macos-"):
		return command.Name, nil
	}
	return "", fmt.Errorf("managed command %q targets unsupported platform %q", command.Name, command.PlatformID)
}

func validateManagedCommandIdentity(command ManagedCommand) (string, error) {
	entrypointName, err := managedEntrypointName(command)
	if err != nil {
		return "", err
	}
	for _, identity := range []struct {
		role       string
		executable ManagedExecutable
	}{{"engine", command.Engine}, {"raw executable", command.Raw}} {
		path := identity.executable.Path
		if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || !managedCommandText(path) {
			return "", fmt.Errorf("managed command %q requires its %s's absolute clean physical path", command.Name, identity.role)
		}
		if !managedCommandDigest.MatchString(identity.executable.SHA256) {
			return "", fmt.Errorf("managed command %q requires its %s's verified SHA-256 digest", command.Name, identity.role)
		}
	}
	if command.Engine.Path == command.Raw.Path || command.Engine.SHA256 == command.Raw.SHA256 {
		return "", fmt.Errorf("managed command %q must not fall back to its raw executable: engine and raw identities must differ", command.Name)
	}
	return entrypointName, nil
}

func validateManagedCommand(command ManagedCommand) (string, error) {
	entrypointName, err := validateManagedCommandIdentity(command)
	if err != nil {
		return "", err
	}
	for _, argument := range command.EngineArgs {
		if !managedCommandText(argument) {
			return "", fmt.Errorf("managed command %q has an invalid fixed engine argument", command.Name)
		}
	}
	args := command.EngineArgs
	if len(args) < 7 || args[0] != "--infra" || !filepath.IsAbs(args[1]) || filepath.Clean(args[1]) != args[1] ||
		!slices.Contains([]string{"sccache", "act"}, command.Name) || args[2] != command.Name || args[3] != "--managed" ||
		args[4] != "--raw-executable" || args[5] != command.Raw.Path || args[6] != "--" {
		return "", fmt.Errorf("managed command %q requires fixed --infra ROOT %s --managed --raw-executable PATH -- dispatch", command.Name, command.Name)
	}
	return entrypointName, nil
}

// managedCommandDirectory admits only a dedicated directory inside the
// publication state authority, so published frontends never land in foreign
// trees such as /usr/local/bin.
func (p *Production) managedCommandDirectory(directory string) error {
	if directory == "" || !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || !managedCommandText(directory) {
		return fmt.Errorf("managed commands require an absolute clean directory")
	}
	relative, err := filepath.Rel(p.Layout.State, directory)
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return fmt.Errorf("managed commands publish only inside a dedicated directory of the state publication authority %s", p.Layout.State)
	}
	return nil
}

func verifyManagedExecutable(command, role string, identity ManagedExecutable, hash func(*os.File) (string, error)) error {
	root, err := physicalDirectory(filepath.Dir(identity.Path), false)
	if err != nil {
		return fmt.Errorf("managed command %q cannot verify its %s at %s: %w", command, role, identity.Path, err)
	}
	defer root.Close()
	file, err := directFile(root, filepath.Base(identity.Path))
	if err != nil {
		return fmt.Errorf("managed command %q cannot verify its %s at %s: %w", command, role, identity.Path, err)
	}
	defer file.Close()
	if _, err := file.Stat(); err != nil {
		return fmt.Errorf("managed command %q cannot verify its %s at %s: %w", command, role, identity.Path, err)
	}
	digest, err := hash(file)
	if err != nil {
		return fmt.Errorf("managed command %q cannot verify its %s at %s: %w", command, role, identity.Path, err)
	}
	if digest != identity.SHA256 {
		return fmt.Errorf("managed command %q has an unverified %s at %s: the file is missing, tampered with or stale", command, role, identity.Path)
	}
	return nil
}

// verifyManagedCommands verifies each distinct engine and raw executable once,
// checking every declared digest against the one physical file. Equal paths and
// equal digests are already refused by validation; a path shared by several
// commands must carry the same digest in each of them.
func verifyManagedCommands(entries []ManagedEntrypoint, hash func(*os.File) (string, error)) error {
	verified := map[string]string{}
	for _, entry := range entries {
		for _, identity := range []struct {
			role       string
			executable ManagedExecutable
		}{{"engine", entry.Command.Engine}, {"raw executable", entry.Command.Raw}} {
			if digest, shared := verified[identity.executable.Path]; shared {
				if digest == identity.executable.SHA256 {
					continue
				}
				return fmt.Errorf("managed command %q has an unverified %s at %s: the file is missing, tampered with or stale", entry.Command.Name, identity.role, identity.executable.Path)
			}
			if err := verifyManagedExecutable(entry.Command.Name, identity.role, identity.executable, hash); err != nil {
				return err
			}
			verified[identity.executable.Path] = identity.executable.SHA256
		}
	}
	return nil
}

// managedEntrypointSource is the verified publication source of one entrypoint,
// the engine itself, whose digest the published copy keeps.
func managedEntrypointSource(entry ManagedEntrypoint) (io.ReadCloser, string, int64, error) {
	root, err := physicalDirectory(filepath.Dir(entry.Command.Engine.Path), false)
	if err != nil {
		return nil, "", 0, err
	}
	defer root.Close()
	file, err := directFile(root, filepath.Base(entry.Command.Engine.Path))
	if err != nil {
		return nil, "", 0, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, "", 0, err
	}
	return file, entry.Command.Engine.SHA256, info.Size(), nil
}

func readManagedCommandsRecord(directory string) (managedCommandsRecord, directSnapshot, error) {
	record := managedCommandsRecord{}
	path := filepath.Join(directory, managedCommandsRecordName)
	err := readManagedJSON(path, &record, maxManagedCommandsRecordBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return managedCommandsRecord{}, directSnapshot{}, nil
	}
	if err != nil {
		return record, directSnapshot{}, fmt.Errorf("managed-command record at %s is unreadable; preserving entrypoints: %w", path, err)
	}
	if record.Schema != 1 || len(record.Commands) == 0 || len(record.Commands) > maxManagedCommandEntrypoints {
		return record, directSnapshot{}, fmt.Errorf("unsupported managed-command record at %s", path)
	}
	seen := map[string]bool{}
	for _, entry := range record.Commands {
		if seen[entry.Name] || !managedCommandDigest.MatchString(entry.ContentSHA) {
			return record, directSnapshot{}, fmt.Errorf("invalid managed-command record entry at %s", path)
		}
		command := entry.command()
		// Legacy records establish ownership only, never dispatch or currentness.
		name, err := validateManagedCommandIdentity(command)
		if entry.EngineArgs != nil {
			name, err = validateManagedCommand(command)
		}
		if err != nil || name != entry.Entrypoint {
			return record, directSnapshot{}, fmt.Errorf("invalid managed-command dispatch at %s", path)
		}
		seen[entry.Name] = true
	}
	root, err := physicalDirectory(directory, false)
	if err != nil {
		return record, directSnapshot{}, err
	}
	defer root.Close()
	snapshot, err := snapshotDirectFile(root, managedCommandsRecordName)
	return record, snapshot, err
}

func recordOwnsEntry(record managedCommandsRecord, name, entrypoint, digest string) bool {
	for _, entry := range record.Commands {
		if entry.Name == name && entry.Entrypoint == entrypoint && entry.ContentSHA == digest {
			return true
		}
	}
	return false
}

// DescribeManagedCommands validates commands and their verified engine and raw
// identities and reports the entrypoint publication each needs in directory. It
// writes nothing: no publication, no service preparation.
func (p *Production) DescribeManagedCommands(directory string, commands []ManagedCommand) (ManagedCommandsPlan, error) {
	if err := p.managedCommandDirectory(directory); err != nil {
		return ManagedCommandsPlan{}, err
	}
	return p.describeManagedCommands(directory, commands)
}

func (p *Production) describeManagedCommands(directory string, commands []ManagedCommand) (ManagedCommandsPlan, error) {
	if len(commands) == 0 || len(commands) > maxManagedCommandEntrypoints {
		return ManagedCommandsPlan{}, fmt.Errorf("managed commands require between one and %d commands", maxManagedCommandEntrypoints)
	}
	plan := ManagedCommandsPlan{Directory: directory}
	names := map[string]bool{}
	for _, command := range commands {
		entrypointName, err := validateManagedCommand(command)
		if err != nil {
			return plan, err
		}
		if names[command.Name] {
			return plan, fmt.Errorf("duplicate managed command %q", command.Name)
		}
		names[command.Name] = true
		plan.Entries = append(plan.Entries, ManagedEntrypoint{
			Command: command,
			Path:    filepath.Join(directory, entrypointName),
			State:   ManagedEntrypointAbsent,
		})
	}
	record, _, err := readManagedCommandsRecord(directory)
	if err != nil {
		return plan, err
	}
	published := map[string]bool{}
	for _, entry := range plan.Entries {
		published[entry.Path] = true
	}
	for _, entry := range record.Commands {
		published[filepath.Join(directory, entry.Entrypoint)] = true
	}
	for _, entry := range plan.Entries {
		for _, identity := range []ManagedExecutable{entry.Command.Engine, entry.Command.Raw} {
			if published[identity.Path] {
				return plan, fmt.Errorf("recursive managed frontend: command %q resolves to the published entrypoint %s", entry.Command.Name, identity.Path)
			}
		}
	}
	if err := verifyManagedCommands(plan.Entries, p.digest); err != nil {
		return plan, err
	}
	root, err := physicalDirectory(directory, false)
	if errors.Is(err, fs.ErrNotExist) {
		return plan, nil
	}
	if err != nil {
		return plan, err
	}
	defer root.Close()
	for index := range plan.Entries {
		entry := &plan.Entries[index]
		name := filepath.Base(entry.Path)
		snapshot, err := snapshotDirectFile(root, name)
		if err != nil {
			return plan, fmt.Errorf("managed command %q has an unusable entrypoint at %s: %w", entry.Command.Name, entry.Path, err)
		}
		entry.observed = snapshot
		desired := entry.Command.Engine.SHA256
		switch {
		case snapshot.info == nil:
			entry.State = ManagedEntrypointAbsent
		case snapshot.hash == desired && slices.ContainsFunc(record.Commands, func(key managedCommandRecordKey) bool {
			return sameJSON(key, managedCommandKey(*entry, desired))
		}):
			entry.State = ManagedEntrypointCurrent
		// The engine's own bytes beside a record naming the entrypoint are a publication interrupted
		// before it rewrote the record.
		case recordOwnsEntry(record, entry.Command.Name, name, snapshot.hash),
			snapshot.hash == desired && slices.ContainsFunc(record.Commands, func(key managedCommandRecordKey) bool {
				return key.Name == entry.Command.Name && key.Entrypoint == name
			}):
			entry.State = ManagedEntrypointStale
		default:
			entry.State = ManagedEntrypointForeign
		}
	}
	return plan, nil
}

// PrepareManagedCommands describes commands under the publication lock and then
// publishes their entrypoints and one ownership record atomically per file,
// reusing the verified file-state and atomic replacement primitives. It neither
// binds a package, activates a runtime nor prepares a service.
func (p *Production) PrepareManagedCommands(directory string, commands []ManagedCommand) (ManagedCommandsPlan, error) {
	if err := p.managedCommandDirectory(directory); err != nil {
		return ManagedCommandsPlan{}, err
	}
	if len(commands) == 0 || len(commands) > maxManagedCommandEntrypoints {
		return ManagedCommandsPlan{}, fmt.Errorf("managed commands require between one and %d commands", maxManagedCommandEntrypoints)
	}
	unlock, err := acquirePublicationLock(p.Layout)
	if err != nil {
		return ManagedCommandsPlan{}, err
	}
	plan, describeErr := p.describeManagedCommands(directory, commands)
	var applyErr error
	if describeErr == nil {
		applyErr = p.applyManagedCommandPlan(plan)
	}
	return plan, errors.Join(describeErr, applyErr, unlock())
}

// applyManagedCommandPlan publishes one described plan. It refuses a stale plan
// whose destination changed after its description, preserves foreign files and
// cleans only its own temporaries on failure.
func (p *Production) applyManagedCommandPlan(plan ManagedCommandsPlan) error {
	if err := p.managedCommandDirectory(plan.Directory); err != nil {
		return err
	}
	for _, entry := range plan.Entries {
		if entry.State == ManagedEntrypointForeign {
			return fmt.Errorf("preserving foreign managed-command entrypoint: %s", entry.Path)
		}
	}
	if err := verifyManagedCommands(plan.Entries, directDigest); err != nil {
		return err
	}
	root, err := physicalDirectory(plan.Directory, true)
	if err != nil {
		return err
	}
	defer root.Close()
	record, recordSnapshot, err := readManagedCommandsRecord(plan.Directory)
	if err != nil {
		return err
	}
	next, changed := mergeManagedCommandsRecord(record, plan)
	body, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if len(body) > maxManagedCommandsRecordBytes || len(next.Commands) > maxManagedCommandEntrypoints {
		return fmt.Errorf("managed-command dispatch exceeds bounded record")
	}
	for _, entry := range plan.Entries {
		if entry.State == ManagedEntrypointCurrent {
			continue
		}
		source, digest, limit, err := managedEntrypointSource(entry)
		if err != nil {
			return fmt.Errorf("publishing managed command %q: %w", entry.Command.Name, err)
		}
		if err := replaceDirectFile(root, filepath.Base(entry.Path), source, digest, limit, 0o755, entry.observed); err != nil {
			return fmt.Errorf("publishing managed command %q: %w", entry.Command.Name, err)
		}
	}
	if !changed {
		return nil
	}
	sum := sha256.Sum256(body)
	return replaceDirectFile(root, managedCommandsRecordName, io.NopCloser(bytes.NewReader(body)), hex.EncodeToString(sum[:]), int64(len(body)), 0o600, recordSnapshot)
}

// mergeManagedCommandsRecord keeps entries this plan does not name and records
// each planned command with the digest of the bytes it publishes.
func mergeManagedCommandsRecord(record managedCommandsRecord, plan ManagedCommandsPlan) (managedCommandsRecord, bool) {
	entries := map[string]managedCommandRecordKey{}
	for _, entry := range record.Commands {
		entries[entry.Name] = entry
	}
	for _, entry := range plan.Entries {
		entries[entry.Command.Name] = managedCommandKey(entry, entry.Command.Engine.SHA256)
	}
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	slices.Sort(names)
	next := managedCommandsRecord{Schema: 1, Commands: make([]managedCommandRecordKey, 0, len(names))}
	for _, name := range names {
		next.Commands = append(next.Commands, entries[name])
	}
	return next, !sameJSON(next, record)
}

func sameJSON(left, right any) bool {
	a, aErr := json.Marshal(left)
	b, bErr := json.Marshal(right)
	return aErr == nil && bErr == nil && bytes.Equal(a, b)
}

func (entry managedCommandRecordKey) command() ManagedCommand {
	return ManagedCommand{Name: entry.Name, PlatformID: entry.Platform, Engine: entry.Engine, EngineArgs: slices.Clone(entry.EngineArgs), Raw: entry.Raw}
}

func managedCommandKey(entry ManagedEntrypoint, digest string) managedCommandRecordKey {
	return managedCommandRecordKey{Name: entry.Command.Name, Platform: entry.Command.PlatformID, Entrypoint: filepath.Base(entry.Path),
		Engine: entry.Command.Engine, EngineArgs: slices.Clone(entry.Command.EngineArgs), Raw: entry.Command.Raw, ContentSHA: digest}
}

// ManagedDispatch recovers a native frontend's fixed dispatch from its bounded
// sibling record, and names the engine the process runs as: a child it starts as
// the engine, such as its managed server, runs that verified engine copy, whose
// reserved name never dispatches again as the frontend. executable must come
// from os.Executable, never argv[0]. Source engines use keroack-provision[.exe]
// or host.ArtifactName(platformID); those reserved basenames bypass frontend
// metadata, retain their arguments and run as themselves. Every other executable
// name requires a verified frontend record. This read-only boundary neither
// publishes nor installs missing prerequisites.
func ManagedDispatch(executable, platformID string, args []string) ([]string, string, error) {
	policy, err := platform.ForNativeOS(runtime.GOOS)
	if err != nil {
		return nil, "", err
	}
	name := policy.AddressKey(filepath.Base(executable))
	artifact, err := host.ArtifactName(platformID)
	if err != nil {
		return nil, "", err
	}
	if name == policy.AddressKey("keroack-provision"+filepath.Ext(artifact)) || name == policy.AddressKey(artifact) {
		return args, executable, nil
	}
	record, _, err := readManagedCommandsRecord(filepath.Dir(executable))
	if err != nil {
		return nil, "", err
	}
	for _, key := range record.Commands {
		if policy.AddressKey(key.Entrypoint) != name {
			continue
		}
		command := key.command()
		if _, err := validateManagedCommand(command); err != nil {
			return nil, "", err
		}
		if command.PlatformID != platformID || key.ContentSHA != command.Engine.SHA256 {
			return nil, "", fmt.Errorf("managed entrypoint %s has incompatible platform or content identity", executable)
		}
		for _, path := range []string{executable, command.Engine.Path, command.Raw.Path} {
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil || policy.AddressKey(resolved) != policy.AddressKey(path) {
				return nil, "", fmt.Errorf("managed entrypoint requires an unredirected physical executable at %s", path)
			}
		}
		if err := verifyManagedExecutable(command.Name, "entrypoint", ManagedExecutable{Path: executable, SHA256: key.ContentSHA}, directDigest); err != nil {
			return nil, "", err
		}
		for _, identity := range []ManagedExecutable{command.Engine, command.Raw} {
			for _, directory := range []string{filepath.Dir(executable), filepath.Dir(identity.Path)} {
				siblings := record
				if directory != filepath.Dir(executable) {
					siblings, _, err = readManagedCommandsRecord(directory)
					if err != nil {
						return nil, "", err
					}
				}
				for _, published := range siblings.Commands {
					path := filepath.Join(directory, published.Entrypoint)
					info, err := os.Stat(identity.Path)
					target, targetErr := os.Stat(path)
					if identity.Path == path || err == nil && targetErr == nil && os.SameFile(info, target) {
						return nil, "", fmt.Errorf("recursive managed frontend at %s", path)
					}
				}
			}
		}
		if err := verifyManagedCommands([]ManagedEntrypoint{{Command: command}}, directDigest); err != nil {
			return nil, "", err
		}
		return append(slices.Clone(command.EngineArgs), args...), command.Engine.Path, nil
	}
	return nil, "", fmt.Errorf("managed entrypoint %s has no verified dispatch record", executable)
}
