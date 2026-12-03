package project

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

type initializationSignal struct{ signal syscall.Signal }

func (err initializationSignal) Error() string {
	return fmt.Sprintf("initialization interrupted by %s", err.signal)
}
func (err initializationSignal) SignalExitCode() int { return 128 + int(err.signal) }

func initializationContext() (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(context.Background())
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case received := <-signals:
			cancel(initializationSignal{received.(syscall.Signal)})
		case <-ctx.Done():
		}
	}()
	return ctx, func() { signal.Stop(signals); cancel(nil) }
}
