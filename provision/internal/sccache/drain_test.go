//go:build linux || darwin || windows

package sccache

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type retainedDrainer interface {
	Drain(context.Context, []string, func(context.Context) error) error
}

func requireRetainedDrain(t *testing.T, l Launcher) retainedDrainer {
	t.Helper()
	d, ok := any(l).(retainedDrainer)
	if !ok {
		t.Fatal("Launcher lacks retained writer drain")
	}
	return d
}

func TestHeavyUnsupportedRetainedDrain(t *testing.T) {
	command := exec.CommandContext(t.Context(), "go", "test", "-count=1", "-run", "^TestUnqualifiedRetainedDrainNeverMutates$",
		"context.go", "launcher.go", "launcher_unsupported.go", "launcher_unsupported_test.go")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("unsupported retained drain: %v\n%s", err, output)
	}
}

func TestHeavyRetainedDrainHoldsUntilCallbackReturns(t *testing.T) {
	for _, outcome := range []string{"success", "error", "cancel", "deadline"} {
		t.Run(outcome, func(t *testing.T) {
			requireRetainedDrain(t, Launcher{})
			l, env := retainedFixture(t)
			exitEnv, acceptExit := retainedExitBarrier(t, l)
			env = append(env, exitEnv)
			if err := l.Ensure(context.Background(), false, env); err != nil {
				t.Fatal(err)
			}
			layout, _ := l.Context.Plan()
			authorities := map[string]os.FileInfo{}
			for _, name := range []string{"entry", "in-use", "lifetime", "publication.json"} {
				info, err := os.Stat(filepath.Join(layout.VersionState, name))
				if err != nil {
					t.Fatal(err)
				}
				authorities[name] = info
			}
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			drain := l
			if outcome == "deadline" {
				drain.Timeout = time.Second
			}
			entered := make(chan context.Context, 1)
			release := make(chan struct{})
			done := make(chan error, 1)
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			callbackErr := errors.New("payload mutation failed")
			d := requireRetainedDrain(t, drain)
			go func() {
				done <- d.Drain(parent, env, func(ctx context.Context) error {
					entered <- ctx
					<-release
					if outcome == "success" {
						return nil
					}
					return callbackErr
				})
			}()
			stopping := acceptExit()
			defer stopping.Close()
			if _, held, err := leaseEvidence(filepath.Join(layout.VersionState, "lifetime")); err != nil || !held {
				t.Fatalf("fixture did not retain actual server lifetime: %v %v", held, err)
			}
			select {
			case <-entered:
				t.Fatal("mutation entered before actual server exit")
			case err := <-done:
				t.Fatalf("drain returned before server exit: %v", err)
			default:
			}
			_ = stopping.Close()
			var callbackContext context.Context
			select {
			case callbackContext = <-entered:
			case err := <-done:
				t.Fatalf("callback not entered: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("callback never entered")
			}
			if _, held, err := leaseEvidence(filepath.Join(layout.VersionState, "lifetime")); err != nil || held {
				t.Fatalf("mutation overlapped actual server lifetime: %v %v", held, err)
			}
			if _, err := os.Stat(filepath.Join(layout.VersionState, "ready.json")); !os.IsNotExist(err) {
				t.Fatalf("drain retained readiness: %v", err)
			}
			if _, ok := callbackContext.Deadline(); !ok {
				t.Fatal("callback lacks lifecycle deadline")
			}
			if outcome == "cancel" {
				cancel()
			}
			if outcome == "cancel" || outcome == "deadline" {
				select {
				case <-callbackContext.Done():
				case <-time.After(5 * time.Second):
					t.Fatal("callback did not receive cancellation")
				}
				want := context.Canceled
				if outcome == "deadline" {
					want = context.DeadlineExceeded
				}
				if !errors.Is(callbackContext.Err(), want) {
					t.Fatalf("callback cancellation: %v", callbackContext.Err())
				}
			}
			short := l
			short.Timeout = 40 * time.Millisecond
			for _, operation := range []struct {
				name string
				run  func() error
			}{
				{"client", func() error {
					_, err := short.Run(context.Background(), true, Invocation{Args: []string{"compiler"}, Env: env})
					return err
				}},
				{"guest", func() error { return short.Ensure(context.Background(), true, env) }},
				{"ensure", func() error { return short.Ensure(context.Background(), false, env) }},
				{"restart", func() error { return short.Restart(context.Background(), env) }},
				{"drain", func() error {
					return requireRetainedDrain(t, short).Drain(context.Background(), env, func(context.Context) error {
						t.Error("competing mutation crossed retained gate")
						return nil
					})
				}},
			} {
				if err := operation.run(); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("%s crossed retained gate: %v", operation.name, err)
				}
			}
			for _, name := range []string{"entry", "in-use"} {
				probe, cancel := context.WithTimeout(context.Background(), short.Timeout)
				handle, err := lockFile(probe, filepath.Join(layout.VersionState, name), false, true)
				cancel()
				if handle != nil {
					_ = handle.Close()
				}
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("callback released %s handle: %v", name, err)
				}
			}
			select {
			case err := <-done:
				t.Fatalf("unlocked while callback was still running: %v", err)
			default:
			}
			unblock()
			err := <-done
			if outcome == "success" && err != nil || outcome != "success" && !errors.Is(err, callbackErr) {
				t.Fatalf("callback result lost: %v", err)
			}
			for name, before := range authorities {
				after, err := os.Stat(filepath.Join(layout.VersionState, name))
				if err != nil || !os.SameFile(before, after) {
					t.Fatalf("drain replaced authority %s: %v", name, err)
				}
			}
			if err := l.Ensure(context.Background(), false, env[:len(env)-1]); err != nil {
				t.Fatalf("subsequent ensure blocked after callback: %v", err)
			}
			if err := l.Stop(context.Background(), env); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestHeavyRetainedDrainRefusesBeforeMutation(t *testing.T) {
	for _, refusal := range []string{"cancel", "deadline", "publication", "lifetime", "endpoint", "missing"} {
		t.Run(refusal, func(t *testing.T) {
			requireRetainedDrain(t, Launcher{})
			l, env := retainedFixture(t)
			layout, _ := l.Context.Plan()
			if refusal != "missing" {
				if err := l.Ensure(context.Background(), false, env); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch refusal {
			case "cancel":
				cancel()
			case "deadline":
				use, err := lockFile(ctx, filepath.Join(layout.VersionState, "in-use"), false, false)
				if err != nil {
					t.Fatal(err)
				}
				defer use.Close()
				l.Timeout = 40 * time.Millisecond
			case "lifetime", "endpoint":
				path := filepath.Join(layout.VersionState, "ready.json")
				var record Readiness
				if err := readRecord(path, &record); err != nil {
					t.Fatal(err)
				}
				original := record
				if refusal == "lifetime" {
					record.LeaseIdentity = "foreign-lifetime"
				} else {
					record.EndpointIdentity = "foreign-endpoint"
				}
				if err := atomicRecord(path, record); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = atomicRecord(path, original) }()
			case "publication":
				path := filepath.Join(layout.VersionState, "publication.json")
				var record Publication
				if err := readRecord(path, &record); err != nil {
					t.Fatal(err)
				}
				original := record
				record.Protocol++
				if err := atomicRecord(path, record); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = atomicRecord(path, original) }()
			}
			called := false
			err := requireRetainedDrain(t, l).Drain(ctx, env, func(context.Context) error { called = true; return nil })
			if err == nil || called {
				t.Fatalf("refusal allowed mutation: called=%v err=%v", called, err)
			}
			if refusal == "cancel" && !errors.Is(err, context.Canceled) || refusal == "deadline" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("lost cancellation: %v", err)
			}
			if refusal == "missing" {
				if _, err := os.Stat(layout.Coordination); !os.IsNotExist(err) {
					t.Fatalf("drain created missing authority: %v", err)
				}
			}
		})
	}
}

func TestHeavyRetainedDrainCancellationDuringLifetimeDrain(t *testing.T) {
	for _, failure := range []string{"cancel", "deadline"} {
		t.Run(failure, func(t *testing.T) {
			requireRetainedDrain(t, Launcher{})
			l, env := retainedFixture(t)
			exitEnv, acceptExit := retainedExitBarrier(t, l)
			if err := l.Ensure(context.Background(), false, append(env, exitEnv)); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			drain := l
			if failure == "deadline" {
				drain.Timeout = time.Second
			}
			d := requireRetainedDrain(t, drain)
			called := false
			done := make(chan error, 1)
			go func() {
				done <- d.Drain(ctx, env, func(context.Context) error { called = true; return nil })
			}()
			stopping := acceptExit()
			defer stopping.Close()
			if failure == "cancel" {
				cancel()
			}
			err := <-done
			want := context.Canceled
			if failure == "deadline" {
				want = context.DeadlineExceeded
			}
			if called || !errors.Is(err, want) {
				t.Fatalf("failed drain mutated payload: called=%v err=%v", called, err)
			}
			layout, _ := l.Context.Plan()
			if _, held, err := leaseEvidence(filepath.Join(layout.VersionState, "lifetime")); err != nil || !held {
				t.Fatalf("fixture released lifetime before failed drain: %v %v", held, err)
			}
			_ = stopping.Close()
			if err := l.Ensure(context.Background(), false, env); err != nil {
				t.Fatalf("failed drain retained writer exclusion: %v", err)
			}
		})
	}
}
