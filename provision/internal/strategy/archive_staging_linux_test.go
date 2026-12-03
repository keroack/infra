package strategy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func TestArchiveExtractionPreservesReplacedStaging(t *testing.T) {
	for _, flatten := range []bool{true, false} {
		t.Run(fmt.Sprintf("flatten=%t", flatten), func(t *testing.T) {
			base := filepath.Join(t.TempDir(), "archive parent")
			if err := os.Mkdir(base, 0o700); err != nil {
				t.Fatal(err)
			}
			fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(fd)
			if _, err := unix.InotifyAddWatch(fd, base, unix.IN_CREATE); err != nil {
				t.Fatal(err)
			}
			var data bytes.Buffer
			gz := gzip.NewWriter(&data)
			tw := tar.NewWriter(gz)
			const expanded = 32 * 1024 * 1024
			if err := tw.WriteHeader(&tar.Header{Name: "go/tool", Mode: 0o755, Size: expanded}); err != nil {
				t.Fatal(err)
			}
			block := make([]byte, 1024*1024)
			for range 32 {
				if _, err := tw.Write(block); err != nil {
					t.Fatal(err)
				}
			}
			if err := tw.Close(); err != nil {
				t.Fatal(err)
			}
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(base, "verified.tar.gz")
			if err := os.WriteFile(archive, data.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			type result struct {
				staging string
				err     error
			}
			done := make(chan result, 1)
			go func() {
				staging, err := replaceExtractingArchiveStage(fd, base)
				done <- result{staging, err}
			}()
			destination := filepath.Join(base, "destination")
			installErr := extractArchive(archive, "tar-gz", destination, "go", "implicit", nil, flatten, false)
			witness := <-done
			if witness.err != nil {
				t.Fatalf("staging replacement did not occur: %v; extraction=%v", witness.err, installErr)
			}
			if installErr == nil || !strings.Contains(installErr.Error(), "archive directory changed") {
				t.Fatalf("staging replacement was not reported: %v", installErr)
			}
			for name, expected := range map[string]string{
				"go/tool":            "independent replacement",
				"valuable-user-file": "valuable independent data",
			} {
				body, err := os.ReadFile(filepath.Join(witness.staging, name))
				if err != nil || string(body) != expected {
					t.Fatalf("replacement %s was changed: %q, %v", name, body, err)
				}
			}
			published := filepath.Join(destination, "tool")
			if !flatten {
				published = filepath.Join(destination, "go", "tool")
			}
			body, err := os.ReadFile(published)
			if err != nil || len(body) != expanded || !bytes.Equal(body, make([]byte, expanded)) {
				t.Fatalf("publication lost the extracted source authority: bytes=%d, read=%v", len(body), err)
			}
		})
	}
}

// The runtime preempts a busy thread with SIGURG, and a signal landing in poll(2) fails it with
// EINTR, so a loaded host interrupted the witness's waits.
func TestStagingWitnessWaitsThroughSignals(t *testing.T) {
	base := t.TempDir()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if _, err := unix.InotifyAddWatch(fd, base, unix.IN_CREATE); err != nil {
		t.Fatal(err)
	}
	thread := make(chan int, 1)
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		thread <- unix.Gettid()
		_, err := replaceExtractingArchiveStage(fd, base)
		done <- err
	}()
	tid := <-thread
	for range 50 {
		if err := unix.Tgkill(unix.Getpid(), tid, unix.SIGURG); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	if err := os.MkdirAll(filepath.Join(base, ".keroack-extract-interrupted", "go"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the witness stopped waiting: %v", err)
	}
}

func replaceExtractingArchiveStage(fd int, base string) (string, error) {
	deadline := time.Now().Add(5 * time.Second)
	events := make([]byte, 4096)
	readEvents := func() (int, error) {
		for {
			remaining := time.Until(deadline).Milliseconds()
			if remaining <= 0 {
				return 0, fmt.Errorf("staging creation deadline expired")
			}
			ready, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, int(remaining))
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if err != nil {
				return 0, err
			}
			if ready == 0 {
				return 0, fmt.Errorf("staging creation deadline expired")
			}
			return unix.Read(fd, events)
		}
	}
	var staging string
	for staging == "" {
		count, err := readEvents()
		if err != nil {
			return "", err
		}
		for pos := 0; pos+unix.SizeofInotifyEvent <= count; {
			event := (*unix.InotifyEvent)(unsafe.Pointer(&events[pos]))
			end := pos + unix.SizeofInotifyEvent + int(event.Len)
			if end > count {
				return "", fmt.Errorf("incomplete inotify event")
			}
			name := strings.TrimRight(string(events[pos+unix.SizeofInotifyEvent:end]), "\x00")
			if strings.HasPrefix(name, ".keroack-extract-") {
				staging = filepath.Join(base, name)
				break
			}
			pos = end
		}
	}
	if _, err := unix.InotifyAddWatch(fd, staging, unix.IN_CREATE); err != nil {
		return staging, err
	}
	for {
		if _, err := os.Stat(filepath.Join(staging, "go")); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return staging, err
		}
		if _, err := readEvents(); err != nil {
			return staging, err
		}
	}
	if err := os.Rename(staging, staging+"-detached"); err != nil {
		return staging, err
	}
	if err := os.MkdirAll(filepath.Join(staging, "go"), 0o700); err != nil {
		return staging, err
	}
	if err := os.WriteFile(filepath.Join(staging, "go/tool"), []byte("independent replacement"), 0o755); err != nil {
		return staging, err
	}
	return staging, os.WriteFile(filepath.Join(staging, "valuable-user-file"), []byte("valuable independent data"), 0o600)
}
