//go:build windows

package platform

import (
	"context"
	"log/slog"
	"time"

	"golang.org/x/sys/windows/svc"
)

// IsWindowsService reports whether the process was started by the Windows
// Service Control Manager.
func IsWindowsService() bool {
	ok, err := svc.IsWindowsService()
	return err == nil && ok
}

// RunWindowsService executes run under the Windows service lifecycle.
func RunWindowsService(name string, run func(context.Context) error) error {
	return svc.Run(name, &serviceHandler{run: run})
}

type serviceHandler struct {
	run func(context.Context) error
}

func (h *serviceHandler) Execute(_ []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- h.run(ctx)
	}()

	changes <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}

	stop := func() (bool, uint32) {
		slog.Default().Info("windows service stop requested")
		changes <- svc.Status{State: svc.StopPending}
		cancel()
		select {
		case err := <-errCh:
			if err != nil {
				slog.Default().Error("service stopped with error", "error", err)
				return true, 1
			}
			return false, 0
		case <-time.After(20 * time.Second):
			slog.Default().Error("timed out waiting for graceful shutdown")
			return true, 2
		}
	}

	for {
		select {
		case request, ok := <-requests:
			if !ok {
				return stop()
			}
			switch request.Cmd {
			case svc.Interrogate:
				changes <- request.CurrentStatus
			case svc.Stop, svc.Shutdown:
				return stop()
			}
		case err := <-errCh:
			if err != nil {
				slog.Default().Error("service exited with error", "error", err)
				return true, 1
			}
			return false, 0
		}
	}
}
