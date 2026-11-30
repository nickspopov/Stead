package localapi

import (
	"context"
	"errors"
	"net"
	"os"
)

type peerKey struct{}
type peerCheck struct{ err error }

// ConnContext is installed as http.Server.ConnContext on the owner's Unix
// listener. It records whether the peer has the daemon's UID; Handler rejects
// every request on a connection without that record, so a server that forgets
// to install it fails closed.
func ConnContext(ctx context.Context, conn net.Conn) context.Context {
	return context.WithValue(ctx, peerKey{}, peerCheck{VerifyPeer(conn)})
}

// VerifyPeer checks that the other end of a Unix connection runs as this
// process's UID. The server checks clients; clients check the server.
func VerifyPeer(conn net.Conn) error {
	unix, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("local API requires a Unix socket connection")
	}
	uid, err := peerUID(unix)
	if err != nil {
		return err
	}
	if uid != uint32(os.Getuid()) {
		return errors.New("peer runs as a different user")
	}
	return nil
}

// PeerError returns nil only for a request on a connection whose peer
// ConnContext verified as this process's UID.
func PeerError(ctx context.Context) error {
	check, ok := ctx.Value(peerKey{}).(peerCheck)
	if !ok {
		return errors.New("peer credentials were not verified")
	}
	return check.err
}
