package strategy

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/ulikunitz/xz"
)

func metadataArchive(t *testing.T, format string, reverse bool) ([]byte, map[string]time.Time) {
	t.Helper()
	stamp := time.Unix(1789158980, 123456789).UTC()
	if format == "zip" {
		stamp = stamp.Truncate(time.Second)
	}
	names := []string{"bin/cache/tool snapshot", "packages/flutter_tools/pubspec.lock", "packages/flutter_tools/pubspec.yaml"}
	times := map[string]time.Time{names[0]: stamp, names[1]: stamp.Add(-24 * time.Second), names[2]: stamp.Add(-221 * time.Second)}
	if reverse {
		names[0], names[2] = names[2], names[0]
	}
	var data bytes.Buffer
	if format == "zip" {
		writer := zip.NewWriter(&data)
		for _, name := range names {
			header := &zip.FileHeader{Name: "sdk/" + name, Method: zip.Store, Modified: times[name]}
			header.SetMode(0o755)
			file, err := writer.CreateHeader(header)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(file, name); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		var compressed io.WriteCloser
		var err error
		if format == "tar-xz" {
			compressed, err = xz.NewWriter(&data)
		} else {
			compressed = gzip.NewWriter(&data)
		}
		if err != nil {
			t.Fatal(err)
		}
		writer := tar.NewWriter(compressed)
		for _, name := range names {
			if err := writer.WriteHeader(&tar.Header{Name: "sdk/" + name, Mode: 0o755, Size: int64(len(name)), ModTime: times[name], Format: tar.FormatPAX}); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(writer, name); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if err := compressed.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return data.Bytes(), times
}

func metadataRepairFixture(t *testing.T, format, packageID string) (*Production, *engine.Engine, engine.Request, string, map[string]time.Time) {
	t.Helper()
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	p := newTestProduction(cat, testLayout(t))
	payload, times := metadataArchive(t, format, false)
	pkg := cat.Packages[packageID]
	pkg.Probe = catalog.Probe{Kind: catalog.ProbeFileIdentity, Executable: "bin/cache/tool snapshot"}
	pkg.Dependencies = nil
	pkg.Requirements[hostPlatform()] = catalog.Requirement{Privilege: "none"}
	cat.Packages[pkg.ID] = pkg
	artifactID := packageID + "-" + hostPlatform()
	artifact := catalog.Artifact{ID: artifactID, Version: *pkg.Pin, Platform: hostPlatform(), Architecture: cat.Platforms[hostPlatform()].Architecture, Kind: "archive", URL: "https://must-not-contact.invalid/sdk", SHA256: sha256Hex(payload), Archive: &format, ArchiveRootName: ptr("sdk"), ArchiveRootMode: ptr("implicit"), InstalledExecutable: ptr("bin/cache/tool snapshot")}
	cat.Artifacts[artifactID] = artifact
	if err := os.MkdirAll(p.Layout.Cache, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Layout.Cache, archiveCacheFileName(artifact)), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	p.HTTP = &http.Client{Transport: challengeTransport(func(*http.Request) (*http.Response, error) {
		t.Error("repair attempted network acquisition")
		return nil, fmt.Errorf("network disabled")
	})}
	p.Run = func(string, []string, []string) (CommandResult, error) {
		t.Error("repair launched a command")
		return CommandResult{}, fmt.Errorf("no process allowed")
	}
	root := filepath.Join(p.Layout.Packages, packageID)
	request := engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackage, Selection: packageID, Roots: map[string]string{packageID: root}}
	e := &engine.Engine{Catalog: cat, Platform: hostPlatform(), Runtime: p, Stderr: &bytes.Buffer{}}
	if result, err := e.Execute(request); err != nil || result.Failures != 0 {
		t.Fatalf("synthetic fixture install: %#v %v %s", result, err, e.Stderr)
	}
	// Reproduce the old extraction-order defect without changing payload bytes or ownership.
	for name := range times {
		stamp := time.Unix(1790000000, 0)
		if name == "packages/flutter_tools/pubspec.yaml" {
			stamp = stamp.Add(time.Second)
		}
		if err := os.Chtimes(filepath.Join(root, name), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	request.RepairExtractionMetadata = true
	return p, e, request, root, times
}

func TestExtractionMetadataRepairUsesVerifiedCacheAndPublication(t *testing.T) {
	for _, format := range []string{"tar-gz", "tar-xz", "zip"} {
		t.Run(format, func(t *testing.T) {
			p, e, request, root, times := metadataRepairFixture(t, format, "go")
			before, err := ownershipSnapshot(root)
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := os.ReadFile(p.packageReceiptPath(root, "go"))
			if err != nil {
				t.Fatal(err)
			}
			ordinary := request
			ordinary.RepairExtractionMetadata = false
			if result, err := e.Execute(ordinary); err != nil || result.Failures != 0 || len(result.Installed) != 0 {
				t.Fatalf("ordinary install: %#v %v", result, err)
			}
			info, err := os.Stat(filepath.Join(root, "packages/flutter_tools/pubspec.yaml"))
			if err != nil || info.ModTime().Equal(times["packages/flutter_tools/pubspec.yaml"]) {
				t.Fatal("ordinary ready install repaired metadata")
			}
			result, err := e.Execute(request)
			if err != nil || result.Failures != 0 || !reflect.DeepEqual(result.Installed, []string{"go"}) {
				t.Fatalf("cached repair: %#v %v %s", result, err, e.Stderr)
			}
			for name, want := range times {
				info, err := os.Stat(filepath.Join(root, name))
				if err != nil || !info.ModTime().Equal(want) {
					t.Errorf("%s metadata=%v %v, want %v", name, info, err, want)
				}
			}
			after, err := ownershipSnapshot(root)
			payloadOnly := func(files []ownedFile) []ownedFile {
				return slices.DeleteFunc(files, func(file ownedFile) bool { return file.Path == replacementMarker })
			}
			if err != nil || !reflect.DeepEqual(payloadOnly(before), payloadOnly(after)) {
				t.Fatalf("repair changed bytes/modes: %v", err)
			}
			afterReceipt, err := os.ReadFile(p.packageReceiptPath(root, "go"))
			if err != nil || !bytes.Equal(receipt, afterReceipt) {
				t.Fatal("repair changed receipt identity")
			}
			if _, err := os.Stat(p.replacementPath("go", hostPlatform())); !os.IsNotExist(err) {
				t.Fatalf("transaction retained: %v", err)
			}
		})
	}
}

func TestExtractionMetadataRepairRuntimeWithLegacyCatalogue(t *testing.T) {
	p, e, request, root, times := metadataRepairFixture(t, "tar-xz", "go")
	body, err := os.ReadFile("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	document["schema"] = 4
	delete(document, "actions")
	delete(document, "apt_snapshot_lag")
	for section, replacement := range map[string]any{"packages": p.Catalog.Packages["go"], "artifacts": p.Catalog.Artifacts["go-"+hostPlatform()]} {
		body, err := json.Marshal(replacement)
		if err != nil {
			t.Fatal(err)
		}
		var row map[string]any
		if err := json.Unmarshal(body, &row); err != nil {
			t.Fatal(err)
		}
		for index, entry := range document[section].([]any) {
			if entry.(map[string]any)["id"] == row["id"] {
				document[section].([]any)[index] = row
			}
		}
		for _, entry := range document[section].([]any) {
			delete(entry.(map[string]any), "upstream")
		}
	}
	body, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	path := filepath.Join(t.TempDir(), "original catalogue.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.LoadForExtractionMetadataRepair(path)
	if err != nil {
		t.Fatal(err)
	}
	if cat.Digest != sha256Hex(body) {
		t.Fatal("legacy digest changed")
	}
	p.Catalog, e.Catalog = cat, cat
	result, err := e.Execute(request)
	if err != nil || result.Failures != 0 {
		t.Fatalf("legacy cache-only runtime repair failed: %#v %v %s", result, err, e.Stderr)
	}
	for name, want := range times {
		info, err := os.Stat(filepath.Join(root, name))
		if err != nil || !info.ModTime().Equal(want) {
			t.Fatalf("legacy member mtime %s: %v %v", name, info, err)
		}
	}
}

func TestExtractionMetadataRepairPreservesRefusedRoot(t *testing.T) {
	for _, conflict := range []string{"missing-cache", "corrupt-cache", "content", "mode", "owned-content-conflict", "owned-mode-conflict", "foreign", "receipt", "owner", "root", "link", "publication"} {
		t.Run(conflict, func(t *testing.T) {
			p, e, request, root, _ := metadataRepairFixture(t, "tar-gz", "go")
			artifact := p.Catalog.Artifacts["go-"+hostPlatform()]
			switch conflict {
			case "missing-cache":
				if err := os.Remove(filepath.Join(p.Layout.Cache, archiveCacheFileName(artifact))); err != nil {
					t.Fatal(err)
				}
			case "corrupt-cache":
				if err := os.WriteFile(filepath.Join(p.Layout.Cache, archiveCacheFileName(artifact)), []byte("corrupt"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "content":
				if err := os.WriteFile(filepath.Join(root, "packages/flutter_tools/pubspec.lock"), []byte("independently edited lock"), 0o755); err != nil {
					t.Fatal(err)
				}
			case "mode":
				if err := os.Chmod(filepath.Join(root, "packages/flutter_tools/pubspec.yaml"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "owned-content-conflict", "owned-mode-conflict":
				if conflict == "owned-content-conflict" {
					challengeWrite(t, filepath.Join(root, "packages/flutter_tools/pubspec.lock"), "conflicts with verified archive")
				} else if err := os.Chmod(filepath.Join(root, "packages/flutter_tools/pubspec.lock"), 0o600); err != nil {
					t.Fatal(err)
				}
				owner, err := readOwner(root, "go", "go", hostPlatform())
				if err != nil {
					t.Fatal(err)
				}
				// A self-consistent ownership inventory is insufficient: supply must agree too.
				owner.Files, err = ownershipSnapshot(root)
				if err != nil {
					t.Fatal(err)
				}
				body, err := json.Marshal(owner)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, managedOwnerFile), append(body, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := verifyOwnedRoot(root, "go", "go", hostPlatform()); err != nil {
					t.Fatal(err)
				}
			case "foreign":
				challengeWrite(t, filepath.Join(root, "valuable user file"), "preserve")
			case "receipt":
				challengeWrite(t, p.packageReceiptPath(root, "go"), "independent receipt")
			case "owner":
				if err := os.Remove(filepath.Join(root, managedOwnerFile)); err != nil {
					t.Fatal(err)
				}
			case "root":
				request.Roots["go"] = root + "-different"
			case "link":
				if err := os.Remove(filepath.Join(root, "packages/flutter_tools/pubspec.yaml")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("packages/flutter_tools/pubspec.lock", filepath.Join(root, "packages/flutter_tools/pubspec.yaml")); err != nil {
					t.Fatal(err)
				}
			case "publication":
				blocker := filepath.Join(p.Layout.Home, "blocked profile")
				if err := os.Mkdir(blocker, 0o700); err != nil {
					t.Fatal(err)
				}
				p.Publisher.Layout.Profiles = []ShellProfile{{Path: blocker, Shell: ShellPOSIX}}
			}
			before := environmentTreeSnapshot(t, root)
			bytesBefore, err := ownershipSnapshot(root)
			if err != nil {
				t.Fatal(err)
			}
			result, err := e.Execute(request)
			if err == nil && result.Failures == 0 {
				t.Fatalf("accepted %s: %#v", conflict, result)
			}
			if after := environmentTreeSnapshot(t, root); !reflect.DeepEqual(before, after) {
				t.Fatalf("refused %s changed active metadata", conflict)
			}
			bytesAfter, err := ownershipSnapshot(root)
			if err != nil || !reflect.DeepEqual(bytesBefore, bytesAfter) {
				t.Fatalf("refused %s changed active bytes: %v", conflict, err)
			}
		})
	}
}

func TestExtractionMetadataRepairKeepsGeneratedCacheProtections(t *testing.T) {
	for _, conflict := range []string{"", "seed-content", "seed-mode", "new-link"} {
		t.Run(conflict, func(t *testing.T) {
			p, e, request, root, times := metadataRepairFixture(t, "tar-gz", "flutter")
			configuration := filepath.Join(root, "packages/flutter_tools/.dart_tool/package_config.json")
			challengeWrite(t, configuration, "synthetic generated configuration")
			switch conflict {
			case "seed-content":
				challengeWrite(t, filepath.Join(root, "bin/cache/tool snapshot"), "different snapshot")
			case "seed-mode":
				if err := os.Chmod(filepath.Join(root, "bin/cache/tool snapshot"), 0o700); err != nil {
					t.Fatal(err)
				}
			case "new-link":
				if err := os.Symlink("tool snapshot", filepath.Join(root, "bin/cache/new link")); err != nil {
					t.Fatal(err)
				}
			}
			before := environmentTreeSnapshot(t, root)
			result, err := e.Execute(request)
			if conflict != "" {
				if err == nil && result.Failures == 0 {
					t.Fatalf("accepted cache conflict %s", conflict)
				}
				if !reflect.DeepEqual(before, environmentTreeSnapshot(t, root)) {
					t.Fatal("refusal mutated active cache")
				}
				return
			}
			if err != nil || result.Failures != 0 {
				t.Fatalf("declared tool state blocked repair: %#v %v %s", result, err, e.Stderr)
			}
			if _, err := os.Stat(configuration); !os.IsNotExist(err) {
				t.Fatalf("replacement retained disposable package configuration: %v", err)
			}
			for name, want := range times {
				info, err := os.Stat(filepath.Join(root, name))
				if err != nil || !info.ModTime().Equal(want) {
					t.Fatalf("seed metadata %s: %v %v", name, info, err)
				}
			}
			artifact := p.Catalog.Artifacts["flutter-"+hostPlatform()]
			cached, err := os.ReadFile(filepath.Join(p.Layout.Cache, archiveCacheFileName(artifact)))
			if err != nil || sha256Hex(cached) != artifact.SHA256 {
				t.Fatal("repair changed original cached artifact bytes")
			}
		})
	}
}

func TestExtractionMetadataRepairDoesNotInstallHostPrerequisites(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux archive prerequisites")
	}
	p, e, request, root, _ := metadataRepairFixture(t, "tar-gz", "go")
	pkg := p.Catalog.Packages["go"]
	binding := pkg.PlatformBindings[hostPlatform()]
	binding.InstallIDs = []string{"synthetic-runtime"}
	pkg.PlatformBindings[hostPlatform()] = binding
	p.Catalog.Packages[pkg.ID] = pkg
	owner, err := readOwner(root, pkg.ID, "go", hostPlatform())
	if err != nil {
		t.Fatal(err)
	}
	owner.Identity = desiredManagedIdentity(p, pkg, hostPlatform())
	body, err := ownerBody(owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, managedOwnerFile), body, 0o644); err != nil {
		t.Fatal(err)
	}
	p.LookPath = func(name string) (string, error) { return "/fake/" + name, nil }
	p.RunProbe = func(_ context.Context, _ string, _ []string) (CommandResult, error) {
		// Prerequisite installation is forbidden even if host state drifts during staging.
		incomplete, err := filepath.Glob(root + ".stage-*/.keroack-incomplete-go")
		if err != nil {
			return CommandResult{}, err
		}
		if len(incomplete) != 0 {
			return CommandResult{ExitCode: 1}, nil
		}
		return CommandResult{Stdout: "ii "}, nil
	}
	result, err := e.Execute(request)
	if err != nil || result.Failures != 0 {
		t.Fatalf("repair attempted host installation: %#v %v %s", result, err, e.Stderr)
	}
}

type metadataReadFunc func([]byte) (int, error)

func (read metadataReadFunc) Read(buffer []byte) (int, error) { return read(buffer) }

func TestArchiveExtractionPropagatesMetadataFailure(t *testing.T) {
	var data bytes.Buffer
	writer := tar.NewWriter(&data)
	if err := writer.WriteHeader(&tar.Header{Name: "sdk/tool", Mode: 0o755, Size: 1, ModTime: time.Unix(1789158980, 0)}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	archive := filepath.Join(base, "archive")
	if err := os.WriteFile(archive, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	opener := func(source io.Reader) (io.ReadCloser, error) {
		return io.NopCloser(metadataReadFunc(func(buffer []byte) (int, error) {
			if _, err := root.Lstat("sdk/tool"); err == nil {
				if err := root.Remove("sdk/tool"); err != nil {
					return 0, err
				}
			}
			return source.Read(buffer)
		})), nil
	}
	if err := extractTarFile(file, root, "sdk", "implicit", opener); !os.IsNotExist(err) {
		t.Fatalf("metadata failure was ignored: %v", err)
	}
}

func TestArchiveExtractionPreservesRegularFileMetadata(t *testing.T) {
	for _, format := range []string{"tar-gz", "tar-xz", "zip"} {
		for _, reverse := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reverse=%t", format, reverse), func(t *testing.T) {
				payload, times := metadataArchive(t, format, reverse)
				base := t.TempDir()
				archive, destination := filepath.Join(base, "source archive"), filepath.Join(base, "installed root")
				if err := os.WriteFile(archive, payload, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := extractArchive(archive, format, destination, "sdk", "implicit", nil, true, false); err != nil {
					t.Fatal(err)
				}
				for name, want := range times {
					info, err := os.Stat(filepath.Join(destination, name))
					if err != nil {
						t.Fatal(err)
					}
					if !info.ModTime().Equal(want) {
						t.Errorf("%s mtime=%s, want archive mtime=%s", name, info.ModTime(), want)
					}
				}
			})
		}
	}
}

func TestArchiveExtractionPreservesZipDOSTimestamp(t *testing.T) {
	want := time.Date(2020, 1, 2, 3, 4, 6, 0, time.UTC)
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	header := &zip.FileHeader{Name: "sdk/path with spaces"}
	header.SetMode(0o644)
	header.SetModTime(want)
	header.Modified = time.Time{} // DOS date/time only: two-second precision, no extended field.
	member, err := writer.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(member, "bytes"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	archive, destination := filepath.Join(base, "archive"), filepath.Join(base, "root")
	if err := os.WriteFile(archive, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := extractArchive(archive, "zip", destination, "sdk", "implicit", nil, true, false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(destination, "path with spaces"))
	if err != nil || !info.ModTime().Equal(want) {
		t.Fatalf("DOS mtime=%v %v, want %v", info, err, want)
	}
}
