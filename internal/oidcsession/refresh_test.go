package oidcsession_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/oidcsession"
)

// shortStage makes a stage of a refresh 300 ms, so that a slow issuer needs no real seconds.
func shortStage(r *rig) {
	for _, m := range r.mgrs {
		oidcsession.SetStage(m, 300*time.Millisecond)
	}
}

// keysDoc is the key set the issuer serves now.
func keysDoc(t *testing.T, r *rig) []byte {
	t.Helper()
	resp, err := http.Get(r.iss.URL + "/keys")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return b
}

func (r *rig) ended() bool {
	rec, _, _ := r.store.Get(r.t.Context(), idOf(r.t, r))
	return !rec.EndedAt.IsZero()
}

func TestAKeysEndpointThatFailsInAnyWayIsTransient(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"slower than the budget": func(w http.ResponseWriter, req *http.Request) {
			select {
			case <-time.After(500 * time.Millisecond):
			case <-req.Context().Done():
			}
			http.Error(w, "late", http.StatusServiceUnavailable)
		},
		"200 with a proxy page": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("<html><body>please sign in to the proxy</body></html>"))
		},
		"200 with a cut off body": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte(`{"keys":[{"kty":"RSA"`))
			w.(http.Flusher).Flush() // the headers are out, so the break is in the body
			panic(http.ErrAbortHandler)
		},
		"200 whose body stalls": func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte(`{"keys":[`))
			w.(http.Flusher).Flush()
			select {
			case <-time.After(500 * time.Millisecond):
			case <-req.Context().Done():
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			shortStage(r)
			r.login("/")
			first := r.want(200, "/who")
			r.iss.Rotate(t) // a new kid the managers have not cached
			r.iss.SetKeysHandler(h)
			r.clock.Add(50 * time.Second)
			r.want(200, "/who") // the old identity, no end
			if r.ended() {
				t.Fatal("the session was ended")
			}
			r.iss.SetKeysHandler(nil)
			time.Sleep(600 * time.Millisecond) // the fetch that was in flight is over
			r.clock.Add(6 * time.Second)
			if body := r.want(200, "/who"); body == first {
				t.Errorf("the identity was not renewed: %q", body)
			}
			if r.iss.Refreshes() != 2 { // the first refresh token was spent and its successor saved
				t.Errorf("refreshes = %d, want 2", r.iss.Refreshes())
			}
		})
	}
}

func TestVerifyHasItsOwnTimeBudget(t *testing.T) {
	r := newRig(t)
	for _, m := range r.mgrs {
		oidcsession.SetStage(m, 500*time.Millisecond)
	}
	r.login("/")
	first := r.want(200, "/who")
	r.iss.Rotate(t)
	doc := keysDoc(t, r)
	r.iss.SetKeysHandler(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write(doc)
	})
	r.iss.SetTokenDelay(300 * time.Millisecond) // together longer than one budget, each within it
	r.clock.Add(50 * time.Second)
	if body := r.want(200, "/who"); body == first {
		t.Errorf("the identity was not renewed: %q", body)
	}
	if r.iss.Refreshes() != 1 || r.ended() {
		t.Errorf("refreshes = %d, ended = %v", r.iss.Refreshes(), r.ended())
	}
	if strings.Contains(r.logs.String(), "could not be verified") {
		t.Error("the verification ran out of time")
	}
}

func TestBadSignatureWithHealthyKeysEndsTheSession(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.iss.SignWithWrongKey(t, true)
	r.clock.Add(50 * time.Second)
	r.want(401, "/who")
	if !r.ended() {
		t.Error("the row is not ended")
	}
}

// lease takes the refresh lease of the browser's row as a caller that never comes back would.
func (r *rig) lease() {
	r.t.Helper()
	rec, _, _ := r.store.Get(r.t.Context(), idOf(r.t, r))
	if ok, _ := r.store.Lease(r.t.Context(), rec.ID, rec.Version, r.clock.Now(), r.clock.Now().Add(oidcsession.LeaseFor(r.mgrs[0]))); !ok {
		r.t.Fatal("lease")
	}
}

func TestLeaseOfACrashedHolderIsTakenOverAfterItRunsOut(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(61 * time.Second) // the identity is out of date: the caller waits for the lease
	r.lease()
	go func() { time.Sleep(200 * time.Millisecond); r.clock.Add(oidcsession.LeaseFor(r.mgrs[0]) + time.Second) }()
	r.want(200, "/who")
	if r.iss.Refreshes() != 1 {
		t.Errorf("refreshes = %d, want 1", r.iss.Refreshes())
	}
}

func TestWaiterWithAnOldIdentityGivesUpAfterAboutTenSeconds(t *testing.T) {
	r := newRig(t)
	for _, m := range r.mgrs {
		oidcsession.SetStage(m, 100*time.Millisecond) // ten seconds, scaled
	}
	r.login("/")
	r.clock.Add(61 * time.Second)
	r.lease()
	start := time.Now()
	r.want(503, "/who")
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("waited %s", d)
	}
	r.clock.Add(oidcsession.LeaseFor(r.mgrs[0]) + time.Second) // the holder is gone for good
	r.want(200, "/who")
}

func TestSlowRefreshIsNotOvertakenBySecondCaller(t *testing.T) {
	r := newRig(t) // rotation is on: a spent refresh token ends the session
	r.login("/")
	r.clock.Add(50 * time.Second)
	r.iss.SetTokenDelay(500 * time.Millisecond)
	first := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, r.srv.URL+"/who", nil)
		resp, err := r.client.Do(req)
		if err != nil {
			first <- -1
			return
		}
		_ = resp.Body.Close()
		first <- resp.StatusCode
	}()
	for range 400 { // the issuer has spent the refresh token and is slow to answer
		if r.iss.Refreshes() == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.clock.Add(11 * time.Second) // past the identity and the old ten second lease
	if code, body := r.status("/who", "X-Mgr", "1"); code != 200 {
		t.Errorf("second caller: %d %q", code, body)
	}
	if code := <-first; code != 200 {
		t.Errorf("first caller: %d", code)
	}
	if r.iss.Refreshes() != 1 || r.ended() {
		t.Errorf("refreshes = %d, ended = %v", r.iss.Refreshes(), r.ended())
	}
}

func TestLogoutDuringASlowRefreshLeavesNoUsableRefreshToken(t *testing.T) {
	r := newRig(t)
	r.login("/")
	r.clock.Add(50 * time.Second)
	r.iss.SetTokenDelay(500 * time.Millisecond)
	done := make(chan struct{})
	go func() {
		defer close(done)
		req, _ := http.NewRequest(http.MethodGet, r.srv.URL+"/who", nil)
		if resp, err := r.client.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	for range 400 { // the issuer has rotated the refresh token and is slow to answer
		if r.iss.Refreshes() == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	id := idOf(t, r)
	r.do(http.MethodPost, "/logout", "X-Mgr", "1")
	<-done
	if n := r.iss.LiveSessions(); n != 0 {
		t.Errorf("%d sessions at the issuer can still be refreshed", n)
	}
	if _, ok, _ := r.store.Get(t.Context(), id); ok {
		t.Error("the row is still there")
	}
}
