package project

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// retiredLegacySkills were once linked into consumers under .agents/skills/<name> and are now
// either Infra-only or removed; refresh retires recognized legacy symlinks to them.
var retiredLegacySkills = []string{"screenshot", "sync-upstream-skills"}

type managedLink struct {
	path, target string
	skill        string
}

func (l managedLink) matchesTarget(target string) bool {
	if target == l.target {
		return true
	}
	if l.skill == "" {
		return false
	}
	prefix := "../../" + infraPath + "/"
	rel, ok := strings.CutPrefix(target, prefix)
	if !ok {
		return false
	}
	if rel == ".agents/skills/"+l.skill || rel == "scaffold/skills/"+l.skill {
		return true
	}
	rest, ok := strings.CutPrefix(rel, "scaffold/skills/")
	if !ok {
		return false
	}
	category, name, ok := strings.Cut(rest, "/")
	return ok && category != "" && category != "." && category != ".." && !strings.Contains(name, "/") && name == l.skill
}

// discoverSkillPaths maps each consumer skill name to its canonical scaffold/skills/<category>/<name>
// path within selected.
func discoverSkillPaths(selected source) (map[string]string, error) {
	paths := map[string]string{}
	files, err := selected.files("scaffold/skills")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return paths, nil
		}
		return nil, err
	}
	for _, file := range files {
		rel, ok := strings.CutPrefix(file, "scaffold/skills/")
		if !ok {
			continue
		}
		rel, ok = strings.CutSuffix(rel, "/SKILL.md")
		if !ok {
			continue
		}
		parts := strings.Split(rel, "/")
		if len(parts) != 2 {
			return nil, fmt.Errorf("scaffold skill %s must live at scaffold/skills/<category>/<name>/SKILL.md", file)
		}
		skill := parts[1]
		if prev, dup := paths[skill]; dup {
			return nil, fmt.Errorf("duplicate scaffold skill %q at %s and scaffold/skills/%s", skill, prev, rel)
		}
		paths[skill] = "scaffold/skills/" + rel
	}
	return paths, nil
}

type linkIndexEntry struct{ flag, mode, blob, stage string }
type linkPublication struct {
	managedLink
	index  []linkIndexEntry
	before os.FileInfo
	remove bool
	repair bool
}

func refreshLinks(selected source, registry *Registry, marker *Marker, own bool) ([]managedLink, []managedLink, error) {
	if own {
		return nil, nil, nil
	}
	skillPaths, err := discoverSkillPaths(selected)
	if err != nil {
		return nil, nil, err
	}
	description := registry.describe(marker.detected.toolchain, marker.detected.options, marker.Project.Links)
	// managed are the links rules and skills name: a rule under each provider to that provider's
	// own file in the pinned Infra, a skill under two to Infra's categorized scaffold/skills directory.
	managed := func(rules, skills []string, requireSource bool) ([]managedLink, error) {
		var out []managedLink
		for _, name := range rules {
			if err := renderingPath(name); err != nil {
				return nil, err
			}
			if strings.Contains(name, "/") {
				return nil, fmt.Errorf("rule name must be one path segment: %s", name)
			}
			for _, provider := range []string{".agents", ".claude", ".qwen"} {
				path := provider + "/rules/" + name + ".md"
				out = append(out, managedLink{path: path, target: "../../" + infraPath + "/" + path})
			}
		}
		for _, name := range skills {
			if err := renderingPath(name); err != nil {
				return nil, err
			}
			if strings.Contains(name, "/") {
				return nil, fmt.Errorf("skill name must be one path segment: %s", name)
			}
			rel, ok := skillPaths[name]
			if !ok {
				if requireSource {
					return nil, fmt.Errorf("skill %q not found under scaffold/skills/<category>/%s/SKILL.md", name, name)
				}
				rel = "scaffold/skills/" + name
			}
			for _, provider := range []string{".claude", ".agents"} {
				out = append(out, managedLink{
					path:   provider + "/skills/" + name,
					target: "../../" + infraPath + "/" + rel,
					skill:  name,
				})
			}
		}
		return out, nil
	}
	selectedLinks, err := managed(description.Rules, description.Skills, true)
	if err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	links := slices.DeleteFunc(append([]managedLink{{path: ".claude/CLAUDE.md", target: "../AGENTS.md"}}, selectedLinks...), func(link managedLink) bool {
		duplicate := seen[link.path]
		seen[link.path] = true
		return duplicate
	})
	// What the registry's link sets name and the project does not select is obsolete, along with
	// recognized legacy symlinks to retired Infra-only or removed skills.
	known, err := managed(description.KnownRules, description.KnownSkills, false)
	if err != nil {
		return nil, nil, err
	}
	knownPaths := map[string]bool{}
	for _, link := range known {
		knownPaths[link.path] = true
	}
	for _, name := range retiredLegacySkills {
		for _, provider := range []string{".claude", ".agents"} {
			p := provider + "/skills/" + name
			if !knownPaths[p] {
				known = append(known, managedLink{path: p, target: "../../" + infraPath + "/.agents/skills/" + name, skill: name})
				knownPaths[p] = true
			}
		}
	}
	obsolete := slices.DeleteFunc(known, func(link managedLink) bool { return seen[link.path] })
	return links, obsolete, nil
}

func linkGitWith(root, input string, environment []string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"--no-replace-objects", "--no-optional-locks", "-C", root}, args...)...)
	cmd.Env = environment
	cmd.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("managed links: git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func readLinkIndexWith(root string, environment []string) (map[string][]linkIndexEntry, error) {
	out, err := linkGitWith(root, "", environment, "ls-files", "--stage", "-v", "-z")
	if err != nil {
		return nil, err
	}
	index := map[string][]linkIndexEntry{}
	for _, record := range strings.Split(string(out), "\x00") {
		if record == "" {
			continue
		}
		metadata, name, ok := strings.Cut(record, "\t")
		fields := strings.Fields(metadata)
		if !ok || len(fields) != 4 {
			return nil, fmt.Errorf("invalid managed-link index inventory")
		}
		index[name] = append(index[name], linkIndexEntry{fields[0], fields[1], fields[2], fields[3]})
	}
	return index, nil
}

// Recognition requires an exact stage-zero Git symlink target. When exact is false, legacy
// Infra-owned targets are recognized too for in-place migration and obsolete-link retirement.
func recordedLink(tree *publicationTree, link managedLink, index []linkIndexEntry, exact bool) (bool, error) {
	if len(index) == 0 {
		return false, nil
	}
	if len(index) != 1 || index[0].stage != "0" {
		return false, fmt.Errorf("managed link %s must have one stage-zero tracked path", link.path)
	}
	if index[0].mode != "120000" {
		return false, nil
	}
	data, err := tree.git("", "cat-file", "blob", index[0].blob)
	if err != nil {
		return false, err
	}
	target := string(data)
	if exact {
		return target == link.target, nil
	}
	return link.matchesTarget(target), nil
}

func (inputs *refreshInputs) preflightLinks(tree *publicationTree) ([]linkPublication, error) {
	if inputs.own {
		return nil, nil
	}
	index, err := tree.index()
	if err != nil {
		return nil, err
	}
	var pending []linkPublication
	_, windowsGitErr := exec.LookPath("cygpath")
	for _, link := range inputs.links {
		info, err := tree.inspect(link.path)
		if err != nil {
			return nil, err
		}
		var worktreeTarget string
		if info != nil {
			worktreeTarget, err = os.Readlink(filepath.Join(tree.root, link.path))
			if err != nil || !link.matchesTarget(worktreeTarget) {
				return nil, fmt.Errorf("managed link %s must be a real symlink to %s", link.path, link.target)
			}
		}
		blob, err := tree.git(link.target, "hash-object", "--stdin")
		if err != nil {
			return nil, err
		}
		wantBlob := strings.TrimSpace(string(blob))
		entries := index[link.path]
		indexExact := false
		if len(entries) > 0 {
			if len(entries) != 1 || entries[0].stage != "0" || entries[0].mode != "120000" {
				return nil, fmt.Errorf("managed link %s must be a stage-zero Git symlink", link.path)
			}
			recognized, err := recordedLink(tree, link, entries, false)
			if err != nil {
				return nil, err
			}
			if !recognized {
				return nil, fmt.Errorf("managed link %s must be a stage-zero Git symlink", link.path)
			}
			if entries[0].flag != "H" {
				return nil, fmt.Errorf("managed link %s must not have hidden index flags", link.path)
			}
			indexExact = entries[0].blob == wantBlob
		}
		for name := range index {
			lower, path := strings.ToLower(name), strings.ToLower(link.path)
			if name != link.path && (lower == path || strings.HasPrefix(lower, path+"/") || strings.HasPrefix(path, lower+"/")) {
				return nil, fmt.Errorf("managed link %s has an incompatible index path %s", link.path, name)
			}
		}
		if info != nil && worktreeTarget == link.target && indexExact {
			// Git for Windows must recreate directory links after their targets appear.
			if target, err := os.Stat(filepath.Join(tree.root, filepath.Dir(link.path), filepath.FromSlash(link.target))); windowsGitErr == nil && err == nil && target.IsDir() {
				pending = append(pending, linkPublication{managedLink: link, index: entries, before: info, repair: true})
			}
			continue
		}
		_, err = tree.git("", "check-ignore", "--quiet", "--no-index", "--", link.path)
		if err == nil {
			return nil, fmt.Errorf("managed link %s is ignored", link.path)
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return nil, err
		}
		pending = append(pending, linkPublication{managedLink: link, index: entries, before: info})
	}
	for _, link := range inputs.obsolete {
		entries := index[link.path]
		recognized, err := recordedLink(tree, link, entries, false)
		if err != nil {
			return nil, err
		}
		if !recognized {
			continue
		}
		if entries[0].flag != "H" {
			return nil, fmt.Errorf("unclaimed managed link %s must not have hidden index flags", link.path)
		}
		info, err := tree.inspect(link.path)
		if err != nil {
			return nil, err
		}
		if info != nil {
			target, err := os.Readlink(filepath.Join(tree.root, link.path))
			if err != nil || !link.matchesTarget(target) {
				return nil, fmt.Errorf("unclaimed managed link %s is occupied", link.path)
			}
		}
		pending = append(pending, linkPublication{managedLink: link, index: entries, before: info, remove: true})
	}
	if len(pending) > 0 {
		if err := preflightSymlinksWith(tree.root, tree.gitEnvironment); err != nil {
			return nil, err
		}
	}
	return pending, nil
}

func preflightSymlinksWith(root string, environment []string) (err error) {
	configured, _ := linkGitWith(root, "", environment, "config", "--type=bool", "--get", "core.symlinks")
	if strings.TrimSpace(string(configured)) == "false" {
		return fmt.Errorf("core.symlinks=false is unsupported")
	}
	// The probe is in the checkout's ignored scratch, on the destination filesystem, since the
	// checkout's parent may be read-only: a real directory, never a link that would lead it
	// elsewhere. A scratch directory it makes goes with it once empty, unless replaced.
	scratch := filepath.Join(root, ".cache")
	made := os.Mkdir(scratch, 0o755)
	if made != nil && !errors.Is(made, os.ErrExist) {
		return made
	}
	held, err := os.Lstat(scratch)
	if err != nil {
		return err
	}
	if !held.IsDir() {
		return fmt.Errorf("%s must be a directory of the checkout, not a link or a file", scratch)
	}
	if made == nil {
		defer func() {
			if current, statErr := os.Lstat(scratch); statErr == nil && os.SameFile(held, current) {
				if cleanup := os.Remove(scratch); err == nil {
					err = cleanup
				}
			}
		}()
	}
	probe, err := os.MkdirTemp(scratch, ".keroack-symlink-probe-*")
	if err != nil {
		return err
	}
	owned, err := os.Lstat(probe)
	if err != nil {
		return err
	}
	defer func() {
		info, statErr := os.Lstat(probe)
		if statErr != nil || !info.IsDir() || !os.SameFile(owned, info) {
			if err == nil {
				err = fmt.Errorf("symlink probe directory changed; foreign replacement preserved")
			}
			return
		}
		if cleanup := os.RemoveAll(probe); err == nil {
			err = cleanup
		}
	}()
	if _, err = sourceGit(probe, "init", "-q"); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(probe, "target"), []byte("managed-symlink-target"), 0o644); err != nil {
		return err
	}
	blob, err := sourceGit(probe, "hash-object", "-w", "--", "target")
	if err != nil {
		return err
	}
	if _, err = sourceGit(probe, "update-index", "--add", "--cacheinfo", "120000,"+strings.TrimSpace(string(blob))+",managed-link"); err != nil {
		return err
	}
	if _, err = sourceGit(probe, "checkout-index", "-f", "--", "managed-link"); err != nil {
		return err
	}
	target, err := os.Readlink(filepath.Join(probe, "managed-link"))
	if err != nil || target != "managed-symlink-target" {
		return fmt.Errorf("real Git symlinks are unavailable on the destination filesystem")
	}
	return nil
}

func (link linkPublication) revalidate(tree *publicationTree) error {
	if err := tree.prepareParents(link.path, !link.remove); err != nil {
		return err
	}
	info, err := tree.inspect(link.path)
	if err != nil {
		return err
	}
	if link.before == nil && info != nil || link.before != nil && (info == nil || !os.SameFile(link.before, info)) {
		return fmt.Errorf("managed link %s changed during publication", link.path)
	}
	if info != nil {
		target, err := os.Readlink(filepath.Join(tree.root, link.path))
		if err != nil || !link.matchesTarget(target) {
			return fmt.Errorf("managed link %s is occupied", link.path)
		}
	}
	index, err := tree.index()
	if err != nil {
		return err
	}
	if !slices.Equal(index[link.path], link.index) {
		return fmt.Errorf("managed link %s index changed during publication", link.path)
	}
	return nil
}

func (link linkPublication) apply(tree *publicationTree) error {
	if err := link.revalidate(tree); err != nil {
		return err
	}

	if link.remove {
		// Unlink before removing the index entry so interruption retains ownership for retry
		// and a failed unlink leaves both the link and its entry intact.
		if link.before != nil {
			if err := os.Remove(filepath.Join(tree.root, link.path)); err != nil {
				return err
			}
			link.before = nil
			if err := link.revalidate(tree); err != nil {
				return err
			}
		}
		_, err := tree.git("", "rm", "-q", "--cached", "--", link.path)
		return err
	}

	if !link.repair {
		blob, err := tree.git(link.target, "hash-object", "-w", "--stdin")
		if err != nil {
			return err
		}
		if err = link.revalidate(tree); err != nil {
			return err
		}
		if _, err = tree.git("", "update-index", "--add", "--cacheinfo", "120000,"+strings.TrimSpace(string(blob))+","+link.path); err != nil {
			return err
		}
		link.index = []linkIndexEntry{{"H", "120000", strings.TrimSpace(string(blob)), "0"}}
		if err = link.revalidate(tree); err != nil {
			return err
		}
	}
	var err error
	if link.before != nil {
		if err = os.Remove(filepath.Join(tree.root, link.path)); err != nil {
			return err
		}
	}
	// Without --force, checkout-index also refuses a foreign occupant introduced here.
	if _, err = tree.git("", "checkout-index", "--", link.path); err != nil {
		return err
	}
	target, err := os.Readlink(filepath.Join(tree.root, link.path))
	if err != nil || target != link.target {
		return fmt.Errorf("Git did not materialize %s as a real symlink", link.path)
	}
	return nil
}
