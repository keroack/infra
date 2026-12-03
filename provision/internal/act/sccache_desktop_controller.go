package act

import (
	"context"
	"fmt"
	"time"

	"github.com/keroack/infra/provision/internal/sccache"
)

// DesktopControllerLauncher is implemented by the existing Linux managed launcher.
// Frontends must construct it from verified guest executable identity and admitted
// guest roots; Docker readiness or a host lock cannot replace its lifetime evidence.
type DesktopControllerLauncher interface {
	Ensure(context.Context, bool, []string) error
}

var _ DesktopControllerLauncher = sccache.Launcher{}

// ServeDesktopController keeps the persistent container alive and repairs through
// the same bounded entry/drain/lifetime protocol as native Linux. Job exit never
// stops it. On failure the process must exit; Docker's restart policy recovers it.
func ServeDesktopController(ctx context.Context, launcher DesktopControllerLauncher, poll time.Duration, env []string) error {
	if launcher == nil || poll <= 0 {
		return fmt.Errorf("Desktop sccache prerequisite: managed Linux launcher and positive controller interval")
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := launcher.Ensure(ctx, false, env); err != nil {
			return err
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// GuestContext is called inside the Linux guest after executable/root admission.
// Controllers and jobs use the same filesystem namespace, without a host socket.
func (p DesktopPlan) GuestContext(executable sccache.ExecutableIdentity, roots []string, budget uint64) (sccache.Context, error) {
	c := sccache.Context{PhysicalCache: p.GuestCache, Version: p.version, Realm: sccache.DesktopLinux, Executable: executable, Roots: roots, BudgetBytes: budget}
	if _, err := c.Plan(); err != nil {
		return sccache.Context{}, err
	}
	return c, nil
}
