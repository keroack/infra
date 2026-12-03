package win32

import (
	"errors"
	"fmt"
	"os"
)

// directoryLinkIO is the native directory-link surface one platform provides.
// Windows binds it to its APIs; every other platform refuses, so the policy
// here runs — and fails closed — wherever its platform row is selected.
type directoryLinkIO interface {
	// symlink creates the platform's native directory symbolic link at alias.
	symlink(alias, target string) error
	// setReparse binds data as the reparse point of the empty directory path.
	setReparse(path string, data []byte) error
	// reparsePoint reads the path's own reparse data, never following it.
	reparsePoint(path string) ([]byte, error)
}

// LinkDirectory publishes the directory alias as a native directory link to
// its target directory: a directory symbolic link where this account may
// create one, otherwise a junction, which no privilege gates but only a local
// directory can take. Nothing is prompted for, elevated or executed, and a
// failure names the paths and leaves the alias absent.
func LinkDirectory(alias, target string) error {
	return linkDirectory(alias, target, nativeLinks())
}

// linkDirectory is LinkDirectory over the injected native surface, so its
// fallback policy — which link, which target, what cleanup — is one tested
// body on every platform.
func linkDirectory(alias, target string, links directoryLinkIO) error {
	err := links.symlink(alias, target)
	if err == nil || errors.Is(err, os.ErrExist) {
		return err
	}
	if _, unsupported := junctionSubstitute(target); unsupported != nil {
		return err // no junction can back this target; the symbolic link's refusal stands
	}
	if junctionErr := createJunction(alias, target, links); junctionErr != nil {
		return errors.Join(err, junctionErr)
	}
	return nil
}

// createJunction binds the absent alias as a junction to the local directory
// target: an empty directory whose reparse point names the target's NT object
// path. A failure removes the directory it created, never touching the target.
func createJunction(alias, target string, links directoryLinkIO) error {
	data, err := encodeJunction(target)
	if err != nil {
		return err
	}
	if err := os.Mkdir(alias, 0o755); err != nil {
		return err
	}
	if err := links.setReparse(alias, data); err != nil {
		_ = os.Remove(alias)
		return fmt.Errorf("cannot junction the directory %s: %w", alias, err)
	}
	return nil
}

// ReadDirectoryLink reads the reparse point of the directory link alias: its
// tag and the substitute name it follows. It reads the link itself, never its
// target, and refuses anything it cannot decode, naming the alias.
func ReadDirectoryLink(alias string) (uint32, string, error) {
	return readDirectoryLink(alias, nativeLinks())
}

// readDirectoryLink is ReadDirectoryLink over the injected native surface.
func readDirectoryLink(alias string, links directoryLinkIO) (uint32, string, error) {
	data, err := links.reparsePoint(alias)
	if err != nil {
		return 0, "", err
	}
	tag, substitute, err := parseDirectoryLink(data)
	if err != nil {
		return 0, "", fmt.Errorf("%s: %w", alias, err)
	}
	return tag, substitute, nil
}
