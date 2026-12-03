package strategy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

var stepPrefixes = actionsRecords{"EARLIER=keep\n", "/earlier/bin\n"}

const fixtureAuthorityEdit = "fixture authority edit\n"

func fakeRunnerStep(t *testing.T) (paths actionsPaths, originals [2]os.FileInfo) {
	t.Helper()
	dir := t.TempDir()
	for i, channel := range actionsChannels {
		paths[i] = filepath.Join(dir, channel)
		if err := os.WriteFile(paths[i], []byte(stepPrefixes[i]), 0o646); err != nil {
			t.Fatal(err)
		}
		originals[i] = runnerFileInfo(t, paths[i])
		t.Setenv(channel, paths[i])
	}
	return paths, originals
}

func runnerFileInfo(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func assertRunnerFiles(t *testing.T, paths actionsPaths, originals [2]os.FileInfo, want actionsRecords) {
	t.Helper()
	for i, path := range paths {
		got := runnerFileInfo(t, path)
		if !os.SameFile(got, originals[i]) || got.Mode() != originals[i].Mode() || readText(t, path) != want[i] {
			t.Errorf("%s identity, mode or records changed: %q (want %q)", actionsChannels[i], readText(t, path), want[i])
		}
	}
}

func runnerInstallFixture(t *testing.T) (*Production, *engine.Engine, engine.Request, *[]string) {
	t.Helper()
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	plat := hostPlatform()
	p := newTestProduction(cat, testLayout(t))
	p.Publisher.Target = PublisherRunnerFiles
	p.Elevation = "never"
	root := filepath.Join(p.Layout.Home, "exact-node")
	request := engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionCapabilities, Capabilities: []string{"node"}, Roots: map[string]string{"node": root}}
	e := &engine.Engine{Catalog: cat, Platform: plat, Runtime: p, Stderr: &bytes.Buffer{}}
	supply := map[string][]byte{}
	for _, id := range []string{"jq", "node", "yq"} {
		artifact := cat.Artifacts[id+"-"+plat]
		payload := []byte("disposable " + id)
		if id == "node" {
			artifact.Archive = ptr("tar-gz")
			payload = runnerNodeArchive(t, artifact, string(payload))
		}
		size := int64(len(payload))
		artifact.SHA256, artifact.Size, artifact.URL = sha256Hex(payload), &size, "https://fake.invalid/"+id
		cat.Artifacts[artifact.ID] = artifact
		supply[artifact.URL] = payload
	}
	p.RunProbe = func(context.Context, string, []string) (CommandResult, error) {
		return CommandResult{Stdout: "v" + cat.Packages["node"].EffectiveVersion(plat)}, nil
	}
	var downloads []string
	p.HTTP = &http.Client{Transport: challengeTransport(func(request *http.Request) (*http.Response, error) {
		body, ok := supply[request.URL.String()]
		if !ok {
			return nil, errors.New("unexpected fixture download")
		}
		downloads = append(downloads, request.URL.Path)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body))}, nil
	})}
	return p, e, request, &downloads
}

func runnerNodeArchive(t *testing.T, artifact catalog.Artifact, payload string) []byte {
	t.Helper()
	return tarGzBytes(t, map[string][]byte{*artifact.ArchiveRootName + "/" + *artifact.InstalledExecutable: []byte(payload)})
}

func runnerReplacementFixture(t *testing.T) (*Production, *engine.Engine, engine.Request) {
	t.Helper()
	p, e, request, _ := runnerInstallFixture(t)
	fakeRunnerStep(t)
	if summary, err := e.Execute(request); err != nil || summary.Failures != 0 || !slices.Equal(summary.Installed, []string{"node"}) {
		t.Fatalf("initial managed install: %v %#v stderr %s", err, summary, e.Stderr)
	}
	artifact := p.Catalog.Artifacts["node-"+e.Platform]
	payload := runnerNodeArchive(t, artifact, "replacement node")
	size := int64(len(payload))
	artifact.SHA256, artifact.Size = sha256Hex(payload), &size
	p.Catalog.Artifacts[artifact.ID] = artifact
	if err := os.WriteFile(filepath.Join(p.Layout.Cache, archiveCacheFileName(artifact)), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	return p, e, request
}

func nodeRunnerSuffix(p *Production, root string) actionsRecords {
	bin := root
	if !hostIsWindows() {
		bin = filepath.Join(root, "bin")
	}
	return actionsRecords{"NPM_CONFIG_PREFIX=" + p.npmGlobalPrefix() + "\nNPM_CONFIG_MIN_RELEASE_AGE=7\n", bin + "\n" + p.npmGlobalBin(hostPlatform()) + "\n"}
}

func TestRunnerFilesFreshInstallAndLaterPackageFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh", true: "later failure"}[fail], func(t *testing.T) {
			p, e, request, downloads := runnerInstallFixture(t)
			paths, originals := fakeRunnerStep(t)
			want := stepPrefixes
			suffix := nodeRunnerSuffix(p, request.Roots["node"])
			want[0] += suffix[0]
			if fail {
				request.Capabilities = []string{"yq", "node", "jq"}
				jqRoot, err := p.Layout.defaultRoot(p.Catalog, "jq", e.Platform)
				if err != nil {
					t.Fatal(err)
				}
				want[1] += jqRoot + "\n"
				p.Publisher.writeRunnerFile = func(file *os.File, data string) (int, error) {
					if data == suffix[1] {
						other, err := os.OpenFile(paths[1], os.O_WRONLY|os.O_APPEND, 0)
						if err != nil {
							t.Fatal(err)
						}
						_, err = other.WriteString("/independent/bin\n")
						if err := errors.Join(err, other.Close()); err != nil {
							t.Fatal(err)
						}
						return 0, errors.New("fixture PATH failure")
					}
					return file.WriteString(data)
				}
				want[1] += "/independent/bin\n"
			} else {
				want[1] += suffix[1]
			}
			summary, err := e.Execute(request)
			if fail {
				if err != nil || summary.Failures == 0 || !slices.Equal(summary.Published, []string{"jq"}) || !slices.Equal(*downloads, []string{"/jq", "/node"}) {
					t.Fatalf("later failure advanced work: %v %#v downloads %v stderr %s", err, summary, *downloads, e.Stderr)
				}
				for _, diagnostic := range []string{"environment: node", "append GITHUB_PATH failed", "completed channels: GITHUB_ENV", "preserving pending transaction"} {
					if !strings.Contains(e.Stderr.(*bytes.Buffer).String(), diagnostic) {
						t.Errorf("missing %q in %s", diagnostic, e.Stderr)
					}
				}
				assertRunnerHold(t, p)
			} else {
				if err != nil || summary.Failures != 0 || !slices.Equal(summary.Published, []string{"node"}) || !slices.Equal(*downloads, []string{"/node"}) {
					t.Fatalf("fresh install: %v %#v downloads %v stderr %s", err, summary, *downloads, e.Stderr)
				}
				if _, err := os.Stat(p.replacementPath("node", e.Platform)); !os.IsNotExist(err) {
					t.Fatalf("fresh install retained journal: %v", err)
				}
			}
			assertRunnerFiles(t, paths, originals, want)
		})
	}
}

func TestRunnerFilesOpenBothBeforeInstalling(t *testing.T) {
	for _, failure := range []string{"missing PATH", "same inode", "named directory", "symlink"} {
		t.Run(failure, func(t *testing.T) {
			_, e, request, downloads := runnerInstallFixture(t)
			paths, originals := fakeRunnerStep(t)
			if err := os.Remove(paths[1]); err != nil {
				t.Fatal(err)
			}
			var err error
			want := "open GITHUB_PATH"
			switch failure {
			case "same inode":
				err = os.Link(paths[0], paths[1])
				want = "must identify distinct runner files"
			case "named directory":
				err = os.Mkdir(paths[1], 0o755)
			case "symlink":
				err = os.Symlink(paths[0], paths[1])
				if err != nil && hostIsWindows() {
					t.Skipf("creating a synthetic symlink requires Windows developer privileges: %v", err)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if summary, err := e.Execute(request); err == nil || !strings.Contains(err.Error(), want) || len(*downloads) != 0 || len(summary.Probed) != 0 {
				t.Fatalf("invalid file admitted: %v %v %v", summary, err, *downloads)
			}
			if !os.SameFile(runnerFileInfo(t, paths[0]), originals[0]) || readText(t, paths[0]) != stepPrefixes[0] {
				t.Fatal("opening PATH changed the ENV file")
			}
			if failure == "missing PATH" {
				if _, err := os.Stat(paths[1]); !os.IsNotExist(err) {
					t.Fatalf("missing PATH was created: %v", err)
				}
			}
		})
	}
}

func TestRunnerFilesBlockedInitialProbeEmitsNothing(t *testing.T) {
	_, e, request, downloads := runnerInstallFixture(t)
	paths, originals := fakeRunnerStep(t)
	challengeWrite(t, filepath.Join(request.Roots["node"], "foreign"), "unowned package root")
	request.Capabilities = []string{"jq", "node"}
	summary, err := e.Execute(request)
	if err != nil || summary.Failures == 0 || len(summary.Published) != 0 || len(*downloads) != 0 {
		t.Fatalf("blocked selection was not stopped: %v %#v downloads %v stderr %s", err, summary, *downloads, e.Stderr)
	}
	assertRunnerFiles(t, paths, originals, stepPrefixes)
	if got := readText(t, filepath.Join(request.Roots["node"], "foreign")); got != "unowned package root" {
		t.Fatal("blocked selection changed the unowned root")
	}
}

func TestRunnerFilesRejectRotatedNamesBeforeAppending(t *testing.T) {
	p, e, request, _ := runnerInstallFixture(t)
	paths, originals := fakeRunnerStep(t)
	rotated := paths[1] + ".old"
	p.Publisher.beforeCommit = func(string, string, int) error {
		if err := os.Rename(paths[1], rotated); err != nil {
			t.Fatal(err)
		}
		challengeWrite(t, paths[1], "/replacement/bin\n")
		return nil
	}
	summary, err := e.Execute(request)
	if err != nil || summary.Failures == 0 || len(summary.Published) != 0 || !strings.Contains(e.Stderr.(*bytes.Buffer).String(), "runner command files untouched during pre-append check: GITHUB_PATH") {
		t.Fatalf("rotation accepted: %v %#v stderr %s", err, summary, e.Stderr)
	}
	assertRunnerFiles(t, actionsPaths{paths[0], rotated}, originals, stepPrefixes)
	if readText(t, paths[1]) != "/replacement/bin\n" {
		t.Fatal("runner wrote to the newly named PATH file")
	}
}

func TestRunnerFilesValidateBothSuffixesBeforeAppending(t *testing.T) {
	p, _, request, _ := runnerInstallFixture(t)
	paths, originals := fakeRunnerStep(t)
	end, err := p.BeginInstall(request)
	if err != nil {
		t.Fatal(err)
	}
	err = p.Publisher.Publish(PublicationRequest{
		Owner: "node", Variables: [][2]string{{"NPM_CONFIG_PREFIX", "/valid"}}, PathEntries: []string{"/one\n/two"},
	})
	if endErr := end(); endErr != nil {
		t.Fatal(endErr)
	}
	if err == nil || !strings.Contains(err.Error(), "invalid GITHUB_PATH record") {
		t.Fatalf("invalid PATH suffix accepted: %v", err)
	}
	assertRunnerFiles(t, paths, originals, stepPrefixes)
}

func TestRunnerFilesPendingStateFollowsDelivery(t *testing.T) {
	for _, failure := range []string{"private commit", "first write zero", "short ENV", "durable commit"} {
		t.Run(failure, func(t *testing.T) {
			p, e, request, _ := runnerInstallFixture(t)
			paths, originals := fakeRunnerStep(t)
			suffix := nodeRunnerSuffix(p, request.Roots["node"])
			want := stepPrefixes
			journalDir := filepath.Dir(p.replacementPath("node", e.Platform))
			var diagnostic string
			switch failure {
			case "private commit":
				p.Publisher.beforeCommit = func(string, string, int) error { return errors.New("fixture private commit failure") }
				diagnostic = "fixture private commit failure"
			case "first write zero":
				p.Publisher.writeRunnerFile = func(*os.File, string) (int, error) { return 0, errors.New("fixture zero write") }
				diagnostic = "append GITHUB_ENV (runner command files untouched)"
			case "short ENV":
				p.Publisher.writeRunnerFile = func(f *os.File, data string) (int, error) { return f.WriteString(data[:3]) }
				want[0] += suffix[0][:3]
				diagnostic = "append GITHUB_ENV failed after writing 3 of"
			case "durable commit":
				p.Publisher.writeRunnerFile = func(file *os.File, data string) (int, error) {
					n, err := file.WriteString(data)
					if data == suffix[1] {
						if err := os.Rename(journalDir, journalDir+".saved"); err != nil {
							t.Fatal(err)
						}
						challengeWrite(t, journalDir, "temporarily unavailable journal directory")
					}
					return n, err
				}
				want[0] += suffix[0]
				want[1] += suffix[1]
				diagnostic = "commit package publication after all requested runner appends completed"
			}
			summary, err := e.Execute(request)
			stderr := e.Stderr.(*bytes.Buffer).String()
			if err != nil || summary.Failures == 0 || len(summary.Published) != 0 || !strings.Contains(stderr, diagnostic) || strings.Contains(stderr, "package publication durably committed") {
				t.Fatalf("failure disposition: %v %#v stderr %s", err, summary, e.Stderr)
			}
			if failure == "durable commit" {
				if err := os.Remove(journalDir); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(journalDir+".saved", journalDir); err != nil {
					t.Fatal(err)
				}
			}
			assertRunnerFiles(t, paths, originals, want)
			if want == stepPrefixes {
				for _, path := range []string{request.Roots["node"], p.replacementPath("node", e.Platform), filepath.Join(p.Layout.State, "catalogs", p.Catalog.Digest, "root-overrides-"+e.Platform+".json")} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Errorf("zero delivery left private state at %s: %v", path, err)
					}
				}
			} else {
				assertRunnerHold(t, p)
			}
		})
	}
}

func assertRunnerHold(t *testing.T, p *Production) {
	t.Helper()
	if p.pendingReplacement == nil || p.pendingReplacement.Phase != appendingRunnerFiles {
		t.Fatalf("runner failure lost pending replacement: %#v", p.pendingReplacement)
	}
	transaction := p.pendingReplacement
	var saved managedReplacement
	var authority publicationAuthority
	if err := readManagedJSON(p.replacementPath(transaction.Package, transaction.Platform), &saved, maxPublicationJournalBytes); err != nil || saved.Phase != appendingRunnerFiles || !reflect.DeepEqual(saved.Publication, transaction.Publication) {
		t.Fatalf("runner hold was not persisted: %v %#v", err, saved)
	}
	if err := readManagedJSON(p.publicationAuthorityPath(transaction), &authority, maxPublicationJournalBytes); err != nil || authority.Target != PublisherRunnerFiles || !reflect.DeepEqual(saved.Publication, authority.Publication) {
		t.Fatalf("runner hold lost corroborating authority: %v %#v", err, authority)
	}
	for _, root := range transaction.Roots {
		if info := runnerFileInfo(t, root.Active); !info.IsDir() {
			t.Errorf("active root was lost: %s", root.Active)
		}
		if root.HadPrevious && !runnerFileInfo(t, root.Previous).IsDir() {
			t.Errorf("previous root was lost: %s", root.Previous)
		}
	}
}

func assertCommittedRunnerCleanupError(t *testing.T, err error, cause string) {
	t.Helper()
	if err == nil || strings.Count(err.Error(), "durably committed") != 1 || !strings.Contains(err.Error(), "all requested runner appends completed") || !strings.Contains(err.Error(), "private cleanup failed for node") || !strings.Contains(err.Error(), cause) {
		t.Fatalf("expected one committed Node cleanup diagnostic with cause %q, got %v", cause, err)
	}
}

func TestRunnerFilesReportFailureAfterDurablePublication(t *testing.T) {
	const unlockCause = "fixture publication unlock failure"
	const cleanupCause = "publication authority changed; preserving record"
	for _, fault := range []struct {
		name            string
		unlock, cleanup bool
		failures        int
	}{
		{"publication lock release", true, false, 1},
		{"final private cleanup", false, true, 1},
		{"publication lock release and final private cleanup", true, true, 2},
	} {
		t.Run(fault.name, func(t *testing.T) {
			p, e, request := runnerReplacementFixture(t)
			paths, originals := fakeRunnerStep(t)
			root := request.Roots["node"]
			suffix := nodeRunnerSuffix(p, root)
			want := actionsRecords{stepPrefixes[0] + suffix[0], stepPrefixes[1] + suffix[1]}
			journal := p.replacementPath("node", e.Platform)
			witnessPublished := func() {
				t.Helper()
				var saved managedReplacement
				if err := readManagedJSON(journal, &saved, maxPublicationJournalBytes); err != nil || saved.Phase != "published" {
					t.Fatalf("fault reached before durable publication: phase %s, error %v", saved.Phase, err)
				}
				assertRunnerFiles(t, paths, originals, want)
			}
			commitPrefix := "replacement: node"
			var diagnostics []string
			if fault.cleanup {
				diagnostics = append(diagnostics, "replacement: node", "private cleanup failed for node", cleanupCause)
				p.replacementCheckpoint = func(point, _ string) {
					if point == "cleanup-metadata-removed" {
						witnessPublished()
						if err := os.WriteFile(p.publicationAuthorityPath(p.pendingReplacement), []byte(fixtureAuthorityEdit), 0o600); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			if fault.unlock {
				commitPrefix = "environment: node"
				diagnostics = append(diagnostics, "publication lock release failed", unlockCause)
				p.publicationLock = func(layout Layout) (func() error, error) {
					release, err := acquirePublicationLock(layout)
					if err != nil {
						return nil, err
					}
					return func() error {
						err := release()
						witnessPublished()
						return errors.Join(err, errors.New(unlockCause))
					}, nil
				}
			}
			summary, err := e.Execute(request)
			if err != nil || summary.Failures != fault.failures || !slices.Equal(summary.Installed, []string{"node"}) {
				t.Fatalf("expected %d native failures from one Node install: %v %#v stderr %s", fault.failures, err, summary, e.Stderr)
			}
			stderr := e.Stderr.(*bytes.Buffer).String()
			if strings.Count(stderr, "durably committed") != 1 || strings.Count(stderr, "all requested runner appends completed") != 1 {
				t.Errorf("install must report the committed outcome once: %s", stderr)
			}
			for _, want := range append(diagnostics, commitPrefix+" package publication durably committed") {
				if !strings.Contains(stderr, want) {
					t.Errorf("missing %q in post-commit diagnostic: %s", want, stderr)
				}
			}
			assertRunnerFiles(t, paths, originals, want)
			artifact := p.Catalog.Artifacts["node-"+e.Platform]
			if got := readText(t, filepath.Join(root, *artifact.InstalledExecutable)); got != "replacement node" {
				t.Fatalf("committed runtime lost: %q", got)
			}
			if fault.cleanup {
				var saved managedReplacement
				if err := readManagedJSON(journal, &saved, maxPublicationJournalBytes); err != nil || saved.Phase != "finished" {
					t.Fatalf("expected failure during final private cleanup: phase %s, error %v", saved.Phase, err)
				}
				beforeJournal := readText(t, journal)
				active := runnerFileInfo(t, root)
				newPaths, newOriginals := fakeRunnerStep(t)
				resumed := newTestProduction(p.Catalog, p.Layout)
				resumed.Publisher.Target = PublisherRunnerFiles
				end, err := resumed.BeginInstall(request)
				if end != nil {
					_ = end()
					t.Fatal("restart accepted the changed authority")
				}
				assertCommittedRunnerCleanupError(t, err, cleanupCause)
				if readText(t, journal) != beforeJournal || readText(t, p.publicationAuthorityPath(&saved)) != fixtureAuthorityEdit {
					t.Fatal("restart changed the finished journal or conflicting authority")
				}
				if !os.SameFile(active, runnerFileInfo(t, root)) || readText(t, filepath.Join(root, *artifact.InstalledExecutable)) != "replacement node" {
					t.Fatal("restart changed the committed runtime")
				}
				if _, err := os.Stat(saved.Roots[0].Previous); !os.IsNotExist(err) {
					t.Fatalf("previous runtime was not removed before final cleanup: %v", err)
				}
				assertRunnerFiles(t, paths, originals, want)
				assertRunnerFiles(t, newPaths, newOriginals, stepPrefixes)
			} else if _, err := os.Stat(journal); !os.IsNotExist(err) {
				t.Fatalf("ordinary cleanup did not finish after the lock release error: %v", err)
			}
		})
	}
}

func TestRunnerFilesRecoveryAcrossStepRotation(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(map[bool]string{false: "interrupted append", true: "published cleanup"}[committed], func(t *testing.T) {
			p, e, request := runnerReplacementFixture(t)
			paths, originals := fakeRunnerStep(t)
			pkg := p.Catalog.Packages["node"]
			previousInfo := runnerFileInfo(t, request.Roots["node"])
			suffix := nodeRunnerSuffix(p, request.Roots["node"])
			end, err := p.BeginInstall(request)
			if err != nil {
				t.Fatal(err)
			}
			roots, err := p.ResolveRoots([]catalog.Package{pkg}, e.Platform, request.Roots)
			if err != nil {
				t.Fatal(err)
			}
			if result := p.Install(pkg, e.Platform, nil, roots); !result.Installed {
				t.Fatalf("stage install: %#v", result)
			}
			entry := p.pendingReplacement.Roots[0]
			activeInfo := runnerFileInfo(t, entry.Active)
			if !entry.HadPrevious || os.SameFile(previousInfo, activeInfo) {
				t.Fatal("expected a real replacement of the previous managed Node root")
			}
			want := actionsRecords{stepPrefixes[0] + suffix[0], stepPrefixes[1]}
			if committed {
				want[1] += suffix[1]
				if err := p.PublishEnv(pkg, e.Platform, roots); err != nil {
					t.Fatal(err)
				}
			} else {
				p.Publisher.writeRunnerFile = func(file *os.File, data string) (int, error) {
					if _, err := file.WriteString(data); err != nil {
						t.Fatal(err)
					}
					panic("simulated interruption after ENV append")
				}
				func() {
					defer func() {
						if got := recover(); got != "simulated interruption after ENV append" {
							t.Fatalf("append was not interrupted: %v", got)
						}
					}()
					if err := p.PublishEnv(pkg, e.Platform, roots); err != nil {
						t.Fatal(err)
					}
				}()
				assertRunnerHold(t, p)
			}
			if err := end(); err != nil {
				t.Fatal(err)
			}
			newPaths, newOriginals := fakeRunnerStep(t)
			resumed := newTestProduction(p.Catalog, p.Layout)
			resumed.Publisher.Target = PublisherRunnerFiles
			if committed {
				authority := p.publicationAuthorityPath(p.pendingReplacement)
				body := readText(t, authority)
				journal := p.replacementPath("node", e.Platform)
				beforeJournal := readText(t, journal)
				if err := os.WriteFile(authority, []byte(fixtureAuthorityEdit), 0o600); err != nil {
					t.Fatal(err)
				}
				if end, err := resumed.BeginInstall(request); end == nil {
					assertCommittedRunnerCleanupError(t, err, "publication recovery authority unavailable; preserving transaction: unsupported managed state")
					if _, ok := errors.AsType[*json.SyntaxError](err); !ok {
						t.Errorf("restart diagnostic lost the native authority parse error: %v", err)
					}
				} else {
					_ = end()
					t.Fatal("published cleanup accepted invalid authority")
				}
				if readText(t, journal) != beforeJournal || readText(t, authority) != fixtureAuthorityEdit || !os.SameFile(previousInfo, runnerFileInfo(t, entry.Previous)) || !os.SameFile(activeInfo, runnerFileInfo(t, entry.Active)) {
					t.Fatal("failed published cleanup changed journal, authority or roots")
				}
				assertRunnerFiles(t, paths, originals, want)
				assertRunnerFiles(t, newPaths, newOriginals, stepPrefixes)
				if err := os.WriteFile(authority, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			end, err = resumed.BeginInstall(request)
			if committed {
				if err != nil {
					t.Fatal(err)
				}
				if err := end(); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(resumed.replacementPath("node", e.Platform)); !os.IsNotExist(err) {
					t.Fatalf("published journal survived cleanup: %v", err)
				}
				if _, err := os.Stat(entry.Previous); !os.IsNotExist(err) {
					t.Fatalf("previous runtime survived published cleanup: %v", err)
				}
			} else {
				if end != nil || err == nil || !strings.Contains(err.Error(), "runner append delivery is unconfirmed") || strings.Contains(err.Error(), "durably committed") || !strings.Contains(err.Error(), paths[0]) || !strings.Contains(err.Error(), paths[1]) {
					t.Fatalf("rotated step accepted interrupted append: %v", err)
				}
				assertRunnerHold(t, p)
			}
			assertRunnerFiles(t, paths, originals, want)
			assertRunnerFiles(t, newPaths, newOriginals, stepPrefixes)
			if !committed {
				if err := os.Remove(newPaths[1]); err != nil {
					t.Fatal(err)
				}
				if end, err := resumed.BeginInstall(request); end != nil || err == nil || !strings.Contains(err.Error(), "runner append delivery is unconfirmed") || strings.Contains(err.Error(), "durably committed") {
					t.Fatalf("missing new PATH hid pending recovery: %v", err)
				}
				if _, err := os.Stat(newPaths[1]); !os.IsNotExist(err) {
					t.Fatalf("recovery created a later step file: %v", err)
				}
				executable := *p.Catalog.Artifacts["node-"+e.Platform].InstalledExecutable
				for _, retained := range []struct {
					path string
					info os.FileInfo
					body string
				}{{entry.Previous, previousInfo, "disposable node"}, {entry.Active, activeInfo, "replacement node"}} {
					if !os.SameFile(retained.info, runnerFileInfo(t, retained.path)) || readText(t, filepath.Join(retained.path, executable)) != retained.body {
						t.Errorf("recovery changed retained root %s", retained.path)
					}
					if err := verifyOwnedRoot(retained.path, pkg.ID, entry.Unit, e.Platform); err != nil {
						t.Errorf("recovery changed the owned inventory of %s: %v", retained.path, err)
					}
				}
				assertRunnerFiles(t, paths, originals, want)
			}
		})
	}
}

func TestRunnerFilesFinishedRollbackRetainsNativeCleanupError(t *testing.T) {
	p, e, request, _ := runnerInstallFixture(t)
	paths, originals := fakeRunnerStep(t)
	p.Publisher.beforeCommit = func(string, string, int) error { return errors.New("fixture private commit failure") }
	p.replacementCheckpoint = func(point, _ string) {
		if point == "rollback-root-restored" {
			if err := os.WriteFile(p.publicationAuthorityPath(p.pendingReplacement), []byte(fixtureAuthorityEdit), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	const cause = "publication authority changed; preserving record"
	summary, err := e.Execute(request)
	stderr := e.Stderr.(*bytes.Buffer).String()
	if err != nil || summary.Failures != 2 || !strings.Contains(stderr, "fixture private commit failure") || !strings.Contains(stderr, cause) || strings.Contains(stderr, "durably committed") {
		t.Fatalf("rollback must report the native cause without claiming commitment: %v %#v stderr %s", err, summary, stderr)
	}
	journal := p.replacementPath("node", e.Platform)
	var saved managedReplacement
	if err := readManagedJSON(journal, &saved, maxPublicationJournalBytes); err != nil || saved.Phase != "finished" || saved.Publication == nil || saved.Publication.RunnerFiles == nil || len(saved.Roots) != 1 || saved.Roots[0].HadPrevious || saved.Roots[0].Rollback != "restored" {
		t.Fatalf("expected a finished fresh-install rollback with runner intent: %v %#v", err, saved)
	}
	beforeJournal := readText(t, journal)
	newPaths, newOriginals := fakeRunnerStep(t)
	resumed := newTestProduction(p.Catalog, p.Layout)
	resumed.Publisher.Target = PublisherRunnerFiles
	if end, err := resumed.BeginInstall(request); end != nil || err == nil || err.Error() != cause {
		t.Fatalf("restart must report only the rollback cleanup cause: %v", err)
	}
	if readText(t, journal) != beforeJournal || readText(t, p.publicationAuthorityPath(&saved)) != fixtureAuthorityEdit {
		t.Fatal("restart changed the finished rollback journal or conflicting authority")
	}
	if _, err := os.Stat(saved.Roots[0].Active); !os.IsNotExist(err) {
		t.Fatalf("rollback left an active runtime: %v", err)
	}
	assertRunnerFiles(t, paths, originals, stepPrefixes)
	assertRunnerFiles(t, newPaths, newOriginals, stepPrefixes)
}
