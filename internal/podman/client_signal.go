package podman

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

type commandSignal struct{ signal os.Signal }

func (s commandSignal) Error() string { return s.signal.String() + " signal received" }

// Interrupted reports whether CommandContext received an interrupt.
func Interrupted(ctx context.Context) bool {
	cause, ok := context.Cause(ctx).(commandSignal)
	return ok && cause.signal == os.Interrupt
}

// CommandContext cancels on interrupt or termination while retaining the
// specific signal so an attached Client can pass it to the workload.
func CommandContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case received := <-signals:
			cancel(commandSignal{signal: received})
		case <-ctx.Done():
		}
	}()
	return ctx, func() {
		signal.Stop(signals)
		cancel(nil)
	}
}
