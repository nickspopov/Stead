package phonegateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

// DefaultPort is below the ports that systems hand out themselves, so it is still free after a restart.
const DefaultPort = 7832

const (
	listenRetry = 15 * time.Second
	// maxConnections protects the host, which shares the process: one phone needs a handful.
	maxConnections = 64
)

// checkAddress admits a private IPv4 address of a local network, and loopback for a client on this computer.
func checkAddress(addr netip.Addr) error {
	if !addr.Is4() || !addr.IsPrivate() && !addr.IsLoopback() {
		return fmt.Errorf("%s is not a private IPv4 address of a local network", addr)
	}
	return nil
}

// parseListen reads "IP", "IP:PORT" or "" for the only local network address of this computer.
// Port 0 takes a free port, which the pairing then keeps.
func parseListen(text string) (netip.AddrPort, error) {
	if text == "" {
		addr, err := localAddress()
		return netip.AddrPortFrom(addr, DefaultPort), err
	}
	if !strings.Contains(text, ":") {
		text = fmt.Sprintf("%s:%d", text, DefaultPort)
	}
	addr, err := netip.ParseAddrPort(text)
	if err != nil {
		return addr, fmt.Errorf("%q is not IP or IP:PORT", text)
	}
	if port := addr.Port(); port != 0 && port < 1024 {
		return addr, fmt.Errorf("port %d is reserved; use 1024 or higher", port)
	}
	return addr, checkAddress(addr.Addr())
}

func localAddress() (netip.Addr, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return netip.Addr{}, err
	}
	var found []netip.Addr
	var names []string
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		addresses, err := i.Addrs()
		if err != nil {
			return netip.Addr{}, err
		}
		for _, a := range addresses {
			if prefix, err := netip.ParsePrefix(a.String()); err == nil && prefix.Addr().Is4() && prefix.Addr().IsPrivate() {
				found = append(found, prefix.Addr())
				names = append(names, fmt.Sprintf("%s (%s)", prefix.Addr(), i.Name))
			}
		}
	}
	switch len(found) {
	case 0:
		return netip.Addr{}, errors.New("this computer has no private IPv4 address; connect it to the local network")
	case 1:
		return found[0], nil
	}
	return netip.Addr{}, fmt.Errorf("this computer has several local addresses; choose the one of the phone's network with --listen: %s", strings.Join(names, ", "))
}

// line keeps one identity reachable until it is closed.
type line struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu  sync.Mutex
	err string // why it does not listen now
}

func listen(addr netip.AddrPort) (net.Listener, error) {
	listener, err := net.Listen("tcp4", addr.String())
	if errors.Is(err, syscall.EADDRINUSE) {
		return nil, fmt.Errorf("%s is in use by another program", addr)
	}
	if errors.Is(err, syscall.EADDRNOTAVAIL) {
		return nil, fmt.Errorf("%s is not an address of this computer now", addr)
	}
	return listener, err
}

// openLine serves id on listener. Without one, or when it fails, it tries to
// listen again: after a restart the network may come up later than the host.
func openLine(ctx context.Context, id identity, listener net.Listener, handler http.Handler, retry time.Duration) *line {
	ctx, cancel := context.WithCancel(ctx)
	l := &line{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(l.done)
		for {
			var err error
			if listener == nil {
				listener, err = listen(id.addr)
			}
			l.report(err)
			if err == nil {
				server := newServer(id, handler)
				stop := context.AfterFunc(ctx, func() { server.Close() })
				err = server.ServeTLS(&guardedListener{listener, make(chan struct{}, maxConnections)}, "", "")
				stop()
				server.Close()
				listener.Close()
				listener = nil
				if ctx.Err() == nil {
					l.report(err)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(retry):
			}
		}
	}()
	return l
}

func (l *line) report(err error) {
	text := ""
	if err != nil {
		text = err.Error()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if text != "" && text != l.err {
		fmt.Fprintf(os.Stderr, "stead host: the iPhone gateway does not listen, retrying: %s\n", text)
	}
	l.err = text
}

func (l *line) problem() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

// close returns when the port is closed and every connection is cut.
func (l *line) close() {
	l.cancel()
	<-l.done
}

func newServer(id identity, handler http.Handler) *http.Server {
	server := &http.Server{
		Handler:  handler,
		ErrorLog: log.New(io.Discard, "", 0), // anyone on the network can cause these lines
		// For pairing; serveAPI sets its own.
		ReadTimeout:    10 * time.Second,
		WriteTimeout:   10 * time.Second,
		IdleTimeout:    30 * time.Second,
		MaxHeaderBytes: 8 << 10,
		Protocols:      new(http.Protocols),
		TLSConfig: &tls.Config{
			MinVersion:             tls.VersionTLS13,
			Certificates:           []tls.Certificate{id.cert},
			SessionTicketsDisabled: true,
		},
	}
	// HTTP/1.1 only: a deadline of one request must not reach another.
	server.Protocols.SetHTTP1(true)
	return server
}

// guardedListener drops peers from outside the local network, for example
// through a forwarded port, and connections beyond maxConnections.
type guardedListener struct {
	net.Listener
	slots chan struct{}
}

func (g *guardedListener) Accept() (net.Conn, error) {
	for {
		conn, err := g.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if !localPeer(conn.RemoteAddr()) {
			conn.Close()
			continue
		}
		select {
		case g.slots <- struct{}{}:
			return &guardedConn{Conn: conn, release: sync.OnceFunc(func() { <-g.slots })}, nil
		default:
			conn.Close()
		}
	}
}

func localPeer(addr net.Addr) bool {
	peer, err := netip.ParseAddrPort(addr.String())
	return err == nil && checkAddress(peer.Addr().Unmap()) == nil
}

type guardedConn struct {
	net.Conn
	release func()
}

func (c *guardedConn) Close() error {
	defer c.release()
	return c.Conn.Close()
}
