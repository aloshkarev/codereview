package server

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"gitlab.local/tools/codereview/internal/config"
	"gitlab.local/tools/codereview/internal/store"
	"gitlab.local/tools/codereview/internal/version"
)

// Config is the runtime listen and queue configuration. YAML overlay lives
// on config.Config.Server; cmd/crev maps that plus flags onto this value.
type Config struct {
	Addr           string
	SecretTokenEnv string
	Workers        int
	QueueSize      int
	ShutdownGrace  time.Duration
	JobTimeout     time.Duration
	// PruneInterval is how often PruneExpired runs in the background.
	// Zero means one hour. Tests set a short interval so age-based
	// deletion is observable without waiting for the production ticker.
	PruneInterval time.Duration
	// PruneTimeout caps GitLab-verified prune (hourly ticker and
	// close-triggered prune). Zero means 30 seconds. A slow GitLab
	// must not wedge a close worker until job_timeout.
	PruneTimeout time.Duration
	// MRStateLookup asks GitLab whether a stale-open merge request is
	// still open. Nil fails safe: finding rows are kept.
	MRStateLookup store.MRStateLookup
}

// Runner runs one merge-request review. Production is a thin adapter over
// app.Review; tests inject a fake so the server needs no LLM, GitLab or store.
type Runner func(ctx context.Context, project string, mrIID int) error

// Server is a long-lived GitLab webhook listener with a bounded worker pool.
type Server struct {
	cfg     Config
	runner  Runner
	log     *slog.Logger
	secret  []byte
	version string

	queue   chan job
	handler http.Handler
	httpSrv *http.Server

	jobParent  context.Context
	cancelJobs context.CancelFunc
	workers    sync.WaitGroup

	mu          sync.Mutex
	slots       map[mrKey]*mrSlot
	dedup       map[string]time.Time
	stopping    bool
	queueClosed bool

	store     *store.Store
	pruneStop chan struct{}
	pruneDone chan struct{}

	closeOnce sync.Once
	closeErr  error

	drainOnce sync.Once
	drainErr  error

	pruneStopped bool
	enqueueWait  *sync.Cond
	inFlight     map[mrKey]int
}

func New(cfg Config, appCfg *config.Config, runner Runner, log *slog.Logger) (*Server, error) {
	if err := validateRuntime(cfg); err != nil {
		return nil, err
	}
	envName := cfg.SecretTokenEnv
	if envName == "" {
		envName = config.DefaultServerSecretEnv
	}
	secret := os.Getenv(envName)
	if secret == "" {
		return nil, fmt.Errorf("server: %s is empty; refusing to start with an unauthenticated webhook", envName)
	}
	if log == nil {
		log = slog.Default()
	}
	if runner == nil {
		return nil, fmt.Errorf("server: nil runner")
	}
	jobParent, cancelJobs := context.WithCancel(context.Background())
	s := &Server{
		cfg:        cfg,
		runner:     runner,
		log:        log,
		secret:     []byte(secret),
		version:    version.String(),
		queue:      make(chan job, cfg.QueueSize),
		jobParent:  jobParent,
		cancelJobs: cancelJobs,
		slots:      make(map[mrKey]*mrSlot),
		dedup:      make(map[string]time.Time),
		pruneStop:  make(chan struct{}),
		pruneDone:  make(chan struct{}),
		inFlight:   make(map[mrKey]int),
	}
	s.enqueueWait = sync.NewCond(&s.mu)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.healthz)
	mux.HandleFunc("/webhook", s.handleWebhook)
	s.handler = mux

	if appCfg != nil && appCfg.Store.EnabledStore() {
		st, err := store.OpenConfig(appCfg.Store)
		if err != nil {
			cancelJobs()
			return nil, fmt.Errorf("server store: %w", err)
		}
		s.store = st
		s.store.SetLogger(log)
	}
	s.workers.Add(cfg.Workers)
	for i := 0; i < cfg.Workers; i++ {
		go s.worker()
	}
	go s.pruneLoop()
	return s, nil
}

func validateRuntime(cfg Config) error {
	if cfg.Workers <= 0 {
		return fmt.Errorf("server: workers must be positive")
	}
	if cfg.QueueSize <= 0 {
		return fmt.Errorf("server: queue size must be positive")
	}
	if cfg.ShutdownGrace <= 0 {
		return fmt.Errorf("server: shutdown grace must be positive")
	}
	if cfg.JobTimeout <= 0 {
		return fmt.Errorf("server: job timeout must be positive")
	}
	if _, _, err := net.SplitHostPort(cfg.Addr); err != nil {
		return fmt.Errorf("server: addr: %w", err)
	}
	return nil
}

func (s *Server) Handler() http.Handler {
	return s.handler
}

func (s *Server) pruneBudget() time.Duration {
	if s.cfg.PruneTimeout > 0 {
		return s.cfg.PruneTimeout
	}
	return 30 * time.Second
}

func (s *Server) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("server listen: %w", err)
	}
	s.httpSrv = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	errCh := make(chan error, 1)
	go func() {
		err := s.httpSrv.Serve(ln)
		if err != nil && err != http.ErrServerClosed {
			errCh <- err
			return
		}
		errCh <- nil
	}()
	select {
	case <-ctx.Done():
		return s.drain(s.cfg.ShutdownGrace)
	case err := <-errCh:
		_ = s.drain(s.cfg.ShutdownGrace)
		if err != nil {
			return fmt.Errorf("server serve: %w", err)
		}
		return nil
	}
}

func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		s.closeErr = s.closeResources(s.cfg.ShutdownGrace)
	})
	return s.closeErr
}

func (s *Server) closeResources(grace time.Duration) error {
	_ = s.drain(grace)
	s.stopPrune()
	s.cancelJobs()
	if s.HasInFlightJobs() {
		return nil
	}
	if s.store != nil {
		if err := s.store.Close(); err != nil {
			return err
		}
		s.store = nil
	}
	return nil
}

func (s *Server) drain(grace time.Duration) error {
	s.drainOnce.Do(func() {
		s.drainErr = s.doDrain(grace)
	})
	return s.drainErr
}

func (s *Server) doDrain(grace time.Duration) error {
	s.mu.Lock()
	s.stopping = true
	if s.enqueueWait != nil {
		s.enqueueWait.Broadcast()
	}
	s.mu.Unlock()
	if s.httpSrv != nil {
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.httpSrv.Shutdown(shCtx)
		cancel()
	}
	s.mu.Lock()
	if !s.queueClosed {
		close(s.queue)
		s.queueClosed = true
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		s.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-time.After(grace):
		s.log.Error("shutdown grace period exceeded; cancelling in-flight jobs")
		s.cancelJobs()
		select {
		case <-done:
			return nil
		case <-time.After(grace):
			s.mu.Lock()
			jobs := s.inFlightSnapshotLocked()
			s.mu.Unlock()
			if len(jobs) == 0 {
				s.log.Error("shutdown abandoned: worker ignored cancellation; leaving store open until process exit")
				return nil
			}
			for _, j := range jobs {
				s.log.Error("shutdown abandoned: job ignored cancellation; leaving store open until process exit",
					"project", j.project, "mr_iid", j.iid)
			}
			return nil
		}
	}
}

// HasInFlightJobs reports whether a worker is still inside execute.
// After an abandoned shutdown the store must stay open while this is true.
func (s *Server) HasInFlightJobs() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.inFlight) > 0
}

func (s *Server) stopPrune() {
	s.mu.Lock()
	if s.pruneStopped {
		s.mu.Unlock()
		return
	}
	s.pruneStopped = true
	close(s.pruneStop)
	s.mu.Unlock()
	<-s.pruneDone
}

func (s *Server) pruneLoop() {
	defer close(s.pruneDone)
	if s.store == nil {
		<-s.pruneStop
		return
	}
	interval := s.cfg.PruneInterval
	if interval <= 0 {
		interval = time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.pruneStop:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), s.pruneBudget())
			_, err := s.store.PruneExpiredVerified(ctx, s.cfg.MRStateLookup)
			cancel()
			if err != nil {
				s.log.Error("prune expired", "err", err)
			}
		}
	}
}
