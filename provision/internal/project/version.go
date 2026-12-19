package project

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// PrereleaseKind orders the allowed SemVer 2.0.0 pre-release channels in the exact precedence
// shared by SemVer 2.0.0 section 11 and PEP 440: alpha < beta < rc < stable.
type PrereleaseKind int

const (
	PrereleaseAlpha PrereleaseKind = iota
	PrereleaseBeta
	PrereleaseRC
	PrereleaseNone
)

// SemVer is a strict Keroack SemVer 2.0.0 version held in a version.txt file:
// vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N].
type SemVer struct {
	Major   uint64
	Minor   uint64
	Patch   uint64
	PreKind PrereleaseKind
	PreNum  uint64
	Raw     string
}

// SemVerLineError is the canonical format diagnostic for version.txt.
const SemVerLineError = "version.txt must hold one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] line"

var semverPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$`)

// ParseSemVer parses a single leading-v SemVer 2.0.0 token without trailing newline.
func ParseSemVer(raw string) (SemVer, error) {
	if strings.ContainsRune(raw, 0) {
		return SemVer{}, errors.New(SemVerLineError)
	}
	match := semverPattern.FindStringSubmatch(raw)
	if match == nil {
		return SemVer{}, errors.New(SemVerLineError)
	}
	major, err := strconv.ParseUint(match[1], 10, 64)
	if err != nil {
		return SemVer{}, fmt.Errorf("%s: %w", SemVerLineError, err)
	}
	minor, err := strconv.ParseUint(match[2], 10, 64)
	if err != nil {
		return SemVer{}, fmt.Errorf("%s: %w", SemVerLineError, err)
	}
	patch, err := strconv.ParseUint(match[3], 10, 64)
	if err != nil {
		return SemVer{}, fmt.Errorf("%s: %w", SemVerLineError, err)
	}
	kind := PrereleaseNone
	var preNum uint64
	if match[4] != "" {
		switch match[4] {
		case "alpha":
			kind = PrereleaseAlpha
		case "beta":
			kind = PrereleaseBeta
		case "rc":
			kind = PrereleaseRC
		default:
			return SemVer{}, errors.New(SemVerLineError)
		}
		preNum, err = strconv.ParseUint(match[5], 10, 64)
		if err != nil {
			return SemVer{}, fmt.Errorf("%s: %w", SemVerLineError, err)
		}
	}
	return SemVer{
		Major:   major,
		Minor:   minor,
		Patch:   patch,
		PreKind: kind,
		PreNum:  preNum,
		Raw:     raw,
	}, nil
}

// ParseVersionBytes parses the raw contents of a version.txt file (optional single trailing LF).
func ParseVersionBytes(data []byte) (SemVer, error) {
	if bytes.IndexByte(data, 0) >= 0 {
		return SemVer{}, errors.New(SemVerLineError)
	}
	trimmed := bytes.TrimSuffix(data, []byte{'\n'})
	return ParseSemVer(string(trimmed))
}

// Release returns the SemVer 2.0.0 version without its leading v.
func (v SemVer) Release() string { return strings.TrimPrefix(v.Raw, "v") }

// Core returns the numeric MAJOR.MINOR.PATCH core without leading v or pre-release suffix.
func (v SemVer) Core() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }

// String returns the canonical leading-v representation.
func (v SemVer) String() string { return v.Raw }

// Compare orders two SemVer values according to SemVer 2.0.0 section 11.
func (v SemVer) Compare(other SemVer) int {
	if c := cmp.Compare(v.Major, other.Major); c != 0 {
		return c
	}
	if c := cmp.Compare(v.Minor, other.Minor); c != 0 {
		return c
	}
	if c := cmp.Compare(v.Patch, other.Patch); c != 0 {
		return c
	}
	if c := cmp.Compare(v.PreKind, other.PreKind); c != 0 {
		return c
	}
	if v.PreKind == PrereleaseNone {
		return 0
	}
	return cmp.Compare(v.PreNum, other.PreNum)
}

type imageVersionDescriptor struct {
	Images map[string]struct {
		Version string `json:"version"`
	} `json:"images"`
}

func readImageVersionFiles(root string) ([]string, bool, error) {
	descriptorPath := filepath.Join(root, filepath.FromSlash(imageDescriptor))
	data, err := os.ReadFile(descriptorPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var parsed imageVersionDescriptor
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, false, fmt.Errorf("%s: %w", imageDescriptor, err)
	}
	var files []string
	defaultsToRoot := false
	for _, name := range slices.Sorted(maps.Keys(parsed.Images)) {
		rel := strings.TrimSpace(parsed.Images[name].Version)
		if rel == "" {
			rel = "version.txt"
		}
		rel = path.Clean(filepath.ToSlash(rel))
		if rel == "version.txt" {
			defaultsToRoot = true
		}
		if !slices.Contains(files, rel) {
			files = append(files, rel)
		}
	}
	return files, defaultsToRoot, nil
}

// RootNeedsVersion reports whether root is expected to hold a root version.txt.
// A component-only monorepo (no root toolchain, at least one declared component, and no image
// target reading root version.txt) needs no root version.txt.
func RootNeedsVersion(root string, marker *Marker) (bool, error) {
	if marker.detected.toolchain != "" || len(marker.Components) == 0 {
		return true, nil
	}
	_, defaultsToRoot, err := readImageVersionFiles(root)
	if err != nil {
		return true, err
	}
	return defaultsToRoot, nil
}

// IsComponentOnlyRoot reports whether root is a component-only monorepo that needs no root
// version.txt, using the registry at registryPath.
func IsComponentOnlyRoot(root, registryPath string) bool {
	if root == "" || registryPath == "" {
		return false
	}
	registry, err := LoadRegistry(registryPath)
	if err != nil {
		return false
	}
	marker, err := registry.ReadMarker(root)
	if err != nil {
		return false
	}
	needs, err := RootNeedsVersion(root, marker)
	return err == nil && !needs
}

// VersionCheckOptions configures CheckVersions' monotonic-bump and release-tag guards.
type VersionCheckOptions struct {
	BaseRef          string
	Tag              string
	GitHubRef        string
	PreCommitFromRef string
}

type declaredVersion struct {
	required   bool
	noSymlinks bool
}

// CheckVersions enforces the three mechanical SemVer 2.0.0 guards on root:
//  1. Strict SemVer 2.0.0 format on root (when required or present), declared component version.txt
//     files, and image-descriptor version files (ignoring undeclared schema files).
//  2. Monotonic bump (new > old) whenever a declared version.txt changes against BaseRef,
//     PreCommitFromRef, or HEAD.
//  3. Release-tag parity for vX.Y.Z[-PRERELEASE] and <component>/vX.Y.Z[-PRERELEASE] tags.
func (r *Registry) CheckVersions(root string, opts VersionCheckOptions) ([]string, error) {
	marker, err := r.ReadMarker(root)
	if err != nil {
		return nil, err
	}
	needsRoot, err := RootNeedsVersion(root, marker)
	if err != nil {
		return nil, err
	}
	imageFiles, _, err := readImageVersionFiles(root)
	if err != nil {
		return nil, err
	}

	declared := map[string]declaredVersion{}
	addDeclared := func(rel string, required, noSymlinks bool) {
		entry := declared[rel]
		entry.required = entry.required || required
		entry.noSymlinks = entry.noSymlinks || noSymlinks
		declared[rel] = entry
	}
	if needsRoot || pathExists(root, "version.txt") {
		addDeclared("version.txt", needsRoot, true)
	}
	for _, name := range slices.Sorted(maps.Keys(marker.Components)) {
		component := marker.Components[name]
		rel := "version.txt"
		if component.Path != "." {
			rel = path.Join(component.Path, "version.txt")
		}
		if pathExists(root, rel) {
			addDeclared(rel, false, rel == "version.txt")
		}
	}
	for _, rel := range imageFiles {
		addDeclared(rel, true, rel == "version.txt")
	}

	var problems []string
	current := map[string]SemVer{}
	for _, rel := range slices.Sorted(maps.Keys(declared)) {
		spec := declared[rel]
		parsed, problem := readWorkingVersion(root, rel, spec.required, spec.noSymlinks)
		if problem != "" {
			problems = append(problems, problem)
			continue
		}
		if parsed.Raw != "" {
			current[rel] = parsed
		}
	}

	// Guard 2: monotonic bump against base ref (explicit --base, PRE_COMMIT_FROM_REF, or HEAD).
	baseCommit, err := resolveVersionBase(root, opts)
	if err != nil {
		return nil, err
	}
	if baseCommit != "" {
		for _, rel := range slices.Sorted(maps.Keys(current)) {
			oldData, ok := gitShowBlob(root, baseCommit, rel)
			if !ok {
				continue
			}
			oldVer, parseErr := ParseVersionBytes(oldData)
			if parseErr != nil {
				continue
			}
			newVer := current[rel]
			if oldVer.Raw != newVer.Raw && newVer.Compare(oldVer) <= 0 {
				problems = append(problems, fmt.Sprintf("%s must advance monotonically: %s -> %s", rel, oldVer.Raw, newVer.Raw))
			}
		}
	}

	// Guard 3: release-tag parity.
	problems = append(problems, checkReleaseTags(root, marker, current, opts)...)
	return problems, nil
}

func pathExists(root, rel string) bool {
	_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil
}

func readWorkingVersion(root, rel string, required, noSymlinks bool) (SemVer, string) {
	full := filepath.Join(root, filepath.FromSlash(rel))
	var info os.FileInfo
	var err error
	if noSymlinks {
		info, err = os.Lstat(full)
	} else {
		info, err = os.Stat(full)
	}
	if errors.Is(err, fs.ErrNotExist) {
		if required {
			return SemVer{}, fmt.Sprintf("%s is missing (%s)", rel, SemVerLineError)
		}
		return SemVer{}, ""
	}
	if err != nil || !info.Mode().IsRegular() {
		return SemVer{}, fmt.Sprintf("%s must be a regular file", rel)
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return SemVer{}, fmt.Sprintf("%s cannot be read: %v", rel, err)
	}
	parsed, err := ParseVersionBytes(data)
	if err != nil {
		return SemVer{}, fmt.Sprintf("%s: %s", rel, err)
	}
	return parsed, ""
}

func versionGit(root string, args ...string) ([]byte, error) {
	environment, err := gitEnvironment()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("git", append([]string{"--no-replace-objects", "--no-optional-locks", "-C", root}, args...)...)
	cmd.Env = append(environment, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
	return cmd.Output()
}

func resolveVersionBase(root string, opts VersionCheckOptions) (string, error) {
	if opts.BaseRef != "" {
		out, err := versionGit(root, "rev-parse", "--verify", "--quiet", opts.BaseRef+"^{commit}")
		if err != nil {
			return "", fmt.Errorf("cannot resolve --base %q: %w", opts.BaseRef, err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if ref := strings.TrimSpace(opts.PreCommitFromRef); ref != "" && strings.Trim(ref, "0") != "" {
		if out, err := versionGit(root, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
			return strings.TrimSpace(string(out)), nil
		}
	}
	if out, err := versionGit(root, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err == nil {
		return strings.TrimSpace(string(out)), nil
	}
	return "", nil
}

func gitShowBlob(root, commit, rel string) ([]byte, bool) {
	out, err := versionGit(root, "show", commit+":"+rel)
	if err != nil {
		return nil, false
	}
	return out, true
}

func isVersionLike(token string) bool {
	return len(token) >= 2 && token[0] == 'v' && token[1] >= '0' && token[1] <= '9'
}

type tagCheck struct {
	name         string
	explicit     bool
	readFromHead bool
}

func checkReleaseTags(root string, marker *Marker, current map[string]SemVer, opts VersionCheckOptions) []string {
	var checks []tagCheck
	if opts.Tag != "" {
		checks = append(checks, tagCheck{name: strings.TrimPrefix(opts.Tag, "refs/tags/"), explicit: true})
	} else {
		seen := map[string]bool{}
		if strings.HasPrefix(opts.GitHubRef, "refs/tags/") {
			tag := strings.TrimPrefix(opts.GitHubRef, "refs/tags/")
			if tag != "" {
				checks = append(checks, tagCheck{name: tag})
				seen[tag] = true
			}
		}
		if out, err := versionGit(root, "tag", "--points-at", "HEAD"); err == nil {
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			slices.Sort(lines)
			for _, tag := range lines {
				if tag != "" && !seen[tag] {
					checks = append(checks, tagCheck{name: tag, readFromHead: true})
					seen[tag] = true
				}
			}
		}
	}

	readAt := func(rel string, fromHead bool) (SemVer, bool, error) {
		if fromHead {
			data, ok := gitShowBlob(root, "HEAD", rel)
			if !ok {
				return SemVer{}, false, nil
			}
			parsed, err := ParseVersionBytes(data)
			return parsed, true, err
		}
		if v, ok := current[rel]; ok {
			return v, true, nil
		}
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if errors.Is(err, fs.ErrNotExist) {
			return SemVer{}, false, nil
		}
		if err != nil {
			return SemVer{}, true, err
		}
		parsed, err := ParseVersionBytes(data)
		return parsed, true, err
	}

	var problems []string
	for _, tc := range checks {
		prefix, rest, hasSlash := strings.Cut(tc.name, "/")
		if !hasSlash {
			if !isVersionLike(tc.name) && !tc.explicit {
				continue
			}
			tagVer, err := ParseSemVer(tc.name)
			if err != nil {
				problems = append(problems, fmt.Sprintf("release tag %q must be a SemVer 2.0.0 version (vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N])", tc.name))
				continue
			}
			got, exists, err := readAt("version.txt", tc.readFromHead)
			if !exists {
				problems = append(problems, fmt.Sprintf("release tag %q requires a matching root version.txt", tc.name))
				continue
			}
			if err != nil {
				problems = append(problems, fmt.Sprintf("release tag %q cannot match invalid version.txt", tc.name))
				continue
			}
			if got.Raw != tagVer.Raw {
				problems = append(problems, fmt.Sprintf("release tag %q does not match version.txt (%s)", tc.name, got.Raw))
			}
			continue
		}

		if strings.Contains(rest, "/") || !isVersionLike(rest) {
			if tc.explicit {
				problems = append(problems, fmt.Sprintf("release tag %q must be vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] or <component>/vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N]", tc.name))
			}
			continue
		}
		component, declared := marker.Components[prefix]
		if !declared {
			if tc.explicit {
				problems = append(problems, fmt.Sprintf("release tag %q names undeclared component %q", tc.name, prefix))
			}
			continue
		}
		tagVer, err := ParseSemVer(rest)
		if err != nil {
			problems = append(problems, fmt.Sprintf("release tag %q must use a SemVer 2.0.0 version (vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N])", tc.name))
			continue
		}
		rel := "version.txt"
		if component.Path != "." {
			rel = path.Join(component.Path, "version.txt")
		}
		got, exists, err := readAt(rel, tc.readFromHead)
		if !exists {
			problems = append(problems, fmt.Sprintf("release tag %q requires a matching %s", tc.name, rel))
			continue
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("release tag %q cannot match invalid %s", tc.name, rel))
			continue
		}
		if got.Raw != tagVer.Raw {
			problems = append(problems, fmt.Sprintf("release tag %q does not match %s (%s)", tc.name, rel, got.Raw))
		}
	}
	return problems
}
