//go:build !linux && !darwin && !windows

package sccache

import "context"

func (c Context) RegisterRoots(context.Context, RootView, []string) ([]string, error) {
	return nil, errUnqualified
}

func (c Context) SnapshotRoots(context.Context, RootView, []string) ([]string, error) {
	return nil, errUnqualified
}
