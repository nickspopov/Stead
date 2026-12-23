package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/nickspopov/stead/internal/webgateway"
)

// webConfig is config.json "web"; the gateway is off unless Listen is set.
// Origin is the browser origin when a TLS proxy (tailscale serve) fronts it.
type webConfig struct {
	Listen string `json:"listen"`
	Origin string `json:"origin,omitempty"`
}

const webUsage = "usage: stead web token create|list|revoke [--home PATH | --root PATH] [NAME]\nAn agent under a host root uses the root's tokens."

func webCommand(args []string) error { return webCommandIO(args, os.Stdout) }

func webCommandIO(args []string, out io.Writer) error {
	if len(args) < 2 || args[0] != "token" {
		return errors.New(webUsage)
	}
	action := args[1]
	flags := flag.NewFlagSet("web token "+action, flag.ContinueOnError)
	home := flags.String("home", defaultHome(), "agent home")
	root := flags.String("root", "", "Stead root served by stead host; its tokens are <root>/web-tokens.json")
	// Flags may come before or after NAME.
	var names []string
	rest := args[2:]
	for {
		if err := flags.Parse(rest); err != nil {
			return err
		}
		if flags.NArg() == 0 {
			break
		}
		names = append(names, flags.Arg(0))
		rest = flags.Args()[1:]
	}
	if *root != "" {
		home = root
	} else if hostRoot, hosted := hostedRoot(*home); hosted {
		home = &hostRoot // the host serves one gateway, with the root's tokens
	}
	switch {
	case action == "list" && len(names) == 0:
		tokens, err := webgateway.ListTokens(*home)
		if err != nil {
			return err
		}
		if len(tokens) == 0 {
			fmt.Fprintln(out, "No web tokens.")
		}
		for _, t := range tokens {
			fmt.Fprintf(out, "%s\tcreated %s\n", t.Name, t.Created.Local().Format(time.DateTime+" MST"))
		}
		return nil
	case action == "create" && len(names) == 1:
		token, err := webgateway.CreateToken(*home, names[0])
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Web token %q for the sign-in page of the web gateway (stead status shows its address).\nShown once; only its hash is stored:\n%s\n", names[0], token)
		return nil
	case action == "revoke" && len(names) == 1:
		if err := webgateway.RevokeToken(*home, names[0]); err != nil {
			return err
		}
		fmt.Fprintf(out, "Revoked web token %q.\n", names[0])
		return nil
	}
	return errors.New(webUsage)
}

// serveWeb starts the single-home gateway; Close drops open event streams.
func (d *daemonRuntime) serveWeb(web webConfig, api http.Handler) error {
	server, err := startWeb(web, d.home, d.config.Repository, api)
	if err != nil {
		return err
	}
	d.defer_("web gateway", func() { server.Close() })
	return nil
}

// startWeb serves the HTTP gateway over api with the device tokens in
// tokensHome (a home, or the root for stead host) and the built frontend of repository.
func startWeb(web webConfig, tokensHome, repository string, api http.Handler) (*http.Server, error) {
	listener, err := net.Listen("tcp", web.Listen)
	if err != nil {
		return nil, fmt.Errorf("web gateway: %w", err)
	}
	addr := listener.Addr().(*net.TCPAddr)
	if !addr.IP.IsLoopback() && !tailnet.Contains(addr.IP) {
		fmt.Fprintf(os.Stderr, "Warning: the web gateway listens on %s, beyond loopback and Tailscale; device tokens cross the network in plain HTTP.\n", addr)
	}
	static := os.DirFS(filepath.Join(repository, "desktop", "frontend", "dist"))
	handler := webgateway.New(webgateway.Config{Home: tokensHome, API: api, Static: static, CookieName: fmt.Sprintf("stead_web_%d", addr.Port), Origin: web.Origin})
	// No WriteTimeout: the event stream is long-lived.
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}
	go server.Serve(listener)
	fmt.Fprintf(os.Stderr, "Web gateway listening on http://%s\n", addr)
	return server, nil
}

const webRetry = 15 * time.Second

// hostWeb is the gateway of a host. A failed listen never ends the host: it is
// logged, reported in the status and retried, because the address may be busy
// or (a VPN address after login) not exist yet.
type hostWeb struct {
	retry time.Duration

	mu    sync.Mutex
	state *webStatus // nil: no gateway configured
}

// webStatus is details.web of a host's service status.
type webStatus struct {
	Listen string `json:"listen"`
	Error  string `json:"error,omitempty"`
}

func (w *hostWeb) status() *webStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state
}

// serve makes the first attempt before it returns. The channel closes after
// ctx has ended and the server is closed.
func (w *hostWeb) serve(ctx context.Context, listen string, start func() (*http.Server, error)) <-chan struct{} {
	last := ""
	attempt := func() *http.Server {
		server, err := start()
		state := &webStatus{Listen: listen}
		if err != nil {
			state.Error = err.Error()
			if errors.Is(err, syscall.EADDRINUSE) {
				state.Error = listen + " is in use by another program"
			}
			if state.Error != last {
				fmt.Fprintf(os.Stderr, "stead host: running without the web gateway, retrying every %s: %s\n", w.retry, state.Error)
			}
		}
		last = state.Error
		w.mu.Lock()
		w.state = state
		w.mu.Unlock()
		return server
	}
	server := attempt()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for server == nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(w.retry):
				server = attempt()
			}
		}
		<-ctx.Done()
		server.Close()
	}()
	return stopped
}

// tailnet is Tailscale's CGNAT range of node addresses.
var tailnet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}
