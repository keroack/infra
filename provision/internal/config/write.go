package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// LockWait bounds how long a write waits for another writer of the same file.
var LockWait = 10 * time.Second

// edit applies change to the scope's file under its lock and replaces the file atomically:
// a temporary file beside it, synced, then renamed over it. A file that is not regular, or
// whose result would not validate, is left as it was.
func (c *Config) edit(scope Scope, change func(text string) (string, error)) (string, error) {
	path, err := c.ScopePath(scope)
	if err != nil {
		return "", err
	}
	prepare := func() (string, fs.FileMode, error) {
		text, mode := "", fs.FileMode(0o644)
		info, err := os.Lstat(path)
		switch {
		case err == nil:
			if !info.Mode().IsRegular() {
				return "", 0, fmt.Errorf("%s must be a regular file", path)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return "", 0, err
			}
			text, mode = string(data), info.Mode().Perm()
		case !errors.Is(err, fs.ErrNotExist):
			return "", 0, err
		}
		updated, err := change(text)
		if err != nil {
			return "", 0, err
		}
		doc, err := parseDocument(updated)
		if err != nil {
			return "", 0, err
		}
		if err := c.Schema.Validate(doc.values(), true); err != nil {
			return "", 0, err
		}

		proposed := *c
		proposed.values = map[string]Value{}
		target, err := filepath.EvalSymlinks(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", 0, err
		}
		for _, layer := range c.Layers {
			values := layer.Values
			physical, err := filepath.EvalSymlinks(layer.Path)
			if err != nil && layer.Exists && layer.Path != "" {
				return "", 0, err
			}
			if layer.Name == string(scope) || target != "" && physical == target {
				values = doc.values()
			}
			for key, value := range values {
				proposed.values[key] = value
			}
		}
		if _, err := proposed.Env("host", c.Locations, Runtime{}); err != nil {
			return "", 0, err
		}
		return updated, mode, nil
	}
	if _, _, err := prepare(); err != nil {
		return "", err
	}
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return "", err
	}
	release, err := acquireFileLock(path+".lock", LockWait)
	if err != nil {
		return "", err
	}
	defer release()
	updated, mode, err := prepare()
	if err != nil {
		return "", err
	}
	if err := replaceFile(path, []byte(updated), mode); err != nil {
		return "", err
	}
	return path, nil
}

// applyFile replaces path with data unless it holds data already, returning path, or "" when it
// wrote nothing. While checking, it returns path without writing.
func (c *Config) applyFile(path string, data []byte) (string, error) {
	if current, err := os.ReadFile(path); err == nil && string(current) == string(data) {
		return "", nil
	}
	if c.Checking {
		return path, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	return path, replaceFile(path, data, 0o644)
}

// replaceFile writes data to a temporary file beside path, syncs it, then renames it over path.
func replaceFile(path string, data []byte, mode fs.FileMode) error {
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Chmod(mode); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	syncDirectory(directory)
	return nil
}

// Set writes one key's value into the scope's file, keeping its comments; a file that does
// not exist yet starts with the schema line.
func (c *Config) Set(scope Scope, key string, value Value) (string, error) {
	if key == "schema" {
		return "", fmt.Errorf("schema is not set by hand")
	}
	if err := c.Schema.Check(key, value); err != nil {
		return "", err
	}
	return c.edit(scope, func(text string) (string, error) {
		if text == "" {
			text = "schema = 1\n"
		}
		doc, err := parseDocument(text)
		if err != nil {
			return "", err
		}
		return doc.set(key, value), nil
	})
}

// Unset removes one key from the scope's file, so a lower layer's value applies again.
func (c *Config) Unset(scope Scope, key string) (string, error) {
	if key == "schema" {
		return "", fmt.Errorf("schema is not set by hand")
	}
	if _, ok := c.Schema.Key(key); !ok {
		return "", fmt.Errorf("unknown configuration key: %s", key)
	}
	return c.edit(scope, func(text string) (string, error) {
		if text == "" {
			return "", fmt.Errorf("%s holds no configuration", scope)
		}
		doc, err := parseDocument(text)
		if err != nil {
			return "", err
		}
		updated, _ := doc.unset(key)
		return updated, nil
	})
}

// Init writes the commented defaults into the scope's file when it has none.
func (c *Config) Init(scope Scope) (string, bool, error) {
	created := false
	path, err := c.edit(scope, func(text string) (string, error) {
		created = text == ""
		if !created {
			return text, nil
		}
		return defaultsTOML, nil
	})
	return path, created, err
}
