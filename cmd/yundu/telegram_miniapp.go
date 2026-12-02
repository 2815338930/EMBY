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
  <meta name="viewport" content="width=device-width,initial-scale=1,maximum-scale=1,user-scalable=no" />
  <title>维昼控制台 · Mini App</title>
  <script src="https://telegram.org/js/telegram-web-app.js"></script>
  <style>
    :root {
      --bg: var(--tg-theme-bg-color, #111318);
      --card: var(--tg-theme-secondary-bg-color, #1a1d24);
      --text: var(--tg-theme-text-color, #f3f4f6);
      --hint: var(--tg-theme-hint-color, #9ca3af);
      --accent: var(--tg-theme-button-color, #0ea5e9);
      --accent-text: var(--tg-theme-button-text-color, #ffffff);
      --border: rgba(255,255,255,0.08);
      --good: #22c55e;
      --warn: #f59e0b;
      --bad: #ef4444;
    }
    * { box-sizing: border-box; }
    body { margin: 0; padding: 12px 12px calc(74px + env(safe-area-inset-bottom)); background: var(--bg); color: var(--text); font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; }
    .head { display: flex; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 12px; }
    .head h1 { margin: 0; font-size: 17px; font-weight: 700; display: flex; align-items: center; gap: 8px; }
    .brand-dot { width: 10px; height: 10px; border-radius: 50%; background: var(--accent); display: inline-block; }
    .btn { border: 0; border-radius: 10px; padding: 7px 12px; font-size: 12.5px; font-weight: 600; background: var(--accent); color: var(--accent-text); cursor: pointer; white-space: nowrap; }
    .btn.sm { padding: 5px 9px; font-size: 11.5px; border-radius: 8px; }
    .btn.ghost { background: var(--card); color: var(--text); border: 1px solid var(--border); }
    .btn.danger { background: rgba(239,68,68,0.16); color: var(--bad); border: 1px solid rgba(239,68,68,0.25); }
    .kpis { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 9px; margin-bottom: 14px; }
    .kpi { background: var(--card); border: 1px solid var(--border); border-radius: 14px; padding: 11px 12px; }
    .kpi .k { font-size: 11.5px; color: var(--hint); }
    .kpi .v { font-size: 17px; font-weight: 700; margin-top: 3px; }
    h2 { font-size: 13.5px; color: var(--hint); margin: 14px 0 8px; font-weight: 600; display: flex; align-items: center; justify-content: space-between; }
    .list { display: flex; flex-direction: column; gap: 8px; }
    .item { display: flex; align-items: center; justify-content: space-between; gap: 10px; background: var(--card); border: 1px solid var(--border); border-radius: 12px; padding: 11px 12px; }
    .item.col { flex-direction: column; align-items: stretch; }
    .item-top { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
    .meta { min-width: 0; flex: 1; }
    .name { font-size: 14px; font-weight: 600; display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
    .sub { font-size: 11.5px; color: var(--hint); margin-top: 3px; line-height: 1.45; word-break: break-all; }
    .acts { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
    .pill { display: inline-flex; align-items: center; padding: 2px 7px; border-radius: 999px; font-size: 10.5px; font-weight: 600; white-space: nowrap; }
    .pill.on { background: rgba(34,197,94,0.16); color: var(--good); }
    .pill.warn { background: rgba(245,158,11,0.16); color: var(--warn); }
    .pill.off { background: rgba(239,68,68,0.16); color: var(--bad); }
    .card { background: var(--card); border: 1px solid var(--border); border-radius: 14px; padding: 12px; margin-bottom: 12px; }
    .field-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px; margin-bottom: 10px; }
    .field { display: flex; flex-direction: column; gap: 4px; font-size: 11.5px; color: var(--hint); }
    .input { width: 100%; border: 1px solid var(--border); border-radius: 9px; padding: 8px 10px; background: var(--bg); color: var(--text); font-size: 13px; outline: none; }
    .search-row { display: flex; gap: 8px; margin-bottom: 10px; }
    .tabbar { position: fixed; left: 0; right: 0; bottom: 0; display: grid; grid-template-columns: repeat(5, 1fr); gap: 2px; padding: 6px 6px calc(6px + env(safe-area-inset-bottom)); background: var(--card); border-top: 1px solid var(--border); z-index: 20; }
    .tabbar button { border: 0; background: transparent; color: var(--hint); padding: 6px 2px; border-radius: 10px; font-size: 11.5px; font-weight: 600; cursor: pointer; display: flex; flex-direction: column; align-items: center; gap: 2px; }
    .tabbar button.on { color: var(--accent); background: rgba(14,165,233,0.12); }
    .err { padding: 14px; border-radius: 12px; background: rgba(239,68,68,0.14); color: var(--bad); font-size: 13px; }
  </style>
</head>
<body>
  <div class="head">
    <h1><span class="brand-dot"></span>维昼 · WeiZhou</h1>
    <button id="refreshBtn" class="btn ghost sm" type="button">刷新</button>
  </div>
  <div id="app"><p style="color:var(--hint);font-size:13px;">正在验证 Telegram 身份并加载数据…</p></div>
  <nav class="tabbar" id="tabbar">
    <button type="button" data-tab="overview" class="on"><span>📊</span><span>概览</span></button>
    <button type="button" data-tab="accounts"><span>👤</span><span>开号</span></button>
    <button type="button" data-tab="sites"><span>🌐</span><span>站点</span></button>
    <button type="button" data-tab="risk"><span>🛡️</span><span>风控</span></button>
    <button type="button" data-tab="logs"><span>📜</span><span>日志</span></button>
  </nav>
  <script src="/tg-miniapp/app.js"></script>
</body>
</html>`

const telegramMiniAppJS = `(function(){
  var tg = window.Telegram && window.Telegram.WebApp;
  if (tg) { tg.ready(); tg.expand(); }
  var initData = (tg && tg.initData) || '';
  var app = document.getElementById('app');
  var refreshBtn = document.getElementById('refreshBtn');
  var tabbar = document.getElementById('tabbar');
  var state = { tab: 'overview', overview: null, live: [], accounts: [], riskEvents: [], riskSettings: null, logs: [], searchAcc: '', searchLog: '', createOpen: false };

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
          '<div class="name">' + esc(s.username) + ' <span class="pill ' + (s.now_playing_paused ? 'warn' : 'on') + '">' + (s.now_playing_paused ? '已暂停' : '播放中') + (s.node_name ? ' · ' + esc(s.node_name) : '') + '</span></div>' +
          '<button class="btn danger sm" data-kick-uid="' + s.share_user_id + '" data-kick-sid="' + esc(s.session_id) + '">踢出</button>' +
        '</div>' +
        (s.now_playing_title ? '<div class="sub">🎬 ' + esc(s.now_playing_title) + (prog ? ' (' + prog + ')' : '') + '</div>' : '') +
        '<div class="sub">' + esc([s.site_name, s.device_name, s.client_region || s.client_ip].filter(Boolean).join(' · ')) + '</div>' +
      '</div>';
    }).join('') || '<div class="sub">当前无活跃播放会话</div>';

    var nodesHtml = (d.nodes || []).map(function(n) {
      var lat = [];
      if (n.ct_ms) lat.push('电信 ' + n.ct_ms + 'ms');
      if (n.cu_ms) lat.push('联通 ' + n.cu_ms + 'ms');
      if (n.cm_ms) lat.push('移动 ' + n.cm_ms + 'ms');
      return '<div class="item">' +
        '<div class="meta">' +
          '<div class="name">' + esc(n.name) + ' <span class="pill ' + (n.online ? 'on' : 'off') + '">' + (n.online ? '在线' : '离线') + '</span></div>' +
          '<div class="sub">' + esc(lat.length ? lat.join(' · ') : '暂无三网延迟数据') + '</div>' +
        '</div>' +
      '</div>';
    }).join('') || '<div class="sub">暂无节点</div>';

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
          '<div class="name">' + esc(u.username) + ' <span class="pill ' + st[0] + '">' + st[1] + '</span></div>' +
          '<div class="acts">' +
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
    '</div>' + createForm + '<div class="list">' + itemsHtml + '</div>';
  }

  function renderSites() {
    var d = state.overview || {};
    var sitesHtml = (d.sites || []).map(function(s) {
      var tags = [];
      if (s.clean_origin) tags.push('纯净回源');
      if (s.block_transcode) tags.push('禁转码');
      tags.push('本周期 ' + fmtBytes(s.monthly_traffic));
      return '<div class="item">' +
        '<div class="meta">' +
          '<div class="name">' + esc(s.name) + ' <span class="pill ' + (s.running ? 'on' : 'off') + '">' + (s.running ? '运行中' : '已停止') + '</span></div>' +
          '<div class="sub">' + esc(tags.join(' · ')) + '</div>' +
        '</div>' +
        '<button class="btn sm ' + (s.enabled ? 'ghost' : '') + '" data-site="' + s.id + '" data-next="' + (!s.enabled) + '">' + (s.enabled ? '停用' : '启用') + '</button>' +
      '</div>';
    }).join('') || '<div class="sub">暂无站点</div>';
    return '<h2>站点管理</h2><div class="list">' + sitesHtml + '</div>';
  }

  function renderRisk() {
    var rs = state.riskSettings || {};
    var ruleCard = '<div class="card">' +
      '<div class="item-top" style="margin-bottom:8px;">' +
        '<strong>防倒卖风控策略</strong>' +
        '<span class="pill ' + (rs.enabled ? 'on' : 'off') + '">' + (rs.enabled ? '已开启' : '已关闭') + '</span>' +
      '</div>' +
      '<div class="sub">时间窗 ' + (rs.window_minutes || 60) + ' 分钟 · IP 上限 ' + (rs.max_ips || 0) + ' · 地区上限 ' + (rs.max_regions || 0) + ' · ' + (rs.auto_suspend ? '自动封禁' : '仅告警') + '</div>' +
      '<div class="acts" style="margin-top:10px;">' +
        '<button id="toggleAutoSuspend" class="btn sm ghost">' + (rs.auto_suspend ? '切换为仅告警' : '开启自动封禁') + '</button>' +
        ((state.riskEvents || []).length ? '<button id="clearRiskBtn" class="btn sm danger">清空事件</button>' : '') +
      '</div>' +
    '</div>';
    var evHtml = (state.riskEvents || []).map(function(ev) {
      return '<div class="item col">' +
        '<div class="item-top">' +
          '<div class="name">' + esc(ev.username) + ' <span class="pill ' + (ev.action_taken === 'suspended' ? 'off' : 'warn') + '">' + (ev.action_taken === 'suspended' ? '已自动封禁' : '告警') + '</span></div>' +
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
        }).then(function() {
          state.createOpen = false;
          if (tg && tg.showAlert) tg.showAlert('账号 ' + payload.username + ' 创建成功！');
          loadAll();
        }).catch(function(err) { alert(err.message); });
      });
    }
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
    var toggleAutoSuspend = document.getElementById('toggleAutoSuspend');
    if (toggleAutoSuspend && state.riskSettings) {
      toggleAutoSuspend.addEventListener('click', function() {
        var next = Object.assign({}, state.riskSettings, { auto_suspend: !state.riskSettings.auto_suspend });
        apiFetch('/api/tg-miniapp/risk-settings', {
          method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(next)
        }).then(loadAll).catch(function(e) { alert(e.message); });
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

