package catalog_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

var (
	namingRegTableSepRe        = regexp.MustCompile(`^\|[- :|]+\|$`)
	namingRegHex64Re           = regexp.MustCompile(`^[0-9a-f]{64}$`)
	namingRegExternalActionRe  = regexp.MustCompile(`(?m)^[ \t-]*uses:[ \t]*([A-Za-z0-9-]+/[^\s@#]+)@`)
	namingRegPinnedActionRe    = regexp.MustCompile(`(?m)^[ \t-]*uses:[ \t]*([A-Za-z0-9-]+/[A-Za-z0-9._-]+)(?:/[^\s@#]*)?@([0-9a-f]{40})[ \t]+#[ \t]*v(\S+)$`)
	namingRegGitlinkedActionRe = regexp.MustCompile(`(?m)^[ \t-]*uses:[ \t]*keroack/infra/\S+@__INFRA_COMMIT__$`)
	namingRegGoTarballRe       = regexp.MustCompile(`/go(\d+(?:\.\d+)+)\.linux-amd64\.tar\.gz$`)
	namingRegGoModVersionRe    = regexp.MustCompile(`(?m)^go (\S+)$`)
	namingRegGoModToolchainRe  = regexp.MustCompile(`(?m)^toolchain (\S+)$`)
)

var namingRegIgnoredTableHeaders = map[string]bool{
	"Mode":    true,
	"Surface": true,
	"Level":   true,
	"Action":  true,
	"Class":   true,
}

func namingRegMarkdownTableLabels(section string) map[string]bool {
	labels := map[string]bool{}
	for line := range strings.SplitSeq(strings.ReplaceAll(section, "\r\n", "\n"), "\n") {
		if !strings.HasPrefix(line, "| ") || namingRegTableSepRe.MatchString(line) {
			continue
		}
		parts := strings.SplitN(line, "|", 3)
		if len(parts) < 2 {
			continue
		}
		label := strings.TrimSpace(parts[1])
		if !namingRegIgnoredTableHeaders[label] {
			labels[label] = true
		}
	}
	return labels
}

func namingRegWalkYAMLFiles(t *testing.T, roots ...string) []string {
	t.Helper()
	var files []string
	for _, root := range roots {
		info, err := os.Stat(root)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatalf("stat %s: %v", root, err)
		}
		if !info.IsDir() {
			continue
		}
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !d.IsDir() && strings.HasSuffix(d.Name(), ".yaml") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	slices.Sort(files)
	return files
}

func TestNamingRegisterCoversCatalogIdentities(t *testing.T) {
	t.Parallel()
	register := infratest.ReadText(t, infratest.RepoPath(t, "docs", "naming-register.md"))
	cat := infratest.LoadCatalog(t, infratest.RepoPath(t, "provision", "catalog.json"))
	tableLabels := namingRegMarkdownTableLabels(register)
	identities := cat.Identities()

	groups := make([]string, 0, len(identities))
	for group := range identities {
		groups = append(groups, group)
	}
	slices.Sort(groups)

	var missing []string
	for _, group := range groups {
		for _, identity := range identities[group] {
			if !tableLabels[identity] && !strings.Contains(register, "`"+identity+"`") {
				missing = append(missing, fmt.Sprintf("%s:%s", group, identity))
			}
		}
	}
	if len(missing) != 0 {
		t.Fatalf("naming register missing catalog identities: %v", missing)
	}
}

func TestFrozenFlutterFreshInstallPreparationContract(t *testing.T) {
	t.Parallel()
	docs := infratest.ReadText(t, infratest.RepoPath(t, "docs", "provisioning.md"))
	register := infratest.ReadText(t, infratest.RepoPath(t, "docs", "naming-register.md"))
	readme := infratest.ReadText(t, infratest.RepoPath(t, "README.md"))

	for _, want := range []string{
		"--fresh-frozen-flutter --elevation never",
		"ec2ddd0195474ec4ede09d668e8c6d740fb7a5d60162b83912f4e6695c59dbfe",
		"1,576,174,568",
		"ebb3ccaa92acbb0013b859c3061ce7c5faba967f",
	} {
		if !strings.Contains(docs, want) {
			t.Errorf("docs/provisioning.md missing %q", want)
		}
	}
	for _, want := range []string{
		"--fresh-frozen-flutter",
		"provisioning.md#fresh-install-the-frozen-flutter-supply",
	} {
		if !strings.Contains(register, want) {
			t.Errorf("docs/naming-register.md missing %q", want)
		}
	}
	if !strings.Contains(readme, "docs/provisioning.md#fresh-install-the-frozen-flutter-supply") {
		t.Errorf("README.md missing frozen flutter anchor link")
	}
}

type namingRegActionKey struct {
	repository string
	sha        string
}

func TestEveryPinnedActionIsTheCatalogs(t *testing.T) {
	t.Parallel()
	// Each workflow, action and template names a GitHub Action at a commit the catalog's actions
	// table records, its release beside it; the table records only actions in use.
	cat := infratest.LoadCatalog(t)
	recorded := make(map[namingRegActionKey]string, len(cat.Actions))
	for _, item := range cat.Actions {
		recorded[namingRegActionKey{repository: item.Repository, sha: item.SHA}] = item.Version
	}

	used := map[namingRegActionKey]bool{}
	files := namingRegWalkYAMLFiles(
		t,
		infratest.RepoPath(t, ".github"),
		infratest.RepoPath(t, "scaffold"),
		infratest.RepoPath(t, "tools"),
	)
	for _, path := range files {
		text := infratest.ReadText(t, path)
		external := namingRegExternalActionRe.FindAllStringSubmatch(text, -1)
		pinned := namingRegPinnedActionRe.FindAllStringSubmatch(text, -1)
		// Infra's own actions take the gitlink's commit, which refresh renders for the token.
		gitlinked := namingRegGitlinkedActionRe.FindAllStringSubmatch(text, -1)
		if len(pinned)+len(gitlinked) != len(external) {
			t.Errorf("%s: pinned(%d) + gitlinked(%d) != external(%d)", path, len(pinned), len(gitlinked), len(external))
		}
		for _, match := range pinned {
			key := namingRegActionKey{repository: match[1], sha: match[2]}
			version := match[3]
			if got, ok := recorded[key]; !ok || got != version {
				t.Errorf("%s: uncataloged or mismatched action %s@%s (v%s); catalog has %q (ok=%v)",
					path, key.repository, key.sha, version, got, ok)
			}
			used[key] = true
		}
	}

	for key := range recorded {
		if !used[key] {
			t.Errorf("catalog action %s@%s is recorded but unused", key.repository, key.sha)
		}
	}
	for key := range used {
		if _, ok := recorded[key]; !ok {
			t.Errorf("action %s@%s is used but missing from catalog", key.repository, key.sha)
		}
	}
}

func TestActRunnerArtifactRetainsItsPinnedLinuxAmd64Identity(t *testing.T) {
	t.Parallel()
	cat := infratest.LoadCatalog(t, infratest.RepoPath(t, "provision", "catalog.json"))
	runner := cat.Artifact(t, "runner-image-linux-x64")

	if runner.Kind != "container-image" {
		t.Errorf("runner kind = %q, want container-image", runner.Kind)
	}
	if runner.Platform != "linux-x64" {
		t.Errorf("runner platform = %q, want linux-x64", runner.Platform)
	}
	if runner.Architecture != "x64" {
		t.Errorf("runner architecture = %q, want x64", runner.Architecture)
	}
	wantURL := "oci://ghcr.io/catthehacker/ubuntu:act-24.04@sha256:" + runner.SHA256
	if runner.URL != wantURL {
		t.Errorf("runner url = %q, want %q", runner.URL, wantURL)
	}
	if !namingRegHex64Re.MatchString(runner.SHA256) {
		t.Errorf("runner sha256 %q is not 64 lowercase hex chars", runner.SHA256)
	}
	identities := cat.Identities()
	if slices.Contains(identities["package"], "runner-image") {
		t.Errorf("runner-image must not appear in package identities")
	}
	if slices.Contains(identities["capability"], "runner-image") {
		t.Errorf("runner-image must not appear in capability identities")
	}
}

func TestAndroidAndJDKCatalogOwnTheRootCIIdentity(t *testing.T) {
	t.Parallel()
	cat := infratest.LoadCatalog(t, infratest.RepoPath(t, "provision", "catalog.json"))
	android := cat.Package(t, "android")
	androidExpected := android.ProbeExpected()

	wantAndroidKeys := []string{
		"build-tools",
		"command-line-tools",
		"command-line-tools-revision",
		"ndk",
		"platform-api",
		"platform-tools",
	}
	gotAndroidKeys := make([]string, 0, len(androidExpected))
	for k := range androidExpected {
		gotAndroidKeys = append(gotAndroidKeys, k)
	}
	slices.Sort(gotAndroidKeys)
	if !slices.Equal(gotAndroidKeys, wantAndroidKeys) {
		t.Fatalf("android probe.expected keys = %v, want %v", gotAndroidKeys, wantAndroidKeys)
	}
	if android.Pin == nil || *android.Pin != androidExpected["ndk"] {
		t.Errorf("android pin = %v, want %q", android.Pin, androidExpected["ndk"])
	}
	revision := androidExpected["command-line-tools-revision"]
	cmdLineURL := cat.Artifact(t, "android-command-line-linux-x64").URL
	if !strings.Contains(cmdLineURL, revision) {
		t.Errorf("android-command-line-linux-x64 url %q does not contain revision %q", cmdLineURL, revision)
	}
	platformToolsVersion := cat.Artifact(t, "android-platform-tools-linux-x64").Version
	if platformToolsVersion != androidExpected["platform-tools"] {
		t.Errorf("android-platform-tools-linux-x64 version = %q, want %q",
			platformToolsVersion, androidExpected["platform-tools"])
	}

	jdk := cat.Package(t, "jdk")
	if jdk.Pin == nil {
		t.Fatalf("jdk pin is nil")
	}
	jdkExpected := jdk.ProbeExpected()
	wantSpec := strings.SplitN(*jdk.Pin, ".", 2)[0]
	wantJDKExpected := map[string]string{
		"java-specification": wantSpec,
		"jdk-version":        *jdk.Pin,
	}
	if len(jdkExpected) != len(wantJDKExpected) ||
		jdkExpected["java-specification"] != wantJDKExpected["java-specification"] ||
		jdkExpected["jdk-version"] != wantJDKExpected["jdk-version"] {
		t.Fatalf("jdk probe.expected = %v, want %v", jdkExpected, wantJDKExpected)
	}

	wantSubstr := fmt.Sprintf("adoptium/temurin%s-binaries", wantSpec)
	for _, artifactID := range jdk.Artifacts {
		url := cat.Artifact(t, artifactID).URL
		if !strings.Contains(url, wantSubstr) {
			t.Errorf("jdk artifact %s url %q missing %q", artifactID, url, wantSubstr)
		}
	}

	workflows, err := filepath.Glob(infratest.RepoPath(t, ".github", "workflows", "*.yaml"))
	if err != nil {
		t.Fatalf("glob workflows: %v", err)
	}
	slices.Sort(workflows)
	for _, workflowPath := range workflows {
		workflow := infratest.ReadText(t, workflowPath)
		if strings.Contains(workflow, "actions/setup-java@") {
			t.Errorf("%s must not reference actions/setup-java@", workflowPath)
		}
		if strings.Contains(workflow, *jdk.Pin) {
			t.Errorf("%s must not hardcode jdk pin %q", workflowPath, *jdk.Pin)
		}
	}
}

func TestTheEngineBuildsWithTheGoTheCatalogPins(t *testing.T) {
	t.Parallel()
	// The trampoline builds the engine with the catalog's Go and GOTOOLCHAIN=local, so go.mod
	// names the Go the catalog pins (its go line is a full version; Go drops a toolchain line
	// equal to it).
	url := infratest.LoadCatalog(t).Artifact(t, "go-linux-x64").URL
	pinned := namingRegGoTarballRe.FindStringSubmatch(url)
	if pinned == nil {
		t.Fatalf("could not parse pinned Go version from %q", url)
	}
	module := infratest.ReadText(t, infratest.RepoPath(t, "go.mod"))
	goMatches := namingRegGoModVersionRe.FindAllStringSubmatch(module, -1)
	if len(goMatches) != 1 || goMatches[0][1] != pinned[1] {
		t.Fatalf("go.mod go directive = %v, want [%q]", goMatches, pinned[1])
	}
	tcMatches := namingRegGoModToolchainRe.FindAllStringSubmatch(module, -1)
	if len(tcMatches) > 1 || (len(tcMatches) == 1 && tcMatches[0][1] != "go"+pinned[1]) {
		t.Fatalf("go.mod toolchain directive = %v, want none or [go%s]", tcMatches, pinned[1])
	}
}
