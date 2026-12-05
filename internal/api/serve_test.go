package api_test

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/szymonrychu/any-rag/internal/api"
	"github.com/szymonrychu/any-rag/internal/rag"
)

// blockingService holds Search until release is closed.
type blockingService struct {
	rag.Service
	started chan struct{}
	release chan struct{}
}

func (b blockingService) Search(context.Context, rag.Principal, rag.SearchRequest) ([]rag.SearchHit, error) {
	close(b.started)
	<-b.release
	return nil, nil
}

func TestGracefulShutdownFinishesInFlightRequestsAndFailsReadiness(t *testing.T) {
	svc := blockingService{started: make(chan struct{}), release: make(chan struct{})}
	srv := api.New(api.Options{Service: svc, Auth: api.Local(rag.Principal{}), Grace: 10 * time.Second})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, ln) }()
	base := "http://" + ln.Addr().String()

	if code, body := do(t, "GET", base+"/readyz", "", nil); code != http.StatusOK {
		t.Fatalf("readyz = %d %s, want 200", code, body)
	}
	type result struct {
		code int
		body []byte
	}
	inflight := make(chan result, 1)
	go func() {
		code, body := do(t, "POST", base+"/api/v1/search", "application/json", stringsReader(`{"query":"q"}`))
		inflight <- result{code, body}
	}()
	<-svc.started
	cancel()
	select {
	case err := <-served:
		t.Fatalf("Serve returned %v while a request was in flight", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(svc.release)
	if r := <-inflight; r.code != http.StatusOK {
		t.Fatalf("in-flight request = %d %s, want 200", r.code, r.body)
	}
	if err := <-served; err != nil {
		t.Fatalf("Serve = %v, want nil after a clean shutdown", err)
	}
	if c, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second); err == nil {
		_ = c.Close()
		t.Fatal("listener still accepting after shutdown")
	}
}
