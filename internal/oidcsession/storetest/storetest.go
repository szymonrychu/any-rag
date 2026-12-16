// Package storetest is the contract every oidcsession.Store must keep, and an
// in-memory Store for tests. Like oidcsession it imports nothing from its module.
package storetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/oidcsession"
)

// Memory is a Store in a map.
type Memory struct {
	mu   sync.Mutex
	rows map[string]oidcsession.Record
}

var _ oidcsession.Store = (*Memory)(nil)

// NewMemory returns an empty Memory.
func NewMemory() *Memory { return &Memory{rows: map[string]oidcsession.Record{}} }

func (m *Memory) Create(_ context.Context, r oidcsession.Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.rows[r.ID]; ok {
		return errors.New("session exists")
	}
	m.rows[r.ID] = r
	return nil
}

func (m *Memory) Get(_ context.Context, id string) (oidcsession.Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	return r, ok, nil
}

func (m *Memory) Lease(_ context.Context, id string, version int64, now, until time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok || r.Version != version || !r.EndedAt.IsZero() || r.LeaseUntil.After(now) {
		return false, nil
	}
	r.LeaseUntil = until
	m.rows[id] = r
	return true, nil
}

func (m *Memory) Save(_ context.Context, n oidcsession.Record) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[n.ID]
	if !ok || r.Version != n.Version || !r.EndedAt.IsZero() {
		return false, nil
	}
	n.Version, n.LeaseUntil, n.EndedAt = r.Version+1, time.Time{}, time.Time{}
	m.rows[n.ID] = n
	return true, nil
}

func (m *Memory) End(_ context.Context, id string, version int64, at time.Time, data string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok || r.Version != version || !r.EndedAt.IsZero() {
		return false, nil
	}
	r.Data, r.Version, r.EndedAt, r.LeaseUntil = data, r.Version+1, at, time.Time{}
	m.rows[id] = r
	return true, nil
}

func (m *Memory) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, id)
	return nil
}

func (m *Memory) Purge(_ context.Context, before time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, r := range m.rows {
		if (!r.EndedAt.IsZero() && r.EndedAt.Before(before)) || (!r.EndsAt.IsZero() && r.EndsAt.Before(before)) {
			delete(m.rows, id)
		}
	}
	return nil
}

// Run checks that a Store behaves as the manager needs. Times are compared at
// millisecond precision, which is what the SQL stores keep.
func Run(t *testing.T, open func(t *testing.T) oidcsession.Store) {
	t.Helper()
	ctx := t.Context()
	base := time.UnixMilli(1_800_000_000_000)
	rec := func(id string) oidcsession.Record {
		return oidcsession.Record{ID: id, Version: 1, Data: "sealed-" + id, RefreshAt: base.Add(time.Minute), ExpiresAt: base.Add(2 * time.Minute), EndsAt: base.Add(time.Hour)}
	}
	get := func(t *testing.T, s oidcsession.Store, id string) oidcsession.Record {
		t.Helper()
		r, ok, err := s.Get(ctx, id)
		if err != nil || !ok {
			t.Fatalf("Get %s = %v, %v", id, ok, err)
		}
		return r
	}
	t.Run("create and get keep every field, zero times stay zero", func(t *testing.T) {
		s := open(t)
		r := rec("a")
		r.EndsAt = time.Time{}
		if err := s.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
		got := get(t, s, "a")
		if got.Data != r.Data || got.Version != 1 || !got.RefreshAt.Equal(r.RefreshAt) || !got.ExpiresAt.Equal(r.ExpiresAt) || !got.EndsAt.IsZero() || !got.LeaseUntil.IsZero() || !got.EndedAt.IsZero() {
			t.Errorf("got %+v, want %+v", got, r)
		}
		if _, ok, _ := s.Get(ctx, "nope"); ok {
			t.Error("Get of an unknown id found a row")
		}
		if err := s.Create(ctx, r); err == nil {
			t.Error("Create of an existing id succeeded")
		}
	})
	t.Run("lease needs the version, no live lease and no end", func(t *testing.T) {
		s := open(t)
		_ = s.Create(ctx, rec("a"))
		now := base
		for _, c := range []struct {
			name    string
			version int64
			at      time.Time
			want    bool
		}{{"wrong version", 2, now, false}, {"free", 1, now, true}, {"held", 1, now.Add(5 * time.Second), false}, {"run out", 1, now.Add(11 * time.Second), true}} {
			if got, err := s.Lease(ctx, "a", c.version, c.at, c.at.Add(10*time.Second)); err != nil || got != c.want {
				t.Errorf("%s: Lease = %v, %v, want %v", c.name, got, err, c.want)
			}
		}
	})
	t.Run("save compares on version, bumps it and clears the lease", func(t *testing.T) {
		s := open(t)
		_ = s.Create(ctx, rec("a"))
		if ok, _ := s.Lease(ctx, "a", 1, base, base.Add(10*time.Second)); !ok {
			t.Fatal("lease")
		}
		n := rec("a")
		n.Data, n.ExpiresAt = "new", base.Add(time.Hour)
		if ok, err := s.Save(ctx, oidcsession.Record{ID: "a", Version: 7, Data: "x"}); err != nil || ok {
			t.Errorf("Save at the wrong version = %v, %v", ok, err)
		}
		if ok, err := s.Save(ctx, n); err != nil || !ok {
			t.Fatalf("Save = %v, %v", ok, err)
		}
		got := get(t, s, "a")
		if got.Version != 2 || got.Data != "new" || !got.LeaseUntil.IsZero() || !got.ExpiresAt.Equal(n.ExpiresAt) {
			t.Errorf("after Save %+v", got)
		}
		if ok, _ := s.Save(ctx, n); ok {
			t.Error("a second Save at the old version succeeded")
		}
	})
	t.Run("end compares on version and stops further saves and leases", func(t *testing.T) {
		s := open(t)
		_ = s.Create(ctx, rec("a"))
		if ok, _ := s.End(ctx, "a", 9, base, "x"); ok {
			t.Error("End at the wrong version succeeded")
		}
		if ok, err := s.End(ctx, "a", 1, base, "identity-only"); err != nil || !ok {
			t.Fatalf("End = %v, %v", ok, err)
		}
		got := get(t, s, "a")
		if got.Data != "identity-only" || got.Version != 2 || !got.EndedAt.Equal(base) {
			t.Errorf("after End %+v", got)
		}
		if ok, _ := s.End(ctx, "a", 2, base, "y"); ok {
			t.Error("an ended row ended again")
		}
		if ok, _ := s.Save(ctx, oidcsession.Record{ID: "a", Version: 2, Data: "z"}); ok {
			t.Error("an ended row was saved")
		}
		if ok, _ := s.Lease(ctx, "a", 2, base, base.Add(time.Second)); ok {
			t.Error("an ended row was leased")
		}
	})
	t.Run("delete and purge", func(t *testing.T) {
		s := open(t)
		for _, id := range []string{"live", "ended-old", "ended-new", "past-old", "gone"} {
			_ = s.Create(ctx, rec(id))
		}
		_, _ = s.End(ctx, "ended-old", 1, base.Add(-48*time.Hour), "x")
		_, _ = s.End(ctx, "ended-new", 1, base.Add(-time.Hour), "x")
		old := rec("past-old")
		old.EndsAt = base.Add(-48 * time.Hour)
		_, _ = s.Save(ctx, old)
		if err := s.Delete(ctx, "gone"); err != nil {
			t.Fatal(err)
		}
		if err := s.Delete(ctx, "never-was"); err != nil {
			t.Errorf("Delete of an unknown id = %v", err)
		}
		if err := s.Purge(ctx, base.Add(-24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		for id, want := range map[string]bool{"live": true, "ended-old": false, "ended-new": true, "past-old": false, "gone": false} {
			if _, ok, _ := s.Get(ctx, id); ok != want {
				t.Errorf("%s present = %v, want %v", id, ok, want)
			}
		}
	})
}
