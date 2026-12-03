package sccache

import (
	"fmt"
	"slices"
)

// RootView states which admitted filesystem view may prove a root has disappeared.
type RootView uint8

const (
	NativeRootView RootView = iota
	ProjectedRootView
)

// ProjectionRequiredError means preparation must supply the registered root's
// projection before a controller can reconcile roots. No authority is changed.
type ProjectionRequiredError struct{ Root string }

func (e *ProjectionRequiredError) Error() string {
	return fmt.Sprintf("sccache root projection required before preparation: %q", e.Root)
}

func (v RootView) visibility(projections []string) (func(string) bool, error) {
	switch v {
	case NativeRootView:
		if len(projections) != 0 {
			return nil, fmt.Errorf("native sccache root view cannot supply projections")
		}
		return func(string) bool { return true }, nil
	case ProjectedRootView:
		if len(projections) != 0 && !validRoots(projections) {
			return nil, fmt.Errorf("invalid admitted sccache root projections")
		}
		return func(root string) bool { return slices.Contains(projections, root) }, nil
	}
	return nil, fmt.Errorf("unsupported sccache root view %d", v)
}
