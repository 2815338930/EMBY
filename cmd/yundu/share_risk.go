package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

type ShareRiskSettings struct {
	Enabled         bool `json:"enabled"`
	WindowMinutes   int  `json:"window_minutes"`
	MaxIPs          int  `json:"max_ips"`
	MaxRegions      int  `json:"max_regions"`
	AutoSuspend     bool `json:"auto_suspend"`
	NotifyTelegram  bool `json:"notify_telegram"`
	CooldownMinutes int  `json:"cooldown_minutes"`
}

type ShareRiskEvent struct {
	ID          int64  `json:"id"`
	ShareUserID int64  `json:"share_user_id"`
	Username    string `json:"username"`
	Reason      string `json:"reason"`
	Detail      string `json:"detail"`
	IPCount     int    `json:"ip_count"`
	RegionCount int    `json:"region_count"`
	SampleIPs   string `json:"sample_ips"`
	ActionTaken string `json:"action_taken"`
	CreatedAt   string `json:"created_at"`
}

func defaultShareRiskSettings() ShareRiskSettings {
	return ShareRiskSettings{
		Enabled:         true,
		WindowMinutes:   60,
		MaxIPs:          5,
		MaxRegions:      3,
		AutoSuspend:     false,
		NotifyTelegram:  true,
		CooldownMinutes: 30,
	}
}

func normalizeShareRiskSettings(s ShareRiskSettings) (ShareRiskSettings, error) {
	if s.WindowMinutes < 5 || s.WindowMinutes > 1440 {
		return s, fmt.Errorf("window_minutes must be between 5 and 1440")
	}
	if s.MaxIPs < 0 || s.MaxIPs > 100 {
		return s, fmt.Errorf("max_ips must be between 0 and 100")
	}
	if s.MaxRegions < 0 || s.MaxRegions > 50 {
		return s, fmt.Errorf("max_regions must be between 0 and 50")
	}
	if s.CooldownMinutes < 1 || s.CooldownMinutes > 1440 {
		return s, fmt.Errorf("cooldown_minutes must be between 1 and 1440")
	}
	return s, nil
}

func ensureShareRiskSchema(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(ctx, `
	CREATE TABLE IF NOT EXISTS share_risk_settings (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		enabled INTEGER NOT NULL DEFAULT 1,
		window_minutes INTEGER NOT NULL DEFAULT 60,
		max_ips INTEGER NOT NULL DEFAULT 5,
		max_regions INTEGER NOT NULL DEFAULT 3,
		auto_suspend INTEGER NOT NULL DEFAULT 0,
		notify_telegram INTEGER NOT NULL DEFAULT 1,
		cooldown_minutes INTEGER NOT NULL DEFAULT 30
	);
	INSERT OR IGNORE INTO share_risk_settings (id, enabled, window_minutes, max_ips, max_regions, auto_suspend, notify_telegram, cooldown_minutes)
	VALUES (1, 1, 60, 5, 3, 0, 1, 30);
	CREATE TABLE IF NOT EXISTS share_risk_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		share_user_id INTEGER NOT NULL,
		username TEXT NOT NULL DEFAULT '',
		reason TEXT NOT NULL DEFAULT '',
		detail TEXT NOT NULL DEFAULT '',
		ip_count INTEGER NOT NULL DEFAULT 0,
		region_count INTEGER NOT NULL DEFAULT 0,
		sample_ips TEXT NOT NULL DEFAULT '',
		action_taken TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_share_risk_events_created ON share_risk_events(id DESC);
	`)
	return err
}

func (d *DB) LoadShareRiskSettings() (ShareRiskSettings, error) {
	s := defaultShareRiskSettings()
	if d == nil || d.db == nil {
		return s, nil
	}
	var enabled, autoSuspend, notifyTG int
	err := d.db.QueryRow(`SELECT enabled, window_minutes, max_ips, max_regions, auto_suspend, notify_telegram, cooldown_minutes FROM share_risk_settings WHERE id=1`).
		Scan(&enabled, &s.WindowMinutes, &s.MaxIPs, &s.MaxRegions, &autoSuspend, &notifyTG, &s.CooldownMinutes)
	if err == sql.ErrNoRows {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.Enabled = enabled == 1
	s.AutoSuspend = autoSuspend == 1
	s.NotifyTelegram = notifyTG == 1
	return normalizeShareRiskSettings(s)
}

func (d *DB) SaveShareRiskSettings(s ShareRiskSettings) (ShareRiskSettings, error) {
	norm, err := normalizeShareRiskSettings(s)
	if err != nil {
		return s, err
	}
	if d == nil || d.db == nil {
		return norm, nil
	}
	_, err = d.db.Exec(`INSERT INTO share_risk_settings (id, enabled, window_minutes, max_ips, max_regions, auto_suspend, notify_telegram, cooldown_minutes)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled=excluded.enabled,
			window_minutes=excluded.window_minutes,
			max_ips=excluded.max_ips,
			max_regions=excluded.max_regions,
			auto_suspend=excluded.auto_suspend,
			notify_telegram=excluded.notify_telegram,
			cooldown_minutes=excluded.cooldown_minutes`,
		riskBoolInt(norm.Enabled), norm.WindowMinutes, norm.MaxIPs, norm.MaxRegions,
		riskBoolInt(norm.AutoSuspend), riskBoolInt(norm.NotifyTelegram), norm.CooldownMinutes)
	return norm, err
}

func riskBoolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (d *DB) ListShareRiskEvents(limit int) ([]ShareRiskEvent, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := d.db.Query(`SELECT id, share_user_id, username, reason, detail, ip_count, region_count, sample_ips, action_taken, created_at FROM share_risk_events ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ShareRiskEvent, 0)
	for rows.Next() {
		var item ShareRiskEvent
		if err := rows.Scan(&item.ID, &item.ShareUserID, &item.Username, &item.Reason, &item.Detail, &item.IPCount, &item.RegionCount, &item.SampleIPs, &item.ActionTaken, &item.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (d *DB) ClearShareRiskEvents() error {
	_, err := d.db.Exec(`DELETE FROM share_risk_events`)
	return err
}

type shareRiskIPEntry struct {
	region   string
	lastSeen time.Time
}

type shareUserRiskWindow struct {
	ips         map[string]shareRiskIPEntry
	lastAlerted time.Time
}

type shareRiskTracker struct {
	mu       sync.Mutex
	settings ShareRiskSettings
	loadedAt time.Time
	users    map[int64]*shareUserRiskWindow
}

func newShareRiskTracker() *shareRiskTracker {
	return &shareRiskTracker{
		settings: defaultShareRiskSettings(),
		users:    make(map[int64]*shareUserRiskWindow),
	}
}

func (t *shareRiskTracker) refreshSettings(db *DB, now time.Time) ShareRiskSettings {
	t.mu.Lock()
	defer t.mu.Unlock()
	if db != nil && now.Sub(t.loadedAt) > 15*time.Second {
		if s, err := db.LoadShareRiskSettings(); err == nil {
			t.settings = s
		}
		t.loadedAt = now
	}
	return t.settings
}

func (t *shareRiskTracker) setSettings(s ShareRiskSettings) {
	t.mu.Lock()
	t.settings = s
	t.loadedAt = time.Now()
	t.mu.Unlock()
}

func riskRegionBucket(display string) string {
	display = strings.TrimSpace(display)
	if display == "" {
		return ""
	}
	parts := strings.Fields(display)
	if len(parts) >= 2 {
		return parts[0] + " " + parts[1]
	}
	return parts[0]
}

func (rt *shareUserRuntime) recordUserIPRisk(userID int64, username, clientIP string, now time.Time) {
	if rt == nil || rt.risk == nil || userID <= 0 || strings.TrimSpace(clientIP) == "" {
		return
	}
	settings := rt.risk.refreshSettings(rt.db, now)
	if !settings.Enabled || (settings.MaxIPs <= 0 && settings.MaxRegions <= 0) {
		return
	}
	regionDisplay := rt.lookupSessionRegion(clientIP)
	regionBucket := riskRegionBucket(regionDisplay)

	windowDur := time.Duration(settings.WindowMinutes) * time.Minute
	cooldownDur := time.Duration(settings.CooldownMinutes) * time.Minute

	rt.risk.mu.Lock()
	uw := rt.risk.users[userID]
	if uw == nil {
		uw = &shareUserRiskWindow{ips: make(map[string]shareRiskIPEntry)}
		rt.risk.users[userID] = uw
	}
	for ip, entry := range uw.ips {
		if now.Sub(entry.lastSeen) > windowDur {
			delete(uw.ips, ip)
		}
	}
	uw.ips[clientIP] = shareRiskIPEntry{region: regionBucket, lastSeen: now}

	ipCount := len(uw.ips)
	regions := make(map[string]struct{})
	ipList := make([]string, 0, ipCount)
	for ip, entry := range uw.ips {
		ipList = append(ipList, ip)
		if entry.region != "" {
			regions[entry.region] = struct{}{}
		}
	}
	regionCount := len(regions)

	var reason string
	if settings.MaxIPs > 0 && ipCount >= settings.MaxIPs {
		reason = "multi_ip"
	} else if settings.MaxRegions > 0 && regionCount >= settings.MaxRegions {
		reason = "cross_region"
	}
	if reason == "" || (!uw.lastAlerted.IsZero() && now.Sub(uw.lastAlerted) < cooldownDur) {
		rt.risk.mu.Unlock()
		return
	}
	uw.lastAlerted = now
	rt.risk.mu.Unlock()

	sort.Strings(ipList)
	if len(ipList) > 6 {
		ipList = ipList[:6]
	}
	sampleIPs := strings.Join(ipList, ", ")
	detail := fmt.Sprintf("%d 分钟内出现 %d 个不同 IP", settings.WindowMinutes, ipCount)
	if regionCount > 0 {
		detail += fmt.Sprintf("、%d 个地区", regionCount)
	}
	actionTaken := "alert"
	if settings.AutoSuspend {
		actionTaken = "suspended"
	}
	go rt.handleRiskTrigger(userID, username, reason, detail, ipCount, regionCount, sampleIPs, actionTaken, settings)
}

func (rt *shareUserRuntime) handleRiskTrigger(userID int64, username, reason, detail string, ipCount, regionCount int, sampleIPs, actionTaken string, settings ShareRiskSettings) {
	if rt.db != nil && rt.db.db != nil {
		_, _ = rt.db.db.Exec(
			`INSERT INTO share_risk_events (share_user_id, username, reason, detail, ip_count, region_count, sample_ips, action_taken, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			userID, username, reason, detail, ipCount, regionCount, sampleIPs, actionTaken, time.Now().Format("2006-01-02 15:04:05"),
		)
	}
	if settings.AutoSuspend && rt.db != nil && rt.db.db != nil {
		if _, err := rt.db.db.Exec(`UPDATE share_users SET enabled=0 WHERE id=?`, userID); err == nil {
			_ = rt.reload()
			rt.revokeAsync(userID, 0, "disabled")
		}
	}
	if settings.NotifyTelegram && rt.db != nil {
		stored, err := rt.db.telegramReportSettings()
		if err == nil && stored.Configured && (stored.Enabled || (stored.Bot != nil && stored.Bot.Enabled)) {
			if botToken, decErr := decryptTelegramBotToken(stored.BotTokenCiphertext); decErr == nil && strings.TrimSpace(botToken) != "" && strings.TrimSpace(stored.ChatID) != "" {
				actionLabel := "仅记录告警"
				if settings.AutoSuspend {
					actionLabel = "已自动封禁并踢出在线会话"
				}
				msg := fmt.Sprintf("⚠️ 维昼防倒卖风控告警\n\n账号：%s\n异常：%s\n动作：%s\n样本 IP：%s",
					username, detail, actionLabel, sampleIPs)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				if sendErr := sendTelegramReport(ctx, botToken, stored.ChatID, msg); sendErr != nil {
					log.Printf("share risk TG alert failed: %v", sendErr)
				}
				cancel()
			}
		}
	}
}

func (a *App) handleShareRiskSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet:
		s, err := a.db.LoadShareRiskSettings()
		if err != nil {
			a.jsonErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		a.jsonOK(w, s)
	case http.MethodPut:
		var req ShareRiskSettings
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			a.jsonErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		saved, err := a.db.SaveShareRiskSettings(req)
		if err != nil {
			a.jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if a.pm != nil && a.pm.shares != nil && a.pm.shares.risk != nil {
			a.pm.shares.risk.setSettings(saved)
		}
		a.jsonOK(w, saved)
	default:
		a.jsonErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (a *App) handleShareRiskEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet:
		events, err := a.db.ListShareRiskEvents(100)
		if err != nil {
			a.jsonErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		a.jsonOK(w, events)
	case http.MethodDelete:
		if err := a.db.ClearShareRiskEvents(); err != nil {
			a.jsonErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		a.jsonOK(w, map[string]string{"status": "cleared"})
	default:
		a.jsonErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
