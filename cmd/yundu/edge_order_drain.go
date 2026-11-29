package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const edgeOrderDrainPath = "/_yundu/playback-retire"
const edgeOrderDrainAckHeader = "X-Yundu-Playback-Retired"
const edgeOrderSourceUnauthorizedHeader = "X-Yundu-Source-Logout-Unauthorized"

func edgeOrderDrainAck(token, ticket string) string {
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = mac.Write([]byte("yundu/playback-retire/v1\x00" + ticket))
	return hex.EncodeToString(mac.Sum(nil))
}

func edgeOrderSourceUnauthorizedAck(token, ticket string) string {
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = mac.Write([]byte("yundu/source-logout-unauthorized/v1\x00" + ticket))
	return hex.EncodeToString(mac.Sum(nil))
}

type edgeOrderPlaybackKey struct {
	siteID    int64
	tokenHash string
}

type edgeOrderPlayback struct {
	active        int
	retiredBefore int64
	until         time.Time
}

// Admission and retirement share the same lock. A late Range request cannot
// reopen an old stream between the idle check and the source logout.
func (a *edgeAgent) admitOrderPlayback(ticket edgePlaybackTicket) (func(), bool) {
	if ticket.TokenHash == "" {
		return func() {}, true
	}
	key := edgeOrderPlaybackKey{siteID: ticket.SiteID, tokenHash: ticket.TokenHash}
	a.orderPlaybackMu.Lock()
	if a.orderPlaybacks == nil {
		a.orderPlaybacks = make(map[edgeOrderPlaybackKey]edgeOrderPlayback)
	}
	state := a.orderPlaybacks[key]
	if time.Now().Before(state.until) && ticket.IssuedAt <= state.retiredBefore {
		a.orderPlaybackMu.Unlock()
		return nil, false
	}
	state.active++
	a.orderPlaybacks[key] = state
	a.orderPlaybackMu.Unlock()
	return func() {
		a.orderPlaybackMu.Lock()
		defer a.orderPlaybackMu.Unlock()
		state := a.orderPlaybacks[key]
		state.active--
		if state.active == 0 && !time.Now().Before(state.until) {
			delete(a.orderPlaybacks, key)
			return
		}
		a.orderPlaybacks[key] = state
	}, true
}

func (a *edgeAgent) handleOrderPlaybackDrain(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	sealed := r.Header.Get(edgeEgressTicketHeader)
	ticket, err := openEdgeEgressTicket(a.cfg.Token, sealed)
	if err != nil || ticket.NodeID != a.cfg.NodeID || ticket.TargetURL != edgeOrderDrainPath {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	fields := strings.Split(ticket.Host, ":")
	if len(fields) != 3 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	siteID, siteErr := strconv.ParseInt(fields[0], 10, 64)
	cutoff, cutoffErr := strconv.ParseInt(fields[2], 10, 64)
	hash, hashErr := hex.DecodeString(fields[1])
	if siteErr != nil || siteID <= 0 || cutoffErr != nil || cutoff <= 0 || hashErr != nil || len(hash) != 32 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	now := time.Now()
	a.orderPlaybackMu.Lock()
	defer a.orderPlaybackMu.Unlock()
	if a.orderPlaybacks == nil {
		a.orderPlaybacks = make(map[edgeOrderPlaybackKey]edgeOrderPlayback)
	}
	for key, state := range a.orderPlaybacks {
		if state.active == 0 && !now.Before(state.until) {
			delete(a.orderPlaybacks, key)
		}
	}
	key := edgeOrderPlaybackKey{siteID: siteID, tokenHash: fields[1]}
	state := a.orderPlaybacks[key]
	if state.active > 0 {
		w.WriteHeader(http.StatusConflict)
		return
	}
	state.retiredBefore = max(state.retiredBefore, cutoff)
	state.until = now.Add(edgeTicketTTL + time.Minute)
	a.orderPlaybacks[key] = state
	w.Header().Set(edgeOrderDrainAckHeader, edgeOrderDrainAck(a.cfg.Token, sealed))
	w.WriteHeader(http.StatusNoContent)
}

var edgeOrderDrainClient = &http.Client{
	Timeout:       3 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func retireEdgeOrderPlayback(ctx context.Context, node edgeRouteDecision, siteID int64, tokenHash string) int {
	now := time.Now()
	sealed, err := sealEdgeEgressTicket(node.Token, edgeEgressTicket{
		NodeID: node.NodeID, TargetURL: edgeOrderDrainPath,
		Host:      fmt.Sprintf("%d:%s:%d", siteID, tokenHash, now.UnixNano()),
		ExpiresAt: now.Add(edgeEgressTicketTTL).Unix(),
	})
	if err != nil {
		return http.StatusServiceUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(node.PublicURL, "/")+edgeOrderDrainPath, nil)
	if err != nil {
		return http.StatusServiceUnavailable
	}
	req.Header.Set(edgeEgressTicketHeader, sealed)
	resp, err := edgeOrderDrainClient.Do(req)
	if err != nil {
		return http.StatusServiceUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent && !hmac.Equal([]byte(resp.Header.Get(edgeOrderDrainAckHeader)), []byte(edgeOrderDrainAck(node.Token, sealed))) {
		return http.StatusServiceUnavailable
	}
	return resp.StatusCode
}
