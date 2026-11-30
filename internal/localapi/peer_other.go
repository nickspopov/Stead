//go:build !darwin && !linux

package localapi

import (
	"errors"
	"net"
)

func peerUID(*net.UnixConn) (uint32, error) {
	return 0, errors.New("peer credentials are unsupported on this platform")
}
