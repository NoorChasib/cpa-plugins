package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/config"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/health"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/notifier"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/state"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/testutil"
)

type hostLog struct {
	Level   string         `json:"level"`
	Message string         `json:"message"`
	Fields  map[string]any `json:"fields,omitempty"`
}

type fakeHost struct {
	mu         sync.Mutex
	roster     []protocol.HostAuthFileEntry
	runtime    map[string]protocol.HostAuthFileEntry
	listErr    error
	runtimeErr map[string]error
	listCalls  int
	logs       []hostLog
}

func (h *fakeHost) ListAuth(context.Context) ([]protocol.HostAuthFileEntry, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.listCalls++
	return append([]protocol.HostAuthFileEntry(nil), h.roster...), h.listErr
}

func (h *fakeHost) GetRuntime(_ context.Context, authIndex string) (protocol.HostAuthFileEntry, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.runtimeErr[authIndex]; err != nil {
		return protocol.HostAuthFileEntry{}, err
	}
	return h.runtime[authIndex], nil
}

func (h *fakeHost) Log(_ context.Context, level string, message string, fields map[string]any) {
	h.mu.Lock()
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	h.logs = append(h.logs, hostLog{Level: level, Message: message, Fields: copied})
	h.mu.Unlock()
}

func (h *fakeHost) set(entry protocol.HostAuthFileEntry) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.roster = []protocol.HostAuthFileEntry{entry}
	h.runtime[entry.AuthIndex] = entry
}

func oauthEntry(index, provider, email, status, message string, unavailable bool) protocol.HostAuthFileEntry {
	return protocol.HostAuthFileEntry{
		AuthIndex:     index,
		ID:            "id-" + index,
		Name:          provider + "-" + index + ".json",
		Provider:      provider,
		Type:          provider,
		Email:         email,
		Label:         email,
		AccountType:   "oauth",
		Status:        status,
		StatusMessage: message,
		Unavailable:   unavailable,
	}
}

type mockPushover struct {
	server     *httptest.Server
	endpoint   string
	path       string
	mu         sync.Mutex
	messages   []string
	priorities []string
	status     int
	body       string
	hold       <-chan struct{}
}

func newMockPushover(t *testing.T) *mockPushover {
	t.Helper()
	mock := &mockPushover{status: http.StatusOK, body: `{"status":1}`}
	mock.path = fmt.Sprintf("/pushover-%p", mock)
	mock.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A unique endpoint prevents a canceled request from a prior test from
		// being counted if the OS reuses an httptest listener port.
		if r.URL.Path != mock.path {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		mock.mu.Lock()
		mock.messages = append(mock.messages, r.PostForm.Get("title")+"\n"+r.PostForm.Get("message"))
		mock.priorities = append(mock.priorities, r.PostForm.Get("priority"))
		status, body, hold := mock.status, mock.body, mock.hold
		mock.mu.Unlock()
		if hold != nil {
			<-hold
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	mock.endpoint = mock.server.URL + mock.path
	t.Cleanup(mock.server.Close)
	return mock
}

func (m *mockPushover) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.messages)
}

func (m *mockPushover) all() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Join(m.messages, "\n---\n")
}

func (m *mockPushover) lastPriority() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.priorities) == 0 {
		return ""
	}
	return m.priorities[len(m.priorities)-1]
}

func (m *mockPushover) holdResponses() func() {
	release := make(chan struct{})
	m.mu.Lock()
	m.hold = release
	m.mu.Unlock()
	return sync.OnceFunc(func() { close(release) })
}

func (m *mockPushover) respond(status int, body string) {
	m.mu.Lock()
	m.status = status
	m.body = body
	m.mu.Unlock()
}

func singleAccountMonitor(t *testing.T, entry protocol.HostAuthFileEntry) (*fakeHost, *mockPushover, *Monitor) {
	t.Helper()
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	host.set(entry)
	mock := newMockPushover(t)
	return host, mock, newTestMonitor(t, host, mock, filepath.Join(t.TempDir(), "state.json"))
}

func newTestMonitor(t *testing.T, host *fakeHost, mock *mockPushover, statePath string) *Monitor {
	t.Helper()
	return newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
		cfg.StateFile = statePath
		cfg.NotificationCoalesceWindow = 0
	})
}

var (
	testAppToken = strings.Repeat("A", 30)
	testUserKey  = strings.Repeat("B", 30)
)

func newConfiguredTestMonitor(t *testing.T, host Host, mock *mockPushover, configure func(*config.Config)) *Monitor {
	t.Helper()
	t.Setenv(config.DefaultAppTokenEnv, testAppToken)
	t.Setenv(config.DefaultUserKeyEnv, testUserKey)
	cfg := config.Default()
	cfg.StartupGrace = 24 * time.Hour
	cfg.ScanInterval = 24 * time.Hour
	cfg.HTTPTimeout = time.Second
	configure(&cfg)
	client := notifier.NewClient(cfg, mock.endpoint, mock.server.Client())
	dispatcher := notifier.NewDispatcher(client, 64, cfg.NotificationCoalesceWindow)
	monitor := New(cfg, host, client, dispatcher)
	monitor.Start()
	t.Cleanup(monitor.Stop)
	return monitor
}

func waitForDeliveries(t *testing.T, m *Monitor) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if !m.dispatcher.WaitIdle(ctx) {
		t.Fatal("notifications did not finish")
	}
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition was not met before timeout")
}

type blockingRuntimeHost struct {
	entry   protocol.HostAuthFileEntry
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *blockingRuntimeHost) ListAuth(context.Context) ([]protocol.HostAuthFileEntry, error) {
	return []protocol.HostAuthFileEntry{h.entry}, nil
}

func (h *blockingRuntimeHost) GetRuntime(context.Context, string) (protocol.HostAuthFileEntry, error) {
	h.once.Do(func() { close(h.started) })
	<-h.release
	return h.entry, nil
}

func (*blockingRuntimeHost) Log(context.Context, string, string, map[string]any) {}

func blockedRuntimeMonitor(t *testing.T) (*Monitor, <-chan error, func()) {
	t.Helper()
	host := &blockingRuntimeHost{
		entry:   oauthEntry("one", "claude", "a@example.com", "active", "", false),
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	mock := newMockPushover(t)
	cfg := config.Default()
	cfg.StartupGrace = 24 * time.Hour
	cfg.ScanInterval = 24 * time.Hour
	cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
	cfg.NotificationCoalesceWindow = 0
	client := notifier.NewClient(cfg, mock.endpoint, mock.server.Client())
	dispatcher := notifier.NewDispatcher(client, 4, 0)
	monitor := New(cfg, host, client, dispatcher)
	monitor.Start()
	release := sync.OnceFunc(func() { close(host.release) })
	t.Cleanup(monitor.Stop)
	t.Cleanup(release)

	reconcileDone := make(chan error, 1)
	go func() { reconcileDone <- monitor.Reconcile(context.Background(), "blocked") }()
	select {
	case <-host.started:
	case <-time.After(5 * time.Second):
		t.Fatal("runtime callback did not start")
	}
	return monitor, reconcileDone, release
}

func TestStopWaitsForBlockedHostCallback(t *testing.T) {
	monitor, reconcileDone, release := blockedRuntimeMonitor(t)
	stopDone := make(chan struct{})
	go func() {
		monitor.Stop()
		close(stopDone)
	}()
	select {
	case <-stopDone:
		t.Fatal("Stop returned while a host callback was still in flight")
	case <-time.After(100 * time.Millisecond):
	}

	release()
	select {
	case err := <-reconcileDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reconciliation did not finish after releasing the host callback")
	}
	testutil.Wait(t, stopDone, 5*time.Second, "Stop did not return after the host callback completed")
}

func TestBoundedStopRetiresStuckHostCallButFinalStopStillWaits(t *testing.T) {
	monitor, reconcileDone, release := blockedRuntimeMonitor(t)
	if monitor.StopWithin(20 * time.Millisecond) {
		t.Fatal("bounded stop reported a stuck host callback as drained")
	}
	if !monitor.isRetired() {
		t.Fatal("bounded stop did not retire the monitor")
	}
	finalWaitStarted := make(chan struct{})
	monitor.beforeFinalWait = sync.OnceFunc(func() { close(finalWaitStarted) })
	finalDone := make(chan struct{})
	go func() {
		monitor.Stop()
		close(finalDone)
	}()
	testutil.Wait(t, finalWaitStarted, 5*time.Second, "final stop did not reach the admitted-operation wait")
	select {
	case <-finalDone:
		t.Fatal("final stop returned while the host callback was still in flight")
	default:
	}

	release()
	select {
	case err := <-reconcileDone:
		if !errors.Is(err, ErrStopping) {
			t.Fatalf("retired reconciliation error=%v, want ErrStopping", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reconciliation did not finish after host release")
	}
	testutil.Wait(t, finalDone, 5*time.Second, "final stop did not return after host release")
}

func TestReconcileSerializationHonorsCallerDeadline(t *testing.T) {
	_, _, monitor := singleAccountMonitor(t, oauthEntry("one", "claude", "a@example.com", "active", "", false))
	monitor.reconcileMu.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := monitor.Reconcile(ctx, "queued-management")
	monitor.reconcileMu.Unlock()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued reconciliation error=%v, want context deadline exceeded", err)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("queued reconciliation ignored its deadline for %s", elapsed)
	}
}

func TestReconcileSerializationStopsWithMonitorLifecycle(t *testing.T) {
	_, _, monitor := singleAccountMonitor(t, oauthEntry("one", "claude", "a@example.com", "active", "", false))
	monitor.reconcileMu.Lock()
	lockWaitStarted := make(chan struct{})
	monitor.beforeReconcileLock = func() { close(lockWaitStarted) }
	reconcileDone := make(chan error, 1)
	go func() { reconcileDone <- monitor.Reconcile(context.Background(), "queued-management") }()
	select {
	case <-lockWaitStarted:
	case <-time.After(5 * time.Second):
		monitor.reconcileMu.Unlock()
		t.Fatal("queued reconciliation did not reach the serialization lock")
	}
	if !monitor.StopWithin(50 * time.Millisecond) {
		monitor.reconcileMu.Unlock()
		t.Fatal("bounded stop did not cancel a reconciliation waiting only for serialization")
	}
	select {
	case err := <-reconcileDone:
		if !errors.Is(err, ErrStopping) {
			monitor.reconcileMu.Unlock()
			t.Fatalf("queued reconciliation error=%v, want ErrStopping", err)
		}
	case <-time.After(5 * time.Second):
		monitor.reconcileMu.Unlock()
		t.Fatal("queued reconciliation did not stop with the monitor lifecycle")
	}
	monitor.reconcileMu.Unlock()
}

type cancellationIgnoringTransport struct {
	started chan struct{}
	release chan struct{}
	body    chan string
	once    sync.Once
}

func (t *cancellationIgnoringTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if t.body != nil {
		raw, _ := io.ReadAll(request.Body)
		form, _ := url.ParseQuery(string(raw))
		t.body <- form.Get("message")
	}
	t.once.Do(func() { close(t.started) })
	<-t.release
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"status":1}`)),
		Request:    request,
	}, nil
}

func retireWithBlockedDelivery(t *testing.T, trigger string) (*Monitor, func()) {
	t.Helper()
	t.Setenv(config.DefaultAppTokenEnv, testAppToken)
	t.Setenv(config.DefaultUserKeyEnv, testUserKey)
	cfg := config.Default()
	cfg.Enabled = true
	cfg.StartupGrace = 24 * time.Hour
	cfg.ScanInterval = 24 * time.Hour
	cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
	cfg.NotificationCoalesceWindow = 0
	cfg.NotifyRecovery = false

	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	host.set(oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true))
	transport := &cancellationIgnoringTransport{started: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(transport.release) })
	client := notifier.NewClient(cfg, notifier.ProductionEndpoint, &http.Client{Transport: transport})
	dispatcher := notifier.NewDispatcher(client, 4, 0)
	monitor := New(cfg, host, client, dispatcher)
	monitor.Start()
	t.Cleanup(monitor.Stop)
	t.Cleanup(release)
	if err := monitor.Reconcile(context.Background(), trigger); err != nil {
		t.Fatal(err)
	}
	select {
	case <-transport.started:
	case <-time.After(5 * time.Second):
		t.Fatal("delivery worker did not start")
	}
	if !monitor.StopWithin(20 * time.Millisecond) {
		t.Fatal("bounded stop unexpectedly left a host operation in flight")
	}

	return monitor, release
}

func TestRetiredMonitorCannotOverwriteReplacementStateAfterWorkerResumes(t *testing.T) {
	oldMonitor, release := retireWithBlockedDelivery(t, "old-failure")
	cfg := oldMonitor.cfg
	statePath := cfg.StateFile
	replacementHost := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	replacementHost.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	mock := newMockPushover(t)
	replacementClient := notifier.NewClient(cfg, mock.endpoint, mock.server.Client())
	replacementDispatcher := notifier.NewDispatcher(replacementClient, 4, 0)
	replacement := New(cfg, replacementHost, replacementClient, replacementDispatcher)
	replacement.Start()
	defer replacement.Stop()
	if err := replacement.Reconcile(context.Background(), "replacement-healthy"); err != nil {
		t.Fatal(err)
	}
	beforeResume, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(beforeResume), `"health": "healthy"`) {
		t.Fatalf("replacement state was not persisted: %s", beforeResume)
	}

	release()
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWait()
	if !oldMonitor.dispatcher.WaitStopped(waitCtx) {
		t.Fatal("old notifier worker did not finish after release")
	}
	afterResume, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterResume) != string(beforeResume) {
		t.Fatalf("retired notifier worker overwrote replacement state:\nbefore=%s\nafter=%s", beforeResume, afterResume)
	}
	oldMonitor.Stop()
}

func TestFinalStopWaitsForCancellationIgnoringDeliveryWorker(t *testing.T) {
	monitor, release := retireWithBlockedDelivery(t, "failure")
	finalWaitStarted := make(chan struct{})
	monitor.beforeFinalDispatcherWait = sync.OnceFunc(func() { close(finalWaitStarted) })
	finalDone := make(chan struct{})
	go func() {
		monitor.Stop()
		close(finalDone)
	}()
	testutil.Wait(t, finalWaitStarted, 5*time.Second, "final stop did not reach the delivery-worker wait")
	select {
	case <-finalDone:
		t.Fatal("final stop returned while delivery code was still in flight")
	default:
	}

	release()
	testutil.Wait(t, finalDone, 5*time.Second, "final stop did not return after the delivery worker exited")
}

func TestBoundedStopClearsUnattemptedPartitionMarkersBeforeRetirement(t *testing.T) {
	t.Setenv(config.DefaultAppTokenEnv, strings.Repeat("A", 30))
	t.Setenv(config.DefaultUserKeyEnv, strings.Repeat("B", 30))
	statePath := filepath.Join(t.TempDir(), "state.json")
	cfg := config.Default()
	cfg.Enabled = true
	cfg.StartupGrace = 24 * time.Hour
	cfg.ScanInterval = 24 * time.Hour
	cfg.StateFile = statePath
	cfg.NotificationCoalesceWindow = time.Hour

	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	const accountCount = 32
	labels := make([]string, accountCount)
	for i := 0; i < accountCount; i++ {
		index := fmt.Sprintf("account-%02d", i)
		labels[i] = fmt.Sprintf("account-%02d-%s@example.com", i, strings.Repeat("x", 80))
		entry := oauthEntry(index, "claude", labels[i], "error", "unauthorized", true)
		host.roster = append(host.roster, entry)
		host.runtime[index] = entry
	}
	transport := &cancellationIgnoringTransport{
		started: make(chan struct{}),
		release: make(chan struct{}),
		body:    make(chan string, 1),
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(transport.release) }) }
	defer release()
	client := notifier.NewClient(cfg, notifier.ProductionEndpoint, &http.Client{Transport: transport})
	dispatcher := notifier.NewDispatcher(client, 64, cfg.NotificationCoalesceWindow)
	monitor := New(cfg, host, client, dispatcher)
	monitor.Start()
	if err := monitor.Reconcile(context.Background(), "oversized-failures"); err != nil {
		t.Fatal(err)
	}
	testutil.Wait(t, transport.started, 5*time.Second, "first oversized notification partition did not start")
	firstBody := <-transport.body
	if !monitor.StopWithin(100 * time.Millisecond) {
		t.Fatal("bounded stop unexpectedly left a host operation in flight")
	}

	loaded, err := (state.Store{Path: statePath}).Load()
	if err != nil {
		t.Fatal(err)
	}
	unattempted := 0
	for i, label := range labels {
		account := loaded.Accounts[health.AccountKey("claude", fmt.Sprintf("account-%02d", i))]
		if account == nil {
			t.Fatalf("account %d missing from persisted state", i)
		}
		if strings.Contains(firstBody, label) {
			if account.LastAlertAttemptAt.IsZero() || account.LastAlertAttemptGeneration == 0 {
				t.Fatalf("attempted partition marker was cleared for account %d: %+v", i, account)
			}
			continue
		}
		unattempted++
		if !account.LastAlertAttemptAt.IsZero() || account.LastAlertAttemptGeneration != 0 {
			t.Fatalf("unattempted partition retained suppression for account %d: %+v", i, account)
		}
	}
	if unattempted == 0 {
		t.Fatal("test did not create a later oversized partition")
	}

	release()
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWait()
	if !dispatcher.WaitStopped(waitCtx) {
		t.Fatal("old dispatcher did not stop after the attempted request resumed")
	}
	select {
	case body := <-transport.body:
		t.Fatalf("canceled dispatcher sent a later partition: %s", body)
	default:
	}
	monitor.Stop()
}

func TestHealthyReauthDedupeAndRecovery(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	mock := newMockPushover(t)
	statePath := filepath.Join(t.TempDir(), "state.json")
	monitor := newTestMonitor(t, host, mock, statePath)

	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	if err := monitor.Reconcile(context.Background(), "test"); err != nil {
		t.Fatal(err)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 0 {
		t.Fatal("healthy baseline sent an alert")
	}

	host.set(oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true))
	if err := monitor.Reconcile(context.Background(), "test"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	waitFor(t, 5*time.Second, func() bool { return !monitor.Snapshot().Accounts[0].LastAlertAt.IsZero() })
	if !strings.Contains(mock.all(), "reauth required") || !strings.Contains(mock.all(), "Manual sign-in is required") {
		t.Fatalf("unexpected failure message: %s", mock.all())
	}

	if err := monitor.Reconcile(context.Background(), "repeat"); err != nil {
		t.Fatal(err)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 1 {
		t.Fatalf("repeated incident sent duplicate; count=%d", mock.count())
	}

	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	if err := monitor.Reconcile(context.Background(), "recovery"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 2 })
	if !strings.Contains(mock.all(), "account recovered") || mock.lastPriority() != "0" {
		t.Fatalf("recovery message/priority missing: priority=%q messages=%s", mock.lastPriority(), mock.all())
	}
	if got := monitor.Snapshot().Accounts[0].Health; got != health.Healthy {
		t.Fatalf("health = %q", got)
	}
}

func TestQuotaAndDisabledDoNotAlertByDefault(t *testing.T) {
	for _, test := range []struct {
		name  string
		entry protocol.HostAuthFileEntry
		want  health.State
	}{
		{"quota", oauthEntry("one", "codex", "a@example.com", "error", "quota exhausted", true), health.QuotaLimited},
		{"disabled", func() protocol.HostAuthFileEntry {
			entry := oauthEntry("one", "claude", "a@example.com", "disabled", "", false)
			entry.Disabled = true
			return entry
		}(), health.Disabled},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, mock, monitor := singleAccountMonitor(t, test.entry)
			if err := monitor.Reconcile(context.Background(), "test"); err != nil {
				t.Fatal(err)
			}
			waitForDeliveries(t, monitor)
			if mock.count() != 0 {
				t.Fatalf("non-alerting state sent notification: %s", mock.all())
			}
			if got := monitor.Snapshot().Accounts[0].Health; got != test.want {
				t.Fatalf("health=%q want=%q", got, test.want)
			}
		})
	}
}

func TestPersistentTransientBecomesCredentialDown(t *testing.T) {
	entry := oauthEntry("one", "codex", "a@example.com", "error", `{"raw":"provider 503 body"}`, true)
	_, mock, monitor := singleAccountMonitor(t, entry)
	current := time.Now().UTC()
	monitor.now = func() time.Time { return current }
	monitor.ObserveUsageFailure("one", 503)

	if err := monitor.Reconcile(context.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().Accounts[0].Health; got != health.Suspect {
		t.Fatalf("first health=%q", got)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 0 {
		t.Fatal("single transient error alerted")
	}
	current = current.Add(11 * time.Minute)
	monitor.ObserveUsageFailure("one", 503)
	if err := monitor.Reconcile(context.Background(), "confirmed"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	status := monitor.Snapshot().Accounts[0]
	if status.Health != health.CredentialDown || !strings.HasPrefix(status.ReasonCode, "persistent_") {
		t.Fatalf("status=%+v", status)
	}

	current = current.Add(time.Minute)
	monitor.ObserveUsageFailure("one", 503)
	if err := monitor.Reconcile(context.Background(), "still-confirmed"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().Accounts[0]; got.Health != health.CredentialDown || got.FirstDetectedAt.IsZero() {
		t.Fatalf("confirmed transient incident regressed: %+v", got)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 1 {
		t.Fatalf("stable confirmed incident duplicated its alert: %s", mock.all())
	}

	current = current.Add(13 * time.Hour)
	monitor.ObserveUsageFailure("one", 502)
	if err := monitor.Reconcile(context.Background(), "confirmed-reminder"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 2 })
	if !strings.Contains(mock.all(), "still unresolved") {
		t.Fatalf("confirmed transient incident did not send its due reminder: %s", mock.all())
	}
}

func TestRemovedAccountDoesNotSendRecovery(t *testing.T) {
	host, mock, monitor := singleAccountMonitor(t, oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true))
	if err := monitor.Reconcile(context.Background(), "broken"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	waitFor(t, 5*time.Second, func() bool { return !monitor.Snapshot().Accounts[0].LastAlertAt.IsZero() })
	host.mu.Lock()
	host.roster = nil
	host.mu.Unlock()
	if err := monitor.Reconcile(context.Background(), "removed"); err != nil {
		t.Fatal(err)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 1 {
		t.Fatalf("removal sent recovery: %s", mock.all())
	}
	if got := monitor.Snapshot().Accounts[0].Health; got != health.Removed {
		t.Fatalf("health=%q", got)
	}
}

func TestRestartWithPersistedIncidentDoesNotDuplicate(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	host.set(oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true))
	mock := newMockPushover(t)
	statePath := filepath.Join(t.TempDir(), "state.json")
	first := newTestMonitor(t, host, mock, statePath)
	now := time.Now().UTC()
	first.now = func() time.Time { return now }
	if err := first.Reconcile(context.Background(), "first-install"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	waitFor(t, 5*time.Second, func() bool { return !first.Snapshot().Accounts[0].LastAlertAt.IsZero() })
	waitForDeliveries(t, first)
	accepted := first.Snapshot().Accounts[0].LastAlertAt
	first.Stop()

	second := newTestMonitor(t, host, mock, statePath)
	second.now = func() time.Time { return now.Add(notificationRetryAfter + time.Minute) }
	if err := second.Reconcile(context.Background(), "restart"); err != nil {
		t.Fatal(err)
	}
	waitForDeliveries(t, second)
	second.stateMu.RLock()
	restored := *second.data.Accounts["claude:one"]
	second.stateMu.RUnlock()
	if !restored.AlertSent || !restored.LastAlertAt.Equal(accepted) {
		t.Fatal("restart lost the accepted incident marker")
	}
	if mock.count() != 1 {
		t.Fatalf("restart duplicated alert: %s", mock.all())
	}
}

func TestFailedDeliveryRetriesLaterAndOnlyThenMarksAlert(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	host.set(oauthEntry("one", "codex", "a@example.com", "error", "unauthorized", true))
	mock := newMockPushover(t)
	mock.respond(http.StatusBadRequest, `{"status":0}`)
	monitor := newTestMonitor(t, host, mock, filepath.Join(t.TempDir(), "state.json"))
	current := time.Now().UTC()
	monitor.now = func() time.Time { return current }
	if err := monitor.Reconcile(context.Background(), "failed-send"); err != nil {
		t.Fatal(err)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 1 || monitor.Snapshot().Notifier.LastError == "" {
		t.Fatal("first delivery did not report rejection")
	}
	status := monitor.Snapshot().Accounts[0]
	if !status.LastAlertAt.IsZero() {
		t.Fatalf("failed send marked delivered: %+v", status)
	}

	mock.respond(http.StatusOK, `{"status":1}`)
	current = current.Add(notificationRetryAfter + time.Second)
	if err := monitor.Reconcile(context.Background(), "retry"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 2 })
	waitFor(t, 5*time.Second, func() bool { return !monitor.Snapshot().Accounts[0].LastAlertAt.IsZero() })
}

func TestRejectedEnqueueDoesNotRecordNotificationAttempt(t *testing.T) {
	_, mock, monitor := singleAccountMonitor(t, oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true))
	monitor.dispatcher.Stop()

	if err := monitor.Reconcile(context.Background(), "dispatcher-stopped"); err != nil {
		t.Fatal(err)
	}
	monitor.stateMu.RLock()
	account := monitor.data.Accounts["claude:one"]
	lastError := monitor.data.LastNotificationErr
	monitor.stateMu.RUnlock()
	if account == nil {
		t.Fatal("failure account was not created")
	}
	if !account.LastAlertAttemptAt.IsZero() || account.LastAlertAttemptGeneration != 0 {
		t.Fatalf("rejected queue admission recorded a five-minute suppression attempt: %+v", account)
	}
	if lastError == "" {
		t.Fatal("rejected queue admission was not surfaced in notifier state")
	}
	if mock.count() != 0 {
		t.Fatalf("stopped dispatcher unexpectedly delivered %d notifications", mock.count())
	}
}

func unstartedMonitor(t *testing.T, path string) (*Monitor, *mockPushover, *notifier.Dispatcher) {
	t.Helper()
	t.Setenv(config.DefaultAppTokenEnv, testAppToken)
	t.Setenv(config.DefaultUserKeyEnv, testUserKey)
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	host.set(oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true))
	mock := newMockPushover(t)
	cfg := config.Default()
	cfg.Enabled = true
	cfg.StateFile = path
	cfg.NotificationCoalesceWindow = time.Hour
	client := notifier.NewClient(cfg, mock.endpoint, mock.server.Client())
	dispatcher := notifier.NewDispatcher(client, 4, cfg.NotificationCoalesceWindow)
	monitor := New(cfg, host, client, dispatcher)
	t.Cleanup(monitor.Stop)
	return monitor, mock, dispatcher
}

func TestUnattemptedFailureClearsExactSuppressionMarker(t *testing.T) {
	monitor, mock, dispatcher := unstartedMonitor(t, filepath.Join(t.TempDir(), "state.json"))
	attemptAt := time.Now().UTC()
	monitor.now = func() time.Time { return attemptAt }

	if err := monitor.Reconcile(context.Background(), "accepted-before-start"); err != nil {
		t.Fatal(err)
	}
	monitor.stateMu.RLock()
	queued := *monitor.data.Accounts["claude:one"]
	monitor.stateMu.RUnlock()
	if !queued.LastAlertAttemptAt.Equal(attemptAt) || queued.LastAlertAttemptGeneration != queued.IncidentGeneration {
		t.Fatalf("accepted job did not record its suppression marker: %+v", queued)
	}

	dispatcher.Stop()
	monitor.stateMu.RLock()
	account := *monitor.data.Accounts["claude:one"]
	lastError := monitor.data.LastNotificationErr
	monitor.stateMu.RUnlock()
	if !account.LastAlertAttemptAt.IsZero() || account.LastAlertAttemptGeneration != 0 {
		t.Fatalf("unattempted job retained a five-minute suppression marker: %+v", account)
	}
	if account.AlertSent || !account.LastAlertAt.IsZero() || lastError != "" {
		t.Fatalf("unattempted job changed delivery state: account=%+v lastError=%q", account, lastError)
	}
	if mock.count() != 0 {
		t.Fatalf("unattempted job made %d HTTP requests", mock.count())
	}
}

func TestBoundedStopDoesNotWaitForStateLockAndCarriesAbandonmentForward(t *testing.T) {
	for _, remap := range []bool{false, true} {
		t.Run(fmt.Sprintf("retarget=%t", remap), func(t *testing.T) {
			dir := t.TempDir()
			real := filepath.Join(dir, "real")
			if err := os.Mkdir(real, 0o700); err != nil {
				t.Fatal(err)
			}
			alias := real
			if remap {
				alias = filepath.Join(dir, "alias")
				if err := os.Symlink(real, alias); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			statePath := filepath.Join(real, "state.json")
			monitor, _, _ := unstartedMonitor(t, filepath.Join(alias, "state.json"))
			attemptAt := time.Now().UTC()
			monitor.now = func() time.Time { return attemptAt }
			if err := monitor.Reconcile(context.Background(), "queued-before-start"); err != nil {
				t.Fatal(err)
			}

			// Resolving this path again during stop would lose the original authority.
			if remap {
				if err := os.Remove(alias); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("missing", alias); err != nil {
					t.Fatal(err)
				}
			}
			monitor.stateMu.Lock()
			defer monitor.stateMu.Unlock()
			stopDone := make(chan bool, 1)
			go func() { stopDone <- monitor.StopWithin(20 * time.Millisecond) }()
			testutil.Wait(t, stopDone, 500*time.Millisecond, "bounded stop waited indefinitely for the monitor state lock")

			loaded, err := (state.Store{Path: statePath}).Load()
			if err != nil {
				t.Fatal(err)
			}
			account := loaded.Accounts[health.AccountKey("claude", "one")]
			if account == nil || !account.LastAlertAttemptAt.IsZero() || account.LastAlertAttemptGeneration != 0 {
				t.Fatalf("replacement load retained an abandoned suppression marker: %+v", account)
			}
		})
	}
}

func TestBoundedStopDoesNotWaitForRetirementSave(t *testing.T) {
	monitor, _, _ := unstartedMonitor(t, filepath.Join(t.TempDir(), "state.json"))
	if err := monitor.Reconcile(context.Background(), "queued-before-start"); err != nil {
		t.Fatal(err)
	}

	saveStarted := make(chan struct{})
	releaseSave := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseSave) }) }
	defer release()
	monitor.beforeRetirementSave = func() {
		close(saveStarted)
		<-releaseSave
	}
	stopDone := make(chan bool, 1)
	go func() { stopDone <- monitor.StopWithin(50 * time.Millisecond) }()
	testutil.Wait(t, saveStarted, 5*time.Second, "retirement save did not start")
	testutil.Wait(t, stopDone, 500*time.Millisecond, "bounded stop waited for retirement filesystem I/O")
	select {
	case <-monitor.retirementDone:
		t.Fatal("retirement completed while its save was still blocked")
	default:
	}
	release()
	monitor.Stop()
}

func TestUnattemptedCallbackClearsOnlyItsExactAttempt(t *testing.T) {
	cfg := config.Default()
	client := notifier.NewClient(cfg, notifier.ProductionEndpoint, nil)
	dispatcher := notifier.NewDispatcher(client, 4, 0)
	monitor := New(cfg, &fakeHost{}, client, dispatcher)
	oldAttempt := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	newAttempt := oldAttempt.Add(time.Minute)
	failure := &state.Account{
		AccountKey:                 "claude:failure",
		Health:                     health.ReauthRequired,
		IncidentGeneration:         4,
		LastAlertAttemptAt:         newAttempt,
		LastAlertAttemptGeneration: 4,
	}
	recovery := &state.Account{
		AccountKey:            "claude:recovery",
		Health:                health.Healthy,
		IncidentGeneration:    7,
		RecoveryPendingFrom:   health.ReauthRequired,
		LastRecoveryAttemptAt: newAttempt,
	}
	monitor.data.Accounts[failure.AccountKey] = failure
	monitor.data.Accounts[recovery.AccountKey] = recovery

	monitor.deliveryCallback(failure, "failure", 3, newAttempt)(notifier.DeliveryResult{Unattempted: true})
	monitor.deliveryCallback(recovery, "recovery", 6, newAttempt)(notifier.DeliveryResult{Unattempted: true})
	monitor.deliveryCallback(failure, "failure", 4, oldAttempt)(notifier.DeliveryResult{Unattempted: true})
	monitor.deliveryCallback(recovery, "recovery", 7, oldAttempt)(notifier.DeliveryResult{Unattempted: true})
	if !failure.LastAlertAttemptAt.Equal(newAttempt) || failure.LastAlertAttemptGeneration != 4 {
		t.Fatalf("stale failure callback cleared a newer attempt: %+v", failure)
	}
	if !recovery.LastRecoveryAttemptAt.Equal(newAttempt) {
		t.Fatalf("stale recovery callback cleared a newer attempt: %+v", recovery)
	}

	monitor.deliveryCallback(failure, "failure", 4, newAttempt)(notifier.DeliveryResult{Unattempted: true})
	monitor.deliveryCallback(recovery, "recovery", 7, newAttempt)(notifier.DeliveryResult{Unattempted: true})
	if !failure.LastAlertAttemptAt.IsZero() || failure.LastAlertAttemptGeneration != 0 {
		t.Fatalf("matching failure callback did not clear its attempt: %+v", failure)
	}
	if !recovery.LastRecoveryAttemptAt.IsZero() {
		t.Fatalf("matching recovery callback did not clear its attempt: %+v", recovery)
	}
}

func TestReminderOnlyAfterInterval(t *testing.T) {
	_, mock, monitor := singleAccountMonitor(t, oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true))
	current := time.Now().UTC()
	monitor.now = func() time.Time { return current }
	if err := monitor.Reconcile(context.Background(), "failure"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	waitFor(t, 5*time.Second, func() bool { return !monitor.Snapshot().Accounts[0].LastAlertAt.IsZero() })
	current = current.Add(11 * time.Hour)
	if err := monitor.Reconcile(context.Background(), "too-soon"); err != nil {
		t.Fatal(err)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 1 {
		t.Fatal("reminder sent too soon")
	}
	current = current.Add(2 * time.Hour)
	if err := monitor.Reconcile(context.Background(), "due"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 2 })
	if !strings.Contains(mock.all(), "still unresolved") {
		t.Fatalf("reminder content missing: %s", mock.all())
	}
}

func deliveredIncident(t *testing.T, trigger string) (*fakeHost, *mockPushover, *Monitor) {
	t.Helper()
	host, mock, monitor := singleAccountMonitor(t, oauthEntry("old-index", "claude", "same@example.com", "error", "unauthorized", true))
	if err := monitor.Reconcile(t.Context(), trigger); err != nil {
		t.Fatal(err)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 1 || monitor.Snapshot().Accounts[0].LastAlertAt.IsZero() {
		t.Fatal("original incident was not delivered exactly once")
	}
	return host, mock, monitor
}

func assertAmbiguousReplacement(t *testing.T, monitor *Monitor, mock *mockPushover) {
	t.Helper()
	monitor.dispatcher.BeginDrain()
	waitForDeliveries(t, monitor)

	monitor.stateMu.RLock()
	old := monitor.data.Accounts["claude:old-index"]
	newA := monitor.data.Accounts["claude:new-index-a"]
	newB := monitor.data.Accounts["claude:new-index-b"]
	monitor.stateMu.RUnlock()
	if old == nil || old.Health != health.Removed {
		t.Fatalf("ambiguous prior account was not retained as removed: %+v", old)
	}
	if newA == nil || newA.Health != health.Healthy || newA.IncidentGeneration != 0 || newA.AlertSent {
		t.Fatalf("first duplicate inherited prior incident state: %+v", newA)
	}
	if newB == nil || newB.Health != health.Healthy || newB.IncidentGeneration != 0 || newB.AlertSent {
		t.Fatalf("second duplicate inherited prior incident state: %+v", newB)
	}
	if mock.count() != 1 {
		t.Fatalf("ambiguous duplicate identity sent a spurious recovery: %s", mock.all())
	}
}

func TestReplacementCorrelatesByExactEmailAndRecovers(t *testing.T) {
	host, mock, monitor := deliveredIncident(t, "old")

	newEntry := oauthEntry("new-index", "claude", "same@example.com", "active", "", false)
	host.set(newEntry)
	if err := monitor.Reconcile(context.Background(), "replacement"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 2 })
	rows := monitor.Snapshot().Accounts
	if len(rows) != 1 || rows[0].AuthIndex != "new-index" || rows[0].Health != health.Healthy {
		t.Fatalf("replacement was not safely correlated: %+v", rows)
	}
}

func TestReplacementUsesUniqueRuntimeIdentityWhenRosterIsLessSpecific(t *testing.T) {
	host, mock, monitor := deliveredIncident(t, "old-failure")

	rosterEntry := oauthEntry("new-index", "claude", "", "active", "", false)
	rosterEntry.Label = "replacement roster label"
	runtimeEntry := rosterEntry
	runtimeEntry.Email = "same@example.com"
	host.mu.Lock()
	host.roster = []protocol.HostAuthFileEntry{rosterEntry}
	host.runtime = map[string]protocol.HostAuthFileEntry{runtimeEntry.AuthIndex: runtimeEntry}
	host.mu.Unlock()
	if err := monitor.Reconcile(context.Background(), "runtime-enriched-replacement"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 2 })
	rows := monitor.Snapshot().Accounts
	if len(rows) != 1 || rows[0].AuthIndex != "new-index" || rows[0].Health != health.Healthy {
		t.Fatalf("unique runtime identity was not correlated: %+v", rows)
	}
}

func TestRuntimeDuplicateIdentityBlocksRosterOnlyPreCorrelation(t *testing.T) {
	host, mock, monitor := deliveredIncident(t, "old-failure")

	firstRoster := oauthEntry("new-index-a", "claude", "same@example.com", "active", "", false)
	secondRoster := oauthEntry("new-index-b", "claude", "", "active", "", false)
	secondRoster.Label = "less-specific-roster-entry"
	secondRuntime := secondRoster
	secondRuntime.Email = "same@example.com"
	host.mu.Lock()
	host.roster = []protocol.HostAuthFileEntry{firstRoster, secondRoster}
	host.runtime = map[string]protocol.HostAuthFileEntry{
		firstRoster.AuthIndex:   firstRoster,
		secondRuntime.AuthIndex: secondRuntime,
	}
	host.mu.Unlock()
	if err := monitor.Reconcile(context.Background(), "runtime-duplicate-replacements"); err != nil {
		t.Fatal(err)
	}
	assertAmbiguousReplacement(t, monitor, mock)
}

func TestDuplicateReplacementIdentityDoesNotArbitrarilyRecover(t *testing.T) {
	host, mock, monitor := deliveredIncident(t, "old-failure")

	first := oauthEntry("new-index-a", "claude", "same@example.com", "active", "", false)
	second := oauthEntry("new-index-b", "claude", "same@example.com", "active", "", false)
	host.mu.Lock()
	host.roster = []protocol.HostAuthFileEntry{first, second}
	host.runtime[first.AuthIndex] = first
	host.runtime[second.AuthIndex] = second
	host.mu.Unlock()
	if err := monitor.Reconcile(context.Background(), "duplicate-replacements"); err != nil {
		t.Fatal(err)
	}
	assertAmbiguousReplacement(t, monitor, mock)
}

func TestReplacementRuntimeFailurePreservesIncidentUntilRecovery(t *testing.T) {
	host, mock, monitor := deliveredIncident(t, "old-failure")

	monitor.stateMu.RLock()
	old := monitor.data.Accounts["claude:old-index"]
	generation := old.IncidentGeneration
	alertAt := old.LastAlertAt
	monitor.stateMu.RUnlock()

	replacement := oauthEntry("new-index", "claude", "same@example.com", "active", "", false)
	unrelated := oauthEntry("old-index", "claude", "other@example.com", "active", "", false)
	host.mu.Lock()
	host.roster = []protocol.HostAuthFileEntry{replacement, unrelated}
	host.runtime[replacement.AuthIndex] = replacement
	host.runtime[unrelated.AuthIndex] = unrelated
	host.runtimeErr[replacement.AuthIndex] = context.DeadlineExceeded
	host.mu.Unlock()
	if err := monitor.Reconcile(context.Background(), "replacement-runtime-failed"); err == nil {
		t.Fatal("expected temporary replacement runtime failure")
	}
	monitor.stateMu.RLock()
	preserved := monitor.data.Accounts["claude:new-index"]
	reused := monitor.data.Accounts["claude:old-index"]
	monitor.stateMu.RUnlock()
	if preserved == nil || preserved.Health != health.ReauthRequired || !preserved.AlertSent || preserved.IncidentGeneration != generation || !preserved.LastAlertAt.Equal(alertAt) {
		t.Fatalf("temporary replacement read failure discarded incident state: %+v", preserved)
	}
	if reused == nil || reused.Health != health.Healthy || reused.AlertSent {
		t.Fatalf("unrelated account reusing the old key inherited incident state: %+v", reused)
	}

	host.mu.Lock()
	delete(host.runtimeErr, replacement.AuthIndex)
	host.mu.Unlock()
	if err := monitor.Reconcile(context.Background(), "replacement-runtime-recovered"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 2 })
	monitor.stateMu.RLock()
	recovered := monitor.data.Accounts["claude:new-index"]
	reused = monitor.data.Accounts["claude:old-index"]
	monitor.stateMu.RUnlock()
	if recovered == nil || recovered.Health != health.Healthy || reused == nil || reused.Health != health.Healthy || !strings.Contains(mock.all(), "account recovered") {
		t.Fatalf("replacement recovery did not preserve and close the incident: recovered=%+v reused=%+v messages=%s", recovered, reused, mock.all())
	}
}

func TestHostListFailurePreservesStateAndMarksSnapshotStale(t *testing.T) {
	host, _, monitor := singleAccountMonitor(t, oauthEntry("one", "claude", "a@example.com", "active", "", false))
	if err := monitor.Reconcile(context.Background(), "healthy"); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	host.listErr = context.DeadlineExceeded
	host.mu.Unlock()
	if err := monitor.Reconcile(context.Background(), "failure"); err == nil {
		t.Fatal("expected list failure")
	}
	status := monitor.Snapshot()
	if !status.MonitoringStale || len(status.Accounts) != 1 || status.Accounts[0].Health != health.Healthy {
		t.Fatalf("state was not preserved: %+v", status)
	}
}

func TestUsageSignalIsNonBlockingAndBurstCoalesced(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry)}
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	mock := newMockPushover(t)
	synctest.Test(t, func(t *testing.T) {
		m := newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
			cfg.StartupGrace = 0
			cfg.UsageRecheckDelay = 20 * time.Millisecond
		})
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if host.listCalls != 1 {
			t.Fatalf("baseline calls=%d", host.listCalls)
		}
		produce := func(count int) {
			t.Helper()
			done := make(chan bool, 1)
			go func() {
				for range count {
					if !m.ObserveUsageFailure("one", 503) {
						done <- false
						return
					}
				}
				done <- true
			}()
			select {
			case ok := <-done:
				if !ok {
					t.Fatal("usage failure was rejected")
				}
			case <-time.After(time.Second):
				t.Fatal("usage producer blocked")
			}
		}
		produce(1)
		// Have the consumer take the first wake before producing the rest.
		synctest.Wait()
		produce(99)
		time.Sleep(3 * m.cfg.UsageRecheckDelay)
		synctest.Wait()
		if host.listCalls != 2 || len(m.signals) != 0 || len(m.pending) != 0 {
			t.Fatalf("burst caused %d scans and left %d wakes and %d pending", host.listCalls, len(m.signals), len(m.pending))
		}
	})
}

func TestRepeatedReplacementCorrelationKeepsOneLogicalAccount(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	mock := newMockPushover(t)
	monitor := newTestMonitor(t, host, mock, filepath.Join(t.TempDir(), "state.json"))

	for _, index := range []string{"index-a", "index-b", "index-a"} {
		host.set(oauthEntry(index, "claude", "same@example.com", "active", "", false))
		if err := monitor.Reconcile(context.Background(), "replacement"); err != nil {
			t.Fatal(err)
		}
	}

	rows := monitor.Snapshot().Accounts
	if len(rows) != 1 || rows[0].AuthIndex != "index-a" || rows[0].Health != health.Healthy {
		t.Fatalf("unexpected correlated account rows: %+v", rows)
	}
}

func TestOldKeyReuseDoesNotInheritUncorrelatedIncidentState(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	mock := newMockPushover(t)
	monitor := newTestMonitor(t, host, mock, filepath.Join(t.TempDir(), "state.json"))

	host.set(oauthEntry("index-x", "claude", "account-a@example.com", "error", "unauthorized", true))
	if err := monitor.Reconcile(context.Background(), "original-failure"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	waitFor(t, 5*time.Second, func() bool { return !monitor.Snapshot().Accounts[0].LastAlertAt.IsZero() })
	monitor.stateMu.RLock()
	original := monitor.data.Accounts["claude:index-x"]
	monitor.stateMu.RUnlock()

	host.set(oauthEntry("index-x", "claude", "account-c@example.com", "active", "", false))
	if err := monitor.Reconcile(context.Background(), "unrelated-key-reuse"); err != nil {
		t.Fatal(err)
	}
	monitor.stateMu.RLock()
	reused := monitor.data.Accounts["claude:index-x"]
	monitor.stateMu.RUnlock()
	if reused == nil || reused == original || reused.Health != health.Healthy || reused.AlertSent || reused.IncidentGeneration != 0 || reused.RecoveryPendingFrom != "" {
		t.Fatalf("unrelated key reuse inherited prior incident state: original=%+v reused=%+v", original, reused)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 1 {
		t.Fatalf("unrelated key reuse sent a spurious recovery: %s", mock.all())
	}
}

func TestQueuedIncidentSurvivesReplacementAndOldKeyReuse(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	mock := newMockPushover(t)
	monitor := newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
		cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
		cfg.NotificationCoalesceWindow = time.Hour
	})

	accountAOld := oauthEntry("index-x", "claude", "account-a@example.com", "error", "unauthorized", true)
	host.set(accountAOld)
	if err := monitor.Reconcile(context.Background(), "account-a-old-key"); err != nil {
		t.Fatal(err)
	}
	monitor.stateMu.RLock()
	originalAccount := monitor.data.Accounts["claude:index-x"]
	originalGeneration := originalAccount.IncidentGeneration
	monitor.stateMu.RUnlock()
	if mock.count() != 0 {
		t.Fatal("queued incident delivered before replacement correlation was exercised")
	}

	accountANew := oauthEntry("index-y", "claude", "account-a@example.com", "error", "unauthorized", true)
	accountC := oauthEntry("index-x", "claude", "account-c@example.com", "active", "", false)
	host.mu.Lock()
	host.roster = []protocol.HostAuthFileEntry{accountANew, accountC}
	host.runtime[accountANew.AuthIndex] = accountANew
	host.runtime[accountC.AuthIndex] = accountC
	host.mu.Unlock()
	if err := monitor.Reconcile(context.Background(), "replacement-and-old-key-reuse"); err != nil {
		t.Fatal(err)
	}
	monitor.stateMu.RLock()
	movedAccount := monitor.data.Accounts["claude:index-y"]
	unrelatedBeforeDelivery := monitor.data.Accounts["claude:index-x"]
	monitor.stateMu.RUnlock()
	if movedAccount == nil || movedAccount != originalAccount {
		t.Fatalf("replacement did not retain the original queued logical account: original=%p moved=%p", originalAccount, movedAccount)
	}
	if movedAccount.IncidentGeneration != originalGeneration {
		t.Fatalf("replacement changed queued incident generation: got=%d want=%d", movedAccount.IncidentGeneration, originalGeneration)
	}
	if unrelatedBeforeDelivery == nil || unrelatedBeforeDelivery == originalAccount || unrelatedBeforeDelivery.Health != health.Healthy {
		t.Fatalf("old-key reuse did not create an unrelated healthy account: %+v", unrelatedBeforeDelivery)
	}
	monitor.dispatcher.BeginDrain()

	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	waitFor(t, 5*time.Second, func() bool {
		monitor.stateMu.RLock()
		defer monitor.stateMu.RUnlock()
		account := monitor.data.Accounts["claude:index-y"]
		return account != nil && account.AlertSent
	})
	if messages := mock.all(); !strings.Contains(messages, "account-a@example.com") || strings.Contains(messages, "account-c@example.com") {
		t.Fatalf("queued incident was delivered for the wrong logical account: %s", messages)
	}
	monitor.stateMu.RLock()
	accountA := monitor.data.Accounts["claude:index-y"]
	unrelatedC := monitor.data.Accounts["claude:index-x"]
	monitor.stateMu.RUnlock()
	if accountA == nil || !accountA.AlertSent || accountA.Health != health.ReauthRequired {
		t.Fatalf("replacement account did not receive its queued delivery state: %+v", accountA)
	}
	if unrelatedC == nil || unrelatedC.AlertSent || unrelatedC.Health != health.Healthy {
		t.Fatalf("reused old key was mutated by another account's callback: %+v", unrelatedC)
	}
}

func TestStaleRecoveryCannotCorruptNewFailureIncident(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	host.set(oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true))
	mock := newMockPushover(t)
	path := filepath.Join(t.TempDir(), state.FileName)
	monitor := newTestMonitor(t, host, mock, path)
	current := time.Now().UTC()
	monitor.now = func() time.Time { return current }

	if err := monitor.Reconcile(context.Background(), "first-failure"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	waitFor(t, 5*time.Second, func() bool { return !monitor.Snapshot().Accounts[0].LastAlertAt.IsZero() })

	// Hold the recovery in collection until the next incident is established.
	monitor.Stop()
	monitor = newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
		cfg.StateFile = path
		cfg.NotificationCoalesceWindow = time.Hour
	})
	monitor.now = func() time.Time { return current }
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	if err := monitor.Reconcile(context.Background(), "recovery-queued"); err != nil {
		t.Fatal(err)
	}
	monitor.stateMu.RLock()
	account := monitor.data.Accounts["claude:one"]
	oldGeneration := account.IncidentGeneration
	monitor.stateMu.RUnlock()

	current = current.Add(time.Second)
	host.set(oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true))
	if err := monitor.Reconcile(context.Background(), "failed-again"); err != nil {
		t.Fatal(err)
	}
	monitor.deliveryCallback(account, "recovery", oldGeneration, time.Time{})(notifier.DeliveryResult{Accepted: true, At: current.Add(time.Second)})

	monitor.dispatcher.BeginDrain()
	waitForDeliveries(t, monitor)
	mock.mu.Lock()
	messages := append([]string(nil), mock.messages...)
	mock.mu.Unlock()
	if len(messages) != 2 {
		t.Fatalf("got %d deliveries, want two", len(messages))
	}
	status := monitor.Snapshot().Accounts[0]
	if status.Health != health.ReauthRequired || status.FirstDetectedAt.IsZero() {
		t.Fatalf("stale recovery corrupted current incident: %+v", status)
	}
	if second := messages[1]; strings.Contains(second, "2562047h") || !strings.HasPrefix(second, "CLIProxyAPI: Claude reauth required\n") || !strings.Contains(second, "Manual sign-in is required") || !strings.Contains(second, "a@example.com") {
		t.Fatalf("new incident message has an invalid duration or content: %s", second)
	}
}

func TestReminderInFlightIsNotQueuedTwice(t *testing.T) {
	_, mock, monitor := singleAccountMonitor(t, oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true))
	current := time.Now().UTC()
	monitor.now = func() time.Time { return current }
	if err := monitor.Reconcile(context.Background(), "failure"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() >= 1 })
	if count := mock.count(); count != 1 {
		t.Fatalf("initial failure was delivered %d times, want exactly once", count)
	}
	waitFor(t, 5*time.Second, func() bool { return !monitor.Snapshot().Accounts[0].LastAlertAt.IsZero() })

	release := mock.holdResponses()
	defer release()
	current = current.Add(13 * time.Hour)
	if err := monitor.Reconcile(context.Background(), "reminder-one"); err != nil {
		t.Fatal(err)
	}
	monitor.stateMu.RLock()
	firstAttempt := monitor.data.Accounts["claude:one"].LastAlertAttemptAt
	monitor.stateMu.RUnlock()
	if !firstAttempt.Equal(current) {
		t.Fatal("first reminder did not register its attempt")
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 2 })
	current = current.Add(time.Minute)
	if err := monitor.Reconcile(context.Background(), "reminder-two"); err != nil {
		t.Fatal(err)
	}
	monitor.stateMu.RLock()
	secondAttempt := monitor.data.Accounts["claude:one"].LastAlertAttemptAt
	monitor.stateMu.RUnlock()
	if !secondAttempt.Equal(firstAttempt) {
		t.Fatalf("duplicate in-flight reminder was queued: first=%s second=%s", firstAttempt, secondAttempt)
	}
	release()
	waitForDeliveries(t, monitor)
	if strings.Count(mock.all(), "incident still unresolved") != 1 {
		t.Fatal("expected exactly one reminder entry")
	}
	if count := mock.count(); count != 2 {
		t.Fatalf("reminder was delivered %d times total, want exactly twice", count)
	}
}

func TestStateLoadWaitsForDiscoveredAuthDirectory(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	mock := newMockPushover(t)
	authDir := t.TempDir()
	statePath := state.DefaultPath(authDir)
	data := state.NewData()
	firstDetected := time.Now().UTC().Add(-time.Hour)
	data.Accounts["claude:one"] = &state.Account{
		AccountKey:         "claude:one",
		Provider:           "claude",
		AuthIndex:          "one",
		Label:              "a@example.com",
		Health:             health.ReauthRequired,
		FirstDetectedAt:    firstDetected,
		AlertSent:          true,
		IncidentGeneration: 7,
	}
	if err := (state.Store{Path: statePath}).Save(data); err != nil {
		t.Fatal(err)
	}
	monitor := newTestMonitor(t, host, mock, "")
	if err := monitor.Reconcile(context.Background(), "empty-roster"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().StateFileHealth; got != "waiting_for_auth_path" {
		t.Fatalf("state health=%q, want waiting_for_auth_path", got)
	}

	entry := oauthEntry("one", "claude", "a@example.com", "active", "", false)
	entry.Path = filepath.Join(authDir, "claude-one.json")
	host.set(entry)
	if err := monitor.Reconcile(context.Background(), "auth-discovered"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	status := monitor.Snapshot()
	if status.StateFile != statePath || status.Accounts[0].Health != health.Healthy || !strings.Contains(mock.all(), "account recovered") {
		t.Fatalf("persisted incident was not loaded from discovered auth directory: status=%+v messages=%s", status, mock.all())
	}
}

func TestStateLoadIgnoresOwnStateFileInRoster(t *testing.T) {
	// Regression for the nesting bug: CPA lists the plugin's own state file as
	// an "Other" auth entry sorted ahead of real credentials. That entry must
	// not seed auth-directory detection, and a legacy state.json (including the
	// nested copies the bug produced) must be adopted and cleaned up.
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	mock := newMockPushover(t)
	authDir := t.TempDir()
	stateDir := filepath.Join(authDir, ".plugin-state", "account-health-pushover")
	nestedDir := filepath.Join(stateDir, ".plugin-state", "account-health-pushover")
	legacy := state.NewData()
	legacy.Accounts["claude:one"] = &state.Account{
		AccountKey:         "claude:one",
		Provider:           "claude",
		AuthIndex:          "one",
		Label:              "a@example.com",
		Health:             health.ReauthRequired,
		FirstDetectedAt:    time.Now().UTC().Add(-time.Hour),
		AlertSent:          true,
		IncidentGeneration: 7,
	}
	for _, dir := range []string{stateDir, nestedDir} {
		if err := (state.Store{Path: filepath.Join(dir, state.LegacyFileName)}).Save(legacy); err != nil {
			t.Fatal(err)
		}
	}
	monitor := newTestMonitor(t, host, mock, "")

	stateEntry := protocol.HostAuthFileEntry{
		Name:   ".plugin-state/account-health-pushover/state.json",
		Type:   "",
		Source: "file",
		Path:   filepath.Join(stateDir, state.LegacyFileName),
	}
	host.mu.Lock()
	host.roster = []protocol.HostAuthFileEntry{stateEntry}
	host.mu.Unlock()
	if err := monitor.Reconcile(context.Background(), "state-only-roster"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().StateFileHealth; got != "waiting_for_auth_path" {
		t.Fatalf("state-only roster: health=%q, want waiting_for_auth_path", got)
	}

	entry := oauthEntry("one", "claude", "a@example.com", "active", "", false)
	entry.Path = filepath.Join(authDir, "claude-one.json")
	host.mu.Lock()
	host.roster = []protocol.HostAuthFileEntry{stateEntry, entry}
	host.runtime[entry.AuthIndex] = entry
	host.mu.Unlock()
	if err := monitor.Reconcile(context.Background(), "auth-discovered"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	status := monitor.Snapshot()
	if status.StateFile != state.DefaultPath(authDir) {
		t.Fatalf("state path %q derived from plugin-state entry", status.StateFile)
	}
	if status.StateFileHealth != "healthy" || len(status.Warnings) != 0 {
		t.Fatalf("status=%+v", status)
	}
	if status.Accounts[0].Health != health.Healthy || !strings.Contains(mock.all(), "account recovered") {
		t.Fatalf("legacy incident was not migrated: status=%+v messages=%s", status, mock.all())
	}
	if _, err := os.Stat(filepath.Join(stateDir, ".plugin-state")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nested legacy tree remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, state.LegacyFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy state.json remains: %v", err)
	}
	if _, err := os.Stat(status.StateFile); err != nil {
		t.Fatalf("new state file missing: %v", err)
	}
}

func TestStateFileInsideAuthDirWithJSONNameWarns(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	mock := newMockPushover(t)
	authDir := t.TempDir()
	entry := oauthEntry("one", "claude", "a@example.com", "active", "", false)
	entry.Path = filepath.Join(authDir, "claude-one.json")
	host.set(entry)
	monitor := newTestMonitor(t, host, mock, filepath.Join(authDir, "custom", "state.json"))
	if err := monitor.Reconcile(context.Background(), "test"); err != nil {
		t.Fatal(err)
	}
	status := monitor.Snapshot()
	if len(status.Warnings) != 1 || !strings.Contains(status.Warnings[0], "auth directory") {
		t.Fatalf("warnings=%v", status.Warnings)
	}
	if err := monitor.Reconcile(context.Background(), "again"); err != nil {
		t.Fatal(err)
	}
	if got := len(monitor.Snapshot().Warnings); got != 1 {
		t.Fatalf("warning duplicated: %d", got)
	}
}

func TestConfiguredDisabledAndRemovedNotifications(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	host.set(oauthEntry("one", "codex", "a@example.com", "active", "", false))
	mock := newMockPushover(t)
	monitor := newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
		cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
		cfg.NotificationCoalesceWindow = 0
		cfg.NotifyDisabled = true
		cfg.NotifyRemoved = true
		cfg.RemovedStateRetention = 0
	})
	if err := monitor.Reconcile(context.Background(), "healthy"); err != nil {
		t.Fatal(err)
	}
	disabled := oauthEntry("one", "codex", "a@example.com", "disabled", "", false)
	disabled.Disabled = true
	host.set(disabled)
	if err := monitor.Reconcile(context.Background(), "disabled"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	host.mu.Lock()
	host.roster = nil
	host.mu.Unlock()
	if err := monitor.Reconcile(context.Background(), "removed"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 2 })
	if !strings.Contains(mock.all(), "disabled") || !strings.Contains(mock.all(), "removed") {
		t.Fatalf("configured informational notifications missing: %s", mock.all())
	}
}

func TestFailureMessageUsesConfiguredPriorityAndManagementURL(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	host.set(oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true))
	mock := newMockPushover(t)
	monitor := newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
		cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
		cfg.NotificationCoalesceWindow = 0
		cfg.FailurePriority = -1
		cfg.ManagementURL = "https://cpa.example.test/management"
	})
	if err := monitor.Reconcile(context.Background(), "failure"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	if mock.lastPriority() != "-1" || !strings.Contains(mock.all(), "Management: https://cpa.example.test/management") {
		t.Fatalf("priority=%q message=%s", mock.lastPriority(), mock.all())
	}
}

func TestStructured429NeverBecomesCredentialFailure(t *testing.T) {
	entry := oauthEntry("one", "claude", "a@example.com", "error", `{"opaque":"raw provider response"}`, true)
	entry.NextRetryAfter = time.Now().UTC().Add(time.Hour)
	host, mock, monitor := singleAccountMonitor(t, entry)
	current := time.Now().UTC()
	monitor.now = func() time.Time { return current }
	monitor.ObserveUsageFailure("one", 429)
	if err := monitor.Reconcile(context.Background(), "429"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().Accounts[0]; got.Health != health.QuotaLimited || got.ReasonCode != string(health.ReasonHTTP429Quota) {
		t.Fatalf("429 classification=%+v", got)
	}
	current = current.Add(30 * time.Minute)
	entry.NextRetryAfter = current.Add(time.Hour)
	host.set(entry)
	monitor.ObserveUsageFailure("one", 429)
	if err := monitor.Reconcile(context.Background(), "429-still-limited"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().Accounts[0].Health; got != health.QuotaLimited {
		t.Fatalf("429 promoted to %q", got)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 0 {
		t.Fatalf("quota limitation sent a credential alert: %s", mock.all())
	}
}

func TestAvailableModelSuccessClears429WithoutPromotingResidualError(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	entry := oauthEntry("one", "claude", "a@example.com", "error", `{"model":"fable","status":"quota"}`, true)
	host.set(entry)
	mock := newMockPushover(t)
	monitor := newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
		cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
		cfg.NotificationCoalesceWindow = 0
		cfg.TransientConfirmAfter = 10 * time.Minute
	})
	current := time.Now().UTC()
	monitor.now = func() time.Time { return current }
	monitor.ObserveUsageFailure("one", 429)
	if err := monitor.Reconcile(context.Background(), "fable-429"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().Accounts[0].Health; got != health.QuotaLimited {
		t.Fatalf("initial model-scoped 429 health=%q", got)
	}

	current = current.Add(time.Minute)
	entry.Unavailable = false
	entry.StatusMessage = `{"model":"fable","status":"quota","opus":"succeeded"}`
	entry.UpdatedAt = current
	entry.Success = 1
	host.set(entry)
	if err := monitor.Reconcile(context.Background(), "opus-success"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().Accounts[0]; got.Health != health.Suspect || got.ReasonCode != string(health.ReasonAvailableResidualError) {
		t.Fatalf("available residual status=%+v", got)
	}

	current = current.Add(11 * time.Minute)
	entry.UpdatedAt = current
	host.set(entry)
	if err := monitor.Reconcile(context.Background(), "residual-still-present"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().Accounts[0]; got.Health != health.Suspect || got.ReasonCode != string(health.ReasonAvailableResidualError) {
		t.Fatalf("available residual error promoted to account failure: %+v", got)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 0 {
		t.Fatalf("available residual model error sent an account alert: %s", mock.all())
	}
}

func TestRequest401RequiresConfirmationAndRefreshSuccessWins(t *testing.T) {
	_, mock, monitor := singleAccountMonitor(t, oauthEntry("one", "claude", "a@example.com", "active", "", false))
	current := time.Now().UTC()
	monitor.now = func() time.Time { return current }
	monitor.ObserveUsageFailure("one", 401)
	if err := monitor.Reconcile(context.Background(), "refresh-completed"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().Accounts[0].Health; got != health.Healthy {
		t.Fatalf("successful CPA refresh did not override request 401: %q", got)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 0 {
		t.Fatal("single recovered request 401 sent an alert")
	}
}

func TestPersistentRequest401ConfirmsAsReauthRequired(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	entry := oauthEntry("one", "codex", "a@example.com", "error", `{"raw":"401 response"}`, true)
	mock := newMockPushover(t)
	monitor := newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
		cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
		cfg.NotificationCoalesceWindow = 0
		cfg.UnauthorizedConfirmAfter = time.Minute
	})
	current := time.Now().UTC()
	monitor.now = func() time.Time { return current }
	entry.NextRetryAfter = current.Add(5 * time.Minute)
	host.set(entry)
	monitor.ObserveUsageFailure("one", 401)
	if err := monitor.Reconcile(context.Background(), "first-401"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().Accounts[0].Health; got != health.Suspect {
		t.Fatalf("first 401 health=%q", got)
	}
	current = current.Add(time.Minute + time.Second)
	entry.NextRetryAfter = current.Add(5 * time.Minute)
	host.set(entry)
	monitor.ObserveUsageFailure("one", 401)
	if err := monitor.Reconcile(context.Background(), "confirmed-401"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	if got := monitor.Snapshot().Accounts[0]; got.Health != health.ReauthRequired || got.ReasonCode != string(health.ReasonPersistentUnauthorized) {
		t.Fatalf("persistent 401 status=%+v", got)
	}

	current = current.Add(30 * time.Second)
	entry.NextRetryAfter = current.Add(5 * time.Minute)
	host.set(entry)
	monitor.ObserveUsageFailure("one", 401)
	if err := monitor.Reconcile(context.Background(), "still-confirmed-401"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().Accounts[0].Health; got != health.ReauthRequired {
		t.Fatalf("confirmed 401 regressed to %q", got)
	}

	current = current.Add(3 * time.Minute)
	if err := monitor.Reconcile(context.Background(), "401-evidence-expired"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().Accounts[0].Health; got != health.ReauthRequired {
		t.Fatalf("ambiguous cooldown observation cleared confirmed reauth state: %q", got)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 1 {
		t.Fatalf("stable confirmed 401 duplicated its alert: %s", mock.all())
	}
}

func TestUnknownFutureCooldownNeverPromotes(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	entry := oauthEntry("one", "claude", "a@example.com", "error", `{"raw":"unknown body"}`, true)
	mock := newMockPushover(t)
	monitor := newTestMonitor(t, host, mock, filepath.Join(t.TempDir(), "state.json"))
	current := time.Now().UTC()
	monitor.now = func() time.Time { return current }
	entry.NextRetryAfter = current.Add(24 * time.Hour)
	host.set(entry)
	if err := monitor.Reconcile(context.Background(), "unknown-cooldown"); err != nil {
		t.Fatal(err)
	}
	current = current.Add(12 * time.Hour)
	if err := monitor.Reconcile(context.Background(), "unknown-cooldown-later"); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Snapshot().Accounts[0]; got.Health != health.Suspect || got.ReasonCode != string(health.ReasonCooldownActive) {
		t.Fatalf("unknown cooldown status=%+v", got)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 0 {
		t.Fatalf("unknown cooldown promoted and alerted: %s", mock.all())
	}
}

func TestChangingSuspicionClassResetsConfirmationClock(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	entry := oauthEntry("one", "claude", "a@example.com", "error", `{"raw":"failure"}`, true)
	host.set(entry)
	mock := newMockPushover(t)
	monitor := newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
		cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
		cfg.TransientConfirmAfter = 10 * time.Minute
		cfg.UnauthorizedConfirmAfter = time.Minute
	})
	current := time.Now().UTC()
	monitor.now = func() time.Time { return current }
	monitor.ObserveUsageFailure("one", 503)
	if err := monitor.Reconcile(context.Background(), "503"); err != nil {
		t.Fatal(err)
	}
	current = current.Add(9*time.Minute + 59*time.Second)
	entry.NextRetryAfter = current.Add(5 * time.Minute)
	host.set(entry)
	monitor.ObserveUsageFailure("one", 401)
	if err := monitor.Reconcile(context.Background(), "401"); err != nil {
		t.Fatal(err)
	}
	monitor.stateMu.RLock()
	account := *monitor.data.Accounts["claude:one"]
	monitor.stateMu.RUnlock()
	if account.Health != health.Suspect || account.SuspectClass != health.ConfirmationUnauthorized || !account.SuspectSince.Equal(current) {
		t.Fatalf("suspicion clock did not reset: %+v", account)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 0 {
		t.Fatal("changed suspicion class immediately alerted")
	}
}

func TestChangingReasonWithinTransientClassDoesNotResetConfirmation(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	entry := oauthEntry("one", "claude", "a@example.com", "error", `{"raw":"failure"}`, true)
	host.set(entry)
	mock := newMockPushover(t)
	monitor := newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
		cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
		cfg.TransientConfirmAfter = 10 * time.Minute
		cfg.NotificationCoalesceWindow = 0
	})
	current := time.Now().UTC()
	monitor.now = func() time.Time { return current }
	monitor.ObserveUsageFailure("one", 503)
	if err := monitor.Reconcile(context.Background(), "503"); err != nil {
		t.Fatal(err)
	}

	current = current.Add(9*time.Minute + 59*time.Second)
	monitor.ObserveUsageFailure("one", 502)
	if err := monitor.Reconcile(context.Background(), "502-same-class"); err != nil {
		t.Fatal(err)
	}
	monitor.stateMu.RLock()
	suspectSince := monitor.data.Accounts["claude:one"].SuspectSince
	monitor.stateMu.RUnlock()
	if !suspectSince.Equal(current.Add(-9*time.Minute - 59*time.Second)) {
		t.Fatalf("same-class reason change reset confirmation clock to %s", suspectSince)
	}

	current = current.Add(2 * time.Second)
	monitor.ObserveUsageFailure("one", 502)
	if err := monitor.Reconcile(context.Background(), "502-confirmed"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 1 })
	if got := monitor.Snapshot().Accounts[0]; got.Health != health.CredentialDown || got.ReasonCode != string(health.ReasonPersistentHTTP502) {
		t.Fatalf("same-class persistent outage did not confirm: %+v", got)
	}
}

func TestLoopRunsStartupAndPeriodicReconciliations(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	mock := newMockPushover(t)
	monitor := newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
		cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
		cfg.StartupGrace = 0
		cfg.ScanInterval = 20 * time.Millisecond
	})
	waitFor(t, 5*time.Second, func() bool {
		host.mu.Lock()
		defer host.mu.Unlock()
		return host.listCalls >= 3
	})
	var status Status
	waitFor(t, 5*time.Second, func() bool {
		status = monitor.Snapshot()
		return !status.LastScan.IsZero() && !status.NextScan.IsZero() && status.NextScan.After(status.LastScan)
	})
	monitor.Stop()
	if mock.count() != 0 {
		t.Fatalf("healthy periodic scans sent notifications: %s", mock.all())
	}
}

func TestUsageSignalCannotBypassStartupGrace(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	host.set(oauthEntry("one", "claude", "a@example.com", "active", "", false))
	mock := newMockPushover(t)
	monitor := newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
		cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
		cfg.StartupGrace = 150 * time.Millisecond
		cfg.UsageRecheckDelay = 20 * time.Millisecond
	})
	monitor.ObserveUsageFailure("one", 401)
	time.Sleep(50 * time.Millisecond)
	host.mu.Lock()
	beforeGrace := host.listCalls
	host.mu.Unlock()
	if beforeGrace != 0 {
		t.Fatalf("usage signal bypassed startup grace with %d scans", beforeGrace)
	}
	waitFor(t, 5*time.Second, func() bool {
		host.mu.Lock()
		defer host.mu.Unlock()
		return host.listCalls == 1
	})
}

type concurrencyHost struct {
	entries  []protocol.HostAuthFileEntry
	mu       sync.Mutex
	calls    map[string]int
	inFlight int
	max      int
	started  chan string
	release  chan struct{}
}

func (h *concurrencyHost) ListAuth(context.Context) ([]protocol.HostAuthFileEntry, error) {
	return append([]protocol.HostAuthFileEntry(nil), h.entries...), nil
}

func (h *concurrencyHost) GetRuntime(ctx context.Context, authIndex string) (protocol.HostAuthFileEntry, error) {
	h.mu.Lock()
	h.inFlight++
	if h.inFlight > h.max {
		h.max = h.inFlight
	}
	h.calls[authIndex]++
	var entry protocol.HostAuthFileEntry
	for _, candidate := range h.entries {
		if candidate.AuthIndex == authIndex {
			entry = candidate
			break
		}
	}
	h.mu.Unlock()
	h.started <- authIndex
	select {
	case <-ctx.Done():
		return protocol.HostAuthFileEntry{}, ctx.Err()
	case <-h.release:
	}
	h.mu.Lock()
	h.inFlight--
	h.mu.Unlock()
	return entry, nil
}

func (h *concurrencyHost) Log(context.Context, string, string, map[string]any) {}

func TestReconcileManyAccountsRespectsConcurrencyLimit(t *testing.T) {
	entries := make([]protocol.HostAuthFileEntry, 17)
	for i := range entries {
		entries[i] = oauthEntry(fmt.Sprintf("account-%02d", i), "claude", fmt.Sprintf("user-%02d@example.com", i), "active", "", false)
	}
	host := &concurrencyHost{entries: entries, calls: make(map[string]int), started: make(chan string, len(entries)), release: make(chan struct{})}
	mock := newMockPushover(t)
	cfg := config.Default()
	cfg.Enabled = true
	cfg.StartupGrace = 24 * time.Hour
	cfg.ScanInterval = 24 * time.Hour
	cfg.StateFile = filepath.Join(t.TempDir(), "state.json")
	cfg.MaxConcurrentChecks = 3
	cfg.NotificationCoalesceWindow = 0
	client := notifier.NewClient(cfg, mock.endpoint, mock.server.Client())
	dispatcher := notifier.NewDispatcher(client, 64, 0)
	monitor := New(cfg, host, client, dispatcher)
	monitor.Start()
	t.Cleanup(monitor.Stop)
	release := sync.OnceFunc(func() { close(host.release) })
	defer release()
	done := make(chan error, 1)
	go func() { done <- monitor.Reconcile(context.Background(), "many") }()
	for i := 0; i < cfg.MaxConcurrentChecks; i++ {
		select {
		case <-host.started:
		case <-time.After(5 * time.Second):
			t.Fatal("concurrent runtime reads did not start")
		}
	}
	host.mu.Lock()
	maxBeforeRelease := host.max
	host.mu.Unlock()
	if maxBeforeRelease != cfg.MaxConcurrentChecks {
		t.Fatalf("max concurrency before release=%d want=%d", maxBeforeRelease, cfg.MaxConcurrentChecks)
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("many-account reconciliation did not finish")
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.max > cfg.MaxConcurrentChecks || len(host.calls) != len(entries) {
		t.Fatalf("max=%d calls=%d want max<=%d calls=%d", host.max, len(host.calls), cfg.MaxConcurrentChecks, len(entries))
	}
	for index, count := range host.calls {
		if count != 1 {
			t.Fatalf("account %s checked %d times", index, count)
		}
	}
	if rows := monitor.Snapshot().Accounts; len(rows) != len(entries) {
		t.Fatalf("status rows=%d want=%d", len(rows), len(entries))
	}
}

func TestIndependentAccountsEachAlertOnce(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	for _, entry := range []protocol.HostAuthFileEntry{
		oauthEntry("one", "claude", "one@example.com", "error", "unauthorized", true),
		oauthEntry("two", "claude", "two@example.com", "error", "invalid_grant", true),
		oauthEntry("three", "codex", "three@example.com", "active", "", false),
	} {
		host.roster = append(host.roster, entry)
		host.runtime[entry.AuthIndex] = entry
	}
	mock := newMockPushover(t)
	monitor := newTestMonitor(t, host, mock, filepath.Join(t.TempDir(), "state.json"))
	if err := monitor.Reconcile(context.Background(), "many-incidents"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return mock.count() == 2 })
	waitFor(t, 5*time.Second, func() bool {
		rows := monitor.Snapshot().Accounts
		return len(rows) == 3 && !rows[0].LastAlertAt.IsZero() && !rows[1].LastAlertAt.IsZero()
	})
	if err := monitor.Reconcile(context.Background(), "unchanged"); err != nil {
		t.Fatal(err)
	}
	waitForDeliveries(t, monitor)
	if mock.count() != 2 {
		t.Fatalf("independent unchanged incidents duplicated: %s", mock.all())
	}
}

func TestMonitorLogsAndStateExcludeSecretSentinels(t *testing.T) {
	accountSecret := "RAW-ACCOUNT-SECRET-SENTINEL"
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	entry := oauthEntry("one", "claude", "safe@example.com", "active", "", false)
	entry.Account = accountSecret
	host.set(entry)
	mock := newMockPushover(t)
	statePath := filepath.Join(t.TempDir(), "state.json")
	monitor := newTestMonitor(t, host, mock, statePath)
	if err := monitor.Reconcile(context.Background(), "secret-check"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "claude:one") {
		t.Fatal("state fixture is unexpectedly empty")
	}
	for _, secret := range []string{accountSecret, testAppToken, testUserKey} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("state leaked secret sentinel %q", secret)
		}
	}

	blockingParent := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockingParent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	failing := newTestMonitor(t, host, mock, filepath.Join(blockingParent, "state.json"))
	if err := failing.Reconcile(t.Context(), "unreadable"); err != nil {
		t.Fatal(err)
	}
	if got := failing.Snapshot().StateFileHealth; got != "load_error_in_memory_only" {
		t.Fatalf("state health=%s", got)
	}
	host.mu.Lock()
	logs, err := json.Marshal(host.logs)
	warned := false
	for _, entry := range host.logs {
		if entry.Level == "warn" && strings.Contains(entry.Message, "state could not be loaded") {
			warned = true
		}
	}
	host.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if !warned {
		t.Fatal("expected an explicit state load warning")
	}
	for _, secret := range []string{accountSecret, testAppToken, testUserKey} {
		if strings.Contains(string(logs), secret) {
			t.Fatalf("logs leaked secret sentinel %q: %s", secret, logs)
		}
	}
}

func TestRemovalRestartsConfirmationWithAndWithoutReload(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%t", restart), func(t *testing.T) {
			host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry)}
			mock := newMockPushover(t)
			path := filepath.Join(t.TempDir(), state.FileName)
			now := time.Now().UTC()
			start := func() *Monitor {
				m := newTestMonitor(t, host, mock, path)
				m.now = func() time.Time { return now }
				return m
			}
			m := start()
			entry := oauthEntry("one", "claude", "a@example.com", "error", "", true)
			observe := func() {
				t.Helper()
				host.set(entry)
				m.ObserveUsageFailure("one", 503)
				if err := m.Reconcile(t.Context(), "503"); err != nil {
					t.Fatal(err)
				}
				waitForDeliveries(t, m)
				if row := m.Snapshot().Accounts[0]; row.Health != health.Suspect || mock.count() != 0 {
					t.Fatalf("fresh 503 produced %q with %d alerts", row.Health, mock.count())
				}
			}
			observe()
			host.roster = nil
			if err := m.Reconcile(t.Context(), "removed"); err != nil {
				t.Fatal(err)
			}
			if restart {
				m.Stop()
				m = start()
			}
			now = now.Add(11 * time.Minute)
			observe()
		})
	}
}

func TestFailedReplacementDoesNotCancelRemovalExpiry(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry), runtimeErr: make(map[string]error)}
	mock := newMockPushover(t)
	m := newTestMonitor(t, host, mock, filepath.Join(t.TempDir(), state.FileName))
	now := time.Now().UTC()
	m.now = func() time.Time { return now }
	host.set(oauthEntry("old", "claude", "a@example.com", "active", "", false))
	if err := m.Reconcile(t.Context(), "first"); err != nil {
		t.Fatal(err)
	}
	host.roster = nil
	if err := m.Reconcile(t.Context(), "removed"); err != nil {
		t.Fatal(err)
	}
	removedAt := now
	now = now.Add(time.Hour)
	host.set(oauthEntry("new", "claude", "a@example.com", "active", "", false))
	host.runtimeErr["new"] = context.DeadlineExceeded
	if err := m.Reconcile(t.Context(), "failed"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v", err)
	}
	if rows := m.Snapshot().Accounts; len(rows) != 1 || rows[0].Health != health.Removed || !rows[0].RemovedAt.Equal(removedAt) {
		t.Errorf("lost removal date after failed read: %+v", rows)
	}
	host.roster = nil
	now = removedAt.Add(m.cfg.RemovedStateRetention)
	if err := m.Reconcile(t.Context(), "expired"); err != nil {
		t.Fatal(err)
	}
	if len(m.Snapshot().Accounts) != 0 {
		t.Fatal("removed account retained beyond its expiry")
	}
}

func TestRejectedRecoveryObeysCurrentPolicyAndRetryDelay(t *testing.T) {
	for _, scenario := range []string{"disable and re-enable", "healthy transitions", "direct quota recovery"} {
		t.Run(scenario, func(t *testing.T) {
			host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry)}
			mock := newMockPushover(t)
			path := filepath.Join(t.TempDir(), state.FileName)
			now := time.Now().UTC()
			start := func(notify bool) *Monitor {
				m := newConfiguredTestMonitor(t, host, mock, func(cfg *config.Config) {
					cfg.StateFile = path
					cfg.NotifyRecovery = notify
					cfg.NotificationCoalesceWindow = 0
				})
				m.now = func() time.Time { return now }
				return m
			}
			m := start(true)
			scan := func(entry protocol.HostAuthFileEntry, want int) *state.Account {
				t.Helper()
				host.set(entry)
				if err := m.Reconcile(t.Context(), "test"); err != nil {
					t.Fatal(err)
				}
				waitForDeliveries(t, m)
				if mock.count() != want {
					t.Fatalf("got %d deliveries, want %d", mock.count(), want)
				}
				data, err := (state.Store{Path: path}).Load()
				if err != nil || data.Accounts["claude:one"] == nil {
					t.Fatalf("missing state, err=%v", err)
				}
				return data.Accounts["claude:one"]
			}
			failed := oauthEntry("one", "claude", "a@example.com", "error", "unauthorized", true)
			healthy := oauthEntry("one", "claude", "a@example.com", "active", "", false)
			limited := oauthEntry("one", "claude", "a@example.com", "error", "quota exhausted", true)
			scan(failed, 1)
			if scenario == "direct quota recovery" {
				if a := scan(limited, 2); a.Health != health.QuotaLimited || a.LastRecoveryAt.IsZero() {
					t.Fatalf("direct recovery not accepted: %+v", a)
				}
				return
			}
			mock.respond(http.StatusBadRequest, `{"status":0}`)
			rejected := scan(healthy, 2)
			if rejected.RecoveryPendingFrom != health.ReauthRequired || !rejected.LastRecoveryAttemptAt.Equal(now) {
				t.Fatalf("missing pending attempt: %+v", rejected)
			}
			mock.respond(http.StatusOK, `{"status":1}`)
			if scenario == "disable and re-enable" {
				m.Stop()
				now = now.Add(notificationRetryAfter)
				m = start(false)
				if a := scan(healthy, 2); a.RecoveryPendingFrom != "" || a.AlertSent || !a.LastRecoveryAttemptAt.IsZero() {
					t.Fatalf("disabled recovery retained: %+v", a)
				}
				m.Stop()
				now = now.Add(notificationRetryAfter)
				m = start(true)
				scan(healthy, 2)
				return
			}
			now = now.Add(time.Minute)
			if a := scan(limited, 2); a.RecoveryPendingFrom != health.ReauthRequired || !a.LastRecoveryAttemptAt.Equal(rejected.LastRecoveryAttemptAt) {
				t.Fatalf("retry changed early: %+v", a)
			}
			now = rejected.LastRecoveryAttemptAt.Add(notificationRetryAfter)
			if a := scan(healthy, 3); a.RecoveryPendingFrom != "" || a.LastRecoveryAt.IsZero() {
				t.Fatalf("retry failed: %+v", a)
			}
			scan(healthy, 3)
		})
	}
}

func TestUnsupportedRuntimeProviderPreservesKnownRow(t *testing.T) {
	host := &fakeHost{runtime: make(map[string]protocol.HostAuthFileEntry)}
	entry := oauthEntry("one", "claude", "a@example.com", "active", "", false)
	host.set(entry)
	mock := newMockPushover(t)
	m := newTestMonitor(t, host, mock, filepath.Join(t.TempDir(), state.FileName))
	if err := m.Reconcile(t.Context(), "known"); err != nil {
		t.Fatal(err)
	}
	host.runtime["one"] = oauthEntry("one", "unknown", "a@example.com", "error", "unauthorized", true)
	if err := m.Reconcile(t.Context(), "unknown provider"); err == nil {
		t.Fatal("unregistered provider classified")
	}
	waitForDeliveries(t, m)
	status := m.Snapshot()
	if !status.MonitoringStale || len(status.Accounts) != 1 || status.Accounts[0].Provider != "claude" || status.Accounts[0].Health != health.Healthy || mock.count() != 0 {
		t.Fatal("unregistered provider changed the account or sent an alert")
	}
}

func TestReplacementMovesPreserveUniqueOwnership(t *testing.T) {
	for _, tc := range []struct {
		name         string
		destinations [2]string
		conflict     bool
		want         [3]string
	}{
		{"swap", [2]string{"b", "a"}, false, [3]string{"b", "a", "c"}},
		{"free end", [2]string{"b", "d"}, false, [3]string{"b", "d", "c"}},
		{"occupied end", [2]string{"b", "c"}, false, [3]string{"a", "b", "c"}},
		{"contradictory runtime", [2]string{"b", "d"}, true, [3]string{"a", "b", "c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Monitor{data: state.NewData()}
			var original []*state.Account
			var candidates []protocol.HostAuthFileEntry
			counts := map[string]int{}
			runtime := map[string]string{}
			for i, id := range []string{"a", "b", "c"} {
				entry := oauthEntry(id, "claude", id+"@example.com", "active", "", false)
				identity := health.IdentityFingerprint(entry)
				key := health.AccountKey(entry.Provider, id)
				row := &state.Account{AccountKey: key, Provider: entry.Provider, AuthIndex: id, Identity: identity}
				m.data.Accounts[key] = row
				original = append(original, row)
				if i < len(tc.destinations) {
					entry.AuthIndex = tc.destinations[i]
					candidates = append(candidates, entry)
					counts[identityCountKey(entry.Provider, identity)] = 1
				}
			}
			if tc.conflict {
				runtime["claude:d"] = original[2].Identity
			}
			m.correlateReplacementCandidates(candidates, counts, runtime)
			if len(m.data.Accounts) != 3 {
				t.Fatalf("retained %d accounts", len(m.data.Accounts))
			}
			for i, id := range tc.want {
				key := "claude:" + id
				row := original[i]
				if m.data.Accounts[key] != row || row.AccountKey != key || row.AuthIndex != id || !m.accountCurrentLocked(row) {
					t.Errorf("account %d should own %q", i, key)
				}
				copy := *row
				if m.accountCurrentLocked(&copy) {
					t.Error("unrelated pointer accepted for the current key")
				}
			}
		})
	}
}

func TestStopWithinReportsDrainAtReturn(t *testing.T) {
	mock := newMockPushover(t)
	idleMonitor := func(t *testing.T) *Monitor {
		t.Helper()
		cfg := config.Default()
		client := notifier.NewClient(cfg, mock.endpoint, mock.server.Client())
		m := New(cfg, &fakeHost{}, client, notifier.NewDispatcher(client, 1, 0))
		t.Cleanup(m.Stop)
		return m
	}
	for _, budget := range []time.Duration{-time.Millisecond, 0, 20 * time.Millisecond} {
		t.Run(budget.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := idleMonitor(t)
				if !m.beginOperation() {
					t.Fatal("operation not admitted")
				}
				drained := m.StopWithin(budget)
				m.operations.Done()
				if drained {
					t.Fatal("reported drain with an operation still admitted")
				}
				m.Stop()
				if !m.StopWithin(budget) {
					t.Fatal("already closed drain channel missed")
				}
			})
		})
	}
	t.Run("operation finishes during dispatcher drain", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			m := idleMonitor(t)
			if !m.dispatcher.Enqueue(notifier.Job{}) || !m.beginOperation() {
				t.Fatal("work not admitted")
			}
			// The 20ms budget reserves 10ms for operations and then waits
			// another 5ms on this deliberately unstarted dispatcher.
			go func() { time.Sleep(12 * time.Millisecond); m.operations.Done() }()
			if !m.StopWithin(20 * time.Millisecond) {
				t.Fatal("missed drain during dispatcher retirement")
			}
		})
	})
}
