package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localapi/apiserver"
	"github.com/nickspopov/stead/internal/localclient"
)

// iPhone is the app's side of the protocol, written from the wire format alone.
type iPhone struct {
	t      *testing.T
	key    *ecdsa.PrivateKey
	public []byte
	url    string
	pin    []byte
	http   *http.Client
}

func newIPhone(t *testing.T, qr string) (*iPhone, string) {
	t.Helper()
	var code struct {
		Host   string `json:"host"`
		Port   int    `json:"port"`
		Pin    []byte `json:"pin"`
		Invite string `json:"invite"`
	}
	if err := json.Unmarshal([]byte(qr), &code); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p := &iPhone{t: t, key: key, url: fmt.Sprintf("https://%s:%d", code.Host, code.Port), pin: code.Pin}
	p.public, _ = key.PublicKey.Bytes()
	p.http = &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, // replaced by the pin
		VerifyConnection: func(s tls.ConnectionState) error {
			if leaf := sha256.Sum256(s.PeerCertificates[0].Raw); !bytes.Equal(leaf[:], p.pin) {
				return errors.New("wrong certificate")
			}
			return nil
		},
	}}}
	return p, code.Invite
}

func (p *iPhone) call(method, path, token string, in any) (int, map[string]any, error) {
	data, _ := json.Marshal(in)
	request, _ := http.NewRequest(method, p.url+path, bytes.NewReader(data))
	if method == http.MethodGet {
		request, _ = http.NewRequest(method, p.url+path, nil)
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := p.http.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	var out map[string]any
	return response.StatusCode, out, json.NewDecoder(response.Body).Decode(&out)
}

// unlock asks for a session until the port answers.
func (p *iPhone) unlock() string {
	p.t.Helper()
	id := sha256.Sum256(p.public)
	deadline := time.Now().Add(30 * time.Second)
	for {
		status, answer, err := p.call("POST", "/challenge", "", map[string]any{"id": id[:]})
		if err == nil && status == 200 {
			nonce, _ := base64.StdEncoding.DecodeString(answer["nonce"].(string))
			digest := sha256.Sum256(bytes.Join([][]byte{[]byte("Stead LAN probe v1\n"), p.pin, id[:], nonce}, nil))
			signature, _ := ecdsa.SignASN1(rand.Reader, p.key, digest[:])
			if status, answer, err = p.call("POST", "/verify", "", map[string]any{"id": id[:], "nonce": nonce, "signature": signature}); err == nil && status == 200 {
				return answer["session"].(string)
			}
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("no session: %d %v %v", status, answer, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestPhoneReachesEveryAgentUntilRevoked(t *testing.T) {
	plain := config{Provider: "fake", Model: "echo"}
	root := hostRoot(t, map[string]config{"default": plain, "kira": plain})
	t.Cleanup(func() { os.RemoveAll(root + ".phone") })
	running := func(p map[string]localapi.Profile) bool {
		return p["default"].State == profileRunning && p["kira"].State == profileRunning
	}
	start := func() (*localclient.Client, func()) {
		h, err := newHost(root)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		errc := make(chan error, 1)
		go func() { errc <- h.run(ctx, cancel) }()
		waitProfiles(t, newAPIClient(t, root), errc, running)
		client, err := localclient.New(root)
		if err != nil {
			t.Fatal(err)
		}
		return client, func() {
			client.Close()
			cancel()
			select {
			case <-errc:
			case <-time.After(30 * time.Second):
				t.Fatal("the host did not stop")
			}
		}
	}
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := phoneCommand(append(args, "--root", root), strings.NewReader(""), &out, io.Discard); err != nil {
			t.Fatalf("stead phone %v: %v", args, err)
		}
		return out.String()
	}
	ctx := context.Background()

	client, stop := start()
	if out := run("status"); !strings.Contains(out, "No iPhone is paired") {
		t.Fatalf("status = %s", out)
	}
	pairing, err := client.PairPhone(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	phone, invite := newIPhone(t, pairing.QR)
	if status, answer, err := phone.call("POST", "/pair", "", map[string]any{"invite": invite, "key": phone.public}); err != nil || status != 200 {
		t.Fatalf("pair = %d %v %v", status, answer, err)
	}
	pending, err := client.Phone(ctx)
	if err != nil || pending.State != localapi.PhonePending {
		t.Fatalf("pending = %+v %v", pending, err)
	}
	if _, err = client.ApprovePhone(ctx, pending.Pairing, pending.Code); err != nil {
		t.Fatal(err)
	}
	token := phone.unlock()
	for _, profile := range []string{"default", "kira"} {
		command := map[string]any{"request_id": "phone-" + profile, "type": "conversation.create", "payload": map[string]any{"name": "From the phone"}}
		if status, answer, err := phone.call("POST", "/v1/profiles/"+profile+"/commands", token, command); err != nil || status != 200 || answer["conversation_id"] == "" {
			t.Fatalf("%s: create = %d %v %v", profile, status, answer, err)
		}
		if status, answer, err := phone.call("GET", "/v1/profiles/"+profile+"/conversations", token, nil); err != nil || status != 200 || len(answer["conversations"].([]any)) != 1 {
			t.Fatalf("%s: list = %d %v %v", profile, status, answer, err)
		}
	}
	if status, _, _ := phone.call("GET", "/v1/phone", token, nil); status != 403 {
		t.Fatalf("the phone reads the pairing: %d", status)
	}
	stop()
	if out := run("status"); !strings.Contains(out, "the host is not running") || !strings.Contains(out, pending.Code) {
		t.Fatalf("offline status = %s", out)
	}

	client, stop = start()
	if status, _, _ := phone.call("GET", "/v1/profiles", token, nil); status == 200 {
		t.Fatal("a session survived the restart")
	}
	token = phone.unlock()
	request, _ := http.NewRequest("GET", phone.url+"/v1/events", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	stream, err := phone.http.Do(request)
	if err != nil || stream.StatusCode != 200 {
		t.Fatalf("events: %v %v", stream, err)
	}
	defer stream.Body.Close()
	if out := run("status"); !strings.Contains(out, ": connected") {
		t.Fatalf("status = %s", out)
	}
	run("revoke")
	if _, err := io.Copy(io.Discard, stream.Body); err == nil {
		t.Fatal("the stream ended as if it were complete")
	}
	if status, _, err := phone.call("GET", "/v1/profiles", token, nil); err == nil && status != 401 {
		t.Fatalf("after revoke: %d", status)
	}
	stop()

	client, stop = start()
	defer stop()
	if got, err := client.Phone(ctx); err != nil || got.State != localapi.PhoneOff {
		t.Fatalf("after revoke and restart: %+v %v", got, err)
	}
	if _, _, err := phone.call("GET", "/session", token, nil); err == nil {
		t.Fatal("the port is open after revoke and restart")
	}
}

func TestPhoneRevokeWithoutHost(t *testing.T) {
	root := t.TempDir()
	if err := phoneCommand([]string{"revoke", "--root", root}, nil, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "no host.json") {
		t.Fatalf("not a root: %v", err)
	}
	os.WriteFile(filepath.Join(root, "host.json"), []byte(`{}`), 0600)
	dir := root + ".phone"
	os.Mkdir(dir, 0700)
	os.WriteFile(filepath.Join(dir, "trust.json"), []byte("damaged"), 0600)
	var out bytes.Buffer
	if err := phoneCommand([]string{"status", "--root", root}, nil, &out, io.Discard); err != nil || !strings.HasPrefix(out.String(), "Unknown. No iPhone has access.") {
		t.Fatalf("status = %s %v", out.String(), err)
	}
	if err := phoneCommand([]string{"revoke", "--root", root}, nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the record remains: %v", err)
	}
	if err := phoneCommand([]string{"pair", "--root", root}, nil, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("pair without a host: %v", err)
	}
	for _, args := range [][]string{{"revoke", "--root", ""}, {"pair", "--listen", "", "--root", root}, {"revoke", "extra", "--root", root}, {"forget"}} {
		if err := phoneCommand(args, nil, io.Discard, io.Discard); err == nil {
			t.Fatalf("%q accepted", args)
		}
	}
}

// stubPhones is a host whose iPhone scans at once.
type stubPhones struct {
	apiserver.Phones
	approved, cancelled chan string
	over                *atomic.Bool // the invitation ended while the owner was asked
}

func (s stubPhones) Pair(string) (localapi.PhonePairing, error) {
	return localapi.PhonePairing{Pairing: "this", QR: "qr", ExpiresAt: time.Now()}, nil
}
func (s stubPhones) Status() localapi.Phone {
	if s.over.Load() {
		return localapi.Phone{State: localapi.PhonePending, Pairing: "another", Code: "1A2B3C4D"}
	}
	return localapi.Phone{State: localapi.PhonePending, Pairing: "this", Code: "1A2B3C4D"}
}
func (s stubPhones) Approve(id, code string) (localapi.Phone, error) {
	s.approved <- id + " " + code
	return localapi.Phone{State: localapi.PhonePaired}, nil
}
func (s stubPhones) Cancel(id string) localapi.Phone {
	s.cancelled <- id
	return localapi.Phone{State: localapi.PhoneOff}
}

func TestPairAsksBeforeItApproves(t *testing.T) {
	for answer, approves := range map[string]bool{"y\n": true, "YES\n": true, "\n": false, "n\n": false, "": false, "1A2B3C4D\n": false} {
		phones := newStubPhones()
		client := phoneHost(t, phones)
		var out bytes.Buffer
		err := pairWith(context.Background(), client, "", strings.NewReader(answer), &out)
		if approves {
			if err != nil || <-phones.approved != "this 1A2B3C4D" || len(phones.cancelled) != 0 {
				t.Fatalf("%q: %v", answer, err)
			}
			continue
		}
		if err == nil || len(phones.approved) != 0 || <-phones.cancelled != "this" {
			t.Fatalf("%q: %v", answer, err)
		}
	}

	// Without an answer the question ends with the command or with the invitation.
	for name, end := range map[string]func(context.CancelFunc, stubPhones){
		"interrupt": func(cancel context.CancelFunc, _ stubPhones) { cancel() },
		"replaced":  func(_ context.CancelFunc, phones stubPhones) { phones.over.Store(true) },
	} {
		phones := newStubPhones()
		client := phoneHost(t, phones)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		in, _ := io.Pipe()
		read, write := io.Pipe()
		done := make(chan error, 1)
		go func() { done <- pairWith(ctx, client, "", in, write); write.Close() }()
		lines := bufio.NewReader(read)
		for asked := ""; !strings.Contains(asked, "Approve? [y/N]"); {
			var err error
			if asked, err = lines.ReadString(']'); err != nil {
				t.Fatal(err)
			}
		}
		go io.Copy(io.Discard, lines)
		end(cancel, phones)
		if err := <-done; err == nil || <-phones.cancelled != "this" || len(phones.approved) != 0 {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func newStubPhones() stubPhones {
	return stubPhones{approved: make(chan string, 1), cancelled: make(chan string, 1), over: new(atomic.Bool)}
}

func listenPrivate(socket string) (net.Listener, error) {
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	return listener, os.Chmod(socket, 0600)
}

func phoneHost(t *testing.T, phones apiserver.Phones) *localclient.Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "stead-phone-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	handler := apiserver.NewHostHandler(apiserver.HostConfig{Phones: phones})
	server := httptest.NewUnstartedServer(handler)
	server.Listener.Close()
	socket := filepath.Join(dir, "s")
	if server.Listener, err = listenPrivate(socket); err != nil {
		t.Fatal(err)
	}
	server.Config.ConnContext = localapi.ConnContext
	server.Start()
	t.Cleanup(server.Close)
	client, err := localclient.NewSocket(socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func TestPhoneRoutesStayOnTheOwnerSocket(t *testing.T) {
	handler := apiserver.NewHostGatewayHandler(apiserver.HostConfig{Phones: newStubPhones(), Primary: func(bool) http.Handler { return nil }})
	for _, route := range []string{"GET /v1/phone", "POST /v1/phone/pair", "POST /v1/phone/approve", "POST /v1/phone/revoke"} {
		method, path, _ := strings.Cut(route, " ")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(method, path, strings.NewReader("{}")))
		if response.Code < 400 {
			t.Fatalf("%s = %d over the network", route, response.Code)
		}
	}
}
