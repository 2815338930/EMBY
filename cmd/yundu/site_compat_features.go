package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/proxy"
)

func normalizeOutboundProxyURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid outbound_proxy_url: %w", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return "", fmt.Errorf("outbound_proxy_url scheme must be http, https, socks5, or socks5h")
	}
	if strings.TrimSpace(parsed.Hostname()) == "" {
		return "", fmt.Errorf("outbound_proxy_url must include a host")
	}
	if parsed.Port() != "" {
		port, portErr := strconv.Atoi(parsed.Port())
		if portErr != nil || port < 1 || port > 65535 {
			return "", fmt.Errorf("outbound_proxy_url has an invalid port")
		}
	}
	parsed.Scheme = scheme
	return parsed.String(), nil
}

func applySiteOutboundProxyTransport(transport *http.Transport, proxyRaw string) error {
	if transport == nil {
		return nil
	}
	trimmed := strings.TrimSpace(proxyRaw)
	if trimmed == "" {
		return nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return err
	}
	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "http", "https":
		transport.Proxy = http.ProxyURL(parsed)
		return nil
	case "socks5", "socks5h":
		baseDialer := &net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}
		dialer, err := proxy.FromURL(parsed, baseDialer)
		if err != nil {
			return fmt.Errorf("configure socks5 outbound proxy: %w", err)
		}
		transport.Proxy = nil
		if ctxDialer, ok := dialer.(proxy.ContextDialer); ok {
			transport.DialContext = ctxDialer.DialContext
		} else {
			transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				return dialer.Dial(network, addr)
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported outbound proxy scheme %q", parsed.Scheme)
	}
}

func applyCleanOriginHeaders(header http.Header, upstream *url.URL) {
	if header == nil {
		return
	}
	for _, name := range []string{
		"X-Forwarded-For",
		"X-Real-IP",
		"X-Forwarded-Proto",
		"X-Forwarded-Host",
		"X-Forwarded-Port",
		"X-Forwarded-Server",
		"Forwarded",
		"Via",
		"CF-Connecting-IP",
		"True-Client-IP",
		"X-Original-URL",
		"X-Rewrite-URL",
	} {
		header.Del(name)
	}
	if upstream == nil || upstream.Scheme == "" || upstream.Host == "" {
		return
	}
	origin := upstream.Scheme + "://" + upstream.Host
	if strings.TrimSpace(header.Get("Origin")) != "" {
		header.Set("Origin", origin)
	}
	if rawRef := strings.TrimSpace(header.Get("Referer")); rawRef != "" {
		if refURL, err := url.Parse(rawRef); err == nil {
			refURL.Scheme = upstream.Scheme
			refURL.Host = upstream.Host
			header.Set("Referer", refURL.String())
		} else {
			header.Set("Referer", origin+"/")
		}
	}
}

func isEmbyTranscodeRequest(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	p := strings.ToLower(r.URL.Path)
	if !strings.Contains(p, "/videos/") && !strings.Contains(p, "/audio/") {
		return false
	}
	if strings.Contains(p, "/hls1/") ||
		strings.HasSuffix(p, "/master.m3u8") ||
		strings.HasSuffix(p, "/main.m3u8") ||
		strings.HasSuffix(p, "/live.m3u8") {
		return true
	}
	return false
}

func isEmbyDownloadRequest(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	p := strings.ToLower(strings.TrimSuffix(r.URL.Path, "/"))
	if strings.HasSuffix(p, "/download") && strings.Contains(p, "/items/") {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("download")), "true") ||
		strings.TrimSpace(r.URL.Query().Get("download")) == "1" {
		return true
	}
	return false
}

func stripTranscodingFromPlaybackInfoResponse(resp *http.Response) error {
	if resp == nil || resp.Body == nil || resp.Request == nil || resp.Request.URL == nil {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	if !isPlaybackInfoRequest(resp.Request.URL.Path) {
		return nil
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if ct != "" && !strings.Contains(ct, "json") {
		return nil
	}
	if enc := strings.TrimSpace(strings.ToLower(resp.Header.Get("Content-Encoding"))); enc != "" && enc != "identity" {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	_ = resp.Body.Close()

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	rawSources, ok := payload["MediaSources"].([]any)
	if !ok {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	modified := false
	for _, item := range rawSources {
		src, ok := item.(map[string]any)
		if !ok {
			continue
		}
		src["SupportsTranscoding"] = false
		delete(src, "TranscodingUrl")
		delete(src, "TranscodingSubProtocol")
		delete(src, "TranscodingContainer")
		modified = true
	}
	if !modified {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	resp.Body = io.NopCloser(bytes.NewReader(encoded))
	resp.ContentLength = int64(len(encoded))
	resp.Header.Set("Content-Length", strconv.Itoa(len(encoded)))
	resp.Header.Del("Content-Encoding")
	return nil
}

type hiddenLibrariesContextKey struct{}

func isEmbyLibraryViewsRequest(rawPath string) bool {
	p := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(rawPath), "/"))
	p = strings.TrimPrefix(p, "/emby")
	return strings.HasPrefix(p, "/users/") && strings.HasSuffix(p, "/views")
}

func parseHiddenLibrariesSet(raw string) map[string]struct{} {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	out := make(map[string]struct{})
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == '\n' || r == ';'
	}) {
		v := strings.ToLower(strings.TrimSpace(part))
		if v != "" {
			out[v] = struct{}{}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func filterHiddenLibrariesFromResponse(resp *http.Response, hidden map[string]struct{}) error {
	if len(hidden) == 0 || resp == nil || resp.Body == nil || resp.Request == nil || resp.Request.URL == nil {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !isEmbyLibraryViewsRequest(resp.Request.URL.Path) {
		return nil
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if ct != "" && !strings.Contains(ct, "json") {
		return nil
	}
	if enc := strings.TrimSpace(strings.ToLower(resp.Header.Get("Content-Encoding"))); enc != "" && enc != "identity" {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	_ = resp.Body.Close()

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	rawItems, ok := payload["Items"].([]any)
	if !ok {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	filtered := make([]any, 0, len(rawItems))
	for _, it := range rawItems {
		m, ok := it.(map[string]any)
		if !ok {
			filtered = append(filtered, it)
			continue
		}
		name, _ := m["Name"].(string)
		id, _ := m["Id"].(string)
		if _, matchName := hidden[strings.ToLower(strings.TrimSpace(name))]; matchName {
			continue
		}
		if _, matchID := hidden[strings.ToLower(strings.TrimSpace(id))]; matchID {
			continue
		}
		filtered = append(filtered, it)
	}
	if len(filtered) == len(rawItems) {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	payload["Items"] = filtered
	if _, hasTotal := payload["TotalRecordCount"]; hasTotal {
		payload["TotalRecordCount"] = len(filtered)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	resp.Body = io.NopCloser(bytes.NewReader(encoded))
	resp.ContentLength = int64(len(encoded))
	resp.Header.Set("Content-Length", strconv.Itoa(len(encoded)))
	resp.Header.Del("Content-Encoding")
	return nil
}

type strmRedirectRule struct {
	Prefix string
	Target string
}

func parseStrmRedirectRules(raw string) []strmRedirectRule {
	var rules []strmRedirectRule
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=>", 2)
		if len(parts) != 2 {
			continue
		}
		prefix := strings.TrimSpace(parts[0])
		target := strings.TrimSpace(parts[1])
		if prefix == "" || target == "" {
			continue
		}
		if !strings.HasPrefix(strings.ToLower(target), "http://") && !strings.HasPrefix(strings.ToLower(target), "https://") {
			continue
		}
		rules = append(rules, strmRedirectRule{Prefix: prefix, Target: target})
	}
	return rules
}

func rewriteStrmPlaybackInfoResponse(resp *http.Response, rawRules string) error {
	rules := parseStrmRedirectRules(rawRules)
	if len(rules) == 0 || resp == nil || resp.Body == nil || resp.Request == nil || resp.Request.URL == nil {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !isPlaybackInfoRequest(resp.Request.URL.Path) {
		return nil
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if ct != "" && !strings.Contains(ct, "json") {
		return nil
	}
	if enc := strings.TrimSpace(strings.ToLower(resp.Header.Get("Content-Encoding"))); enc != "" && enc != "identity" {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	_ = resp.Body.Close()

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	rawSources, ok := payload["MediaSources"].([]any)
	if !ok {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	modified := false
	for _, item := range rawSources {
		src, ok := item.(map[string]any)
		if !ok {
			continue
		}
		pathStr, _ := src["Path"].(string)
		if pathStr == "" {
			continue
		}
		for _, rule := range rules {
			if strings.HasPrefix(pathStr, rule.Prefix) {
				rest := strings.TrimPrefix(pathStr, rule.Prefix)
				newURL := strings.TrimRight(rule.Target, "/") + "/" + strings.TrimLeft(rest, "/")
				src["DirectStreamUrl"] = newURL
				src["SupportsDirectStream"] = true
				src["SupportsDirectPlay"] = true
				modified = true
				break
			}
		}
	}
	if !modified {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	resp.Body = io.NopCloser(bytes.NewReader(encoded))
	resp.ContentLength = int64(len(encoded))
	resp.Header.Set("Content-Length", strconv.Itoa(len(encoded)))
	resp.Header.Del("Content-Encoding")
	return nil
}

func (a *App) handleReverseProxyCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		a.jsonErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	remoteIP := strings.TrimSpace(r.RemoteAddr)
	if hostPart, _, err := net.SplitHostPort(remoteIP); err == nil && hostPart != "" {
		remoteIP = hostPart
	}
	parsedRemote := net.ParseIP(remoteIP)
	trustedHit := parsedRemote != nil && isTrustedProxy(parsedRemote, a.trustedProxies)
	resolvedIP := requestClientIP(r, a.trustedProxies)
	xRealIP := strings.TrimSpace(r.Header.Get("X-Real-IP"))
	xForwardedFor := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
	xForwardedProto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	host := strings.TrimSpace(r.Host)
	rangeHeader := strings.TrimSpace(r.Header.Get("Range"))

	isLoopbackResolved := resolvedIP == "127.0.0.1" || resolvedIP == "::1" || strings.HasPrefix(resolvedIP, "127.")
	var warnings []string
	if trustedHit && xRealIP == "" && xForwardedFor == "" {
		warnings = append(warnings, "检测到来自可信代理的回源请求，但缺少 X-Real-IP / X-Forwarded-For 请求头，三网识别将失效。")
	}
	if !trustedHit && (xRealIP != "" || xForwardedFor != "") {
		warnings = append(warnings, "请求携带了转发头，但当前来源 IP 未在 TRUSTED_PROXY_CIDRS 信任列表中，已被安全忽略。")
	}
	if isLoopbackResolved {
		warnings = append(warnings, "当前解析到的客户端 IP 为回环地址（127.0.0.1 / ::1），请检查宝塔/Nginx 是否传递了真实 $remote_addr。")
	}
	if xForwardedProto == "" && r.TLS == nil {
		warnings = append(warnings, "未检测到 X-Forwarded-Proto，若外层使用 HTTPS 反代，请在 Nginx 中设置 proxy_set_header X-Forwarded-Proto $scheme;。")
	}

	upstreamPort := "9090"
	if p := strings.TrimSpace(os.Getenv("PORT")); p != "" {
		upstreamPort = p
	}
	serverName := host
	if serverName == "" {
		serverName = "emby.example.com"
	}
	if h, _, err := net.SplitHostPort(serverName); err == nil && h != "" {
		serverName = h
	}
	nginxConfig := fmt.Sprintf(`# 宝塔面板 / Nginx 反向代理推荐配置（已针对 Emby 流媒体与 Range 播放优化）
location / {
    proxy_pass http://127.0.0.1:%s;
    proxy_http_version 1.1;

    proxy_set_header Host $http_host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $http_connection;

    # 关键：关闭缓冲与压缩，避免视频有速度但客户端不加载 / 499
    proxy_buffering off;
    proxy_request_buffering off;
    proxy_cache off;
    gzip off;

    proxy_read_timeout 3600s;
    proxy_send_timeout 3600s;
    client_max_body_size 0;
}
# 提示：当前检测到面板 Host 为 %s`, upstreamPort, serverName)

	a.jsonOK(w, map[string]any{
		"remote_addr":            remoteIP,
		"resolved_client_ip":     resolvedIP,
		"trusted_proxy_matched":  trustedHit,
		"is_loopback_client_ip":  isLoopbackResolved,
		"host":                   host,
		"x_real_ip":              xRealIP,
		"x_forwarded_for":        xForwardedFor,
		"x_forwarded_proto":      xForwardedProto,
		"range_header_present":   rangeHeader != "",
		"warnings":               warnings,
		"nginx_config":           nginxConfig,
	})
}
