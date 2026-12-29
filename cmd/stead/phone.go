package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/phonegateway"
	"github.com/nickspopov/stead/internal/qrcode"
	"github.com/nickspopov/stead/internal/service"
)

const phoneUsage = `Usage: stead phone pair [--listen IP[:PORT]] [--root ROOT]
       stead phone status [--json] [--root ROOT]
       stead phone revoke [--root ROOT]

Connects the Stead iPhone app to every agent of a host over the local network.
pair shows a QR code for the app and asks you to approve the iPhone; the host
must run. IP is this computer's address in the phone's network; it may be left
out when there is only one. Keep it the same (a DHCP reservation): the iPhone
remembers it. One iPhone at a time; revoke takes its access away, also while
the host is stopped. ROOT defaults to $STEAD_ROOT, else ~/.stead.`

func phoneCommand(args []string, in io.Reader, out, diagnostic io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(out, phoneUsage)
		return nil
	}
	action := args[0]
	flags := flag.NewFlagSet("phone "+action, flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	flags.Usage = func() { fmt.Fprintln(diagnostic, phoneUsage) }
	root := flags.String("root", defaultRoot(), "Stead root")
	var listen string
	var asJSON bool
	switch action {
	case "pair":
		flags.StringVar(&listen, "listen", "", "address of this computer in the phone's network")
	case "status":
		flags.BoolVar(&asJSON, "json", false, "print JSON")
	case "revoke":
	default:
		return fmt.Errorf("unknown phone command %q; see stead phone --help", action)
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	var empty error
	flags.Visit(func(f *flag.Flag) {
		if f.Value.String() == "" {
			empty = fmt.Errorf("--%s is empty; omit it to use the default", f.Name)
		}
	})
	if empty != nil {
		return empty
	}
	if !isHostRoot(*root) {
		return fmt.Errorf("%s is not the root of a stead host (no host.json)", *root)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	switch action {
	case "pair":
		return pairPhone(ctx, *root, listen, in, out)
	case "status":
		return phoneStatus(ctx, *root, asJSON, out)
	}
	return revokePhone(ctx, *root, out)
}

// phoneError explains the answer of a host that runs a release without the phone routes.
func phoneError(err error) error {
	var refused *localclient.Error
	if errors.As(err, &refused) {
		if refused.Status == 404 {
			return errors.New("the running host is older than this command; restart it: stead host restart")
		}
		return errors.New(refused.Message)
	}
	return err
}

func pairPhone(ctx context.Context, root, listen string, in io.Reader, out io.Writer) error {
	client := hostAPI(ctx, root)
	if client == nil {
		return fmt.Errorf("the host of %s is not running; start it with stead host start", root)
	}
	defer client.Close()
	return pairWith(ctx, client, listen, in, out)
}

func pairWith(ctx context.Context, client *localclient.Client, listen string, in io.Reader, out io.Writer) error {
	pairing, err := client.PairPhone(ctx, listen)
	if err != nil {
		return phoneError(err)
	}
	approved := false
	defer func() {
		if !approved {
			// ctx may be over: the owner pressed Ctrl-C.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if client.CancelPhonePairing(ctx, pairing.Pairing) != nil {
				fmt.Fprintln(out, "The host did not confirm the end of this pairing; it ends by itself within minutes.")
			}
		}
	}()
	modules, err := qrcode.Encode(pairing.QR)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, qrcode.Terminal(modules))
	fmt.Fprintf(out, "In Stead on the iPhone, tap Scan code. Both devices must be on the same network.\nThe code works until %s. If it does not fit, make this window larger and run the command again.\n", pairing.ExpiresAt.Local().Format("15:04"))
	phone, err := follow(ctx, client, pairing.Pairing, localapi.PhoneWaiting)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "\nAn iPhone scanned the code. Approve it only if it shows exactly this code:  %s\nIt will read and write to every agent of this host.\nApprove? [y/N] ", phone.Code)
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(in).ReadString('\n')
		answer <- strings.ToLower(strings.TrimSpace(line))
	}()
	// The question ends with the invitation, not only with an answer.
	over := make(chan error, 1)
	watch, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		_, err := follow(watch, client, pairing.Pairing, localapi.PhonePending)
		over <- err
	}()
	select {
	case err := <-over:
		fmt.Fprintln(out)
		return err
	case text := <-answer:
		if text != "y" && text != "yes" {
			return errors.New("not approved; no iPhone was paired")
		}
	}
	if phone, err = client.ApprovePhone(ctx, pairing.Pairing, phone.Code); err != nil {
		var refused *localclient.Error
		if !errors.As(err, &refused) {
			approved = true // unknown: do not withdraw what may be a paired phone
			return fmt.Errorf("the host did not answer; check with stead phone status: %w", err)
		}
		return phoneError(err)
	}
	approved = true
	fmt.Fprintf(out, "Paired. On the iPhone, tap Check connection and confirm with Face ID.\nIt connects to %s, also after a restart. stead phone revoke takes the access away.\n", phone.Listen)
	return nil
}

// follow waits while the invitation id is in state. It returns the phone once
// it has scanned the code, and an error when the invitation is over.
func follow(ctx context.Context, client *localclient.Client, id, state string) (localapi.Phone, error) {
	for {
		phone, err := client.Phone(ctx)
		switch {
		case ctx.Err() != nil:
			return phone, errors.New("cancelled; no iPhone was paired")
		case err != nil:
			return phone, phoneError(err)
		case phone.Pairing != id:
			return phone, errors.New("the code expired, was withdrawn or was replaced; run the command again")
		case phone.State != state:
			return phone, nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func phoneStatus(ctx context.Context, root string, asJSON bool, out io.Writer) error {
	client := hostAPI(ctx, root)
	var phone localapi.Phone
	var err error
	if client != nil {
		defer client.Close()
		phone, err = client.Phone(ctx)
		err = phoneError(err)
	} else {
		phone, err = phonegateway.ReadStatus(root)
	}
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(out).Encode(phone)
	}
	switch phone.State {
	case localapi.PhoneOff:
		fmt.Fprintln(out, "No iPhone is paired. Pair one with: stead phone pair")
	case localapi.PhoneWaiting, localapi.PhonePending:
		fmt.Fprintf(out, "Pairing is open on %s.\n", phone.Listen)
	case localapi.PhonePaired:
		connected := "not connected now"
		if client == nil {
			connected = "the host is not running"
		} else if phone.Connected {
			connected = "connected"
		}
		fmt.Fprintf(out, "iPhone %s, paired %s, on %s: %s\n", phone.Code, phone.PairedAt.Local().Format(time.DateTime+" MST"), phone.Listen, connected)
	default:
		fmt.Fprintln(out, "Unknown. No iPhone has access. stead phone revoke removes the stored pairing.")
	}
	if phone.Error != "" {
		fmt.Fprintln(out, "Problem:", phone.Error)
	}
	return nil
}

// revokePhone goes through the running host, which cuts the connection. Without
// one it removes the record under the host's lock, so that no host starts meanwhile.
func revokePhone(ctx context.Context, root string, out io.Writer) error {
	client := hostAPI(ctx, root)
	if client != nil {
		defer client.Close()
		if _, err := client.RevokePhone(ctx); err != nil {
			return phoneError(err)
		}
	} else {
		owner, err := service.Acquire(root)
		if errors.Is(err, service.ErrOwned) {
			return errors.New("the host is starting, stopping or not answering, and nothing was changed; try again, or stop it with stead host stop and revoke then")
		}
		if err != nil {
			return err
		}
		defer owner.Close()
		if err = phonegateway.Forget(root); err != nil {
			return err
		}
	}
	fmt.Fprintln(out, "No iPhone has access now.")
	return nil
}
