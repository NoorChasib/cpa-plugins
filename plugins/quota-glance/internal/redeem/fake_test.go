package redeem

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/protocol"
)

// fakeHost answers per URL and records everything, so a test can assert not
// only what came back but whether the spend request was made at all. For an
// irreversible action that second question is the one that matters.
type fakeHost struct {
	mu      sync.Mutex
	auth    string
	authErr error
	bodies  map[string]string
	status  map[string]int
	errs    map[string]error
	// script holds replies consumed in order, per URL, ahead of the static
	// answers above: how a test makes the first claim time out and the second
	// one land.
	script map[string][]reply
	// onRequest runs before each answer, outside the lock: how a test moves
	// the clock while a press is mid-flight.
	onRequest func(protocol.HostHTTPRequest)

	requests []protocol.HostHTTPRequest
	// budgets is the time each request's context had left when it arrived,
	// or -1 when it had no deadline.
	budgets []time.Duration

	// cooldownErr fails every cooldown clear; cooldownEcho, when set, is the
	// auth_index CPA's answer names in place of the one asked about.
	cooldownErr  error
	cooldownEcho func(string) string
	// onCooldown runs inside each clear, outside the lock: how a test presses
	// again while a clear is under way.
	onCooldown func()
	// cooldowns records every clear asked for, in order, and cooldownOrder
	// the number of provider requests made before each one, so a test can
	// tell a clear that followed the spend from one that preceded it.
	cooldowns     []string
	cooldownOrder []int
	// cooldownCtxErr is each clear's context error on arrival.
	cooldownCtxErr []error
}

type reply struct {
	status int
	body   string
	err    error
}

func hostWith(bodies map[string]string) *fakeHost {
	return &fakeHost{bodies: bodies, status: map[string]int{}, errs: map[string]error{}, script: map[string][]reply{}}
}

func (h *fakeHost) GetAuth(context.Context, string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.authErr != nil {
		return nil, h.authErr
	}
	if h.auth == "" {
		return []byte(`{"access_token":"synthetic-token","account_id":"synthetic-account"}`), nil
	}
	return []byte(h.auth), nil
}

func (h *fakeHost) HTTPDo(ctx context.Context, request protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	h.mu.Lock()
	hook := h.onRequest
	h.mu.Unlock()
	if hook != nil {
		hook(request)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.requests = append(h.requests, request)
	budget := time.Duration(-1)
	if deadline, ok := ctx.Deadline(); ok {
		budget = time.Until(deadline)
	}
	h.budgets = append(h.budgets, budget)
	next := reply{status: h.status[request.URL], body: h.bodies[request.URL], err: h.errs[request.URL]}
	if queue := h.script[request.URL]; len(queue) > 0 {
		next, h.script[request.URL] = queue[0], queue[1:]
	}
	if next.err != nil {
		return protocol.HostHTTPResponse{}, next.err
	}
	if next.status == 0 {
		next.status = 200
	}
	return protocol.HostHTTPResponse{StatusCode: next.status, Body: []byte(next.body)}, nil
}

func (h *fakeHost) ResetCooldown(ctx context.Context, authIndex string) (protocol.HostRoutingResetCooldownResponse, error) {
	h.mu.Lock()
	hook := h.onCooldown
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cooldowns = append(h.cooldowns, authIndex)
	h.cooldownOrder = append(h.cooldownOrder, len(h.requests))
	h.cooldownCtxErr = append(h.cooldownCtxErr, ctx.Err())
	if h.cooldownErr != nil {
		return protocol.HostRoutingResetCooldownResponse{}, h.cooldownErr
	}
	echo := authIndex
	if h.cooldownEcho != nil {
		echo = h.cooldownEcho(authIndex)
	}
	return protocol.HostRoutingResetCooldownResponse{AuthIndex: echo, Models: []string{"synthetic-model"}}, nil
}

func TestScriptedResponsesReplaceTheEntireFallback(t *testing.T) {
	h := hostWith(map[string]string{"endpoint": "fallback"})
	h.status["endpoint"] = 201
	h.queue("endpoint", reply{err: context.DeadlineExceeded}, reply{status: 502}, reply{})
	for i, want := range []struct {
		status int
		body   string
		err    error
	}{{0, "", context.DeadlineExceeded}, {502, "", nil}, {200, "", nil}, {201, "fallback", nil}} {
		got, err := h.HTTPDo(t.Context(), protocol.HostHTTPRequest{URL: "endpoint"})
		if err != want.err || got.StatusCode != want.status || string(got.Body) != want.body {
			t.Fatalf("response %d: %+v %v", i, got, err)
		}
	}
}

// cleared is every credential whose cooldown a clear was asked for.
func (h *fakeHost) cleared() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.cooldowns...)
}

func (h *fakeHost) queue(url string, replies ...reply) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.script[url] = append(h.script[url], replies...)
}

func (h *fakeHost) setAuth(doc string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.auth = doc
}

func (h *fakeHost) posted() bool { return h.postCount() > 0 }

func (h *fakeHost) postCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, request := range h.requests {
		if request.Method == "POST" {
			n++
		}
	}
	return n
}

// calls counts the requests made to one URL.
func (h *fakeHost) calls(url string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, request := range h.requests {
		if request.URL == url {
			n++
		}
	}
	return n
}

// postBodies decodes every spend request, oldest first.
func (h *fakeHost) postBodies(t *testing.T) []map[string]string {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []map[string]string{}
	for _, request := range h.requests {
		if request.Method != "POST" {
			continue
		}
		var body map[string]string
		if json.Unmarshal(request.Body, &body) != nil {
			t.Fatalf("POST body is not JSON: %q", request.Body)
		}
		out = append(out, body)
	}
	return out
}

// postBody is the one spend request a test expects.
func (h *fakeHost) postBody(t *testing.T) map[string]string {
	t.Helper()
	bodies := h.postBodies(t)
	if len(bodies) != 1 {
		t.Fatalf("made %d POSTs, want one", len(bodies))
	}
	return bodies[0]
}

// stepClock is a clock a test moves by hand.
type stepClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *stepClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// redeemerOn is a redeemer on host whose retry window runs on clock.
func redeemerOn(host Host, clock *stepClock) *Redeemer {
	r := New(host)
	r.now = clock.Now
	return r
}

func newClock() *stepClock { return &stepClock{now: time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)} }

// kindFor is the kind a test written for either provider presses for: a full
// reset on Claude, which is what every grant without a kind of its own is,
// and none on Codex.
func kindFor(provider string) string {
	if provider == providerClaude {
		return qc.ResetKindFull
	}
	return ""
}

// mustDecode reads a fixture the way a response is read, numbers and all.
func mustDecode(t *testing.T, text string) map[string]any {
	t.Helper()
	root, err := decode([]byte(text))
	if err != nil {
		t.Fatalf("fixture is not a JSON object: %v", err)
	}
	return root
}
