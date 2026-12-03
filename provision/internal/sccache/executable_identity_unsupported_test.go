//go:build !linux && !darwin && !windows

package sccache

import (
	"errors"
	"testing"
)

func TestExecutableIdentityUnsupported(t *testing.T) {
	identity, err := ExecutableFileIdentity(nil)
	if identity != "" || !errors.Is(err, errUnqualified) {
		t.Fatalf("unsupported executable identity = %q, %v; want no identity and unqualified error", identity, err)
	}
}
