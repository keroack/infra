//go:build linux || darwin || windows

package sccache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func until(ctx context.Context, probe func() (bool, error)) error {
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("bounded sccache wait: %w", err)
		}
		done, err := probe()
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("bounded sccache wait: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

func prepare(l Layout) error {
	if err := os.MkdirAll(filepath.Dir(l.Coordination), 0700); err != nil {
		return err
	}
	for _, dir := range []string{l.Coordination, l.VersionState} {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("invalid sccache authority directory %q", dir)
		}
	}
	return nil
}

func atomicRecord(path string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(body) > maxRecordBytes {
		return fmt.Errorf("oversized sccache record")
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".record-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(body); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}

func readRecord(path string, value any) error {
	file, err := regular(path, false)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() > maxRecordBytes {
		return fmt.Errorf("oversized sccache record")
	}
	body := make([]byte, info.Size())
	if _, err := file.ReadAt(body, 0); err != nil && len(body) != 0 {
		return err
	}
	return decodeRecord(body, value)
}

func checkPublication(c Context, l Layout, missingOK bool) error {
	var p Publication
	if err := readRecord(filepath.Join(l.VersionState, "publication.json"), &p); err != nil {
		if missingOK && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	// A verified executable in another catalog may serve the same version and physical payload.
	// Stored identities are validated but never used as an unverified executable to launch.
	c.Executable = p.Executable
	return p.Validate(c)
}

func registerRoots(ctx context.Context, c Context, l Layout) ([]string, error) {
	admitted, err := c.Plan()
	if err != nil {
		return nil, err
	}
	if l.Coordination != admitted.Coordination || l.VersionState != admitted.VersionState || l.Payload != admitted.Payload {
		return nil, fmt.Errorf("sccache root authority differs from Context.Plan")
	}
	return c.RegisterRoots(ctx, NativeRootView, nil)
}
