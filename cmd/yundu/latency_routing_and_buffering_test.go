package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDisableUpstreamProxyBufferingIfStreaming(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		header     http.Header
		wantHeader string
	}{
		{
			name:       "partial_content",
			status:     http.StatusPartialContent,
			header:     http.Header{"Content-Range": {"bytes 0-9/100"}},
			wantHeader: "no",
		},
		{
			name:       "video_mp4",
			status:     http.StatusOK,
			header:     http.Header{"Content-Type": {"video/mp4"}},
			wantHeader: "no",
		},
		{
			name:       "hls_playlist",
			status:     http.StatusOK,
			header:     http.Header{"Content-Type": {"application/vnd.apple.mpegurl"}},
			wantHeader: "no",
		},
		{
			name:       "static_image_untouched",
			status:     http.StatusOK,
			header:     http.Header{"Content-Type": {"image/jpeg"}},
			wantHeader: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{
				StatusCode: tc.status,
				Header:     tc.header.Clone(),
			}
			disableUpstreamProxyBufferingIfStreaming(resp)
			if got := resp.Header.Get("X-Accel-Buffering"); got != tc.wantHeader {
				t.Fatalf("X-Accel-Buffering = %q, want %q", got, tc.wantHeader)
			}
		})
	}
}

type trackingFlushRecorder struct {
	*httptest.ResponseRecorder
	flushes int
}

func (r *trackingFlushRecorder) Flush() {
	r.flushes++
	r.ResponseRecorder.Flush()
}

func TestCopyFlushingFlushesChunks(t *testing.T) {
	rec := &trackingFlushRecorder{ResponseRecorder: httptest.NewRecorder()}
	payload := strings.Repeat("a", 40*1024)
	n, err := copyFlushing(rec, bytes.NewBufferString(payload))
	if err != nil {
		t.Fatalf("copyFlushing error: %v", err)
	}
	if n != int64(len(payload)) {
		t.Fatalf("copied = %d, want %d", n, len(payload))
	}
	if rec.flushes < 2 {
		t.Fatalf("flushes = %d, want >= 2", rec.flushes)
	}
}

func TestPickLatencyCandidateAndHysteresis(t *testing.T) {
	candidates := []latencyCandidate{
		{nodeID: 0, name: "Master", latencyMs: 120},
		{nodeID: 1, name: "Edge-A", latencyMs: 35},
		{nodeID: 2, name: "Edge-B", latencyMs: 25},
	}
	chosen := pickLatencyCandidate(candidates, 0, false)
	if chosen == nil || chosen.nodeID != 2 {
		t.Fatalf("chosen = %+v, want nodeID 2", chosen)
	}

	// Sticky Edge-A (35ms) should stay sticky when Edge-B is 25ms (within 20ms hysteresis).
	chosen = pickLatencyCandidate(candidates, 1, true)
	if chosen == nil || chosen.nodeID != 1 {
		t.Fatalf("sticky chosen = %+v, want nodeID 1", chosen)
	}

	// When Edge-B drops to 10ms (10 + 20 < 35), sticky Edge-A should switch to Edge-B.
	candidates[2].latencyMs = 10
	chosen = pickLatencyCandidate(candidates, 1, true)
	if chosen == nil || chosen.nodeID != 2 {
		t.Fatalf("switched chosen = %+v, want nodeID 2", chosen)
	}
}

func TestLatencyStrategySelectsLowestLatencyEdgeOverMaster(t *testing.T) {
	rt := &edgeNodeRuntime{
		nodes:      make(map[int64]*edgeNodeLiveState),
		routes:     make(map[string][]ispRouteRule),
		strategies: map[string]string{ispGroupCT: ispStrategyLatency},
		blocked:    make(map[string]bool),
		master: masterNodeState{
			ispHealth: map[string]*ispHealthState{
				ispGroupCT: {latencyMs: 150},
			},
		},
	}
	rt.nodes[1] = &edgeNodeLiveState{
		id:           1,
		name:         "CT-Slow",
		enabled:      true,
		publicHost:   "slow.example.com",
		publicPort:   19090,
		tokenPlain:   "tok1",
		agentVersion:   edgeAgentDynamicGuardVersion,
		supportsEgress: true,
		lastSeen:     time.Now(),
		ispHealth: map[string]*ispHealthState{
			ispGroupCT: {latencyMs: 80},
		},
	}
	rt.nodes[2] = &edgeNodeLiveState{
		id:           2,
		name:         "CT-Fast",
		enabled:      true,
		publicHost:   "fast.example.com",
		publicPort:   19090,
		tokenPlain:   "tok2",
		agentVersion:   edgeAgentDynamicGuardVersion,
		supportsEgress: true,
		lastSeen:     time.Now(),
		ispHealth: map[string]*ispHealthState{
			ispGroupCT: {latencyMs: 18},
		},
	}
	// Master is first in rules, but latency strategy must pick CT-Fast (18ms).
	rt.routes[ispGroupCT] = []ispRouteRule{
		{NodeID: 0, Enabled: true},
		{NodeID: 1, Enabled: true},
		{NodeID: 2, Enabled: true},
	}

	decision, lockedID := rt.selectEgressTargetLocked(ispGroupCT, nil, false, time.Now())
	if lockedID != 2 || decision.NodeID != 2 {
		t.Fatalf("selectEgressTargetLocked = (node=%d, locked=%d), want 2", decision.NodeID, lockedID)
	}

	// If CT-Fast trips its circuit breaker, it should fail over to CT-Slow (80ms < Master 150ms).
	rt.nodes[2].ispHealth[ispGroupCT].tripped = true
	decision, lockedID = rt.selectEgressTargetLocked(ispGroupCT, nil, false, time.Now())
	if lockedID != 1 || decision.NodeID != 1 {
		t.Fatalf("after trip selectEgressTargetLocked = (node=%d, locked=%d), want 1", decision.NodeID, lockedID)
	}
}
