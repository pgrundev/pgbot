package conn

import (
	"context"
	"net"
	"sync/atomic"
)

var dialSocket atomic.Pointer[string]

// SetDialSocket makes every subsequent connection of this process, cancel
// requests included, go through the Unix socket at path, where a forwarder
// connects it to the database. As with the SSH tunnel, the connection string
// keeps naming the real host, so TLS verification does not change. There is no
// fallback to a direct connection. "" connects directly.
func SetDialSocket(path string) { dialSocket.Store(&path) }

func socketDialFunc() func(context.Context, string, string) (net.Conn, error) {
	p := dialSocket.Load()
	if p == nil || *p == "" {
		return nil
	}
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", *p)
	}
}
