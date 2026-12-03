//go:build !linux && !darwin && !windows

package sccache

import (
	"context"
	"errors"
)

var errUnqualified = errors.New("managed sccache launcher is unqualified on this platform")

func (l Launcher) Run(context.Context, bool, Invocation) (int, error) {
	return 0, errUnqualified
}
func (l Launcher) Ensure(context.Context, bool, []string) error {
	return errUnqualified
}
func (l Launcher) Restart(context.Context, []string) error {
	return errUnqualified
}
func (l Launcher) Stop(context.Context, []string) error {
	return errUnqualified
}
func (l Launcher) Drain(context.Context, []string, func(context.Context) error) error {
	return errUnqualified
}
func ExecServer(string) error {
	return errUnqualified
}
