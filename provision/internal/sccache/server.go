//go:build linux || darwin || windows

package sccache

import (
	"context"
	"fmt"
	"path/filepath"
)

func (l Launcher) start(ctx context.Context, layout Layout, env []string) error {
	c := l.Context
	roots, err := registerRoots(ctx, c, layout)
	if err != nil {
		return err
	}
	c.Roots = roots
	for _, name := range []string{"guard", "config", "lifetime"} {
		file, err := regular(filepath.Join(layout.VersionState, name), true)
		if err != nil {
			return err
		}
		info, statErr := file.Stat()
		_ = file.Close()
		if statErr != nil {
			return statErr
		}
		if name == "config" && info.Size() != 0 {
			return fmt.Errorf("managed sccache configuration must be empty")
		}
	}
	p := Publication{Protocol: Protocol, PhysicalCache: c.PhysicalCache, Version: c.Version, Realm: c.Realm, Executable: c.Executable}
	if err := atomicRecord(filepath.Join(layout.VersionState, "publication.json"), p); err != nil {
		return err
	}
	layout, err = serverLayout(ctx, layout)
	if err != nil {
		return err
	}
	serverEnv, err := serverEnvironment(c, layout, env)
	if err != nil {
		return err
	}
	lease, err := serverLease(ctx, layout)
	if err != nil {
		return err
	}
	defer lease.Close()
	log, err := regular(filepath.Join(layout.VersionState, "server.log"), true)
	if err != nil {
		return err
	}
	defer log.Close()
	command, err := l.startServer(c, lease, log, serverEnv)
	if err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait(); close(exited) }()
	if err := recordServer(layout, command); err != nil {
		_ = command.Process.Kill()
		select {
		case <-exited:
		case <-ctx.Done():
		}
		return err
	}
	clientEnv, _ := clientEnvironment(c, layout, env)
	var ready Readiness
	err = until(ctx, func() (bool, error) {
		select {
		case err := <-exited:
			return false, fmt.Errorf("sccache foreground server exited before readiness: %v", err)
		default:
		}
		evidence, err := liveEvidence(ctx, layout)
		if err != nil || !evidence.LifetimeLeaseHeld || !evidence.Connected {
			return false, nil
		}
		body, err := statistics(ctx, c, clientEnv)
		if err != nil {
			return false, nil
		}
		if err := validateStatistics(body, c, layout); err != nil {
			return false, err
		}
		ready = Readiness{Protocol: Protocol, PhysicalCache: c.PhysicalCache, Version: c.Version, Realm: c.Realm, Payload: layout.Payload, BudgetBytes: c.BudgetBytes, Roots: c.Roots, Generation: fmt.Sprintf("%d-%s", command.Process.Pid, evidence.EndpointIdentity), Endpoint: serverEndpoint(layout), EndpointIdentity: evidence.EndpointIdentity, LeaseIdentity: evidence.LeaseIdentity, EffectiveCacheMode: "READ_WRITE"}
		current, err := liveEvidence(ctx, layout)
		if err != nil {
			return false, err
		}
		if err := ready.ValidateStartup(c, current); err != nil {
			return false, err
		}
		return true, nil
	})
	if err == nil {
		err = atomicRecord(filepath.Join(layout.VersionState, "ready.json"), ready)
	}
	if err != nil {
		_ = command.Process.Kill()
		select {
		case <-exited:
		case <-ctx.Done():
		}
		return err
	}
	return nil
}
