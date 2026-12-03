package project

import (
	"fmt"
	"os"

	"github.com/keroack/infra/provision/internal/win32"
)

// windowsDirectoryLinks is the Windows adapter: an alias is a native directory
// link — a directory symbolic link where this account may create one, otherwise
// a junction to the local target — published and inspected by the win32
// package. Preparation's own policy — admission, shapes, refusal, rollback — is
// shared, so this adapter adds the platform's two link operations and no branch
// to any caller.
type windowsDirectoryLinks struct{}

func (windowsDirectoryLinks) publish(leaf, target string) error {
	return win32.LinkDirectory(leaf, target)
}

// isLink defers to checkLink's reparse proof: since Go 1.23 a junction's mode
// is ModeIrregular, not ModeSymlink, so no mode bit can stand in for the tag
// this adapter reads.
func (windowsDirectoryLinks) isLink(os.FileInfo) bool { return true }

// checkLink reads the alias's own reparse point and accepts only the two
// directory-link tags; anything unreadable, and any other reparse point, names
// the leaf and refuses rather than stand in for the admitted target.
func (windowsDirectoryLinks) checkLink(leaf string) error {
	tag, _, err := win32.ReadDirectoryLink(leaf)
	if err != nil {
		return fmt.Errorf("%s is not a supported directory link: %w", leaf, err)
	}
	if tag != win32.TagMountPoint && tag != win32.TagSymlink {
		return fmt.Errorf("%s is a reparse point with the unsupported tag %#x", leaf, tag)
	}
	return nil
}
