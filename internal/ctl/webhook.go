package ctl

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// WebhookPath is the HTTP endpoint for incoming GitHub webhook deliveries.
	WebhookPath = "/webhook"
	// WebhookHealthPath is the local liveness endpoint for tunnel health checks.
	WebhookHealthPath = "/healthz"

	// DefaultWebhookMaxBodyBytes caps incoming webhook request bodies at 1 MiB.
	DefaultWebhookMaxBodyBytes int64 = 1 << 20
	// DefaultWebhookDeliveryTTL controls how long X-GitHub-Delivery IDs are retained in memory.
	DefaultWebhookDeliveryTTL = 1 * time.Hour
	// DefaultWebhookMaxDeliveries bounds in-memory X-GitHub-Delivery cache growth.
	DefaultWebhookMaxDeliveries = 10000
	// DefaultWebhookMaxInFlight caps concurrent /webhook HTTP requests.
	DefaultWebhookMaxInFlight = 32
	// DefaultWebhookDispatchTimeout bounds each spawned sidecar dispatch so a wedged
	// subprocess cannot hold its Debouncer lane indefinitely.
	DefaultWebhookDispatchTimeout = 15 * time.Minute
	// defaultWebhookMinMaxWait is the floor for DebouncerConfig.MaxWait when Window > 0.
	defaultWebhookMinMaxWait = 30 * time.Second

	maxWebhookSecretBytes = 4096
)

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

type prefixWriter struct {
	mu     sync.Mutex
	w      io.Writer
	prefix []byte
	atBOL  bool
}

func newPrefixWriter(w io.Writer, prefix string) *prefixWriter {
	return &prefixWriter{
		w:      w,
		prefix: []byte(prefix),
		atBOL:  true,
	}
}

func (p *prefixWriter) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	total := 0
	for len(data) > 0 {
		if p.atBOL {
			if _, err := p.w.Write(p.prefix); err != nil {
				return total, err
			}
			p.atBOL = false
		}
		idx := strings.IndexByte(string(data), '\n')
		if idx < 0 {
			n, err := p.w.Write(data)
			total += n
			return total, err
		}
		n, err := p.w.Write(data[:idx+1])
		total += n
		if err != nil {
			return total, err
		}
		p.atBOL = true
		data = data[idx+1:]
	}
	return total, nil
}

// ReadWebhookSecretFile loads an owner-private, non-symlink webhook shared secret file
// (regular file, owned by current UID, mode 0600 or 0400, <= 4 KiB).
func ReadWebhookSecretFile(path string) ([]byte, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("webhook secret_path is required")
	}
	if strings.HasPrefix(path, "~/") {
		return nil, fmt.Errorf("webhook secret_path %q contains unexpanded '~/' prefix", path)
	}
	raw, err := readNoFollowOwnerFile(path, maxWebhookSecretBytes, 0o077, true)
	if err != nil {
		return nil, fmt.Errorf("webhook secret: %w", err)
	}
	secret := strings.TrimSpace(string(raw))
	if secret == "" {
		return nil, fmt.Errorf("webhook secret file %q is empty", path)
	}
	return []byte(secret), nil
}

// parseWebhookSignature validates the X-Hub-Signature-256 header syntax
// ("sha256=" followed by 64 hex chars) and returns the decoded 32-byte digest.
func parseWebhookSignature(signatureHeader string) ([]byte, bool) {
	const prefix = "sha256="
	if !strings.HasPrefix(signatureHeader, prefix) {
		return nil, false
	}
	sigHex := signatureHeader[len(prefix):]
	if len(sigHex) != sha256.Size*2 {
		return nil, false
	}
	sigBytes, err := hex.DecodeString(sigHex)
	if err != nil || len(sigBytes) != sha256.Size {
		return nil, false
	}
	return sigBytes, true
}

// VerifyWebhookSignature performs constant-time HMAC-SHA256 verification of the
// GitHub X-Hub-Signature-256 header ("sha256=<hex>") against body.
func VerifyWebhookSignature(secret, body []byte, signatureHeader string) bool {
	if len(secret) == 0 {
		return false
	}
	sigBytes, ok := parseWebhookSignature(signatureHeader)
	if !ok {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(body)
	expected := mac.Sum(nil)
	return hmac.Equal(expected, sigBytes)
}

// RouteWebhookEvent maps a GitHub webhook (X-GitHub-Event, action) envelope pair
// to the canonical sidecar roles that should be poked. It never inspects untrusted
// payload fields beyond the event type and action.
func RouteWebhookEvent(event, action string) []string {
	ev := strings.ToLower(strings.TrimSpace(event))
	act := strings.ToLower(strings.TrimSpace(action))

	switch ev {
	case "issues":
		switch act {
		case "labeled", "unlabeled", "opened", "reopened", "closed", "edited":
			return []string{RoleIssueWorker, RoleNeedsHuman}
		}
	case "issue_comment":
		switch act {
		case "created", "edited":
			return []string{RolePRWatcher, RolePRReviewer, RoleNeedsHuman}
		}
	case "pull_request":
		switch act {
		case "opened", "reopened", "synchronize", "ready_for_review", "labeled", "unlabeled", "closed", "edited", "converted_to_draft":
			return []string{RolePRWatcher, RolePRReviewer, RoleIssueWorker}
		}
	case "pull_request_review":
		switch act {
		case "submitted", "edited", "dismissed":
			return []string{RolePRWatcher, RolePRReviewer}
		}
	case "pull_request_review_comment":
		switch act {
		case "created", "edited":
			return []string{RolePRWatcher, RolePRReviewer}
		}
	case "check_run", "check_suite":
		if act == "completed" {
			return []string{RolePRWatcher}
		}
	case "status":
		// GitHub status events carry no action field.
		return []string{RolePRWatcher}
	}
	return nil
}

type webhookEnvelope struct {
	Action     string `json:"action"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

type deliveryDeduper struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	seen       map[string]time.Time
}

func newDeliveryDeduper(ttl time.Duration, maxEntries int) *deliveryDeduper {
	if ttl <= 0 {
		ttl = DefaultWebhookDeliveryTTL
	}
	if maxEntries <= 0 {
		maxEntries = DefaultWebhookMaxDeliveries
	}
	return &deliveryDeduper{
		ttl:        ttl,
		maxEntries: maxEntries,
		seen:       make(map[string]time.Time),
	}
}

// SeenOrAdd reports whether id was already seen within ttl; if not, it records id.
func (d *deliveryDeduper) SeenOrAdd(id string, now time.Time) bool {
	if id == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	if ts, ok := d.seen[id]; ok {
		if now.Sub(ts) < d.ttl {
			return true
		}
		delete(d.seen, id)
	}

	if len(d.seen) >= d.maxEntries {
		for k, ts := range d.seen {
			if now.Sub(ts) >= d.ttl {
				delete(d.seen, k)
			}
		}
		// If still at capacity after TTL sweep, evict the oldest entry.
		if len(d.seen) >= d.maxEntries {
			var oldestKey string
			var oldestTime time.Time
			first := true
			for k, ts := range d.seen {
				if first || ts.Before(oldestTime) {
					oldestKey = k
					oldestTime = ts
					first = false
				}
			}
			if !first {
				delete(d.seen, oldestKey)
			}
		}
	}

	d.seen[id] = now
	return false
}

// Delete removes id from the cache (used when dispatch cannot be accepted during shutdown).
func (d *deliveryDeduper) Delete(id string) {
	if id == "" {
		return
	}
	d.mu.Lock()
	delete(d.seen, id)
	d.mu.Unlock()
}

// WebhookServerOptions configures NewWebhookServer.
type WebhookServerOptions struct {
	Config          ResolvedWebhookConfig
	Secret          []byte
	Projects        []*ResolvedProject
	SidecarsDir     string
	MaxBodyBytes    int64
	MaxInFlight     int
	DispatchTimeout time.Duration
	DeliveryTTL     time.Duration
	MaxDeliveries   int
	Launch          LaunchFunc
	ResolveRepoSlug func(ctx context.Context, p *ResolvedProject) (string, string, error)
	Clock           DebounceClock
	Now             func() time.Time
	Stdout          io.Writer
	Stderr          io.Writer
}

// WebhookServer is an optional, poke-only HTTP adapter that verifies GitHub
// webhook signatures, deduplicates deliveries, parses only the routing envelope,
// and triggers coalesced per-(project, role) sidecar runs via Debouncer.
type WebhookServer struct {
	cfg             ResolvedWebhookConfig
	secret          []byte
	sidecarsDir     string
	maxBodyBytes    int64
	inFlightSem     chan struct{}
	dispatchTimeout time.Duration
	launch          LaunchFunc
	now             func() time.Time
	stdout          io.Writer
	stderr          io.Writer
	repoRoutes      map[string][]*ResolvedProject
	projectsByName  map[string]*ResolvedProject
	deduper         *deliveryDeduper
	debouncer       *Debouncer
	handler         http.Handler
}

// NewWebhookServer constructs a validated WebhookServer ready to serve HTTP requests.
func NewWebhookServer(ctx context.Context, opts WebhookServerOptions) (*WebhookServer, error) {
	listenAddr, err := ValidateWebhookListenAddr(opts.Config.ListenAddr)
	if err != nil {
		return nil, err
	}
	if opts.Config.DebounceSeconds < 0 {
		return nil, fmt.Errorf("webhook debounce_seconds=%d must be >= 0", opts.Config.DebounceSeconds)
	}
	cfg := opts.Config
	cfg.ListenAddr = listenAddr

	secret := opts.Secret
	if len(secret) == 0 {
		secret, err = ReadWebhookSecretFile(cfg.SecretPath)
		if err != nil {
			return nil, err
		}
	}
	secretCopy := append([]byte(nil), secret...)

	sidecarsDir := strings.TrimSpace(opts.SidecarsDir)
	if sidecarsDir == "" {
		return nil, errors.New("sidecars directory is required")
	}

	maxBodyBytes := opts.MaxBodyBytes
	if maxBodyBytes <= 0 {
		maxBodyBytes = DefaultWebhookMaxBodyBytes
	}
	maxInFlight := opts.MaxInFlight
	if maxInFlight <= 0 {
		maxInFlight = DefaultWebhookMaxInFlight
	}
	dispatchTimeout := opts.DispatchTimeout
	if dispatchTimeout <= 0 {
		dispatchTimeout = DefaultWebhookDispatchTimeout
	}
	launch := opts.Launch
	if launch == nil {
		launch = RunSubprocess
	}
	resolveSlug := opts.ResolveRepoSlug
	if resolveSlug == nil {
		resolveSlug = resolveProjectGitHubSlug
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	var stdout io.Writer = io.Discard
	if opts.Stdout != nil {
		stdout = &syncWriter{w: opts.Stdout}
	}
	var stderr io.Writer = io.Discard
	if opts.Stderr != nil {
		stderr = &syncWriter{w: opts.Stderr}
	}

	repoRoutes := make(map[string][]*ResolvedProject)
	projectsByName := make(map[string]*ResolvedProject, len(opts.Projects))
	for _, p := range opts.Projects {
		if p == nil {
			continue
		}
		owner, repo, slugErr := resolveSlug(ctx, p)
		if slugErr != nil {
			fmt.Fprintf(stderr, "webhook: warn: skipping project %q (could not resolve GitHub repo slug: %v)\n", p.Name, slugErr)
			continue
		}
		key := strings.ToLower(owner + "/" + repo)
		repoRoutes[key] = append(repoRoutes[key], p)
		projectsByName[p.Name] = p
	}

	s := &WebhookServer{
		cfg:             cfg,
		secret:          secretCopy,
		sidecarsDir:     sidecarsDir,
		maxBodyBytes:    maxBodyBytes,
		inFlightSem:     make(chan struct{}, maxInFlight),
		dispatchTimeout: dispatchTimeout,
		launch:          launch,
		now:             nowFn,
		stdout:          stdout,
		stderr:          stderr,
		repoRoutes:      repoRoutes,
		projectsByName:  projectsByName,
		deduper:         newDeliveryDeduper(opts.DeliveryTTL, opts.MaxDeliveries),
	}

	window := time.Duration(cfg.DebounceSeconds) * time.Second
	var maxWait time.Duration
	if window > 0 {
		maxWait = defaultWebhookMinMaxWait
		if six := 6 * window; six > maxWait {
			maxWait = six
		}
	}
	debouncer, err := NewDebouncer(ctx, DebouncerConfig{
		Window:   window,
		MaxWait:  maxWait,
		Dispatch: s.dispatchTarget,
		OnError: func(key DebounceKey, derr error) {
			fmt.Fprintf(s.stderr, "webhook: dispatch %s/%s failed: %v\n", key.Project, key.Role, derr)
		},
		Clock: opts.Clock,
	})
	if err != nil {
		return nil, err
	}
	s.debouncer = debouncer

	mux := http.NewServeMux()
	mux.HandleFunc(WebhookPath, s.handleWebhook)
	mux.HandleFunc(WebhookHealthPath, s.handleHealth)
	s.handler = mux

	return s, nil
}

// Handler returns the HTTP handler for the webhook server.
func (s *WebhookServer) Handler() http.Handler {
	return s.handler
}

// Close stops all pending debounce timers and waits for in-flight dispatches to complete.
func (s *WebhookServer) Close() {
	if s != nil && s.debouncer != nil {
		s.debouncer.Close()
	}
}

// Serve binds s.cfg.ListenAddr and serves webhook requests until ctx is canceled.
func (s *WebhookServer) Serve(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("webhook listen %s: %w", s.cfg.ListenAddr, err)
	}
	return s.ServeListener(ctx, ln)
}

// ServeListener serves webhook requests on ln until ctx is canceled, then drains
// HTTP connections and in-flight debounced dispatches.
func (s *WebhookServer) ServeListener(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	fmt.Fprintf(s.stdout, "webhook: listening on http://%s%s (projects=%d, debounce=%ds)\n",
		ln.Addr().String(), WebhookPath, len(s.projectsByName), s.cfg.DebounceSeconds)

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		s.Close()
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			_ = srv.Close()
		}
		err := <-errCh
		s.Close()
		return err
	}
}

func (s *WebhookServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = io.WriteString(w, `{"status":"ok"}`+"\n")
	}
}

func (s *WebhookServer) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	select {
	case s.inFlightSem <- struct{}{}:
		defer func() { <-s.inFlightSem }()
	default:
		http.Error(w, "too many concurrent webhook requests", http.StatusTooManyRequests)
		return
	}

	// Fast-fail missing or syntactically invalid signatures before buffering the body.
	sig := strings.TrimSpace(r.Header.Get("X-Hub-Signature-256"))
	if _, ok := parseWebhookSignature(sig); !ok {
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}

	limitedBody := http.MaxBytesReader(w, r.Body, s.maxBodyBytes)
	body, err := io.ReadAll(limitedBody)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}

	if !VerifyWebhookSignature(s.secret, body, sig) {
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}

	event := strings.TrimSpace(r.Header.Get("X-GitHub-Event"))
	if event == "" {
		http.Error(w, "missing X-GitHub-Event header", http.StatusBadRequest)
		return
	}

	// Only record X-GitHub-Delivery after signature verification succeeds so
	// unauthenticated requests cannot poison the deduplication cache.
	deliveryID := strings.TrimSpace(r.Header.Get("X-GitHub-Delivery"))
	if deliveryID != "" && s.deduper.SeenOrAdd(deliveryID, s.now()) {
		fmt.Fprintln(s.stdout, "webhook: delivery duplicate")
		writeAccepted(w, "duplicate")
		return
	}

	if strings.EqualFold(event, "ping") {
		writeAccepted(w, "pong")
		return
	}

	var env webhookEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		s.deduper.Delete(deliveryID)
		http.Error(w, "invalid JSON payload", http.StatusBadRequest)
		return
	}

	roles := RouteWebhookEvent(event, env.Action)
	repoKey := strings.ToLower(strings.TrimSpace(env.Repository.FullName))
	triggered := 0
	if len(roles) > 0 && repoKey != "" {
		for _, proj := range s.repoRoutes[repoKey] {
			for _, role := range roles {
				rc, rcErr := proj.roleConfig(role)
				if rcErr != nil || !rc.Enabled {
					continue
				}
				if !s.debouncer.Trigger(DebounceKey{
					Project: proj.Name,
					Role:    role,
				}) {
					s.deduper.Delete(deliveryID)
					http.Error(w, "server shutting down", http.StatusServiceUnavailable)
					return
				}
				triggered++
			}
		}
	}
	if triggered == 0 {
		fmt.Fprintln(s.stdout, "webhook: delivery ignored")
	}

	writeAccepted(w, "accepted")
}

func writeAccepted(w http.ResponseWriter, status string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_, _ = fmt.Fprintf(w, "{\"status\":%q}\n", status)
}

func (s *WebhookServer) dispatchTarget(ctx context.Context, key DebounceKey) error {
	proj, ok := s.projectsByName[key.Project]
	if !ok {
		return fmt.Errorf("unknown project %q", key.Project)
	}
	rc, err := proj.roleConfig(key.Role)
	if err != nil {
		return err
	}
	if !rc.Enabled {
		return nil
	}

	// Probe the per-role non-blocking run lock before spawning the sidecar binary.
	// If another process (e.g., cron sidecar) currently holds the lock, return
	// ErrLockBusy so Debouncer schedules one follow-up run instead of dropping the poke.
	// There is a narrow TOCTOU window between releasing this probe and the child
	// acquiring its own lock; an intervening cron run causes the child to exit 0
	// harmlessly, which is acceptable given idempotent handlers and cron fallback.
	lockDir := filepath.Join(proj.RepoDir, proj.StateDir)
	if err := WithRoleRunLock(lockDir, key.Role, func() error { return nil }); err != nil {
		return err
	}

	binPath, err := SidecarBinaryPath(s.sidecarsDir, proj.Name, key.Role)
	if err != nil {
		return err
	}
	cmdArgs, err := RoleHandlerCommand(proj, key.Role, binPath)
	if err != nil {
		return err
	}
	fmt.Fprintf(s.stdout, "webhook: dispatch %s/%s\n", key.Project, key.Role)
	prefix := fmt.Sprintf("[%s/%s] ", key.Project, key.Role)
	dispatchCtx, cancel := context.WithTimeout(ctx, s.dispatchTimeout)
	defer cancel()
	return s.launch(dispatchCtx, proj.RepoDir, cmdArgs, newPrefixWriter(s.stdout, prefix), newPrefixWriter(s.stderr, prefix))
}
