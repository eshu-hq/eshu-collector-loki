// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector/health"
)

// TestSDKMonitorTracksSuccessFailureAndBoundedRetry pins the shared SDK
// monitor to the behavior this collector's copied health.go had: failures
// accumulate and a success clears them, and the retry queue holds eight
// attempts before the ninth reports an error so the caller fails terminal.
func TestSDKMonitorTracksSuccessFailureAndBoundedRetry(t *testing.T) {
	t.Parallel()

	monitor := health.NewMonitor(DefaultResourceUse())
	snapshot, resource := monitor.Snapshot()
	if !snapshot.Alive || resource.MaxResultBytes != DefaultMaxResultBytes {
		t.Fatalf("initial snapshot = %+v / %+v", snapshot, resource)
	}
	monitor.ObserveFailure("auth_denied")
	monitor.ObserveFailure("auth_denied")
	snapshot, _ = monitor.Snapshot()
	if snapshot.ConsecutiveFailures != 2 || snapshot.LastError != "auth_denied" {
		t.Fatalf("after failures = %+v", snapshot)
	}
	at := time.Date(2026, 10, 20, 12, 0, 0, 0, time.FixedZone("x", 3600))
	monitor.ObserveSuccess("hint-1", at)
	snapshot, _ = monitor.Snapshot()
	if snapshot.ConsecutiveFailures != 0 || snapshot.LastError != "" || snapshot.LastDigest != "hint-1" || !snapshot.LastSuccessAt.Equal(at) {
		t.Fatalf("after success = %+v", snapshot)
	}
	for i := range 8 {
		if err := monitor.ObserveRetryAttempt(); err != nil {
			t.Fatalf("retry %d error = %v", i, err)
		}
	}
	if err := monitor.ObserveRetryAttempt(); err == nil {
		t.Fatal("the ninth queued retry must exceed the bound")
	}
}

// TestSDKMonitorSetResourceReflectedInSnapshot proves SetResource replaces the
// reported bound: the stderr health line carries the active mode's bound, not
// just the default.
func TestSDKMonitorSetResourceReflectedInSnapshot(t *testing.T) {
	t.Parallel()

	monitor := health.NewMonitor(DefaultResourceUse())
	monitor.SetResource(ResourceUse{MaxResultBytes: 1024})
	_, resource := monitor.Snapshot()
	if resource.MaxResultBytes != 1024 {
		t.Errorf("resource after SetResource = %+v, want MaxResultBytes 1024", resource)
	}
}

// TestSDKMonitorHealthLineBytes pins the stderr "collector health:" payload:
// last_success_at is omitted while zero (omitzero) and present, in UTC, after
// a success, with this collector's own resource tag.
func TestSDKMonitorHealthLineBytes(t *testing.T) {
	t.Parallel()

	monitor := health.NewMonitor(DefaultResourceUse())
	encode := func() string {
		snapshot, resource := monitor.Snapshot()
		line, err := json.Marshal(map[string]any{"health": snapshot, "resource": resource})
		if err != nil {
			t.Fatalf("json.Marshal() error = %v", err)
		}
		return string(line)
	}
	const initial = `{"health":{"alive":true,"consecutive_failures":0,"retry_queue_depth":0,"max_retry_queue_depth":0},"resource":{"max_result_bytes":3500000}}`
	if got := encode(); got != initial {
		t.Fatalf("initial health line =\n%s\nwant\n%s", got, initial)
	}
	monitor.ObserveSuccess("hint-1", time.Date(2026, 10, 20, 12, 0, 0, 0, time.FixedZone("x", 3600)))
	const afterSuccess = `{"health":{"alive":true,"last_success_at":"2026-10-20T11:00:00Z","last_digest":"hint-1","consecutive_failures":0,"retry_queue_depth":0,"max_retry_queue_depth":0},"resource":{"max_result_bytes":3500000}}`
	if got := encode(); got != afterSuccess {
		t.Fatalf("health line after success =\n%s\nwant\n%s", got, afterSuccess)
	}
}
