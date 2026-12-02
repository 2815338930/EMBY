package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const telegramMiniAppMaxAge = 24 * time.Hour

type telegramMiniAppUser struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	Username  string `json:"username"`
}

func verifyTelegramWebAppInitData(initData, botToken string, now time.Time) (*telegramMiniAppUser, error) {
	initData = strings.TrimSpace(initData)
	botToken = strings.TrimSpace(botToken)
	if initData == "" || botToken == "" {
		return nil, errors.New("missing initData or bot token")
	}
	values, err := url.ParseQuery(initData)
	if err != nil {
		return nil, errors.New("invalid initData query")
	}
	hashHex := strings.ToLower(strings.TrimSpace(values.Get("hash")))
	if hashHex == "" {
		return nil, errors.New("missing initData hash")
	}
	providedHash, err := hex.DecodeString(hashHex)
	if err != nil || len(providedHash) != sha256.Size {
		return nil, errors.New("invalid initData hash format")
	}

	keys := make([]string, 0, len(values))
	for k := range values {
		if k == "hash" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+values.Get(k))
	}
	dataCheckString := strings.Join(lines, "\n")

	secretMAC := hmac.New(sha256.New, []byte("WebAppData"))
	_, _ = secretMAC.Write([]byte(botToken))
	secretKey := secretMAC.Sum(nil)

	checkMAC := hmac.New(sha256.New, secretKey)
	_, _ = checkMAC.Write([]byte(dataCheckString))
	expectedHash := checkMAC.Sum(nil)
	if !hmac.Equal(providedHash, expectedHash) {
		return nil, errors.New("initData signature mismatch")
	}

	authDateStr := strings.TrimSpace(values.Get("auth_date"))
	authSec, err := strconv.ParseInt(authDateStr, 10, 64)
	if err != nil || authSec <= 0 {
		return nil, errors.New("invalid auth_date")
	}
	authAt := time.Unix(authSec, 0)
	if now.Sub(authAt) > telegramMiniAppMaxAge || authAt.Sub(now) > 5*time.Minute {
		return nil, errors.New("initData expired")
	}

	rawUser := strings.TrimSpace(values.Get("user"))
	if rawUser == "" {
		return nil, errors.New("missing user in initData")
	}
	var user telegramMiniAppUser
	if err := json.Unmarshal([]byte(rawUser), &user); err != nil || user.ID <= 0 {
		return nil, errors.New("invalid user payload")
	}
	return &user, nil
}

func (a *App) authorizeTelegramMiniAppRequest(r *http.Request) (*telegramMiniAppUser, error) {
	if a == nil || a.db == nil {
		return nil, errors.New("service unavailable")
	}
	a.telegramConfigMu.RLock()
	stored, err := a.db.telegramReportSettings()
	a.telegramConfigMu.RUnlock()
	if err != nil || stored.Bot == nil || !stored.Bot.Enabled || strings.TrimSpace(stored.BotTokenCiphertext) == "" {
		return nil, errors.New("Telegram Bot 未启用或未配置 Token")
	}
	botToken, err := decryptTelegramBotToken(stored.BotTokenCiphertext)
	if err != nil || strings.TrimSpace(botToken) == "" {
		return nil, errors.New("Bot Token 无法解密，请重新保存")
	}
	initData := strings.TrimSpace(r.Header.Get("X-Telegram-Init-Data"))
	user, err := verifyTelegramWebAppInitData(initData, botToken, time.Now())
	if err != nil {
		return nil, err
	}
	if !slices.Contains(stored.Bot.AdminIDs, user.ID) {
		return nil, errors.New("仅限配置的管理员 Telegram 账号访问")
	}
	return user, nil
}

func (a *App) handleTelegramMiniAppOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		a.jsonErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	user, err := a.authorizeTelegramMiniAppRequest(r)
	if err != nil {
		a.jsonErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	if a.pm == nil {
		a.jsonErr(w, http.StatusServiceUnavailable, "proxy manager unavailable")
		return
	}
	a.pm.FlushTraffic()
	snap, err := a.pm.TrafficSnapshot()
	if err != nil {
		a.jsonErr(w, http.StatusInternalServerError, "读取概览失败")
		return
	}
	sites, err := a.db.ListSites()
	if err != nil {
		a.jsonErr(w, http.StatusInternalServerError, "读取站点失败")
		return
	}
	type miniSiteView struct {
		ID             int64  `json:"id"`
		Name           string `json:"name"`
		Enabled        bool   `json:"enabled"`
		Running        bool   `json:"running"`
		IngressMode    string `json:"ingress_mode"`
		CleanOrigin    bool   `json:"clean_origin"`
		BlockTranscode bool   `json:"block_transcode"`
		BlockDownload  bool   `json:"block_download"`
		MonthlyTraffic int64  `json:"monthly_traffic"`
	}
	siteViews := make([]miniSiteView, 0, len(sites))
	for _, s := range sites {
		siteViews = append(siteViews, miniSiteView{
			ID:             s.ID,
			Name:           s.Name,
			Enabled:        s.Enabled,
			Running:        a.pm.IsRunning(s.ID),
			IngressMode:    s.IngressMode,
			CleanOrigin:    s.CleanOrigin,
			BlockTranscode: s.BlockTranscode,
			BlockDownload:  s.BlockDownload,
			MonthlyTraffic: s.TrafficUsed,
		})
	}
	type miniNodeView struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		Online  bool   `json:"online"`
		Enabled bool   `json:"enabled"`
		CTMs    int    `json:"ct_ms,omitempty"`
		CUMs    int    `json:"cu_ms,omitempty"`
		CMMs    int    `json:"cm_ms,omitempty"`
	}
	var nodeViews []miniNodeView
	if a.pm != nil && a.pm.edges != nil {
		now := time.Now()
		a.pm.edges.mu.RLock()
		for _, n := range a.pm.edges.nodes {
			ct := ispProbeLatencyForGroup(n.ispHealth, ispGroupCT)
			if ct >= 1<<30 {
				ct = 0
			}
			cu := ispProbeLatencyForGroup(n.ispHealth, ispGroupCU)
			if cu >= 1<<30 {
				cu = 0
			}
			cm := ispProbeLatencyForGroup(n.ispHealth, ispGroupCM)
			if cm >= 1<<30 {
				cm = 0
			}
			nodeViews = append(nodeViews, miniNodeView{
				ID:      n.id,
				Name:    n.name,
				Online:  n.isOnline(now),
				Enabled: n.enabled,
				CTMs:    ct,
				CUMs:    cu,
				CMMs:    cm,
			})
		}
		a.pm.edges.mu.RUnlock()
		sort.Slice(nodeViews, func(i, j int) bool { return nodeViews[i].ID < nodeViews[j].ID })
	}
	activeStreams := 0
	if a.pm != nil && a.pm.shares != nil {
		for _, cnt := range a.pm.shares.activeWatchingCountsByNode(time.Now(), "") {
			activeStreams += cnt
		}
	}
	a.jsonOK(w, map[string]any{
		"admin":           user,
		"app_version":     appVersion,
		"total_sites":     snap.TotalSites,
		"running_sites":   snap.RunningSites,
		"monthly_traffic": snap.MonthlyTraffic,
		"total_traffic":   snap.TotalTraffic,
		"uptime_seconds":  snap.UptimeSeconds,
		"active_streams":  activeStreams,
		"sites":           siteViews,
		"nodes":           nodeViews,
	})
}

func (a *App) handleTelegramMiniAppSiteToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		a.jsonErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if _, err := a.authorizeTelegramMiniAppRequest(r); err != nil {
		a.jsonErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var req struct {
		SiteID  int64 `json:"site_id"`
		Enabled bool  `json:"enabled"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil || req.SiteID <= 0 {
		a.jsonErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	site, err := a.db.GetSite(req.SiteID)
	if err != nil {
		a.jsonErr(w, http.StatusNotFound, "站点不存在")
		return
	}
	if err := a.db.SetSiteEnabled(req.SiteID, req.Enabled); err != nil {
		a.jsonErr(w, http.StatusInternalServerError, "更新站点状态失败")
		return
	}
	if req.Enabled {
		site.Enabled = true
		if err := a.pm.StartSite(*site); err != nil {
			a.jsonErr(w, http.StatusInternalServerError, fmt.Sprintf("启动站点失败: %v", err))
			return
		}
	} else {
		a.pm.StopSite(req.SiteID)
	}
	a.jsonOK(w, map[string]any{"site_id": req.SiteID, "enabled": req.Enabled, "running": a.pm.IsRunning(req.SiteID)})
}

func (a *App) tgMiniAppAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, err := a.authorizeTelegramMiniAppRequest(r); err != nil {
			a.jsonErr(w, http.StatusUnauthorized, err.Error())
			return
		}
		next(w, r)
	}
}

func (a *App) handleTelegramMiniAppShareUserByID(w http.ResponseWriter, r *http.Request) {
	clone := r.Clone(r.Context())
	u := *r.URL
	u.Path = "/api/share-users/" + strings.TrimPrefix(r.URL.Path, "/api/tg-miniapp/accounts/")
	clone.URL = &u
	a.handleShareUserByID(w, clone)
}

func (a *App) handleTelegramMiniAppPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		a.jsonErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' https://telegram.org; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'self' https://web.telegram.org https://*.telegram.org")
	w.Header().Del("X-Frame-Options")
	_, _ = w.Write([]byte(telegramMiniAppHTML))
}

func (a *App) handleTelegramMiniAppScript(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		a.jsonErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(telegramMiniAppJS))
}

const telegramMiniAppHTML = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width,initial-scale=1,maximum-scale=1,user-scalable=no,viewport-fit=cover" />
  <title>维昼 · WeiZhou Mini App</title>
  <script src="https://telegram.org/js/telegram-web-app.js"></script>
  <style>
    :root {
      --bg: #f4f5f7;
      --surface: #ffffff;
      --surface-2: #f0f2f5;
      --text: #111827;
      --text-2: #4b5563;
      --hint: #6b7280;
      --accent: #f95725;
      --accent-soft: rgba(249, 87, 37, 0.12);
      --accent-text: #ffffff;
      --border: rgba(15, 23, 42, 0.08);
      --shadow: 0 2px 10px rgba(15, 23, 42, 0.04);
      --good: #16a34a;
      --good-soft: rgba(22, 163, 74, 0.12);
      --warn: #d97706;
      --warn-soft: rgba(217, 119, 6, 0.12);
      --bad: #dc2626;
      --bad-soft: rgba(220, 38, 38, 0.12);
    }
    @media (prefers-color-scheme: dark) {
      :root {
        --bg: #0b0d12;
        --surface: #141720;
        --surface-2: #1c202c;
        --text: #f3f4f6;
        --text-2: #cbd5e1;
        --hint: #94a3b8;
        --border: rgba(255, 255, 255, 0.08);
        --shadow: 0 2px 12px rgba(0, 0, 0, 0.3);
      }
    }
    html.tg-dark {
      --bg: #0b0d12;
      --surface: #141720;
      --surface-2: #1c202c;
      --text: #f3f4f6;
      --text-2: #cbd5e1;
      --hint: #94a3b8;
      --border: rgba(255, 255, 255, 0.08);
      --shadow: 0 2px 12px rgba(0, 0, 0, 0.3);
    }
    html.tg-light {
      --bg: #f4f5f7;
      --surface: #ffffff;
      --surface-2: #f0f2f5;
      --text: #111827;
      --text-2: #4b5563;
      --hint: #6b7280;
      --border: rgba(15, 23, 42, 0.08);
      --shadow: 0 2px 10px rgba(15, 23, 42, 0.04);
    }
    * { box-sizing: border-box; -webkit-tap-highlight-color: transparent; }
    body { margin: 0; padding: 12px 14px calc(76px + env(safe-area-inset-bottom)); background: var(--bg); color: var(--text); font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; }
    .head { display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 6px 2px 14px; }
    .brand { display: flex; align-items: center; gap: 9px; min-width: 0; }
    .brand-mark { width: 30px; height: 30px; border-radius: 9px; background: var(--surface); border: 1px solid var(--border); padding: 3px; display: grid; place-items: center; flex-shrink: 0; }
    .brand-mark img { width: 100%; height: 100%; object-fit: contain; }
    .brand-name { font-size: 16px; font-weight: 700; letter-spacing: -0.02em; }
    .ver { padding: 2px 7px; border-radius: 999px; background: var(--surface); border: 1px solid var(--border); font-size: 10.5px; color: var(--hint); font-family: ui-monospace, SFMono-Regular, monospace; }
    .btn { border: 0; border-radius: 10px; padding: 8px 13px; font-size: 12.5px; font-weight: 600; background: var(--accent); color: var(--accent-text); cursor: pointer; white-space: nowrap; transition: opacity .15s; }
    .btn:disabled { opacity: 0.55; }
    .btn.sm { padding: 5px 10px; font-size: 11.5px; border-radius: 8px; }
    .btn.ghost { background: var(--surface); color: var(--text); border: 1px solid var(--border); }
    .btn.danger { background: var(--bad-soft); color: var(--bad); border: 1px solid rgba(220,38,38,0.22); }
    .kpis { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; margin-bottom: 14px; }
    .kpi { background: var(--surface); border: 1px solid var(--border); box-shadow: var(--shadow); border-radius: 16px; padding: 13px 14px; }
    .kpi .k { font-size: 11.5px; color: var(--hint); font-weight: 500; }
    .kpi .v { font-size: 19px; font-weight: 700; margin-top: 4px; font-variant-numeric: tabular-nums; }
    h2 { font-size: 13px; color: var(--hint); margin: 16px 0 8px; font-weight: 600; display: flex; align-items: center; justify-content: space-between; }
    .list { display: flex; flex-direction: column; gap: 9px; }
    .item { display: flex; align-items: center; justify-content: space-between; gap: 10px; background: var(--surface); border: 1px solid var(--border); box-shadow: var(--shadow); border-radius: 14px; padding: 12px 13px; }
    .item.col { flex-direction: column; align-items: stretch; }
    .item-top { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
    .meta { min-width: 0; flex: 1; }
    .name { font-size: 14px; font-weight: 600; display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
    .sub { font-size: 11.5px; color: var(--hint); margin-top: 3px; line-height: 1.45; word-break: break-all; }
    .acts { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
    .pill { display: inline-flex; align-items: center; gap: 5px; padding: 2px 8px; border-radius: 999px; font-size: 11px; font-weight: 600; white-space: nowrap; flex-shrink: 0; background: var(--surface-2); color: var(--text-2); }
    .pill .dot { width: 5px; height: 5px; border-radius: 50%; background: currentColor; }
    .pill.on { background: var(--good-soft); color: var(--good); }
    .pill.warn { background: var(--warn-soft); color: var(--warn); }
    .pill.off { background: var(--bad-soft); color: var(--bad); }
    .card { background: var(--surface); border: 1px solid var(--border); box-shadow: var(--shadow); border-radius: 16px; padding: 14px; margin-bottom: 12px; }
    .field-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 9px; margin-bottom: 10px; }
    .field { display: flex; flex-direction: column; gap: 4px; font-size: 11.5px; color: var(--text-2); font-weight: 500; }
    .input { width: 100%; border: 1px solid var(--border); border-radius: 10px; padding: 8px 10px; background: var(--surface-2); color: var(--text); font-size: 13px; outline: none; }
    .input:focus { border-color: var(--accent); background: var(--surface); }
    .switch-row { display: flex; align-items: center; justify-content: space-between; gap: 10px; padding: 6px 0; font-size: 12.5px; color: var(--text-2); }
    .switch-row input { width: 18px; height: 18px; accent-color: var(--accent); }
    .search-row { display: flex; gap: 8px; margin-bottom: 10px; }
    .share-box { background: var(--surface-2); border: 1px solid var(--border); border-radius: 10px; padding: 10px; font-size: 12px; white-space: pre-wrap; word-break: break-all; margin: 8px 0; font-family: ui-monospace, SFMono-Regular, monospace; }
    .tabbar { position: fixed; left: 0; right: 0; bottom: 0; display: grid; grid-template-columns: repeat(5, 1fr); gap: 2px; padding: 6px 8px calc(6px + env(safe-area-inset-bottom)); background: var(--surface); border-top: 1px solid var(--border); z-index: 20; }
    .tabbar button { border: 0; background: transparent; color: var(--hint); padding: 6px 2px; border-radius: 10px; font-size: 11px; font-weight: 600; cursor: pointer; display: flex; flex-direction: column; align-items: center; gap: 3px; }
    .tabbar button svg { width: 18px; height: 18px; stroke: currentColor; fill: none; stroke-width: 1.9; stroke-linecap: round; stroke-linejoin: round; }
    .tabbar button.on { color: var(--accent); background: var(--accent-soft); }
    .err { padding: 14px; border-radius: 12px; background: var(--bad-soft); color: var(--bad); font-size: 13px; }
  </style>
</head>
<body>
  <div class="head">
    <div class="brand">
      <span class="brand-mark"><img src="/app/logo.png" alt="维昼" /></span>
      <span class="brand-name">维昼</span>
      <span class="ver" id="verPill">WeiZhou</span>
    </div>
    <button id="refreshBtn" class="btn ghost sm" type="button">刷新</button>
  </div>
  <div id="app"><p style="color:var(--hint);font-size:13px;">正在验证 Telegram 身份并加载数据…</p></div>
  <nav class="tabbar" id="tabbar">
    <button type="button" data-tab="overview" class="on">
      <svg viewBox="0 0 24 24"><rect x="3" y="3" width="7" height="9" rx="1.5"/><rect x="14" y="3" width="7" height="5" rx="1.5"/><rect x="14" y="12" width="7" height="9" rx="1.5"/><rect x="3" y="16" width="7" height="5" rx="1.5"/></svg>
      <span>概览</span>
    </button>
    <button type="button" data-tab="accounts">
      <svg viewBox="0 0 24 24"><path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M22 21v-2a4 4 0 0 0-3-3.87"/><path d="M16 3.13a4 4 0 0 1 0 7.75"/></svg>
      <span>开号</span>
    </button>
    <button type="button" data-tab="sites">
      <svg viewBox="0 0 24 24"><rect x="2" y="3" width="20" height="8" rx="2"/><rect x="2" y="13" width="20" height="8" rx="2"/><line x1="6" y1="7" x2="6.01" y2="7"/><line x1="6" y1="17" x2="6.01" y2="17"/></svg>
      <span>站点</span>
    </button>
    <button type="button" data-tab="risk">
      <svg viewBox="0 0 24 24"><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/><line x1="12" y1="8" x2="12" y2="12"/><line x1="12" y1="16" x2="12.01" y2="16"/></svg>
      <span>风控</span>
    </button>
    <button type="button" data-tab="logs">
      <svg viewBox="0 0 24 24"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><polyline points="14 2 14 8 20 8"/><line x1="16" y1="13" x2="8" y2="13"/><line x1="16" y1="17" x2="8" y2="17"/></svg>
      <span>日志</span>
    </button>
  </nav>
  <script src="/tg-miniapp/app.js"></script>
</body>
</html>`

const telegramMiniAppJS = `(function(){
  var tg = window.Telegram && window.Telegram.WebApp;
  if (tg) {
    tg.ready();
    tg.expand();
    if (tg.colorScheme === 'dark') document.documentElement.classList.add('tg-dark');
    else if (tg.colorScheme === 'light') document.documentElement.classList.add('tg-light');
  }
  var initData = (tg && tg.initData) || '';
  var app = document.getElementById('app');
  var refreshBtn = document.getElementById('refreshBtn');
  var verPill = document.getElementById('verPill');
  var tabbar = document.getElementById('tabbar');
  var state = { tab: 'overview', overview: null, live: [], accounts: [], riskEvents: [], riskSettings: null, logs: [], searchAcc: '', searchLog: '', createOpen: false, shareCardText: '' };

  function fmtBytes(n) {
    n = Number(n || 0);
    if (n < 1024) return n + ' B';
    if (n < 1048576) return (n / 1024).toFixed(1) + ' KB';
    if (n < 1073741824) return (n / 1048576).toFixed(1) + ' MB';
    return (n / 1073741824).toFixed(2) + ' GB';
  }
  function fmtSec(s) {
    s = Math.max(0, Math.floor(Number(s || 0)));
    var h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), sec = s % 60;
    var p = function(x) { return String(x).padStart(2, '0'); };
    return h > 0 ? (h + ':' + p(m) + ':' + p(sec)) : (p(m) + ':' + p(sec));
  }
  function esc(s) {
    return String(s == null ? '' : s).replace(/[&<>"']/g, function(c) {
      return {'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c];
    });
  }
  function copyStr(text) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(function() {
        if (tg && tg.showAlert) tg.showAlert('已复制到剪贴板');
      }).catch(function() { state.shareCardText = text; render(); });
    } else {
      state.shareCardText = text;
      render();
    }
  }
  function apiFetch(url, opts) {
    opts = opts || {};
    opts.headers = Object.assign({}, opts.headers || {}, { 'X-Telegram-Init-Data': initData });
    return fetch(url, opts).then(function(r) {
      return r.json().then(function(d) {
        if (!r.ok) throw new Error(d.error || ('HTTP ' + r.status));
        return d;
      });
    });
  }

  function renderOverview() {
    var d = state.overview || {};
    var playing = (state.live || []).filter(function(s) { return s.playing; });
    var liveHtml = playing.map(function(s) {
      var prog = s.now_playing_position_seconds != null ? (fmtSec(s.now_playing_position_seconds) + (s.now_playing_duration_seconds ? ' / ' + fmtSec(s.now_playing_duration_seconds) : '')) : '';
      return '<div class="item col">' +
        '<div class="item-top">' +
          '<div class="name">' + esc(s.username) + ' <span class="pill ' + (s.now_playing_paused ? 'warn' : 'on') + '"><span class="dot"></span>' + (s.now_playing_paused ? '已暂停' : '播放中') + (s.node_name ? ' · ' + esc(s.node_name) : '') + '</span></div>' +
          '<button class="btn danger sm" data-kick-uid="' + s.share_user_id + '" data-kick-sid="' + esc(s.session_id) + '">踢出</button>' +
        '</div>' +
        (s.now_playing_title ? '<div class="sub">片名：' + esc(s.now_playing_title) + (prog ? ' (' + prog + ')' : '') + '</div>' : '') +
        '<div class="sub">' + esc([s.site_name, s.device_name, s.client, s.client_region || s.client_ip].filter(Boolean).join(' · ')) + '</div>' +
      '</div>';
    }).join('') || '<div class="sub">当前无活跃播放会话</div>';

    var nodes = (d.nodes || []).slice().sort(function(a, b) {
      return (a.online === b.online) ? 0 : (a.online ? -1 : 1);
    });
    var nodesHtml = nodes.map(function(n) {
      var lat = [];
      if (n.ct_ms) lat.push('电信 ' + n.ct_ms + 'ms');
      if (n.cu_ms) lat.push('联通 ' + n.cu_ms + 'ms');
      if (n.cm_ms) lat.push('移动 ' + n.cm_ms + 'ms');
      return '<div class="item">' +
        '<div class="meta">' +
          '<div class="name">' + esc(n.name) + ' <span class="pill ' + (n.online ? 'on' : 'off') + '"><span class="dot"></span>' + (n.online ? '在线' : '离线') + '</span></div>' +
          '<div class="sub">' + esc(lat.length ? lat.join(' · ') : '暂无三网延迟数据') + '</div>' +
        '</div>' +
      '</div>';
    }).join('') || '<div class="sub">暂无从机节点</div>';

    return '<div class="kpis">' +
      '<div class="kpi"><div class="k">运行站点</div><div class="v">' + (d.running_sites || 0) + ' / ' + (d.total_sites || 0) + '</div></div>' +
      '<div class="kpi"><div class="k">活跃观影</div><div class="v">' + playing.length + ' 路</div></div>' +
      '<div class="kpi"><div class="k">本周期流量</div><div class="v">' + fmtBytes(d.monthly_traffic) + '</div></div>' +
      '<div class="kpi"><div class="k">累计总流量</div><div class="v">' + fmtBytes(d.total_traffic) + '</div></div>' +
    '</div>' +
    '<h2>正在观影 (' + playing.length + ')</h2><div class="list">' + liveHtml + '</div>' +
    '<h2>边缘节点</h2><div class="list">' + nodesHtml + '</div>';
  }

  function renderAccounts() {
    var q = state.searchAcc.trim().toLowerCase();
    var list = (state.accounts || []).filter(function(u) {
      return !q || (u.username || '').toLowerCase().indexOf(q) >= 0;
    });
    var shareBanner = state.shareCardText ? (
      '<div class="card">' +
        '<div class="item-top"><strong>开号分享信息</strong><button type="button" id="closeShareCard" class="btn sm ghost">关闭</button></div>' +
        '<div class="share-box">' + esc(state.shareCardText) + '</div>' +
        '<button type="button" id="copyShareCardBtn" class="btn sm">一键复制发给朋友</button>' +
      '</div>'
    ) : '';
    var createForm = state.createOpen ? (
      '<form id="createAccForm" class="card">' +
        '<div class="field-grid">' +
          '<label class="field"><span>用户名 *</span><input class="input" name="username" required placeholder="如 friend01" /></label>' +
          '<label class="field"><span>密码 *</span><input class="input" name="password" required placeholder="至少 4 位" /></label>' +
          '<label class="field"><span>有效天数 (0 永久)</span><input class="input" name="days" type="number" value="30" min="0" /></label>' +
          '<label class="field"><span>最大设备数</span><input class="input" name="max_devices" type="number" value="2" min="0" /></label>' +
          '<label class="field"><span>流量配额 GB (0 不限)</span><input class="input" name="quota_gb" type="number" value="0" min="0" /></label>' +
          '<label class="field"><span>限速 Mbps (0 不限)</span><input class="input" name="speed_limit" type="number" value="0" min="0" /></label>' +
        '</div>' +
        '<div class="acts"><button type="submit" class="btn">确认开号</button><button type="button" id="cancelCreate" class="btn ghost">取消</button></div>' +
      '</form>'
    ) : '';

    var itemsHtml = list.map(function(u) {
      var st = u.status === 'active' ? ['on', '正常'] : (u.status === 'disabled' ? ['off', '已停用'] : ['warn', u.status || '受限']);
      var meta = [
        '流量 ' + fmtBytes(u.traffic_used) + (u.traffic_quota ? ' / ' + fmtBytes(u.traffic_quota) : ''),
        '设备 ' + (u.session_count || 0) + (u.max_devices ? '/' + u.max_devices : ''),
        u.expires_at ? ('到期 ' + u.expires_at.slice(0, 10)) : '永久有效'
      ].join(' · ');
      return '<div class="item col">' +
        '<div class="item-top">' +
          '<div class="name">' + esc(u.username) + ' <span class="pill ' + st[0] + '"><span class="dot"></span>' + st[1] + '</span></div>' +
          '<div class="acts">' +
            '<button class="btn sm ghost" data-acc-copy="' + u.id + '">复制</button>' +
            '<button class="btn sm ghost" data-acc-toggle="' + u.id + '" data-next="' + (!u.enabled) + '">' + (u.enabled ? '停用' : '启用') + '</button>' +
            '<button class="btn sm ghost" data-acc-renew="' + u.id + '">+30天</button>' +
            '<button class="btn sm danger" data-acc-del="' + u.id + '" data-name="' + esc(u.username) + '">删</button>' +
          '</div>' +
        '</div>' +
        '<div class="sub">' + esc(meta) + '</div>' +
      '</div>';
    }).join('') || '<div class="sub">暂无分享账号</div>';

    return '<div class="search-row">' +
      '<input id="accSearch" class="input" placeholder="搜索账号名…" value="' + esc(state.searchAcc) + '" />' +
      '<button id="openCreateBtn" class="btn" type="button">+ 开号</button>' +
    '</div>' + shareBanner + createForm + '<div class="list">' + itemsHtml + '</div>';
  }

  function renderSites() {
    var d = state.overview || {};
    var sitesHtml = (d.sites || []).map(function(s) {
      var tags = [];
      if (s.clean_origin) tags.push('纯净回源');
      if (s.block_transcode) tags.push('禁转码');
      if (s.block_download) tags.push('禁下载');
      tags.push('本周期 ' + fmtBytes(s.monthly_traffic));
      return '<div class="item">' +
        '<div class="meta">' +
          '<div class="name">' + esc(s.name) + ' <span class="pill ' + (s.running ? 'on' : 'off') + '"><span class="dot"></span>' + (s.running ? '运行中' : '已停止') + '</span></div>' +
          '<div class="sub">' + esc(tags.join(' · ')) + '</div>' +
        '</div>' +
        '<button class="btn sm ' + (s.enabled ? 'ghost' : '') + '" data-site="' + s.id + '" data-next="' + (!s.enabled) + '">' + (s.enabled ? '停用' : '启用') + '</button>' +
      '</div>';
    }).join('') || '<div class="sub">暂无站点</div>';
    return '<h2>站点管理</h2><div class="list">' + sitesHtml + '</div>';
  }

  function renderRisk() {
    var rs = state.riskSettings || { enabled: true, window_minutes: 60, max_ips: 5, max_regions: 3, cooldown_minutes: 30, notify_telegram: true, auto_suspend: false };
    var ruleCard = '<form id="riskForm" class="card">' +
      '<div class="item-top" style="margin-bottom:8px;">' +
        '<strong>防倒卖风控策略</strong>' +
        '<span class="pill ' + (rs.enabled ? 'on' : 'off') + '"><span class="dot"></span>' + (rs.enabled ? '已开启' : '已关闭') + '</span>' +
      '</div>' +
      '<label class="switch-row"><span>启用防倒卖风控</span><input type="checkbox" name="enabled" ' + (rs.enabled ? 'checked' : '') + ' /></label>' +
      '<div class="field-grid" style="margin-top:8px;">' +
        '<label class="field"><span>时间窗（分钟）</span><input class="input" type="number" name="window_minutes" min="5" max="1440" value="' + (rs.window_minutes || 60) + '" /></label>' +
        '<label class="field"><span>告警冷却（分钟）</span><input class="input" type="number" name="cooldown_minutes" min="1" max="1440" value="' + (rs.cooldown_minutes || 30) + '" /></label>' +
        '<label class="field"><span>IP 上限（0 不限）</span><input class="input" type="number" name="max_ips" min="0" max="100" value="' + (rs.max_ips != null ? rs.max_ips : 5) + '" /></label>' +
        '<label class="field"><span>地区上限（0 不限）</span><input class="input" type="number" name="max_regions" min="0" max="50" value="' + (rs.max_regions != null ? rs.max_regions : 3) + '" /></label>' +
      '</div>' +
      '<label class="switch-row"><span>触发时发送 Telegram 告警</span><input type="checkbox" name="notify_telegram" ' + (rs.notify_telegram ? 'checked' : '') + ' /></label>' +
      '<label class="switch-row"><span>触发时自动封禁并踢出会话</span><input type="checkbox" name="auto_suspend" ' + (rs.auto_suspend ? 'checked' : '') + ' /></label>' +
      '<div class="acts" style="margin-top:10px;">' +
        '<button type="submit" class="btn sm">保存风控规则</button>' +
        ((state.riskEvents || []).length ? '<button type="button" id="clearRiskBtn" class="btn sm danger">清空事件</button>' : '') +
      '</div>' +
    '</form>';
    var evHtml = (state.riskEvents || []).map(function(ev) {
      return '<div class="item col">' +
        '<div class="item-top">' +
          '<div class="name">' + esc(ev.username) + ' <span class="pill ' + (ev.action_taken === 'suspended' ? 'off' : 'warn') + '"><span class="dot"></span>' + (ev.action_taken === 'suspended' ? '已自动封禁' : '仅告警') + '</span></div>' +
          '<span class="sub" style="margin:0;">' + esc(ev.created_at) + '</span>' +
        '</div>' +
        '<div class="sub">' + esc(ev.detail) + '</div>' +
        (ev.sample_ips ? '<div class="sub">IP: ' + esc(ev.sample_ips) + '</div>' : '') +
      '</div>';
    }).join('') || '<div class="sub">暂无异常风控事件</div>';
    return ruleCard + '<h2>风控事件记录</h2><div class="list">' + evHtml + '</div>';
  }

  function renderLogs() {
    var q = state.searchLog.trim().toLowerCase();
    var rows = (state.logs || []).filter(function(l) {
      if (!q) return true;
      return (l.share_username || '').toLowerCase().indexOf(q) >= 0 ||
        (l.path || '').toLowerCase().indexOf(q) >= 0 ||
        (l.client_ip || '').toLowerCase().indexOf(q) >= 0;
    });
    var html = rows.map(function(l) {
      var tone = (l.status_code >= 500 || l.status_code === 499) ? 'off' : (l.status_code >= 400 ? 'warn' : 'on');
      var t = new Date(l.recorded_at_ms);
      var ts = String(t.getHours()).padStart(2,'0') + ':' + String(t.getMinutes()).padStart(2,'0') + ':' + String(t.getSeconds()).padStart(2,'0');
      return '<div class="item col">' +
        '<div class="item-top">' +
          '<div class="name"><span class="pill ' + tone + '">' + l.status_code + '</span> ' + esc(l.share_username || '匿名/面板') + '</div>' +
          '<span class="sub" style="margin:0;">' + ts + ' · ' + esc(l.site_name) + '</span>' +
        '</div>' +
        '<div class="sub">' + esc(l.method + ' ' + l.path) + '</div>' +
        '<div class="sub">' + esc([l.client_ip, l.client_region].filter(Boolean).join(' · ')) + '</div>' +
      '</div>';
    }).join('') || '<div class="sub">暂无请求日志</div>';
    return '<div class="search-row"><input id="logSearch" class="input" placeholder="过滤用户、路径、IP…" value="' + esc(state.searchLog) + '" /></div><div class="list">' + html + '</div>';
  }

  function render() {
    if (!initData) {
      app.innerHTML = '<div class="err">请在 Telegram 客户端内通过 Bot 菜单打开此 Mini App。</div>';
      return;
    }
    if (verPill && state.overview && state.overview.app_version) verPill.textContent = state.overview.app_version;
    if (state.tab === 'overview') app.innerHTML = renderOverview();
    else if (state.tab === 'accounts') app.innerHTML = renderAccounts();
    else if (state.tab === 'sites') app.innerHTML = renderSites();
    else if (state.tab === 'risk') app.innerHTML = renderRisk();
    else if (state.tab === 'logs') app.innerHTML = renderLogs();
    bindEvents();
  }

  function bindEvents() {
    Array.prototype.forEach.call(app.querySelectorAll('button[data-site]'), function(btn) {
      btn.addEventListener('click', function() {
        btn.disabled = true;
        apiFetch('/api/tg-miniapp/site-toggle', {
          method: 'POST', headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ site_id: Number(btn.dataset.site), enabled: btn.dataset.next === 'true' })
        }).then(loadAll).catch(function(e) { btn.disabled = false; alert(e.message); });
      });
    });
    Array.prototype.forEach.call(app.querySelectorAll('button[data-kick-uid]'), function(btn) {
      btn.addEventListener('click', function() {
        btn.disabled = true;
        apiFetch('/api/tg-miniapp/accounts/' + btn.dataset.kickUid + '/sessions/' + encodeURIComponent(btn.dataset.kickSid), { method: 'DELETE' })
          .then(loadAll).catch(function(e) { btn.disabled = false; alert(e.message); });
      });
    });
    var accSearch = document.getElementById('accSearch');
    if (accSearch) accSearch.addEventListener('input', function() { state.searchAcc = accSearch.value; render(); });
    var logSearch = document.getElementById('logSearch');
    if (logSearch) logSearch.addEventListener('input', function() { state.searchLog = logSearch.value; render(); });
    var openCreateBtn = document.getElementById('openCreateBtn');
    if (openCreateBtn) openCreateBtn.addEventListener('click', function() { state.createOpen = !state.createOpen; render(); });
    var cancelCreate = document.getElementById('cancelCreate');
    if (cancelCreate) cancelCreate.addEventListener('click', function() { state.createOpen = false; render(); });
    var closeShareCard = document.getElementById('closeShareCard');
    if (closeShareCard) closeShareCard.addEventListener('click', function() { state.shareCardText = ''; render(); });
    var copyShareCardBtn = document.getElementById('copyShareCardBtn');
    if (copyShareCardBtn) copyShareCardBtn.addEventListener('click', function() { copyStr(state.shareCardText); });
    var createForm = document.getElementById('createAccForm');
    if (createForm) {
      createForm.addEventListener('submit', function(e) {
        e.preventDefault();
        var fd = new FormData(createForm);
        var days = Number(fd.get('days') || 0);
        var exp = '';
        if (days > 0) {
          var dt = new Date(Date.now() + days * 86400e3);
          exp = dt.toISOString().slice(0, 19).replace('T', ' ');
        }
        var siteIDs = ((state.overview && state.overview.sites) || []).filter(function(s) { return s.enabled; }).map(function(s) { return s.id; });
        var payload = {
          username: String(fd.get('username') || '').trim(),
          password: String(fd.get('password') || ''),
          enabled: true,
          expires_at: exp,
          max_devices: Number(fd.get('max_devices') || 0),
          traffic_quota: Number(fd.get('quota_gb') || 0) * 1073741824,
          speed_limit: Number(fd.get('speed_limit') || 0),
          site_ids: siteIDs
        };
        apiFetch('/api/tg-miniapp/accounts', {
          method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload)
        }).then(function(created) {
          state.createOpen = false;
          var entry = (created && created.route_url) || location.origin;
          state.shareCardText = '维昼 Emby 观影账号\n地址：' + entry + '\n账号：' + payload.username + '\n密码：' + payload.password + '\n有效期：' + (exp || '永久');
          loadAll();
        }).catch(function(err) { alert(err.message); });
      });
    }
    Array.prototype.forEach.call(app.querySelectorAll('button[data-acc-copy]'), function(btn) {
      btn.addEventListener('click', function() {
        var u = (state.accounts || []).find(function(x) { return String(x.id) === btn.dataset.accCopy; });
        if (!u) return;
        var entry = u.route_url || location.origin;
        copyStr('维昼 Emby 观影账号\n地址：' + entry + '\n账号：' + u.username + '\n有效期：' + (u.expires_at || '永久'));
      });
    });
    Array.prototype.forEach.call(app.querySelectorAll('button[data-acc-toggle]'), function(btn) {
      btn.addEventListener('click', function() {
        btn.disabled = true;
        apiFetch('/api/tg-miniapp/accounts/' + btn.dataset.accToggle, {
          method: 'PATCH', headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ enabled: btn.dataset.next === 'true' })
        }).then(loadAll).catch(function(e) { btn.disabled = false; alert(e.message); });
      });
    });
    Array.prototype.forEach.call(app.querySelectorAll('button[data-acc-renew]'), function(btn) {
      btn.addEventListener('click', function() {
        var u = (state.accounts || []).find(function(x) { return String(x.id) === btn.dataset.accRenew; });
        var base = (u && u.expires_at) ? new Date(u.expires_at.replace(' ', 'T') + 'Z').getTime() : Date.now();
        if (isNaN(base) || base < Date.now()) base = Date.now();
        var next = new Date(base + 30 * 86400e3).toISOString().slice(0, 19).replace('T', ' ');
        btn.disabled = true;
        apiFetch('/api/tg-miniapp/accounts/' + btn.dataset.accRenew, {
          method: 'PATCH', headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ expires_at: next })
        }).then(loadAll).catch(function(e) { btn.disabled = false; alert(e.message); });
      });
    });
    Array.prototype.forEach.call(app.querySelectorAll('button[data-acc-del]'), function(btn) {
      btn.addEventListener('click', function() {
        if (!confirm('确认删除账号 ' + btn.dataset.name + ' ？')) return;
        btn.disabled = true;
        apiFetch('/api/tg-miniapp/accounts/' + btn.dataset.accDel, { method: 'DELETE' })
          .then(loadAll).catch(function(e) { btn.disabled = false; alert(e.message); });
      });
    });
    var riskForm = document.getElementById('riskForm');
    if (riskForm) {
      riskForm.addEventListener('submit', function(e) {
        e.preventDefault();
        var payload = {
          enabled: !!riskForm.elements.enabled.checked,
          window_minutes: Number(riskForm.elements.window_minutes.value || 60),
          cooldown_minutes: Number(riskForm.elements.cooldown_minutes.value || 30),
          max_ips: Number(riskForm.elements.max_ips.value || 0),
          max_regions: Number(riskForm.elements.max_regions.value || 0),
          notify_telegram: !!riskForm.elements.notify_telegram.checked,
          auto_suspend: !!riskForm.elements.auto_suspend.checked
        };
        apiFetch('/api/tg-miniapp/risk-settings', {
          method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload)
        }).then(function() {
          if (tg && tg.showAlert) tg.showAlert('风控规则已保存');
          loadAll();
        }).catch(function(err) { alert(err.message); });
      });
    }
    var clearRiskBtn = document.getElementById('clearRiskBtn');
    if (clearRiskBtn) {
      clearRiskBtn.addEventListener('click', function() {
        apiFetch('/api/tg-miniapp/risk-events', { method: 'DELETE' }).then(loadAll).catch(function(e) { alert(e.message); });
      });
    }
  }

  function loadAll() {
    if (!initData) { render(); return; }
    Promise.all([
      apiFetch('/api/tg-miniapp/overview'),
      apiFetch('/api/tg-miniapp/live-sessions').catch(function() { return []; }),
      apiFetch('/api/tg-miniapp/accounts').catch(function() { return []; }),
      apiFetch('/api/tg-miniapp/risk-events').catch(function() { return []; }),
      apiFetch('/api/tg-miniapp/risk-settings').catch(function() { return null; }),
      apiFetch('/api/tg-miniapp/logs?limit=80').catch(function() { return { logs: [] }; })
    ]).then(function(res) {
      state.overview = res[0];
      state.live = res[1] || [];
      state.accounts = res[2] || [];
      state.riskEvents = res[3] || [];
      state.riskSettings = res[4];
      state.logs = (res[5] && res[5].logs) || [];
      render();
    }).catch(function(err) {
      app.innerHTML = '<div class="err">' + esc(err.message) + '</div>';
    });
  }

  Array.prototype.forEach.call(tabbar.querySelectorAll('button[data-tab]'), function(btn) {
    btn.addEventListener('click', function() {
      state.tab = btn.dataset.tab;
      Array.prototype.forEach.call(tabbar.querySelectorAll('button'), function(b) { b.classList.toggle('on', b === btn); });
      render();
    });
  });
  refreshBtn.addEventListener('click', loadAll);
  loadAll();
})();`

