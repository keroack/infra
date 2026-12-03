//go:build !windows

package strategy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestArchiveExtractionConfinesLinks(t *testing.T) {
	for _, testcase := range []struct {
		name    string
		entries []*tar.Header
		subroot *string
	}{
		{"ancestor chain", []*tar.Header{
			{Name: "go/a", Typeflag: tar.TypeSymlink, Linkname: "..", Mode: 0o777},
			{Name: "go/a/b", Typeflag: tar.TypeSymlink, Linkname: "..", Mode: 0o777},
			{Name: "go/a/b/escaped-user-file", Typeflag: tar.TypeReg, Size: 8, Mode: 0o644},
		}, nil},
		{"publication link", []*tar.Header{
			{Name: "go/outside", Typeflag: tar.TypeSymlink, Linkname: "../escaped-user-file", Mode: 0o777},
		}, nil},
		{"subroot ancestor", []*tar.Header{
			{Name: "go/real/bin/", Typeflag: tar.TypeDir, Mode: 0o755},
			{Name: "go/alias", Typeflag: tar.TypeSymlink, Linkname: "real", Mode: 0o777},
			{Name: "go/real/bin/tool", Typeflag: tar.TypeReg, Size: 8, Mode: 0o644},
		}, ptr("alias/bin")},
	} {
		t.Run(testcase.name, func(t *testing.T) {
			base := t.TempDir()
			var body bytes.Buffer
			gz := gzip.NewWriter(&body)
			tw := tar.NewWriter(gz)
			for _, header := range testcase.entries {
				if err := tw.WriteHeader(header); err != nil {
					t.Fatal(err)
				}
				if header.Typeflag == tar.TypeReg {
					if _, err := tw.Write([]byte("injected")); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := tw.Close(); err != nil {
				t.Fatal(err)
			}
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(base, "input.tar.gz")
			if err := os.WriteFile(archive, body.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			destination := filepath.Join(base, "destination")
			installErr := extractArchive(archive, "tar-gz", destination, "go", "implicit", testcase.subroot, true, false)
			if got, err := os.ReadFile(filepath.Join(base, "escaped-user-file")); !os.IsNotExist(err) {
				t.Fatalf("archive escaped private staging: bytes=%q read=%v extraction=%v", got, err, installErr)
			}
			if installErr == nil {
				t.Fatal("unsafe archive was accepted")
			}
			if _, err := os.Lstat(destination); !os.IsNotExist(err) {
				t.Fatalf("rejected archive published a destination: %v", err)
			}
		})
	}
}

func TestArchivePublishesSymlinkAfterItsTarget(t *testing.T) {
	base := t.TempDir()
	selected, destination := filepath.Join(base, "selected"), filepath.Join(base, "destination")
	for _, directory := range []string{selected, destination} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(selected, "COPYING"), []byte("license contents"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("COPYING", filepath.Join(selected, "LICENSE")); err != nil {
		t.Fatal(err)
	}
	if err := publishArchiveEntries(selected, destination, []string{"COPYING", "LICENSE"}, false); err != nil {
		t.Fatal(err)
	}
	link, err := os.Readlink(filepath.Join(destination, "LICENSE"))
	if err != nil || link != "COPYING" {
		t.Fatalf("symlink changed: %q, %v", link, err)
	}
	body, err := os.ReadFile(filepath.Join(destination, "LICENSE"))
	if err != nil || string(body) != "license contents" {
		t.Fatalf("published symlink is broken: %q, %v", body, err)
	}
}

func TestArchiveExtractionPreservesContainedLinks(t *testing.T) {
	base := t.TempDir()
	var body bytes.Buffer
	gz := gzip.NewWriter(&body)
	tw := tar.NewWriter(gz)
	for _, header := range []*tar.Header{
		{Name: "go/lib/tool", Typeflag: tar.TypeReg, Size: 8, Mode: 0o755},
		{Name: "go/bin/tool", Typeflag: tar.TypeSymlink, Linkname: "../lib/tool", Mode: 0o777},
		{Name: "go/bin/alias", Typeflag: tar.TypeSymlink, Linkname: "tool", Mode: 0o777},
		{Name: "go/bin/dangling", Typeflag: tar.TypeSymlink, Linkname: "../future", Mode: 0o777},
		{Name: "go/bin/hardlink", Typeflag: tar.TypeLink, Linkname: "go/lib/tool", Mode: 0o755},
	} {
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte("contents")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(base, "input.tar.gz")
	if err := os.WriteFile(archive, body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(base, "destination")
	if err := extractArchive(archive, "tar-gz", destination, "go", "implicit", nil, true, false); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tool", "alias", "hardlink"} {
		if contents, err := os.ReadFile(filepath.Join(destination, "bin", name)); err != nil || string(contents) != "contents" {
			t.Fatalf("contained link %s changed: %q %v", name, contents, err)
		}
	}
	if target, err := os.Readlink(filepath.Join(destination, "bin", "dangling")); err != nil || target != "../future" {
		t.Fatalf("contained dangling link changed: %q %v", target, err)
	}
	original, err := os.Stat(filepath.Join(destination, "lib", "tool"))
	if err != nil {
		t.Fatal(err)
	}
	linked, err := os.Stat(filepath.Join(destination, "bin", "hardlink"))
	if err != nil || !os.SameFile(original, linked) {
		t.Fatalf("hardlink identity changed: %v", err)
	}
}
