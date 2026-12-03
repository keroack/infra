//go:build !windows

package win32

import "fmt"

// nativeLinks refuses every native directory-link operation off Windows,
// naming the exact path.
func nativeLinks() directoryLinkIO { return refusingLinks{} }

type refusingLinks struct{}

func (refusingLinks) symlink(alias, target string) error {
	return fmt.Errorf("directory links require Windows: %s", alias)
}

func (refusingLinks) setReparse(path string, _ []byte) error {
	return fmt.Errorf("directory links require Windows: %s", path)
}

func (refusingLinks) reparsePoint(path string) ([]byte, error) {
	return nil, fmt.Errorf("directory links require Windows: %s", path)
}
