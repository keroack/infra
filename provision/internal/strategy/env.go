package strategy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/keroack/infra/provision/internal/win32"
)

type Hook struct {
	POSIX      string
	Bash       string
	Zsh        string
	PowerShell string
}

func (h Hook) For(shell ShellKind) string {
	switch shell {
	case ShellBash:
		if h.Bash != "" {
			return h.Bash
		}
		return h.POSIX
	case ShellZsh:
		if h.Zsh != "" {
			return h.Zsh
		}
		return h.POSIX
	case ShellPowerShell:
		return h.PowerShell
	case ShellPOSIX:
		return h.POSIX
	default:
		panic(fmt.Sprintf("unknown shell %q", shell))
	}
}

type PublicationRequest struct {
	Owner       string
	Identity    PublicationIdentity
	Variables   [][2]string
	PathEntries []string
	Hook        Hook
}

func (r PublicationRequest) hasEnvironment() bool {
	return len(r.Variables) > 0 || len(r.PathEntries) > 0 || r.Hook != (Hook{})
}

type userEnvironment interface {
	Get(name string) (win32.EnvironmentValue, error)
	Restore(name string, value win32.EnvironmentValue) error
}

type nativeUserEnvironment struct{}

func (nativeUserEnvironment) Get(name string) (win32.EnvironmentValue, error) {
	return win32.GetUserEnvironment(name)
}

func (nativeUserEnvironment) Restore(name string, value win32.EnvironmentValue) error {
	return win32.RestoreUserEnvironment(name, value)
}

type DefaultPublisher struct {
	Layout           Layout
	Target           PublisherTarget
	runnerFiles      *runnerCommandFiles
	setRunnerPhase   func(string) error
	writeRunnerFile  func(*os.File, string) (int, error)
	userEnvironment  userEnvironment
	beforeCommit     func(kind, target string, index int) error
	afterFileReplace func(path string) error
	beforeMutations  func([]fileMutation, []registryMutation) error
	afterMutations   func() (bool, error)
}

func (p DefaultPublisher) Publish(request PublicationRequest) error {
	unlock, err := acquirePublicationLock(p.Layout)
	if err != nil {
		return err
	}
	publicationErr := p.publishLocked(request, nil)
	unlockErr := unlock()
	if publicationErr != nil {
		return errors.Join(publicationErr, unlockErr)
	}
	return unlockErr
}

func (p DefaultPublisher) publishLocked(request PublicationRequest, additionalFiles []fileMutation) error {
	files, registry, err := p.prepareReversiblePublication(request)
	if err != nil {
		return err
	}
	if p.runnerFiles != nil {
		records, err := renderActionsRecords(request)
		if err != nil {
			return err
		}
		if records != (actionsRecords{}) {
			p.afterMutations = func() (bool, error) {
				return p.runnerFiles.append(records, p.setRunnerPhase, p.writeRunnerFile)
			}
		}
	}
	return p.publishMutations(append(files, additionalFiles...), registry)
}

func (p DefaultPublisher) prepareReversiblePublication(request PublicationRequest) ([]fileMutation, []registryMutation, error) {
	switch p.Target {
	case PublisherGitHub:
		files, err := p.prepareActionsFiles(request)
		return files, nil, err
	case PublisherRunnerFiles:
		if p.runnerFiles == nil {
			return nil, nil, fmt.Errorf("runner command files are not open")
		}
	case PublisherUser:
		if request.hasEnvironment() {
			return p.prepareUserPublication(request, false)
		}
	}
	return nil, nil, nil
}

func (p DefaultPublisher) publishMutations(files []fileMutation, registry []registryMutation) (result error) {
	if p.beforeMutations != nil {
		if err := p.beforeMutations(files, registry); err != nil {
			return err
		}
	}
	directories, err := createParentDirectories(files)
	if err != nil {
		return err
	}
	rollbackDirectories := func() []error {
		var rollbackErrors []error
		for index := len(directories) - 1; index >= 0; index-- {
			if err := directories[index].remove(); err != nil {
				rollbackErrors = append(rollbackErrors, err)
			}
		}
		return rollbackErrors
	}
	discardStages := func() error {
		var failures []error
		for index := range files {
			failures = append(failures, files[index].discardStage())
		}
		return errors.Join(failures...)
	}
	defer func() { result = errors.Join(result, discardStages()) }()
	for index := range files {
		if err := files[index].stage(); err != nil {
			err = errors.Join(err, discardStages())
			return errors.Join(append([]error{err}, rollbackDirectories()...)...)
		}
	}

	type appliedMutation struct {
		rollback         func() error
		retainOnConflict bool
	}
	var applied []appliedMutation
	rollback := func(cause error) error {
		var rollbackErrors []error
		for index := len(applied) - 1; index >= 0; index-- {
			if applied[index].retainOnConflict && len(rollbackErrors) != 0 {
				continue
			}
			if err := applied[index].rollback(); err != nil {
				rollbackErrors = append(rollbackErrors, err)
			}
		}
		rollbackErrors = append(rollbackErrors, discardStages())
		rollbackErrors = append(rollbackErrors, rollbackDirectories()...)
		return errors.Join(append([]error{cause}, rollbackErrors...)...)
	}
	commitIndex := 0
	commitFile := func(mutation *fileMutation) error {
		if p.beforeCommit != nil {
			if err := p.beforeCommit("file", mutation.path, commitIndex); err != nil {
				return err
			}
		}
		commitIndex++
		err := mutation.commit()
		if mutation.committed {
			applied = append(applied, appliedMutation{rollback: mutation.rollback, retainOnConflict: mutation.retainOnConflict})
		}
		return err
	}
	for index := range files {
		if !files[index].afterRegistry {
			if err := commitFile(&files[index]); err != nil {
				return rollback(err)
			}
		}
	}
	for index := range registry {
		mutation := &registry[index]
		if p.beforeCommit != nil {
			if err := p.beforeCommit("registry", mutation.name, commitIndex); err != nil {
				return rollback(err)
			}
		}
		commitIndex++
		if err := mutation.commit(); err != nil {
			return rollback(err)
		}
		applied = append(applied, appliedMutation{rollback: mutation.rollback})
	}
	for index := range files {
		if files[index].afterRegistry {
			if err := commitFile(&files[index]); err != nil {
				return rollback(err)
			}
		}
	}
	if p.afterMutations != nil {
		keep, err := p.afterMutations()
		if err != nil && !keep {
			return rollback(err)
		}
		return err
	}
	return nil
}

func (p DefaultPublisher) prepareActionsFiles(request PublicationRequest) ([]fileMutation, error) {
	envFile := os.Getenv("GITHUB_ENV")
	pathFile := os.Getenv("GITHUB_PATH")
	if envFile == "" || pathFile == "" {
		return nil, fmt.Errorf("GitHub Actions event files are unset")
	}
	records, err := renderActionsRecords(request)
	if err != nil {
		return nil, err
	}
	return prepareAppends([][2]string{{envFile, records[0]}, {pathFile, records[1]}})
}

func renderActionsRecords(request PublicationRequest) (actionsRecords, error) {
	var envLines strings.Builder
	for _, pair := range request.Variables {
		if strings.ContainsAny(pair[0], "=\x00\r\n") || pair[0] == "" || strings.ContainsAny(pair[1], "\x00\r\n") {
			return actionsRecords{}, fmt.Errorf("invalid GITHUB_ENV record")
		}
		envLines.WriteString(pair[0] + "=" + pair[1] + "\n")
	}
	var pathLines strings.Builder
	for _, entry := range request.PathEntries {
		if strings.ContainsAny(entry, "\x00\r\n") || entry == "" {
			return actionsRecords{}, fmt.Errorf("invalid GITHUB_PATH record")
		}
		pathLines.WriteString(entry + "\n")
	}
	return actionsRecords{envLines.String(), pathLines.String()}, nil
}

func prepareAppends(entries [][2]string) ([]fileMutation, error) {
	seen := map[string]struct{}{}
	var mutations []fileMutation
	for _, entry := range entries {
		if entry[1] == "" {
			continue
		}
		path := filepath.Clean(entry[0])
		if _, ok := seen[path]; ok {
			return nil, fmt.Errorf("duplicate publication path: %s", entry[0])
		}
		seen[path] = struct{}{}
		before, err := readFileState(entry[0])
		if err != nil {
			return nil, err
		}
		mode := os.FileMode(0o644)
		if before.exists {
			mode = before.mode
		}
		after := append(append([]byte{}, before.data...), entry[1]...)
		mutations = append(mutations, fileMutation{path: entry[0], before: before, after: after, mode: mode})
	}
	return mutations, nil
}

type fileState struct {
	exists bool
	data   []byte
	mode   os.FileMode
	info   os.FileInfo
}

type fileMutation struct {
	afterRegistry    bool
	retainOnConflict bool
	path             string
	before           fileState
	after            []byte
	mode             os.FileMode
	stagePath        string
	afterState       fileState
	committed        bool
	afterReplace     func(path string) error
}

func (p DefaultPublisher) prepareFiles(request PublicationRequest) ([]fileMutation, error) {
	var mutations []fileMutation
	seen := map[string]struct{}{}
	for _, profile := range p.Layout.Profiles {
		hook := request.Hook.For(profile.Shell)
		if len(request.Variables) == 0 && len(request.PathEntries) == 0 && hook == "" {
			continue
		}
		state, err := readFileState(profile.Path)
		if err != nil {
			return nil, err
		}
		gitBash := p.Layout.PlatformOS == "windows" && profile.Shell == ShellBash
		block := renderProfileBlock(request.Owner, request.Variables, request.PathEntries, hook, gitBash)
		if profile.Shell == ShellPowerShell {
			block = renderPowerShellBlock(request.Owner, request.Variables, request.PathEntries, hook)
		}
		content, err := replaceBlock(state.data, request.Owner, block)
		if err != nil {
			return nil, fmt.Errorf("profile %s: %w", profile.Path, err)
		}
		mode := os.FileMode(0o644)
		if state.exists {
			mode = state.mode
		}
		key := filepath.Clean(profile.Path)
		if _, ok := seen[key]; ok {
			return nil, fmt.Errorf("duplicate publication path: %s", profile.Path)
		}
		seen[key] = struct{}{}
		mutations = append(mutations, fileMutation{path: profile.Path, before: state, after: content, mode: mode, afterReplace: p.afterFileReplace})
	}
	return mutations, nil
}

func readFileState(path string) (fileState, error) {
	return readBoundedFileState(path, 8<<20)
}

func readBoundedFileState(path string, limit int64) (fileState, error) {
	if !filepath.IsAbs(path) {
		return fileState{}, fmt.Errorf("publication path must be absolute: %s", path)
	}
	if err := validatePhysicalAncestors(path); err != nil {
		return fileState{}, err
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return fileState{}, nil
	}
	if err != nil {
		return fileState{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fileState{}, fmt.Errorf("publication target is not a physical file: %s", path)
	}
	root, err := physicalDirectory(filepath.Dir(path), false)
	if err != nil {
		return fileState{}, err
	}
	defer root.Close()
	file, err := directFile(root, filepath.Base(path))
	if err != nil {
		return fileState{}, err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return fileState{}, fmt.Errorf("publication target changed while opening: %s", path)
	}
	if actual.Size() > limit {
		return fileState{}, fmt.Errorf("publication target exceeds size limit: %s", path)
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return fileState{}, err
	}
	if int64(len(data)) > limit {
		return fileState{}, fmt.Errorf("publication target exceeds size limit: %s", path)
	}
	current, err := root.Lstat(filepath.Base(path))
	if err != nil || !os.SameFile(info, current) {
		return fileState{}, fmt.Errorf("publication target changed while reading: %s", path)
	}
	return fileState{exists: true, data: data, mode: info.Mode().Perm(), info: info}, nil
}

func validatePhysicalAncestors(path string) error {
	for current := filepath.Dir(filepath.Clean(path)); ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return fmt.Errorf("publication ancestor is not a physical directory: %s", current)
			}
			return nil
		}
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
	}
}

type createdDirectory struct {
	path string
	info os.FileInfo
}

func (d createdDirectory) remove() error {
	current, err := os.Lstat(d.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(current, d.info) {
		return fmt.Errorf("publication rollback preserved a concurrently replaced directory: %s", d.path)
	}
	if err := os.Remove(d.path); err != nil {
		return fmt.Errorf("remove created publication directory %s: %w", d.path, err)
	}
	return nil
}

func createParentDirectories(files []fileMutation) ([]createdDirectory, error) {
	missing := map[string]struct{}{}
	for _, file := range files {
		for current := filepath.Dir(file.path); ; current = filepath.Dir(current) {
			if info, err := os.Lstat(current); err == nil {
				if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
					return nil, fmt.Errorf("publication ancestor is not a physical directory: %s", current)
				}
				break
			} else if !os.IsNotExist(err) {
				return nil, err
			}
			missing[current] = struct{}{}
			parent := filepath.Dir(current)
			if parent == current {
				return nil, fmt.Errorf("no physical ancestor for publication path: %s", file.path)
			}
		}
	}
	var ordered []string
	for directory := range missing {
		ordered = append(ordered, directory)
	}
	sort.Slice(ordered, func(i, j int) bool { return len(ordered[i]) < len(ordered[j]) })
	var created []createdDirectory
	rollback := func(cause error) ([]createdDirectory, error) {
		errorsFound := []error{cause}
		for index := len(created) - 1; index >= 0; index-- {
			if err := created[index].remove(); err != nil {
				errorsFound = append(errorsFound, err)
			}
		}
		return nil, errors.Join(errorsFound...)
	}
	for _, directory := range ordered {
		if err := validatePhysicalAncestors(directory); err != nil {
			return rollback(err)
		}
		if err := os.Mkdir(directory, 0o755); err != nil {
			return rollback(err)
		}
		root, err := physicalDirectory(directory, false)
		if err != nil {
			return rollback(err)
		}
		info, err := root.Stat(".")
		if closeErr := root.Close(); err != nil || closeErr != nil {
			return rollback(errors.Join(err, closeErr))
		}
		created = append(created, createdDirectory{path: directory, info: info})
	}
	return created, nil
}

func (m *fileMutation) stage() (result error) {
	if err := validatePhysicalAncestors(m.path); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(m.path), ".keroack-publication-*")
	if err != nil {
		return err
	}
	m.stagePath = file.Name()
	defer func() { result = errors.Join(result, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	m.afterState = fileState{exists: true, info: info, mode: info.Mode().Perm()}
	if err := file.Chmod(m.mode); err != nil {
		return err
	}
	info, err = file.Stat()
	if err != nil {
		return err
	}
	m.afterState.mode = info.Mode().Perm()
	n, err := file.Write(m.after)
	m.afterState.data = append([]byte{}, m.after[:n]...)
	if err != nil {
		return err
	}
	return file.Sync()
}

func (m *fileMutation) discardStage() error {
	if m.stagePath == "" {
		return nil
	}
	current, err := readFileState(m.stagePath)
	if err != nil {
		return err
	}
	if !current.exists {
		m.stagePath = ""
		return nil
	}
	if !sameFileState(current, m.afterState) {
		return fmt.Errorf("publication cleanup preserved a concurrent stage edit: %s", m.stagePath)
	}
	if err := os.Remove(m.stagePath); err != nil {
		return err
	}
	m.stagePath = ""
	return nil
}

func (m *fileMutation) commit() error {
	current, err := readFileState(m.path)
	if err != nil {
		return err
	}
	if !sameFileState(current, m.before) {
		return fmt.Errorf("publication target changed before commit: %s", m.path)
	}
	staged, err := readFileState(m.stagePath)
	if err != nil {
		return err
	}
	if !sameFileState(staged, m.afterState) {
		return fmt.Errorf("publication stage changed before commit: %s", m.stagePath)
	}
	if err := replaceFile(m.stagePath, m.path); err != nil {
		return err
	}
	m.stagePath = ""
	m.committed = true
	if m.afterReplace != nil {
		if err := m.afterReplace(m.path); err != nil {
			return err
		}
	}
	current, err = readFileState(m.path)
	if err != nil {
		return err
	}
	if !sameFileState(current, m.afterState) {
		return fmt.Errorf("publication target changed during commit: %s", m.path)
	}
	return nil
}

func (m *fileMutation) rollback() (result error) {
	current, err := readFileState(m.path)
	if err != nil {
		return err
	}
	if !sameFileState(current, m.afterState) {
		return fmt.Errorf("publication rollback preserved a concurrent edit: %s", m.path)
	}
	if !m.before.exists {
		return os.Remove(m.path)
	}
	restore := fileMutation{path: m.path, before: current, after: m.before.data, mode: m.before.mode}
	defer func() { result = errors.Join(result, restore.discardStage()) }()
	if err := restore.stage(); err != nil {
		return err
	}
	return restore.commit()
}

func sameFileState(left, right fileState) bool {
	if left.exists != right.exists {
		return false
	}
	if !left.exists {
		return true
	}
	return os.SameFile(left.info, right.info) && left.mode == right.mode && bytes.Equal(left.data, right.data)
}

type registryMutation struct {
	name   string
	before win32.EnvironmentValue
	after  win32.EnvironmentValue
	store  userEnvironment
}

func (p DefaultPublisher) prepareRegistry(variables [][2]string, pathEntries []string, baseline map[string]win32.EnvironmentValue) ([]registryMutation, error) {
	store := p.registryStore()
	type desiredValue struct {
		name  string
		value string
	}
	desired := map[string]desiredValue{}
	var order []string
	for _, pair := range variables {
		key := strings.ToLower(pair[0])
		if _, ok := desired[key]; !ok {
			order = append(order, key)
		}
		desired[key] = desiredValue{name: pair[0], value: pair[1]}
	}
	if len(pathEntries) > 0 {
		key := "path"
		entry, ok := desired[key]
		if !ok {
			entry = desiredValue{name: "Path"}
			order = append(order, key)
		}
		desired[key] = entry
	}
	var mutations []registryMutation
	for _, key := range order {
		entry := desired[key]
		before, err := store.Get(entry.name)
		if err != nil {
			return nil, err
		}
		if original, ok := baseline[key]; ok {
			before = original
		}
		if key == "path" && len(pathEntries) > 0 {
			if entry.value == "" {
				entry.value = before.Value
			}
			entry.value = prependWindowsPath(entry.value, pathEntries)
		}
		kind := before.Kind
		if !before.Exists {
			kind = win32.RegistryString
		}
		after := win32.EnvironmentValue{Value: entry.value, Kind: kind, Exists: true}
		if before == after {
			continue
		}
		mutations = append(mutations, registryMutation{name: entry.name, before: before, after: after, store: store})
	}
	return mutations, nil
}

func prependWindowsPath(current string, entries []string) string {
	seen := map[string]struct{}{}
	for _, entry := range strings.Split(current, ";") {
		if entry == "" {
			continue
		}
		seen[windowsPathKey(entry)] = struct{}{}
	}
	var prefix []string
	for _, entry := range entries {
		if entry == "" {
			continue
		}
		folded := windowsPathKey(entry)
		if _, ok := seen[folded]; ok {
			continue
		}
		seen[folded] = struct{}{}
		prefix = append(prefix, entry)
	}
	if len(prefix) == 0 {
		return current
	}
	if current == "" {
		return strings.Join(prefix, ";")
	}
	return strings.Join(prefix, ";") + ";" + current
}

func windowsPathKey(value string) string {
	return strings.ToLower(strings.TrimRight(value, `\/`))
}

func (m *registryMutation) commit() error {
	current, err := m.store.Get(m.name)
	if err != nil {
		return err
	}
	if current != m.before {
		return fmt.Errorf("user environment changed before commit: %s", m.name)
	}
	return m.store.Restore(m.name, m.after)
}

func (m *registryMutation) rollback() error {
	current, err := m.store.Get(m.name)
	if err != nil {
		return err
	}
	if current != m.after {
		return fmt.Errorf("publication rollback preserved a concurrent user-environment edit: %s", m.name)
	}
	return m.store.Restore(m.name, m.before)
}

func renderProfileBlock(owner string, variables [][2]string, pathEntries []string, hook string, gitBash bool) []byte {
	var lines []string
	lines = append(lines, "# >>> keroack "+owner+" >>>")
	for _, pair := range variables {
		lines = append(lines, "export "+pair[0]+"="+shellQuote(pair[1]))
	}
	if len(pathEntries) > 0 {
		if gitBash {
			lines = append(lines,
				`if _keroack_profile_path="$(/usr/bin/cygpath -u -p -- `+shellQuote(strings.Join(pathEntries, ";"))+`)"; then`,
				`  export PATH="$_keroack_profile_path:$PATH"`,
				`fi`,
				`unset _keroack_profile_path`,
			)
		} else {
			quoted := make([]string, 0, len(pathEntries))
			for _, entry := range pathEntries {
				quoted = append(quoted, shellQuote(entry))
			}
			lines = append(lines, `export PATH=`+strings.Join(quoted, ":")+`:"$PATH"`)
		}
	}
	if hook != "" {
		lines = append(lines, hook)
	}
	lines = append(lines, "# <<< keroack "+owner+" <<<")
	return []byte(strings.Join(lines, "\n") + "\n")
}

func replaceBlock(content []byte, owner string, replacement []byte) ([]byte, error) {
	begin := "# >>> keroack " + owner + " >>>"
	end := "# <<< keroack " + owner + " <<<"
	text := string(content)
	beginCount := strings.Count(text, begin)
	endCount := strings.Count(text, end)
	if beginCount == 0 && endCount == 0 {
		if len(content) > 0 && !strings.HasSuffix(text, "\n") {
			return append(append(content, '\n'), replacement...), nil
		}
		return append(append([]byte{}, content...), replacement...), nil
	}
	if beginCount != 1 || endCount != 1 {
		return nil, fmt.Errorf("owner block is malformed or duplicated")
	}
	start := strings.Index(text, begin)
	stop := strings.Index(text, end)
	if stop < start {
		return nil, fmt.Errorf("owner block end precedes its beginning")
	}
	stop += len(end)
	if stop < len(text) && text[stop] == '\n' {
		stop++
	}
	out := append([]byte{}, content[:start]...)
	out = append(out, replacement...)
	out = append(out, content[stop:]...)
	return out, nil
}

func renderPowerShellBlock(owner string, variables [][2]string, pathEntries []string, hook string) []byte {
	var lines []string
	lines = append(lines, "# >>> keroack "+owner+" >>>")
	for _, pair := range variables {
		lines = append(lines, "${env:"+pair[0]+"} = "+powerShellQuote(pair[1]))
	}
	if len(pathEntries) > 0 {
		quoted := make([]string, 0, len(pathEntries))
		for _, entry := range pathEntries {
			quoted = append(quoted, powerShellQuote(entry))
		}
		lines = append(lines, "${env:PATH} = @("+strings.Join(quoted, ", ")+", ${env:PATH}) -join ';'")
	}
	if hook != "" {
		lines = append(lines, hook)
	}
	lines = append(lines, "# <<< keroack "+owner+" <<<")
	return []byte(strings.Join(lines, "\n") + "\n")
}

func powerShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}
