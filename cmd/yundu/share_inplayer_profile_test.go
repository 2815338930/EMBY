package main

import (
	"bytes"
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestInPlayerProfileSmartTitleBranches(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	gb := int64(1024 * 1024 * 1024)

	cases := []struct {
		name string
		snap inPlayerProfileSnapshot
		want string
	}{
		{
			name: "expiring within 24h",
			snap: inPlayerProfileSnapshot{Username: "alice", ExpiresAt: now.Add(6 * time.Hour), Now: now},
			want: "⚠️ 账号 · 今日到期",
		},
		{
			name: "expiring within 3 days",
			snap: inPlayerProfileSnapshot{Username: "alice", ExpiresAt: now.Add(40 * time.Hour), Now: now},
			want: "⚠️ 账号 · 剩2天",
		},
		{
			name: "low traffic warning overrides healthy expiry",
			snap: inPlayerProfileSnapshot{Username: "alice", ExpiresAt: now.Add(20 * 24 * time.Hour), Quota: 100 * gb, UsedBytes: 92 * gb, Now: now},
			want: "⚠️ 流量 · 仅剩8%",
		},
		{
			name: "healthy expiry",
			snap: inPlayerProfileSnapshot{Username: "alice", ExpiresAt: now.Add(28 * 24 * time.Hour), Quota: 100 * gb, UsedBytes: 20 * gb, Now: now},
			want: "我的 · 剩28天",
		},
		{
			name: "permanent with quota",
			snap: inPlayerProfileSnapshot{Username: "alice", Quota: 100 * gb, UsedBytes: 20 * gb, Now: now},
			want: "我的 · 剩80.0GB",
		},
		{
			name: "permanent unlimited",
			snap: inPlayerProfileSnapshot{Username: "alice", Now: now},
			want: "我的 · alice",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buildInPlayerProfileLibraryTitle(tc.snap)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInPlayerProfileViewsOrderFirstBeforeSwitch(t *testing.T) {
	app := newTestApp(t)
	db := app.db
	pm := app.pm

	siteA, err := db.CreateSiteRecord(Site{Name: "SNTP", TargetURL: "https://sntp.example", IngressMode: ingressModePath, PathPrefix: "/sntp", ListenPort: 21201, Enabled: true})
	if err != nil {
		t.Fatalf("create siteA: %v", err)
	}
	siteB, err := db.CreateSiteRecord(Site{Name: "UHD", TargetURL: "https://uhd.example", IngressMode: ingressModePath, PathPrefix: "/uhd", ListenPort: 21202, Enabled: true})
	if err != nil {
		t.Fatalf("create siteB: %v", err)
	}
	pm.mu.Lock()
	pm.proxies[siteA.ID] = &ProxyInstance{Site: *siteA}
	pm.proxies[siteB.ID] = &ProxyInstance{Site: *siteB}
	pm.mu.Unlock()

	user := createDanmakuTestShareUser(t, app, siteA.ID, "alice", "", true, 0, nil)
	expires := time.Now().Add(20 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if _, err := db.db.Exec(
		`UPDATE share_users SET route_prefix='alice', expires_at=?, traffic_quota=?, traffic_reset_day=1, max_devices=4, max_concurrent_streams=2, speed_limit=80 WHERE id=?`,
		expires, int64(100*1024*1024*1024), user.ID,
	); err != nil {
		t.Fatalf("update user: %v", err)
	}
	if _, err := db.db.Exec(`INSERT INTO share_user_sites(share_user_id, site_id, site_account_id, sort_order) VALUES(?, ?, 0, 2)`, user.ID, siteB.ID); err != nil {
		t.Fatalf("assign siteB: %v", err)
	}
	if err := pm.shares.reload(); err != nil {
		t.Fatalf("reload shares: %v", err)
	}

	rt := pm.shares
	rt.mu.RLock()
	shareState := rt.users[user.ID]
	rt.mu.RUnlock()

	virtualServerID := rt.personalVirtualServerID(user.ID)
	rawViews := `{"Items":[{"Name":"电影","Id":"movie-lib-1","ServerId":"upstream-srv","Type":"CollectionFolder"}],"TotalRecordCount":1}`
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(rawViews)),
		Request:    httptest.NewRequest(http.MethodGet, "https://emby.example/Users/u1/Views", nil),
	}

	if err := rt.injectInPlayerSwitchViewResponse(resp, "", user.ID, siteA.ID, virtualServerID); err != nil {
		t.Fatalf("inject switch: %v", err)
	}
	if err := rt.injectInPlayerProfileViewResponse(resp, "", shareState, "", *siteA, "1.2.3.4", virtualServerID); err != nil {
		t.Fatalf("inject profile: %v", err)
	}

	var parsed struct {
		Items            []map[string]any `json:"Items"`
		TotalRecordCount int              `json:"TotalRecordCount"`
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("unmarshal views: %v", err)
	}
	if parsed.TotalRecordCount != 3 || len(parsed.Items) != 3 {
		t.Fatalf("expected 3 items (profile, switch, real), got total=%d len=%d", parsed.TotalRecordCount, len(parsed.Items))
	}
	if got := parsed.Items[0]["Id"]; got != shareProfileLibraryID {
		t.Fatalf("Items[0] must be profile library (%s), got %v", shareProfileLibraryID, got)
	}
	if got := parsed.Items[1]["Id"]; got != shareSwitchLibraryID {
		t.Fatalf("Items[1] must be switch library (%s), got %v", shareSwitchLibraryID, got)
	}
	if got := parsed.Items[2]["Id"]; got != "movie-lib-1" {
		t.Fatalf("Items[2] must be real library, got %v", got)
	}
	if name, _ := parsed.Items[0]["Name"].(string); !strings.HasPrefix(name, "我的 · 剩") {
		t.Fatalf("unexpected profile library name %q", name)
	}
}

func TestInPlayerProfileSharedPathSingleSiteCardsAndEndpoints(t *testing.T) {
	app := newTestApp(t)
	db := app.db
	pm := app.pm

	site, err := db.CreateSiteRecord(Site{
		Name:            "UHD",
		TargetURL:       "https://uhd.example",
		IngressMode:     ingressModePath,
		PathPrefix:      "/uhd",
		ListenPort:      21203,
		Enabled:         true,
		EdgeRoutingMode: edgeRoutingModeMaster,
	})
	if err != nil {
		t.Fatalf("create site: %v", err)
	}
	pm.mu.Lock()
	pm.proxies[site.ID] = &ProxyInstance{Site: *site}
	pm.mu.Unlock()

	// Single-site share user WITHOUT personal route prefix.
	user := createDanmakuTestShareUser(t, app, site.ID, "bob", "", true, 0, nil)
	if _, err := db.db.Exec(
		`UPDATE share_users SET traffic_quota=?, traffic_reset_day=15, max_devices=3, max_concurrent_streams=2, speed_limit=50 WHERE id=?`,
		int64(100*1024*1024*1024), user.ID,
	); err != nil {
		t.Fatalf("update bob: %v", err)
	}
	if err := pm.shares.reload(); err != nil {
		t.Fatalf("reload shares: %v", err)
	}

	rt := pm.shares
	rt.mu.Lock()
	shareState := rt.users[user.ID]
	shareState.persistedUsed = 20 * 1024 * 1024 * 1024
	sessionHash := shareTokenHash("bob-session-token")
	rt.sessions[sessionHash] = shareSessionEntry{
		userID:       user.ID,
		siteID:       site.ID,
		deviceID:     "dev-bob-1",
		deviceName:   "Windows",
		clientName:   "Hills",
		clientIP:     "1.2.3.4",
		egressNodeID: -1,
	}
	rt.mu.Unlock()

	// 1. /Views injects profile card at index 0 and preserves upstream ServerId.
	rawViews := `{"Items":[{"Name":"电影","Id":"m1","ServerId":"upstream-uhd-srv"}],"TotalRecordCount":1}`
	viewsResp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(rawViews)),
		Request:    httptest.NewRequest(http.MethodGet, "https://emby.example/Users/u1/Views", nil),
	}
	if err := rt.injectInPlayerProfileViewResponse(viewsResp, "", shareState, sessionHash, *site, "1.2.3.4", ""); err != nil {
		t.Fatalf("inject profile on shared path: %v", err)
	}
	var viewsOut struct {
		Items            []map[string]any `json:"Items"`
		TotalRecordCount int              `json:"TotalRecordCount"`
	}
	body, _ := io.ReadAll(viewsResp.Body)
	if err := json.Unmarshal(body, &viewsOut); err != nil {
		t.Fatalf("unmarshal views: %v", err)
	}
	if len(viewsOut.Items) != 2 || viewsOut.Items[0]["Id"] != shareProfileLibraryID {
		t.Fatalf("expected profile card at index 0, got %+v", viewsOut.Items)
	}
	if viewsOut.Items[0]["ServerId"] != "upstream-uhd-srv" {
		t.Fatalf("expected inherited upstream ServerId, got %v", viewsOut.Items[0]["ServerId"])
	}

	// 2. Listing items under profile library returns all 5 cards (with self-service card retained when notice empty).
	req := httptest.NewRequest(http.MethodGet, "https://emby.example/Users/u1/Items?ParentId="+shareProfileLibraryID, nil)
	rec := httptest.NewRecorder()
	if !rt.handleInPlayerProfileCardRequest(rec, req, *site, shareState, sessionHash, "1.2.3.4", "") {
		t.Fatalf("expected profile list request to be handled")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var listResp struct {
		Items            []map[string]any `json:"Items"`
		TotalRecordCount int              `json:"TotalRecordCount"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if listResp.TotalRecordCount != 5 || len(listResp.Items) != 5 {
		t.Fatalf("expected 5 profile cards, got %d", len(listResp.Items))
	}
	if name, _ := listResp.Items[4]["Name"].(string); name != "🔗 自助管理页" {
		t.Fatalf("expected default 5th card to be self-service tip, got %q", name)
	}
	if overview, _ := listResp.Items[1]["Overview"].(string); !strings.Contains(overview, "限速 50 Mbps") || !strings.Contains(overview, "每月 15 号") {
		t.Fatalf("unexpected traffic overview: %q", overview)
	}

	// 3. Setting admin notice immediately switches 5th card to 📢 站长公告.
	settings := db.currentSystemSettings()
	settings.InPlayerProfileNotice = "今晚 02:00 维护 10 分钟"
	if err := db.saveSystemSettings(settings); err != nil {
		t.Fatalf("save notice: %v", err)
	}
	recLatest := httptest.NewRecorder()
	reqLatest := httptest.NewRequest(http.MethodGet, "https://emby.example/Users/u1/Items/Latest?ParentId="+shareProfileLibraryID, nil)
	if !rt.handleInPlayerProfileCardRequest(recLatest, reqLatest, *site, shareState, sessionHash, "1.2.3.4", "") {
		t.Fatalf("expected Latest request to be handled")
	}
	var latestItems []map[string]any
	if err := json.Unmarshal(recLatest.Body.Bytes(), &latestItems); err != nil {
		t.Fatalf("unmarshal latest: %v", err)
	}
	if len(latestItems) != 5 || latestItems[4]["Name"] != "📢 站长公告" {
		t.Fatalf("expected notice card on Latest, got %+v", latestItems[4])
	}
	if ov, _ := latestItems[4]["Overview"].(string); !strings.Contains(ov, "今晚 02:00 维护 10 分钟") || !strings.Contains(ov, "/me") {
		t.Fatalf("notice overview missing content or /me hint: %q", ov)
	}

	// 4. Tokenless image request succeeds with valid PNG and privacy-safe headers.
	imgRec := httptest.NewRecorder()
	imgReq := httptest.NewRequest(http.MethodGet, "https://emby.example/Items/"+shareProfileLibraryID+"/Images/Primary?tag=p-lib-ok-b80", nil)
	if !rt.handleInPlayerProfileCardRequest(imgRec, imgReq, *site, nil, "", "", "") {
		t.Fatalf("expected tokenless profile image to be handled")
	}
	if imgRec.Code != http.StatusOK || imgRec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("unexpected image response: code=%d ct=%q", imgRec.Code, imgRec.Header().Get("Content-Type"))
	}
	if cc := imgRec.Header().Get("Cache-Control"); cc != "private, max-age=300" {
		t.Fatalf("unexpected Cache-Control %q", cc)
	}
	decoded, err := png.Decode(bytes.NewReader(imgRec.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode png: %v", err)
	}
	if decoded.Bounds().Dx() != 640 || decoded.Bounds().Dy() != 360 {
		t.Fatalf("expected 640x360 landscape library png, got %v", decoded.Bounds())
	}

	// 5. Unauthenticated JSON list is rejected with 401.
	unauthRec := httptest.NewRecorder()
	unauthReq := httptest.NewRequest(http.MethodGet, "https://emby.example/Users/u1/Items?ParentId="+shareProfileLibraryID, nil)
	if !rt.handleInPlayerProfileCardRequest(unauthRec, unauthReq, *site, nil, "", "", "") || unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated profile list, got %d", unauthRec.Code)
	}

	// 6. Auxiliary endpoints (PlaybackInfo, FavoriteItems, Videos) behave cleanly.
	pbRec := httptest.NewRecorder()
	pbReq := httptest.NewRequest(http.MethodPost, "https://emby.example/Items/"+shareProfileCardExpiryID+"/PlaybackInfo", nil)
	if !rt.handleInPlayerProfileCardRequest(pbRec, pbReq, *site, shareState, sessionHash, "1.2.3.4", "") || pbRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on PlaybackInfo, got %d", pbRec.Code)
	}
	favRec := httptest.NewRecorder()
	favReq := httptest.NewRequest(http.MethodPost, "https://emby.example/Users/u1/FavoriteItems/"+shareProfileCardExpiryID, nil)
	if !rt.handleInPlayerProfileCardRequest(favRec, favReq, *site, shareState, sessionHash, "1.2.3.4", "") || favRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on FavoriteItems, got %d", favRec.Code)
	}
	vidRec := httptest.NewRecorder()
	vidReq := httptest.NewRequest(http.MethodGet, "https://emby.example/Videos/"+shareProfileCardExpiryID+"/stream", nil)
	if !rt.handleInPlayerProfileCardRequest(vidRec, vidReq, *site, shareState, sessionHash, "1.2.3.4", "") || vidRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on Videos stream, got %d", vidRec.Code)
	}

	// 7. Turning off in_player_profile_enabled stops injection immediately.
	settings.InPlayerProfileEnabled = false
	if err := db.saveSystemSettings(settings); err != nil {
		t.Fatalf("disable profile: %v", err)
	}
	viewsResp2 := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(rawViews)),
		Request:    httptest.NewRequest(http.MethodGet, "https://emby.example/Users/u1/Views", nil),
	}
	if err := rt.injectInPlayerProfileViewResponse(viewsResp2, "", shareState, sessionHash, *site, "1.2.3.4", ""); err != nil {
		t.Fatalf("inject disabled: %v", err)
	}
	body2, _ := io.ReadAll(viewsResp2.Body)
	if strings.Contains(string(body2), shareProfileLibraryID) {
		t.Fatalf("profile card should not be injected when disabled")
	}
}

func TestInPlayerProfileSettingsNoticeValidation(t *testing.T) {
	app := newTestApp(t)
	settings := app.db.currentSystemSettings()
	if !settings.InPlayerProfileEnabled {
		t.Fatalf("expected InPlayerProfileEnabled to default to true")
	}
	settings.InPlayerProfileNotice = "  第一行\r\n第二行  "
	if err := app.db.saveSystemSettings(settings); err != nil {
		t.Fatalf("save valid notice: %v", err)
	}
	loaded, err := app.db.loadSystemSettings()
	if err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	if loaded.InPlayerProfileNotice != "第一行\n第二行" {
		t.Fatalf("expected normalized notice, got %q", loaded.InPlayerProfileNotice)
	}

	settings.InPlayerProfileNotice = strings.Repeat("公", 501)
	if err := app.db.saveSystemSettings(settings); err == nil {
		t.Fatalf("expected notice > 500 runes to be rejected")
	}
}
