package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/szymonrychu/any-rag/internal/access"
	"github.com/szymonrychu/any-rag/internal/config"
	"github.com/szymonrychu/any-rag/internal/embed"
	"github.com/szymonrychu/any-rag/internal/embed/local"
	"github.com/szymonrychu/any-rag/internal/metrics"
	"github.com/szymonrychu/any-rag/internal/migrations"
	"github.com/szymonrychu/any-rag/internal/models"
	"github.com/szymonrychu/any-rag/internal/oidcsession"
	"github.com/szymonrychu/any-rag/internal/queue"
	"github.com/szymonrychu/any-rag/internal/rag"
	"github.com/szymonrychu/any-rag/internal/store"
	"github.com/szymonrychu/any-rag/internal/store/postgres"
	"github.com/szymonrychu/any-rag/internal/store/sqlite"
)

// Engine is the local rag.Service: the store, the embedders by space, the
// access rules and the queue worker that embeds and restamps.
type Engine struct {
	st        store.Store
	rules     *access.Set
	embedders *embed.Registry
	spaces    map[rag.SpaceID]gated
	byName    map[string]rag.SpaceID
	principal rag.Principal
	worker    *queue.Worker
	retention time.Duration
	metrics   *metrics.Metrics
	spoolDir  string
	sleep     func(context.Context, time.Duration) error // between probes of a failing embedder
	fields    []rag.MetaField
	cfg       *config.Config
	mu        sync.Mutex
	known     map[rag.TenantID]bool
	suspects  map[string]map[string]bool // chunk hashes of the last failed request per tenant/collection
	slotsMu   sync.Mutex
	slots     map[string]chan struct{} // searches in flight per subject
}

var _ rag.Service = (*Engine)(nil)

// Option customises New.
type Option func(*options)

type options struct {
	local     func(config.Embedder) (embed.Embedder, error)
	wrapStore func(store.Store) store.Store
	metrics   *metrics.Metrics
	noRecon   bool
	spoolDir  string
	sleep     func(context.Context, time.Duration) error
}

// WithoutReconcile skips creating the configured collections and the startup
// job enqueue and sweep, so admin import and export see the store as it is: a
// fresh store opened with it is empty.
func WithoutReconcile() Option {
	return func(o *options) { o.noRecon = true }
}

// WithSpoolDir sets where AdminExport spools table data before writing the
// archive (default os.TempDir); pick a directory with room for the whole
// uncompressed database, e.g. the directory of the output file.
func WithSpoolDir(dir string) Option {
	return func(o *options) { o.spoolDir = dir }
}

// WithMetrics records job, embedder and search metrics in m (serve only).
func WithMetrics(m *metrics.Metrics) Option {
	return func(o *options) { o.metrics = m }
}

// WithLocalFactory replaces how kind local embedders are built (tests use a stub).
func WithLocalFactory(f func(config.Embedder) (embed.Embedder, error)) Option {
	return func(o *options) { o.local = f }
}

// probeSleep waits d between probes of a failing embedder.
func probeSleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func resolveLocal(rules *access.Set, cfg *config.Config) rag.Principal {
	p := access.LocalPrincipal(cfg.Local.Principal, rag.TenantID(cfg.Tenancy.DefaultTenant))
	return rules.For(p.TenantID).Resolve(p)
}

// ResolveLocalPrincipal is the principal New gives local commands, computed
// from config alone: no store is opened, migrated or created.
func ResolveLocalPrincipal(cfg *config.Config) (rag.Principal, error) {
	rules, err := access.NewSet(cfg.Access, cfg.Tenancy.Tenants)
	if err != nil {
		return rag.Principal{}, fmt.Errorf("%w: %w", config.ErrInvalid, err)
	}
	return resolveLocal(rules, cfg), nil
}

// New builds the engine from validated config: access rules, the local
// principal (access.LocalPrincipal, the only source of AllGroups, resolved
// against the admin groups), every configured embedder (kind local through
// local.New on the models.cache_dir cache) and the store, with every
// embedder's space registered. It then reconciles the configured collections
// of the default tenant (creating missing ones and re-embedding those whose
// embedder changed space) and enqueues restamp_acl when the rules hash
// changed, and an embed job for every collection holding pending documents
// (a write whose enqueue was lost to a crash). Config problems wrap
// config.ErrInvalid.
func New(ctx context.Context, cfg *config.Config, opts ...Option) (*Engine, error) {
	o := options{local: local.Factory(models.NewManager(cfg.Models.CacheDir)), sleep: probeSleep}
	for _, f := range opts {
		f(&o)
	}
	rules, err := access.NewSet(cfg.Access, cfg.Tenancy.Tenants)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", config.ErrInvalid, err)
	}
	reg, err := embed.NewRegistry(cfg.Embedders, embed.WithLocal(o.local))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", config.ErrInvalid, err)
	}
	st, err := openStore(ctx, cfg.Database)
	if err != nil {
		return nil, err
	}
	if o.wrapStore != nil {
		st = o.wrapStore(st)
	}
	e := &Engine{st: st, rules: rules, embedders: reg, spaces: map[rag.SpaceID]gated{}, suspects: map[string]map[string]bool{}, slots: map[string]chan struct{}{}, byName: map[string]rag.SpaceID{},
		principal: resolveLocal(rules, cfg),
		retention: cfg.Sync.TombstoneRetention, metrics: o.metrics, spoolDir: o.spoolDir, sleep: o.sleep, fields: metaFields(cfg.Meta), cfg: cfg, known: map[rag.TenantID]bool{}}
	handlers := map[rag.JobKind]queue.Handler{
		rag.JobEmbedDocument:     e.embedHandler,
		rag.JobReembedCollection: e.embedHandler,
		rag.JobRestampACL:        RestampHandler(st, rules),
		rag.JobGCTombstones:      e.gcHandler,
	}
	for kind, h := range handlers {
		handlers[kind] = e.timed(kind, h)
	}
	e.worker = &queue.Worker{Backend: st, Name: "engine", Lease: cfg.Queue.Lease, Handlers: handlers}
	e.metrics.TrackJobs(func(ctx context.Context) ([]metrics.JobCount, error) {
		cs, err := st.JobCounts(ctx)
		out := make([]metrics.JobCount, len(cs))
		for i, c := range cs {
			out[i] = metrics.JobCount{Kind: string(c.Kind), Status: string(c.Status), N: c.N}
		}
		return out, err
	})
	if err := e.start(ctx, cfg, o.noRecon); err != nil {
		_ = st.Close()
		return nil, err
	}
	return e, nil
}

func openStore(ctx context.Context, db config.Database) (store.Store, error) {
	if db.Driver == "postgres" {
		return postgres.Open(ctx, db.URL, db.MaxConnections, db.AcquireTimeout)
	}
	path, _, _ := strings.Cut(strings.TrimPrefix(db.URL, "file:"), "?")
	if dir := path[:strings.LastIndexAny(path, `/\`)+1]; dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	return sqlite.Open(ctx, path)
}

// Migrate opens the database of db (which applies every pending migration),
// closes it and returns the schema version now applied. It builds no engine,
// so it needs no embedder.
func Migrate(ctx context.Context, db config.Database) (int64, error) {
	st, err := openStore(ctx, db)
	if err != nil {
		return 0, err
	}
	if err := st.Close(); err != nil {
		return 0, err
	}
	return migrations.Latest(migrations.Driver(db.Driver))
}

func (e *Engine) start(ctx context.Context, cfg *config.Config, noReconcile bool) error {
	for name := range cfg.Embedders {
		emb, _ := e.embedders.Get(name)
		id, err := e.st.RegisterSpace(ctx, emb.Space(), emb.MaxTokens())
		if err != nil {
			return err
		}
		e.spaces[id], e.byName[name] = gated{e.measured(name, emb), &sync.RWMutex{}}, id
	}
	if noReconcile {
		return nil
	}
	tenants := []rag.TenantID{e.principal.TenantID}
	for _, t := range cfg.Tenancy.Tenants {
		if id := rag.TenantID(t.Name); !slices.Contains(tenants, id) {
			tenants = append(tenants, id)
		}
	}
	for _, t := range tenants {
		if err := e.prepareTenant(ctx, t); err != nil {
			return err
		}
	}
	if err := e.enqueueGC(ctx); err != nil {
		return err
	}
	return e.sweepPending(ctx)
}

func (e *Engine) prepareTenant(ctx context.Context, t rag.TenantID) error {
	if err := e.reconcileCollections(ctx, e.cfg, system(t)); err != nil {
		return err
	}
	if _, _, err := EnqueueRestamp(ctx, e.st, e.rules.For(t), system(t)); err != nil {
		return err
	}
	e.mu.Lock()
	e.known[t] = true
	e.mu.Unlock()
	return nil
}

// EnqueueStale re-checks every prepared tenant for documents stamped with
// other rules than this engine's. A rolling update can leave the restamp job
// this engine queued to the old pod's worker, which completes it as a no-op;
// the check queues it again until the documents carry this engine's hash.
func (e *Engine) EnqueueStale(ctx context.Context) error {
	e.mu.Lock()
	tenants := make([]rag.TenantID, 0, len(e.known))
	for t := range e.known {
		tenants = append(tenants, t)
	}
	e.mu.Unlock()
	var errs []error
	for _, t := range tenants {
		if _, _, err := EnqueueRestamp(ctx, e.st, e.rules.For(t), system(t)); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (e *Engine) SetTenants(ctx context.Context, tenants []config.TenantConfig) error {
	for _, t := range tenants {
		id := rag.TenantID(t.Name)
		e.mu.Lock()
		done := e.known[id]
		e.mu.Unlock()
		if done {
			continue
		}
		if err := e.prepareTenant(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) reconcileCollections(ctx context.Context, cfg *config.Config, sys rag.Principal) error {
	if err := e.st.EnsureTenant(ctx, sys.TenantID); err != nil {
		return err
	}
	cols, err := e.st.ListCollections(ctx, sys)
	if err != nil {
		return err
	}
	have := map[string]rag.Collection{}
	for _, c := range cols {
		have[c.Name] = c
	}
	for _, c := range cfg.Collections {
		space := e.byName[c.Embedder]
		cur, ok := have[c.Name]
		switch {
		case !ok:
			_, err = e.st.CreateCollection(ctx, sys, rag.CollectionSpec{Name: c.Name, Embedder: c.Embedder, FTSLanguage: c.FTSLanguage}, space)
		case cur.SpaceID != space:
			err = e.reembed(ctx, sys, c.Name, space)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// sweepPending queues an embed job for every collection, of any tenant, with
// pending documents, so a version saved before a crash lost its enqueue is
// still embedded.
func (e *Engine) sweepPending(ctx context.Context) error {
	cols, err := e.st.PendingCollections(ctx)
	if err != nil {
		return err
	}
	for _, c := range cols {
		if _, err := e.enqueueEmbed(ctx, system(c.TenantID), rag.JobEmbedDocument, c.Name); err != nil {
			return err
		}
	}
	return nil
}

// reembed moves a collection to another space and queues its re-embedding;
// until it completes, its documents are pending (lexical search still works).
func (e *Engine) reembed(ctx context.Context, p rag.Principal, name string, space rag.SpaceID) error {
	if err := e.st.SetCollectionSpace(ctx, p, name, space); err != nil {
		return err
	}
	_, err := e.enqueueEmbed(ctx, p, rag.JobReembedCollection, name)
	return err
}

// system is the worker identity for a tenant.
// system is the engine's own principal. Its empty subject marks the jobs it
// enqueues as system jobs, which no submitter sees as its own.
func system(t rag.TenantID) rag.Principal {
	return rag.Principal{TenantID: t, Admin: true}
}

// embedPayload names the collection; Nonce differs per enqueue so one that
// coalesces into a running job replaces its payload, which makes the queue
// run the job again on completion (a write after its last check is not lost).
type embedPayload struct {
	Collection string `json:"collection"`
	Nonce      string `json:"nonce"`
}

// enqueueEmbed queues embedding of a collection's missing chunk hashes,
// deduplicated per collection: a burst of ingests coalesces into one job.
func (e *Engine) enqueueEmbed(ctx context.Context, p rag.Principal, kind rag.JobKind, collection string) (rag.JobID, error) {
	nonce, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	pl, err := json.Marshal(embedPayload{Collection: collection, Nonce: nonce.String()})
	if err != nil {
		return "", err
	}
	return e.st.EnqueueJob(ctx, p, queue.Enqueue{Kind: kind, Collection: collection, Payload: pl, DedupKey: collection})
}

// waitPoll is how often wait re-checks a job scheduled to retry later.
const waitPoll = 250 * time.Millisecond

// wait runs due jobs inline (the same worker code as service mode) until job
// id is finished, polling while a retry is scheduled for later.
func (e *Engine) wait(ctx context.Context, p rag.Principal, id rag.JobID) error {
	for {
		if err := e.Drain(ctx); err != nil {
			return err
		}
		j, err := e.st.GetJob(ctx, p, id)
		if err != nil {
			return err
		}
		switch j.Status {
		case rag.JobDone:
			return nil
		case rag.JobFailed, rag.JobDead:
			return fmt.Errorf("job %s %s: %s", id, j.Status, j.LastError)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(waitPoll):
		}
	}
}

// LocalPrincipal is the identity of local, unauthenticated commands.
func (e *Engine) LocalPrincipal() rag.Principal { return e.principal }

// Resolve sets Admin on a principal from another source (a verified token)
// from access.admins.
func (e *Engine) Resolve(p rag.Principal) rag.Principal { return e.rules.For(p.TenantID).Resolve(p) }

// Close releases the store.
func (e *Engine) Close() error { return e.st.Close() }

// Sessions is the store of the web UI's browser sessions, for the web login:
// internal/web must not import the store.
func (e *Engine) Sessions() oidcsession.Store { return e.st.Sessions() }

// Drain runs every due job inline with the service-mode worker code: local
// blocking mode calls it so queued work (a re-embed after a model change, a
// restamp) finishes before the command returns.
func (e *Engine) Drain(ctx context.Context) error { return e.worker.Drain(ctx) }

// Run is the service-mode worker: n loops that reap, drain and wait for a
// wake-up until ctx is done.
// It also queues the tombstone GC every gcEvery and the stale-ACL check every
// restampEvery.
func (e *Engine) Run(ctx context.Context, n int) error {
	go func() {
		gc := time.NewTicker(gcEvery)
		defer gc.Stop()
		restamp := time.NewTicker(restampEvery)
		defer restamp.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-gc.C:
				if err := e.enqueueGC(ctx); err != nil && ctx.Err() == nil {
					slog.Warn("queue tombstone gc", "error", err)
				}
			case <-restamp.C:
				if err := e.EnqueueStale(ctx); err != nil && ctx.Err() == nil {
					slog.Warn("queue acl restamp", "error", err)
				}
			}
		}
	}()
	return e.worker.Run(ctx, n)
}
