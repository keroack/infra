package act

import (
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	usesPattern = regexp.MustCompile(`^\s*(?:-\s+)?uses:\s*['"]?([^'"\s#]+)`)
	repoPattern = regexp.MustCompile(`^\s*-\s*repo:\s*([^\s#]+)`)
	revPattern  = regexp.MustCompile(`^\s*rev:\s*['"]?([^'"\s#]+)`)
	commitRef   = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Doctor reports what an offline run of the checkout's workflows would miss: the job images,
// the toolchains and hook environments kept for its runtime, and the actions its workflows
// reach in act's cache. act skips the local repository's checkout, which needs no cached
// action; an action pinned by tag rather than commit cannot be proved cached.
func Doctor(w io.Writer, c Checkout, s Settings, l Layout, runner, prerequisites string, workflows []string) bool {
	healthy := true
	report := func(ok bool, what string) {
		if ok {
			fmt.Fprintf(w, "offline: ok %s\n", what)
		} else {
			fmt.Fprintf(w, "offline: missing %s\n", what)
			healthy = false
		}
	}
	present := func(image string) bool { return exec.Command("docker", "image", "inspect", "--", image).Run() == nil }
	report(present(runner), "the runner image "+runner)
	if prerequisites != "" {
		report(s.Image == prerequisites, "the prerequisites image "+prerequisites)
	}
	data := s.Env.Variables["XDG_DATA_HOME"]
	entries, _ := os.ReadDir(data)
	report(len(entries) > 0, "toolchains for this runner image and catalog ("+data+")")
	hooks := filepath.Join(s.Env.Variables["PRE_COMMIT_HOME"], "db.db")
	for _, pin := range hookPins(filepath.Join(c.Root, ".pre-commit-config.yaml")) {
		report(hookCached(hooks, pin[0], pin[1]), "hook environment "+pin[0]+"@"+pin[1])
	}
	if len(workflows) == 0 {
		for _, pattern := range []string{"*.yaml", "*.yml"} {
			matches, _ := filepath.Glob(filepath.Join(c.Root, ".github", "workflows", pattern))
			workflows = append(workflows, matches...)
		}
	}
	for _, action := range remoteActions(c.Root, workflows) {
		name, ref, _ := strings.Cut(action, "@")
		if name == "actions/checkout" {
			continue
		}
		if commitRef.MatchString(ref) && strings.HasPrefix(s.LocalRepository, name+"@"+ref+"=") {
			report(true, "action "+name+"@"+ref)
			continue
		}
		store := filepath.Join(l.Actions(), strings.ReplaceAll(name, "/", "-")+".git")
		cached := commitRef.MatchString(ref) &&
			exec.Command("git", "--git-dir="+store, "cat-file", "-e", ref+"^{commit}").Run() == nil
		report(cached, "action "+name+"@"+ref)
	}
	if !healthy {
		fmt.Fprintln(w, "offline: run the repository's local CI once online to fetch them (setup.sh warm)")
	}
	return healthy
}

// hookPins are the repository and revision of each hook repository the configuration names.
func hookPins(path string) [][2]string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var pins [][2]string
	repository := ""
	for _, line := range strings.Split(string(data), "\n") {
		if match := repoPattern.FindStringSubmatch(line); match != nil {
			repository = match[1]
		} else if match := revPattern.FindStringSubmatch(line); match != nil && repository != "" {
			pins = append(pins, [2]string{repository, match[1]})
			repository = ""
		}
	}
	return pins
}

// hookCached asks pre-commit's own store whether it holds a repository at a revision.
func hookCached(store, repository, revision string) bool {
	if _, err := os.Stat(store); err != nil {
		return false
	}
	query := "import sqlite3, sys\n" +
		"store = sqlite3.connect(f'file:{sys.argv[1]}?mode=ro', uri=True)\n" +
		"sys.exit(0 if store.execute('SELECT 1 FROM repos WHERE repo = ? AND ref = ?', sys.argv[2:4]).fetchone() else 1)\n"
	return exec.Command("python3", "-c", query, store, repository, revision).Run() == nil
}

// remoteActions are the remote actions workflows reach, as owner/repo@ref, through the local
// composite actions they use, which resolve from the checkout.
func remoteActions(root string, queue []string) []string {
	seen, found := map[string]bool{}, map[string]bool{}
	for len(queue) > 0 {
		file := queue[0]
		queue = queue[1:]
		if seen[file] {
			continue
		}
		seen[file] = true
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			match := usesPattern.FindStringSubmatch(line)
			if match == nil || strings.HasPrefix(match[1], "docker://") {
				continue
			}
			uses := match[1]
			if local, ok := strings.CutPrefix(uses, "./"); ok {
				target := filepath.Join(root, strings.Split(local, "@")[0])
				for _, candidate := range []string{filepath.Join(target, "action.yaml"), filepath.Join(target, "action.yml"), target} {
					if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
						queue = append(queue, candidate)
						break
					}
				}
			} else if path, ref, ok := strings.Cut(uses, "@"); ok && strings.Count(path, "/") >= 1 {
				parts := strings.SplitN(path, "/", 3)
				found[parts[0]+"/"+parts[1]+"@"+ref] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}
