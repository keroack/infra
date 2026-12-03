package strategy

import (
	"fmt"
	"os"
	"path/filepath"
)

func removeOwnedDirectory(root *os.Root, name string, expected os.FileInfo) error {
	if expected == nil || !expected.IsDir() || filepath.Clean(name) == "." {
		return fmt.Errorf("directory removal requires an identified directory")
	}
	parent, err := directDirectory(root, filepath.Dir(name), false)
	if err != nil {
		return err
	}
	defer parent.Close()
	leaf := filepath.Base(name)
	current, err := parent.Lstat(leaf)
	if err != nil {
		return err
	}
	if !current.IsDir() || !os.SameFile(expected, current) {
		return fmt.Errorf("cleanup directory changed; preserving %s", name)
	}
	directory, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	return removeDirectoryAt(directory, leaf, expected)
}

func removePhysicalDirectory(path string, expected os.FileInfo) error {
	parent, err := physicalDirectory(filepath.Dir(path), false)
	if err != nil {
		return err
	}
	defer parent.Close()
	return removeOwnedDirectory(parent, filepath.Base(path), expected)
}
