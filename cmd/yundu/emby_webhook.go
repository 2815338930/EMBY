package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

type EmbyWebhookSettings struct {
	Enabled             bool   `json:"enabled"`
	Token               string `json:"token"`
	NotifyLibraryNew    bool   `json:"notify_library_new"`
	NotifyPlaybackStart bool   `json:"notify_playback_start"`
}

func generateWebhookToken() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func ensureWebhookSchema(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(ctx, `
	CREATE TABLE IF NOT EXISTS emby_webhook_settings (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		enabled INTEGER NOT NULL DEFAULT 0,
		token TEXT NOT NULL DEFAULT '',
		notify_library_new INTEGER NOT NULL DEFAULT 1,
		notify_playback_start INTEGER NOT NULL DEFAULT 0
	);
	`)
	return err
}

func (d *DB) LoadEmbyWebhookSettings() (EmbyWebhookSettings, error) {
	s := EmbyWebhookSettings{
		Enabled:          false,
		NotifyLibraryNew: true,
	}
	if d == nil || d.db == nil {
		return s, nil
	}
	var enabled, notifyNew, notifyPlay int
	err := d.db.QueryRow(`SELECT enabled, token, notify_library_new, notify_playback_start FROM emby_webhook_settings WHERE id=1`).
		Scan(&enabled, &s.Token, &notifyNew, &notifyPlay)
	if err == sql.ErrNoRows {
		s.Token = generateWebhookToken()
		_, _ = d.db.Exec(`INSERT OR IGNORE INTO emby_webhook_settings (id, enabled, token, notify_library_new, notify_playback_start) VALUES (1, 0, ?, 1, 0)`, s.Token)
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if strings.TrimSpace(s.Token) == "" {
		s.Token = generateWebhookToken()
		_, _ = d.db.Exec(`UPDATE emby_webhook_settings SET token=? WHERE id=1`, s.Token)
	}
	s.Enabled = enabled == 1
	s.NotifyLibraryNew = notifyNew == 1
	s.NotifyPlaybackStart = notifyPlay == 1
	return s, nil
}

func (d *DB) SaveEmbyWebhookSettings(s EmbyWebhookSettings) (EmbyWebhookSettings, error) {
	cur, err := d.LoadEmbyWebhookSettings()
	if err != nil {
		return s, err
	}
	token := strings.TrimSpace(s.Token)
	if token == "" {
		token = cur.Token
	}
	if len(token) < 8 || len(token) > 128 {
		return s, fmt.Errorf("webhook token length must be 8-128")
	}
	s.Token = token
	if d != nil && d.db != nil {
		_, err = d.db.Exec(`INSERT INTO emby_webhook_settings (id, enabled, token, notify_library_new, notify_playback_start)
			VALUES (1, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				enabled=excluded.enabled,
				token=excluded.token,
				notify_library_new=excluded.notify_library_new,
				notify_playback_start=excluded.notify_playback_start`,
			riskBoolInt(s.Enabled), s.Token, riskBoolInt(s.NotifyLibraryNew), riskBoolInt(s.NotifyPlaybackStart))
	}
	return s, err
}

func (a *App) sendWebhookTelegram(text string) error {
	if a == nil || a.db == nil {
		return fmt.Errorf("database unavailable")
	}
	stored, err := a.db.telegramReportSettings()
	if err != nil || !stored.Configured {
		return fmt.Errorf("Telegram 机器人尚未配置")
	}
	if !stored.Enabled && (stored.Bot == nil || !stored.Bot.Enabled) {
		return fmt.Errorf("Telegram 通知未启用")
	}
	botToken, err := decryptTelegramBotToken(stored.BotTokenCiphertext)
	if err != nil || strings.TrimSpace(botToken) == "" || strings.TrimSpace(stored.ChatID) == "" {
		return fmt.Errorf("Telegram Bot Token 或 Chat ID 未配置")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return sendTelegramReport(ctx, botToken, stored.ChatID, text)
}

func (a *App) handleWebhookSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet:
		s, err := a.db.LoadEmbyWebhookSettings()
		if err != nil {
			a.jsonErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		a.jsonOK(w, s)
	case http.MethodPut:
		var req EmbyWebhookSettings
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			a.jsonErr(w, http.StatusBadRequest, "invalid json")
			return
		}
		saved, err := a.db.SaveEmbyWebhookSettings(req)
		if err != nil {
			a.jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
		a.jsonOK(w, saved)
	default:
		a.jsonErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (a *App) handleWebhookRotateToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		a.jsonErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	cur, err := a.db.LoadEmbyWebhookSettings()
	if err != nil {
		a.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	cur.Token = generateWebhookToken()
	saved, err := a.db.SaveEmbyWebhookSettings(cur)
	if err != nil {
		a.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.jsonOK(w, saved)
}

func (a *App) handleWebhookTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		a.jsonErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	msg := "🎬 维昼 Emby Webhook 测试通知\n\n状态：连接正常\n时间：" + time.Now().Format("2006-01-02 15:04:05")
	if err := a.sendWebhookTelegram(msg); err != nil {
		a.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	a.jsonOK(w, map[string]string{"status": "sent"})
}

type embyWebhookPayload struct {
	Event       string `json:"Event"`
	Title       string `json:"Title"`
	Description string `json:"Description"`
	Server      struct {
		Name string `json:"Name"`
	} `json:"Server"`
	User struct {
		Name string `json:"Name"`
	} `json:"User"`
	Item struct {
		Name              string `json:"Name"`
		Type              string `json:"Type"`
		SeriesName        string `json:"SeriesName"`
		ParentIndexNumber int    `json:"ParentIndexNumber"`
		IndexNumber       int    `json:"IndexNumber"`
		ProductionYear    int    `json:"ProductionYear"`
	} `json:"Item"`
}

func formatEmbyWebhookMessage(p embyWebhookPayload) (string, bool) {
	ev := strings.ToLower(strings.TrimSpace(p.Event))
	var header string
	isNew := strings.Contains(ev, "library.new") || strings.Contains(ev, "item.added") || ev == "library.new"
	isPlay := strings.Contains(ev, "playback.start")
	if isNew {
		header = "🎬 维昼 · 新片入库通知"
	} else if isPlay {
		header = "▶️ 维昼 · 播放开始通知"
	} else {
		header = "🔔 维昼 · Emby 事件通知"
	}

	media := strings.TrimSpace(p.Item.Name)
	if p.Item.SeriesName != "" {
		if p.Item.ParentIndexNumber > 0 || p.Item.IndexNumber > 0 {
			media = fmt.Sprintf("%s S%02dE%02d %s", p.Item.SeriesName, p.Item.ParentIndexNumber, p.Item.IndexNumber, media)
		} else {
			media = fmt.Sprintf("%s · %s", p.Item.SeriesName, media)
		}
	}
	if p.Item.ProductionYear > 0 && media != "" {
		media = fmt.Sprintf("%s (%d)", media, p.Item.ProductionYear)
	}
	if media == "" {
		media = strings.TrimSpace(p.Title)
	}

	var lines []string
	lines = append(lines, header, "")
	if p.Server.Name != "" {
		lines = append(lines, "服务器："+p.Server.Name)
	}
	if p.Event != "" {
		lines = append(lines, "事件："+p.Event)
	}
	if media != "" {
		lines = append(lines, "内容："+media)
	}
	if isPlay && p.User.Name != "" {
		lines = append(lines, "源站用户："+p.User.Name)
	}
	if desc := strings.TrimSpace(p.Description); desc != "" {
		if len([]rune(desc)) > 160 {
			desc = string([]rune(desc)[:160]) + "…"
		}
		lines = append(lines, "简介："+desc)
	}
	return strings.Join(lines, "\n"), isNew || isPlay || media != ""
}

func (a *App) handleEmbyWebhookIngest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		a.jsonErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	settings, err := a.db.LoadEmbyWebhookSettings()
	if err != nil {
		a.jsonErr(w, http.StatusInternalServerError, "load webhook settings failed")
		return
	}
	supplied := strings.TrimSpace(r.URL.Query().Get("token"))
	if supplied == "" {
		supplied = strings.TrimSpace(r.Header.Get("X-Webhook-Token"))
	}
	if len(supplied) == 0 || subtle.ConstantTimeCompare([]byte(supplied), []byte(settings.Token)) != 1 {
		a.jsonErr(w, http.StatusUnauthorized, "invalid webhook token")
		return
	}
	if !settings.Enabled {
		a.jsonOK(w, map[string]string{"status": "ignored", "reason": "disabled"})
		return
	}
	var body []byte
	// Emby sends either application/json or multipart/form-data with "data" field.
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, 512<<10)
		if err := r.ParseMultipartForm(512 << 10); err != nil {
			a.jsonErr(w, http.StatusBadRequest, "invalid multipart form")
			return
		}
		raw := strings.TrimSpace(r.FormValue("data"))
		if raw == "" {
			a.jsonErr(w, http.StatusBadRequest, "missing multipart data field")
			return
		}
		body = []byte(raw)
	} else {
		var readErr error
		body, readErr = io.ReadAll(io.LimitReader(r.Body, 512<<10))
		if readErr != nil {
			a.jsonErr(w, http.StatusBadRequest, "read body failed")
			return
		}
	}
	var payload embyWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		a.jsonErr(w, http.StatusBadRequest, "invalid emby webhook json")
		return
	}
	evLower := strings.ToLower(strings.TrimSpace(payload.Event))
	if strings.Contains(evLower, "library.new") || strings.Contains(evLower, "item.added") {
		if !settings.NotifyLibraryNew {
			a.jsonOK(w, map[string]string{"status": "ignored"})
			return
		}
	} else if strings.Contains(evLower, "playback.start") {
		if !settings.NotifyPlaybackStart {
			a.jsonOK(w, map[string]string{"status": "ignored"})
			return
		}
	}
	msg, ok := formatEmbyWebhookMessage(payload)
	if !ok {
		a.jsonOK(w, map[string]string{"status": "ignored"})
		return
	}
	go func() {
		if err := a.sendWebhookTelegram(msg); err != nil {
			log.Printf("emby webhook TG notify failed: %v", err)
		}
	}()
	a.jsonOK(w, map[string]string{"status": "accepted"})
}
