package notifier

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/config"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/testutil"
)

func configuredTestConfig(t *testing.T) config.Config {
	t.Helper()
	t.Setenv(config.DefaultAppTokenEnv, strings.Repeat("A", 30))
	t.Setenv(config.DefaultUserKeyEnv, strings.Repeat("B", 30))
	cfg := config.Default()
	cfg.HTTPTimeout = time.Second
	return cfg
}

func fixedResponseClient(t *testing.T, status int, body string) (*Client, *atomic.Int32) {
	t.Helper()
	cfg := configuredTestConfig(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return NewClient(cfg, server.URL, server.Client()), &calls
}

func requireBoundedStop(t *testing.T, d *Dispatcher, message string) {
	t.Helper()
	returned := make(chan struct{})
	go func() {
		d.Stop()
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal(message)
	}
}

func stuckDispatcher(t *testing.T, budget time.Duration) (*Dispatcher, <-chan struct{}, func()) {
	t.Helper()
	client := NewClient(configuredTestConfig(t), ProductionEndpoint, &http.Client{Transport: &failingRoundTripper{}})
	sleeping := make(chan struct{})
	stuck := make(chan struct{})
	signal := sync.OnceFunc(func() { close(sleeping) })
	release := sync.OnceFunc(func() { close(stuck) })
	client.sleep = func(context.Context, time.Duration) error {
		signal()
		<-stuck // Deliberately ignore cancellation until the test releases us.
		return nil
	}
	d := NewDispatcher(client, 4, 0)
	d.stopTimeout = budget
	d.Start()
	t.Cleanup(d.StopAndWait)
	t.Cleanup(release)
	return d, sleeping, release
}

func TestPushoverSuccessAndBlankDeviceOmitted(t *testing.T) {
	cfg := configuredTestConfig(t)
	var received url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/1/messages.json" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		received = r.PostForm
		w.Header().Set("X-Limit-App-Remaining", "9999")
		_, _ = io.WriteString(w, `{"status":1,"request":"safe-id"}`)
	}))
	defer server.Close()
	client := NewClient(cfg, server.URL+"/1/messages.json", server.Client())
	result := client.Send(context.Background(), Message{Title: "test", Body: "hello", Priority: 1})
	if !result.Accepted {
		t.Fatalf("send failed: %+v", result)
	}
	if received.Get("token") != strings.Repeat("A", 30) || received.Get("user") != strings.Repeat("B", 30) {
		t.Fatal("credentials not sent to mock endpoint")
	}
	if _, exists := received["device"]; exists {
		t.Fatal("blank device should be omitted")
	}
	if received.Get("priority") != "1" {
		t.Fatalf("priority = %q", received.Get("priority"))
	}
	if got := client.Snapshot().APILimitRemaining; got != "9999" {
		t.Fatalf("remaining = %q", got)
	}
}

func TestPushoverConfiguredDeviceIncluded(t *testing.T) {
	cfg := configuredTestConfig(t)
	cfg.PushoverDevice = "phone"
	var device string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		device = r.PostForm.Get("device")
		_, _ = io.WriteString(w, `{"status":1}`)
	}))
	defer server.Close()
	client := NewClient(cfg, server.URL, server.Client())
	if result := client.Send(context.Background(), Message{Body: "test"}); !result.Accepted {
		t.Fatalf("send failed: %+v", result)
	}
	if device != "phone" {
		t.Fatalf("device = %q", device)
	}
}

func TestPushoverStatusZeroFailsWithoutRetry(t *testing.T) {
	client, calls := fixedResponseClient(t, http.StatusOK, `{"status":0,"errors":["invalid"]}`)
	result := client.Send(context.Background(), Message{Body: "test"})
	if result.Accepted || calls.Load() != 1 || result.Error == "" {
		t.Fatalf("result=%+v calls=%d", result, calls.Load())
	}
}

func TestPushover400DoesNotRetryOrLeakSecrets(t *testing.T) {
	secret := strings.Repeat("A", 30)
	client, calls := fixedResponseClient(t, http.StatusBadRequest, `{"status":0,"errors":["token `+secret+` is invalid"]}`)
	result := client.Send(context.Background(), Message{Body: "test"})
	if calls.Load() != 1 || result.Accepted {
		t.Fatalf("result=%+v calls=%d", result, calls.Load())
	}
	if strings.Contains(result.Error, secret) || strings.Contains(client.Snapshot().LastError, secret) {
		t.Fatal("sanitized error leaked the app token")
	}
}

func TestPushover429DoesNotBlindlyRetry(t *testing.T) {
	client, calls := fixedResponseClient(t, http.StatusTooManyRequests, `{"status":0}`)
	result := client.Send(context.Background(), Message{Body: "test"})
	if calls.Load() != 1 || !strings.Contains(result.Error, "quota") {
		t.Fatalf("result=%+v calls=%d", result, calls.Load())
	}
	snapshot := client.Snapshot()
	if !strings.Contains(snapshot.LastError, "quota") || !snapshot.LastSuccessfulSend.IsZero() {
		t.Fatalf("snapshot does not report the 429 delivery as unhealthy: %+v", snapshot)
	}
}

func TestPushover500RetriesAtMostThreeAttempts(t *testing.T) {
	client, calls := fixedResponseClient(t, http.StatusInternalServerError, `{"status":0}`)
	var sleeps atomic.Int32
	client.sleep = func(context.Context, time.Duration) error {
		sleeps.Add(1)
		return nil
	}
	result := client.Send(context.Background(), Message{Body: "test"})
	if result.Accepted || calls.Load() != 3 || sleeps.Load() != 2 {
		t.Fatalf("result=%+v calls=%d sleeps=%d", result, calls.Load(), sleeps.Load())
	}
}

type failingRoundTripper struct {
	calls atomic.Int32
}

func (f *failingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	f.calls.Add(1)
	return nil, errors.New("network unavailable with SECRET body")
}

func TestPushoverNetworkFailureRetriesAndSanitizes(t *testing.T) {
	cfg := configuredTestConfig(t)
	transport := &failingRoundTripper{}
	client := NewClient(cfg, ProductionEndpoint, &http.Client{Transport: transport, Timeout: time.Second})
	client.sleep = func(context.Context, time.Duration) error { return nil }
	result := client.Send(context.Background(), Message{Body: "test"})
	if transport.calls.Load() != 3 || result.Accepted {
		t.Fatalf("result=%+v calls=%d", result, transport.calls.Load())
	}
	if strings.Contains(result.Error, "SECRET") {
		t.Fatal("network error detail leaked")
	}
}

func TestPushoverMessageLengthsAreBounded(t *testing.T) {
	cfg := configuredTestConfig(t)
	var title, message string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		title = r.PostForm.Get("title")
		message = r.PostForm.Get("message")
		_, _ = io.WriteString(w, `{"status":1}`)
	}))
	defer server.Close()
	client := NewClient(cfg, server.URL, server.Client())
	result := client.Send(context.Background(), Message{
		Title: strings.Repeat("界", 300),
		Body:  strings.Repeat("界", 1200),
	})
	if !result.Accepted {
		t.Fatal(result.Error)
	}
	if len([]rune(title)) != 250 || len([]rune(message)) != 1024 {
		t.Fatalf("title=%d message=%d", len([]rune(title)), len([]rune(message)))
	}
}

func TestDispatcherQueueIsBoundedAndNonBlocking(t *testing.T) {
	cfg := configuredTestConfig(t)
	client := NewClient(cfg, ProductionEndpoint, &http.Client{Transport: &failingRoundTripper{}})
	dispatcher := NewDispatcher(client, 1, 0)
	start := time.Now()
	first := dispatcher.Enqueue(Job{Message: Message{Body: "one"}})
	second := dispatcher.Enqueue(Job{Message: Message{Body: "two"}})
	if time.Since(start) > 20*time.Millisecond {
		t.Fatal("enqueue blocked")
	}
	if !first || second {
		t.Fatalf("enqueue results = %v, %v", first, second)
	}
	if client.Snapshot().NotificationDropped != 1 {
		t.Fatalf("dropped = %d", client.Snapshot().NotificationDropped)
	}
}

func TestDispatcherRejectsEnqueueAfterStoppingStarts(t *testing.T) {
	cfg := configuredTestConfig(t)
	client := NewClient(cfg, ProductionEndpoint, nil)
	dispatcher := NewDispatcher(client, 4, 0)
	dispatcher.Start()
	dispatcher.Stop()

	before := len(dispatcher.queue)
	if dispatcher.Enqueue(Job{Message: Message{Body: "must not be queued"}}) {
		t.Fatal("dispatcher accepted work after stopping started")
	}
	if after := len(dispatcher.queue); after != before {
		t.Fatalf("stopped dispatcher queue length changed from %d to %d", before, after)
	}
}

func TestDispatcherBeginDrainFlushesCoalescingAndRejectsNewWork(t *testing.T) {
	cfg := configuredTestConfig(t)
	request := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		request <- struct{}{}
		_, _ = io.WriteString(w, `{"status":1}`)
	}))
	defer server.Close()
	client := NewClient(cfg, server.URL, server.Client())
	dispatcher := NewDispatcher(client, 4, time.Hour)
	dispatcher.Start()
	defer dispatcher.Stop()

	callback := make(chan DeliveryResult, 1)
	if !dispatcher.Enqueue(Job{
		Message:  Message{Kind: "failure", Body: "accepted before drain"},
		Callback: func(result DeliveryResult) { callback <- result },
	}) {
		t.Fatal("could not enqueue pre-drain job")
	}
	dispatcher.BeginDrain()
	if dispatcher.Enqueue(Job{Message: Message{Body: "must be rejected"}}) {
		t.Fatal("dispatcher accepted work after draining started")
	}
	testutil.Wait(t, request, time.Second, "drain did not flush the active coalescing window")
	select {
	case result := <-callback:
		if !result.Accepted {
			t.Fatalf("pre-drain job was not delivered: %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("pre-drain job callback did not complete")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if !dispatcher.WaitIdle(ctx) {
		t.Fatal("dispatcher did not become idle after draining accepted work")
	}
}

func TestDispatcherDropsInvalidJobBeforeSend(t *testing.T) {
	client, calls := fixedResponseClient(t, http.StatusOK, `{"status":1}`)
	dispatcher := NewDispatcher(client, 4, 10*time.Millisecond)
	dispatcher.Start()
	defer dispatcher.Stop()
	invalidCallback := make(chan struct{}, 1)
	if !dispatcher.Enqueue(Job{
		Message: Message{Kind: "stale", Body: "stale"},
		Valid:   func() bool { return false },
		Callback: func(DeliveryResult) {
			invalidCallback <- struct{}{}
		},
	}) {
		t.Fatal("could not enqueue test job")
	}
	// The sentinel uses a different kind, so if the invalid job were sent it
	// would form its own, earlier group; the sentinel callback therefore only
	// fires after every send the invalid job could have caused.
	sentinelDone := make(chan DeliveryResult, 1)
	if !dispatcher.Enqueue(Job{
		Message: Message{Kind: "sentinel", Body: "sentinel"},
		Callback: func(result DeliveryResult) {
			sentinelDone <- result
		},
	}) {
		t.Fatal("could not enqueue sentinel job")
	}
	select {
	case result := <-sentinelDone:
		if !result.Accepted {
			t.Fatalf("sentinel delivery failed: %+v", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for sentinel delivery")
	}
	if calls.Load() != 1 {
		t.Fatalf("expected only the sentinel send, Pushover was called %d times", calls.Load())
	}
	select {
	case <-invalidCallback:
		t.Fatal("invalid job callback was invoked")
	default:
	}
}

func TestDeliveryTimeoutCoversAllAttemptsAndBackoffs(t *testing.T) {
	cfg := configuredTestConfig(t)
	cfg.HTTPTimeout = 2 * time.Second
	client := NewClient(cfg, ProductionEndpoint, nil)
	wantMinimum := 3*cfg.HTTPTimeout + 15*time.Second
	if got := client.DeliveryTimeout(); got <= wantMinimum {
		t.Fatalf("delivery timeout=%s, must exceed request and backoff budget %s", got, wantMinimum)
	}
}

func TestDispatcherCoalescesSameKindAndPriority(t *testing.T) {
	cfg := configuredTestConfig(t)
	var calls atomic.Int32
	var receivedTitle, receivedBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = r.ParseForm()
		receivedTitle = r.PostForm.Get("title")
		receivedBody = r.PostForm.Get("message")
		_, _ = io.WriteString(w, `{"status":1}`)
	}))
	defer server.Close()
	client := NewClient(cfg, server.URL, server.Client())
	dispatcher := NewDispatcher(client, 4, 25*time.Millisecond)
	dispatcher.Start()
	defer dispatcher.Stop()
	callbacks := make(chan DeliveryResult, 2)
	for _, label := range []string{"account one", "account two"} {
		if !dispatcher.Enqueue(Job{
			Message: Message{Kind: "failure", Title: "single", Body: "single", Priority: 1, Provider: "Claude", Label: label, Reason: "unauthorized"},
			Callback: func(result DeliveryResult) {
				callbacks <- result
			},
		}) {
			t.Fatal("could not enqueue coalescing test job")
		}
	}
	for range 2 {
		select {
		case result := <-callbacks:
			if !result.Accepted {
				t.Fatalf("coalesced delivery failed: %+v", result)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for coalesced callback")
		}
	}
	if calls.Load() != 1 || receivedTitle != "CLIProxyAPI: multiple account health alerts" || !strings.Contains(receivedBody, "2 account transitions") {
		t.Fatalf("calls=%d title=%q body=%q", calls.Load(), receivedTitle, receivedBody)
	}
}

func TestDispatcherSplitsOversizedCoalescedGroupsAndScopesCallbacks(t *testing.T) {
	cfg := configuredTestConfig(t)
	var requestMu sync.Mutex
	var bodies []string
	var requestAccepted []bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		requestMu.Lock()
		index := len(bodies)
		body := r.PostForm.Get("message")
		bodies = append(bodies, body)
		accepted := index%2 == 0
		requestAccepted = append(requestAccepted, accepted)
		requestMu.Unlock()
		if !accepted {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"status":0}`)
			return
		}
		_, _ = io.WriteString(w, `{"status":1}`)
	}))
	defer server.Close()

	client := NewClient(cfg, server.URL, server.Client())
	dispatcher := NewDispatcher(client, 64, 5*time.Second)
	dispatcher.Start()
	defer dispatcher.Stop()

	const jobCount = 32
	labels := make([]string, jobCount)
	results := make([]DeliveryResult, jobCount)
	callbackCounts := make([]int, jobCount)
	done := make(chan int, jobCount)
	for i := 0; i < jobCount; i++ {
		labels[i] = fmt.Sprintf("account-%02d-%s", i, strings.Repeat("x", 56))
		if !dispatcher.Enqueue(Job{
			Message: Message{
				Kind:     "failure",
				Priority: 1,
				Provider: "Claude",
				Label:    labels[i],
				Reason:   "persistent_unauthorized_request",
			},
			Callback: func(result DeliveryResult) {
				results[i] = result
				callbackCounts[i]++
				done <- i
			},
		}) {
			t.Fatalf("could not enqueue job %d", i)
		}
	}
	for range jobCount {
		testutil.Wait(t, done, 5*time.Second, "timed out waiting for split-batch callbacks")
	}

	requestMu.Lock()
	gotBodies := append([]string(nil), bodies...)
	gotAccepted := append([]bool(nil), requestAccepted...)
	requestMu.Unlock()
	if len(gotBodies) < 2 {
		t.Fatalf("oversized group used %d request; want multiple", len(gotBodies))
	}
	for requestIndex, body := range gotBodies {
		if len([]rune(body)) > 1024 {
			t.Fatalf("request %d has %d runes", requestIndex, len([]rune(body)))
		}
	}
	for i, label := range labels {
		includedIn := -1
		for requestIndex, body := range gotBodies {
			if strings.Contains(body, label) {
				if includedIn >= 0 {
					t.Fatalf("job %d appeared in multiple requests", i)
				}
				includedIn = requestIndex
			}
		}
		if includedIn < 0 {
			t.Fatalf("job %d, including the final account, was omitted from all requests", i)
		}
		if callbackCounts[i] != 1 {
			t.Fatalf("job %d callback count=%d, want exactly one", i, callbackCounts[i])
		}
		if results[i].Accepted != gotAccepted[includedIn] {
			t.Fatalf("job %d callback accepted=%v, request %d accepted=%v", i, results[i].Accepted, includedIn, gotAccepted[includedIn])
		}
	}
}

func TestDispatcherReportsUnattemptedJobsWhenSplitDrainIsInterrupted(t *testing.T) {
	cfg := configuredTestConfig(t)
	requestStarted := make(chan struct{})
	handlerRelease := make(chan struct{})
	var requestMu sync.Mutex
	var requestBodies []string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		requestMu.Lock()
		requestBodies = append(requestBodies, r.PostForm.Get("message"))
		requestMu.Unlock()
		select {
		case <-requestStarted:
		default:
			close(requestStarted)
		}
		select {
		case <-r.Context().Done():
		case <-handlerRelease:
		}
	}))
	defer server.Close()
	defer close(handlerRelease)

	client := NewClient(cfg, server.URL, &http.Client{})
	dispatcher := NewDispatcher(client, 64, time.Hour)
	dispatcher.Start()

	const jobCount = 32
	labels := make([]string, jobCount)
	results := make([]DeliveryResult, jobCount)
	callbackCounts := make([]int, jobCount)
	done := make(chan int, jobCount)
	for i := 0; i < jobCount; i++ {
		labels[i] = fmt.Sprintf("account-%02d-%s", i, strings.Repeat("x", 100))
		if !dispatcher.Enqueue(Job{
			Message: Message{Kind: "failure", Priority: 1, Provider: "Claude", Label: labels[i], Reason: strings.Repeat("r", 80)},
			Callback: func(result DeliveryResult) {
				results[i] = result
				callbackCounts[i]++
				done <- i
			},
		}) {
			t.Fatalf("could not enqueue job %d", i)
		}
	}
	testutil.Wait(t, requestStarted, 5*time.Second, "first oversized partition did not start")
	dispatcher.Stop()

	for range jobCount {
		testutil.Wait(t, done, 5*time.Second, "accepted valid jobs did not all receive a terminal result")
	}
	requestMu.Lock()
	gotBodies := append([]string(nil), requestBodies...)
	requestMu.Unlock()
	if len(gotBodies) != 1 {
		t.Fatalf("interrupted delivery made %d HTTP requests, want one", len(gotBodies))
	}
	firstBody := gotBodies[0]
	unattempted := 0
	for i, label := range labels {
		if callbackCounts[i] != 1 {
			t.Fatalf("job %d callback count=%d, want exactly one", i, callbackCounts[i])
		}
		if strings.Contains(firstBody, label) {
			if results[i].Unattempted {
				t.Fatalf("job %d began the HTTP attempt but was reported unattempted", i)
			}
			continue
		}
		unattempted++
		if !results[i].Unattempted || results[i].Accepted || !results[i].At.IsZero() || results[i].Error != "" {
			t.Fatalf("unsent job %d result=%+v", i, results[i])
		}
	}
	if unattempted == 0 {
		t.Fatal("test batch did not create a later oversized partition")
	}
}

func TestDispatcherRevalidatesEachSplitGroupBeforeSending(t *testing.T) {
	cfg := configuredTestConfig(t)
	var requestMu sync.Mutex
	var bodies []string
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		requestMu.Lock()
		requestIndex := len(bodies)
		bodies = append(bodies, r.PostForm.Get("message"))
		requestMu.Unlock()
		if requestIndex == 0 {
			close(firstStarted)
			<-releaseFirst
		}
		_, _ = io.WriteString(w, `{"status":1}`)
	}))
	defer server.Close()

	client := NewClient(cfg, server.URL, server.Client())
	dispatcher := NewDispatcher(client, 64, time.Hour)
	dispatcher.Start()
	defer dispatcher.Stop()

	const jobCount = 32
	labels := make([]string, jobCount)
	valid := make([]atomic.Bool, jobCount)
	callbacks := make([]atomic.Int32, jobCount)
	for i := 0; i < jobCount; i++ {
		labels[i] = fmt.Sprintf("account-%02d-%s", i, strings.Repeat("x", 100))
		valid[i].Store(true)
		if !dispatcher.Enqueue(Job{
			Message: Message{Kind: "failure", Priority: 1, Provider: "Claude", Label: labels[i], Reason: strings.Repeat("r", 80)},
			Valid:   func() bool { return valid[i].Load() },
			Callback: func(DeliveryResult) {
				callbacks[i].Add(1)
			},
		}) {
			t.Fatalf("could not enqueue job %d", i)
		}
	}
	testutil.Wait(t, firstStarted, 5*time.Second, "first split request did not start")
	valid[jobCount-1].Store(false)
	close(releaseFirst)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !dispatcher.WaitIdle(ctx) {
		t.Fatal("split delivery did not become idle")
	}

	requestMu.Lock()
	gotBodies := append([]string(nil), bodies...)
	requestMu.Unlock()
	if len(gotBodies) < 2 {
		t.Fatalf("test did not create multiple split requests: %d", len(gotBodies))
	}
	for _, body := range gotBodies {
		if strings.Contains(body, labels[jobCount-1]) {
			t.Fatal("job invalidated during an earlier split request was still sent")
		}
	}
	if got := callbacks[jobCount-1].Load(); got != 0 {
		t.Fatalf("invalidated split job callback count=%d, want zero", got)
	}
}

func TestDispatcherReportsLaterKindAndPriorityGroupsUnattempted(t *testing.T) {
	cfg := configuredTestConfig(t)
	requestStarted := make(chan string, 1)
	handlerRelease := make(chan struct{})
	var calls atomic.Int32
	var startOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		calls.Add(1)
		startOnce.Do(func() { requestStarted <- r.PostForm.Get("message") })
		select {
		case <-r.Context().Done():
		case <-handlerRelease:
		}
	}))
	defer func() {
		close(handlerRelease)
		server.Close()
	}()
	client := NewClient(cfg, server.URL, &http.Client{})
	// Fill one whole batch, independently varying each grouping dimension
	// from the first job. A graceful flush could split the batch too early.
	const count = 32
	dispatcher := NewDispatcher(client, count, time.Hour)
	dispatcher.Start()
	defer dispatcher.StopAndWait()
	results := make([]DeliveryResult, count)
	callbackCounts := make([]atomic.Int32, count)
	done := make(chan int, count)
	messages := make([]Message, count)
	messages[0] = Message{Kind: "failure", Priority: 1, Body: "first"}
	messages[1] = Message{Kind: "recovery", Priority: 1, Body: "other kind"}
	for i := 2; i < count; i++ {
		messages[i] = Message{Kind: "failure", Priority: 0, Body: "other priority"}
	}
	for i, message := range messages {
		if !dispatcher.Enqueue(Job{Message: message, Callback: func(result DeliveryResult) { results[i] = result; callbackCounts[i].Add(1); done <- i }}) {
			t.Fatalf("could not enqueue job %d", i)
		}
	}
	select {
	case body := <-requestStarted:
		if body != "first" {
			t.Errorf("first request contains other jobs: %q", body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first kind/priority group did not start")
	}
	dispatcher.Stop()
	for range messages {
		testutil.Wait(t, done, 5*time.Second, "kind/priority group did not receive a terminal result")
	}
	if results[0].Unattempted {
		t.Fatalf("started group was reported unattempted: %+v", results[0])
	}
	for i := 1; i < len(results); i++ {
		if !results[i].Unattempted || results[i].Accepted || !results[i].At.IsZero() || results[i].Error != "" {
			t.Fatalf("later group %d result=%+v", i, results[i])
		}
	}
	for i := range callbackCounts {
		if callbackCounts[i].Load() != 1 {
			t.Fatalf("group %d callback count=%d, want exactly one", i, callbackCounts[i].Load())
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("canceled dispatcher made %d HTTP requests, want one", calls.Load())
	}
}

func TestDispatcherStopWhileCollectingReportsAcceptedJobUnattempted(t *testing.T) {
	cfg := configuredTestConfig(t)
	transport := &failingRoundTripper{}
	client := NewClient(cfg, ProductionEndpoint, &http.Client{Transport: transport})
	dispatcher := NewDispatcher(client, 4, time.Hour)
	collectStarted := make(chan struct{})
	dispatcher.collectStarted = func() {
		close(collectStarted)
		<-dispatcher.ctx.Done()
		select {
		case <-dispatcher.flush:
			t.Error("immediate stop opened the graceful flush gate")
		default:
		}
	}
	dispatcher.Start()
	result := make(chan DeliveryResult, 1)
	if !dispatcher.Enqueue(Job{Message: Message{Body: "collecting"}, Callback: func(delivery DeliveryResult) { result <- delivery }}) {
		t.Fatal("could not enqueue collecting job")
	}
	testutil.Wait(t, collectStarted, 5*time.Second, "dispatcher did not enter coalescing collection")

	dispatcher.StopAndWait()
	if n := transport.calls.Load(); n != 0 {
		t.Fatalf("immediate stop made %d HTTP attempts", n)
	}
	select {
	case delivery := <-result:
		if !delivery.Unattempted || delivery.Accepted || !delivery.At.IsZero() || delivery.Error != "" {
			t.Fatalf("collecting job result=%+v", delivery)
		}
	default:
		t.Fatal("accepted collecting job received no terminal result")
	}
	if len(result) != 0 {
		t.Fatal("collecting job resolved more than once")
	}
}

func TestDispatcherStopCancelsInFlightHTTPDelivery(t *testing.T) {
	cfg := configuredTestConfig(t)
	requestStarted := make(chan struct{})
	handlerRelease := make(chan struct{})
	var startedOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// Consume the body so the server arms client-disconnect detection.
		_, _ = io.Copy(io.Discard, r.Body)
		startedOnce.Do(func() { close(requestStarted) })
		// Never respond; the canceled client's disconnect ends the request.
		// The release channel is a failsafe so server.Close can never hang.
		select {
		case <-r.Context().Done():
		case <-handlerRelease:
		}
	}))
	defer server.Close()
	defer close(handlerRelease)
	// No client timeout: cancellation via Stop must be what aborts the request.
	client := NewClient(cfg, server.URL, &http.Client{})
	dispatcher := NewDispatcher(client, 4, 0)
	dispatcher.Start()
	delivered := make(chan DeliveryResult, 1)
	if !dispatcher.Enqueue(Job{
		Message:  Message{Body: "in-flight"},
		Callback: func(result DeliveryResult) { delivered <- result },
	}) {
		t.Fatal("could not enqueue test job")
	}
	testutil.Wait(t, requestStarted, 5*time.Second, "delivery request never reached the test server")
	requireBoundedStop(t, dispatcher, "Stop did not return while an HTTP request was in flight")
	select {
	case result := <-delivered:
		if result.Accepted || result.Error == "" {
			t.Fatalf("canceled in-flight delivery reported success: %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight job callback was not invoked after cancellation")
	}
	testutil.Wait(t, dispatcher.done, 2*time.Second, "dispatcher worker did not exit after cancellation")
}

func TestDispatcherStopCancelsRetryBackoff(t *testing.T) {
	client, calls := fixedResponseClient(t, http.StatusInternalServerError, `{"status":0}`)
	sleeping := make(chan struct{})
	var sleepOnce sync.Once
	client.sleep = func(ctx context.Context, _ time.Duration) error {
		sleepOnce.Do(func() { close(sleeping) })
		// Only cancellation can end the backoff; a missed cancel hangs here.
		<-ctx.Done()
		return ctx.Err()
	}
	dispatcher := NewDispatcher(client, 4, 0)
	dispatcher.Start()
	delivered := make(chan DeliveryResult, 1)
	if !dispatcher.Enqueue(Job{
		Message:  Message{Body: "retrying"},
		Callback: func(result DeliveryResult) { delivered <- result },
	}) {
		t.Fatal("could not enqueue test job")
	}
	testutil.Wait(t, sleeping, 5*time.Second, "delivery never entered its retry backoff")
	requireBoundedStop(t, dispatcher, "Stop did not return while a retry backoff was in progress")
	select {
	case result := <-delivered:
		if result.Accepted || !strings.Contains(result.Error, "canceled") {
			t.Fatalf("canceled backoff did not surface as canceled: %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("job callback was not invoked after backoff cancellation")
	}
	if calls.Load() != 1 {
		t.Fatalf("delivery retried after cancellation: calls=%d", calls.Load())
	}
}

func TestDispatcherStopWithinBoundsCallbackCompletionAndIdle(t *testing.T) {
	cfg := configuredTestConfig(t)
	client := NewClient(cfg, ProductionEndpoint, nil)
	dispatcher := NewDispatcher(client, 4, 0)
	callbackStarted := make(chan struct{})
	callbackRelease := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(callbackRelease) }) }
	defer release()
	result := make(chan DeliveryResult, 1)
	if !dispatcher.Enqueue(Job{
		Message: Message{Body: "queued"},
		Callback: func(delivery DeliveryResult) {
			close(callbackStarted)
			<-callbackRelease
			result <- delivery
		},
	}) {
		t.Fatal("could not enqueue queued job")
	}

	stopDone := make(chan struct{})
	go func() {
		dispatcher.StopWithin(20 * time.Millisecond)
		close(stopDone)
	}()
	testutil.Wait(t, callbackStarted, 5*time.Second, "unattempted callback did not start")
	testutil.Wait(t, stopDone, 2*time.Second, "bounded stop hung behind callback completion")
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelIdle()
	if dispatcher.WaitIdle(idleCtx) {
		t.Fatal("dispatcher reported idle before the terminal callback completed")
	}

	release()
	select {
	case delivery := <-result:
		if !delivery.Unattempted {
			t.Fatalf("queued delivery result=%+v, want unattempted", delivery)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("terminal callback did not complete after release")
	}
	idleCtx, cancelIdle = context.WithTimeout(context.Background(), time.Second)
	defer cancelIdle()
	if !dispatcher.WaitIdle(idleCtx) {
		t.Fatal("dispatcher did not become idle after callback completion")
	}
}

func TestDispatcherFinalStopJoinsLosingUnattemptedResolver(t *testing.T) {
	cfg := configuredTestConfig(t)
	synctest.Test(t, func(t *testing.T) {
		client := NewClient(cfg, ProductionEndpoint, nil)
		dispatcher := NewDispatcher(client, 4, 0)
		if !dispatcher.Enqueue(Job{Message: Message{Body: "queued"}}) {
			t.Fatal("could not enqueue queued job")
		}
		dispatcher.stateMu.Lock()
		var accepted Job
		for _, job := range dispatcher.pendingJobs {
			accepted = job
			break
		}
		dispatcher.stateMu.Unlock()
		if accepted.state == nil {
			t.Fatal("accepted job was not registered")
		}

		claimPaused := make(chan struct{})
		releaseResolver := make(chan struct{})
		release := sync.OnceFunc(func() { close(releaseResolver) })
		defer release()
		var pauseOnce sync.Once
		dispatcher.beforeUnattemptedClaim = func() {
			pauseOnce.Do(func() {
				close(claimPaused)
				<-releaseResolver
			})
		}
		dispatcher.StopWithin(0)
		testutil.Wait(t, claimPaused, 5*time.Second, "unattempted resolver did not reach its claim boundary")
		if !dispatcher.resolve(accepted, DeliveryResult{}, false) {
			t.Fatal("competing resolver did not complete the accepted job")
		}

		finalDone := make(chan struct{})
		go func() {
			dispatcher.StopAndWait()
			close(finalDone)
		}()
		synctest.Wait()
		select {
		case <-finalDone:
			t.Fatal("final stop returned while a losing resolver goroutine was live")
		default:
		}
		release()
		testutil.Wait(t, finalDone, 5*time.Second, "final stop did not return after the losing resolver exited")
	})
}

func TestDispatcherStopCompletesAbandonmentClaimedByPreemptedWorker(t *testing.T) {
	cfg := configuredTestConfig(t)
	client := NewClient(cfg, ProductionEndpoint, nil)
	dispatcher := NewDispatcher(client, 4, 0)
	abandonClaimed := make(chan struct{})
	releaseWorker := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseWorker) }) }
	defer release()
	dispatcher.beforeAbandon = func() {
		select {
		case <-abandonClaimed:
		default:
			close(abandonClaimed)
			<-releaseWorker
		}
	}
	abandonCalled := make(chan struct{}, 2)
	callbackCalled := make(chan struct{}, 1)
	dispatcher.Start()
	if !dispatcher.Enqueue(Job{
		Message: Message{Body: "invalid"},
		Valid:   func() bool { return false },
		Abandon: func() {
			abandonCalled <- struct{}{}
		},
		Callback: func(DeliveryResult) { callbackCalled <- struct{}{} },
	}) {
		t.Fatal("could not enqueue invalid job")
	}
	testutil.Wait(t, abandonClaimed, 5*time.Second, "worker did not claim abandonment bookkeeping")

	stopDone := make(chan struct{})
	go func() {
		dispatcher.StopWithin(50 * time.Millisecond)
		close(stopDone)
	}()
	testutil.Wait(t, abandonCalled, 5*time.Second, "stop did not complete the preempted abandonment hook")
	testutil.Wait(t, stopDone, 500*time.Millisecond, "bounded stop waited for the preempted worker")
	select {
	case <-callbackCalled:
		t.Fatal("invalid job received a terminal callback")
	default:
	}

	release()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !dispatcher.WaitStopped(ctx) {
		t.Fatal("worker did not exit after release")
	}
}

func TestDispatcherCancellationBeforeAttemptReportsUnattempted(t *testing.T) {
	client, calls := fixedResponseClient(t, http.StatusOK, `{"status":1}`)
	dispatcher := NewDispatcher(client, 4, 0)
	beforeAttempt := make(chan struct{})
	releaseAttempt := make(chan struct{})
	dispatcher.beforeMarkAttempted = func() {
		close(beforeAttempt)
		<-releaseAttempt
	}
	dispatcher.Start()
	result := make(chan DeliveryResult, 1)
	if !dispatcher.Enqueue(Job{Message: Message{Body: "cancel before attempt"}, Callback: func(delivery DeliveryResult) { result <- delivery }}) {
		t.Fatal("could not enqueue job")
	}
	testutil.Wait(t, beforeAttempt, 5*time.Second, "dispatcher did not reach the attempt boundary")
	dispatcher.cancel()
	close(releaseAttempt)
	select {
	case delivery := <-result:
		if !delivery.Unattempted || delivery.Accepted || delivery.Error != "" {
			t.Fatalf("canceled pre-attempt delivery result=%+v", delivery)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled pre-attempt delivery received no terminal result")
	}
	if calls.Load() != 0 {
		t.Fatalf("canceled pre-attempt delivery made %d HTTP requests", calls.Load())
	}
}

func TestDispatcherStopIsBoundedWhenDeliveryIgnoresCancellation(t *testing.T) {
	dispatcher, sleeping, release := stuckDispatcher(t, 50*time.Millisecond)
	if !dispatcher.Enqueue(Job{Message: Message{Body: "stuck"}}) {
		t.Fatal("could not enqueue test job")
	}
	testutil.Wait(t, sleeping, 5*time.Second, "delivery never got stuck in its backoff")
	requireBoundedStop(t, dispatcher, "bounded Stop hung behind a delivery that ignores cancellation")
	select {
	case <-dispatcher.done:
		t.Fatal("worker exited while still stuck; Stop should have abandoned it")
	default:
	}
	release()
	testutil.Wait(t, dispatcher.done, 2*time.Second, "abandoned worker did not exit once its blocking call returned")
}

func TestDispatcherStopBeforeStartReportsValidQueuedJobsUnattempted(t *testing.T) {
	cfg := configuredTestConfig(t)
	client := NewClient(cfg, ProductionEndpoint, nil)
	dispatcher := NewDispatcher(client, 4, 0)
	validResult := make(chan DeliveryResult, 1)
	invalidCallback := make(chan struct{}, 1)
	var invalidAbandon atomic.Int32
	if !dispatcher.Enqueue(Job{Message: Message{Body: "valid"}, Callback: func(result DeliveryResult) { validResult <- result }}) {
		t.Fatal("could not enqueue valid job")
	}
	if !dispatcher.Enqueue(Job{
		Message:  Message{Body: "invalid"},
		Valid:    func() bool { return false },
		Abandon:  func() { invalidAbandon.Add(1) },
		Callback: func(DeliveryResult) { invalidCallback <- struct{}{} },
	}) {
		t.Fatal("could not enqueue invalid job")
	}

	dispatcher.Stop()
	select {
	case result := <-validResult:
		if !result.Unattempted || result.Accepted || !result.At.IsZero() || result.Error != "" {
			t.Fatalf("valid unsent result=%+v", result)
		}
	default:
		t.Fatal("valid queued job received no terminal result")
	}
	select {
	case <-invalidCallback:
		t.Fatal("invalid queued job received a callback")
	default:
	}
	if invalidAbandon.Load() != 1 {
		t.Fatalf("invalid queued job abandonment count=%d, want exactly one", invalidAbandon.Load())
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if !dispatcher.WaitIdle(ctx) {
		t.Fatal("dispatcher did not become idle after abandoning queued jobs")
	}
}

func TestDispatcherReportsQueueBehindCancellationIgnoringWorkerUnattempted(t *testing.T) {
	dispatcher, sleeping, release := stuckDispatcher(t, 20*time.Millisecond)
	firstResult := make(chan DeliveryResult, 1)
	queuedResult := make(chan DeliveryResult, 1)
	var queuedCallbacks atomic.Int32
	invalidCallback := make(chan struct{}, 1)
	if !dispatcher.Enqueue(Job{Message: Message{Body: "stuck"}, Callback: func(result DeliveryResult) { firstResult <- result }}) {
		t.Fatal("could not enqueue stuck job")
	}
	testutil.Wait(t, sleeping, 5*time.Second, "first job did not enter cancellation-ignoring backoff")
	if !dispatcher.Enqueue(Job{Message: Message{Body: "queued"}, Callback: func(result DeliveryResult) { queuedCallbacks.Add(1); queuedResult <- result }}) {
		t.Fatal("could not enqueue job behind stuck worker")
	}
	if !dispatcher.Enqueue(Job{Message: Message{Body: "invalid"}, Valid: func() bool { return false }, Callback: func(DeliveryResult) { invalidCallback <- struct{}{} }}) {
		t.Fatal("could not enqueue invalid job behind stuck worker")
	}

	dispatcher.Stop()
	select {
	case result := <-queuedResult:
		if !result.Unattempted || result.Accepted || !result.At.IsZero() || result.Error != "" {
			t.Fatalf("queued job result=%+v", result)
		}
	default:
		t.Fatal("bounded stop did not resolve queued work before the stuck worker resumed")
	}
	release()
	select {
	case result := <-firstResult:
		if result.Unattempted {
			t.Fatalf("started job was reported unattempted: %+v", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("started job did not finish after worker release")
	}
	select {
	case <-invalidCallback:
		t.Fatal("invalid queued job received a callback")
	default:
	}
	testutil.Wait(t, dispatcher.done, 5*time.Second, "released dispatcher worker did not exit")
	if queuedCallbacks.Load() != 1 {
		t.Fatalf("queued callback count=%d, want exactly one", queuedCallbacks.Load())
	}
	select {
	case result := <-queuedResult:
		t.Fatalf("queued job received a duplicate result: %+v", result)
	default:
	}
}

func TestDispatcherStopWithoutStartReturnsImmediately(t *testing.T) {
	cfg := configuredTestConfig(t)
	client := NewClient(cfg, ProductionEndpoint, nil)
	dispatcher := NewDispatcher(client, 4, 0)
	requireBoundedStop(t, dispatcher, "Stop blocked for a dispatcher that was never started")
}

func TestStopCompletesBookkeepingBeforeWorkerChecksValidity(t *testing.T) {
	cfg := configuredTestConfig(t)
	synctest.Test(t, func(t *testing.T) {
		client := NewClient(cfg, ProductionEndpoint, &http.Client{Transport: &failingRoundTripper{}})
		d := NewDispatcher(client, 1, time.Hour)
		collecting := make(chan struct{})
		resumeWorker := make(chan struct{})
		d.collectStarted = func() { close(collecting); <-resumeWorker }
		started := make(chan struct{})
		resumeHook := make(chan struct{})
		var finished atomic.Bool
		var callbacks atomic.Int32
		d.Start()
		if !d.Enqueue(Job{
			Abandon: func() {
				close(started)
				<-resumeHook
				finished.Store(true)
			},
			Valid: func() bool {
				if !finished.Load() {
					t.Error("validity checked before abandonment was recorded")
				}
				return true
			},
			Callback: func(result DeliveryResult) {
				callbacks.Add(1)
				if !result.Unattempted {
					t.Error("canceled job was attempted")
				}
			},
		}) {
			t.Fatal("enqueue failed")
		}
		<-collecting
		go d.StopAndWait()
		<-started
		close(resumeWorker)
		synctest.Wait()
		close(resumeHook)
		synctest.Wait()
		if callbacks.Load() != 1 {
			t.Fatalf("callbacks=%d", callbacks.Load())
		}
	})
}

func TestQueueSnapshotWhileWorkerCollectsAndAdmissionDrops(t *testing.T) {
	client := NewClient(configuredTestConfig(t), ProductionEndpoint, &http.Client{Transport: &failingRoundTripper{}})
	d := NewDispatcher(client, 1, time.Hour)
	collecting := make(chan struct{})
	release := make(chan struct{})
	d.collectStarted = func() { close(collecting); <-release }
	d.Start()
	defer d.StopAndWait()
	defer close(release)
	if !d.Enqueue(Job{}) {
		t.Fatal("first enqueue rejected")
	}
	testutil.Wait(t, collecting, 5*time.Second, "worker did not collect the job")
	if n := client.Snapshot().NotificationQueue; n != 0 {
		t.Errorf("queue still reports %d collected jobs", n)
	}
	if !d.Enqueue(Job{}) {
		t.Fatal("empty queue rejected a job")
	}
	for i := uint64(1); i <= 3; i++ {
		if d.Enqueue(Job{}) {
			t.Fatal("full queue admitted a job")
		}
		if s := client.Snapshot(); s.NotificationQueue != 1 || s.NotificationDropped != i {
			t.Fatalf("queue=%d dropped=%d want 1,%d", s.NotificationQueue, s.NotificationDropped, i)
		}
	}
}

func TestPushoverSuccessRequiresTheWholeResponseWithinLimit(t *testing.T) {
	const ok = `{"status":1}`
	full := ok + strings.Repeat(" ", 16*1024-len(ok))
	for _, tc := range []struct {
		suffix string
		accept bool
	}{{"", true}, {"!", false}, {" ", false}} {
		client, calls := fixedResponseClient(t, http.StatusOK, full+tc.suffix)
		client.sleep = func(context.Context, time.Duration) error {
			t.Fatal("an ambiguous delivery must not be retried")
			return nil
		}
		got := client.Send(t.Context(), Message{Body: "test"})
		if got.Accepted != tc.accept || calls.Load() != 1 {
			t.Fatalf("suffix %q: result=%+v, calls=%d", tc.suffix, got, calls.Load())
		}
	}
}

func TestTruncatedResponsePreservesHTTPRetryPolicy(t *testing.T) {
	for _, status := range []int{408, 429, 503, 200} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					w.Header().Set("Content-Length", "100")
					w.WriteHeader(status)
				}
				_, _ = io.WriteString(w, `{"status":1}`)
			}))
			defer server.Close()
			client := NewClient(configuredTestConfig(t), server.URL, server.Client())
			var delays []time.Duration
			client.sleep = func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil }
			result := client.Send(t.Context(), Message{Body: "test"})
			if status == 408 || status == 503 {
				if !result.Accepted || calls.Load() != 2 || len(delays) != 1 || delays[0] != 5*time.Second {
					t.Fatalf("result=%+v calls=%d delays=%v", result, calls.Load(), delays)
				}
			} else {
				if result.Accepted || calls.Load() != 1 || len(delays) != 0 {
					t.Fatalf("result=%+v calls=%d", result, calls.Load())
				}
				if status == 429 && (!strings.Contains(result.Error, "quota") || client.Snapshot().LastError != result.Error) {
					t.Fatal("lost quota diagnosis")
				}
			}
		})
	}
}

func TestWeeklyQuotaSplitKeepsCompleteMultibyteDetails(t *testing.T) {
	var jobs []Job
	for i := range 32 {
		jobs = append(jobs, Job{Message: Message{Kind: "quota_warning", Provider: "Claude", Body: fmt.Sprintf("%02d %s 96%% used, 4%% remaining\nResets: Monday", i, strings.Repeat("界", 100))}})
	}
	groups := splitCoalescedJobs(jobs)
	if len(groups) < 2 {
		t.Fatal("oversized weekly batch was not split")
	}
	seen := 0
	for _, group := range groups {
		body := coalescedMessage(group).Body
		if len([]rune(body)) > 1024 {
			t.Fatal("weekly partition exceeds Pushover limit")
		}
		for _, job := range group {
			if strings.Count(body, job.Message.Body) != 1 {
				t.Fatal("incomplete account in weekly partition")
			}
			seen++
		}
	}
	if seen != len(jobs) {
		t.Fatalf("covered %d of %d jobs", seen, len(jobs))
	}
}

func TestNotificationTextPolicies(t *testing.T) {
	for _, tc := range []struct {
		input       string
		limit       int
		title, body string
	}{
		{"  a\tb\nc\rd\x00e  ", 20, "a b c d e", "a\tb\nc d e"},
		{"\r\n\t ", 10, "", ""},
		{"  界xy  ", 2, "界…", "界…"},
		{"界x", 1, "界", "界"},
		{"界\nx", 0, "界 x", "界\nx"},
	} {
		if got := BoundText(tc.input, tc.limit); got != tc.title {
			t.Errorf("title %q, want %q", got, tc.title)
		}
		if got := BoundMessage(tc.input, tc.limit); got != tc.body {
			t.Errorf("body %q, want %q", got, tc.body)
		}
	}
}

func TestFinalStopWaitsForAlreadyResolvingCallback(t *testing.T) {
	cfg := configuredTestConfig(t)
	synctest.Test(t, func(t *testing.T) {
		d := NewDispatcher(NewClient(cfg, ProductionEndpoint, &http.Client{Transport: &failingRoundTripper{}}), 1, 0)
		entered := make(chan struct{})
		release := make(chan struct{})
		if !d.Enqueue(Job{Callback: func(DeliveryResult) { close(entered); <-release }}) {
			t.Fatal("enqueue rejected")
		}
		// Another resolver already owns the callback. Neither a worker join
		// nor waiting for stop's own resolvers is enough to cover it.
		go d.resolveUnattempted(<-d.queue)
		<-entered
		done := make(chan struct{})
		go func() { d.StopAndWait(); close(done) }()
		synctest.Wait()
		select {
		case <-done:
			t.Error("final stop returned while the callback was running")
		default:
		}
		close(release)
		testutil.Wait(t, done, time.Second, "final stop did not return after callback release")
	})
}
