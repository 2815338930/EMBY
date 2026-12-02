package main

import (
	"path/filepath"
	"testing"
	"time"
)

func TestShareRiskTrackerAndSettings(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()

	settings, err := db.LoadShareRiskSettings()
	if err != nil {
		t.Fatalf("LoadShareRiskSettings: %v", err)
	}
	if !settings.Enabled || settings.MaxIPs != 5 {
		t.Fatalf("unexpected defaults: %+v", settings)
	}
	settings.MaxIPs = 2
	settings.MaxRegions = 0
	settings.NotifyTelegram = false
	saved, err := db.SaveShareRiskSettings(settings)
	if err != nil {
		t.Fatalf("SaveShareRiskSettings: %v", err)
	}
	if saved.MaxIPs != 2 {
		t.Fatalf("expected MaxIPs=2, got %d", saved.MaxIPs)
	}

	rt := newShareUserRuntime(db, nil)
	now := time.Now()
	rt.recordUserIPRisk(1, "alice", "1.1.1.1", now)
	rt.recordUserIPRisk(1, "alice", "2.2.2.2", now.Add(time.Second))

	// Wait briefly for async handleRiskTrigger goroutine to insert the event.
	var events []ShareRiskEvent
	for i := 0; i < 20; i++ {
		events, err = db.ListShareRiskEvents(10)
		if err == nil && len(events) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("ListShareRiskEvents: %v", err)
	}
	if len(events) != 1 || events[0].Username != "alice" || events[0].IPCount != 2 {
		t.Fatalf("unexpected risk events: %+v", events)
	}
}
