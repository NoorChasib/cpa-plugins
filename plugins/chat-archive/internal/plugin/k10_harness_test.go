package plugin_test

// The plugin 0.1.7 stall-injection harness (design K10): the whole plugin on a gated outbox, driven by
// session-shaped conversations whose requests resend a growing history, so begins are deltas while the
// write path is healthy and keyframes after a drop or under lag. Beyond the diskstall VFS and the
// offered-key manifest of the 0.1.6 harness (stall_harness_test.go, stall_r1_test.go) it adds three
// seams: scaled budgets and queue depths (hooks.EngineSizes, hooks.MetadataBytes), a deterministic
// writer throttle on the capture writer's outbox write (capture.WriteSeam: each write costs a fixed
// commit time plus its bytes over a bandwidth, blob files included), and a sequencer pause
// (capture.SequencerPause, CPU starvation). Every scenario (k10_scenarios_test.go) ends with the
// checks C1 to C5. Every value is synthetic: texts are random letters, and only sizes and rates follow
// the profiles.

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/capture"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/hooks"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/outbox"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/plugin/plugintest"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/client/clienttest"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
	"github.com/klauspost/compress/zstd"
)

// k10Long reports whether the long forms run (CA_STALL_LONG=1).
func k10Long() bool { return os.Getenv("CA_STALL_LONG") != "" }

// k10Scale is a scenario's scale: budgets are divided by it and its stall lengths too, so a run fills
// the budgets as far as the unscaled run would, at the profile's own rates. ci is the CI form's scale;
// the long forms run at 1 (the design's default bounds) unless CA_STALL_SCALE sets one (a long run
// compressed to fit a time limit, recorded with its results).
func k10Scale(t *testing.T, ci float64) float64 {
	if !k10Long() {
		return ci
	}
	if s := os.Getenv("CA_STALL_SCALE"); s != "" {
		k, err := strconv.ParseFloat(s, 64)
		if err != nil || k < 1 {
			t.Fatalf("CA_STALL_SCALE=%q", s)
		}
		return k
	}
	return 1
}

// scaled divides a duration by the scale.
func scaled(d time.Duration, k float64) time.Duration { return time.Duration(float64(d) / k) }

// k10Opts configures a run's seams before the plugin starts.
type k10Opts struct {
	scale         float64       // budgets divided by it (1: production's)
	streamEntries int           // the Stream queue's depth, 0 for the default
	fullUsage     bool          // keep the usage budget at production's whatever the scale
	throttle      *k10Throttle  // the writer throttle, nil for none
	pause         *k10Pause     // the sequencer pause, nil for none
	gcEvery       time.Duration // plugin.GCEvery, 0 for the default
}

// k10Run is an r1Run (its drivers and offered-key manifest) with the K10 seams, the session driver
// and the C1 to C5 checks.
type k10Run struct {
	*r1Run

	usagePeak atomic.Int64
	hist      [32]atomic.Int64 // hook latencies, log2 buckets of microseconds
	hookStack atomic.Int64     // C1: hook goroutines sampled inside the write path
	stackWhat atomic.Value     // the first such stack's functions
	nConv     atomic.Int64     // conversations started
	exOffered atomic.Int64     // session exchanges offered
	bodyBytes atomic.Int64     // session request-body bytes offered
	chunks    sync.Map         // rid -> chunk calls offered (stream exchanges)
	base      uint64           // live heap at the start of the measured window
	archive0  int64            // the in-process fake archive's retained bytes then
}

// newK10 sets the seams and starts the plugin.
func newK10(t *testing.T, o k10Opts) *k10Run {
	t.Helper()
	sz := hooks.DefaultSizes()
	sz.PoolBytes = int64(float64(sz.PoolBytes) / o.scale)
	sz.StreamTotalBytes = int64(float64(sz.StreamTotalBytes) / o.scale)
	if !o.fullUsage {
		sz.UsageBytes = int64(float64(sz.UsageBytes) / o.scale)
	}
	if o.streamEntries > 0 {
		sz.StreamEntries = o.streamEntries
	}
	setVar(t, &hooks.EngineSizes, sz)
	setVar(t, &hooks.MetadataBytes, int64(float64(hooks.MetadataBytes)/o.scale))
	if o.throttle != nil {
		setVar(t, &capture.WriteSeam, o.throttle.wrap)
	}
	if o.pause != nil {
		setVar(t, &capture.SequencerPause, o.pause.hook)
	}
	if o.gcEvery > 0 {
		setVar(t, &plugin.GCEvery, o.gcEvery)
	}
	r := &k10Run{r1Run: newR1Run(t)}
	r.observeHook = r.recordHook
	go r.sampleK10()
	return r
}

// sampleK10 records the usage budget's peak, and samples every goroutine's stack every 200 ms for
// C1: a hook call is never inside the write path (the write queue, the capture runtime or the
// outbox).
func (r *k10Run) sampleK10() {
	e := r.h.Plugin.Engine()
	buf := make([]byte, 4<<20)
	last := time.Time{}
	for {
		select {
		case <-r.stop:
			return
		case <-time.After(20 * time.Millisecond):
		}
		for v := e.UsageBytes(); ; {
			if old := r.usagePeak.Load(); v <= old || r.usagePeak.CompareAndSwap(old, v) {
				break
			}
		}
		if time.Since(last) < 200*time.Millisecond {
			continue
		}
		last = time.Now()
		n := runtime.Stack(buf, true)
		for n == len(buf) {
			buf = make([]byte, 2*len(buf))
			n = runtime.Stack(buf, true)
		}
		for _, g := range strings.Split(string(buf[:n]), "\n\n") {
			if !strings.Contains(g, "plugin.(*Plugin).Hook(") {
				continue
			}
			if strings.Contains(g, "capture.(*writeQueue)") || strings.Contains(g, "capture.(*Runtime)") || strings.Contains(g, "outbox.(*Outbox)") {
				if r.hookStack.Add(1) == 1 {
					r.stackWhat.Store(funcsOf(g, true))
				}
			}
		}
	}
}

// funcsOf lists a goroutine stack's function names (no paths or arguments), innermost first.
// heldStacks already follows the creator, so it can omit the creation line.
func funcsOf(g string, includeCreator bool) string {
	var fns []string
	for _, l := range strings.Split(g, "\n") {
		if l == "" || strings.HasPrefix(l, "\t") || strings.HasPrefix(l, "goroutine ") {
			continue
		}
		if !includeCreator && strings.HasPrefix(l, "created by ") {
			continue
		}
		if i := strings.LastIndexByte(l, '('); i > 0 {
			l = l[:i]
		}
		if j := strings.LastIndexByte(l, '/'); j >= 0 {
			l = l[j+1:]
		}
		fns = append(fns, l)
	}
	return strings.Join(fns, " < ")
}

// recordHook covers the same calls as hookMax, including warm-up and
// production bodies. Calibration and the separate stall holder are excluded.
func (r *k10Run) recordHook(d time.Duration) {
	us := d.Microseconds()
	b := 0
	for us > 0 && b < len(r.hist)-1 {
		us >>= 1
		b++
	}
	r.hist[b].Add(1)
}

func TestMixedHookMeasurements(t *testing.T) {
	r := newK10(t, k10Opts{scale: 1})
	p := pW2Meta
	p.streamShare = 0
	r.exchange(p, r.newConv(p, rand.New(rand.NewSource(11))))
	n, _ := r.nonStream("production-shaped request", "synthetic answer")
	if n != len(plugintest.ClaudeBody("r1-2 production-shaped request")) {
		t.Fatalf("credited %d request bytes", n)
	}
	var calls int64
	for i := range r.hist {
		calls += r.hist[i].Load()
	}
	if calls != 10 {
		t.Fatalf("measured %d hooks, want 5 session and 5 R1", calls)
	}
	if stored, offered := r.settleR1(); stored != 10 || offered != 10 {
		t.Fatalf("stored %d of %d", stored, offered)
	}
}

// hookQuantile returns the latency under which a fraction q of the hook calls fell (a power-of-two
// bucket's upper bound).
func (r *k10Run) hookQuantile(q float64) time.Duration {
	var n int64
	for i := range r.hist {
		n += r.hist[i].Load()
	}
	if n == 0 {
		return 0
	}
	want, seen := int64(float64(n)*q+0.5), int64(0)
	for i := range r.hist {
		if seen += r.hist[i].Load(); seen >= want {
			return time.Duration(int64(1)<<i) * time.Microsecond
		}
	}
	return 0
}

// ---- profiles and the session-shaped driver ----

// k10Profile is a session-shaped load: conversations whose requests resend their whole history.
type k10Profile struct {
	name        string
	rate        float64 // exchanges per second
	conc        int     // conversations in flight (one goroutine each)
	pieceBytes  int     // bytes of one history message
	histMin     int     // a conversation's first request carries histMin to histMin+histSpread messages
	histSpread  int
	histMax     int     // past it the conversation ends and a new one starts
	streamShare float64 // share of exchanges streamed
	chunksMin   int
	chunksMax   int
	chunkGap    time.Duration
	burstEvery  time.Duration // a burst at the start of every burstEvery (0: none) ...
	burstLen    time.Duration // ... lasting burstLen ...
	burstFactor float64       // ... at this multiple of the rate
}

// Profiles (design section 10). P-W1: 2 exchanges/s from 16 conversations of 1 KiB messages, about
// 400 messages a request (about 47 MiB of request body a minute). P-W2: 0.5 exchanges/s, 80% streamed
// with 150 to 245 chunks, messages of 1.75 KiB (about 20 MiB a minute, bursts to 47). P-Flood: P-W1
// times 4.
var (
	pW1 = k10Profile{name: "P-W1", rate: 2, conc: 16, pieceBytes: 1 << 10, histMin: 200, histSpread: 400, histMax: 600}
	pW2 = k10Profile{name: "P-W2", rate: 0.5, conc: 4, pieceBytes: 1792, histMin: 200, histSpread: 400, histMax: 600,
		streamShare: 0.8, chunksMin: 150, chunksMax: 245, chunkGap: 8 * time.Millisecond,
		burstEvery: 60 * time.Second, burstLen: 15 * time.Second, burstFactor: 2.35}
	// pW2Meta is P-W2's exchanges with short histories of small messages: its metadata without its
	// request bodies, for the scenarios that offer those bodies production-shaped instead (S4, S8).
	pW2Meta = k10Profile{name: "P-W2 metadata", rate: 0.5, conc: 4, pieceBytes: 64, histMin: 20, histSpread: 40, histMax: 120,
		streamShare: 0.8, chunksMin: 150, chunksMax: 245, chunkGap: 8 * time.Millisecond,
		burstEvery: 60 * time.Second, burstLen: 15 * time.Second, burstFactor: 2.35}
	pFlood = k10Profile{name: "P-Flood", rate: 8, conc: 64, pieceBytes: 1 << 10, histMin: 200, histSpread: 400, histMax: 600}
)

// k10Conv is one conversation of the driver.
type k10Conv struct {
	id   int64
	hist int // messages its next request carries
	rng  *rand.Rand
}

func (r *k10Run) newConv(p k10Profile, rng *rand.Rand) *k10Conv {
	// The last message must be from the user, so the generated response
	// reappears as an assistant message on the next request.
	first := p.histMin | 1
	choices := 1 + (p.histMin+p.histSpread-first)/2
	return &k10Conv{id: r.nConv.Add(1), hist: first + 2*rng.Intn(choices), rng: rng}
}

// message writes message i of conversation c: a tag naming it and size bytes of random letters
// chosen by (c, i), so every message is distinct and each request repeats its earlier ones exactly.
func message(b *bytes.Buffer, c int64, i, size int) {
	text := prodText()
	tag := fmt.Sprintf("k10 c%d m%d ", c, i)
	off := int((uint64(c)*1_000_003 + uint64(i)*7_919) % uint64(len(text)-size))
	b.WriteString(tag)
	b.WriteString(text[off : off+max(size-len(tag), 1)])
}

// request returns the Claude request of conversation c with n messages (alternately user and
// assistant, the last a user message).
func request(c int64, n, size int) []byte {
	var b bytes.Buffer
	b.Grow(n*(size+64) + 128)
	b.WriteString(`{"model":"model-x","max_tokens":16,"system":"synthetic system prompt","messages":[`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		b.WriteString(`{"role":"` + role + `","content":[{"type":"text","text":"`)
		message(&b, c, i, size)
		b.WriteString(`"}]}`)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

// exchange offers one exchange of conversation c and its usage record: the request with its history,
// a non-stream or streamed reply (the message the next request carries as the assistant's), the
// completion and the usage record. The history grows by two messages; past histMax the conversation
// starts over as a new one.
func (r *k10Run) exchange(p k10Profile, c *k10Conv) {
	rid := fmt.Sprintf("r1-%d", r.seq.Add(1))
	stream := p.streamShare > 0 && c.rng.Float64() < p.streamShare
	sx := r.suffixes
	if stream {
		sx = r.streamSx
	}
	for _, s := range sx {
		r.offer("ex/" + rid + s)
	}
	r.offer("usage/u-" + rid)
	r.exOffered.Add(1)
	body := request(c.id, c.hist, p.pieceBytes)
	r.bodyBytes.Add(int64(len(body)))
	meta := plugintest.Meta("/v1/messages")
	hdr := http.Header{"X-Claude-Code-Session-Id": {fmt.Sprintf("k10-conv-%d", c.id)}}
	r.call(protocol.MethodRequestInterceptBefore, plugintest.BeforeAuth(rid, "claude", body, hdr, meta))
	r.call(protocol.MethodRequestInterceptAfter, plugintest.AfterAuth(rid))
	var reply bytes.Buffer
	message(&reply, c.id, c.hist, p.pieceBytes)
	if stream {
		n := p.chunksMin + c.rng.Intn(p.chunksMax-p.chunksMin+1)
		r.streamReply(rid, reply.String(), n, p.chunkGap)
	} else {
		r.call(protocol.MethodResponseInterceptAfter, plugintest.Response(rid, "claude", claudeReply(reply.String()), meta))
	}
	r.call(protocol.MethodRequestComplete, plugintest.Complete(rid, "succeeded", meta))
	r.call(protocol.MethodUsageHandle, plugintest.Usage("u-"+rid, "sk-cpa-synthetic", "synthetic-source", ""))
	if c.hist += 2; c.hist > p.histMax {
		*c = *r.newConv(p, c.rng)
	}
}

// streamReply sends a Claude stream of n chunk calls after the header-init: the start, n-2 text
// deltas cut from text, and the stop, gap apart. It records the chunk calls offered (header-init
// included) for the overflow accounting.
func (r *k10Run) streamReply(rid, text string, n int, gap time.Duration) {
	meta := plugintest.Meta("/v1/messages")
	r.chunks.Store(rid, n+1)
	r.call(protocol.MethodResponseInterceptStreamChunk, plugintest.Chunk(rid, "claude", -1, nil, meta))
	start := append(claudeEvent("message_start", `{"type":"message_start","message":{"id":"msg_`+rid+`","role":"assistant","content":[]}}`),
		claudeEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)...)
	r.call(protocol.MethodResponseInterceptStreamChunk, plugintest.Chunk(rid, "claude", 0, start, meta))
	deltas := max(n-2, 1)
	for i := 1; i <= deltas; i++ {
		time.Sleep(gap)
		part := text[(i-1)*len(text)/deltas : i*len(text)/deltas]
		r.call(protocol.MethodResponseInterceptStreamChunk, plugintest.Chunk(rid, "claude", i, claudeDelta(part), meta))
	}
	r.call(protocol.MethodResponseInterceptStreamChunk, plugintest.Chunk(rid, "claude", deltas+1, claudeStop, meta))
}

// The reply sent through the stream hooks must be the complete assistant
// message in the next request, even for a stream with more deltas than bytes.
func TestK10SessionReplay(t *testing.T) {
	r := newK10(t, k10Opts{scale: 1})
	for _, tc := range []struct{ chunks, size int }{{150, 1792}, {226, 1792}, {245, 1792}, {245, 64}} {
		p := pW2
		p.streamShare, p.chunkGap, p.chunksMin, p.chunksMax = 1, 0, tc.chunks, tc.chunks
		p.pieceBytes, p.histMin, p.histSpread, p.histMax = tc.size, 4, 2, 7
		c := r.newConv(p, rand.New(rand.NewSource(int64(tc.chunks))))
		if c.hist != 5 {
			t.Fatalf("initial history %d, want 5", c.hist)
		}
		id := c.id
		r.exchange(p, c)
		rid := fmt.Sprintf("r1-%d", r.seq.Load())
		if n, ok := r.chunks.Load(rid); !ok || n != tc.chunks+1 {
			t.Fatalf("%s chunk calls %v", rid, n)
		}
		type message struct {
			Role    string
			Content []struct{ Text string }
		}
		next := decode[struct{ Messages []message }](t, request(c.id, c.hist, p.pieceBytes)).Messages
		if len(next) != 7 || next[4].Role != "user" || next[5].Role != "assistant" || next[6].Role != "user" || len(next[5].Content) != 1 {
			t.Fatal("incorrect roles or content after streamed exchange")
		}
		want := next[5].Content[0].Text
		if len(want) != tc.size {
			t.Fatalf("history text length %d", len(want))
		}
		r.exchange(p, c)
		if c.id == id || c.hist != 5 {
			t.Fatal("rollover failed to start a new user-ended history")
		}
		r.settleR1()
		arch := r.archive()
		r.checkBases(arch)
		if budget, truncated := r.markers(arch); budget != 0 || truncated != 0 {
			t.Fatalf("unexpected fallback or truncation: %d, %d", budget, truncated)
		}
		key := wire.ExchangeResponseKey(rid, 0)
		if x := arch[key]; x.Truncated || int(x.Chunks) != tc.chunks {
			t.Fatalf("%s truncated=%t chunks=%d", key, x.Truncated, x.Chunks)
		}
		found := false
		for _, rec := range r.h.Srv.Envelopes(r.h.SourceID) {
			if rec.Envelope.Key != key {
				continue
			}
			for _, ref := range rec.Envelope.Refs {
				if _, raw, ok := r.h.Srv.Piece(ref); ok && string(raw) == want {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("%s: missing complete %d-byte answer for %d chunks", rid, tc.size, tc.chunks)
		}
	}
}

// k10Driver is a running session driver.
type k10Driver struct {
	p     k10Profile
	convs []*k10Conv
	quit  chan struct{}
	once  sync.Once
}

// end stops the driver's conversations after their exchange in progress.
func (d *k10Driver) end() { d.once.Do(func() { close(d.quit) }) }

// newDriver starts a profile's conversations without offering anything.
func (r *k10Run) newDriver(p k10Profile, seed int64) *k10Driver {
	d := &k10Driver{p: p, quit: make(chan struct{})}
	for i := 0; i < p.conc; i++ {
		d.convs = append(d.convs, r.newConv(p, rand.New(rand.NewSource(seed+int64(i)))))
	}
	return d
}

// warm starts a profile's conversations and offers each one's first exchange (non-stream), each once the previous
// one is stored (offered at once they would overrun a scaled-down pool: a hook returns before the
// workers split the body), then waits until the uploader acked everything: each conversation then has
// a base, so its next begin is a delta. A warm-up that shed a body fails.
func (r *k10Run) warm(p k10Profile, seed int64) *k10Driver {
	r.t.Helper()
	d := r.newDriver(p, seed)
	np := p
	np.streamShare = 0 // a stream's chunks only slow the warm-up down
	for _, c := range d.convs {
		r.exchange(np, c)
		rid := fmt.Sprintf("r1-%d", r.seq.Load())
		plugintest.WaitFor(r.t, "a warm-up exchange stored", func() bool { return r.has(wire.ExchangeCompletionKey(rid)) })
	}
	r.quiet()
	if dr := nonZero(r.h.Plugin.Engine().Stats.Dropped()); len(dr) != 0 {
		r.t.Fatalf("the warm-up dropped %v", dr)
	}
	return d
}

// drive runs the driver's conversations for dur (or until end), in the background: each conversation
// offers an exchange every conc/rate (divided by the burst factor inside a burst), staggered.
func (r *k10Run) drive(d *k10Driver, dur time.Duration) {
	p := d.p
	start := time.Now()
	stop := start.Add(dur)
	every := time.Duration(float64(p.conc) / p.rate * float64(time.Second))
	for i, c := range d.convs {
		r.loads.Add(1)
		go func() {
			defer r.loads.Done()
			next := start.Add(every * time.Duration(i) / time.Duration(len(d.convs)))
			for {
				select {
				case <-time.After(time.Until(next)):
				case <-d.quit:
					return
				case <-r.stop:
					return
				}
				if !time.Now().Before(stop) {
					return
				}
				r.exchange(p, c)
				step := every
				if p.burstEvery > 0 {
					if off := time.Since(start) % p.burstEvery; off < p.burstLen {
						step = time.Duration(float64(every) / p.burstFactor)
					}
				}
				next = next.Add(step)
			}
		}()
	}
}

// ---- holders ----

// k10Throttle is the deterministic writer throttle: while on, each capture write first takes commit,
// then each envelope's bytes (body JSON and pieces, so blob files too) over bps, before the real
// write runs. A stop's cut ends the wait (the write then fails as stopped), as it would end a real
// slow write that has not entered SQLite. written counts the bytes whose time has passed, so it grows
// smoothly within a long group.
type k10Throttle struct {
	commit  time.Duration
	bps     float64
	on      atomic.Bool
	written atomic.Int64 // envelope bytes throttled so far
	writes  atomic.Int64
}

func (th *k10Throttle) wrap(next capture.WriteFunc) capture.WriteFunc {
	return func(ctx context.Context, envs []outbox.NewEnvelope) (outbox.WriteResult, error) {
		if th.on.Load() {
			wait := func(d time.Duration) error {
				t := time.NewTimer(d)
				defer t.Stop()
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-t.C:
					return nil
				}
			}
			if err := wait(th.commit); err != nil {
				return outbox.WriteResult{}, err
			}
			for _, e := range envs {
				n, pn := int64(len(e.Body)), int64(0)
				for _, p := range e.Pieces {
					pn += int64(len(p.Bytes))
				}
				if err := wait(time.Duration(float64(n+pn) / th.bps * float64(time.Second))); err != nil {
					return outbox.WriteResult{}, err
				}
				th.written.Add(n + pn)
			}
			th.writes.Add(1)
		}
		return next(ctx, envs)
	}
}

// k10Pause holds the sequencer while held is set (CPU starvation). The hook returns at once when its
// context ends, so a stop is never held by it.
type k10Pause struct {
	held atomic.Bool
	in   atomic.Int64 // pauses entered
}

func (p *k10Pause) hook(ctx context.Context) {
	if !p.held.Load() {
		return
	}
	p.in.Add(1)
	for p.held.Load() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// fillPool reserves everything the content pool has free and returns the release (forcing every new
// body, chunk and top-up to be refused).
func fillPool(e *hooks.Engine) func() {
	var held int64
	for step := e.Pool.Cap(); step > 0; step /= 2 {
		for e.Pool.TryReserve(step) {
			held += step
		}
	}
	var once sync.Once
	return func() { once.Do(func() { e.Pool.Release(held) }) }
}

// ---- accounting and checks ----

// settleK10 waits for the loads, then until every offered key is stored or counted, exactly (C2).
func (r *k10Run) settleK10(limit time.Duration) (stored, offered int) {
	r.t.Helper()
	r.loads.Wait()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		n, off := r.stored()
		switch c := r.wholeLoss(); {
		case n+c == off:
			return n, off
		case n+c > off:
			r.t.Fatalf("C2: stored %d plus counted %d is more than offered %d: %v; missing by kind %v; refused by kind %v", n, c, off,
				nonZero(r.h.Plugin.Engine().Stats.Dropped()), r.missing(), refusedByKind(r.h.Plugin.Engine()))
		}
		time.Sleep(50 * time.Millisecond)
	}
	n, off := r.stored()
	r.t.Fatalf("C2: not every offered envelope was stored or counted: stored %d, counted %d, offered %d, dropped %v", n, r.wholeLoss(), off, nonZero(r.h.Plugin.Engine().Stats.Dropped()))
	return 0, 0
}

// missing returns the manifest keys not stored, by kind (attempt, begin, response, completion, usage).
func (r *k10Run) missing() map[string]int {
	rows, err := r.db.Query(`SELECT key FROM envelopes WHERE (key LIKE 'ex/r1-%' OR key LIKE 'usage/u-r1-%') AND NOT (state = 3 AND dead_reason IS 'superseded')`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			r.t.Fatal(err)
		}
		have[k] = true
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	out := map[string]int{}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k := range r.offered {
		if !have[k] {
			out[keyKind(k)]++
		}
	}
	return out
}

// keyKind names an envelope key's kind.
func keyKind(k string) string {
	if strings.HasPrefix(k, "usage/") {
		return "usage"
	}
	parts := strings.Split(k, "/")
	if len(parts) >= 3 {
		return parts[2]
	}
	return "other"
}

// k10Order is what C3 measured on the outbox.
type k10Order struct {
	rows      int // stored rows, seq contiguous over all of them
	exchanges int
	// respFirst and attemptFirst count exchanges with a response or an attempt stored before their
	// begin: the interleaving 0.1.6 allowed (a response built while its begin was still being split, or
	// a Control record against a worker's begin), which 0.1.7's order gate removes. Both must be 0.
	respFirst    int
	attemptFirst int
	example      string
}

// checkOrder is C3 on the outbox: seq is contiguous over every stored row, and per exchange its begin
// precedes its attempts and responses, and its completion follows every begin and response.
func (r *k10Run) checkOrder() k10Order {
	r.t.Helper()
	rows, err := r.db.Query(`SELECT seq, key FROM envelopes ORDER BY seq`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	type ex struct{ maxBegin, minResp, maxResp, minAttempt, completion int64 }
	byRID := map[string]*ex{}
	var prev, n int64
	for rows.Next() {
		var seq int64
		var k string
		if err := rows.Scan(&seq, &k); err != nil {
			r.t.Fatal(err)
		}
		if n > 0 && seq != prev+1 {
			r.t.Fatalf("C3: seq jumps from %d to %d", prev, seq)
		}
		prev, n = seq, n+1
		parts := strings.Split(k, "/")
		if len(parts) < 3 || parts[0] != "ex" {
			continue
		}
		x := byRID[parts[1]]
		if x == nil {
			x = &ex{minResp: -1, minAttempt: -1}
			byRID[parts[1]] = x
		}
		switch parts[2] {
		case "begin":
			x.maxBegin = max(x.maxBegin, seq)
		case "response":
			if x.minResp < 0 || seq < x.minResp {
				x.minResp = seq
			}
			x.maxResp = max(x.maxResp, seq)
		case "attempt":
			if x.minAttempt < 0 || seq < x.minAttempt {
				x.minAttempt = seq
			}
		case "completion":
			x.completion = seq
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	o := k10Order{rows: int(n), exchanges: len(byRID)}
	bad := 0
	for rid, x := range byRID {
		if x.completion > 0 && (x.maxBegin > x.completion || x.maxResp > x.completion) {
			if bad++; bad == 1 {
				r.t.Errorf("C3: exchange %s: completion %d before its last begin %d or response %d", rid, x.completion, x.maxBegin, x.maxResp)
			}
		}
		if x.minResp >= 0 && x.maxBegin > x.minResp {
			if o.respFirst++; o.example == "" {
				o.example = fmt.Sprintf("exchange %s: begin %d after response %d", rid, x.maxBegin, x.minResp)
			}
		}
		if x.minAttempt >= 0 && x.maxBegin > x.minAttempt {
			if o.attemptFirst++; o.example == "" {
				o.example = fmt.Sprintf("exchange %s: begin %d after attempt %d", rid, x.maxBegin, x.minAttempt)
			}
		}
	}
	if bad > 0 {
		r.t.Fatalf("C3: %d exchanges with the completion out of order", bad)
	}
	if o.respFirst > 0 || o.attemptFirst > 0 {
		r.t.Fatalf("C3: of %d exchanges, %d stored a response and %d an attempt before their begin (first: %s)", o.exchanges, o.respFirst, o.attemptFirst, o.example)
	}
	return o
}

// archivedBody is what C3 and the marker checks read of an uploaded begin or response.
type archivedBody struct {
	kind         wire.Kind
	seq          uint64
	outboxID     string
	HeaderInitAt *time.Time `json:"header_init_at"`
	Truncated    bool       `json:"truncated"`
	Chunks       uint32     `json:"chunks"`
	Body         wire.Body  `json:"body"`
}

// visitStored reads the canonical bytes from the disposable outbox, even
// after the writer has stopped. Only compressed rows need a zstd decoder.
func (r *k10Run) visitStored(visit func(seq uint64, key string, state int, raw []byte)) {
	r.t.Helper()
	rows, err := r.db.Query(`SELECT seq,key,state,body,body_len FROM envelopes ORDER BY seq`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		r.t.Fatal(err)
	}
	defer dec.Close()
	for rows.Next() {
		var seq uint64
		var key string
		var state, size int
		var raw []byte
		if err := rows.Scan(&seq, &key, &state, &raw, &size); err != nil {
			r.t.Fatal(err)
		}
		if len(raw) != size {
			raw, err = dec.DecodeAll(raw, nil)
			if err != nil || len(raw) != size {
				r.t.Fatalf("read stored %s: %d of %d bytes, err %v", key, len(raw), size, err)
			}
		}
		visit(seq, key, state, raw)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
}

// archive requires every local row to have an acknowledgment for the same
// bytes. The final result may follow retries. A conflict is a receipt for
// a different body, and a dead letter can also leave the pending set empty.
func (r *k10Run) archive() map[string]archivedBody {
	r.t.Helper()
	r.quiet()
	last := map[uint64]clienttest.Received{}
	for _, rec := range r.h.Srv.Envelopes(r.h.SourceID) {
		last[rec.Envelope.Seq] = rec
	}
	out := map[string]archivedBody{}
	r.visitStored(func(seq uint64, k string, state int, raw []byte) {
		rec, ok := last[seq]
		if state != 2 || !ok || rec.Envelope.Key != k || (rec.Status != wire.StatusOK && rec.Status != wire.StatusDuplicate) || !bytes.Equal(rec.Raw, raw) {
			r.t.Fatalf("unacknowledged archive row %s seq %d state %d status %q", k, seq, state, rec.Status)
		}
		env := rec.Envelope
		if env.Kind != wire.KindExchangeBegin && env.Kind != wire.KindExchangeResponse {
			return
		}
		b := decode[archivedBody](r.t, env.Body)
		b.kind, b.seq, b.outboxID = env.Kind, seq, env.OutboxID
		out[k] = b
	})
	return out
}

// checkBases is C3's base rule on the archive: no stored begin's base names a begin stored without its
// body. It returns the begins that are keyframes (no base) and deltas.
func (r *k10Run) checkBases(arch map[string]archivedBody) (keyframes, deltas int) {
	r.t.Helper()
	for k, b := range arch {
		if b.kind != wire.KindExchangeBegin {
			continue
		}
		if b.Body.Base == nil {
			keyframes++
			continue
		}
		deltas++
		base, ok := arch[b.Body.Base.Key]
		if !ok {
			r.t.Fatalf("C3: begin %s names base %s, which was not archived", k, b.Body.Base.Key)
		}
		if base.kind != wire.KindExchangeBegin || base.outboxID != b.outboxID || base.seq >= b.seq {
			r.t.Fatalf("C3: %s base %s is not an earlier begin in the same outbox", k, b.Body.Base.Key)
		}
		if base.Body.Dropped != "" {
			r.t.Fatalf("C3: begin %s names base %s, stored without its body (%s)", k, b.Body.Base.Key, base.Body.Dropped)
		}
	}
	return keyframes, deltas
}

// markers counts the archived begins and responses marked body_budget and the truncated responses, and
// fails a begin or response that has neither its body nor a marker.
func (r *k10Run) markers(arch map[string]archivedBody) (bodyBudget, truncated int) {
	r.t.Helper()
	for k, b := range arch {
		switch {
		case b.Body.Dropped == wire.DroppedBodyBudget:
			bodyBudget++
		case b.Body.Dropped != "":
		case b.Body.N == 0 && len(b.Body.Items) == 0 && b.Body.Base == nil && (b.kind == wire.KindExchangeBegin || !b.Truncated):
			r.t.Fatalf("%s stored with neither its body nor a marker", k)
		}
		if b.Truncated {
			truncated++
		}
	}
	return bodyBudget, truncated
}

// checkMemory is C4: the pool's peak within its capacity, the metadata and usage budgets' peaks within
// theirs (forced adjustments of records already admitted may pass a budget by their estimate error;
// the overshoot is logged and bounded at 1%), and the live heap's growth since the window began
// within the budgets' peaks plus r1Slack, plus what the in-process fake archive retained of the uploads
// meanwhile (it only grows, so its size at the end bounds its size at the heap's peak).
func (r *k10Run) checkMemory(rt *capture.Runtime) string {
	r.t.Helper()
	e := r.h.Plugin.Engine()
	if rt == nil {
		r.t.Fatal("C4: missing measured runtime")
	}
	metaPeak, queuePeak := r1Gauges(rt)
	poolPeak, usagePeak := e.Pool.Peak(), r.usagePeak.Load()
	live := int64(r.live.Load()) - int64(r.base)
	archived := r.h.Srv.RetainedBytes() - r.archive0
	msg := fmt.Sprintf("pool_peak=%.2f/%.2f MiB metadata_peak=%.2f/%.2f MiB usage_peak=%.2f/%.2f MiB queue_peak=%d live_growth=%.1f MiB fake_archive_growth=%.1f MiB",
		mib(poolPeak), mib(e.Pool.Cap()), mib(metaPeak), mib(e.Metadata.Cap()), mib(usagePeak), mib(e.UsageCap()), queuePeak, mib(live), mib(archived))
	if poolPeak > e.Pool.Cap() {
		r.t.Fatalf("C4: %s: the pool passed its capacity", msg)
	}
	if metaPeak > e.Metadata.Cap()+e.Metadata.Cap()/100 || usagePeak > e.UsageCap()+e.UsageCap()/100 {
		r.t.Fatalf("C4: %s: a budget passed its capacity by more than 1%%", msg)
	}
	if bound := poolPeak + usagePeak + metaPeak + r1Slack + archived; live > bound {
		r.t.Fatalf("C4: %s: the live heap grew past the budgets' peaks plus %d MiB and the fake archive's growth", msg, r1Slack>>20)
	}
	return msg
}

// refusedByKind returns the metadata budget's refusals by kind.
func refusedByKind(e *hooks.Engine) map[string]uint64 {
	o := e.Stats.Other()
	out := map[string]uint64{}
	for _, k := range []string{"attempt", "response", "begin", "completion"} {
		out[k] = o["metadata_budget."+k]
	}
	return out
}

func mib(n int64) float64 { return float64(n) / (1 << 20) }

// checkSettled is C5: after settling every budget is back to 0 and the write queue is empty.
func (r *k10Run) checkSettled() {
	r.t.Helper()
	e := r.h.Plugin.Engine()
	_, _, rt := r.h.Plugin.Runtime()
	deadline := time.Now().Add(30 * time.Second)
	for {
		q, _ := rt.WriteQueue()
		if e.Pool.Used() == 0 && e.Pool.StreamUsed() == 0 && e.Metadata.Used() == 0 && e.UsageBytes() == 0 && q == 0 {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("C5: not settled: pool %d, stream %d, metadata %d, usage %d, queue %d", e.Pool.Used(), e.Pool.StreamUsed(), e.Metadata.Used(), e.UsageBytes(), q)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// checkHooks is C1: no hook call took over 250 ms (the 0.1.6 scenarios' bound) and no hook goroutine
// was ever sampled inside the write path. It returns the latencies for the log.
func (r *k10Run) checkHooks() string {
	r.t.Helper()
	maxd := time.Duration(r.hookMax.Load())
	msg := fmt.Sprintf("hook_p50<=%v hook_p99<=%v hook_max=%v", r.hookQuantile(0.5), r.hookQuantile(0.99), maxd.Round(time.Microsecond))
	if r.hookQuantile(1) == 0 {
		r.t.Fatal("C1: no hook samples")
	}
	if n := r.hookStack.Load(); n > 0 {
		r.t.Fatalf("C1: %d hook goroutines sampled inside the write path, first: %v", n, r.stackWhat.Load())
	}
	if maxd > 250*time.Millisecond {
		r.t.Fatalf("C1: %s: a hook call took over 250 ms", msg)
	}
	return msg
}

// finish checks the write path and acknowledged bases after settleK10.
// Callers use the archive for scenario-specific marker and truncation checks.
func (r *k10Run) finish(name string, stored, offered int) map[string]archivedBody {
	r.t.Helper()
	ord := r.checkOrder()
	r.checkSettled()
	hooksMsg := r.checkHooks()
	_, _, rt := r.h.Plugin.Runtime()
	memMsg := r.checkMemory(rt)
	arch := r.archive()
	kf, dl := r.checkBases(arch)
	other := r.h.Plugin.Engine().Stats.Other()
	enc := fmt.Sprintf("begin_delta=%d begin_keyframe{no_base=%d interval=%d short_prefix=%d dropped=%d}", other["begin_delta"],
		other["begin_keyframe.no_base"], other["begin_keyframe.interval"], other["begin_keyframe.short_prefix"], other["begin_keyframe.dropped"])
	r.t.Logf("%s: offered=%d stored=%d counted=%d rows=%d response_before_begin=%d/%d attempt_before_begin=%d (%s) dropped=%v %s %s %s archived_keyframes=%d archived_deltas=%d exchanges=%d conversations=%d body_mib=%.1f",
		name, offered, stored, r.wholeLoss(), ord.rows, ord.respFirst, ord.exchanges, ord.attemptFirst, ord.example, nonZero(r.h.Plugin.Engine().Stats.Dropped()), hooksMsg, memMsg, enc, kf, dl,
		r.exOffered.Load(), r.nConv.Load(), mib(r.bodyBytes.Load()))
	return arch
}

// startWindow marks the start of the measured window: the live heap's base and its peak.
func (r *k10Run) startWindow() {
	runtime.GC()
	r.archive0 = r.h.Srv.RetainedBytes()
	r.base = liveHeap()
	r.live.Store(0)
	r.inStall.Store(true)
}
