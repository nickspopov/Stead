// Package phonegateway connects one iPhone on the local network to a host: the
// owner pairs it with a QR code and approves it on this computer, and it gets a
// fixed part of the local API. Without a paired phone no port is open.
package phonegateway

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

const (
	// scanLife bounds the wait for the phone, and then again the wait for the owner's approval.
	scanLife    = 5 * time.Minute
	nonceLife   = 45 * time.Second
	sessionLife = 15 * time.Minute
	// farewell keeps answering a phone whose session was revoked, but only with
	// refusals: it locks at once instead of showing what it has as offline.
	farewell = 10 * time.Second
)

// Refusal is why the owner's request was not carried out, in words for the owner.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// Config wires a Service.
type Config struct {
	// Root of the host; see Dir.
	Root string
	// API serves /v1/ without its Unix peer guard (apiserver.NewHostGatewayHandler).
	API http.Handler
	// Ready reports that the API can answer: at least one agent runs.
	Ready func() bool
}

// Service is the gateway of one host. mu guards everything below it; closing a
// line under mu is safe because a line never waits for a request.
type Service struct {
	Config
	dir   string
	now   func() time.Time
	retry time.Duration
	tick  time.Duration
	leave time.Duration

	mu      sync.Mutex
	ctx     context.Context
	end     context.CancelFunc
	problem string // the record cannot be read or removed: nobody gets access
	trust   *trust
	pairing *pairing
	line    *line // open while trust or pairing is set, and during farewell

	nonce       []byte // the one outstanding challenge, nil when used
	nonceExpiry time.Time
	session     *session
}

// pairing is an invitation on the owner's screen; it is never stored.
type pairing struct {
	identity
	id      string // for the owner's commands: one must not act on the invitation of another
	invite  []byte
	expires time.Time
	phone   *device // the first phone that scanned it
}

// New returns a service that does nothing until Start.
func New(config Config) (*Service, error) {
	dir, err := Dir(config.Root)
	if err != nil {
		return nil, err
	}
	// Wall clock without the monotonic reading, so that expiry also counts time asleep.
	now := func() time.Time { return time.Now().Round(0) }
	return &Service{Config: config, dir: dir, now: now, retry: listenRetry, tick: time.Second, leave: farewell}, nil
}

// Start opens the port when a phone is paired.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctx, s.end = context.WithCancel(ctx)
	t, err := load(s.dir)
	if err != nil {
		s.problem = err.Error()
		return
	}
	if t != nil {
		s.trust = t
		s.line = openLine(s.ctx, t.identity, nil, s, s.retry)
	}
}

// Close ends the session and closes the port; a paired phone stays paired.
func (s *Service) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.end()
	s.endSession()
	s.pairing = nil
	s.closeLine()
}

// closed reports that the host stops. The record then belongs to the next
// owner of the root, so a request that arrives late must not write it.
func (s *Service) closed() bool { return s.ctx.Err() != nil }

const errClosed = Refusal("the host is stopping; nothing was changed")

func (s *Service) closeLine() {
	if s.line != nil {
		s.line.close()
		s.line = nil
	}
}

// Status tells the owner what is paired.
func (s *Service) Status() localapi.Phone {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status()
}

func (s *Service) status() localapi.Phone {
	s.expire()
	var view localapi.Phone
	switch {
	case s.problem != "":
		view = localapi.Phone{State: localapi.PhoneUnknown, Error: s.problem}
	case s.trust != nil:
		view = s.trust.view()
		view.Connected = s.session != nil
	case s.pairing == nil:
		view = localapi.Phone{State: localapi.PhoneOff}
	case s.pairing.phone == nil:
		view = localapi.Phone{State: localapi.PhoneWaiting, Pairing: s.pairing.id, Listen: s.pairing.addr.String()}
	default:
		view = localapi.Phone{State: localapi.PhonePending, Pairing: s.pairing.id, Listen: s.pairing.addr.String(), Code: s.pairing.phone.code()}
	}
	if s.line != nil && view.Listen != "" {
		view.Error = s.line.problem()
	}
	return view
}

func (t *trust) view() localapi.Phone {
	return localapi.Phone{State: localapi.PhonePaired, Listen: t.addr.String(), Code: t.code(), PairedAt: &t.paired}
}

// ReadStatus is Status for a host that does not run.
func ReadStatus(root string) (localapi.Phone, error) {
	dir, err := Dir(root)
	if err != nil {
		return localapi.Phone{}, err
	}
	t, err := load(dir)
	if err != nil {
		return localapi.Phone{State: localapi.PhoneUnknown, Error: err.Error()}, nil
	}
	if t == nil {
		return localapi.Phone{State: localapi.PhoneOff}, nil
	}
	return t.view(), nil
}

// Forget is Revoke for a host that does not run. The caller holds the root's owner lock.
func Forget(root string) error {
	dir, err := Dir(root)
	if err != nil {
		return err
	}
	if err = remove(dir); err != nil {
		return Refusal(unremoved(dir, err))
	}
	return nil
}

// Pair opens the port and returns the text of the QR code. A new invitation replaces an open one.
func (s *Service) Pair(address string) (localapi.PhonePairing, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	var none localapi.PhonePairing
	switch {
	case s.closed():
		return none, errClosed
	case s.problem != "":
		return none, Refusal("the stored pairing is not usable; run stead phone revoke first: " + s.problem)
	case s.trust != nil:
		return none, Refusal("an iPhone is already paired (" + s.trust.code() + "); run stead phone revoke first")
	}
	addr, err := parseListen(address)
	if err != nil {
		return none, Refusal(err.Error())
	}
	s.pairing = nil
	s.closeLine()
	listener, err := listen(addr)
	if err != nil {
		return none, Refusal(err.Error())
	}
	addr = netip.AddrPortFrom(addr.Addr(), uint16(listener.Addr().(*net.TCPAddr).Port))
	id, err := createIdentity(addr, s.now())
	if err != nil {
		listener.Close()
		return none, err
	}
	p := &pairing{identity: id, id: rand.Text(), invite: random32(), expires: s.now().Add(scanLife)}
	qr, err := json.Marshal(struct {
		V      int    `json:"v"`
		Host   string `json:"host"`
		Port   uint16 `json:"port"`
		Pin    string `json:"pin"`
		Invite string `json:"invite"`
	}{1, addr.Addr().String(), addr.Port(), encode(id.pin[:]), encode(p.invite)})
	if err != nil {
		listener.Close()
		return none, err
	}
	s.pairing = p
	s.line = openLine(s.ctx, id, listener, s, s.retry)
	go s.expireDuring(s.line.done)
	return localapi.PhonePairing{Pairing: p.id, QR: string(qr), ExpiresAt: p.expires}, nil
}

// Approve trusts the phone that shows code on the invitation id. Only then something is stored.
func (s *Service) Approve(id, code string) (localapi.Phone, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	p := s.pairing
	if s.closed() {
		return localapi.Phone{}, errClosed
	}
	if p == nil || p.id != id || p.phone == nil {
		return localapi.Phone{}, Refusal("no iPhone waits for this approval any more")
	}
	if code != p.phone.code() {
		return localapi.Phone{}, Refusal("the code is not the one of the waiting iPhone")
	}
	t := &trust{p.identity, *p.phone, s.now().UTC().Truncate(time.Second)}
	if err := save(s.dir, t); err != nil {
		// A record that did reach the disk would count after a restart.
		if left := remove(s.dir); left != nil {
			s.stopPairing()
			return localapi.Phone{}, s.unremoved(left)
		}
		return localapi.Phone{}, Refusal(fmt.Sprintf("the pairing could not be stored: %v", err))
	}
	s.trust, s.pairing = t, nil
	return s.status(), nil
}

// Cancel withdraws the invitation id. It leaves a paired phone and any other invitation alone.
func (s *Service) Cancel(id string) localapi.Phone {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pairing != nil && s.pairing.id == id {
		s.stopPairing()
	}
	return s.status()
}

// unremoved keeps everybody out until the owner has removed the record.
func (s *Service) unremoved(err error) Refusal {
	s.problem = unremoved(s.dir, err)
	return Refusal(s.problem)
}

func unremoved(dir string, err error) string {
	return fmt.Sprintf("the stored pairing could not be removed. Delete %s yourself, or the iPhone may have access after the next start of the host: %v", dir, err)
}

func (s *Service) stopPairing() {
	if s.pairing != nil {
		s.pairing = nil
		s.closeLine()
	}
}

// Revoke takes the access away first and then removes the record, so a failure
// to write never leaves the phone connected.
func (s *Service) Revoke() (localapi.Phone, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed() {
		return localapi.Phone{}, errClosed
	}
	connected := s.session != nil
	s.endSession()
	s.trust, s.pairing, s.nonce = nil, nil, nil
	if connected {
		last := s.line
		time.AfterFunc(s.leave, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.line == last {
				s.closeLine()
			}
		})
	} else {
		s.closeLine()
	}
	if err := remove(s.dir); err != nil {
		return localapi.Phone{}, s.unremoved(err)
	}
	s.problem = ""
	return s.status(), nil
}

// expire ends what is over. mu must be held.
func (s *Service) expire() {
	if s.session != nil && !s.now().Before(s.session.expires) {
		s.endSession()
	}
	if s.pairing != nil && !s.now().Before(s.pairing.expires) {
		s.stopPairing()
	}
}

// expireDuring applies expiry without a request until done closes.
func (s *Service) expireDuring(done <-chan struct{}) {
	ticker := time.NewTicker(s.tick)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			s.mu.Lock()
			s.expire()
			over := s.pairing == nil && s.session == nil
			s.mu.Unlock()
			if over {
				return
			}
		}
	}
}

func random32() []byte {
	raw := make([]byte, 32)
	rand.Read(raw)
	return raw
}

func equal(a, b []byte) bool { return subtle.ConstantTimeCompare(a, b) == 1 }
