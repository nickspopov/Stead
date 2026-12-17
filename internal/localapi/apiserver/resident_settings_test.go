package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

const settingsPath = "/v1/profiles/default/resident/settings"

func settingsBody(t *testing.T, revision string, preview bool, edit func(settings map[string]any)) string {
	t.Helper()
	settings := map[string]any{"slack": map[string]any{"dm": false, "mentions": true}, "autoReply": false, "prompt": "Be brief.", "agreement": true,
		"budgetTokens": 90000, "tailTokens": 9000, "segmentTokens": 8000, "foldTokens": 2000, "foldTargetTokens": 1500, "mergeFanIn": 6, "prewarmDailyLimit": 24, "prewarmMinutes": 45,
		"voiceInstructions": "Call me captain.",
		"instructions":      map[string]any{"communication": true, "folding": false, "recall": true, "memory": false, "heartbeat": false, "selfManagement": true}}
	body := map[string]any{"revision": revision, "settings": settings, "preview": preview}
	if edit != nil {
		edit(body)
	}
	data, _ := json.Marshal(body)
	return string(data)
}

func settingsRequest(t *testing.T, d *daemon, method, body string) (int, localapi.ResidentSettingsView, localapi.Error) {
	t.Helper()
	return settingsRequestAt(t, d, method, settingsPath, body)
}

func settingsRequestAt(t *testing.T, d *daemon, method, path, body string) (int, localapi.ResidentSettingsView, localapi.Error) {
	t.Helper()
	status, data := raw(t, d, method, path, body)
	var view localapi.ResidentSettingsView
	var apiErr localapi.Error
	if status == http.StatusOK {
		if err := json.Unmarshal(data, &view); err != nil {
			t.Fatalf("view %s: %v", data, err)
		}
	} else {
		json.Unmarshal(data, &apiErr)
	}
	return status, view, apiErr
}

func TestResidentSettingsRoutes(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	status, absent, _ := settingsRequest(t, d, http.MethodGet, "")
	if status != http.StatusOK || absent.Mode != localapi.ResidentModeAbsent || absent.Epoch != 0 || absent.Revision != "" ||
		absent.Settings.MergeFanIn != 6 || absent.Settings.FoldTargetTokens != 2000 || absent.Settings.TailTokens*5 != absent.Settings.BudgetTokens*2 || !absent.Settings.AutoReply || absent.Settings.PrewarmDailyLimit != 0 || absent.Settings.PrewarmMinutes != 0 || !strings.HasPrefix(absent.Instructions, "# Instructions") {
		t.Fatalf("absent read %d %+v", status, absent)
	}
	// The defaults for a chosen model fit its window; a query needs both names.
	if status, wide, _ := settingsRequestAt(t, d, http.MethodGet, settingsPath+"?provider=codex&model=gpt-5.5", ""); status != http.StatusOK || wide.Mode != localapi.ResidentModeAbsent || wide.Settings.BudgetTokens != 300000 || wide.Settings.TailTokens != 120000 {
		t.Fatalf("defaults for a wide model %d %+v", status, wide.Settings)
	}
	if status, narrow, _ := settingsRequestAt(t, d, http.MethodGet, settingsPath+"?provider="+provider.ClaudeCLIProvider+"&model=opus", ""); status != http.StatusOK ||
		narrow.Settings.BudgetTokens >= 200000-32000 || narrow.Settings.BudgetTokens <= narrow.Settings.SegmentTokens || narrow.Settings.TailTokens != int(math.Round(float64(narrow.Settings.BudgetTokens)*0.4)) {
		t.Fatalf("defaults for a 200k model %d %+v", status, narrow.Settings)
	}
	if status, _, apiErr := settingsRequestAt(t, d, http.MethodGet, settingsPath+"?provider=codex", ""); status != http.StatusBadRequest || apiErr.Code != localapi.CodeInvalidRequest {
		t.Fatalf("defaults without a model %d %+v", status, apiErr)
	}
	status, preview, _ := settingsRequest(t, d, http.MethodPost, settingsBody(t, "", true, nil))
	if status != http.StatusOK || preview.Mode != localapi.ResidentModeAbsent || !preview.Settings.Agreement || preview.Settings.MergeFanIn != 6 || !strings.HasSuffix(preview.VoiceCallInstructions, "Call me captain.") ||
		!strings.Contains(preview.Instructions, "## Recall") || strings.Contains(preview.Instructions, "## Memory") {
		t.Fatalf("absent preview %d %+v", status, preview)
	}
	if status, _, apiErr := settingsRequest(t, d, http.MethodPost, settingsBody(t, "r", false, nil)); status != http.StatusNotFound || apiErr.Details["reason"] != localapi.ReasonNoResident {
		t.Fatalf("absent write %d %+v", status, apiErr)
	}
	if _, err := d.host.Store.ResidentID(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("settings created a Resident: %v", err)
	}

	id, err := d.host.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, read, _ := settingsRequest(t, d, http.MethodGet, "")
	if status, _, apiErr := settingsRequestAt(t, d, http.MethodGet, settingsPath+"?provider=codex&model=gpt-5.5", ""); status != http.StatusBadRequest || apiErr.Code != localapi.CodeInvalidRequest {
		t.Fatalf("defaults with a Resident %d %+v", status, apiErr)
	}
	for name, edit := range map[string]func(map[string]any){
		"omitted preview":  func(b map[string]any) { delete(b, "preview") },
		"omitted settings": func(b map[string]any) { delete(b, "settings") },
		"null settings":    func(b map[string]any) { b["settings"] = nil },
		"unknown field":    func(b map[string]any) { b["patch"] = map[string]any{} },
		"omitted flag": func(b map[string]any) {
			delete(b["settings"].(map[string]any)["instructions"].(map[string]any), "memory")
		},
		"null boolean":    func(b map[string]any) { b["settings"].(map[string]any)["autoReply"] = nil },
		"omitted dm":      func(b map[string]any) { delete(b["settings"].(map[string]any)["slack"].(map[string]any), "dm") },
		"unknown setting": func(b map[string]any) { b["settings"].(map[string]any)["mode"] = "off" },
		"unknown flag": func(b map[string]any) {
			b["settings"].(map[string]any)["instructions"].(map[string]any)["weather"] = true
		},
		"string boolean":        func(b map[string]any) { b["settings"].(map[string]any)["agreement"] = "yes" },
		"zero fan-in":           func(b map[string]any) { b["settings"].(map[string]any)["mergeFanIn"] = 0 },
		"omitted prewarm limit": func(b map[string]any) { delete(b["settings"].(map[string]any), "prewarmDailyLimit") },
		"null prewarm minutes":  func(b map[string]any) { b["settings"].(map[string]any)["prewarmMinutes"] = nil },
		"prewarm limit over 36": func(b map[string]any) { b["settings"].(map[string]any)["prewarmDailyLimit"] = 37 },
		"prewarm minutes 39":    func(b map[string]any) { b["settings"].(map[string]any)["prewarmMinutes"] = 39 },
		"minutes without limit": func(b map[string]any) { b["settings"].(map[string]any)["prewarmDailyLimit"] = 0 },
		"tail over budget":      func(b map[string]any) { b["settings"].(map[string]any)["tailTokens"] = 90000 },
		"omitted voice":         func(b map[string]any) { delete(b["settings"].(map[string]any), "voiceInstructions") },
		"voice over 8192 bytes": func(b map[string]any) {
			b["settings"].(map[string]any)["voiceInstructions"] = strings.Repeat("x", 8193)
		},
		"write without revision": func(b map[string]any) { b["revision"] = "" },
		"omitted fold target":    func(b map[string]any) { delete(b["settings"].(map[string]any), "foldTargetTokens") },
		"fold target at segment": func(b map[string]any) { b["settings"].(map[string]any)["foldTargetTokens"] = 8000 },
		"both fold sizes":        func(b map[string]any) { b["settings"].(map[string]any)["foldTokens"] = 1000 },
	} {
		if status, _, apiErr := settingsRequest(t, d, http.MethodPost, settingsBody(t, read.Revision, false, edit)); status != http.StatusBadRequest || apiErr.Code != localapi.CodeInvalidRequest {
			t.Fatalf("%s: %d %+v", name, status, apiErr)
		}
	}
	if _, after, _ := settingsRequest(t, d, http.MethodGet, ""); after.Revision != read.Revision {
		t.Fatal("a refused request changed the settings")
	}
	status, written, _ := settingsRequest(t, d, http.MethodPost, settingsBody(t, read.Revision, false, nil))
	if status != http.StatusOK || written.Mode != "on" || written.Epoch != 1 || written.Revision == read.Revision || !written.Settings.Agreement || written.Settings.Slack.DM || !written.Settings.Slack.Mentions {
		t.Fatalf("write %d %+v", status, written)
	}
	if written.Settings.PrewarmDailyLimit != 24 || written.Settings.PrewarmMinutes != 45 || written.Settings.VoiceInstructions != "Call me captain." ||
		!strings.HasSuffix(written.VoiceCallInstructions, "\n\nVoice instructions:\nCall me captain.") || written.VoiceCallInstructions != d.host.Engine.ResidentVoiceInstructions("Call me captain.") {
		t.Fatalf("write view %+v", written)
	}
	if state, _ := d.host.Store.Resident(ctx, id); !state.Settings.Agreement || state.Settings.MergeFanIn != 6 || state.Settings.FoldTargetTokens != 1500 || state.Settings.Prompt != "Be brief." ||
		state.Settings.PrewarmDailyLimit != 24 || state.Settings.PrewarmMinutes != 45 {
		t.Fatalf("stored %+v", state.Settings)
	}
	detach := func(b map[string]any) { b["settings"].(map[string]any)["agreement"] = false }
	if status, _, apiErr := settingsRequest(t, d, http.MethodPost, settingsBody(t, read.Revision, false, detach)); status != http.StatusConflict || apiErr.Code != localapi.CodeConflict {
		t.Fatalf("stale write %d %+v", status, apiErr)
	}
	if status, _, apiErr := settingsRequest(t, d, http.MethodPost, settingsBody(t, read.Revision, true, detach)); status != http.StatusConflict {
		t.Fatalf("stale preview %d %+v", status, apiErr)
	}

	if err = d.host.Engine.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err = d.host.Engine.FinishResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	_, off, _ := settingsRequest(t, d, http.MethodGet, "")
	if off.Mode != "off" || !off.Settings.Agreement {
		t.Fatalf("Off read %+v", off)
	}
	if status, _, apiErr := settingsRequest(t, d, http.MethodPost, settingsBody(t, off.Revision, false, detach)); status != http.StatusForbidden || apiErr.Code != localapi.CodeReadOnly {
		t.Fatalf("Off write %d %+v", status, apiErr)
	}
	if status, preview, _ := settingsRequest(t, d, http.MethodPost, settingsBody(t, off.Revision, true, detach)); status != http.StatusOK || preview.Mode != "off" || preview.Settings.Agreement {
		t.Fatalf("Off preview %d %+v", status, preview)
	}
	if state, _ := d.host.Store.Resident(ctx, id); !state.Settings.Agreement {
		t.Fatal("Off changed the settings")
	}
}

func TestResidentStoreSettingsIsInvalidRequest(t *testing.T) {
	var settings localapi.ResidentSettings
	_, err := residentStoreSettings(settings)
	var apiErr *HTTPError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest || apiErr.Body.Code != localapi.CodeInvalidRequest {
		t.Fatalf("zero settings: %v", err)
	}
	settings.MergeFanIn = 4
	if _, err = residentStoreSettings(settings); !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("zero sizes: %v", err)
	}
}
