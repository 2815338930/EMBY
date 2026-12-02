package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEmbyWebhookFormattingAndAuth(t *testing.T) {
	var payload embyWebhookPayload
	payload.Event = "library.new"
	payload.Server.Name = "MainEmby"
	payload.Item.SeriesName = "Severance"
	payload.Item.ParentIndexNumber = 2
	payload.Item.IndexNumber = 1
	payload.Item.Name = "Hello Ms. Cobel"
	payload.Item.ProductionYear = 2025
	payload.Description = "Season 2 premiere"

	msg, isNew := formatEmbyWebhookMessage(payload)
	if !isNew {
		t.Fatalf("expected library.new to be classified as new")
	}
	if !strings.Contains(msg, "新片入库通知") || !strings.Contains(msg, "Severance S02E01 Hello Ms. Cobel (2025)") {
		t.Fatalf("unexpected formatted message: %q", msg)
	}

	app := newTestApp(t)
	saved, err := app.db.SaveEmbyWebhookSettings(EmbyWebhookSettings{
		Enabled:             true,
		Token:               "secret-token-123",
		NotifyLibraryNew:    true,
		NotifyPlaybackStart: false,
	})
	if err != nil {
		t.Fatalf("save webhook settings: %v", err)
	}
	if saved.Token != "secret-token-123" || !saved.Enabled {
		t.Fatalf("unexpected saved settings: %+v", saved)
	}

	// Wrong token should return 401.
	reqBad := httptest.NewRequest(http.MethodPost, "/api/webhook/emby?token=wrong", strings.NewReader(`{"Event":"library.new"}`))
	recBad := httptest.NewRecorder()
	app.handleEmbyWebhookIngest(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong token, got %d", recBad.Code)
	}

	// Valid token + disabled playback.start should return 200 ignored.
	reqIgnored := httptest.NewRequest(http.MethodPost, "/api/webhook/emby?token=secret-token-123", strings.NewReader(`{"Event":"playback.start"}`))
	recIgnored := httptest.NewRecorder()
	app.handleEmbyWebhookIngest(recIgnored, reqIgnored)
	if recIgnored.Code != http.StatusOK || !strings.Contains(recIgnored.Body.String(), "ignored") {
		t.Fatalf("expected 200 ignored, got %d %s", recIgnored.Code, recIgnored.Body.String())
	}

	// Valid multipart/form-data payload should parse "data" field cleanly.
	mpBody := "--testboundary\r\nContent-Disposition: form-data; name=\"data\"\r\n\r\n{\"Event\":\"library.new\",\"Item\":{\"Name\":\"Test Movie\"}}\r\n--testboundary--\r\n"
	reqMP := httptest.NewRequest(http.MethodPost, "/api/webhook/emby?token=secret-token-123", strings.NewReader(mpBody))
	reqMP.Header.Set("Content-Type", "multipart/form-data; boundary=testboundary")
	recMP := httptest.NewRecorder()
	app.handleEmbyWebhookIngest(recMP, reqMP)
	if recMP.Code != http.StatusOK || !strings.Contains(recMP.Body.String(), "accepted") {
		t.Fatalf("expected 200 accepted for multipart webhook, got %d %s", recMP.Code, recMP.Body.String())
	}
}

func TestHiddenLibrariesFilter(t *testing.T) {
	body := `{"Items":[{"Id":"lib1","Name":"电影"},{"Id":"lib2","Name":"成人区"},{"Id":"lib3","Name":"剧集"}],"TotalRecordCount":3}`
	req := httptest.NewRequest(http.MethodGet, "http://example.com/emby/Users/u1/Views", nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
	hidden := parseHiddenLibrariesSet("成人区, lib999")
	if err := filterHiddenLibrariesFromResponse(resp, hidden); err != nil {
		t.Fatalf("filterHiddenLibrariesFromResponse failed: %v", err)
	}
	outBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read filtered body: %v", err)
	}
	var out struct {
		Items            []map[string]any `json:"Items"`
		TotalRecordCount int              `json:"TotalRecordCount"`
	}
	if err := json.Unmarshal(outBytes, &out); err != nil {
		t.Fatalf("unmarshal filtered body: %v", err)
	}
	if len(out.Items) != 2 || out.TotalRecordCount != 2 {
		t.Fatalf("expected 2 remaining libraries, got len=%d total=%d (%s)", len(out.Items), out.TotalRecordCount, string(outBytes))
	}
	for _, item := range out.Items {
		if item["Name"] == "成人区" {
			t.Fatalf("hidden library was not filtered out")
		}
	}
}

func TestStrmRedirectPlaybackInfoRewrite(t *testing.T) {
	payload := `{"MediaSources":[{"Id":"m1","Path":"/mnt/clouddrive/movies/demo.mkv","SupportsDirectStream":false,"SupportsDirectPlay":false,"DirectStreamUrl":""}]}`
	req := httptest.NewRequest(http.MethodPost, "http://example.com/emby/Items/123/PlaybackInfo", nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewBufferString(payload)),
		Request:    req,
	}
	rules := "/mnt/clouddrive/ => https://alist.example.com/d/"
	if err := rewriteStrmPlaybackInfoResponse(resp, rules); err != nil {
		t.Fatalf("rewriteStrmPlaybackInfoResponse failed: %v", err)
	}
	outBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read rewritten body: %v", err)
	}
	var out struct {
		MediaSources []struct {
			DirectStreamUrl      string `json:"DirectStreamUrl"`
			SupportsDirectStream bool   `json:"SupportsDirectStream"`
			SupportsDirectPlay   bool   `json:"SupportsDirectPlay"`
		} `json:"MediaSources"`
	}
	if err := json.Unmarshal(outBytes, &out); err != nil {
		t.Fatalf("unmarshal rewritten body: %v", err)
	}
	if len(out.MediaSources) != 1 {
		t.Fatalf("expected 1 media source")
	}
	got := out.MediaSources[0]
	if got.DirectStreamUrl != "https://alist.example.com/d/movies/demo.mkv" || !got.SupportsDirectStream || !got.SupportsDirectPlay {
		t.Fatalf("unexpected rewritten media source: %+v", got)
	}
}
