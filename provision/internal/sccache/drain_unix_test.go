//go:build linux || darwin

package sccache

import (
	"net"
	"testing"
)

func retainedFixture(t *testing.T) (Launcher, []string) { return heavyLauncher(t) }

func retainedExitBarrier(t *testing.T, l Launcher) (string, func() net.Conn) {
	listener := barrier(t, l, "retained-exit")
	return "INFRA_TEST_SCCACHE_EXIT=" + listener.Addr().String(), func() net.Conn {
		conn, _ := acceptBarrier(t, listener)
		return conn
	}
}
