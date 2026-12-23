package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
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
	"github.com/nickspopov/stead/internal/service"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

const mediaConv = "c0ffee00000000000000000000000001"

var videoBytes = bytes.Repeat([]byte("0123456789"), 70)

// fakePaths are the resolved paths the fake daemon answers for staged ids and "mid/index".
var fakePaths = map[string]string{"staged-ts": "/resolved/1-a b.ts", "105/1": "/resolved/2-run.command"}

// mediaApp attaches an App to a fake daemon that serves the two byte routes
// and the staging route of the default profile; hits counts daemon requests.
func mediaApp(t *testing.T) (*App, *atomic.Int32) {
	t.Helper()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	socket, err := service.SocketPath(home)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	hits := &atomic.Int32{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /v1/profiles/default/conversations/{id}/messages/{mid}/attachments/{index}", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.PathValue("id") == mediaConv && r.PathValue("mid") == "105" && r.PathValue("index") == "1" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader("const x = 1;"))
			return
		}
		if r.PathValue("id") != mediaConv || r.PathValue("mid") != "105" || r.PathValue("index") != "0" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Write([]byte("\x89PNG"))
	})
	mux.HandleFunc("GET /v1/profiles/default/conversations/{id}/attachments/{aid}", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.PathValue("id") != mediaConv || r.PathValue("aid") != "staged1" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/webp")
		w.Write([]byte("RIFF"))
	})
	mux.HandleFunc("GET /v1/profiles/default/artifacts/{aid}", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.PathValue("aid") {
		case "7":
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(videoBytes))
		case "8":
			w.WriteHeader(http.StatusGone)
		case "10":
			w.Header().Set("Content-Type", "Image/SVG+xml")
			w.Write([]byte("<svg onload=alert(1)/>"))
		case "11":
			w.Header().Set("Content-Type", "Image/PNG; x=1")
			w.Write([]byte("\x89PNG"))
		case "12":
			w.Header().Set("Content-Type", "Text/HTML")
			w.Write([]byte("<script>alert(1)</script>"))
		case "9":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<script>alert(1)</script>"))
		default:
			http.NotFound(w, r)
		}
	})
	mux.HandleFunc("/v1/profiles/default/boards/{scope}/media", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.URL.Query().Get("path") == "cut.png" {
			w.Header().Set("Content-Length", "9")
			fmt.Fprint(w, "part")
			return
		}
		if r.URL.Query().Get("path") == "../x.png" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"code":"invalid","message":"m"}`)
			return
		}
		for name, value := range map[string]string{"Content-Type": "application/octet-stream", "Content-Disposition": "attachment", "Content-Security-Policy": "sandbox", localapi.BoardMediaHeader: "image/svg+xml", "Set-Cookie": "a=b"} {
			w.Header().Set(name, value)
		}
		fmt.Fprintf(w, "%s %s %s %s", r.Method, r.PathValue("scope"), r.URL.RawQuery, body)
	})
	mux.HandleFunc("POST /v1/profiles/default/conversations/{id}/attachments/path", func(w http.ResponseWriter, r *http.Request) {
		var body localapi.StagePathRequest
		json.NewDecoder(r.Body).Decode(&body)
		info, err := os.Stat(body.Path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(localapi.StagedAttachment{ID: "s-" + filepath.Base(body.Path), Name: filepath.Base(body.Path), MIME: "image/png", Bytes: int(info.Size()), Path: "/artifacts/" + filepath.Base(body.Path)})
	})
	mux.HandleFunc("GET /v1/profiles/default/conversations/{id}/attachments/{aid}/path", func(w http.ResponseWriter, r *http.Request) {
		if path, ok := fakePaths[r.PathValue("aid")]; ok && r.PathValue("id") == mediaConv {
			json.NewEncoder(w).Encode(localapi.AttachmentPath{Path: path})
			return
		}
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(localapi.Error{Code: localapi.CodeNotFound, Message: "attachment not found"})
	})
	mux.HandleFunc("DELETE /v1/profiles/default/conversations/{id}/attachments/{aid}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("aid") != "staged-ts" {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(localapi.Error{Code: localapi.CodeNotFound, Message: "attachment not found"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /v1/profiles/default/conversations/{id}/messages/{mid}/attachments/{index}/path", func(w http.ResponseWriter, r *http.Request) {
		if path, ok := fakePaths[r.PathValue("mid")+"/"+r.PathValue("index")]; ok && r.PathValue("id") == mediaConv {
			json.NewEncoder(w).Encode(localapi.AttachmentPath{Path: path})
			return
		}
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(localapi.Error{Code: localapi.CodeNotFound, Message: "attachment not found"})
	})
	mux.HandleFunc("POST /v1/profiles/default/conversations/{id}/attachments", func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(localapi.StagedAttachment{ID: "s-" + r.Header.Get(localapi.AttachmentNameHeader), Name: r.Header.Get(localapi.AttachmentNameHeader), MIME: r.Header.Get("Content-Type"), Bytes: len(data)})
	})
	server := &http.Server{Handler: mux}
	go server.Serve(listener)
	app := newApp("", filepath.Join(t.TempDir(), "home"))
	app.ctx = context.Background()
	app.emit = func(Update) {}
	t.Cleanup(func() {
		app.shutdown(context.Background())
		server.Close()
		os.RemoveAll(filepath.Dir(socket))
	})
	if err := app.attach(home); err != nil {
		t.Fatal(err)
	}
	return app, hits
}

func serve(app *App, path, rng string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "http://wails.localhost"+path, nil)
	if rng != "" {
		request.Header.Set("Range", rng)
	}
	recorder := httptest.NewRecorder()
	mediaHandler{app}.ServeHTTP(recorder, request)
	return recorder
}

func TestMediaPathFuzzAnswers404WithoutReachingTheDaemon(t *testing.T) {
	app, hits := mediaApp(t)
	attachment := "/conversations/" + mediaConv + "/messages/105/attachments/0"
	for _, path := range []string{
		"/media/1/default/conversations/../../../etc/passwd",
		"/media/1/default/conversations/" + mediaConv + "/messages/105/attachments/../../../../artifacts/7",
		"/media/1/default/conversations/%2e%2e/messages/105/attachments/0",
		"/media/1/default/conversations/" + mediaConv + "%2F..%2F/messages/105/attachments/0",
		"/media/1/%2e%2e" + attachment,
		"/media/1/Default" + attachment,
		"/media/1/" + attachment,
		"/media/0/default" + attachment,
		"/media/2/default" + attachment,
		"/media/01/default" + attachment,
		"/media/x/default" + attachment,
		"/media/1/default/conversations/" + mediaConv + "/messages/105/attachments/a",
		"/media/1/default/conversations/" + mediaConv + "/messages/105/attachments/-1",
		"/media/1/default/conversations/" + mediaConv + "/messages/105/attachments/01",
		"/media/1/default/conversations/" + mediaConv + "/messages/0/attachments/0",
		"/media/1/default/conversations/" + mediaConv + "/messages/1e3/attachments/0",
		"/media/1/default" + attachment + "/extra",
		"/media/1/default/artifacts/",
		"/media/1/default/artifacts/7.mp4",
		"/media/1/default/artifacts/-7",
		"/media/1/default/files/7",
		"/media/1/default",
		"/media",
		"/index.html",
	} {
		if got := serve(app, path, "").Code; got != http.StatusNotFound {
			t.Errorf("%s answered %d, want 404", path, got)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("malformed paths reached the daemon %d times", n)
	}
	post := httptest.NewRequest(http.MethodPost, "http://wails.localhost/media/1/default/artifacts/7", nil)
	recorder := httptest.NewRecorder()
	mediaHandler{app}.ServeHTTP(recorder, post)
	if recorder.Code != http.StatusNotFound || hits.Load() != 0 {
		t.Fatalf("POST answered %d", recorder.Code)
	}
	// A well-formed path for a profile the daemon does not serve is the daemon's 404.
	if got := serve(app, "/media/1/other"+attachment, "").Code; got != http.StatusNotFound {
		t.Fatalf("wrong profile answered %d", got)
	}
	// After a new attach the old generation's URLs stop working.
	if err := app.attach(app.Home().Home); err != nil {
		t.Fatal(err)
	}
	if got := serve(app, "/media/1/default"+attachment, "").Code; got != http.StatusNotFound {
		t.Fatalf("stale generation answered %d", got)
	}
	if got := serve(app, "/media/2/default"+attachment, "").Code; got != http.StatusOK {
		t.Fatalf("current generation answered %d", got)
	}
}

func TestMediaForwardsRangeAndStatus(t *testing.T) {
	app, _ := mediaApp(t)
	r := serve(app, "/media/1/default/artifacts/7", "bytes=0-99")
	if r.Code != http.StatusPartialContent || r.Header().Get("Content-Range") != "bytes 0-99/700" || r.Header().Get("Content-Length") != "100" ||
		r.Header().Get("Accept-Ranges") != "bytes" || r.Header().Get("Content-Type") != "video/mp4" || !bytes.Equal(r.Body.Bytes(), videoBytes[:100]) {
		t.Fatalf("range answered %d %v (%d bytes)", r.Code, r.Header(), r.Body.Len())
	}
	if r.Header().Get("Cache-Control") != "no-store" || r.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers %v", r.Header())
	}
	if r := serve(app, "/media/1/default/artifacts/7", ""); r.Code != http.StatusOK || r.Body.Len() != len(videoBytes) {
		t.Fatalf("full body answered %d (%d bytes)", r.Code, r.Body.Len())
	}
	if r := serve(app, "/media/1/default/conversations/"+mediaConv+"/messages/105/attachments/0", ""); r.Code != http.StatusOK || r.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("attachment answered %d %v", r.Code, r.Header())
	}
	if r := serve(app, "/media/1/default/conversations/"+mediaConv+"/attachments/staged1", ""); r.Code != http.StatusOK || r.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("staged attachment answered %d %v", r.Code, r.Header())
	}
	if r := serve(app, "/media/1/default/conversations/"+mediaConv+"/messages/105/attachments/1", "bytes=0-4"); r.Code != http.StatusPartialContent || r.Body.String() != "const" {
		t.Fatalf("sent text file answered %d %q", r.Code, r.Body.String())
	}
	if r := serve(app, "/media/1/default/artifacts/8", ""); r.Code != http.StatusGone || r.Body.Len() != 0 {
		t.Fatalf("evicted artifact answered %d", r.Code)
	}
	for _, aid := range []string{"10", "12"} {
		if r := serve(app, "/media/1/default/artifacts/"+aid, ""); r.Code != http.StatusNotFound {
			t.Fatalf("active type %s answered %d", aid, r.Code)
		}
	}
	if r := serve(app, "/media/1/default/artifacts/11", ""); r.Code != http.StatusOK || r.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("mixed-case PNG answered %d %q", r.Code, r.Header().Get("Content-Type"))
	}
	if r := serve(app, "/media/1/default/artifacts/9", ""); r.Code != http.StatusNotFound || strings.Contains(r.Body.String(), "script") {
		t.Fatalf("non-media content answered %d %q", r.Code, r.Body.String())
	}
}

func TestStageDroppedAcceptsOnlyDroppedPathsOnce(t *testing.T) {
	app, _ := mediaApp(t)
	path := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(path, []byte("\x89PNG\r\n\x1a\nrest"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.StageDropped(localapi.DefaultProfile, mediaConv, []string{path}); err == nil {
		t.Fatal("a path that was never dropped was staged")
	}
	dropped.Lock()
	dropped.paths[path]++
	dropped.Unlock()
	reply, err := app.StageDropped(localapi.DefaultProfile, mediaConv, []string{path})
	if err != nil || len(reply.Data) != 1 || reply.Data[0].Name != "shot.png" || reply.Data[0].MIME != "image/png" || reply.Data[0].Bytes != 12 {
		t.Fatalf("StageDropped = %+v, %v", reply, err)
	}
	if _, err := app.StageDropped(localapi.DefaultProfile, mediaConv, []string{path}); err == nil {
		t.Fatal("a dropped path was staged twice")
	}
}

func TestChooseAttachmentsAndClipboardStaging(t *testing.T) {
	app, _ := mediaApp(t)
	dir := t.TempDir()
	var paths []string
	for i := range localapi.MaxInputAttachments + 1 {
		p := filepath.Join(dir, fmt.Sprintf("%d.png", i))
		os.WriteFile(p, []byte("\x89PNG\r\n\x1a\n"), 0600)
		paths = append(paths, p)
	}
	defer func(old func(context.Context, runtime.OpenDialogOptions) ([]string, error)) { chooseFiles = old }(chooseFiles)
	chooseFiles = func(context.Context, runtime.OpenDialogOptions) ([]string, error) { return paths[:2], nil }
	if reply, err := app.ChooseAttachments(localapi.DefaultProfile, mediaConv); err != nil || len(reply.Data) != 2 {
		t.Fatalf("ChooseAttachments = %+v, %v", reply, err)
	}
	if chosen, err := app.ChooseFiles(); err != nil || len(chosen) != 2 {
		t.Fatalf("ChooseFiles = %v, %v", chosen, err)
	}
	if reply, err := app.StageDropped(localapi.DefaultProfile, mediaConv, paths[:1]); err != nil || len(reply.Data) != 1 {
		t.Fatalf("a chosen file was not staged: %+v, %v", reply, err)
	}
	if _, err := app.StageDropped(localapi.DefaultProfile, mediaConv, paths[2:3]); err == nil {
		t.Fatal("a file that was not chosen was staged")
	}
	// Chosen for two drafts, the file can be staged for both.
	app.ChooseFiles()
	app.ChooseFiles()
	for range 2 {
		if _, err := app.StageDropped(localapi.DefaultProfile, mediaConv, paths[:1]); err != nil {
			t.Fatal(err)
		}
	}
	chooseFiles = func(context.Context, runtime.OpenDialogOptions) ([]string, error) { return paths, nil }
	if _, err := app.ChooseAttachments(localapi.DefaultProfile, mediaConv); err == nil {
		t.Fatal("nine files were staged for one message")
	}
	chooseFiles = func(context.Context, runtime.OpenDialogOptions) ([]string, error) { return nil, nil }
	if reply, err := app.ChooseAttachments(localapi.DefaultProfile, mediaConv); err != nil || len(reply.Data) != 0 {
		t.Fatalf("cancelled dialog = %+v, %v", reply, err)
	}

	reply, err := app.StageClipboardFile(localapi.DefaultProfile, mediaConv, "", "image/png", base64.StdEncoding.EncodeToString([]byte("\x89PNG")))
	if err != nil || reply.Data.Name != "Pasted file" || reply.Data.Bytes != 4 {
		t.Fatalf("StageClipboardFile = %+v, %v", reply, err)
	}
	big := base64.StdEncoding.EncodeToString(make([]byte, localapi.MaxAttachmentBytes+1))
	if _, err := app.StageClipboardFile(localapi.DefaultProfile, mediaConv, "a.bin", "", big); err == nil {
		t.Fatal("pasted bytes over 5 MiB were staged")
	}
	if _, err := app.StageClipboardFile(localapi.DefaultProfile, mediaConv, "a.png", "image/png", "not base64!"); err == nil {
		t.Fatal("invalid base64 was staged")
	}
}

// Open and Reveal act on the path the daemon resolved for the attachment, never
// on one from the page; a type that could run code asks first.
func TestOpenAndRevealFileUseTheResolvedPath(t *testing.T) {
	app, _ := mediaApp(t)
	var opened, revealed, asked string
	answer := false
	defer func(o, r func(string) error, c func(context.Context, string) (bool, error)) {
		openPath, revealPath, confirmOpenFile = o, r, c
	}(openPath, revealPath, confirmOpenFile)
	openPath = func(path string) error { opened = path; return nil }
	revealPath = func(path string) error { revealed = path; return nil }
	confirmOpenFile = func(_ context.Context, path string) (bool, error) { asked = path; return answer, nil }
	if err := app.OpenFile(localapi.DefaultProfile, mediaConv, "staged-ts", 0, 0); err != nil || opened != "" || asked != "/resolved/1-a b.ts" {
		t.Fatalf("declined open: opened %q asked %q %v", opened, asked, err)
	}
	answer = true
	if err := app.OpenFile(localapi.DefaultProfile, mediaConv, "", 105, 1); err != nil || opened != "/resolved/2-run.command" || asked != opened {
		t.Fatalf("confirmed open: opened %q asked %q %v", opened, asked, err)
	}
	if err := app.RevealFile(localapi.DefaultProfile, mediaConv, "staged-ts", 0, 0); err != nil || revealed != "/resolved/1-a b.ts" {
		t.Fatalf("reveal %q %v", revealed, err)
	}
	fakePaths["105/2"] = "/resolved/3-spec.pdf"
	defer delete(fakePaths, "105/2")
	asked = ""
	if err := app.OpenFile(localapi.DefaultProfile, mediaConv, "", 105, 2); err != nil || opened != "/resolved/3-spec.pdf" || asked != "" {
		t.Fatalf("pdf open: opened %q asked %q %v", opened, asked, err)
	}
	if err := app.RemoveAttachment(localapi.DefaultProfile, mediaConv, "staged-ts"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := app.RemoveAttachment(localapi.DefaultProfile, mediaConv, "unknown"); err == nil {
		t.Fatal("an unknown staged id was removed")
	}
	opened = ""
	if err := app.OpenFile(localapi.DefaultProfile, mediaConv, "unknown", 0, 0); err == nil || opened != "" {
		t.Fatalf("an unknown attachment was opened: %q %v", opened, err)
	}
}

func TestRevealArtifactCopiesAndReveals(t *testing.T) {
	app, _ := mediaApp(t)
	var revealed string
	defer func(old func(string) error) { revealPath = old }(revealPath)
	revealPath = func(path string) error { revealed = path; return nil }
	if err := app.RevealArtifact(localapi.DefaultProfile, 7); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(revealed)
	data, err := os.ReadFile(revealed)
	if err != nil || !bytes.Equal(data, videoBytes) || filepath.Ext(revealed) != ".mp4" {
		t.Fatalf("revealed %q (%d bytes, %v)", revealed, len(data), err)
	}
	first := revealed
	if err := app.RevealArtifact(localapi.DefaultProfile, 7); err != nil || revealed == first {
		t.Fatalf("second export reused %q: %v", revealed, err)
	}
	defer os.Remove(revealed)
	var page localapi.Error
	err = app.RevealArtifact(localapi.DefaultProfile, 8)
	if err == nil || json.Unmarshal([]byte(err.Error()), &page) != nil || page.Code != localapi.CodeGone {
		t.Fatalf("evicted artifact: %v", err)
	}
}

func TestBoardMediaIsPassedOnAsADownload(t *testing.T) {
	app, hits := mediaApp(t)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		mediaHandler{app}.ServeHTTP(recorder, httptest.NewRequest(method, "http://wails.localhost"+path, strings.NewReader(body)))
		return recorder
	}
	const query = "/media?revision=4&grant=g1&path=a%20%26%20b%2Fp.svg&offset=5&version=v&other=1"
	r := call("GET", "/media/1/default/boards/global%3Anotes"+query, "")
	if want := "GET global:notes grant=g1&offset=5&path=a+%26+b%2Fp.svg&revision=4&size=&version=v "; r.Code != http.StatusOK || r.Body.String() != want {
		t.Fatalf("%d %q", r.Code, r.Body)
	}
	for name, want := range map[string]string{"Content-Type": "application/octet-stream", "Content-Disposition": "attachment", "Content-Security-Policy": "sandbox",
		"X-Content-Type-Options": "nosniff", "Cache-Control": "no-store", localapi.BoardMediaHeader: "image/svg+xml", "Set-Cookie": ""} {
		if got := r.Header().Get(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if r = call("POST", "/media/1/default/boards/"+mediaConv+query+"&size=3", "png"); !strings.HasPrefix(r.Body.String(), "POST "+mediaConv) || !strings.HasSuffix(r.Body.String(), "size=3&version=v png") {
		t.Errorf("create: %d %q", r.Code, r.Body)
	}
	// The page needs the refusal's code.
	if r = call("GET", "/media/1/default/boards/global/media?path=../x.png", ""); r.Code != http.StatusBadRequest || r.Body.String() != `{"code":"invalid","message":"m"}` {
		t.Errorf("refusal: %d %q", r.Code, r.Body)
	}
	// Wails would end a response that has begun as if it were complete.
	if r = call("GET", "/media/1/default/boards/global/media?path=cut.png", ""); r.Code != http.StatusBadGateway || strings.Contains(r.Body.String(), "part") {
		t.Errorf("a piece that breaks off: %d %q", r.Code, r.Body)
	}
	before := hits.Load()
	for _, path := range []string{"/media/2/default/boards/global/media", "/media/1/default/boards/global%2F../media", "/media/1/default/boards/%2e%2e/media", "/media/1/default/boards/global/files",
		"/media/1/default/boards/global/media/x", "/media/1/default/boards/global:notes/state", "/media/1/default/boards//media"} {
		if r := call("GET", path, ""); r.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, r.Code)
		}
	}
	if r := call("DELETE", "/media/1/default/boards/global"+query, ""); r.Code != http.StatusNotFound || hits.Load() != before {
		t.Errorf("DELETE: %d, %d calls", r.Code, hits.Load()-before)
	}
}
