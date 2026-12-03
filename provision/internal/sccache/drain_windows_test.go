//go:build windows

package sccache

import (
	"net"
	"testing"
)

func retainedFixture(t *testing.T) (Launcher, []string) { return windowsFixture(t, false) }

func retainedExitBarrier(t *testing.T, _ Launcher) (string, func() net.Conn) {
	listener := nativeBarrier(t)
	return "INFRA_TEST_SCCACHE_STOP_BARRIER=" + listener.Addr().String(), func() net.Conn {
		conn, _ := nativeAccept(t, listener)
		return conn
	}
}
