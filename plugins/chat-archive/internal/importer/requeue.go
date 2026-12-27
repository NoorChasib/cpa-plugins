package importer

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/mask"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

type requeueOpts struct {
	reason string
	since  int64
	remask bool
	split  bool
	dryRun bool
}

// requeueCmd re-reads each dead record from its source file at the recorded position, rebuilds it with
// the current masker (--remask) or with large frame strings as pieces against the current limits
// (--split), and uploads it with a new seq; the dead row becomes requeued. A record whose source
// bytes changed or vanished is gone. Without --remask or --split the rebuilt key must equal
// the dead key, or the rebuilt record's key from before the fit moved frame subtrees into pieces (a
// row dead-lettered before the record could be fitted), which proves the bytes are unchanged; with
// them the key may differ, and the position checks (same scan_gen, the bytes still one complete line)
// decide.
func (e *Env) requeueCmd(o requeueOpts) int {
	p := pathsFor(e.Home)
	release, _, err := acquireLock(p.LockFile, true)
	if err != nil {
		fmt.Fprintf(e.Stderr, "chat-archive-import: lock: %v\n", err)
		return 1
	}
	defer release()
	r, err := e.newRunner(runOpts{dryRun: o.dryRun})
	if err != nil {
		fmt.Fprintf(e.Stderr, "chat-archive-import: %v\n", err)
		return 1
	}
	defer r.close()
	runErr := r.requeue(o)
	r.finish(runErr)
	fmt.Fprintf(e.Stdout, "requeue %s: found=%d gone=%d\n", o.reason, r.stats.records, r.requeueGone)
	r.summary(e.Stdout, runErr)
	if runErr != nil {
		return 1
	}
	return 0
}

func (r *runner) requeue(o requeueOpts) error {
	if !r.opts.dryRun && r.meta.AuthBackoffUntil > r.env.now().Unix() {
		return errAuth
	}
	if err := r.start(); err != nil {
		return err
	}
	r.b.split = o.split
	rows, err := r.st.deadRows(o.reason, "dead", o.since)
	if err != nil {
		return err
	}
	bt := &batch{pieces: map[wire.Hash]bool{}}
	var gone []string
	for _, d := range rows {
		u, err := r.rebuildDead(d, o)
		if err != nil {
			return err
		}
		if u == nil {
			gone = append(gone, d.Key)
			if r.opts.dryRun {
				fmt.Fprintf(r.env.Stdout, "check %s gone\n", d.Key)
			}
			continue
		}
		r.countRecord(u.b)
		if r.opts.dryRun {
			if err := r.printCheck(u); err != nil {
				return err
			}
			continue
		}
		if err := r.add(bt, u); err != nil {
			return err
		}
	}
	r.requeueGone = len(gone)
	if !r.opts.dryRun && len(gone) > 0 {
		if err := r.st.tx(func(t *sql.Tx) error {
			for _, k := range gone {
				if err := setDeadState(t, k, "gone"); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if err := r.flush(bt); err != nil {
		return err
	}
	return r.flushTombstones()
}

// printCheck prints, for requeue --dry-run, the rule ids the archive's re-check would find in the rebuilt
// envelope and where (body, pieces), or rules=none when it would pass; too_large alone when it is still
// over the limits, key_migration alone while it would be held for its prior key. Ids and the key only,
// never content: this names the rule that blocks a dead letter whose row has none (an archive that sent
// no rules), and says whether a requeue would now pass.
func (r *runner) printCheck(u *unitRec) error {
	if u.b.tooLarge { // never sent, so never re-checked: it stays a local dead letter
		fmt.Fprintf(r.env.Stdout, "check %s too_large\n", u.requeue.Key)
		return nil
	}
	if r.heldForPriorKey(u.b) { // never sent while the archive cannot reconcile its prior key
		fmt.Fprintf(r.env.Stdout, "check %s %s\n", u.requeue.Key, deadKeyMigration)
		return nil
	}
	rules, parts, err := recheck(r.b.m, u.b, r.locator(u))
	if err != nil {
		return err
	}
	line := "check " + u.requeue.Key + " rules=none"
	if len(rules) > 0 {
		line = "check " + u.requeue.Key + " rules=" + strings.Join(rules, ",") + " in=" + strings.Join(parts, ",")
	}
	fmt.Fprintln(r.env.Stdout, line)
	return nil
}

// The summary prints run errors. Never include a source path, content or a decoder error.
var errRequeueRead = errors.New("cannot read requeue input; restore access or repair the file and retry")

// rebuildDead rebuilds one dead row's envelope from its source, or returns nil when it is gone.
func (r *runner) rebuildDead(d Dead, o requeueOpts) (*unitRec, error) {
	root, rel, _ := strings.Cut(d.FileKey, "/")
	f, ok := classify(root, rel)
	dir := r.cfg.Roots[root]
	if !ok || dir == "" {
		return nil, nil
	}
	f.Path = filepath.Join(dir, filepath.FromSlash(rel))
	err := statRef(&f)
	if errors.Is(err, os.ErrNotExist) && f.Role == RoleCodexRollout {
		// Codex may have compressed the rollout since: its content is the same file's (zst.go).
		f.Path, f.Zstd = f.Path+zstSuffix, true
		err = statRef(&f)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errRequeueRead
	}
	if c, ok := r.cursors[d.FileKey]; !ok || c.ScanGen != d.ScanGen {
		return nil, nil // rescanned since: the recorded position no longer names these bytes
	}
	fs := &fileState{ref: f, scanGen: d.ScanGen}
	u := &unitRec{fs: fs, ordinal: d.LineOrdinal, offset: d.ByteOffset, length: d.ByteLen, requeue: &d}
	var bl *built
	if f.Whole {
		fh, openErr := os.Open(f.Path)
		if openErr != nil {
			return nil, errRequeueRead
		}
		defer fh.Close()
		var n int64
		bl, n, err = r.b.readWhole(f, fh, r.embeddedScripts)
		if errors.Is(err, errRead) {
			return nil, errRequeueRead
		}
		if n != d.ByteLen {
			return nil, nil
		}
	} else {
		// The record's line and the byte before it (the previous line's newline), from the content: the file
		// itself, or a compressed rollout's decompressed stream.
		if f.Zstd && f.Size == 0 {
			return nil, errRequeueRead // no complete zstd frame yet
		}
		lo := max(d.ByteOffset-1, 0)
		buf := make([]byte, d.ByteOffset-lo+d.ByteLen+1)
		if err := readContentAt(f, buf, lo); err != nil {
			// A clean short stream proves the old range is gone. A broken
			// frame returns a distinct error from zstReader.Read.
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, nil
			}
			return nil, errRequeueRead
		}
		if buf[len(buf)-1] != '\n' || d.ByteOffset > 0 && buf[0] != '\n' {
			return nil, nil
		}
		buf = buf[d.ByteOffset-lo:]
		u.end = d.ByteOffset + d.ByteLen + 1
		content := buf[:d.ByteLen]
		if len(content) > 0 && content[len(content)-1] == '\r' {
			content = content[:len(content)-1]
		}
		if f.Role == RoleCodexRollout {
			cf, cerr := r.codexInfo(f, true)
			if errors.Is(cerr, errRolloutRead) || errors.Is(cerr, os.ErrNotExist) {
				return nil, errRequeueRead
			}
			if cerr != nil {
				return nil, cerr
			}
			bl, err = r.b.codexRecord(f, cf, content, d.LineOrdinal)
		} else {
			bl, err = r.b.claudeRecord(f, content)
		}
	}
	if err != nil && !errors.Is(err, errSkip) {
		return nil, err
	}
	if bl == nil || !o.remask && !o.split && !bl.keyedAs(d.Key) {
		return nil, nil
	}
	u.b = bl
	return u, nil
}

// recheck runs the archive's mask re-check over one built envelope, as its commit and piece routes do:
// canon.DetectPiece over the body (kind json) and over every piece by its kind, and the same detection
// over the other strings that leave the machine with it, its key (also a tombstone's) and its locator
// (loc; nil for none). It returns the sorted, distinct rule ids found and the parts that hold them
// ("key", "loc", "body", "pieces"): ids and part names only, never content. Nothing found means the
// archive's re-check, with the exact set the masker was built from, passes the envelope.
func recheck(m *mask.Masker, b *built, loc *wire.Locator) (rules, parts []string, err error) {
	ids := map[string]bool{}
	found := func(part string, fs []mask.Finding) {
		if len(fs) > 0 {
			parts = append(parts, part)
		}
		for _, f := range fs {
			ids[f.RuleID] = true
		}
	}
	found("key", m.Detect(b.key))
	if loc != nil {
		raw, err := canon.Marshal(loc)
		if err != nil {
			return nil, nil, err
		}
		fs, err := canon.DetectPiece(wire.PieceJSON, "", raw, m)
		if err != nil {
			return nil, nil, err
		}
		found("loc", fs)
	}
	fs, err := canon.DetectPiece(wire.PieceJSON, "", b.body, m)
	if err != nil {
		return nil, nil, err
	}
	found("body", fs)
	inPieces := false
	for _, p := range b.pieces {
		fs, err := canon.DetectPiece(p.Kind, p.ContentType, p.Bytes, m)
		if err != nil {
			return nil, nil, err
		}
		for _, f := range fs {
			ids[f.RuleID], inPieces = true, true
		}
	}
	if inPieces {
		parts = append(parts, "pieces")
	}
	for id := range ids {
		rules = append(rules, id)
	}
	sort.Strings(rules)
	return rules, parts, nil
}
