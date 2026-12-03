//go:build !linux && !darwin && !windows

package sccache

import (
	"context"
	"errors"
	"testing"
)

func TestUnqualifiedLauncherRefusesEveryEntry(t *testing.T) {
	l := Launcher{}
	if _, err := l.Run(context.Background(), false, Invocation{}); err == nil {
		t.Fatal("unqualified client accepted")
	}
	for _, err := range []error{l.Ensure(context.Background(), false, nil), l.Restart(context.Background(), nil), l.Stop(context.Background(), nil), ExecServer("/server")} {
		if err == nil {
			t.Fatal("unqualified lifecycle entry accepted")
		}
	}
}

func TestUnqualifiedRetainedDrainNeverMutates(t *testing.T) {
	d, ok := any(Launcher{}).(interface {
		Drain(context.Context, []string, func(context.Context) error) error
	})
	if !ok {
		t.Fatal("Launcher lacks retained writer drain")
	}
	called := false
	err := d.Drain(context.Background(), nil, func(context.Context) error { called = true; return nil })
	if !errors.Is(err, errUnqualified) || called {
		t.Fatalf("unqualified drain: called=%v err=%v", called, err)
	}
}
