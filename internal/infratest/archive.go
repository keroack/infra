package infratest

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"testing"
	"time"

	"github.com/ulikunitz/xz"
)

var defaultArchiveModTime = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

// ArchiveEntry describes one member of a synthetic test archive (.tar.gz, .tar.xz, or .zip).
// Name is written verbatim without path cleaning so traversal and escape test cases work.
type ArchiveEntry struct {
	Name     string
	Body     []byte
	Content  string
	Mode     os.FileMode
	Dir      bool
	Symlink  string
	Hardlink string
	ModTime  time.Time
}

func (e ArchiveEntry) payload() []byte {
	if e.Body != nil {
		return e.Body
	}
	if e.Content != "" {
		return []byte(e.Content)
	}
	return nil
}

func (e ArchiveEntry) modTime() time.Time {
	if !e.ModTime.IsZero() {
		return e.ModTime
	}
	return defaultArchiveModTime
}

func (e ArchiveEntry) effectiveMode() os.FileMode {
	if e.Mode != 0 {
		return e.Mode
	}
	switch {
	case e.Symlink != "":
		return 0o777
	case e.Dir:
		return 0o755
	default:
		return 0o644
	}
}

func writeTarEntries(t testing.TB, w io.Writer, entries []ArchiveEntry) {
	t.Helper()
	tw := tar.NewWriter(w)
	for _, entry := range entries {
		hdr := &tar.Header{
			Name:    entry.Name,
			Mode:    int64(posixModeBits(entry.effectiveMode())),
			ModTime: entry.modTime(),
		}
		var body []byte
		switch {
		case entry.Symlink != "":
			hdr.Typeflag = tar.TypeSymlink
			hdr.Linkname = entry.Symlink
		case entry.Hardlink != "":
			hdr.Typeflag = tar.TypeLink
			hdr.Linkname = entry.Hardlink
		case entry.Dir:
			hdr.Typeflag = tar.TypeDir
		default:
			hdr.Typeflag = tar.TypeReg
			body = entry.payload()
			hdr.Size = int64(len(body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar write header %q: %v", entry.Name, err)
		}
		if len(body) > 0 {
			if _, err := tw.Write(body); err != nil {
				t.Fatalf("tar write body %q: %v", entry.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
}

// BuildTarGzBytes builds a synthetic .tar.gz archive in memory.
func BuildTarGzBytes(t testing.TB, entries ...ArchiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	writeTarEntries(t, gw, entries)
	if err := gw.Close(); err != nil {
		t.Fatalf("close gzip writer: %v", err)
	}
	return buf.Bytes()
}

// WriteTarGz writes a synthetic .tar.gz archive to path and returns path.
func WriteTarGz(t testing.TB, path string, entries ...ArchiveEntry) string {
	t.Helper()
	WriteFile(t, path, BuildTarGzBytes(t, entries...), 0o644)
	return path
}

// BuildTarXzBytes builds a synthetic .tar.xz archive in memory using ulikunitz/xz.
func BuildTarXzBytes(t testing.TB, entries ...ArchiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	xw, err := xz.NewWriter(&buf)
	if err != nil {
		t.Fatalf("create xz writer: %v", err)
	}
	writeTarEntries(t, xw, entries)
	if err := xw.Close(); err != nil {
		t.Fatalf("close xz writer: %v", err)
	}
	return buf.Bytes()
}

// WriteTarXz writes a synthetic .tar.xz archive to path and returns path.
func WriteTarXz(t testing.TB, path string, entries ...ArchiveEntry) string {
	t.Helper()
	WriteFile(t, path, BuildTarXzBytes(t, entries...), 0o644)
	return path
}

// BuildZipBytes builds a synthetic .zip archive in memory, preserving modes,
// directories, symlinks, and arbitrary entry names (including traversal paths).
func BuildZipBytes(t testing.TB, entries ...ArchiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, entry := range entries {
		if entry.Hardlink != "" {
			t.Fatalf("zip entry %q cannot represent a hardlink", entry.Name)
		}
		hdr := &zip.FileHeader{
			Name:     entry.Name,
			Method:   zip.Deflate,
			Modified: entry.modTime(),
		}
		var body []byte
		switch {
		case entry.Symlink != "":
			hdr.SetMode(entry.effectiveMode() | os.ModeSymlink)
			body = []byte(entry.Symlink)
		case entry.Dir:
			if hdr.Name != "" && hdr.Name[len(hdr.Name)-1] != '/' {
				hdr.Name += "/"
			}
			hdr.SetMode(entry.effectiveMode() | os.ModeDir)
			hdr.Method = zip.Store
		default:
			hdr.SetMode(entry.effectiveMode())
			body = entry.payload()
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("zip create header %q: %v", entry.Name, err)
		}
		if len(body) > 0 {
			if _, err := w.Write(body); err != nil {
				t.Fatalf("zip write body %q: %v", entry.Name, err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	return buf.Bytes()
}

// WriteZip writes a synthetic .zip archive to path and returns path.
func WriteZip(t testing.TB, path string, entries ...ArchiveEntry) string {
	t.Helper()
	WriteFile(t, path, BuildZipBytes(t, entries...), 0o644)
	return path
}

// BytesSHA256 returns the lowercase hex SHA-256 digest of data.
func BytesSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// FileSHA256 returns the lowercase hex SHA-256 digest of the file at path.
func FileSHA256(t testing.TB, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s for sha256: %v", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatalf("hash %s: %v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil))
}
