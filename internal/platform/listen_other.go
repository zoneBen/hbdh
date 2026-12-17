//go:build !windows

package platform

import (
	"context"
	"fmt"
	"net"
)

// ListenTCP opens a TCP listener on all interfaces.
func ListenTCP(ctx context.Context, port int) (net.Listener, error) {
	return (&net.ListenConfig{}).Listen(ctx, "tcp", fmt.Sprintf(":%d", port))
}
