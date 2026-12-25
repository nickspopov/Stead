package apiserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
)

// The gateway handler serves the API without a socket peer, refuses host-path
// routes, and the socket handler keeps refusing unverified peers.
func TestGatewayHandler(t *testing.T) {
	d := startDaemon(t)
	gateway, err := NewGatewayHandler(Config{Host: d.host, Hub: d.hub, Instance: "test1", State: func() string { return "running" }})
	if err != nil {
		t.Fatal(err)
	}
	serve := func(h http.Handler, method, target, body string, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := serve(gateway, "GET", "/v1/info", "")
	var info localapi.Info
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &info) != nil || info.Limits.MaxAttachmentBytes != localapi.MaxAttachmentBytes {
		t.Fatalf("gateway info: %d %s", w.Code, w.Body)
	}
	if w := serve(d.api, "GET", "/v1/info", ""); w.Code != http.StatusForbidden {
		t.Fatalf("socket handler without peer: %d", w.Code)
	}
	conv := createLocal(t, d, "gateway-1", "")
	base := "/v1/profiles/default/conversations/" + conv
	for _, route := range [][2]string{{"POST", base + "/attachments/path"}, {"GET", base + "/attachments/a1/path"}, {"GET", base + "/messages/1/attachments/0/path"}} {
		w := serve(gateway, route[0], route[1], `{"path":"/etc/hosts"}`)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), localapi.CodeForbidden) {
			t.Fatalf("%v on the gateway: %d %s", route, w.Code, w.Body)
		}
	}
	w = serve(gateway, "POST", base+"/attachments?name="+url.QueryEscape("σημείωση.txt"), "hello", "Content-Type", "text/plain", localapi.AttachmentNameHeader, "ignored.txt")
	var staged localapi.StagedAttachment
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &staged) != nil || staged.Name != "σημείωση.txt" {
		t.Fatalf("upload with a UTF-8 name: %d %s", w.Code, w.Body)
	}
	if _, err := d.host.Engine.BoardCall(t.Context(), conv, "board.write", json.RawMessage(`{"scope":"global","name":"ops","title":"Ops","html":"<p>ops</p>"}`)); err != nil {
		t.Fatal(err)
	}
	if w := serve(gateway, "POST", "/v1/profiles/default/boards/global:ops/pin", `{"pinned":true}`); w.Code != http.StatusOK {
		t.Fatalf("gateway pin board: %d %s", w.Code, w.Body)
	}
	w = serve(gateway, "GET", "/v1/profiles/default/boards", "")
	var boards []localapi.BoardSummary
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &boards) != nil || len(boards) != 1 || boards[0].Pinned != 1 || boards[0].UpdatedAt == "" {
		t.Fatalf("gateway boards: %d %s", w.Code, w.Body)
	}
}
