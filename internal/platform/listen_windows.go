//go:build windows

package platform

import (
	"context"
	"fmt"
	"net"
	"syscall"

	"golang.org/x/sys/windows"
)

// SO_EXCLUSIVEADDRUSE is not exported by x/sys/windows.
const soExclusiveAddrUse = 0xFFFFFFFB

// ListenTCP opens an exclusive TCP listener on all interfaces. Windows allows
// another socket to bind the same port when the first socket set
// SO_REUSEADDR, which silently sends part of the connections to the wrong
// process. SO_EXCLUSIVEADDRUSE turns that conflict into an explicit bind
// error instead.
func ListenTCP(ctx context.Context, port int) (net.Listener, error) {
	config := net.ListenConfig{
		Control: func(_, _ string, conn syscall.RawConn) error {
			var sockErr error
			if err := conn.Control(func(fd uintptr) {
				sockErr = windows.SetsockoptInt(
					windows.Handle(fd), windows.SOL_SOCKET, soExclusiveAddrUse, 1)
			}); err != nil {
				return err
			}
			return sockErr
		},
	}
	return config.Listen(ctx, "tcp", fmt.Sprintf(":%d", port))
}
