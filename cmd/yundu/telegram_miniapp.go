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
  <title>维昼 Mini App</title>
  <script src="https://telegram.org/js/telegram-web-app.js"></script>
  <style>
    :root {
      --bg: var(--tg-theme-bg-color, #111318);
      --card: var(--tg-theme-secondary-bg-color, #1a1d24);
      --text: var(--tg-theme-text-color, #f3f4f6);
      --hint: var(--tg-theme-hint-color, #9ca3af);
      --accent: var(--tg-theme-button-color, #f95725);
      --accent-text: var(--tg-theme-button-text-color, #ffffff);
      --border: rgba(255,255,255,0.08);
      --good: #22c55e;
      --bad: #ef4444;
    }
    * { box-sizing: border-box; }
    body { margin: 0; padding: 14px 14px 28px; background: var(--bg); color: var(--text); font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; }
    .head { display: flex; align-items: center; justify-content: space-between; margin-bottom: 14px; }
    .head h1 { margin: 0; font-size: 18px; font-weight: 700; }
    .btn { border: 0; border-radius: 10px; padding: 7px 12px; font-size: 12.5px; font-weight: 600; background: var(--accent); color: var(--accent-text); cursor: pointer; }
    .btn.ghost { background: var(--card); color: var(--text); border: 1px solid var(--border); }
    .kpis { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; margin-bottom: 16px; }
    .kpi { background: var(--card); border: 1px solid var(--border); border-radius: 14px; padding: 12px; }
    .kpi .k { font-size: 11.5px; color: var(--hint); }
    .kpi .v { font-size: 18px; font-weight: 700; margin-top: 4px; }
    h2 { font-size: 14px; color: var(--hint); margin: 16px 0 8px; font-weight: 600; }
    .list { display: flex; flex-direction: column; gap: 8px; }
    .item { display: flex; align-items: center; justify-content: space-between; gap: 10px; background: var(--card); border: 1px solid var(--border); border-radius: 12px; padding: 11px 12px; }
    .meta { min-width: 0; }
    .name { font-size: 14px; font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
    .sub { font-size: 11.5px; color: var(--hint); margin-top: 3px; }
    .pill { display: inline-block; padding: 2px 7px; border-radius: 999px; font-size: 11px; font-weight: 600; }
    .pill.on { background: rgba(34,197,94,0.16); color: var(--good); }
    .pill.off { background: rgba(239,68,68,0.16); color: var(--bad); }
    .err { padding: 14px; border-radius: 12px; background: rgba(239,68,68,0.14); color: var(--bad); font-size: 13px; }
  </style>
</head>
<body>
  <div class="head">
    <h1>维昼控制台</h1>
    <button id="refreshBtn" class="btn ghost" type="button">刷新</button>
  </div>
  <div id="app"><p style="color:var(--hint);font-size:13px;">正在验证 Telegram 身份并加载数据…</p></div>
  <script src="/tg-miniapp/app.js"></script>
</body>
</html>`

const telegramMiniAppJS = `(function(){
  var tg = window.Telegram && window.Telegram.WebApp;
  if (tg) { tg.ready(); tg.expand(); }
  var initData = (tg && tg.initData) || '';
  var app = document.getElementById('app');
  var refreshBtn = document.getElementById('refreshBtn');

  function fmtBytes(n) {
    n = Number(n || 0);
    if (n < 1024) return n + ' B';
    if (n < 1048576) return (n / 1024).toFixed(1) + ' KB';
    if (n < 1073741824) return (n / 1048576).toFixed(1) + ' MB';
    return (n / 1073741824).toFixed(2) + ' GB';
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

  function load() {
    if (!initData) {
      app.innerHTML = '<div class="err">请在 Telegram 客户端内通过 Bot 菜单打开此 Mini App。</div>';
      return;
    }
    apiFetch('/api/tg-miniapp/overview').then(function(data) {
      var sitesHtml = (data.sites || []).map(function(s) {
        var tags = [];
        if (s.clean_origin) tags.push('纯净回源');
        if (s.block_transcode) tags.push('禁转码');
        tags.push('本周期 ' + fmtBytes(s.monthly_traffic));
        return '<div class="item">' +
          '<div class="meta">' +
            '<div class="name">' + esc(s.name) + ' <span class="pill ' + (s.running ? 'on' : 'off') + '">' + (s.running ? '运行中' : '已停止') + '</span></div>' +
            '<div class="sub">' + esc(tags.join(' · ')) + '</div>' +
          '</div>' +
          '<button class="btn ' + (s.enabled ? 'ghost' : '') + '" data-site="' + s.id + '" data-next="' + (!s.enabled) + '">' + (s.enabled ? '停用' : '启用') + '</button>' +
        '</div>';
      }).join('') || '<div class="sub">暂无站点</div>';

      var nodesHtml = (data.nodes || []).map(function(n) {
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
      }).join('') || '<div class="sub">暂无从机节点</div>';

      app.innerHTML =
        '<div class="kpis">' +
          '<div class="kpi"><div class="k">运行站点</div><div class="v">' + data.running_sites + ' / ' + data.total_sites + '</div></div>' +
          '<div class="kpi"><div class="k">活跃观影</div><div class="v">' + (data.active_streams || 0) + ' 路</div></div>' +
          '<div class="kpi"><div class="k">本周期流量</div><div class="v">' + fmtBytes(data.monthly_traffic) + '</div></div>' +
          '<div class="kpi"><div class="k">累计总流量</div><div class="v">' + fmtBytes(data.total_traffic) + '</div></div>' +
        '</div>' +
        '<h2>站点管理</h2><div class="list">' + sitesHtml + '</div>' +
        '<h2>从机节点</h2><div class="list">' + nodesHtml + '</div>';

      Array.prototype.forEach.call(app.querySelectorAll('button[data-site]'), function(btn) {
        btn.addEventListener('click', function() {
          btn.disabled = true;
          apiFetch('/api/tg-miniapp/site-toggle', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ site_id: Number(btn.dataset.site), enabled: btn.dataset.next === 'true' })
          }).then(load).catch(function(err) {
            btn.disabled = false;
            alert(err.message);
          });
        });
      });
    }).catch(function(err) {
      app.innerHTML = '<div class="err">' + esc(err.message) + '</div>';
    });
  }

  refreshBtn.addEventListener('click', load);
  load();
})();`
