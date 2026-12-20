package tenancyfeed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/rag"
)

const (
	maxBody     = 4 << 20
	httpTimeout = 10 * time.Second
)

type Swap func(ctx context.Context, tenants []config.TenantConfig) error

type Follower struct {
	cfg      config.Feed
	declared []config.TenantConfig
	swap     Swap
	client   *http.Client
	now      func() time.Time
	log      *slog.Logger
	lastGood time.Time
	applied  []string
}

type Option func(*Follower)

func WithClock(now func() time.Time) Option { return func(f *Follower) { f.now = now } }

func WithLogger(l *slog.Logger) Option { return func(f *Follower) { f.log = l } }

func New(cfg config.Feed, declared []config.TenantConfig, swap Swap, opts ...Option) *Follower {
	f := &Follower{cfg: cfg, declared: declared, swap: swap, client: &http.Client{Timeout: httpTimeout}, now: time.Now, log: slog.Default()}
	for _, o := range opts {
		o(f)
	}
	f.lastGood = f.now()
	return f
}

func (f *Follower) Run(ctx context.Context) {
	t := time.NewTicker(f.cfg.Every)
	defer t.Stop()
	for {
		f.Poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (f *Follower) Poll(ctx context.Context) {
	ids, err := f.fetch(ctx)
	switch {
	case err == nil:
		f.lastGood = f.now()
		f.apply(ctx, ids)
	case f.now().Sub(f.lastGood) > f.cfg.Stale:
		f.log.Warn("projects feed stale, dropping its tenants", "err", err)
		f.apply(ctx, nil)
	default:
		f.log.Warn("projects feed poll failed", "err", err)
	}
}

func (f *Follower) fetch(ctx context.Context) ([]string, error) {
	raw, err := os.ReadFile(f.cfg.TokenFile)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.cfg.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(raw)))
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("feed answered %d", resp.StatusCode)
	}
	var body struct {
		Projects map[string]json.RawMessage `json:"projects"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&body); err != nil {
		return nil, err
	}
	if body.Projects == nil {
		return nil, errors.New("feed body has no projects")
	}
	ids := make([]string, 0, len(body.Projects))
	for id := range body.Projects {
		ids = append(ids, id)
	}
	return ids, nil
}

func (f *Follower) apply(ctx context.Context, ids []string) {
	taken := map[string]bool{}
	for _, t := range f.declared {
		taken[t.Name] = true
	}
	for _, id := range f.cfg.Reserved {
		taken[id] = true
	}
	var feed []string
	for _, id := range ids {
		if !taken[id] && rag.TenantID(id).Valid() {
			feed = append(feed, id)
		}
	}
	slices.Sort(feed)
	if slices.Equal(feed, f.applied) {
		return
	}
	all := slices.Clone(f.declared)
	for _, id := range feed {
		all = append(all, config.TenantConfig{Name: id, Groups: slices.Clone(f.cfg.Groups)})
	}
	if err := f.swap(ctx, all); err != nil {
		f.log.Warn("projects feed swap failed", "err", err)
		return
	}
	f.applied = feed
}
