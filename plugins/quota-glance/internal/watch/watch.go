// Package watch decides when the document is rebuilt.
//
// Mostly that means turning quota-cache's writes into reload events: there is
// no event bus between CPA plugins and no host callback that reports a cache
// refresh, so the files themselves are the signal. quota-cache writes four
// that this reads, the snapshot and the Claude, OpenAI and Google credit
// states it publishes beside it, and a write to any of them reloads. The
// heartbeat covers the half of the document the files do not carry — request
// activity, which the host roster reports and which moves between writes.
package watch

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	// DefaultDebounce absorbs the several events one atomic rename can produce.
	DefaultDebounce = 200 * time.Millisecond
	// DefaultBackstop bounds how long a missed event can go unnoticed.
	// fsnotify does not deliver reliably on every filesystem, and a dashboard
	// that silently stops updating is worse than one that polls occasionally.
	DefaultBackstop = time.Minute
	// DefaultHeartbeat rebuilds on a timer whether or not the file changed.
	//
	// The snapshot is no longer the document's only input: request activity
	// comes from the host roster and moves while the file sits still, so a
	// rebuild driven by writes alone would advance the strip under each address
	// once every poll interval — fifteen minutes, by default — and call that
	// live. The rebuild it triggers reads a file and asks the host in-process
	// for its roster. It contacts no provider.
	DefaultHeartbeat = time.Minute
)

// logHandlerFailed is reported when OnChange panics: in health, until the
// watch is next re-added (unless the watcher is already polling, whose error
// it leaves in place), and in the log once per watcher. It names neither
// the file nor the panic.
const logHandlerFailed = "snapshot reload failed; retrying at the next change"

// Why a rebuild ran. Only the reasons health reports are distinguished: a
// backstop means fsnotify missed an event, a heartbeat means nothing was
// missed and the clock came round.
type reloadKind int

const (
	reloadDirect reloadKind = iota
	reloadBackstop
	reloadHeartbeat
)

type Options struct {
	Path string
	// CreditsPath is quota-cache's published credit state, which it writes
	// beside the snapshot and on its own schedule: a write to it reloads as a
	// write to Path does. Optional. Only Path's directory is watched, so a
	// file anywhere else is noticed by the backstop alone.
	CreditsPath string
	// OpenAICreditsPath is quota-cache's published OpenAI API credit state,
	// a file of its own beside the snapshot, written on the same schedule as
	// CreditsPath and reloading in the same way. Optional, and often absent:
	// Quota Cache writes it only once an OpenAI organization is listed.
	OpenAICreditsPath string
	// GoogleCreditsPath is quota-cache's published Google Cloud credit state,
	// a file of its own beside the snapshot, written on the same schedule as
	// CreditsPath and reloading in the same way. Optional, and often absent:
	// Quota Cache writes it only once a Cloud Billing account is listed.
	GoogleCreditsPath string
	WarmupPath        string
	Debounce          time.Duration
	Backstop          time.Duration
	Heartbeat         time.Duration
	// OnChange runs off the watch goroutine's event loop, one call per
	// debounced change. It must not block for long.
	OnChange func()
	// Logf reports watcher trouble. It never receives the token or any file
	// contents.
	Logf func(message string)
}

type Watcher struct {
	opts     Options
	fs       *fsnotify.Watcher
	dir      string
	stop     chan struct{}
	done     chan struct{}
	begin    chan struct{}
	beginOne sync.Once
	once     sync.Once
	stateMu  sync.Mutex
	state    State
	// failedOnce logs the first panicking OnChange; see handlerFailed.
	failedOnce sync.Once
}

// State is what .../health reports about the watcher.
type State struct {
	Watching   bool      `json:"watching"`
	Directory  string    `json:"directory"`
	LastEvent  time.Time `json:"last_event"`
	LastError  string    `json:"last_error,omitempty"`
	Reloads    uint64    `json:"reloads"`
	Backstops  uint64    `json:"backstops"`
	Heartbeats uint64    `json:"heartbeats"`
}

// Start begins watching the directory containing Path.
//
// The directory, not the file: quota-cache commits by writing a temporary file
// and renaming it over the target, which replaces the inode. A watch registered
// on the file path follows the old inode and goes deaf after the first refresh,
// which looks exactly like a cache that stopped updating.
func Start(opts Options) (*Watcher, error) {
	if opts.Path == "" || opts.OnChange == nil {
		return nil, errors.New("watch requires a path and a change handler")
	}
	if opts.Debounce <= 0 {
		opts.Debounce = DefaultDebounce
	}
	if opts.Backstop <= 0 {
		opts.Backstop = DefaultBackstop
	}
	if opts.Heartbeat <= 0 {
		opts.Heartbeat = DefaultHeartbeat
	}
	if opts.Logf == nil {
		opts.Logf = func(string) {}
	}
	path, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, errors.New("cache path cannot be resolved")
	}
	opts.Path = path
	if opts.CreditsPath != "" {
		if opts.CreditsPath, err = filepath.Abs(opts.CreditsPath); err != nil {
			return nil, errors.New("credit state path cannot be resolved")
		}
	}
	if opts.OpenAICreditsPath != "" {
		if opts.OpenAICreditsPath, err = filepath.Abs(opts.OpenAICreditsPath); err != nil {
			return nil, errors.New("credit state path cannot be resolved")
		}
	}
	if opts.GoogleCreditsPath != "" {
		if opts.GoogleCreditsPath, err = filepath.Abs(opts.GoogleCreditsPath); err != nil {
			return nil, errors.New("credit state path cannot be resolved")
		}
	}
	if opts.WarmupPath != "" {
		if opts.WarmupPath, err = filepath.Abs(opts.WarmupPath); err != nil {
			return nil, err
		}
	}
	fs, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, errors.New("filesystem watcher cannot be created")
	}
	w := &Watcher{
		opts: opts, fs: fs, dir: filepath.Dir(path),
		stop: make(chan struct{}), done: make(chan struct{}), begin: make(chan struct{}),
	}
	if err := fs.Add(w.dir); err != nil {
		// Not fatal. The backstop still polls, so the dashboard updates within
		// a minute instead of immediately.
		w.setError("snapshot directory cannot be watched; falling back to polling")
	} else {
		w.setWatching(true)
	}
	go w.run()
	return w, nil
}

// Begin releases the startup read. It is separate from Start so the caller can
// finish wiring itself up first: OnChange fires on the watcher's own goroutine
// and would otherwise race the assignment of the watcher it reports on.
// Calling it more than once is harmless; never calling it means no events.
func (w *Watcher) Begin() {
	w.beginOne.Do(func() { close(w.begin) })
}

func (w *Watcher) Close() {
	// Unblock a run loop still waiting to begin, so Close never hangs on a
	// watcher whose owner failed partway through wiring.
	w.Begin()
	w.once.Do(func() {
		close(w.stop)
		<-w.done
		_ = w.fs.Close()
	})
}

func (w *Watcher) State() State {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	state := w.state
	state.Directory = w.dir
	return state
}

func (w *Watcher) setError(message string) {
	w.stateMu.Lock()
	repeat := w.state.LastError == message
	w.state.LastError, w.state.Watching = message, false
	w.stateMu.Unlock()
	if repeat {
		// Logf is a synchronous host callback and fsnotify can fail in a tight
		// loop; repeating the same message would be a log storm, not a signal.
		return
	}
	w.opts.Logf(message)
}

func (w *Watcher) setWatching(watching bool) {
	w.stateMu.Lock()
	w.state.Watching = watching
	if watching {
		w.state.LastError = ""
	}
	w.stateMu.Unlock()
}

// fingerprint identifies a file version without reading it. Size and modtime
// are enough to notice a rename that fsnotify did not report.
type fingerprint struct {
	size    int64
	modTime time.Time
	present bool
}

func fingerprintOf(path string) fingerprint {
	if path == "" {
		return fingerprint{}
	}
	info, err := os.Stat(path)
	if err != nil {
		return fingerprint{}
	}
	return fingerprint{size: info.Size(), modTime: info.ModTime(), present: true}
}

// fingerprints is every watched file's version at once, so the backstop
// notices a missed write to any of them.
type fingerprints struct{ snapshot, credits, openaiCredits, googleCredits, warmup fingerprint }

func (w *Watcher) fingerprints() fingerprints {
	return fingerprints{
		snapshot: fingerprintOf(w.opts.Path), credits: fingerprintOf(w.opts.CreditsPath),
		openaiCredits: fingerprintOf(w.opts.OpenAICreditsPath), googleCredits: fingerprintOf(w.opts.GoogleCreditsPath),
		warmup: fingerprintOf(w.opts.WarmupPath),
	}
}

// watched reports whether an event names one of the watched files.
func (w *Watcher) watched(name string) bool {
	name = filepath.Clean(name)
	return name == w.opts.Path || (w.opts.CreditsPath != "" && name == w.opts.CreditsPath) ||
		(w.opts.OpenAICreditsPath != "" && name == w.opts.OpenAICreditsPath) ||
		(w.opts.GoogleCreditsPath != "" && name == w.opts.GoogleCreditsPath) || (w.opts.WarmupPath != "" && name == w.opts.WarmupPath)
}

func (w *Watcher) run() {
	defer close(w.done)

	select {
	case <-w.begin:
	case <-w.stop:
		return
	}
	// Close releases the gate to avoid hanging on a watcher that was never
	// begun, so re-check: without this the startup read still runs, and Close
	// then waits on the very callback it was cancelling.
	select {
	case <-w.stop:
		return
	default:
	}
	// Read once before any event so a restart serves data immediately rather
	// than waiting for the next poll to change something.
	seen := w.fingerprints()
	w.fire(reloadDirect)

	debounce := time.NewTimer(time.Hour)
	if !debounce.Stop() {
		<-debounce.C
	}
	pending := false
	// Local copies so they can be detached when fsnotify gives up; a nil
	// channel blocks forever in select, leaving only the backstop.
	events, errors := w.fs.Events, w.fs.Errors
	backstop := time.NewTicker(w.opts.Backstop)
	defer backstop.Stop()
	heartbeat := time.NewTicker(w.opts.Heartbeat)
	defer heartbeat.Stop()
	defer debounce.Stop()

	for {
		select {
		case <-w.stop:
			return

		case event, ok := <-events:
			if !ok {
				// fsnotify has given up. Do NOT stop: the stat backstop exists
				// for exactly this, and abandoning it here freezes the
				// dashboard permanently on data that looks current. Detach the
				// channels and let the ticker carry on polling.
				events, errors = nil, nil
				w.setError("filesystem watcher stopped delivering events; polling instead")
				continue
			}
			// A rename surfaces as Create on the destination, and can arrive
			// alongside Chmod and Write. Anything touching these files
			// collapses into one debounced reload: quota-cache can save the
			// snapshot and its credit states within the same moment, and one
			// rebuild reads them all.
			if !w.watched(event.Name) {
				continue
			}
			w.stateMu.Lock()
			w.state.LastEvent = time.Now()
			w.stateMu.Unlock()
			if !pending {
				pending = true
				debounce.Reset(w.opts.Debounce)
			}

		case err, ok := <-errors:
			if !ok {
				events, errors = nil, nil
				w.setError("filesystem watcher stopped delivering events; polling instead")
				continue
			}
			if err != nil {
				// Deduplicated: Logf is a synchronous callback into the host,
				// and fsnotify retries a failing read in a tight loop, so an
				// undeduplicated log here becomes a storm driven by a stuck fd.
				w.setError("filesystem watcher reported an error")
			}

		case <-debounce.C:
			pending = false
			seen = w.fingerprints()
			w.fire(reloadDirect)

		case <-heartbeat.C:
			// Unconditional: the roster half of the document moves without the
			// file, so there is nothing here to compare. seen is deliberately
			// left alone — this rebuild does read whatever the file now holds,
			// but letting a heartbeat quietly adopt a new fingerprint would
			// empty the backstop counter of its meaning, and that counter is
			// how a deaf watcher is noticed.
			w.fire(reloadHeartbeat)

		case <-backstop.C:
			// Re-add if the directory was replaced underneath the watch;
			// fsnotify follows the inode, not the path.
			if events == nil {
				// Delivery has stopped; re-adding cannot revive it, and the
				// poll below is now the only signal.
			} else if err := w.fs.Add(w.dir); err != nil {
				w.setError("snapshot directory cannot be watched; falling back to polling")
			} else {
				w.setWatching(true)
			}
			current := w.fingerprints()
			if current != seen {
				seen = current
				w.fire(reloadBackstop)
			}
		}
	}
}

// fire runs OnChange behind a panic barrier. It runs on this watcher's own
// goroutine, which nothing above recovers, and in a native plugin a panic that
// escapes it aborts CPA. The run loop carries on, so the next change, backstop
// or heartbeat tries again. The panic value is never reported: it can hold a
// path or the contents of a file.
func (w *Watcher) fire(kind reloadKind) {
	w.stateMu.Lock()
	w.state.Reloads++
	switch kind {
	case reloadBackstop:
		w.state.Backstops++
	case reloadHeartbeat:
		w.state.Heartbeats++
	}
	w.stateMu.Unlock()
	defer func() {
		if recover() != nil {
			w.handlerFailed()
		}
	}()
	w.opts.OnChange()
}

// handlerFailed reports a panicking OnChange without changing whether the
// directory is watched, and logs it once: a handler that panics on every
// heartbeat would otherwise log once a minute for as long as it runs. A
// watcher already polling keeps its own error: nothing clears this one once
// delivery has stopped, and the fallback is the state that lasts.
func (w *Watcher) handlerFailed() {
	w.stateMu.Lock()
	if w.state.Watching || w.state.LastError == "" {
		w.state.LastError = logHandlerFailed
	}
	w.stateMu.Unlock()
	w.failedOnce.Do(func() { w.opts.Logf(logHandlerFailed) })
}
