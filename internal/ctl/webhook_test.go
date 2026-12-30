package ctl

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func signWebhookBody(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestReadWebhookSecretFile(t *testing.T) {
	dir := t.TempDir()

	// Valid 0600 file with trailing newline.
	sec600 := filepath.Join(dir, "secret600")
	if err := os.WriteFile(sec600, []byte("top-secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadWebhookSecretFile(sec600)
	if err != nil {
		t.Fatalf("ReadWebhookSecretFile(0600) error = %v", err)
	}
	if string(got) != "top-secret-value" {
		t.Fatalf("ReadWebhookSecretFile(0600) = %q, want %q", string(got), "top-secret-value")
	}

	// Valid 0400 file.
	sec400 := filepath.Join(dir, "secret400")
	if err := os.WriteFile(sec400, []byte("readonly-secret\r\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	got, err = ReadWebhookSecretFile(sec400)
	if err != nil {
		t.Fatalf("ReadWebhookSecretFile(0400) error = %v", err)
	}
	if string(got) != "readonly-secret" {
		t.Fatalf("ReadWebhookSecretFile(0400) = %q, want %q", string(got), "readonly-secret")
	}

	// Reject insecure permissions (0640 / 0644).
	sec644 := filepath.Join(dir, "secret644")
	if err := os.WriteFile(sec644, []byte("bad-perms"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadWebhookSecretFile(sec644); err == nil {
		t.Fatalf("expected error for 0644 secret file")
	}

	// Reject symlink (O_NOFOLLOW).
	sym := filepath.Join(dir, "secret.link")
	if err := os.Symlink(sec600, sym); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadWebhookSecretFile(sym); err == nil {
		t.Fatalf("expected error for symlink secret file")
	}

	// Reject directory (non-regular).
	if _, err := ReadWebhookSecretFile(dir); err == nil {
		t.Fatalf("expected error for directory secret path")
	}

	// Reject empty secret.
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte("   \n\t "), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadWebhookSecretFile(empty); err == nil {
		t.Fatalf("expected error for empty secret file")
	}

	// Reject oversized secret (> 4 KiB).
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, bytes.Repeat([]byte("a"), maxWebhookSecretBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadWebhookSecretFile(big); err == nil {
		t.Fatalf("expected error for oversized secret file")
	}

	// Reject unexpanded ~/.
	if _, err := ReadWebhookSecretFile("~/webhook.secret"); err == nil {
		t.Fatalf("expected error for unexpanded ~/ secret path")
	}
}

func TestVerifyWebhookSignature(t *testing.T) {
	secret := []byte("my-webhook-secret")
	body := []byte(`{"action":"opened","repository":{"full_name":"acme/app"}}`)
	validSig := signWebhookBody(secret, body)

	if !VerifyWebhookSignature(secret, body, validSig) {
		t.Fatalf("expected valid signature to pass")
	}
	if VerifyWebhookSignature([]byte("wrong-secret"), body, validSig) {
		t.Fatalf("expected wrong secret to fail")
	}
	if VerifyWebhookSignature(secret, []byte(`{"action":"closed"}`), validSig) {
		t.Fatalf("expected tampered body to fail")
	}
	if VerifyWebhookSignature(secret, body, strings.TrimPrefix(validSig, "sha256=")) {
		t.Fatalf("expected missing sha256= prefix to fail")
	}
	if VerifyWebhookSignature(secret, body, "sha256=not-hex") {
		t.Fatalf("expected invalid hex to fail")
	}
	if VerifyWebhookSignature(secret, body, "sha256=abcd") {
		t.Fatalf("expected short digest to fail")
	}
	if VerifyWebhookSignature(nil, body, validSig) {
		t.Fatalf("expected empty secret to fail")
	}
}

func TestRouteWebhookEvent(t *testing.T) {
	cases := []struct {
		event  string
		action string
		want   []string
	}{
		{"issues", "labeled", []string{RoleIssueWorker, RoleNeedsHuman}},
		{"ISSUES", "Closed", []string{RoleIssueWorker, RoleNeedsHuman}},
		{"issue_comment", "created", []string{RolePRWatcher, RolePRReviewer, RoleNeedsHuman}},
		{"pull_request", "synchronize", []string{RolePRWatcher, RolePRReviewer, RoleIssueWorker}},
		{"pull_request", "closed", []string{RolePRWatcher, RolePRReviewer, RoleIssueWorker}},
		{"pull_request_review", "submitted", []string{RolePRWatcher, RolePRReviewer}},
		{"pull_request_review_comment", "created", []string{RolePRWatcher, RolePRReviewer}},
		{"check_run", "completed", []string{RolePRWatcher}},
		{"check_run", "in_progress", nil},
		{"check_suite", "completed", []string{RolePRWatcher}},
		{"status", "", []string{RolePRWatcher}},
		{"ping", "", nil},
		{"push", "", nil},
		{"issues", "deleted", nil},
	}

	for _, tc := range cases {
		got := RouteWebhookEvent(tc.event, tc.action)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("RouteWebhookEvent(%q, %q) = %v, want %v", tc.event, tc.action, got, tc.want)
		}
	}
}

func newTestResolvedProject(t *testing.T, name, ghRepo string, enableNeedsHuman bool) *ResolvedProject {
	t.Helper()
	repoDir := t.TempDir()
	return &ResolvedProject{
		Name:       name,
		RepoDir:    repoDir,
		GitHubRepo: ghRepo,
		StateDir:   ".review-panel",
		IssueWorker: ResolvedRole{
			Enabled:  true,
			Schedule: DefaultCronSchedule,
			Model:    DefaultModel,
		},
		PRWatcher: ResolvedRole{
			Enabled:  true,
			Schedule: DefaultCronSchedule,
			Model:    DefaultModel,
		},
		PRReviewer: ResolvedRole{
			Enabled:  true,
			Schedule: DefaultCronSchedule,
			Model:    DefaultModel,
		},
		NeedsHuman: ResolvedRole{
			Enabled:  enableNeedsHuman,
			Schedule: DefaultCronSchedule,
			Model:    DefaultModel,
		},
	}
}

func TestWebhookServerSecurityDedupAndRouting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	secret := []byte("test-hmac-secret")
	sidecarsDir := t.TempDir()
	projAll := newTestResolvedProject(t, "alpha", "Acme/Alpha", true)
	projNoNH := newTestResolvedProject(t, "beta", "acme/beta", false)

	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advanceNow := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	type launchedCall struct {
		repoDir string
		args    []string
	}
	var launchMu sync.Mutex
	var calls []launchedCall
	launchCh := make(chan launchedCall, 32)

	srv, err := NewWebhookServer(ctx, WebhookServerOptions{
		Config: ResolvedWebhookConfig{
			ListenAddr:      "127.0.0.1:0",
			DebounceSeconds: 0,
		},
		Secret:       secret,
		Projects:     []*ResolvedProject{projAll, projNoNH},
		SidecarsDir:  sidecarsDir,
		MaxBodyBytes: 512,
		DeliveryTTL:  10 * time.Minute,
		Now:          getNow,
		Launch: func(_ context.Context, repoDir string, args []string, _, _ io.Writer) error {
			c := launchedCall{repoDir: repoDir, args: append([]string(nil), args...)}
			launchMu.Lock()
			calls = append(calls, c)
			launchMu.Unlock()
			launchCh <- c
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewWebhookServer: %v", err)
	}
	defer srv.Close()

	post := func(event, delivery, sig string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, WebhookPath, bytes.NewReader(body))
		if event != "" {
			req.Header.Set("X-GitHub-Event", event)
		}
		if delivery != "" {
			req.Header.Set("X-GitHub-Delivery", delivery)
		}
		if sig != "" {
			req.Header.Set("X-Hub-Signature-256", sig)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Health endpoint.
	hRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, WebhookHealthPath, nil))
	if hRec.Code != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200", hRec.Code)
	}

	// 2. Method not allowed on /webhook.
	gRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(gRec, httptest.NewRequest(http.MethodGet, WebhookPath, nil))
	if gRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /webhook = %d, want 405", gRec.Code)
	}

	// 3. Oversized body -> 413.
	bigBody := bytes.Repeat([]byte("x"), 600)
	if rec := post("issues", "del-big", signWebhookBody(secret, bigBody), bigBody); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", rec.Code)
	}

	// 4. Invalid signature -> 401 and must NOT poison X-GitHub-Delivery cache.
	issueBody := []byte(`{"action":"labeled","repository":{"full_name":"acme/alpha"}}`)
	if rec := post("issues", "del-1", "sha256=0000000000000000000000000000000000000000000000000000000000000000", issueBody); rec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid sig status = %d, want 401", rec.Code)
	}

	// 5. Missing X-GitHub-Event -> 400.
	if rec := post("", "del-no-event", signWebhookBody(secret, issueBody), issueBody); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing event status = %d, want 400", rec.Code)
	}

	// 6. Malformed JSON with valid signature -> 400.
	badJSON := []byte(`{not-json`)
	if rec := post("issues", "del-bad-json", signWebhookBody(secret, badJSON), badJSON); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON status = %d, want 400", rec.Code)
	}

	// 7. Ping event -> 202 Accepted, no dispatch.
	pingBody := []byte(`{"zen":"keep it simple"}`)
	if rec := post("ping", "del-ping", signWebhookBody(secret, pingBody), pingBody); rec.Code != http.StatusAccepted {
		t.Fatalf("ping status = %d, want 202", rec.Code)
	}

	// 8. Valid signed `issues` event using same delivery ID "del-1" (verifies #4 didn't poison cache).
	// Should poke issue-worker and needs-human on alpha.
	if rec := post("issues", "del-1", signWebhookBody(secret, issueBody), issueBody); rec.Code != http.StatusAccepted {
		t.Fatalf("valid issues status = %d, want 202", rec.Code)
	}
	gotRoles := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case c := <-launchCh:
			if c.repoDir != projAll.RepoDir {
				t.Fatalf("dispatched repoDir = %q, want %q", c.repoDir, projAll.RepoDir)
			}
			gotRoles[filepath.Base(filepath.Dir(c.args[0]))] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for issue-worker and needs-human dispatches; got %v", gotRoles)
		}
	}
	if !gotRoles["alpha-issue-worker"] || !gotRoles["alpha-needs-human"] {
		t.Fatalf("dispatched sidecars = %v, want alpha-issue-worker and alpha-needs-human", gotRoles)
	}

	// 9. Duplicate delivery ID "del-1" -> 202 Accepted, zero new dispatches.
	if rec := post("issues", "del-1", signWebhookBody(secret, issueBody), issueBody); rec.Code != http.StatusAccepted {
		t.Fatalf("duplicate delivery status = %d, want 202", rec.Code)
	}
	select {
	case c := <-launchCh:
		t.Fatalf("unexpected dispatch for duplicate delivery: %+v", c)
	case <-time.After(150 * time.Millisecond):
	}

	// 10. After TTL expires, "del-1" is accepted again.
	advanceNow(11 * time.Minute)
	if rec := post("check_run", "del-1", signWebhookBody(secret, []byte(`{"action":"completed","repository":{"full_name":"acme/alpha"}}`)), []byte(`{"action":"completed","repository":{"full_name":"acme/alpha"}}`)); rec.Code != http.StatusAccepted {
		t.Fatalf("post-TTL delivery status = %d, want 202", rec.Code)
	}
	select {
	case c := <-launchCh:
		wantBin, _ := SidecarBinaryPath(sidecarsDir, "alpha", RolePRWatcher)
		if c.args[0] != wantBin || c.args[1] != "pr-watch" || c.args[2] != "poll" {
			t.Fatalf("unexpected pr-watcher cmd: %v", c.args)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for post-TTL pr-watcher dispatch")
	}

	// 11. Project beta has needs-human disabled; issues event only dispatches issue-worker.
	betaBody := []byte(`{"action":"labeled","repository":{"full_name":"acme/beta"}}`)
	if rec := post("issues", "del-beta", signWebhookBody(secret, betaBody), betaBody); rec.Code != http.StatusAccepted {
		t.Fatalf("beta issues status = %d, want 202", rec.Code)
	}
	select {
	case c := <-launchCh:
		if filepath.Base(filepath.Dir(c.args[0])) != "beta-issue-worker" {
			t.Fatalf("unexpected beta sidecar: %v", c.args)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for beta-issue-worker dispatch")
	}
	select {
	case c := <-launchCh:
		t.Fatalf("unexpected extra dispatch for disabled beta needs-human: %+v", c)
	case <-time.After(150 * time.Millisecond):
	}

	// 12. Unknown repo -> 202 Accepted, no dispatch.
	unknownBody := []byte(`{"action":"opened","repository":{"full_name":"other/repo"}}`)
	if rec := post("pull_request", "del-unknown", signWebhookBody(secret, unknownBody), unknownBody); rec.Code != http.StatusAccepted {
		t.Fatalf("unknown repo status = %d, want 202", rec.Code)
	}
	select {
	case c := <-launchCh:
		t.Fatalf("unexpected dispatch for unknown repo: %+v", c)
	case <-time.After(150 * time.Millisecond):
	}

	// 13. pull_request_review pokes pr-watcher and pr-reviewer on alpha.
	prReviewBody := []byte(`{"action":"submitted","repository":{"full_name":"acme/alpha"}}`)
	if rec := post("pull_request_review", "del-review", signWebhookBody(secret, prReviewBody), prReviewBody); rec.Code != http.StatusAccepted {
		t.Fatalf("pull_request_review status = %d, want 202", rec.Code)
	}
	reviewRoles := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case c := <-launchCh:
			reviewRoles[filepath.Base(filepath.Dir(c.args[0]))] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for pr-watcher and pr-reviewer dispatches; got %v", reviewRoles)
		}
	}
	if !reviewRoles["alpha-pr-watcher"] || !reviewRoles["alpha-pr-reviewer"] {
		t.Fatalf("dispatched review sidecars = %v, want alpha-pr-watcher and alpha-pr-reviewer", reviewRoles)
	}

	launchMu.Lock()
	totalCalls := len(calls)
	launchMu.Unlock()
	if totalCalls != 6 {
		t.Fatalf("total dispatches = %d, want 6", totalCalls)
	}
}

func TestWebhookServerRetriesWhenRoleLockBusy(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	secret := []byte("lock-secret")
	proj := newTestResolvedProject(t, "alpha", "acme/alpha", false)
	lockDir := filepath.Join(proj.RepoDir, proj.StateDir)

	launchCh := make(chan []string, 4)
	srv, err := NewWebhookServer(ctx, WebhookServerOptions{
		Config: ResolvedWebhookConfig{
			ListenAddr:      "127.0.0.1:0",
			DebounceSeconds: 0,
		},
		Secret:      secret,
		Projects:    []*ResolvedProject{proj},
		SidecarsDir: t.TempDir(),
		Launch: func(_ context.Context, _ string, args []string, _, _ io.Writer) error {
			launchCh <- append([]string(nil), args...)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewWebhookServer: %v", err)
	}
	defer srv.Close()

	// Hold the pr-watcher run lock in a goroutine to simulate an active cron tick.
	lockHeld := make(chan struct{})
	releaseLock := make(chan struct{})
	lockDone := make(chan error, 1)
	go func() {
		lockDone <- WithRoleRunLock(lockDir, RolePRWatcher, func() error {
			close(lockHeld)
			<-releaseLock
			return nil
		})
	}()
	<-lockHeld

	body := []byte(`{"action":"completed","repository":{"full_name":"acme/alpha"}}`)
	req := httptest.NewRequest(http.MethodPost, WebhookPath, bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "check_run")
	req.Header.Set("X-GitHub-Delivery", "del-lock-1")
	req.Header.Set("X-Hub-Signature-256", signWebhookBody(secret, body))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", rec.Code)
	}

	// While lock is held, dispatch must not run.
	select {
	case args := <-launchCh:
		t.Fatalf("unexpected dispatch while lock held: %v", args)
	case <-time.After(150 * time.Millisecond):
	}

	// Release lock; debouncer should retry after minLockBusyRetry and dispatch.
	close(releaseLock)
	if err := <-lockDone; err != nil {
		t.Fatalf("WithRoleRunLock: %v", err)
	}

	select {
	case args := <-launchCh:
		if len(args) < 3 || args[1] != "pr-watch" || args[2] != "poll" {
			t.Fatalf("unexpected retry dispatch args: %v", args)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for debouncer retry after lock release")
	}
}

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		conns:  make(chan net.Conn, 4),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8787}
}

func (l *pipeListener) DialContext(_ context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		client.Close()
		server.Close()
		return nil, net.ErrClosed
	}
}

func TestWebhookServerServeListenerGracefulShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	secret := []byte("serve-secret")
	proj := newTestResolvedProject(t, "alpha", "acme/alpha", false)
	var out bytes.Buffer
	srv, err := NewWebhookServer(ctx, WebhookServerOptions{
		Config: ResolvedWebhookConfig{
			ListenAddr:      "127.0.0.1:0",
			DebounceSeconds: 1,
		},
		Secret:      secret,
		Projects:    []*ResolvedProject{proj},
		SidecarsDir: t.TempDir(),
		Stdout:      &out,
		Stderr:      &out,
	})
	if err != nil {
		t.Fatalf("NewWebhookServer: %v", err)
	}

	ln := newPipeListener()
	done := make(chan error, 1)
	go func() {
		done <- srv.ServeListener(ctx, ln)
	}()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: ln.DialContext,
		},
	}
	resp, err := client.Get("http://127.0.0.1:8787" + WebhookHealthPath)
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeListener returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("ServeListener did not shut down after context cancellation")
	}
}

func TestDeliveryDeduperCapacityEviction(t *testing.T) {
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	d := newDeliveryDeduper(10*time.Minute, 2)

	if d.SeenOrAdd("a", base) {
		t.Fatalf("expected 'a' to be new")
	}
	if d.SeenOrAdd("b", base.Add(1*time.Minute)) {
		t.Fatalf("expected 'b' to be new")
	}
	if !d.SeenOrAdd("a", base.Add(2*time.Minute)) {
		t.Fatalf("expected 'a' to be duplicate within TTL")
	}

	// Capacity full with both entries unexpired -> evict oldest ('a'), keep 'b'.
	if d.SeenOrAdd("c", base.Add(3*time.Minute)) {
		t.Fatalf("expected 'c' to be new")
	}
	if !d.SeenOrAdd("b", base.Add(3*time.Minute)) {
		t.Fatalf("expected 'b' to remain cached after oldest eviction")
	}
	if d.SeenOrAdd("a", base.Add(3*time.Minute)) {
		t.Fatalf("expected oldest entry 'a' to have been evicted")
	}

	// Advance past TTL of 'b' and 'c' so expired sweep clears them before adding 'd'.
	if d.SeenOrAdd("d", base.Add(12*time.Minute)) {
		t.Fatalf("expected 'd' to be new after expired sweep")
	}
	if d.SeenOrAdd("b", base.Add(12*time.Minute)) {
		t.Fatalf("expected expired 'b' to be evicted by TTL sweep")
	}
}

func TestWebhookServerHealthMethodsSyntaxFastFailAndShutdown503(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	secret := []byte("edge-secret")
	proj := newTestResolvedProject(t, "alpha", "acme/alpha", false)
	var stdout, stderr bytes.Buffer

	srv, err := NewWebhookServer(ctx, WebhookServerOptions{
		Config: ResolvedWebhookConfig{
			ListenAddr:      "127.0.0.1:0",
			DebounceSeconds: 1,
		},
		Secret:      secret,
		Projects:    []*ResolvedProject{proj},
		SidecarsDir: t.TempDir(),
		MaxInFlight: 1,
		Stdout:      &stdout,
		Stderr:      &stderr,
		Launch: func(_ context.Context, _ string, _ []string, _, _ io.Writer) error {
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewWebhookServer: %v", err)
	}

	// HEAD /healthz -> 200, empty body.
	headRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, WebhookHealthPath, nil))
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD /healthz = (%d, %q), want (200, empty)", headRec.Code, headRec.Body.String())
	}

	// POST /healthz -> 405.
	postHealthRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(postHealthRec, httptest.NewRequest(http.MethodPost, WebhookHealthPath, nil))
	if postHealthRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /healthz = %d, want 405", postHealthRec.Code)
	}

	// Fast-fail 401 on malformed signature before reading body.
	badSigReq := httptest.NewRequest(http.MethodPost, WebhookPath, errReader{})
	badSigReq.Header.Set("X-Hub-Signature-256", "sha256=short")
	badSigRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badSigRec, badSigReq)
	if badSigRec.Code != http.StatusUnauthorized {
		t.Fatalf("malformed signature status = %d, want 401", badSigRec.Code)
	}

	// Concurrency cap returns 429 when in-flight semaphore is full.
	srv.inFlightSem <- struct{}{}
	busyBody := []byte(`{"action":"opened","repository":{"full_name":"acme/alpha"}}`)
	busyReq := httptest.NewRequest(http.MethodPost, WebhookPath, bytes.NewReader(busyBody))
	busyReq.Header.Set("X-GitHub-Event", "pull_request")
	busyReq.Header.Set("X-Hub-Signature-256", signWebhookBody(secret, busyBody))
	busyRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(busyRec, busyReq)
	<-srv.inFlightSem
	if busyRec.Code != http.StatusTooManyRequests {
		t.Fatalf("concurrency-capped request status = %d, want 429", busyRec.Code)
	}

	// After Close(), Trigger returns false -> 503 and delivery ID is not poisoned.
	srv.Close()
	shutReq := httptest.NewRequest(http.MethodPost, WebhookPath, bytes.NewReader(busyBody))
	shutReq.Header.Set("X-GitHub-Event", "pull_request")
	shutReq.Header.Set("X-GitHub-Delivery", "del-shutdown")
	shutReq.Header.Set("X-Hub-Signature-256", signWebhookBody(secret, busyBody))
	shutRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(shutRec, shutReq)
	if shutRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("shutdown request status = %d, want 503", shutRec.Code)
	}
	if srv.deduper.SeenOrAdd("del-shutdown", time.Now()) {
		t.Fatalf("expected del-shutdown not to be recorded after 503")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) {
	return 0, errors.New("body should not be read")
}

func TestWebhookServerDebounceAndLaunchErrorLogging(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	secret := []byte("debounce-secret")
	proj := newTestResolvedProject(t, "alpha", "acme/alpha", false)
	var stdout, stderr bytes.Buffer
	done := make(chan struct{}, 1)

	srv, err := NewWebhookServer(ctx, WebhookServerOptions{
		Config: ResolvedWebhookConfig{
			ListenAddr:      "127.0.0.1:0",
			DebounceSeconds: 1,
		},
		Secret:          secret,
		Projects:        []*ResolvedProject{proj},
		SidecarsDir:     t.TempDir(),
		DispatchTimeout: 5 * time.Second,
		Stdout:          &stdout,
		Stderr:          &stderr,
		Launch: func(lctx context.Context, _ string, _ []string, lout, lerr io.Writer) error {
			if _, hasDeadline := lctx.Deadline(); !hasDeadline {
				return errors.New("expected dispatch context deadline")
			}
			_, _ = io.WriteString(lout, "child stdout line\n")
			_, _ = io.WriteString(lerr, "child stderr line\n")
			defer func() { done <- struct{}{} }()
			return errors.New("boom")
		},
	})
	if err != nil {
		t.Fatalf("NewWebhookServer: %v", err)
	}
	defer srv.Close()

	body := []byte(`{"action":"completed","repository":{"full_name":"acme/alpha"}}`)
	req := httptest.NewRequest(http.MethodPost, WebhookPath, bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "check_run")
	req.Header.Set("X-GitHub-Delivery", "del-debounce-1")
	req.Header.Set("X-Hub-Signature-256", signWebhookBody(secret, body))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", rec.Code)
	}

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for debounced launch")
	}
	srv.debouncer.Wait()

	outStr := stdout.String()
	errStr := stderr.String()
	if !strings.Contains(outStr, "webhook: dispatch alpha/pr-watcher") {
		t.Fatalf("stdout missing dispatch log, got %q", outStr)
	}
	if !strings.Contains(outStr, "[alpha/pr-watcher] child stdout line\n") {
		t.Fatalf("stdout missing prefixed child output, got %q", outStr)
	}
	if !strings.Contains(errStr, "[alpha/pr-watcher] child stderr line\n") {
		t.Fatalf("stderr missing prefixed child output, got %q", errStr)
	}
	if !strings.Contains(errStr, "webhook: dispatch alpha/pr-watcher failed: boom") {
		t.Fatalf("stderr missing dispatch error log, got %q", errStr)
	}
}
