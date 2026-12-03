package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/project"
)

// project artifacts finds each artifact in the engine's download cache: by default the one beneath
// the default root, else the one KEROACK_DOWNLOAD_CACHE names.
func TestProjectArtifactsLieInTheEnginesDownloadCache(t *testing.T) {
	home := configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	body := []byte("jar bytes")
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".keroack"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := "[project]\nschema = 1\nid = \"demo\"\nname = \"demo\"\n" +
		"[[artifacts]]\nname = \"tool.jar\"\nurl = \"https://example.invalid/tool.jar\"\nsha256 = \"" + digest + "\"\nsize = 9\n"
	if err := os.WriteFile(filepath.Join(root, ".keroack", "project.toml"), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ named, downloads string }{
		{"", filepath.Join(home, "cache", "keroack", "infra")},
		{filepath.Join(home, "named"), filepath.Join(home, "named")},
	} {
		t.Setenv("KEROACK_DOWNLOAD_CACHE", test.named)
		path := filepath.Join(test.downloads, "tool.jar-"+digest)
		if err := os.MkdirAll(test.downloads, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
		if code, out, errText := run(t, options, "project", "artifacts", "--root", root, "--offline"); code != 0 || out != "tool.jar\t"+path+"\n" {
			t.Errorf("with KEROACK_DOWNLOAD_CACHE %q: %d %q %s", test.named, code, out, errText)
		}
	}
}

func TestArtifactsAreFetchedOnceVerifiedAndFoundOffline(t *testing.T) {
	body := []byte("jar bytes")
	sum := sha256.Sum256(body)
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		_, _ = w.Write(body)
	}))
	defer server.Close()
	downloads := filepath.Join(t.TempDir(), "downloads")
	artifacts := []project.Artifact{{Name: "tool.jar", URL: server.URL + "/tool.jar", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}}
	path := filepath.Join(downloads, "tool.jar-"+artifacts[0].SHA256)
	if err := fetchArtifacts(&bytes.Buffer{}, artifacts, downloads, true, server.Client()); err == nil {
		t.Fatal("offline found an artifact nobody fetched")
	}
	for range 2 {
		var out bytes.Buffer
		if err := fetchArtifacts(&out, artifacts, downloads, false, server.Client()); err != nil {
			t.Fatal(err)
		}
		if out.String() != "tool.jar\t"+path+"\n" {
			t.Errorf("printed %q", out.String())
		}
	}
	if requests != 1 {
		t.Errorf("fetched %d times", requests)
	}
	if err := fetchArtifacts(&bytes.Buffer{}, artifacts, downloads, true, server.Client()); err != nil {
		t.Errorf("offline missed the fetched artifact: %v", err)
	}
	if err := os.WriteFile(path, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := fetchArtifacts(&bytes.Buffer{}, artifacts, downloads, true, server.Client()); err == nil {
		t.Error("offline accepted a file without its digest")
	}
	artifacts[0].SHA256 = strings.Repeat("0", 64)
	if err := fetchArtifacts(&bytes.Buffer{}, artifacts, downloads, false, server.Client()); err == nil {
		t.Error("a download without the declared digest was kept")
	}
}
