package strategy

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type actionsRecords [len(actionsChannels)]string

type runnerCommandFiles struct {
	paths actionsPaths
	files [len(actionsChannels)]*os.File
	info  [len(actionsChannels)]os.FileInfo
}

func openRunnerCommandFiles() (*runnerCommandFiles, error) {
	paths, err := resolveActionsPaths(os.Getenv)
	if err != nil {
		return nil, err
	}
	step := &runnerCommandFiles{paths: paths}
	for i, path := range paths {
		file, info, err := openRunnerCommandFile(path)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("open %s (runner command files untouched): %w", actionsChannels[i], err), step.close())
		}
		step.files[i], step.info[i] = file, info
	}
	if os.SameFile(step.info[0], step.info[1]) {
		return nil, errors.Join(fmt.Errorf("GITHUB_ENV and GITHUB_PATH must identify distinct runner files"), step.close())
	}
	return step, nil
}

func openRunnerCommandFile(path string) (*os.File, os.FileInfo, error) {
	if err := validatePhysicalAncestors(path); err != nil {
		return nil, nil, err
	}
	root, err := physicalDirectory(filepath.Dir(path), false)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	name := filepath.Base(path)
	before, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("runner command file must be a physical regular file: %s", path)
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return nil, nil, err
	}
	opened, err := file.Stat()
	if err == nil && os.SameFile(before, opened) {
		err = checkRunnerCommandFile(path, opened)
	} else if err == nil {
		err = fmt.Errorf("runner command file changed while opening: %s", path)
	}
	if err != nil {
		return nil, nil, errors.Join(err, file.Close())
	}
	return file, opened, nil
}

func checkRunnerCommandFile(path string, opened os.FileInfo) error {
	if err := validatePhysicalAncestors(path); err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !current.Mode().IsRegular() || !os.SameFile(opened, current) {
		return fmt.Errorf("runner command file changed: %s", path)
	}
	return nil
}

func (s *runnerCommandFiles) close() error {
	var result error
	for i, file := range s.files {
		if file != nil {
			if err := file.Close(); err != nil {
				result = errors.Join(result, fmt.Errorf("close runner command file %s: %w", actionsChannels[i], err))
			}
		}
	}
	return result
}

func (s *runnerCommandFiles) check() error {
	for i, path := range s.paths {
		if err := checkRunnerCommandFile(path, s.info[i]); err != nil {
			return fmt.Errorf("%s: %w", actionsChannels[i], err)
		}
	}
	return nil
}

// Once an append can be visible, private state must remain available for recovery.
func (s *runnerCommandFiles) append(records actionsRecords, setPhase func(string) error, write func(*os.File, string) (int, error)) (keepPrivate bool, result error) {
	if err := s.check(); err != nil {
		return false, fmt.Errorf("runner command files untouched during pre-append check: %w", err)
	}
	if setPhase != nil {
		if err := setPhase(appendingRunnerFiles); err != nil {
			return false, fmt.Errorf("record runner append intent (runner command files untouched): %w", err)
		}
	}
	if write == nil {
		write = (*os.File).WriteString
	}
	var completed []string
	for i, record := range records {
		if record == "" {
			continue
		}
		var n int
		err := checkRunnerCommandFile(s.paths[i], s.info[i])
		if err == nil {
			n, err = write(s.files[i], record)
			if err == nil && n != len(record) {
				err = io.ErrShortWrite
			}
		}
		if err != nil {
			if len(completed) == 0 && n == 0 {
				if setPhase != nil {
					if resetErr := setPhase("publishing"); resetErr != nil {
						return true, errors.Join(err, fmt.Errorf("append %s wrote no bytes; could not clear pending runner append intent: %w", actionsChannels[i], resetErr))
					}
				}
				return false, fmt.Errorf("append %s (runner command files untouched): %w", actionsChannels[i], err)
			}
			delivered := strings.Join(completed, ", ")
			if delivered == "" {
				delivered = "none"
			}
			return true, fmt.Errorf("append %s failed after writing %d of %d bytes (completed channels: %s); preserving runner command files: %w", actionsChannels[i], n, len(record), delivered, err)
		}
		completed = append(completed, actionsChannels[i])
	}
	if err := s.check(); err != nil {
		return true, fmt.Errorf("runner command file identity check after appending %s: %w", strings.Join(completed, ", "), err)
	}
	return false, nil
}
