package project

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// uvLock is a uv.lock holding each package "name version dependency...", its sdist's hash
// derived from its version unless hashes overrides it; "name=path" names a workspace member at
// path, from the lock's directory.
func uvLock(hashes map[string]string, packages ...string) string {
	var text strings.Builder
	text.WriteString("version = 1\nrevision = 3\nrequires-python = \">=3.14\"\n")
	for _, entry := range packages {
		fields := strings.Fields(entry)
		name, member, workspace := strings.Cut(fields[0], "=")
		fields[0] = name
		hash := hashes[fields[0]]
		if hash == "" {
			hash = "sha256:" + fields[1]
		}
		source := `registry = "https://pypi.org/simple"`
		if workspace {
			source = fmt.Sprintf("virtual = %q", member)
		}
		fmt.Fprintf(&text, "\n[[package]]\nname = %q\nversion = %q\nsource = { %s }\n", fields[0], fields[1], source)
		if len(fields) > 2 {
			text.WriteString("dependencies = [\n")
			for _, dependency := range fields[2:] {
				fmt.Fprintf(&text, "    { name = %q },\n", dependency)
			}
			text.WriteString("]\n")
		}
		fmt.Fprintf(&text, "sdist = { url = \"https://example.com/%s.tar.gz\", hash = %q }\n", fields[0], hash)
	}
	return text.String()
}

// lockChanged is what changing uv.lock from before to after reaches, read from their blobs, and
// its members.
func lockChanged(t *testing.T, before, after string) ([]string, map[string]string) {
	t.Helper()
	p := newImpactProject(t)
	p.write("uv.lock", before)
	p.commit()
	p.write("uv.lock", after)
	p.commit()
	changes, err := Changes(p.root, "HEAD~1")
	if err != nil || len(changes) != 1 {
		t.Fatalf("changes %v, %v", changes, err)
	}
	reached, members, err := lockChange(p.root, changes[0])
	if err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(reached)), members
}

// A lock's change reaches each package whose record it changes, and every package depending on it
// in either lock: its version, its artifacts' hashes and its dependencies are its record, its
// layout is not. A package at a path of the workspace is its member there.
func TestALockChangeReachesEachChangedPackagesDependents(t *testing.T) {
	base := []string{"demo=. 0.1.0 requests pyyaml", "requests 2.32.0 urllib3 certifi", "urllib3 2.5.0", "certifi 2026.1.1", "pyyaml 6.0.2"}
	for _, test := range []struct {
		name  string
		after string
		want  []string
	}{
		{"a transitive update", uvLock(nil, "demo=. 0.1.0 requests pyyaml", "requests 2.32.0 urllib3 certifi", "urllib3 2.6.0", "certifi 2026.1.1", "pyyaml 6.0.2"),
			[]string{"demo", "requests", "urllib3"}},
		{"a hash at the same version", uvLock(map[string]string{"pyyaml": "sha256:rebuilt"}, base...), []string{"demo", "pyyaml"}},
		{"a removal, by the old graph", uvLock(nil, "demo=. 0.1.0 requests pyyaml", "requests 2.32.0 urllib3", "urllib3 2.5.0", "pyyaml 6.0.2"),
			[]string{"certifi", "demo", "requests"}},
		{"its layout alone", strings.ReplaceAll(uvLock(nil, base...), "\n[[package]]", "\n\n[[package]]"), nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, members := lockChanged(t, uvLock(nil, base...), test.after)
			if !slices.Equal(got, test.want) || !maps.Equal(members, map[string]string{".": "demo"}) {
				t.Errorf("reaches %v of members %v, want %v", got, members, test.want)
			}
		})
	}
}

// A lock the engine cannot read reaches nothing it can name: its change stays a manifest's.
func TestALockOfAnotherFormatIsNotRead(t *testing.T) {
	p := newImpactProject(t)
	p.write("uv.lock", "version = 2\n")
	p.commit()
	p.write("uv.lock", "version = 2\n# changed\n")
	p.commit()
	changes, err := Changes(p.root, "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	if reached, _, err := lockChange(p.root, changes[0]); err == nil {
		t.Errorf("an unknown lock version reaches %v", reached)
	}
}

// A workspace member is the lock's package at its path, editable or virtual.
func TestALocksMembersAreItsEditableAndVirtualPackages(t *testing.T) {
	for _, source := range []string{"editable", "virtual"} {
		lock := func(version string) string {
			return strings.Replace(uvLock(nil, "demo=. 0.1.0 pyyaml", "pyyaml "+version), "virtual", source, 1)
		}
		if _, members := lockChanged(t, lock("6.0.2"), lock("6.0.3")); !maps.Equal(members, map[string]string{".": "demo"}) {
			t.Errorf("an %s source's members are %v", source, members)
		}
	}
}
