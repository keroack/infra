package catalog

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestFrozenFlutterFreshInstallLoadsOnlyExactOriginal(t *testing.T) {
	path := "testdata/frozen_flutter_catalog.json"
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := LoadForFrozenFlutterFreshInstall(path)
	if err != nil {
		t.Fatalf("exact frozen catalogue refused: %v", err)
	}
	if cat.Schema != 4 || cat.CommandRestriction != CommandsFrozenFlutterFreshOnly || cat.Digest != FrozenFlutterCatalogDigest || cat.Artifacts["flutter-linux-x64"].Size != nil {
		t.Fatal("frozen schema, digest or size changed")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(original, after) {
		t.Fatal("raw catalogue changed")
	}
	if _, err := Load(path); err == nil {
		t.Fatal("ordinary loader accepted frozen schema4")
	}
	repair, err := LoadForExtractionMetadataRepair(path)
	if err != nil || repair.CommandRestriction != CommandsExtractionRepairOnly || repair.Digest != cat.Digest {
		t.Fatalf("original repair loading changed: %v", err)
	}
	var document any
	if err := json.Unmarshal(original, &document); err != nil {
		t.Fatal(err)
	}
	reencoded, _ := json.Marshal(document)
	for name, body := range map[string][]byte{
		"changed":    bytes.Replace(original, []byte("3.47.4"), []byte("3.47.5"), 1),
		"reencoded":  append(reencoded, '\n'),
		"whitespace": append([]byte(" "), original...),
		"malformed":  []byte("{\n"),
		"duplicate":  bytes.Replace(original, []byte(`"schema": 4`), []byte(`"schema": 4, "schema": 4`), 1),
		"oversize":   append(bytes.Repeat([]byte(" "), 2*1024*1024), '\n'),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "altered catalogue.json")
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadForFrozenFlutterFreshInstall(path); err == nil {
				t.Fatal("non-original catalogue accepted")
			}
		})
	}
	other, _ := writeExtractionRepairCatalog(t, extractionRepairCatalog(t))
	for _, path := range []string{other, repoCatalogPath(t)} {
		if _, err := LoadForFrozenFlutterFreshInstall(path); err == nil {
			t.Fatalf("other catalogue accepted: %s", path)
		}
	}
	link := filepath.Join(t.TempDir(), "catalogue link.json")
	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(absolute, link); err != nil {
		t.Skip("symlinks unavailable")
	}
	if _, err := LoadForFrozenFlutterFreshInstall(link); err == nil {
		t.Fatal("followed catalogue symlink")
	}
	if _, err := LoadForFrozenFlutterFreshInstall(t.TempDir()); err == nil {
		t.Fatal("accepted directory catalogue")
	}
}
