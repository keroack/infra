package strategy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/win32"
)

// PublicationIdentity binds global references to the payloads selected by an install.
// Retirement must supply that same identity; a newer publication is a conflict.
type PublicationIdentity struct {
	Catalog  string            `json:"catalog"`
	Platform string            `json:"platform"`
	Version  string            `json:"version"`
	Roots    map[string]string `json:"roots"`
}

type ownedProfile struct {
	Path      string `json:"path"`
	Before    []byte `json:"before"`
	After     []byte `json:"after"`
	Separator bool   `json:"separator"`
}

type ownedPublicationPath struct {
	Before win32.EnvironmentValue `json:"before"`
	Kind   uint32                 `json:"kind"`
	Added  []string               `json:"added"`
}

type publicationOwnership struct {
	Schema   int                   `json:"schema"`
	Owner    string                `json:"owner"`
	Identity PublicationIdentity   `json:"identity"`
	Profiles []ownedProfile        `json:"profiles"`
	Registry []publicationValue    `json:"registry"`
	Path     *ownedPublicationPath `json:"path,omitempty"`
}

func (record publicationOwnership) bounded() bool {
	return len(record.Profiles) <= 32 && len(record.Registry) <= 32 && (record.Path == nil || len(record.Path.Added) <= 128)
}

func (p DefaultPublisher) publicationOwnershipPath(owner string) (string, error) {
	if !catalog.ValidInstallUnit(owner) {
		return "", fmt.Errorf("invalid publication owner")
	}
	base := p.Layout.State
	if p.Layout.Home != "" {
		base = filepath.Join(p.Layout.Home, ".local", "state", "keroack", "infra")
	}
	path := filepath.Join(base, "publication-ownership", owner+".json")
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("publication ownership requires an absolute state path")
	}
	return path, nil
}

func (p DefaultPublisher) readPublicationOwnership(owner string) (publicationOwnership, fileState, string, error) {
	path, err := p.publicationOwnershipPath(owner)
	if err != nil {
		return publicationOwnership{}, fileState{}, "", err
	}
	state, err := readFileState(path)
	if err != nil {
		return publicationOwnership{}, state, path, err
	}
	record := publicationOwnership{Schema: 1, Owner: owner}
	if state.exists {
		if err := readManagedJSON(path, &record, 8<<20); err != nil {
			return record, state, path, err
		}
		if record.Schema != 1 || record.Owner != owner || !record.bounded() {
			return record, state, path, fmt.Errorf("invalid publication ownership")
		}
	}
	return record, state, path, nil
}

// profileBlock returns the exact marked span, including its terminating newline.
func profileBlock(content []byte, owner string) (int, int, error) {
	if _, err := replaceBlock(content, owner, nil); err != nil {
		return 0, 0, err
	}
	begin := []byte("# >>> keroack " + owner + " >>>")
	end := []byte("# <<< keroack " + owner + " <<<")
	start := bytes.Index(content, begin)
	if start < 0 {
		return 0, 0, nil
	}
	stop := bytes.Index(content, end) + len(end)
	if stop < len(content) && content[stop] == '\n' {
		stop++
	}
	return start, stop, nil
}

func (owned ownedProfile) restore(content []byte, owner string) ([]byte, error) {
	start, stop, err := profileBlock(content, owner)
	if err != nil {
		return nil, fmt.Errorf("owned profile block changed: %s", owned.Path)
	}
	if stop == 0 {
		return content, nil
	}
	if owned.Separator {
		if start == 0 || content[start-1] != '\n' {
			return nil, fmt.Errorf("owned profile separator changed: %s", owned.Path)
		}
		start--
	}
	restored := append([]byte{}, content[:start]...)
	restored = append(restored, owned.Before...)
	return append(restored, content[stop:]...), nil
}

func (owned ownedPublicationPath) restore(current win32.EnvironmentValue) (win32.EnvironmentValue, error) {
	if !current.Exists || current.Kind != owned.Kind {
		return current, fmt.Errorf("owned Path type changed")
	}
	entries := strings.Split(current.Value, ";")
	for _, added := range owned.Added {
		matches := 0
		index := -1
		for i, entry := range entries {
			if windowsPathKey(entry) == windowsPathKey(added) {
				matches++
				index = i
			}
		}
		if added == "" || matches != 1 || entries[index] != added {
			return current, fmt.Errorf("owned Path entry changed: %s", added)
		}
		entries = slices.Delete(entries, index, index+1)
	}
	current.Value = strings.Join(entries, ";")
	if current.Value == owned.Before.Value {
		return owned.Before, nil
	}
	return current, nil
}

func (p DefaultPublisher) registryStore() userEnvironment {
	if p.userEnvironment != nil {
		return p.userEnvironment
	}
	return nativeUserEnvironment{}
}

// prepareUserPublication validates all old references before preparing any writes.
// The receipt is itself a file mutation, so publication and replacement rollback
// restore the original authority together with its references.
func (p DefaultPublisher) prepareUserPublication(request PublicationRequest, retract bool) ([]fileMutation, []registryMutation, error) {
	old, state, path, err := p.readPublicationOwnership(request.Owner)
	if err != nil {
		return nil, nil, err
	}
	if retract && (!state.exists || !reflect.DeepEqual(old.Identity, request.Identity)) {
		return nil, nil, fmt.Errorf("publication retirement identity is unproven or superseded")
	}
	files, err := p.prepareFiles(request)
	if err != nil {
		return nil, nil, err
	}
	profileFiles := len(files)
	profiles := map[string]ownedProfile{}
	for _, owned := range old.Profiles {
		if _, duplicate := profiles[owned.Path]; duplicate || !slices.ContainsFunc(p.Layout.Profiles, func(profile ShellProfile) bool { return profile.Path == owned.Path }) {
			return nil, nil, fmt.Errorf("publication profile context changed: %s", owned.Path)
		}
		current, err := readFileState(owned.Path)
		if err != nil {
			return nil, nil, err
		}
		restored, err := owned.restore(current.data, request.Owner)
		if err != nil {
			return nil, nil, err
		}
		profiles[owned.Path] = owned
		if !slices.ContainsFunc(files, func(file fileMutation) bool { return file.path == owned.Path }) {
			files = append(files, fileMutation{path: owned.Path, before: current, after: restored, mode: current.mode})
		}
	}
	next := publicationOwnership{Schema: 1, Owner: request.Owner, Identity: request.Identity}
	for _, file := range files[:profileFiles] {
		start, stop, err := profileBlock(file.after, request.Owner)
		if err != nil {
			return nil, nil, err
		}
		if stop == 0 {
			continue
		}
		owned, ok := profiles[file.path]
		if !ok {
			beforeStart, beforeStop, err := profileBlock(file.before.data, request.Owner)
			if err != nil {
				return nil, nil, err
			}
			owned = ownedProfile{Path: file.path, Before: append([]byte{}, file.before.data[beforeStart:beforeStop]...), Separator: beforeStop == 0 && len(file.before.data) > 0 && !bytes.HasSuffix(file.before.data, []byte("\n"))}
		}
		owned.After = append([]byte{}, file.after[start:stop]...)
		next.Profiles = append(next.Profiles, owned)
	}
	store := p.registryStore()
	baseline := map[string]win32.EnvironmentValue{}
	actual := map[string]win32.EnvironmentValue{}
	order := []string{}
	for _, value := range old.Registry {
		key := strings.ToLower(value.Name)
		if key == "path" || slices.Contains(order, key) {
			return nil, nil, fmt.Errorf("invalid owned Registry value")
		}
		current, err := store.Get(value.Name)
		if err != nil {
			return nil, nil, err
		}
		if current != value.After {
			return nil, nil, fmt.Errorf("owned Registry value changed: %s", value.Name)
		}
		baseline[key], actual[key] = value.Before, current
		order = append(order, key)
	}
	if old.Path != nil {
		current, err := store.Get("Path")
		if err != nil {
			return nil, nil, err
		}
		restored, err := old.Path.restore(current)
		if err != nil {
			return nil, nil, err
		}
		baseline["path"], actual["path"] = restored, current
		order = append(order, "path")
	}
	var desired []registryMutation
	if p.Layout.PlatformOS == "windows" {
		desired, err = p.prepareRegistry(request.Variables, request.PathEntries, baseline)
		if err != nil {
			return nil, nil, err
		}
	} else if len(order) != 0 {
		return nil, nil, fmt.Errorf("publication Registry context changed")
	}
	final := map[string]registryMutation{}
	for _, key := range order {
		name := key
		for _, value := range old.Registry {
			if strings.EqualFold(value.Name, key) {
				name = value.Name
			}
		}
		final[key] = registryMutation{name: name, before: actual[key], after: baseline[key], store: store}
	}
	for _, mutation := range desired {
		key := strings.ToLower(mutation.name)
		if key == "path" {
			prefix := mutation.after.Value
			if mutation.before.Value != "" {
				prefix, _ = strings.CutSuffix(prefix, ";"+mutation.before.Value)
				if prefix == mutation.after.Value {
					return nil, nil, fmt.Errorf("Path baseline replacement is unsupported")
				}
			}
			before := mutation.before
			if old.Path != nil {
				before = old.Path.Before
			}
			next.Path = &ownedPublicationPath{Before: before, Kind: mutation.after.Kind, Added: strings.Split(prefix, ";")}
		} else {
			next.Registry = append(next.Registry, publicationValue{Name: mutation.name, Before: mutation.before, After: mutation.after})
		}
		if current, ok := actual[key]; ok {
			mutation.before = current
		} else {
			order = append(order, key)
		}
		mutation.store = store
		final[key] = mutation
	}
	var registry []registryMutation
	for _, key := range order {
		mutation := final[key]
		if mutation.before != mutation.after {
			registry = append(registry, mutation)
		}
	}
	body, err := json.Marshal(next)
	if err != nil || len(body) > 8<<20 || !next.bounded() {
		return nil, nil, fmt.Errorf("publication ownership exceeds data limit")
	}
	// Publish authority first so interrupted publication cannot become a baseline;
	// clear it last during retraction so interruption cannot authorize retirement.
	receipt := fileMutation{path: path, before: state, after: append(body, '\n'), mode: 0o600, retainOnConflict: true, afterRegistry: retract}
	return append([]fileMutation{receipt}, files...), registry, nil
}

// Retract removes only the references proven by the last user publication. Callers
// must hold installation and selected-root locks before retiring any payload.
// A missing, changed or superseded receipt preserves the payload by returning an error.
func (p DefaultPublisher) Retract(request PublicationRequest) (result error) {
	if p.Target != PublisherUser {
		return fmt.Errorf("GitHub publication is append-only")
	}
	unlock, err := acquirePublicationLock(p.Layout)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, unlock()) }()
	files, registry, err := p.prepareUserPublication(PublicationRequest{Owner: request.Owner, Identity: request.Identity}, true)
	if err != nil {
		return err
	}
	return p.publishMutations(files, registry)
}

func (p *Production) publicationIdentity(pkg catalog.Package, platform string, roots map[string]string) (PublicationIdentity, error) {
	identity := PublicationIdentity{Catalog: p.Catalog.Digest, Platform: platform, Version: packageVersion(pkg, platform), Roots: map[string]string{}}
	for _, unit := range packageRootUnits(pkg, platform) {
		unitPackage := pkg
		unitPackage.RootUnit = &unit
		root, err := p.Layout.packageRoot(p.Catalog, unitPackage, platform, roots)
		if err != nil {
			return identity, err
		}
		identity.Roots[unit] = root
	}
	return identity, nil
}

// Retirement can skip an unrelated publication only when its complete durable
// identity is disjoint. Missing authority requires proving no references exist.
func (p DefaultPublisher) retractRetiringInstallation(journal *packageRetirement) (result error) {
	if p.Target != PublisherUser {
		return fmt.Errorf("GitHub publication is append-only")
	}
	unlock, err := acquirePublicationLock(p.Layout)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, unlock()) }()
	owner := journal.Roots[0].Owner
	record, state, _, err := p.readPublicationOwnership(owner.Package)
	if err != nil {
		return err
	}
	roots := map[string]string{}
	for _, root := range journal.Roots {
		roots[root.Owner.Unit] = root.Path
	}
	var files []fileMutation
	var registry []registryMutation
	if state.exists {
		identity := record.Identity
		if !validManagedDigest(identity.Catalog) || identity.Platform == "" || !catalog.ValidRootVersion(identity.Version) || len(identity.Roots) == 0 {
			return fmt.Errorf("publication retirement identity is unproven")
		}
		overlap := false
		normalized := map[string]string{}
		for unit, path := range identity.Roots {
			address, err := rootAddress(path, identity.Platform)
			if err != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path || !catalog.ValidInstallUnit(unit) {
				return fmt.Errorf("invalid publication root authority")
			}
			normalized[unit] = address
			for _, retiring := range roots {
				if address == retiring {
					overlap = true
				}
			}
		}
		if overlap {
			if identity.Platform != owner.Platform || identity.Version != owner.Version || !reflect.DeepEqual(normalized, roots) {
				return fmt.Errorf("publication retirement identity conflicts with installation")
			}
			// A cleared receipt is the durable result of an earlier successful retract.
			if len(record.Profiles) != 0 || len(record.Registry) != 0 || record.Path != nil {
				files, registry, err = p.prepareUserPublication(PublicationRequest{Owner: owner.Package, Identity: identity}, true)
				if err != nil {
					return err
				}
			}
		}
	}
	// Validate the post-retraction references, including unowned baselines and
	// preexisting Path entries, before committing any mutation.
	mentions := func(value string) bool {
		if p.Layout.PlatformOS == "windows" {
			value = windowsPathKey(value)
		}
		for _, root := range roots {
			if p.Layout.PlatformOS == "windows" {
				root = windowsPathKey(root)
			}
			for remaining := value; ; {
				index := strings.Index(remaining, root)
				if index < 0 {
					break
				}
				remaining = remaining[index+len(root):]
				if remaining == "" || strings.ContainsRune("/\\\"' \t\r\n;:)]}", rune(remaining[0])) {
					return true
				}
			}
		}
		return false
	}
	for _, profile := range p.Layout.Profiles {
		current, err := readBoundedFileState(profile.Path, 8<<20)
		if err != nil {
			return err
		}
		data := current.data
		for _, file := range files {
			if file.path == profile.Path {
				data = file.after
			}
		}
		_, stop, err := profileBlock(data, owner.Package)
		if err != nil {
			return err
		}
		if mentions(string(data)) || !state.exists && stop != 0 {
			return fmt.Errorf("unproven publication reference in %s", profile.Path)
		}
	}
	if p.Layout.PlatformOS == "windows" {
		names := []string{"Path"}
		for name := range environmentVariableNames {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			current, err := p.registryStore().Get(name)
			if err != nil {
				return err
			}
			for _, mutation := range registry {
				if strings.EqualFold(mutation.name, name) {
					current = mutation.after
				}
			}
			if current.Exists && mentions(current.Value) {
				return fmt.Errorf("unproven publication Registry reference: %s", name)
			}
		}
	}
	if len(files) == 0 && len(registry) == 0 {
		return nil
	}
	return p.publishMutations(files, registry)
}
