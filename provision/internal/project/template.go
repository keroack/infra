package project

import (
	"bytes"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

var platformMarker = regexp.MustCompile(`^[\t ]*(# |<!-- )?__(IF_PLATFORM_([A-Z]+)|END_PLATFORM)__( -->)?[\r]?$`)
var removedPlatformBlank = regexp.MustCompile(`\n\n(?:__PLATFORM_CONTENT_REMOVED__\n)+\n`)

func renderTemplate(data []byte, tokens *strings.Replacer, toolchain *Toolchain, selected []string, editable bool) ([]byte, error) {
	if !templateToken.Match(data) {
		return data, nil
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, fmt.Errorf("contains tokens in a non-text file")
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("with tokens must be valid UTF-8 text")
	}
	for _, token := range templateToken.FindAllString(string(data), -1) {
		if tokens.Replace(token) == token && token != "__END_PLATFORM__" && !strings.HasPrefix(token, "__IF_PLATFORM_") {
			return nil, fmt.Errorf("contains unresolved token '%s'", token)
		}
	}
	var out strings.Builder
	active, include := false, true
	for _, line := range strings.SplitAfter(string(data), "\n") {
		text := strings.TrimSuffix(line, "\n")
		if strings.Contains(text, "__IF_PLATFORM_") || strings.Contains(text, "__END_PLATFORM__") {
			match := platformMarker.FindStringSubmatch(text)
			if match == nil {
				return nil, fmt.Errorf("contains invalid platform blocks")
			}
			if match[2] == "END_PLATFORM" {
				if !active {
					return nil, fmt.Errorf("contains invalid platform blocks")
				}
				active = false
			} else {
				platform := strings.ToLower(match[3])
				if active || !slices.Contains(toolchain.targets(), platform) {
					return nil, fmt.Errorf("contains invalid platform blocks")
				}
				active, include = true, slices.Contains(selected, platform)
			}
			out.WriteString("__PLATFORM_CONTENT_REMOVED__\n")
		} else if !active || include {
			if editable && strings.TrimSuffix(text, "\r") == `version = "__PYTHON_LOCK_VERSION__"` {
				continue
			}
			out.WriteString(tokens.Replace(line))
		}
	}
	if active {
		return nil, fmt.Errorf("contains invalid platform blocks")
	}
	text := out.String()
	for {
		next := removedPlatformBlank.ReplaceAllString(text, "\n\n")
		if next == text {
			break
		}
		text = next
	}
	text = strings.ReplaceAll(text, "__PLATFORM_CONTENT_REMOVED__\n", "")
	if templateToken.MatchString(text) {
		return nil, fmt.Errorf("contains an unresolved token")
	}
	return []byte(text), nil
}

// readTemplate reads a template with its infraCommitToken resolved.
func readTemplate(selected source, name string) (sourceFile, error) {
	file, err := selected.read(name)
	if err != nil || !bytes.Contains(file.data, []byte(infraCommitToken)) {
		return file, err
	}
	if selected.revision() == "" {
		return sourceFile{}, fmt.Errorf("template source %s names %s, which only a consumer's recorded Infra gitlink resolves", name, infraCommitToken)
	}
	file.data = bytes.ReplaceAll(file.data, []byte(infraCommitToken), []byte(selected.revision()))
	return file, nil
}

// Every committed entry is validated before selection or overlay can hide it. A marker renders
// each template for a new project, whose package takes none of the reserved names, building for
// the platforms of toolchain's targets it selects.
func layerTemplates(selected source, layers []string, marker *Marker, reserved []string, toolchain *Toolchain, platforms, exclude []string) (map[string]sourceFile, error) {
	type template struct {
		name, target string
		file         sourceFile
		layer        int
	}
	var all []template
	effectivePyproject := []byte(nil)
	for i, layer := range layers {
		if err := renderingPath(layer); err != nil {
			return nil, err
		}
		directory := "scaffold/templates/" + layer
		names, err := selected.files(directory)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			target := strings.TrimPrefix(name, directory+"/")
			if err := templatePath(target, marker != nil); err != nil {
				return nil, err
			}
			var file sourceFile
			var err error
			if slices.Contains(exclude, target) {
				file, err = selected.read(name)
			} else {
				file, err = readTemplate(selected, name)
			}
			if err != nil {
				return nil, err
			}
			if target == "pyproject.toml" {
				effectivePyproject = file.data
			}
			all = append(all, template{name, target, file, i})
		}
	}
	editable, err := editableLockIdentity(effectivePyproject)
	if err != nil {
		return nil, err
	}
	var tokens *strings.Replacer
	if marker != nil {
		tokens = identityTokens(marker, reserved, editable, platforms)
	}
	out := map[string]sourceFile{}
	owners := map[string]int{}
	folded := map[string]string{}
	for _, item := range all {
		target, file := item.target, item.file
		if tokens != nil {
			for _, token := range templateToken.FindAllString(target, -1) {
				if token == "__PROJECT_PLATFORMS__" || token == "__PYTHON_LOCK_VERSION__" {
					return nil, fmt.Errorf("template path %s contains an unresolved token", target)
				}
			}
			target = tokens.Replace(target)
			if templateToken.MatchString(target) {
				return nil, fmt.Errorf("template path %s contains an unresolved token", item.target)
			}
			var err error
			if _, isWorkflow := workflowRunnerDescriptors[target]; isWorkflow {
				file.data, err = renderARCRunner(file.data, defaultARCRunner)
				if err != nil {
					return nil, fmt.Errorf("template source %s %w", item.name, err)
				}
			}
			file.data, err = renderTemplate(file.data, tokens, toolchain, platforms, editable)
			if err != nil {
				return nil, fmt.Errorf("template source %s %w", item.name, err)
			}
		}
		if err := templatePath(target, marker != nil); err != nil {
			return nil, err
		}
		lower := strings.ToLower(target)
		if previous, exists := folded[lower]; exists {
			if previous != target {
				return nil, fmt.Errorf("case-folded template collision: %s and %s", previous, target)
			}
			if owners[target] == item.layer {
				return nil, fmt.Errorf("template layer '%s' renders duplicate target '%s'", layers[item.layer], target)
			}
		}
		folded[lower], owners[target] = target, item.layer
		if !slices.Contains(exclude, target) {
			out[target] = file
		}
	}
	for lower, target := range folded {
		for other, previous := range folded {
			if strings.HasPrefix(lower, other+"/") {
				if marker == nil {
					return nil, fmt.Errorf("template file/directory collision: %s and %s", previous, target)
				}
				return nil, fmt.Errorf("template file/directory-prefix collision: %s and %s", previous, target)
			}
		}
	}
	if tokens != nil {
		for _, target := range slices.Sorted(maps.Keys(out)) {
			platform, _, nested := strings.Cut(target, "/")
			if nested && slices.Contains(toolchain.targets(), platform) && !slices.Contains(platforms, platform) {
				delete(out, target)
			}
		}
	}
	return out, nil
}

// editableLockIdentity reports whether the effective pyproject.toml declares a real
// [build-system] table, using TOML semantics: one named only in a comment does not make
// the lock editable.
func editableLockIdentity(pyproject []byte) (bool, error) {
	var document struct{}
	meta, err := toml.NewDecoder(bytes.NewReader(pyproject)).Decode(&document)
	if err != nil {
		return false, fmt.Errorf("effective pyproject.toml is not valid TOML: %w", err)
	}
	return meta.IsDefined("build-system"), nil
}

func templatePath(name string, initial bool) error {
	if err := renderingPath(name); err != nil {
		return err
	}
	if !initial {
		return nil
	}
	for _, part := range strings.Split(name, "/") {
		if len(part) > 255 || strings.ContainsAny(part, `<>:"|?*`) || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return fmt.Errorf("template path %q contains a nonportable component", name)
		}
		for _, r := range part {
			if r < 32 || r > 126 {
				return fmt.Errorf("template path %q contains a non-ASCII or control character", name)
			}
		}
		stem, _, _ := strings.Cut(strings.ToLower(part), ".")
		if stem == "con" || stem == "prn" || stem == "aux" || stem == "nul" || len(stem) == 4 && (strings.HasPrefix(stem, "com") || strings.HasPrefix(stem, "lpt")) && stem[3] >= '1' && stem[3] <= '9' {
			return fmt.Errorf("template path %q contains reserved component %q", name, part)
		}
	}
	return nil
}
