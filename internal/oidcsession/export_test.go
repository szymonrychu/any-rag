package oidcsession

import (
	"encoding/json"
	"testing"
	"time"
)

// HandleID is the row id of a cookie value.
func HandleID(value string) string { return handleID(value) }

// OpenForTest is the JSON of a row's sealed payload.
func OpenForTest(t *testing.T, m *Manager, rec Record) string {
	t.Helper()
	p, err := m.openRecord(rec)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(p)
	return string(b)
}

// ExtraSeconds exposes the reader of refresh_expires_in.
var ExtraSeconds = extraSeconds

// SetStage shortens the budget of one stage of a refresh.
func SetStage(m *Manager, d time.Duration) { m.stage = d }

// LeaseFor is how long a refresh holds its row.
func LeaseFor(m *Manager) time.Duration { return m.leaseFor() }
