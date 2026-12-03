//go:build linux || darwin || windows

package sccache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type session struct {
	use *os.File
	env []string
}

func (l Launcher) Run(ctx context.Context, guest bool, in Invocation) (int, error) {
	if err := validateInvocation(in.Args); err != nil {
		return 0, err
	}
	if strings.HasPrefix(in.Args[0], "-") && in.Args[0] != "--" {
		for _, arg := range in.Args {
			guest = guest || clientOptions[arg]
		}
	}
	s, err := l.acquire(ctx, guest, in.Env)
	if err != nil {
		return 0, err
	}
	defer s.use.Close()
	return runClient(ctx, l.Context.Executable.Path, in, s)
}

func (l Launcher) Ensure(ctx context.Context, guest bool, env []string) error {
	s, err := l.acquire(ctx, guest, env)
	if err != nil {
		return err
	}
	return s.use.Close()
}

func (l Launcher) acquire(parent context.Context, guest bool, env []string) (*session, error) {
	layout, err := l.plan(guest)
	if err != nil {
		return nil, err
	}
	clientEnv, err := clientEnvironment(l.Context, layout, env)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, l.Timeout)
	defer cancel()
	if !guest {
		if err := prepare(layout); err != nil {
			return nil, err
		}
	}
	for {
		gate, err := lockFile(ctx, filepath.Join(layout.VersionState, "entry"), !guest, false)
		if err != nil {
			return nil, err
		}
		use, err := lockFile(ctx, filepath.Join(layout.VersionState, "in-use"), !guest, false)
		_ = gate.Close()
		if err != nil {
			return nil, err
		}
		layout, err = endpointLayout(layout)
		if err == nil {
			clientEnv, err = clientEnvironment(l.Context, layout, env)
		}
		if err != nil {
			_ = use.Close()
			return nil, err
		}
		err = l.healthy(ctx, layout, clientEnv)
		if err == nil && !guest {
			if _, registrationErr := registerRoots(ctx, l.Context, layout); registrationErr != nil {
				_ = use.Close()
				return nil, registrationErr
			}
		}
		if err == nil {
			return &session{use: use, env: clientEnv}, nil
		}
		_ = use.Close()
		if guest {
			return nil, fmt.Errorf("sccache guest cannot prepare or repair: %w", err)
		}
		if err := l.writer(ctx, layout, env, false, false); err != nil {
			return nil, err
		}
	}
}

func statistics(ctx context.Context, c Context, env []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.Executable.Path, "--show-stats", "--stats-format", "json")
	cmd.Env = env
	return cmd.Output()
}

func (l Launcher) ready(ctx context.Context, layout Layout) (Readiness, error) {
	var r Readiness
	if err := checkPublication(l.Context, layout, false); err != nil {
		return r, err
	}
	if err := readRecord(filepath.Join(layout.VersionState, "ready.json"), &r); err != nil {
		return r, err
	}
	if r.Endpoint != serverEndpoint(layout) {
		return r, fmt.Errorf("sccache readiness endpoint differs from its reserved authority")
	}
	evidence, err := liveEvidence(ctx, layout)
	if err != nil {
		return r, err
	}
	return r, r.Validate(l.Context, evidence)
}

func (l Launcher) healthy(ctx context.Context, layout Layout, env []string) error {
	for _, name := range []string{"guard", "config"} {
		file, err := regular(filepath.Join(layout.VersionState, name), false)
		if err != nil {
			return err
		}
		info, err := file.Stat()
		_ = file.Close()
		if err != nil {
			return err
		}
		if name == "config" && info.Size() != 0 {
			return fmt.Errorf("managed sccache configuration must be empty")
		}
	}
	r, err := l.ready(ctx, layout)
	if err != nil {
		return err
	}
	observed := l.Context
	observed.Roots = r.Roots
	observed.BudgetBytes = r.BudgetBytes
	body, err := statistics(ctx, observed, env)
	if err != nil {
		return err
	}
	if err := validateStatistics(body, observed, layout); err != nil {
		return err
	}
	// The socket and lifetime lease must still match after the passive command.
	e, err := liveEvidence(ctx, layout)
	if err != nil {
		return err
	}
	return r.Validate(l.Context, e)
}

func (l Launcher) Restart(parent context.Context, env []string) error {
	return l.control(parent, env, true, nil)
}
func (l Launcher) Stop(parent context.Context, env []string) error {
	return l.Drain(parent, env, nil)
}

// Drain stops the owned server and waits for its actual lifetime release before
// calling mutate synchronously under the same entry/in-use writer exclusion.
// A nil callback performs an ordinary Stop. The lifecycle deadline includes the
// callback; cancellation is cooperative and never releases its locks early.
// The callback must not invoke Launcher operations for the same payload.
func (l Launcher) Drain(parent context.Context, env []string, mutate func(context.Context) error) error {
	return l.control(parent, env, false, mutate)
}

func (l Launcher) control(parent context.Context, env []string, restart bool, mutate func(context.Context) error) error {
	layout, err := l.plan(false)
	if err != nil {
		return err
	}
	if _, err := clientEnvironment(l.Context, layout, env); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, l.Timeout)
	defer cancel()
	if restart {
		if err := prepare(layout); err != nil {
			return err
		}
	}
	return l.write(ctx, layout, env, true, !restart, mutate)
}

func (l Launcher) writer(ctx context.Context, layout Layout, env []string, force, stop bool) error {
	return l.write(ctx, layout, env, force, stop, nil)
}

func (l Launcher) write(ctx context.Context, layout Layout, env []string, force, stop bool, mutate func(context.Context) error) error {
	gate, err := lockFile(ctx, filepath.Join(layout.VersionState, "entry"), !stop, true)
	if err != nil {
		return err
	}
	defer gate.Close()
	use, err := lockFile(ctx, filepath.Join(layout.VersionState, "in-use"), !stop, true)
	if err != nil {
		return err
	}
	defer use.Close()
	if err := checkPublication(l.Context, layout, true); err != nil {
		return err
	}
	layout, err = endpointLayout(layout)
	if err != nil {
		return err
	}
	clientEnv, _ := clientEnvironment(l.Context, layout, env)
	if !force && l.healthy(ctx, layout, clientEnv) == nil {
		return nil
	}
	r, readyErr := l.ready(ctx, layout)
	e, err := liveEvidence(ctx, layout)
	if err != nil {
		return err
	}
	if r.LeaseIdentity != "" && r.LeaseIdentity != e.LeaseIdentity {
		return fmt.Errorf("sccache lifetime authority was replaced; refusing repair")
	}
	if e.Connected && readyErr != nil {
		return fmt.Errorf("conflicting sccache endpoint without validated managed ownership: %w", readyErr)
	}
	if err := os.Remove(filepath.Join(layout.VersionState, "ready.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if readyErr == nil {
		cmd := exec.CommandContext(ctx, l.Context.Executable.Path, "--stop-server")
		cmd.Env = clientEnv
		// A reply is only a request: lifetime release below remains authoritative.
		_ = cmd.Run()
	}
	if err := until(ctx, func() (bool, error) {
		_, held, err := leaseEvidence(filepath.Join(layout.VersionState, "lifetime"))
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return !held, err
	}); err != nil {
		return fmt.Errorf("sccache lifetime lease has not drained (generation %q): %w", r.Generation, err)
	}
	if stop {
		if mutate != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
			return mutate(ctx)
		}
		return nil
	}
	return l.start(ctx, layout, env)
}
