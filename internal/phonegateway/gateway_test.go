package phonegateway

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// rig is a gateway on loopback in front of a fake API, and what a phone knows of it.
type rig struct {
	t       *testing.T
	root    string
	clock   *clock
	service *Service
	api     *fakeAPI
	url     string
	pin     []byte
	pairing string
	invite  string
	client  *http.Client
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, root: filepath.Join(t.TempDir(), "root"), clock: &clock{t: time.Now().Round(0)}, api: newFakeAPI()}
	if err := os.Mkdir(r.root, 0700); err != nil {
		t.Fatal(err)
	}
	r.client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, // replaced by the pin
		VerifyConnection: func(s tls.ConnectionState) error {
			leaf := sha256.Sum256(s.PeerCertificates[0].Raw)
			if s.Version != tls.VersionTLS13 || !bytes.Equal(leaf[:], r.pin) {
				return errors.New("wrong pin or TLS version")
			}
			return nil
		},
	}}}
	t.Cleanup(r.client.CloseIdleConnections)
	r.start(r.root)
	return r
}

// start runs a new service, as after a restart of the host.
func (r *rig) start(root string) {
	r.t.Helper()
	service, err := New(Config{Root: root, API: r.api, Ready: func() bool { return !r.api.away.Load() }})
	if err != nil {
		r.t.Fatal(err)
	}
	service.now, service.retry, service.tick, service.leave = r.clock.now, 10*time.Millisecond, 5*time.Millisecond, 200*time.Millisecond
	service.Start(context.Background())
	r.t.Cleanup(service.Close)
	r.service = service
}

func (r *rig) restart() {
	r.t.Helper()
	r.service.Close()
	r.client.CloseIdleConnections()
	r.start(r.root)
}

func (r *rig) scan() {
	r.t.Helper()
	pairing, err := r.service.Pair("127.0.0.1:0")
	if err != nil {
		r.t.Fatal(err)
	}
	var qr struct {
		V           int
		Host        string
		Port        int
		Pin, Invite string
	}
	if err := json.Unmarshal([]byte(pairing.QR), &qr); err != nil || qr.V != 1 || qr.Host != "127.0.0.1" || qr.Port < 1024 {
		r.t.Fatalf("qr = %s, %v", pairing.QR, err)
	}
	if r.pin, err = decode(qr.Pin, 32); err != nil {
		r.t.Fatal(err)
	}
	r.pairing, r.invite, r.url = pairing.Pairing, qr.Invite, fmt.Sprintf("https://%s:%d", qr.Host, qr.Port)
}

func (r *rig) wantState(state string) localapi.Phone {
	r.t.Helper()
	got := r.service.Status()
	if got.State != state {
		r.t.Fatalf("status = %+v, want %s", got, state)
	}
	return got
}

// post requires the exact status code and body; "" skips the body.
func (r *rig) post(path string, in map[string]string, code int, body string) map[string]any {
	r.t.Helper()
	data, _ := json.Marshal(in)
	response, err := r.client.Post(r.url+path, "application/json", bytes.NewReader(data))
	if err != nil {
		r.t.Fatal(err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	if got := strings.TrimSpace(string(raw)); response.StatusCode != code || body != "" && got != body {
		r.t.Fatalf("%s = %d %s, want %d %s", path, response.StatusCode, got, code, body)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatal(err)
	}
	return out
}

// wantClosed waits until nothing listens on the last port.
func (r *rig) wantClosed() {
	r.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		conn, err := net.Dial("tcp4", strings.TrimPrefix(r.url, "https://"))
		if err != nil {
			return
		}
		conn.Close()
		if time.Now().After(deadline) {
			r.t.Fatal("the port is still open")
		}
	}
}

type testPhone struct {
	key           *ecdsa.PrivateKey
	pub, id, code string
}

func newPhone(t *testing.T) testPhone {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	id := sha256.Sum256(raw)
	return testPhone{key, encode(raw), encode(id[:]), strings.ToUpper(fmt.Sprintf("%x", id))[:8]}
}

func (r *rig) pair(p testPhone, code int, status string) {
	r.t.Helper()
	r.post("/pair", map[string]string{"invite": r.invite, "key": p.pub}, code, `{"status":"`+status+`"}`)
}

func (r *rig) approve(p testPhone) {
	r.t.Helper()
	if got, err := r.service.Approve(r.pairing, p.code); err != nil || got.State != localapi.PhonePaired || got.Code != p.code {
		r.t.Fatalf("approve = %+v, %v", got, err)
	}
}

func (r *rig) nonce(p testPhone) string {
	r.t.Helper()
	return r.post("/challenge", map[string]string{"id": p.id}, 200, "")["nonce"].(string)
}

func (r *rig) sign(p testPhone, nonce string) map[string]string {
	r.t.Helper()
	message := []byte("Stead LAN probe v1\n")
	for _, part := range []string{encode(r.pin), p.id, nonce} {
		raw, err := decode(part, 32)
		if err != nil {
			r.t.Fatal(err)
		}
		message = append(message, raw...)
	}
	digest := sha256.Sum256(message)
	signature, err := ecdsa.SignASN1(rand.Reader, p.key, digest[:])
	if err != nil {
		r.t.Fatal(err)
	}
	return map[string]string{"id": p.id, "nonce": nonce, "signature": encode(signature)}
}

// unlock is what the app does after Face ID; it returns the session token.
func (r *rig) unlock(p testPhone) string {
	r.t.Helper()
	answer := r.post("/verify", r.sign(p, r.nonce(p)), 200, "")
	token, _ := answer["session"].(string)
	if _, err := decode(token, 32); len(answer) != 3 || answer["status"] != "verified" || answer["protocol"] != 2.0 || err != nil {
		r.t.Fatalf("verify = %v", answer)
	}
	return token
}

func pairedRig(t *testing.T) (*rig, testPhone) {
	t.Helper()
	r, p := newRig(t), newPhone(t)
	r.scan()
	r.pair(p, 200, "pending")
	r.approve(p)
	return r, p
}

const (
	deniedBody      = `{"status":"denied"}`
	expiredBody     = `{"status":"expired"}`
	pendingBody     = `{"status":"pending"}`
	invalidBody     = `{"status":"invalid"}`
	unavailableBody = `{"status":"unavailable"}`
)

func TestOffByDefault(t *testing.T) {
	r := newRig(t)
	if got := r.wantState(localapi.PhoneOff); got != (localapi.Phone{State: localapi.PhoneOff}) || r.service.line != nil {
		t.Fatalf("status = %+v, line %v", got, r.service.line)
	}
	r.scan()
	r.wantState(localapi.PhoneWaiting)
	if _, err := os.Stat(r.service.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an invitation was stored: %v", err)
	}
	if got := r.service.Cancel(r.pairing); got.State != localapi.PhoneOff {
		t.Fatalf("after cancel: %+v", got)
	}
	r.wantClosed()
}

func TestPairApproveRestartRevoke(t *testing.T) {
	r, p := newRig(t), newPhone(t)
	r.scan()
	r.pair(p, 200, "pending")
	r.pair(p, 200, "pending") // a repeat after a lost answer
	if got := r.wantState(localapi.PhonePending); got.Code != p.code {
		t.Fatalf("pending = %+v", got)
	}
	r.post("/challenge", map[string]string{"id": p.id}, 409, pendingBody)
	for _, wrong := range []string{"", "00000000", strings.ToLower(p.code) + " ", p.code[:7]} {
		if _, err := r.service.Approve(r.pairing, wrong); err == nil {
			t.Fatalf("approved with %q", wrong)
		}
	}
	r.post("/challenge", map[string]string{"id": p.id}, 409, pendingBody)
	r.approve(p)
	first := r.unlock(p)
	r.wantSession(first, 200)
	if got := r.wantState(localapi.PhonePaired); !got.Connected {
		t.Fatalf("paired = %+v", got)
	}

	r.restart()
	if got := r.wantState(localapi.PhonePaired); got.Connected {
		t.Fatal("a session survived the restart")
	}
	r.untilListening()
	r.wantSession(first, 401)
	r.unlock(p) // the same QR code, key and pin

	if got, err := r.service.Revoke(); err != nil || got.State != localapi.PhoneOff {
		t.Fatalf("revoke = %+v, %v", got, err)
	}
	r.wantClosed()
	if _, err := os.Lstat(r.service.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the record remains: %v", err)
	}
	r.restart()
	r.wantState(localapi.PhoneOff)
	r.wantClosed()

	// A new invitation does not bring the old phone back.
	r.scan()
	r.post("/challenge", map[string]string{"id": p.id}, 403, deniedBody)
}

func (r *rig) untilListening() {
	r.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if conn, err := net.Dial("tcp4", strings.TrimPrefix(r.url, "https://")); err == nil {
			conn.Close()
			return
		}
	}
	r.t.Fatal("the port did not open")
}

// A revoked phone in use gets clear refusals for a moment, then the port closes.
func TestRevokedPhoneIsToldBeforeThePortCloses(t *testing.T) {
	r, p := pairedRig(t)
	token := r.unlock(p)
	signed := r.sign(p, r.nonce(p))
	if _, err := r.service.Revoke(); err != nil {
		t.Fatal(err)
	}
	r.wantSession(token, 401)
	r.want("GET", "/v1/profiles", token, "", 401, "unauthorized")
	r.post("/verify", signed, 403, deniedBody)
	r.post("/challenge", map[string]string{"id": p.id}, 403, deniedBody)
	r.pair(p, 403, "denied")
	r.wantState(localapi.PhoneOff)
	r.wantClosed()
}

func TestOnePhoneAtATime(t *testing.T) {
	r, p := newRig(t), newPhone(t)
	r.scan()
	r.post("/pair", map[string]string{"invite": encode(make([]byte, 32)), "key": p.pub}, 403, deniedBody)
	r.wantState(localapi.PhoneWaiting)
	r.pair(p, 200, "pending")
	r.pair(newPhone(t), 403, "denied")
	r.approve(p)
	r.pair(p, 200, "pending") // its first answer was lost
	r.pair(newPhone(t), 410, "expired")
	if _, err := r.service.Pair("127.0.0.1:0"); err == nil || !strings.Contains(err.Error(), "already paired") {
		t.Fatalf("second pairing: %v", err)
	}
	r.service.Cancel(r.pairing) // ends invitations only
	r.unlock(p)
}

func TestInvitationExpires(t *testing.T) {
	r, p := newRig(t), newPhone(t)
	r.scan()
	r.clock.advance(scanLife - time.Second)
	r.pair(p, 200, "pending")
	r.clock.advance(scanLife - time.Second) // the owner gets a time of his own
	r.wantState(localapi.PhonePending)
	r.clock.advance(time.Second)
	r.wantClosed() // without any request
	r.wantState(localapi.PhoneOff)
	if _, err := r.service.Approve(r.pairing, p.code); err == nil {
		t.Fatal("approved after the end")
	}

	r.scan()
	old := r.invite
	r.scan()
	r.post("/pair", map[string]string{"invite": old, "key": p.pub}, 403, deniedBody)
}

// Two terminals: what the owner answers in one never concerns the invitation of the other.
func TestCommandsNameTheirInvitation(t *testing.T) {
	r, p := newRig(t), newPhone(t)
	r.scan()
	first := r.pairing
	r.scan()
	r.pair(p, 200, "pending")
	if got := r.service.Cancel(first); got.State != localapi.PhonePending || got.Pairing != r.pairing {
		t.Fatalf("after the old cancel: %+v", got)
	}
	for _, id := range []string{first, ""} {
		if _, err := r.service.Approve(id, p.code); err == nil {
			t.Fatalf("approved for %q", id)
		}
	}
	r.approve(p)
}

func TestChallengeIsForOneUse(t *testing.T) {
	r, p := pairedRig(t)
	late := r.sign(p, r.nonce(p))
	r.clock.advance(nonceLife)
	r.post("/verify", late, 410, expiredBody)

	good := r.sign(p, r.nonce(p))
	r.post("/verify", good, 200, "")
	r.post("/verify", good, 410, expiredBody)

	replaced := r.sign(p, r.nonce(p))
	r.nonce(p)
	r.post("/verify", replaced, 410, expiredBody)

	other := newPhone(t)
	r.post("/challenge", map[string]string{"id": other.id}, 403, deniedBody)
	nonce := r.nonce(p)
	r.post("/verify", r.sign(testPhone{key: other.key, id: p.id}, nonce), 403, deniedBody)
	r.post("/verify", r.sign(p, nonce), 410, expiredBody) // the wrong signature used it up

	r.api.away.Store(true)
	r.post("/verify", r.sign(p, r.nonce(p)), 503, unavailableBody)
}

func TestInvalidRequests(t *testing.T) {
	r, p := newRig(t), newPhone(t)
	r.scan()
	offCurve := append([]byte{4}, make([]byte, 64)...)
	for _, in := range []map[string]string{
		{"invite": r.invite},
		{"invite": r.invite, "key": p.pub, "extra": ""},
		{"invite": r.invite, "key": encode(offCurve)},
		{"invite": strings.TrimRight(r.invite, "="), "key": p.pub},
		{"invite": r.invite + "\n", "key": p.pub},
		{"invite": r.invite, "key": strings.Repeat("A", maxPairingBody)},
	} {
		r.post("/pair", in, 400, invalidBody)
	}
	r.post("//pair", nil, 400, invalidBody)
	r.wantState(localapi.PhoneWaiting)
	if conn, err := tls.Dial("tcp", strings.TrimPrefix(r.url, "https://"), &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12}); err == nil {
		conn.Close()
		t.Fatal("TLS 1.2 accepted")
	}
}

func TestRecordIsPrivateAndBesideTheRoot(t *testing.T) {
	r, p := pairedRig(t)
	token := r.unlock(p)
	dir := r.root + ".phone"
	if canonical, _ := filepath.EvalSymlinks(r.root); canonical+".phone" != r.service.dir {
		t.Fatalf("record in %s", r.service.dir)
	}
	for path, mode := range map[string]os.FileMode{dir: 0700, recordPath(dir): 0600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: %v %v", path, info, err)
		}
	}
	data, _ := os.ReadFile(recordPath(dir))
	for _, secret := range []string{token, r.invite} {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatal("a session or an invitation was stored")
		}
	}
	if left, err := os.ReadDir(r.root); err != nil || len(left) != 0 {
		t.Fatalf("written into the root: %v %v", left, err)
	}
	// A copy of the root, also a restored backup under another name, has no phone.
	other := filepath.Join(t.TempDir(), "copy")
	os.Mkdir(other, 0700)
	if got, err := ReadStatus(other); err != nil || got.State != localapi.PhoneOff {
		t.Fatalf("copy = %+v, %v", got, err)
	}
	if got, err := ReadStatus(r.root); err != nil || got.State != localapi.PhonePaired || got.Code != p.code {
		t.Fatalf("offline status = %+v, %v", got, err)
	}
	r.service.Close()
	linked := filepath.Join(t.TempDir(), "backup")
	if err := os.Link(recordPath(dir), linked); err != nil {
		t.Fatal(err)
	}
	if err := Forget(r.root); err != nil {
		t.Fatal(err)
	}
	if kept, err := os.ReadFile(linked); err != nil || !bytes.Equal(kept, data) {
		t.Fatalf("a hard-linked backup changed: %d bytes, %v", len(kept), err)
	}
	r.restart()
	r.wantState(localapi.PhoneOff)
}

func TestUnusableRecordGivesNoAccess(t *testing.T) {
	r, _ := pairedRig(t)
	path := recordPath(r.service.dir)
	good, _ := os.ReadFile(path)
	for name, damage := range map[string]func(){
		"text": func() { os.WriteFile(path, []byte("{"), 0600) },
		"version": func() {
			os.WriteFile(path, bytes.Replace(good, []byte(`"version": 1`), []byte(`"version": 2`), 1), 0600)
		},
		"public IP": func() { os.WriteFile(path, bytes.Replace(good, []byte("127.0.0.1"), []byte("8.8.8.8"), 1), 0600) },
		"readable":  func() { os.WriteFile(path, good, 0600); os.Chmod(path, 0644) },
		"port": func() {
			os.WriteFile(path, regexp.MustCompile(`127\.0\.0\.1:\d+`).ReplaceAll(good, []byte("127.0.0.1:0")), 0600)
		},
		"pipe": func() { syscall.Mkfifo(path, 0600) },
		"symlink": func() {
			os.Rename(path, path+".real")
			os.Symlink(path+".real", path)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r.t = t
			os.Remove(path)
			damage()
			r.restart()
			if got := r.wantState(localapi.PhoneUnknown); got.Error == "" {
				t.Fatal("no reason")
			}
			r.wantClosed()
			if _, err := r.service.Pair("127.0.0.1:0"); err == nil {
				t.Fatal("paired over an unusable record")
			}
			if got, err := r.service.Revoke(); err != nil || got.State != localapi.PhoneOff {
				t.Fatalf("revoke = %+v, %v", got, err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the record remains: %v", err)
			}
		})
		os.Mkdir(filepath.Dir(path), 0700)
	}
	r.t = t
}

func TestFailedWritesGiveNoAccess(t *testing.T) {
	r, p := newRig(t), newPhone(t)
	r.scan()
	r.pair(p, 200, "pending")
	if err := os.WriteFile(r.service.dir, nil, 0600); err != nil { // no directory can be made here
		t.Fatal(err)
	}
	if _, err := r.service.Approve(r.pairing, p.code); err == nil {
		t.Fatal("approved without a record")
	}
	r.wantState(localapi.PhoneUnknown)
	r.wantClosed()
	os.Remove(r.service.dir)
	if _, err := r.service.Revoke(); err != nil {
		t.Fatal(err)
	}
	r.scan()
	r.pair(p, 200, "pending")
	r.approve(p)
	token := r.unlock(p)

	// The directory does not let the record go: the phone is out all the same,
	// also after a restart, and the owner hears what to do.
	os.Chmod(r.service.dir, 0500)
	t.Cleanup(func() { os.Chmod(r.service.dir, 0700) })
	if _, err := r.service.Revoke(); err == nil || !strings.Contains(err.Error(), "could not be removed") {
		t.Fatalf("revoke = %v", err)
	}
	r.wantSession(token, 401)
	if got := r.wantState(localapi.PhoneUnknown); !strings.Contains(got.Error, r.service.dir) {
		t.Fatalf("status = %+v", got)
	}
	r.restart()
	r.wantState(localapi.PhoneUnknown)
	r.wantClosed()
	if err := Forget(r.root); err == nil || !strings.Contains(err.Error(), r.service.dir) {
		t.Fatalf("offline revoke = %v", err)
	}
	os.Chmod(r.service.dir, 0700)
	if got, err := r.service.Revoke(); err != nil || got.State != localapi.PhoneOff {
		t.Fatalf("second revoke = %+v, %v", got, err)
	}
}

// A request that was on its way when the host stopped must not write the
// record: by then an offline revoke may have removed it.
func TestNothingIsStoredAfterClose(t *testing.T) {
	r, p := newRig(t), newPhone(t)
	r.scan()
	r.pair(p, 200, "pending")
	r.service.Close()
	if err := Forget(r.root); err != nil {
		t.Fatal(err)
	}
	if _, err := r.service.Approve(r.pairing, p.code); err == nil {
		t.Fatal("approved after the end")
	}
	if got, err := ReadStatus(r.root); err != nil || got.State != localapi.PhoneOff {
		t.Fatalf("status = %+v, %v", got, err)
	}

	r.start(r.root)
	r.scan()
	r.pair(p, 200, "pending")
	r.approve(p)
	r.service.Close()
	r.service.Cancel(r.pairing)
	r.wantState(localapi.PhonePaired) // still answers
	if _, err := r.service.Revoke(); err == nil {
		t.Fatal("a stopped host removed the record of the next one")
	}
	if got, _ := ReadStatus(r.root); got.State != localapi.PhonePaired {
		t.Fatalf("status = %+v", got)
	}
}

func TestEveryNameOfARootMeansOneRecord(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	os.MkdirAll(filepath.Join(dir, "x", "y"), 0700)
	os.Mkdir(filepath.Join(dir, "x", "root"), 0700)
	os.Mkdir(filepath.Join(dir, "root"), 0700)
	os.Symlink(filepath.Join(dir, "x", "y"), filepath.Join(dir, "link"))
	os.Symlink(filepath.Join(dir, "root"), filepath.Join(dir, "alias"))
	for _, name := range []string{"/root", "/link/../root", "/alias"} {
		if got, err := Dir(dir + name); err != nil || got != filepath.Join(dir, "root.phone") {
			t.Errorf("%s = %s, %v", name, got, err)
		}
	}
}

// The farewell of one phone must not end that of the next.
func TestFarewellClosesItsOwnPort(t *testing.T) {
	r, p := pairedRig(t)
	r.unlock(p)
	r.service.leave = 50 * time.Millisecond
	if _, err := r.service.Revoke(); err != nil {
		t.Fatal(err)
	}
	r.service.mu.Lock()
	r.service.leave = time.Hour
	r.service.mu.Unlock()
	r.scan()
	r.pair(p, 200, "pending")
	r.approve(p)
	token := r.unlock(p)
	if _, err := r.service.Revoke(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	r.wantSession(token, 401)
}

func TestPortTakenAtStartIsRetried(t *testing.T) {
	r, p := pairedRig(t)
	r.service.Close()
	r.client.CloseIdleConnections()
	taken, err := net.Listen("tcp4", strings.TrimPrefix(r.url, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	r.start(r.root)
	for deadline := time.Now().Add(5 * time.Second); r.service.Status().Error == ""; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the busy port is not reported")
		}
	}
	taken.Close()
	r.untilListening()
	r.unlock(p)
	if got := r.wantState(localapi.PhonePaired); got.Error != "" {
		t.Fatalf("status = %+v", got)
	}
}

func TestListenAddresses(t *testing.T) {
	for text, want := range map[string]string{"192.168.1.5": "192.168.1.5:7832", "10.0.0.1:9000": "10.0.0.1:9000", "127.0.0.1:0": "127.0.0.1:0",
		"0.0.0.0": "", "8.8.8.8": "", "100.64.0.1": "", "169.254.1.1": "", "localhost": "", "[::1]:9000": "", "192.168.1.5:80": "", "192.168.1.5:x": ""} {
		got, err := parseListen(text)
		if (err == nil) != (want != "") || err == nil && got.String() != want {
			t.Errorf("%q = %s, %v", text, got, err)
		}
	}
	for text, want := range map[string]bool{"192.168.1.7:5000": true, "127.0.0.1:5000": true, "203.0.113.4:5000": false, "100.64.0.1:5000": false, "[2001:db8::1]:5000": false} {
		if got := localPeer(net.TCPAddrFromAddrPort(netip.MustParseAddrPort(text))); got != want {
			t.Errorf("peer %s = %v", text, got)
		}
	}
}

func TestConnectionsAreBounded(t *testing.T) {
	inner, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	guarded := &guardedListener{inner, make(chan struct{}, 1)}
	defer guarded.Close()
	accepted := make(chan net.Conn, 4)
	go func() {
		for {
			conn, err := guarded.Accept()
			if err != nil {
				return
			}
			accepted <- conn
		}
	}()
	dial := func() net.Conn {
		conn, err := net.Dial("tcp4", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	dial()
	first := <-accepted
	extra := dial()
	extra.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := extra.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the connection over the limit was kept: %v", err)
	}
	first.Close()
	first.Close() // frees one place, not two
	dial()
	<-accepted
	if len(guarded.slots) != 1 {
		t.Fatalf("%d places used", len(guarded.slots))
	}
}

// fakeAPI records what reached the local API.
type fakeAPI struct {
	away   atomic.Bool
	mu     sync.Mutex
	seen   []*http.Request
	bodies []string
	ended  chan struct{} // one value per finished event stream
}

func newFakeAPI() *fakeAPI { return &fakeAPI{ended: make(chan struct{}, 8)} }

func (a *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	a.mu.Lock()
	a.seen, a.bodies = append(a.seen, r), append(a.bodies, string(body))
	a.mu.Unlock()
	switch {
	case r.URL.Path == "/v1/events":
		defer func() { a.ended <- struct{}{} }()
		controller := http.NewResponseController(w)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		controller.Flush()
		if r.URL.Query().Get("silent") == "" {
			io.WriteString(w, "data: {}\n\n")
			controller.Flush()
		}
		<-r.Context().Done()
	case strings.HasSuffix(r.URL.Path, "/chat"): // no answer, as the local API after a cancelled request
		<-r.Context().Done()
	case strings.HasSuffix(r.URL.Path, "/history"): // an answer that comes too late
		w.Header().Set("Content-Length", "34567")
		<-r.Context().Done()
		w.Header().Set("Content-Range", "bytes 0-1/2")
		io.WriteString(w, `{"late":true}`)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(202)
		io.WriteString(w, `{"from":"stead"}`)
	}
}

func (a *fakeAPI) take() (*http.Request, string, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.seen)
	if n == 0 {
		return nil, "", 0
	}
	r, body := a.seen[n-1], a.bodies[n-1]
	a.seen, a.bodies = nil, nil
	return r, body, n
}
