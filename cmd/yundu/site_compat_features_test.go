package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestNormalizeOutboundProxyURL(t *testing.T) {
	if got, err := normalizeOutboundProxyURL("  "); err != nil || got != "" {
		t.Fatalf("empty = (%q, %v), want empty nil", got, err)
	}
	if got, err := normalizeOutboundProxyURL("SOCKS5://user:pass@127.0.0.1:1080"); err != nil || got != "socks5://user:pass@127.0.0.1:1080" {
		t.Fatalf("socks5 = (%q, %v)", got, err)
	}
	if _, err := normalizeOutboundProxyURL("ftp://127.0.0.1:21"); err == nil {
		t.Fatal("expected error for unsupported ftp scheme")
	}
	if _, err := normalizeOutboundProxyURL("http://"); err == nil {
		t.Fatal("expected error for missing host")
	}
}

func TestApplySiteOutboundProxyTransport(t *testing.T) {
	tr := &http.Transport{}
	if err := applySiteOutboundProxyTransport(tr, "http://127.0.0.1:8888"); err != nil {
		t.Fatalf("http proxy error: %v", err)
	}
	if tr.Proxy == nil {
		t.Fatal("expected Proxy func to be set for http proxy")
	}
	tr2 := &http.Transport{}
	if err := applySiteOutboundProxyTransport(tr2, "socks5://127.0.0.1:1080"); err != nil {
		t.Fatalf("socks5 proxy error: %v", err)
	}
	if tr2.DialContext == nil {
		t.Fatal("expected DialContext to be set for socks5 proxy")
	}
}

func TestApplyCleanOriginHeaders(t *testing.T) {
	upstream, _ := url.Parse("https://emby.upstream.example:8920")
	h := http.Header{
		"X-Forwarded-For":   {"1.2.3.4"},
		"X-Real-Ip":         {"1.2.3.4"},
		"X-Forwarded-Proto": {"https"},
		"X-Forwarded-Host":  {"proxy.example.com"},
		"Via":               {"1.1 proxy"},
		"Origin":            {"https://proxy.example.com"},
		"Referer":           {"https://proxy.example.com/web/index.html?a=1"},
		"X-Emby-Token":      {"secret"},
	}
	applyCleanOriginHeaders(h, upstream)
	for _, stripped := range []string{"X-Forwarded-For", "X-Real-Ip", "X-Forwarded-Proto", "X-Forwarded-Host", "Via"} {
		if got := h.Get(stripped); got != "" {
			t.Fatalf("%s = %q, want empty", stripped, got)
		}
	}
	if got := h.Get("Origin"); got != "https://emby.upstream.example:8920" {
		t.Fatalf("Origin = %q", got)
	}
	if got := h.Get("Referer"); got != "https://emby.upstream.example:8920/web/index.html?a=1" {
		t.Fatalf("Referer = %q", got)
	}
	if got := h.Get("X-Emby-Token"); got != "secret" {
		t.Fatalf("X-Emby-Token = %q, want secret", got)
	}
}

func TestStripTranscodingFromPlaybackInfoResponse(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "https://proxy.example.com/emby/Items/123/PlaybackInfo", nil)
	body := `{"MediaSources":[{"Id":"1","SupportsDirectPlay":true,"SupportsTranscoding":true,"TranscodingUrl":"/emby/Videos/123/master.m3u8?api_key=abc","TranscodingSubProtocol":"hls","TranscodingContainer":"ts","DirectStreamUrl":"/emby/Videos/123/stream.mkv?Static=true"}]}`
	resp := &http.Response{
		StatusCode:    http.StatusOK,
		Request:       req,
		Header:        http.Header{"Content-Type": {"application/json; charset=utf-8"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
	if err := stripTranscodingFromPlaybackInfoResponse(resp); err != nil {
		t.Fatalf("stripTranscodingFromPlaybackInfoResponse: %v", err)
	}
	updated, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read updated body: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(updated, &parsed); err != nil {
		t.Fatalf("unmarshal updated body: %v", err)
	}
	src := parsed["MediaSources"].([]any)[0].(map[string]any)
	if src["SupportsTranscoding"] != false {
		t.Fatalf("SupportsTranscoding = %v, want false", src["SupportsTranscoding"])
	}
	if _, exists := src["TranscodingUrl"]; exists {
		t.Fatalf("expected TranscodingUrl to be removed")
	}
	if src["DirectStreamUrl"] != "/emby/Videos/123/stream.mkv?Static=true" {
		t.Fatalf("DirectStreamUrl = %v", src["DirectStreamUrl"])
	}
}

func TestIsEmbyTranscodeRequest(t *testing.T) {
	if !isEmbyTranscodeRequest(httptest.NewRequest(http.MethodGet, "/emby/Videos/123/master.m3u8?MediaSourceId=1", nil)) {
		t.Fatal("expected master.m3u8 to be detected as transcode request")
	}
	if !isEmbyTranscodeRequest(httptest.NewRequest(http.MethodGet, "/Videos/123/hls1/main/0.ts", nil)) {
		t.Fatal("expected hls1 segment to be detected as transcode request")
	}
	if isEmbyTranscodeRequest(httptest.NewRequest(http.MethodGet, "/emby/Videos/123/stream.mkv?Static=true", nil)) {
		t.Fatal("direct stream.mkv must not be blocked as transcode request")
	}
}

func TestHandleReverseProxyCheck(t *testing.T) {
	app := &App{}
	req := httptest.NewRequest(http.MethodGet, "https://emby.example.com/api/panel/reverse-proxy-check", nil)
	req.RemoteAddr = "127.0.0.1:45678"
	req.Header.Set("Range", "bytes=0-0")
	rec := httptest.NewRecorder()
	app.handleReverseProxyCheck(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if res["range_header_present"] != true {
		t.Fatalf("range_header_present = %v, want true", res["range_header_present"])
	}
	if !strings.Contains(res["nginx_config"].(string), "proxy_buffering off;") {
		t.Fatalf("expected nginx_config to contain proxy_buffering off;")
	}
}
