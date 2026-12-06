//go:build !windows

package cli_test

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/cli"
)

func TestSignalContextCancelsThenReleasesHandler(t *testing.T) {
	ctx, stop := cli.SignalContext(context.Background())
	defer stop()
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("context not cancelled by SIGINT")
	}
	// Let the helper release its handler.
	time.Sleep(200 * time.Millisecond)
	// Our own channel keeps the process alive when the second SIGINT arrives,
	// and proves the helper no longer owns the signal: it was not swallowed.
	probe := make(chan os.Signal, 1)
	signal.Notify(probe, os.Interrupt)
	defer signal.Stop(probe)
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case <-probe:
	case <-time.After(5 * time.Second):
		t.Fatal("second SIGINT not delivered to the probe")
	}
}
