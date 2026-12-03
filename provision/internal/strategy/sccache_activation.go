package strategy

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

type SccacheEnvironment struct {
	Wrapper, Root string
	WatchFiles    []string
	Guarded       *engine.ManagedSccache
}

// SccacheActivation keeps native ownership separate from CI's job-owned server.
type SccacheActivation interface {
	Describe(*Production, catalog.Package, string, map[string]string, string) (SccacheEnvironment, error)
	Prepare(*Production, catalog.Package, string, map[string]string, string) error
	Authority() *engine.ManagedSccache
}

type RawSccache struct{}

func (RawSccache) Authority() *engine.ManagedSccache { return nil }

func (RawSccache) Describe(p *Production, pkg catalog.Package, platformID string, _ map[string]string, root string) (SccacheEnvironment, error) {
	artifact, err := p.artifactFor(pkg, platformID)
	if err != nil {
		return SccacheEnvironment{}, err
	}
	if artifact.InstalledExecutable == nil {
		return SccacheEnvironment{}, fmt.Errorf("Rust compiler wrapper activation requires an installed executable")
	}
	return SccacheEnvironment{Wrapper: filepath.Join(root, filepath.FromSlash(*artifact.InstalledExecutable)), Root: root}, nil
}

func (RawSccache) Prepare(*Production, catalog.Package, string, map[string]string, string) error {
	return nil
}

type ManagedSccache struct {
	EnginePath, InfraRoot string
}

func (ManagedSccache) Authority() *engine.ManagedSccache {
	return &engine.ManagedSccache{Schema: engine.ManagedSccacheSchema, State: engine.SccacheNone}
}

func (m ManagedSccache) command(p *Production, pkg catalog.Package, platformID string, roots map[string]string) (ManagedCommand, string, error) {
	raw, err := p.DescribeSccacheExecutable(pkg, platformID, roots)
	if err != nil {
		return ManagedCommand{}, "", err
	}
	root, err := physicalDirectory(filepath.Dir(m.EnginePath), false)
	if err != nil {
		return ManagedCommand{}, "", err
	}
	defer root.Close()
	file, err := directFile(root, filepath.Base(m.EnginePath))
	if err != nil {
		return ManagedCommand{}, "", err
	}
	defer file.Close()
	digest, err := directDigest(file)
	if err != nil {
		return ManagedCommand{}, "", err
	}
	command := ManagedCommand{Name: "sccache", PlatformID: platformID,
		Engine: ManagedExecutable{Path: m.EnginePath, SHA256: digest}, Raw: ManagedExecutable{Path: raw.Path, SHA256: raw.SHA256},
		EngineArgs: []string{"--infra", m.InfraRoot, "sccache", "--managed", "--raw-executable", raw.Path, "--"}}
	body, _ := json.Marshal(command)
	directory := filepath.Join(p.Layout.State, "managed-commands", fmt.Sprintf("%x", sha256.Sum256(body)))
	// The frontend runs its directory's own copy of the engine, so cleaning the cache that built
	// the engine never breaks it.
	command.Engine.Path = filepath.Join(directory, filepath.Base(m.EnginePath))
	return command, directory, nil
}

func (m ManagedSccache) Describe(p *Production, pkg catalog.Package, platformID string, roots map[string]string, _ string) (SccacheEnvironment, error) {
	command, directory, err := m.command(p, pkg, platformID, roots)
	if err != nil {
		return SccacheEnvironment{}, err
	}
	plan, err := p.DescribeManagedCommands(directory, []ManagedCommand{command})
	environment := SccacheEnvironment{Root: directory,
		WatchFiles: []string{filepath.Join(directory, managedCommandsRecordName), command.Engine.Path, command.Raw.Path}}
	for _, entry := range plan.Entries {
		environment.WatchFiles = append(environment.WatchFiles, entry.Path)
	}
	if err != nil {
		return environment, err
	}
	if plan.Entries[0].State != ManagedEntrypointCurrent {
		return environment, fmt.Errorf("native sccache frontend requires explicit install: %s", plan.Entries[0].Path)
	}
	environment.Wrapper = plan.Entries[0].Path
	environment.Guarded = &engine.ManagedSccache{Schema: engine.ManagedSccacheSchema, State: engine.SccacheManaged,
		Ensure:              []string{environment.Wrapper, engine.SccachePrepareGuardedOption},
		CompilerEnvironment: [][2]string{{engine.SccacheAttachOnlyVariable, "1"}},
		Bindings:            map[string]string{"RUSTC_WRAPPER": environment.Wrapper},
		Path:                directory}
	return environment, nil
}

func (m ManagedSccache) Prepare(p *Production, pkg catalog.Package, platformID string, roots map[string]string, _ string) error {
	command, directory, err := m.command(p, pkg, platformID, roots)
	if err != nil {
		return err
	}
	if err := publishCopy(m.EnginePath, command.Engine, 0o755); err != nil {
		return err
	}
	_, err = p.PrepareManagedCommands(directory, []ManagedCommand{command})
	return err
}

// publishCopy places source at target with mode, verified by its digest, unless the copy there
// is already current.
func publishCopy(source string, target ManagedExecutable, mode os.FileMode) error {
	destination, err := physicalDirectory(filepath.Dir(target.Path), true)
	if err != nil {
		return err
	}
	defer destination.Close()
	name := filepath.Base(target.Path)
	before, err := snapshotDirectFile(destination, name)
	if err != nil || before.hash == target.SHA256 {
		return err
	}
	root, err := physicalDirectory(filepath.Dir(source), false)
	if err != nil {
		return err
	}
	defer root.Close()
	file, err := directFile(root, filepath.Base(source))
	if err != nil {
		return err
	}
	return replaceDirectFile(destination, name, file, target.SHA256, maxArchiveBytes, mode, before)
}
