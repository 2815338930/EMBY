package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"
)

func signTestTelegramInitData(botToken string, params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	v := url.Values{}
	for _, k := range keys {
		lines = append(lines, k+"="+params[k])
		v.Set(k, params[k])
	}
	secretMAC := hmac.New(sha256.New, []byte("WebAppData"))
	_, _ = secretMAC.Write([]byte(botToken))
	checkMAC := hmac.New(sha256.New, secretMAC.Sum(nil))
	_, _ = checkMAC.Write([]byte(strings.Join(lines, "\n")))
	v.Set("hash", hex.EncodeToString(checkMAC.Sum(nil)))
	return v.Encode()
}

func TestVerifyTelegramWebAppInitData(t *testing.T) {
	now := time.Unix(1700000100, 0)
	token := "123456:ABC-DEF-test-token"
	initData := signTestTelegramInitData(token, map[string]string{
		"auth_date": fmt.Sprintf("%d", now.Add(-2*time.Minute).Unix()),
		"query_id":  "AAHdF6IQAAAAAN0XohDhrOrc",
		"user":      `{"id":987654321,"first_name":"Tester","username":"tester"}`,
	})
	user, err := verifyTelegramWebAppInitData(initData, token, now)
	if err != nil {
		t.Fatalf("expected valid initData, got error: %v", err)
	}
	if user.ID != 987654321 || user.Username != "tester" {
		t.Fatalf("unexpected user: %+v", user)
	}

	// Tampered hash must be rejected.
	if _, err := verifyTelegramWebAppInitData(initData+"0", token, now); err == nil {
		t.Fatal("expected error for tampered hash")
	}

	// Expired auth_date must be rejected.
	expired := signTestTelegramInitData(token, map[string]string{
		"auth_date": fmt.Sprintf("%d", now.Add(-48*time.Hour).Unix()),
		"user":      `{"id":987654321,"first_name":"Tester"}`,
	})
	if _, err := verifyTelegramWebAppInitData(expired, token, now); err == nil {
		t.Fatal("expected error for expired initData")
	}
}

func TestTelegramMiniAppStaticHandlers(t *testing.T) {
	app := &App{}
	rec := httptest.NewRecorder()
	app.handleTelegramMiniAppPage(rec, httptest.NewRequest(http.MethodGet, "/tg-miniapp", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "维昼 · WeiZhou Mini App") {
		t.Fatalf("unexpected miniapp page response: code=%d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "telegram.org") {
		t.Fatalf("expected telegram.org in miniapp CSP, got %q", rec.Header().Get("Content-Security-Policy"))
	}

	jsRec := httptest.NewRecorder()
	app.handleTelegramMiniAppScript(jsRec, httptest.NewRequest(http.MethodGet, "/tg-miniapp/app.js", nil))
	if jsRec.Code != http.StatusOK || !strings.Contains(jsRec.Body.String(), "/api/tg-miniapp/overview") {
		t.Fatalf("unexpected miniapp script response: code=%d", jsRec.Code)
	}
}
