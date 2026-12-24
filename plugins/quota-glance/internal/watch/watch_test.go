// The tests live in package watch so they can remove the underlying watch the
// way a filesystem would, which is the failure the backstop exists to cover.
package watch

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// commit writes by atomic rename, exactly as quota-cache does.
func commit(t *testing.T, path, body string) {
	t.Helper()
	temp, err := os.CreateTemp(filepath.Dir(path), ".snapshot-*")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := temp.WriteString(body); err != nil {
		t.Fatal(err)
	}
	if err := temp.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		t.Fatal(err)
	}
}

func start(t *testing.T, path string, backstop time.Duration) (*Watcher, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	w, err := Start(Options{
		Path:     path,
		Debounce: 40 * time.Millisecond,
		Backstop: backstop,
		OnChange: func() { calls.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	// The owner releases the startup read once it has finished wiring itself
	// up, exactly as the runtime does.
	w.Begin()
	// Start reads once before any event, so a restart serves data immediately.
	waitFor(t, &calls, 1)
	return w, &calls
}

func waitFor(t *testing.T, calls *atomic.Int64, want int64) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if calls.Load() >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("reloads = %d; want %d", calls.Load(), want)
}

// quota-cache commits by renaming a temporary file over the target, which
// replaces the inode. Watching the file path would follow the old inode and go
// deaf after the first refresh, so the watch is on the directory.
func TestAtomicRenameProducesExactlyOneDebouncedReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	commit(t, path, `{"schema":1}`)
	w, calls := start(t, path, time.Hour)

	commit(t, path, `{"schema":1,"n":1}`)
	waitFor(t, calls, 2)
	// One rename can surface as several events; they must collapse into one.
	time.Sleep(200 * time.Millisecond)
	if got := calls.Load(); got != 2 {
		t.Fatalf("one rename produced %d reloads; want 1 after the startup read", got-1)
	}

	// A second rename replaces the inode again. A file watch would be deaf by
	// now; a directory watch still fires.
	commit(t, path, `{"schema":1,"n":2}`)
	waitFor(t, calls, 3)
	time.Sleep(200 * time.Millisecond)
	if got := calls.Load(); got != 3 {
		t.Fatalf("reloads = %d; want 3", got)
	}
	if state := w.State(); !state.Watching || state.Directory != dir {
		t.Fatalf("state = %+v", state)
	}
}

// Several rapid commits collapse. The dashboard needs the latest document,
// not one rebuild per write.
//
// A debounce window opens at the first event and fires once, whatever else
// arrives inside it, so a burst can cause at most one reload per window it
// spans, plus one for events delivered just after the last commit. The bound
// is taken from how long the burst actually took rather than assumed: on a
// slow runner eight commits can outlast one window, and a fixed bound then
// fails on a watcher that is collapsing exactly as it should.
func TestBurstOfWritesCollapses(t *testing.T) {
	const commits, debounce = 8, 250 * time.Millisecond
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	commit(t, path, `{"schema":1}`)
	var calls atomic.Int64
	w, err := Start(Options{Path: path, Debounce: debounce, Backstop: time.Hour, Heartbeat: time.Hour, OnChange: func() { calls.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	w.Begin()
	waitFor(t, &calls, 1)

	started := time.Now()
	for i := 0; i < commits; i++ {
		commit(t, path, `{"schema":1,"n":`+string(rune('0'+i))+`}`)
	}
	burst := time.Since(started)
	allowed := int64(burst/debounce) + 2
	if allowed >= commits {
		t.Skipf("%d commits took %v, %d debounce windows; there is no burst left to collapse", commits, burst, allowed-1)
	}
	waitFor(t, &calls, 2)
	time.Sleep(debounce + 150*time.Millisecond)
	if got := calls.Load() - 1; got > allowed {
		t.Fatalf("%d commits in %v produced %d reloads; at most %d windows can fire, so debounce is not collapsing them",
			commits, burst, got, allowed)
	}
}

// quota-cache publishes its credit state beside the snapshot, on its own
// schedule. A write to it alone must reload, or the card would wait for the
// next snapshot write. Its meter is no longer read here, so a meter write is
// ignored like any other file.
func TestACreditStateWriteReloads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	credits := filepath.Join(dir, "snapshot.credits.json")
	commit(t, path, `{"schema":1}`)
	var calls atomic.Int64
	w, err := Start(Options{Path: path, CreditsPath: credits, Debounce: 40 * time.Millisecond, Backstop: time.Hour, OnChange: func() { calls.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	w.Begin()
	waitFor(t, &calls, 1)

	commit(t, credits, `{"schema":1}`)
	waitFor(t, &calls, 2)
	// Any other file in the directory is still ignored.
	commit(t, filepath.Join(dir, "unrelated.json"), `{}`)
	commit(t, filepath.Join(dir, "snapshot.meter.json"), `{"schema":1}`)
	time.Sleep(200 * time.Millisecond)
	if got := calls.Load(); got != 2 {
		t.Fatalf("reloads = %d; an unrelated file reloaded", got)
	}
}

// quota-cache 0.6.0 publishes its OpenAI API credit state in a file of its
// own beside the snapshot, on the Claude state's schedule. A write to it alone
// reloads, and the backstop fingerprints it, so a missed write is noticed
// too. Its meter is not read here, so a write to that is ignored.
func TestAWriteToTheOpenAICreditStateReloads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	openai := filepath.Join(dir, "snapshot.openai-credits.json")
	commit(t, path, `{"schema":1}`)
	var calls atomic.Int64
	w, err := Start(Options{Path: path, CreditsPath: filepath.Join(dir, "snapshot.credits.json"), OpenAICreditsPath: openai,
		Debounce: 40 * time.Millisecond, Backstop: time.Hour, Heartbeat: time.Hour, OnChange: func() { calls.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	w.Begin()
	waitFor(t, &calls, 1)

	commit(t, openai, `{"schema":1}`)
	waitFor(t, &calls, 2)
	commit(t, filepath.Join(dir, "snapshot.openai-meter.json"), `{"schema":1}`)
	time.Sleep(200 * time.Millisecond)
	if got := calls.Load(); got != 2 {
		t.Fatalf("reloads = %d; the OpenAI meter reloaded", got)
	}

	// The backstop alone, with events never debounced into a reload.
	var polls atomic.Int64
	polled, err := Start(Options{Path: path, OpenAICreditsPath: openai, Debounce: time.Hour, Backstop: 50 * time.Millisecond, Heartbeat: time.Hour,
		OnChange: func() { polls.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(polled.Close)
	polled.Begin()
	waitFor(t, &polls, 1)
	commit(t, openai, `{"schema":1,"padding":"aaaaaaaa"}`)
	waitFor(t, &polls, 2)
	if polled.State().Backstops == 0 {
		t.Fatal("the OpenAI credit state write was not picked up by the backstop")
	}
}

// quota-cache 0.10.0 publishes its Google Cloud credit state in a file of
// its own beside the snapshot, on the Claude state's schedule. A write to it
// alone reloads, and the backstop fingerprints it, so a missed write is
// noticed too. Its meter, organizations and settings are not read here, so a
// write to those is ignored.
func TestAWriteToTheGoogleCreditStateReloads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	google := filepath.Join(dir, "snapshot.google-credits.json")
	commit(t, path, `{"schema":1}`)
	var calls atomic.Int64
	w, err := Start(Options{Path: path, CreditsPath: filepath.Join(dir, "snapshot.credits.json"),
		OpenAICreditsPath: filepath.Join(dir, "snapshot.openai-credits.json"), GoogleCreditsPath: google,
		Debounce: 40 * time.Millisecond, Backstop: time.Hour, Heartbeat: time.Hour, OnChange: func() { calls.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	w.Begin()
	waitFor(t, &calls, 1)

	commit(t, google, `{"schema":1}`)
	waitFor(t, &calls, 2)
	for _, name := range []string{"snapshot.google-meter.json", "snapshot.google-organizations.json", "snapshot.google-settings.json"} {
		commit(t, filepath.Join(dir, name), `{"schema":1}`)
	}
	time.Sleep(200 * time.Millisecond)
	if got := calls.Load(); got != 2 {
		t.Fatalf("reloads = %d; a Google file other than the credit state reloaded", got)
	}

	// The backstop alone, with events never debounced into a reload.
	var polls atomic.Int64
	polled, err := Start(Options{Path: path, GoogleCreditsPath: google, Debounce: time.Hour, Backstop: 50 * time.Millisecond, Heartbeat: time.Hour,
		OnChange: func() { polls.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(polled.Close)
	polled.Begin()
	waitFor(t, &polls, 1)
	commit(t, google, `{"schema":1,"padding":"aaaaaaaa"}`)
	waitFor(t, &polls, 2)
	if polled.State().Backstops == 0 {
		t.Fatal("the Google credit state write was not picked up by the backstop")
	}
}

// The backstop fingerprints the credit state too, so a missed write to it is
// still noticed.
func TestBackstopNoticesAMissedCreditStateWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	credits := filepath.Join(dir, "snapshot.credits.json")
	commit(t, path, `{"schema":1}`)
	var calls atomic.Int64
	w, err := Start(Options{Path: path, CreditsPath: credits, Debounce: time.Hour, Backstop: 50 * time.Millisecond, Heartbeat: time.Hour,
		OnChange: func() { calls.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	w.Begin()
	waitFor(t, &calls, 1)

	commit(t, credits, `{"schema":1,"padding":"aaaaaaaa"}`)
	waitFor(t, &calls, 2)
	if w.State().Backstops == 0 {
		t.Fatal("the credit state write was not picked up by the backstop")
	}
}

// fsnotify does not deliver reliably on every filesystem. When the watch is
// removed underneath it, the plugin must still notice a change, or the
// dashboard silently freezes on data that looks current.
func TestStatBackstopFiresWhenTheWatchIsRemovedUnderneathIt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	commit(t, path, `{"schema":1}`)
	w, calls := start(t, path, 150*time.Millisecond)

	// Remove the watch the way a filesystem that stops delivering would.
	if err := w.fs.Remove(dir); err != nil {
		t.Fatal(err)
	}
	before := calls.Load()

	// Change the file without a usable event. Size differs, so the stat
	// fingerprint changes.
	commit(t, path, `{"schema":1,"changed":true,"padding":"aaaaaaaaaaaaaaaa"}`)
	waitFor(t, calls, before+1)

	state := w.State()
	if state.Backstops == 0 {
		t.Fatal("the change was not picked up by the stat backstop")
	}
	// The backstop also re-adds the watch, so a transient failure recovers.
	if !state.Watching {
		t.Fatalf("watch was not re-added: %+v", state)
	}
}

// A quiet file must not produce reloads: the backstop compares a fingerprint
// rather than firing on every tick.
func TestBackstopDoesNotFireWithoutAChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	commit(t, path, `{"schema":1}`)
	_, calls := start(t, path, 50*time.Millisecond)

	time.Sleep(400 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("reloads = %d; an unchanged file must not trigger a rebuild", got)
	}
}

// A missing snapshot is not fatal: the watcher keeps running so the dashboard
// recovers by itself when quota-cache writes again.
func TestMissingFileIsNotFatalAndRecovers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	_, calls := start(t, path, 100*time.Millisecond)

	commit(t, path, `{"schema":1}`)
	waitFor(t, calls, 2)

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	waitFor(t, calls, 3)
}

// Close must not hang on a watcher that was never released, which is the state
// a partially-failed configure leaves behind.
func TestCloseBeforeBeginDoesNotHang(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	commit(t, path, `{"schema":1}`)
	var calls atomic.Int64
	w, err := Start(Options{Path: path, OnChange: func() { calls.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { w.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Close hung on a watcher that was never begun")
	}
}

func TestStartRejectsIncompleteOptions(t *testing.T) {
	if _, err := Start(Options{OnChange: func() {}}); err == nil {
		t.Fatal("a watch without a path was accepted")
	}
	if _, err := Start(Options{Path: "/tmp/x"}); err == nil {
		t.Fatal("a watch without a handler was accepted")
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	commit(t, path, `{"schema":1}`)
	w, _ := start(t, path, time.Hour)
	w.Close()
	w.Close()
}

// fsnotify closes both of its channels from a single defer when its backend
// hits an unrecoverable read error. The stat backstop exists precisely for
// "fsnotify does not deliver reliably on every filesystem" — so it must outlive
// that, or the dashboard freezes permanently while health reports it healthy.
func TestBackstopOutlivesFsnotifyGivingUp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	commit(t, path, `{"schema":1}`)
	w, calls := start(t, path, 100*time.Millisecond)

	// Close the watcher the way its backend does on an unrecoverable error.
	if err := w.fs.Close(); err != nil {
		t.Fatal(err)
	}
	before := calls.Load()
	commit(t, path, `{"schema":1,"changed":true,"padding":"aaaaaaaaaaaaaaaaaaaa"}`)
	waitFor(t, calls, before+1)

	state := w.State()
	if state.Backstops == 0 {
		t.Fatal("the change was picked up by neither events nor the backstop")
	}
	// And health must say so rather than claiming a healthy watch.
	if state.Watching || state.LastError == "" {
		t.Fatalf("health reports a healthy watcher after delivery stopped: %+v", state)
	}
	// It must keep working, not fire once and die.
	before = calls.Load()
	commit(t, path, `{"schema":1,"changed":true,"padding":"bbbbbbbbbbbbbbbbbbbbbbbbbbbb"}`)
	waitFor(t, calls, before+1)
}

// Close releases the start gate so it cannot hang on a watcher that was never
// begun. It must not then run the startup read it was cancelling.
func TestCloseBeforeBeginRunsNoCallback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	commit(t, path, `{"schema":1}`)
	var calls atomic.Int64
	w, err := Start(Options{Path: path, OnChange: func() {
		calls.Add(1)
		time.Sleep(2 * time.Second)
	}})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	w.Close()
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("Close took %v; it waited on the callback it was cancelling", elapsed)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("OnChange ran %d times after a Close that preceded Begin", got)
	}
}

// Request activity comes from the host roster, not from the snapshot, so it
// moves while the file sits still. Without the heartbeat the strip under each
// address would only advance when quota-cache next wrote — every fifteen
// minutes by default — and would be presented as live.
func TestHeartbeatRebuildsWithNoChangeAtAll(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	commit(t, path, `{"schema":1}`)

	var calls atomic.Int64
	w, err := Start(Options{
		Path: path,
		// Long enough that neither can be what fires below.
		Debounce: time.Hour,
		Backstop: time.Hour,
		// Short enough to be the only thing that can.
		Heartbeat: 40 * time.Millisecond,
		OnChange:  func() { calls.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	w.Begin()
	waitFor(t, &calls, 1) // the startup read

	waitFor(t, &calls, 4)
	if got := w.State().Heartbeats; got < 3 {
		t.Fatalf("heartbeats = %d; want at least 3", got)
	}
	// The counters separate: nothing was missed and nothing changed, so the
	// backstop — which is how a deaf watcher is noticed — must stay at zero.
	if got := w.State().Backstops; got != 0 {
		t.Fatalf("backstops = %d; a heartbeat was counted as a missed event", got)
	}
}

// And the heartbeat must not consume the fingerprint a missed event is detected
// by, or a filesystem that stops delivering events looks exactly like one that
// never had anything to deliver.
func TestHeartbeatLeavesTheBackstopAbleToReport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	commit(t, path, `{"schema":1}`)

	var calls atomic.Int64
	w, err := Start(Options{
		Path:      path,
		Debounce:  time.Hour, // no event path
		Backstop:  40 * time.Millisecond,
		Heartbeat: 10 * time.Millisecond,
		OnChange:  func() { calls.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	w.Begin()
	waitFor(t, &calls, 1)

	commit(t, path, `{"schema":1,"entries":{}}`)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if w.State().Backstops > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the backstop never reported a change the heartbeat had already rebuilt over")
}

// OnChange runs on the watcher's own goroutine, which nothing above recovers,
// and in a native plugin a panic that escapes it aborts CPA. One that panics
// is reported, once per watcher and without the panic value, and the watcher
// carries on, so the next heartbeat tries again.
func TestAChangeHandlerThatPanicsLeavesTheWatcherRunning(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	commit(t, path, `{"schema":1}`)

	var calls atomic.Int64
	var logMu sync.Mutex
	var logged []string
	w, err := Start(Options{
		Path:      path,
		Debounce:  time.Hour,
		Backstop:  time.Hour,
		Heartbeat: 10 * time.Millisecond,
		OnChange: func() {
			if calls.Add(1) <= 3 {
				panic("snapshot at /private/path holds a secret")
			}
		},
		Logf: func(message string) {
			logMu.Lock()
			defer logMu.Unlock()
			logged = append(logged, message)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	w.Begin()

	waitFor(t, &calls, 5)
	if state := w.State(); state.LastError != logHandlerFailed || !state.Watching {
		t.Fatalf("state = %+v; want the failure reported while still watching", state)
	}
	logMu.Lock()
	defer logMu.Unlock()
	if len(logged) != 1 || logged[0] != logHandlerFailed {
		t.Fatalf("logged %q; want %q once", logged, logHandlerFailed)
	}
}

// Once fsnotify has given up, health says the watcher is polling, and nothing
// will clear that. A reload that then panics must not replace it with its own
// message, which would hide for good that delivery stopped.
func TestAPanickingReloadKeepsThePollingFallbackInHealth(t *testing.T) {
	const polling = "filesystem watcher stopped delivering events; polling instead"
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	commit(t, path, `{"schema":1}`)
	var calls atomic.Int64
	var panicking atomic.Bool
	var logMu sync.Mutex
	var logged []string
	w, err := Start(Options{
		Path:      path,
		Debounce:  10 * time.Millisecond,
		Backstop:  50 * time.Millisecond,
		Heartbeat: time.Hour,
		OnChange: func() {
			calls.Add(1)
			if panicking.Load() {
				panic("snapshot at /private/path holds a secret")
			}
		},
		Logf: func(message string) {
			logMu.Lock()
			defer logMu.Unlock()
			logged = append(logged, message)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	w.Begin()
	waitFor(t, &calls, 1)

	// Wait for the watcher to report the fallback before any reload panics,
	// so the two messages land in that order.
	if err := w.fs.Close(); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		state := w.State()
		return !state.Watching && state.LastError == polling
	})
	panicking.Store(true)
	commit(t, path, `{"schema":1,"changed":true,"padding":"cccccccccccccccccccccccc"}`)
	// handlerFailed logs only after it has updated health, so once the failure
	// is logged its effect on health is final.
	eventually(t, func() bool {
		logMu.Lock()
		defer logMu.Unlock()
		for _, message := range logged {
			if message == logHandlerFailed {
				return true
			}
		}
		return false
	})

	if state := w.State(); state.Watching || state.LastError != polling {
		t.Fatalf("state = %+v; want the polling fallback still reported", state)
	}
}

func eventually(t *testing.T, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached within 5s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
