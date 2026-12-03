package project

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// Create prepares a new project's marker, or keeps the one a destination holds beside its
// registration and pin alone, and an unborn Git identity, then renders the starter through
// refresh's resolver and publication path. It never invokes an application initializer.
func Create(root, infra, starter, name, platforms string) ([]string, error) {
	if root == "" || starter == "" {
		return nil, fmt.Errorf("create requires --root DIR and --starter STARTER")
	}
	absolute, _, err := creationDestination(root)
	if err != nil {
		return nil, err
	}
	selected, err := captureSource(infra, "HEAD")
	if err != nil {
		return nil, err
	}
	registry, err := renderingRegistry(selected)
	if err != nil {
		return nil, err
	}
	description, err := registry.Describe(starter, platforms)
	if err != nil {
		return nil, err
	}
	if len(description.Platforms) == 0 && platforms != "" {
		return nil, fmt.Errorf("--platforms is only valid for a starter with platforms")
	}
	if len(description.Platforms) > 0 && platforms == "" {
		return nil, fmt.Errorf("fresh %s projects require --platforms CSV|all", starter)
	}
	if name == "" {
		name = strings.Trim(normalizeName.ReplaceAllString(strings.ToLower(filepath.Base(absolute)), "-"), "-")
	}
	if !validProjectName(name) {
		return nil, fmt.Errorf("destination name must normalize to at most 63 lowercase characters")
	}
	marker := []byte(fmt.Sprintf("[project]\nschema = 1\nid = %q\nname = %q\n", name, name))
	if declared := registry.Starters[starter].Modes; len(declared) > 0 {
		var modes bytes.Buffer
		_ = toml.NewEncoder(&modes).Encode(map[string][]string{"modes": declared})
		marker = append(marker, modes.Bytes()...)
	}
	if initializationState(absolute) {
		marker = nil
	}
	return initializeProject(absolute, infra, marker, selected, starter, description.Selected)
}
