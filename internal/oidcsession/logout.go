package oidcsession

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Origin reads the identity of a session that has ended (or is still there)
// for the page that keeps a form: it authenticates nothing. ok is false when
// there is no row, it cannot be opened, or it ended more than a day ago.
func (m *Manager) Origin(r *http.Request) (Session, bool) {
	id := m.handle(r)
	if id == "" {
		return Session{}, false
	}
	rec, found, err := m.c.Store.Get(r.Context(), id)
	if err != nil || !found {
		return Session{}, false
	}
	end := rec.EndedAt
	if end.IsZero() {
		end = rec.EndsAt
	}
	if !end.IsZero() && !m.now().Before(end.Add(keepEnded)) {
		return Session{}, false
	}
	p, err := m.openRecord(rec)
	if err != nil {
		return Session{}, false
	}
	return p.session(rec.ExpiresAt), true
}

// Logout ends the browser's session for good: the refresh token is revoked at
// the issuer (best effort), the row is deleted and the cookie cleared. It
// returns where the browser goes next: the issuer's end session endpoint, with
// the ID token as hint when the row still has one and with client_id only when
// it does not (a stale tab whose session ended, or whose row is gone): without
// that step the next page would sign straight back in through the issuer's
// session. "/" only when the issuer has no such endpoint. No
// post_logout_redirect_uri is sent: Keycloak answers 400 to an unregistered one.
func (m *Manager) Logout(w http.ResponseWriter, r *http.Request) (string, error) {
	hint := ""
	if id := m.handle(r); id != "" {
		rec, ok, err := m.leased(r.Context(), id)
		if err != nil {
			return "", err
		}
		if ok && rec.EndedAt.IsZero() {
			if p, err := m.openRecord(rec); err == nil {
				m.revokeToken(r.Context(), p.Refresh)
				hint = p.IDToken
			}
		}
		if err := m.c.Store.Delete(r.Context(), id); err != nil {
			return "", err
		}
	}
	m.setCookie(w, m.sessionCookie(), "", "/", -1)
	m.forget(r)
	return m.endSessionURL(hint), nil
}

// leased reads a row under the refresh lease, so that no refresh runs while
// its token is revoked (under rotation a refresh at the same moment would leave
// a live new token at the issuer after the row is gone). While another caller
// holds the lease the row is read again, for the refresh budget at most; then
// what is there is used anyway. The row is deleted next, which ends the lease.
func (m *Manager) leased(ctx context.Context, id string) (Record, bool, error) {
	giveUp := time.Now().Add(m.refreshBudget())
	for {
		rec, ok, err := m.c.Store.Get(ctx, id)
		if err != nil || !ok || !rec.EndedAt.IsZero() {
			return rec, ok, err
		}
		now := m.now()
		got, err := m.c.Store.Lease(ctx, id, rec.Version, now, now.Add(m.leaseFor()))
		if err != nil || got || time.Now().After(giveUp) {
			return rec, true, err
		}
		select {
		case <-ctx.Done():
			return rec, true, nil
		case <-time.After(pollEvery):
		}
	}
}

func (m *Manager) endSessionURL(hint string) string {
	if m.endSessn == "" {
		return "/"
	}
	u, err := url.Parse(m.endSessn)
	if err != nil {
		return "/"
	}
	q := u.Query()
	if hint != "" {
		q.Set("id_token_hint", hint)
	}
	q.Set("client_id", m.c.ClientID)
	u.RawQuery = q.Encode()
	return u.String()
}

// revokeToken asks the issuer to revoke a refresh token (RFC 7009). A failure
// is logged and the logout goes on.
func (m *Manager) revokeToken(ctx context.Context, token string) {
	if m.revoke == "" || token == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.stage)
	defer cancel()
	form := url.Values{"token": {token}, "token_type_hint": {"refresh_token"}, "client_id": {m.c.ClientID}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.revoke, strings.NewReader(form.Encode()))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := m.http.Do(req)
	if err != nil {
		m.c.Log.Warn("refresh token not revoked", "reason", "identity provider unreachable")
		return
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		m.c.Log.Warn("refresh token not revoked", "status", resp.StatusCode)
	}
}
