package config

import (
	"slices"
	"strings"
	"testing"
)

// tools stand in for the managed ones: every tool installed at /tools, pre-commit locked.
type tools struct{}

func (tools) Executable(name string) string { return "/tools/" + name }
func (tools) Locked(name string) string     { return map[string]string{"pre-commit": "4.7.0"}[name] }
func (tools) Provisioner(arguments ...string) []string {
	return append([]string{"provisioner"}, arguments...)
}

// The cleanup service runs each family's own cleanup once, in the families' order: the
// provisioner's retirement, uv's prune, pub's collection, pre-commit's at the version Infra locks,
// npm's verification, and Docker's own prune of the dangling images act's family labels, never
// another's.
func TestTheCleanupServiceRunsEachToolsOwnCleanup(t *testing.T) {
	want := [][]string{
		{"provisioner", "cache", "retire", "--apply"},
		{"/tools/uv", "cache", "prune"},
		{"/tools/dart", "pub", "cache", "gc", "--force"},
		{"/tools/uv", "tool", "run", "pre-commit@4.7.0", "gc"},
		{"/tools/npm", "cache", "verify"},
		{"/tools/docker", "image", "prune", "--force", "--filter", "label=io.keroack.cache.family=act"},
	}
	if got := CleanupCommands(tools{}); !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("the cleanup service runs %q", got)
	}
}

// A family with several cleanups names each, and systemd-tmpfiles ages it where one of them ages
// its entries: act's folders of repositories that are gone, and a container runtime's pre-commit
// home, are the provisioner's retirement's; act's images Docker's own prune's and the host's hook
// environments pre-commit's own collector's. No family is the collector's.
func TestAFamilyWithSeveralCleanupsNamesEach(t *testing.T) {
	owners := map[string]string{}
	for _, family := range Families {
		owners[family.Name] = family.Cleanup.Owner()
		if strings.Contains(owners[family.Name], "cache gc:") {
			t.Errorf("%s is the collector's: %q", family.Name, owners[family.Name])
		}
	}
	for name, want := range map[string]string{
		"act":        "keroack-provision cache retire --apply; docker image prune --force --filter label=io.keroack.cache.family=act",
		"pre-commit": "pre-commit gc, as Infra locks it; keroack-provision cache retire --apply",
	} {
		if owners[name] != want {
			t.Errorf("%s's cleanup is %q", name, owners[name])
		}
	}
	act := Families[slices.IndexFunc(Families, func(family Family) bool { return family.Name == "act" })]
	if act.Cleanup.Ages() || !(Each{Own("its own"), Aged{}}).Ages() {
		t.Error("a family's cleanups age it where none ages its entries, or not where one does")
	}
}
