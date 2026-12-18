package oidcsession

import (
	"context"
	"errors"
	"net/http"
	"time"

	"golang.org/x/oauth2"
)

// resolve is the session behind a row id: used as it is while it is fresh,
// refreshed (by one caller at a time, across replicas) when less than the lead
// is left, ended when the issuer says so. A store error is returned as it is.
func (m *Manager) resolve(ctx context.Context, id string) (Session, error) {
	giveUp := time.Now().Add(m.waitFor())
	for {
		rec, p, err := m.load(ctx, id)
		if err != nil {
			return Session{}, err
		}
		now := m.now()
		if now.Before(rec.RefreshAt) {
			return m.valid(rec, p, now)
		}
		var s Session
		var retry bool
		switch p.Refresh {
		case "": // no way to renew: it ends with the identity
			s, retry, err = m.end(ctx, rec, p, now)
		default:
			var leased bool
			if leased, err = m.c.Store.Lease(ctx, id, rec.Version, now, now.Add(m.leaseFor())); err != nil {
				return Session{}, err
			}
			if leased {
				s, retry, err = m.refresh(ctx, rec, p, now)
				break
			}
			// Another caller refreshes. Its answer is awaited only when this
			// identity is out of date.
			if now.Before(rec.ExpiresAt) {
				return p.session(rec.ExpiresAt), nil
			}
			if time.Now().After(giveUp) {
				return Session{}, ErrUnavailable
			}
			retry = true
			select {
			case <-ctx.Done():
				return Session{}, ctx.Err()
			case <-time.After(pollEvery):
			}
		}
		if !retry {
			return s, err
		}
	}
}

// valid is the identity of a row that needs no refresh now, or ErrUnavailable
// when a refresh that could not be made left it out of date (past expiry and skew).
func (m *Manager) valid(rec Record, p payload, now time.Time) (Session, error) {
	if !now.Before(rec.ExpiresAt.Add(skew)) {
		return Session{}, ErrUnavailable
	}
	return p.session(rec.ExpiresAt), nil
}

// end marks the row ended, keeping only the identity. retry is true when the
// row changed under it (someone else refreshed): read it again.
func (m *Manager) end(ctx context.Context, rec Record, p payload, now time.Time) (Session, bool, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.stage)
	defer cancel()
	data, err := m.seal(aad(rec.ID), payload{Subject: p.Subject, Identity: p.Identity})
	if err != nil {
		return Session{}, false, err
	}
	ok, err := m.c.Store.End(ctx, rec.ID, rec.Version, now, data)
	if err != nil {
		return Session{}, false, err
	}
	return Session{}, !ok, ErrEnded
}

// refresh makes the call to the token endpoint under the lease. It is not
// cancelled with the request: the refresh token it spends may be single use.
func (m *Manager) refresh(ctx context.Context, rec Record, p payload, now time.Time) (Session, bool, error) {
	ctx = context.WithoutCancel(ctx)
	before := m.keyFails.Load()
	tctx, cancel := context.WithTimeout(context.WithValue(ctx, oauth2.HTTPClient, m.http), m.stage)
	defer cancel()
	tok, err := m.oauth.TokenSource(tctx, &oauth2.Token{RefreshToken: p.Refresh}).Token()
	if err != nil {
		var re *oauth2.RetrieveError
		switch {
		case errors.As(err, &re) && re.ErrorCode == "invalid_grant":
			return m.end(ctx, rec, p, now)
		case errors.As(err, &re) && re.ErrorCode != "":
			m.c.Log.Error("session refresh refused", "error", re.ErrorCode)
		default:
			m.c.Log.Warn("session refresh failed", "reason", "identity provider unreachable")
		}
		return m.keep(ctx, rec, p, now, rec.ExpiresAt, rec.EndsAt)
	}
	if tok.RefreshToken != "" {
		p.Refresh = tok.RefreshToken
	}
	// Every refresh must prove the identity again. An answer without an ID token
	// proves nothing, so it ends the session like a refused refresh.
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		m.c.Log.Error("refresh answer has no id token: session ended")
		return m.end(ctx, rec, p, now)
	}
	vctx, vcancel := context.WithTimeout(ctx, m.stage)
	defer vcancel()
	id, err := m.verifier.Verify(vctx, raw)
	if err != nil {
		if m.keyFails.Load() != before || vctx.Err() != nil {
			// The keys could not be fetched (or not in time; go-oidc wraps the
			// context error as text, so the context is asked): the new refresh
			// token is kept, the identity stays as it was and the check is made
			// again soon.
			m.c.Log.Warn("refreshed id token could not be verified", "reason", "signing keys unreachable")
			_, _, endsAt := m.times(tok, nil, now, true)
			return m.keep(ctx, rec, p, now, rec.ExpiresAt, endsAt)
		}
		m.c.Log.Error("refreshed id token rejected: session ended", "reason", err.Error())
		return m.end(ctx, rec, p, now)
	}
	if id.Subject != p.Subject {
		m.c.Log.Error("refreshed id token is of another subject: session ended")
		return m.end(ctx, rec, p, now)
	}
	var claims map[string]any
	if err := id.Claims(&claims); err != nil {
		return m.end(ctx, rec, p, now)
	}
	identity, err := m.c.Map(claims, id.Subject)
	if err != nil {
		m.c.Log.Error("refreshed identity refused: session ended", "reason", err.Error())
		return m.end(ctx, rec, p, now)
	}
	p.Identity, p.IDToken = identity, raw
	refreshAt, expiresAt, endsAt := m.times(tok, id, now, p.Refresh != "")
	return m.save(ctx, rec, p, refreshAt, expiresAt, endsAt)
}

// keep saves the row as a refresh that did not renew the identity left it: the
// payload as given (a new refresh token maybe), the next try in retryAfter.
func (m *Manager) keep(ctx context.Context, rec Record, p payload, now, expiresAt, endsAt time.Time) (Session, bool, error) {
	s, retry, err := m.save(ctx, rec, p, now.Add(retryAfter), expiresAt, endsAt)
	if err != nil || retry {
		return s, retry, err
	}
	s, err = m.valid(Record{ExpiresAt: expiresAt}, p, now)
	return s, false, err
}

// save stores the payload and the times if the row still has the version that
// was leased; retry is true when it does not.
func (m *Manager) save(ctx context.Context, rec Record, p payload, refreshAt, expiresAt, endsAt time.Time) (Session, bool, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.stage)
	defer cancel()
	data, err := m.seal(aad(rec.ID), p)
	if err != nil {
		return Session{}, false, err
	}
	ok, err := m.c.Store.Save(ctx, Record{ID: rec.ID, Version: rec.Version, Data: data, RefreshAt: refreshAt, ExpiresAt: expiresAt, EndsAt: endsAt})
	if err != nil || !ok {
		return Session{}, !ok && err == nil, err
	}
	return p.session(expiresAt), false, nil
}

// load reads and opens a row that is neither ended nor past its EndsAt.
func (m *Manager) load(ctx context.Context, id string) (Record, payload, error) {
	rec, ok, err := m.c.Store.Get(ctx, id)
	if err != nil {
		return Record{}, payload{}, err
	}
	if !ok {
		return Record{}, payload{}, ErrNoSession
	}
	if !rec.EndedAt.IsZero() || (!rec.EndsAt.IsZero() && !m.now().Before(rec.EndsAt)) {
		return Record{}, payload{}, ErrEnded
	}
	p, err := m.openRecord(rec)
	if err != nil { // sealed under another key: the person signs in again
		m.c.Log.Warn("session row cannot be opened", "reason", err.Error())
		return Record{}, payload{}, ErrNoSession
	}
	return rec, p, nil
}

// Peek reads the session of a request without refreshing it or taking a lease,
// and without the per-request memo: an open stream is not use, and must never
// keep a login alive. It fails like Current, with ErrNotRenewed once the
// identity is past its expiry and the skew.
func (m *Manager) Peek(r *http.Request) (Session, error) {
	id := m.handle(r)
	if id == "" {
		return Session{}, ErrNoSession
	}
	rec, p, err := m.load(r.Context(), id)
	if err != nil {
		return Session{}, err
	}
	if now := m.now(); !now.Before(rec.ExpiresAt.Add(skew)) {
		return Session{}, ErrNotRenewed
	}
	return p.session(rec.ExpiresAt), nil
}
