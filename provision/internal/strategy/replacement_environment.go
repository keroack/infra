package strategy

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/win32"
)

const (
	maxPublicationJournalBytes = 32 << 20
	appendingRunnerFiles       = "appending-runner-files"
)

type persistedFileState struct {
	Exists bool   `json:"exists"`
	Data   []byte `json:"data"`
	Mode   uint32 `json:"mode"`
}

type publicationFile struct {
	Path   string             `json:"path"`
	Before persistedFileState `json:"before"`
	After  persistedFileState `json:"after"`
}

type publicationValue struct {
	Name   string                 `json:"name"`
	Before win32.EnvironmentValue `json:"before"`
	After  win32.EnvironmentValue `json:"after"`
}

type replacementPublication struct {
	Files       []publicationFile  `json:"files"`
	Registry    []publicationValue `json:"registry"`
	RunnerFiles *actionsPaths      `json:"runner_files,omitempty"`
}

func savedFileState(state fileState) persistedFileState {
	return persistedFileState{Exists: state.exists, Data: append([]byte{}, state.data...), Mode: uint32(state.mode)}
}

func (saved persistedFileState) matches(state fileState) bool {
	return saved.Exists == state.exists && (!saved.Exists || (saved.Mode == uint32(state.mode) && bytes.Equal(saved.Data, state.data)))
}

func (p *Production) prepareReplacementPublication(request PublicationRequest, rootFiles, files []fileMutation, registry []registryMutation) error {
	transaction := p.pendingReplacement
	if transaction == nil {
		return nil
	}
	if transaction.Phase != "swapping" {
		return fmt.Errorf("replacement is not awaiting publication")
	}
	if err := p.validatePreparedPublication(transaction, request, rootFiles, files, registry); err != nil {
		return err
	}
	publication := &replacementPublication{Files: []publicationFile{}, Registry: []publicationValue{}}
	if p.Publisher.runnerFiles != nil {
		publication.RunnerFiles = &p.Publisher.runnerFiles.paths
	}
	for _, mutation := range files {
		publication.Files = append(publication.Files, publicationFile{Path: mutation.path, Before: savedFileState(mutation.before), After: persistedFileState{Exists: true, Data: append([]byte{}, mutation.after...), Mode: managedFileMode(uint32(mutation.mode))}})
	}
	for _, mutation := range registry {
		publication.Registry = append(publication.Registry, publicationValue{Name: mutation.name, Before: mutation.before, After: mutation.after})
	}
	if err := validateReplacementPublication(publication); err != nil {
		return err
	}
	if err := p.writePublicationAuthority(transaction, publication); err != nil {
		return err
	}
	transaction.Publication = publication
	if err := p.setReplacementPublicationPhase("publishing"); err != nil {
		transaction.Publication = nil
		return err
	}
	return nil
}

func validateReplacementPublication(publication *replacementPublication) error {
	if publication == nil {
		return nil
	}
	if len(publication.Files) > 64 || len(publication.Registry) > 32 {
		return fmt.Errorf("publication journal has too many targets")
	}
	seen := map[string]bool{}
	if paths := publication.RunnerFiles; paths != nil {
		if len(publication.Registry) != 0 || paths[0] == paths[1] {
			return fmt.Errorf("invalid runner publication intent")
		}
		for _, path := range paths {
			if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsAny(path, "\x00\r\n") {
				return fmt.Errorf("invalid runner command file path")
			}
			seen[path] = true
		}
	}
	total := 0
	for _, file := range publication.Files {
		if !filepath.IsAbs(file.Path) || filepath.Clean(file.Path) != file.Path || strings.ContainsRune(file.Path, '\x00') || seen[file.Path] {
			return fmt.Errorf("invalid publication journal target")
		}
		seen[file.Path] = true
		if err := validatePhysicalAncestors(file.Path); err != nil {
			return err
		}
		for _, state := range []persistedFileState{file.Before, file.After} {
			if state.Mode&^uint32(0o777) != 0 || (!state.Exists && (len(state.Data) != 0 || state.Mode != 0)) {
				return fmt.Errorf("invalid publication journal file state")
			}
			total += len(state.Data)
		}
		if !file.After.Exists {
			return fmt.Errorf("invalid publication after-state")
		}
	}
	for _, value := range publication.Registry {
		key := strings.ToUpper(value.Name)
		if _, ok := environmentVariableNames[key]; !ok && key != "PATH" {
			return fmt.Errorf("invalid publication registry name")
		}
		if seen["registry:"+key] {
			return fmt.Errorf("duplicate publication registry name")
		}
		seen["registry:"+key] = true
		total += len(value.Before.Value) + len(value.After.Value)
	}
	if total > 8<<20 {
		return fmt.Errorf("publication journal exceeds data limit")
	}
	return nil
}

func (p *Production) commitReplacementPublication() error {
	transaction := p.pendingReplacement
	if transaction == nil {
		return nil
	}
	if transaction.Phase != "publishing" && transaction.Phase != appendingRunnerFiles {
		return fmt.Errorf("replacement publication intent is missing")
	}
	return p.setReplacementPublicationPhase("published")
}

func (transaction *managedReplacement) runnerPublicationCommitted() bool {
	return transaction != nil && transaction.Publication != nil && transaction.Publication.RunnerFiles != nil &&
		(transaction.Phase == "published" || transaction.Phase == "finished" &&
			!slices.ContainsFunc(transaction.Roots, func(root replacementRoot) bool { return root.Rollback != "" }))
}

func runnerPostPublicationError(operation string, err error) error {
	if err == nil {
		return nil
	}
	return &engine.CommittedRunnerPublicationError{Cause: fmt.Errorf("%s: %w", operation, err)}
}

func (p *Production) setReplacementPublicationPhase(phase string) error {
	transaction := p.pendingReplacement
	before := transaction.Phase
	transaction.Phase = phase
	if err := p.saveReplacement(transaction); err != nil {
		transaction.Phase = before
		return err
	}
	return nil
}

func (p *Production) rollbackReplacementPublication(transaction *managedReplacement) (result error) {
	if transaction.Publication == nil {
		return nil
	}
	if transaction.Phase == appendingRunnerFiles {
		paths := transaction.Publication.RunnerFiles
		return fmt.Errorf("runner append delivery is unconfirmed for GITHUB_ENV (%s) or GITHUB_PATH (%s); preserving pending transaction for %s and its roots; explicitly resolve it before retrying", paths[0], paths[1], transaction.Package)
	}
	if err := validateReplacementPublication(transaction.Publication); err != nil {
		return err
	}
	unlock, err := acquirePublicationLock(p.Layout)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, unlock()) }()
	store := p.Publisher.userEnvironment
	if store == nil {
		store = nativeUserEnvironment{}
	}
	var registry []registryMutation
	var files []fileMutation
	for i := len(transaction.Publication.Registry) - 1; i >= 0; i-- {
		value := transaction.Publication.Registry[i]
		current, err := store.Get(value.Name)
		if err != nil {
			return err
		}
		if current == value.Before {
			continue
		}
		if current != value.After {
			return fmt.Errorf("publication recovery preserved concurrent user-environment edit: %s", value.Name)
		}
		registry = append(registry, registryMutation{name: value.Name, before: value.Before, after: value.After, store: store})
	}
	for i := len(transaction.Publication.Files) - 1; i >= 0; i-- {
		file := transaction.Publication.Files[i]
		current, err := readFileState(file.Path)
		if err != nil {
			return err
		}
		if file.Before.matches(current) {
			continue
		}
		if !file.After.matches(current) {
			return fmt.Errorf("publication recovery preserved concurrent file edit: %s", file.Path)
		}
		files = append(files, fileMutation{path: file.Path, before: fileState{exists: file.Before.Exists, data: file.Before.Data, mode: os.FileMode(file.Before.Mode)}, afterState: current})
	}
	for _, mutation := range registry {
		if err := mutation.rollback(); err != nil {
			return err
		}
	}
	for _, mutation := range files {
		if err := mutation.rollback(); err != nil {
			return err
		}
	}
	return nil
}
