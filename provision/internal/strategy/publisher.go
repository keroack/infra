package strategy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type PublisherTarget uint8

const (
	PublisherUser PublisherTarget = iota
	PublisherGitHub
	PublisherRunnerFiles
)

var actionsChannels = [...]string{"GITHUB_ENV", "GITHUB_PATH"}

type actionsPaths [len(actionsChannels)]string

func ResolvePublisher(environ map[string]string, runnerFiles bool) (PublisherTarget, error) {
	if environ == nil {
		environ = make(map[string]string)
		for _, name := range []string{"GITHUB_ACTIONS", "GITHUB_ENV", "GITHUB_PATH"} {
			if value, ok := os.LookupEnv(name); ok {
				environ[name] = value
			}
		}
	}
	marker, declared := environ["GITHUB_ACTIONS"]
	if !declared && !runnerFiles {
		return PublisherUser, nil
	}
	if marker != "true" {
		return PublisherUser, fmt.Errorf("GITHUB_ACTIONS must be exactly true")
	}
	paths, err := resolveActionsPaths(func(name string) string { return environ[name] })
	if err != nil {
		return PublisherUser, err
	}
	if runnerFiles {
		return PublisherRunnerFiles, nil
	}
	for i, path := range paths {
		if _, err := readFileState(path); err != nil {
			return PublisherUser, fmt.Errorf("%s: %w", actionsChannels[i], err)
		}
	}
	return PublisherGitHub, nil
}

func resolveActionsPaths(get func(string) string) (actionsPaths, error) {
	var paths actionsPaths
	for i, name := range actionsChannels {
		path := get(name)
		if !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\r\n") {
			return actionsPaths{}, fmt.Errorf("%s must name an absolute environment file", name)
		}
		paths[i] = filepath.Clean(path)
	}
	if paths[0] == paths[1] {
		return actionsPaths{}, fmt.Errorf("GitHub environment files must be distinct")
	}
	return paths, nil
}
