package outbox

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/mask"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// NewEnvelope is one masked, canonical envelope body ready to be queued. The outbox assigns seq
// and builds the canon/v1 envelope around Body.
type NewEnvelope struct {
	Kind      wire.Kind
	Key       string
	CreatedAt time.Time
	ExactRev  uint32
	Refs      []wire.Hash
	Body      json.RawMessage
	Pieces    []canon.Piece // pieces this envelope references (a subset of Refs may already be stored)
	// AltKey is a bare completion's durable fallback key (wire.ExchangeCompletionKeyAt). When Key is
	// already queued (another lifecycle of a RequestID CPA reused took it), the envelope is
	// inserted at AltKey instead, in the same transaction. Empty for every other envelope.
	AltKey string
}

// WriteResult reports one Write.
type WriteResult struct {
	Inserted   []Inserted
	Duplicates int // keys skipped because they were already queued (duplicate_key)
	Rekeyed    int // completions inserted at their AltKey because Key was already queued
}

// Inserted is one envelope the write queued.
type Inserted struct {
	Seq uint64
	Key string
}

// buildEnvelope returns the canon/v1 envelope bytes for e at seq.
func (o *Outbox) buildEnvelope(e NewEnvelope, seq, epoch uint64, outboxID string) ([]byte, error) {
	env := wire.Envelope{
		V: wire.ProtocolV1, Kind: e.Kind, OutboxID: outboxID, Seq: seq, EpochSeen: epoch, Key: e.Key,
		MaskVersion: mask.Version, CanonVersion: canon.Version, ExactRev: e.ExactRev,
		CreatedAt: e.CreatedAt.UTC(), Refs: e.Refs, Body: e.Body,
	}
	return canon.Marshal(env)
}

// insertEnvelope inserts e at seq unless its key is already queued; ok reports the insert.
func (o *Outbox) insertEnvelope(ctx context.Context, tx *sql.Tx, e NewEnvelope, seq uint64, meta Meta) (bool, error) {
	body, err := o.buildEnvelope(e, seq, meta.EpochSeen, meta.OutboxID)
	if err != nil {
		return false, fmt.Errorf("%w: %w", errEncode, err)
	}
	stored, _ := o.compress(body)
	r, err := tx.ExecContext(ctx, `INSERT INTO envelopes(seq,kind,key,created_at,state,attempts,next_attempt_at,body,body_len,bytes_total)
VALUES(?,?,?,?,0,0,0,?,?,?) ON CONFLICT(key) WHERE NOT (state = 3 AND dead_reason IS 'superseded') DO NOTHING`,
		seq, string(e.Kind), e.Key, e.CreatedAt.UTC().UnixNano(), stored, len(body), len(stored))
	if err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n == 1, nil
}

func (o *Outbox) compress(b []byte) ([]byte, int) {
	c := o.enc.EncodeAll(b, make([]byte, 0, len(b)/3+64))
	if len(c) >= len(b) {
		return b, 0
	}
	return c, 1
}

// commitPending is used by every transaction that can add pending work.
// Invalidate before SQLite can publish the change. Do not hold mu over disk
// I/O, even during a stalled commit. An ambiguous failure stays invalidated.
func (o *Outbox) commitPending(tx *sql.Tx) error {
	o.mu.Lock()
	o.pendingGeneration++
	o.pendingCommits++
	o.pendingEmpty = false
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		o.pendingCommits--
		o.mu.Unlock()
	}()
	return tx.Commit()
}

// Write queues envs in one transaction. Each envelope is inserted with INSERT … ON CONFLICT(key)
// DO NOTHING against the partial unique index; seq comes from next_seq only for inserted rows, so a
// skipped duplicate never leaves a gap. Pieces and refs are written only for inserted
// envelopes; pieces over BlobThreshold go to fsynced blob files before the commit. Each distinct
// piece is resolved once per Write, however many envelopes carry it.
func (o *Outbox) Write(ctx context.Context, envs []NewEnvelope) (WriteResult, error) {
	var res WriteResult
	if o.closed.Load() {
		return res, ErrClosed
	}
	o.writeMu.Lock()
	defer o.writeMu.Unlock()
	started := o.opts.Now()
	now := started.UTC().UnixNano()
	previous := o.lastHistory
	o.lastHistory = time.Time{}
	recent := refRefresh > 0 && recentHistory(previous, started)
	batch, err := o.beginBatch(ctx)
	if err != nil {
		return res, err
	}
	defer batch.close()
	tx := batch.tx
	o.mu.Lock()
	meta := o.meta
	o.lastBurst = time.Time{}
	if !recent {
		o.fresh = nil
	} else if o.fresh == nil {
		o.fresh = make(freshPieces)
	}
	fresh := o.fresh
	o.mu.Unlock()
	next := meta.NextSeq
	var blobAdded int64
	var newBlobs []string
	var historyRefs int
	pieces := pieceSet{seen: make(map[wire.Hash]bool), fresh: fresh}
	defer func() {
		if err != nil {
			if fresh != nil {
				o.mu.Lock()
				o.fresh = nil
				o.mu.Unlock()
			}
			for _, p := range newBlobs {
				_ = o.removeBlob(p)
			}
		}
	}()
	for _, e := range envs {
		var ok bool
		ok, err = o.insertEnvelope(ctx, tx, e, next, meta)
		if err != nil {
			return res, err
		}
		if !ok && e.AltKey != "" && e.AltKey != e.Key && wire.ValidKey(e.AltKey) {
			e.Key = e.AltKey
			if ok, err = o.insertEnvelope(ctx, tx, e, next, meta); err != nil {
				return res, err
			}
			if ok {
				res.Rekeyed++
			}
		}
		if !ok {
			res.Duplicates++
			continue
		}
		var added int64
		var paths []string
		reused := pieces.reused
		added, paths, err = o.putPieces(ctx, tx, e.Pieces, now, &pieces)
		newBlobs = append(newBlobs, paths...)
		if err != nil {
			return res, err
		}
		blobAdded += added
		if err = putRefs(ctx, tx, next, e.Refs); err != nil {
			return res, err
		}
		if e.Kind == wire.KindExchangeBegin {
			historyRefs += min(len(e.Refs), pieces.reused-reused)
		}
		res.Inserted = append(res.Inserted, Inserted{Seq: next, Key: e.Key})
		next++
	}
	if err = put(ctx, tx, "next_seq", strconv.FormatUint(next, 10)); err != nil {
		return res, err
	}
	// A full-history benchmark batch typically reuses thousands of pieces.
	// Require 1,024 distinct stored pieces so a delta, retries of one piece
	// or a large first import cannot raise the checkpoint threshold.
	history := historyRefs >= 1024
	if history && recent {
		if err = o.extendCheckpoint(ctx, batch, blobAdded); err != nil {
			return res, err
		}
	}
	if err = o.commitPending(tx); err != nil {
		return res, err
	}
	if history {
		o.lastHistory = started
	}
	o.blobBytes.Add(blobAdded)
	o.mu.Lock()
	if !history {
		o.fresh = nil
	}
	if batch.extended {
		o.lastBurst = started
	}
	o.meta.NextSeq = next
	o.mu.Unlock()
	return res, nil
}

// The writer caches this single-row statement. With immediate foreign
// keys, even INSERT OR IGNORE needs a statement journal for a multi-row
// insert. Updating both reference indexes can spill it on every keyframe.
func putRefs(ctx context.Context, tx *sql.Tx, seq uint64, refs []wire.Hash) error {
	for i := range refs {
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO envelope_refs(seq,hash) VALUES(?,?)", seq, refs[i][:]); err != nil {
			return err
		}
	}
	return nil
}

// RefRefresh is how stale a stored piece's last_ref_at must be before a write that carries the
// piece again refreshes it. Rewriting last_ref_at on every reference rewrote every page of a
// conversation's stored history for each full-history begin; refreshing at most hourly keeps those
// pages clean. It is safe because a piece an envelope references is protected from GC and eviction
// by its envelope_refs row, whatever its last_ref_at, and GC runs on the same single write
// connection, so it never interleaves with a Write. The only effect is that an unreferenced piece
// can be collected up to refRefresh earlier in the 24 to 720 h replay window.
//
// Test seam: 0 restores 0.1.6's writer, which rewrites last_ref_at on every reference and resolves
// every occurrence of a piece, so the throughput gate can measure both in one run.
var refRefresh = time.Hour

// placeholders returns a nonempty list of bind parameters for IN queries.
func placeholders(n int) string {
	return "(?" + strings.Repeat(",?", n-1) + ")"
}

// Only timestamps read from existing rows enter this map, never a new
// insert or refresh that might be rolled back. Limit the cache to bursts.
type freshPieces map[wire.Hash]int64

const maxFreshPieces = 12 << 10

type pieceSet struct {
	fresh  freshPieces
	seen   map[wire.Hash]bool
	reused int // distinct pieces already on disk before this transaction
}

// Each hash is looked up once per transaction, even if missing and
// repeated across lookup groups. A false value reserves the first insert.
// Only stale rows need an UPDATE, and the lookup never copies piece data.
func resolveStored(ctx context.Context, tx *sql.Tx, pieces []canon.Piece, now int64, set *pieceSet) error {
	seen := set.seen
	stale := now - int64(refRefresh)
	var args []any
	for i := range pieces {
		h := pieces[i].Hash
		if _, ok := seen[h]; ok {
			continue
		}
		if last, known := set.fresh[h]; known && last >= stale && last <= now {
			seen[h] = true
			set.reused++
			continue
		}
		seen[h] = false
		if args == nil {
			args = make([]any, 0, len(pieces)-i)
		}
		args = append(args, pieces[i].Hash[:])
	}
	if len(args) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT hash,last_ref_at FROM pieces WHERE hash IN "+placeholders(len(args)), args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var raw sql.RawBytes
	var last int64
	var refresh []any
	for rows.Next() {
		if err := rows.Scan(&raw, &last); err != nil {
			return err
		}
		var h wire.Hash
		copy(h[:], raw)
		seen[h] = true
		set.reused++
		if last < stale {
			if len(refresh) == 0 {
				refresh = append(refresh, now)
			}
			refresh = append(refresh, bytes.Clone(raw))
		} else if set.fresh != nil && last <= now {
			if len(set.fresh) >= maxFreshPieces {
				clear(set.fresh)
			}
			set.fresh[h] = last
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(refresh) > 0 {
		_, err = tx.ExecContext(ctx, "UPDATE OR ROLLBACK pieces SET last_ref_at=? WHERE hash IN "+placeholders(len(refresh)-1), refresh...)
	}
	return err
}

// putPieces inserts pieces not yet stored and refreshes last_ref_at of stored pieces older than
// refRefresh. set holds the hashes this transaction already resolved; it is updated. It returns
// the blob bytes added and the paths of blob files it created.
func (o *Outbox) putPieces(ctx context.Context, tx *sql.Tx, pieces []canon.Piece, now int64, set *pieceSet) (int64, []string, error) {
	var added int64
	var paths []string
	legacy := refRefresh <= 0
	if !legacy {
		for group := range slices.Chunk(pieces, 256) {
			if err := resolveStored(ctx, tx, group, now, set); err != nil {
				return 0, nil, err
			}
		}
	}
	// Each new piece gets its own cached INSERT. Even small multi-row
	// INSERTs can spill SQLite statement journals as the piece tree grows.
	for i := range pieces {
		p := &pieces[i]
		if legacy {
			// Retain the throughput gate's per-occurrence refresh and lookup.
			r, err := tx.ExecContext(ctx, "UPDATE pieces SET last_ref_at=? WHERE hash=? AND last_ref_at<?", now, p.Hash[:], int64(math.MaxInt64))
			if err != nil {
				return added, paths, err
			}
			if n, _ := r.RowsAffected(); n == 1 {
				continue
			}
			var one int
			switch err := tx.QueryRowContext(ctx, "SELECT 1 FROM pieces WHERE hash=?", p.Hash[:]).Scan(&one); {
			case err == nil:
				continue
			case !errors.Is(err, sql.ErrNoRows):
				return added, paths, err
			}
		} else {
			if set.seen[p.Hash] {
				continue
			}
			set.seen[p.Hash] = true
		}
		stored, codec := o.compress(p.Bytes)
		var inline []byte
		if len(stored) > BlobThreshold {
			path, err := o.writeBlob(p.Hash, stored)
			if err != nil {
				return added, paths, err
			}
			paths = append(paths, path)
			added += int64(len(stored))
		} else if stored == nil {
			// SQL NULL points to a blob file. Empty content is an inline BLOB.
			inline = []byte{}
		} else {
			inline = stored
		}
		var ct any
		if p.ContentType != "" {
			ct = p.ContentType
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO pieces(hash,kind,content_type,raw_len,stored_len,codec,inline,last_ref_at) VALUES(?,?,?,?,?,?,?,?)",
			p.Hash[:], int(p.Kind), ct, len(p.Bytes), len(stored), codec, inline, now); err != nil {
			return added, paths, err
		}
	}
	return added, paths, nil
}

func (o *Outbox) blobPath(h wire.Hash) string {
	x := hex.EncodeToString(h[:])
	return filepath.Join(o.blobDir, x[:2], x+".zst")
}

// writeBlob writes a blob file: tmp file, fsync, rename, directory fsync.
func (o *Outbox) writeBlob(h wire.Hash, data []byte) (string, error) {
	final := o.blobPath(h)
	dir := filepath.Dir(final)
	if err := ensureDir(dir); err != nil {
		return "", err
	}
	tmp := filepath.Join(o.blobDir, "tmp", randomHex(12))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err = os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err = o.syncBlobDir(dir); err != nil {
		_ = o.removeBlob(final)
		return "", err
	}
	return final, nil
}

func syncDirectory(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// StoredPiece is one piece as the outbox stores it. With Zstd set, Data is one zstd frame (level 3,
// window 8 MiB), the encoding the archive accepts on PUT /v1/pieces; otherwise Data is the raw
// piece (compression did not make it smaller). RawLen is the decoded size either way.
type StoredPiece struct {
	Kind        wire.PieceKind
	ContentType string
	RawLen      int64
	Zstd        bool
	Data        []byte
}

// StoredPiece returns one piece's stored bytes without decoding them, so the uploader can send a
// large piece as stored instead of holding it decoded and re-encoded.
func (o *Outbox) StoredPiece(ctx context.Context, h wire.Hash) (StoredPiece, error) {
	var kind, codec int
	var ct sql.NullString
	var inline []byte
	var rawLen int64
	err := o.read.QueryRowContext(ctx, "SELECT kind,content_type,codec,inline,raw_len FROM pieces WHERE hash=?", h[:]).Scan(&kind, &ct, &codec, &inline, &rawLen)
	if err != nil {
		return StoredPiece{}, err
	}
	if inline == nil {
		inline, err = o.readBlob(h)
		if err != nil {
			return StoredPiece{}, err
		}
	}
	return StoredPiece{Kind: wire.PieceKind(kind), ContentType: ct.String, RawLen: rawLen, Zstd: codec == 1, Data: inline}, nil
}

func (o *Outbox) readBlob(h wire.Hash) ([]byte, error) {
	f, err := os.OpenFile(o.blobPath(h), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	data := make([]byte, info.Size())
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, err
	}
	return data, nil
}

// Raw returns sp's raw piece bytes, decoding them when they are stored compressed.
func (o *Outbox) Raw(sp StoredPiece) ([]byte, error) {
	if !sp.Zstd {
		return sp.Data, nil
	}
	return o.dec.DecodeAll(sp.Data, make([]byte, 0, sp.RawLen))
}

// Piece returns one stored piece's kind, content type and raw bytes.
func (o *Outbox) Piece(ctx context.Context, h wire.Hash) (wire.PieceKind, string, []byte, error) {
	sp, err := o.StoredPiece(ctx, h)
	if err != nil {
		return 0, "", nil, err
	}
	raw, err := o.Raw(sp)
	if err != nil {
		return 0, "", nil, err
	}
	return sp.Kind, sp.ContentType, raw, nil
}

// Item is one pending envelope or tombstone for the uploader.
type Item struct {
	Seq      uint64
	Key      string
	Kind     wire.Kind
	Envelope []byte // canon/v1 envelope bytes (nil for a tombstone)
	Attempts int
	Tomb     *wire.Tombstone
	Refs     []wire.Hash
}

// Size is the record bytes the item adds to a CAB1 batch.
func (it Item) Size() int64 {
	if it.Tomb != nil {
		return 256 + wire.CAB1RecordOverhead
	}
	return int64(len(it.Envelope)) + wire.CAB1RecordOverhead
}

// Fresh and replayed envelopes have next_attempt_at=0, so the pending index
// can stream them in sequence order and stop at the page boundary. Sort only
// the sequence numbers of due retries, never their bodies. Keep pre-epoch
// timestamps in their own range so neither retry scan visits the zeroes.
// LIMIT -1 keeps SQLite from flattening the retry union and sorting
// each arm separately. The outer limit still caps the whole page.
// Casting the limits prevents recompiling the cached plan on each bind.
const pendingQuery = `SELECT seq,key,kind,attempts,body,body_len,NULL FROM envelopes
 WHERE state=0 AND next_attempt_at=0 AND ?1>=0
UNION ALL SELECT seq,key,kind,attempts,body,body_len,NULL FROM envelopes
 WHERE seq IN (SELECT seq FROM (
   SELECT seq FROM envelopes WHERE state=0 AND next_attempt_at>0 AND next_attempt_at<=?1
   UNION ALL SELECT seq FROM envelopes WHERE state=0 AND next_attempt_at<=min(-1,?1)
   LIMIT -1)
   ORDER BY seq LIMIT CAST(?2 AS INTEGER))
UNION ALL SELECT seq,key,'',0,NULL,0,reason FROM tombstones WHERE state=0
ORDER BY 1 LIMIT CAST(?2 AS INTEGER)`

// Pending returns up to maxItems pending envelopes and tombstones due at now, in seq order,
// stopping before maxBytes of records.
func (o *Outbox) Pending(ctx context.Context, now time.Time, maxItems int, maxBytes int64) ([]Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o.closed.Load() {
		return nil, ErrClosed
	}
	o.mu.Lock()
	empty, meta := o.pendingEmpty, o.meta
	o.mu.Unlock()
	if empty {
		return nil, nil
	}
	rows, err := o.read.QueryContext(ctx, pendingQuery, now.UTC().UnixNano(), maxItems)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	var total int64

	var body sql.RawBytes
	var length int64
	var reason sql.NullString
	var kind string
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.Seq, &it.Key, &kind, &it.Attempts, &body, &length, &reason); err != nil {
			return nil, err
		}
		if reason.Valid {
			it.Tomb = &wire.Tombstone{V: wire.ProtocolV1, OutboxID: meta.OutboxID, Seq: it.Seq, Key: it.Key, Reason: reason.String}
		} else {
			// Both writers store the uncompressed length. Do not inflate the
			// overflow row. The first item still goes through even if oversized.
			if len(out) > 0 && (total >= maxBytes || length > maxBytes-total-wire.CAB1RecordOverhead) {
				break
			}
			it.Kind = wire.Kind(kind)
			if int64(len(body)) == length {
				it.Envelope = bytes.Clone(body)
			} else {
				it.Envelope = o.decodeStoredEnvelope(body)
			}
		}
		if len(out) > 0 && total+it.Size() > maxBytes {
			break
		}
		total += it.Size()
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for group := range slices.Chunk(out, 512) {
		if err := o.loadRefs(ctx, group); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Fetch refs only for accepted envelopes. Joining them to the first query
// would repeat each envelope body once for every piece of its history.
func (o *Outbox) loadRefs(ctx context.Context, items []Item) error {
	// A contiguous page needs just two binds and one index range. An
	// excluded or tombstoned envelope can still have a large history.
	contiguous := len(items) > 1
	for i := range items {
		if items[i].Tomb != nil || items[i].Seq != items[0].Seq+uint64(i) {
			contiguous = false
			break
		}
	}
	const selectRefs = "SELECT seq,hash FROM envelope_refs WHERE seq "
	const order = " ORDER BY seq,hash"
	query := selectRefs + "BETWEEN ? AND ?" + order
	var args []any
	if contiguous {
		args = []any{items[0].Seq, items[len(items)-1].Seq}
	} else {
		args = make([]any, 0, len(items))
		for i := range items {
			if items[i].Tomb == nil {
				args = append(args, items[i].Seq)
			}
		}
		if len(args) == 0 {
			return nil
		}
		if len(args) == 1 {
			query = selectRefs + "IN (?)" + order
		} else {
			query = selectRefs + "IN " + placeholders(len(args)) + order
		}
	}
	rows, err := o.read.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	// Scan the driver's native integer type. Converting it through Scan
	// to uint64 would format and parse a decimal string for every hash.
	var id int64
	var raw sql.RawBytes
	for rows.Next() {
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		seq := uint64(id)
		var h wire.Hash
		copy(h[:], raw)
		// Both streams are sorted. Skip items without any references.
		for len(items) > 0 && (items[0].Tomb != nil || items[0].Seq < seq) {
			items = items[1:]
		}
		if len(items) == 0 || items[0].Seq != seq {
			return ErrUnavailable
		}
		items[0].Refs = append(items[0].Refs, h)
	}
	return rows.Err()
}

// Outcome kinds for Apply.
const (
	OutAck = iota
	OutDead
	OutDeadLocal
	OutRetry
)

// Outcome is the uploader's decision for one seq.
type Outcome struct {
	Seq         uint64
	Tomb        bool
	Kind        int
	Reason      string    // local dead-letter reason
	TombReason  string    // OutDeadLocal wire reason, defaults to Reason
	NextAttempt time.Time // OutRetry
}

// NOT INDEXED still permits rowid seeks. Without it SQLite can walk every
// pending envelope via (state, next_attempt_at, seq) to acknowledge two IDs.
// Apply already rolls back the whole transaction on error. OR ROLLBACK lets
// SQLite skip a separate statement journal for the multi-row update.
const ackEnvelopes = "UPDATE OR ROLLBACK envelopes NOT INDEXED SET state=2,acked_at=?,acked_epoch=?,attempts=0 WHERE state=0 AND seq "

// Only collapse a complete, ordered run of positive SQLite rowids. A gap
// can be an unacknowledged retry, even if the two endpoints look right.
func ackStatement(now int64, epoch uint64, acks []Outcome) (string, []any) {
	first := acks[0].Seq
	if len(acks) > 2 && first > 0 && first <= math.MaxInt64-uint64(len(acks)-1) {
		i := 1
		for i < len(acks) && acks[i].Seq == first+uint64(i) {
			i++
		}
		if i == len(acks) {
			return ackEnvelopes + "BETWEEN ? AND ?", []any{now, epoch, first, acks[i-1].Seq}
		}
	}
	args := make([]any, 0, len(acks)+2)
	args = append(args, now, epoch)
	for _, ack := range acks {
		args = append(args, ack.Seq)
	}
	return ackEnvelopes + "IN " + placeholders(len(acks)), args
}

// Apply records outcomes in one transaction. A local dead letter inserts its tombstone (state 0)
// in the same transaction. hw, when non-zero, is the latest server high-water mark.
func (o *Outbox) Apply(ctx context.Context, epoch, hw uint64, outs []Outcome) error {
	if o.closed.Load() {
		return ErrClosed
	}
	now := o.opts.Now().UTC().UnixNano()
	batch, err := o.beginBatch(ctx)
	if err != nil {
		return err
	}
	defer batch.close()
	tx := batch.tx
	onlyAcks := len(outs) > 1
	acked := false
	for len(outs) > 0 {
		oc := outs[0]
		onlyAcks = onlyAcks && !oc.Tomb && oc.Kind == OutAck
		n := 1
		switch {
		case oc.Tomb && oc.Kind == OutAck:
			_, err = tx.ExecContext(ctx, "UPDATE tombstones SET state=2 WHERE seq=?", oc.Seq)
			acked = true
		case oc.Tomb:
			// A tombstone is never dead-lettered; it stays pending.
		case oc.Kind == OutAck:
			// Only coalesce adjacent envelope acks. A retry or dead letter
			// for the same seq must still see the preceding outcome.
			for n < len(outs) && n < 512 && !outs[n].Tomb && outs[n].Kind == OutAck {
				n++
			}
			statement, args := ackStatement(now, epoch, outs[:n])
			_, err = tx.ExecContext(ctx, statement, args...)
			acked = true
		case oc.Kind == OutDead || oc.Kind == OutDeadLocal:
			var r sql.Result
			r, err = tx.ExecContext(ctx, "UPDATE envelopes SET state=3,dead_reason=?,dead_at=? WHERE seq=? AND state=0", oc.Reason, now, oc.Seq)
			if err == nil && oc.Kind == OutDeadLocal {
				if n, _ := r.RowsAffected(); n == 1 {
					_, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO tombstones(seq,key,reason,state,created_at) SELECT seq,key,?,0,? FROM envelopes WHERE seq=?", cmp.Or(oc.TombReason, oc.Reason), now, oc.Seq)
				}
			}
		case oc.Kind == OutRetry:
			_, err = tx.ExecContext(ctx, "UPDATE envelopes SET attempts=attempts+1,next_attempt_at=? WHERE seq=? AND state=0", oc.NextAttempt.UTC().UnixNano(), oc.Seq)
		}
		if err != nil {
			return err
		}
		outs = outs[n:]
	}
	if hw > 0 {
		if err = put(ctx, tx, "hw", strconv.FormatUint(hw, 10)); err != nil {
			return err
		}
	}
	if acked {
		if err = put(ctx, tx, "last_ack_at", strconv.FormatInt(now, 10)); err != nil {
			return err
		}
	}
	// A fast uploader can acknowledge each group before the next Write.
	// Joining an existing burst avoids checkpointing that group's pages
	// immediately. ACKs never start a new burst or move its deadline.
	if onlyAcks && o.bulkWAL.Load() {
		o.mu.Lock()
		burst := o.lastBurst
		o.mu.Unlock()
		if recentHistory(burst, o.opts.Now()) {
			if err = o.extendCheckpoint(ctx, batch, 0); err != nil {
				return err
			}
		}
	}
	if err = o.commitPending(tx); err != nil {
		return err
	}
	o.mu.Lock()
	if hw > 0 {
		o.meta.HW = hw
	}
	if acked {
		o.meta.LastAckAt = time.Unix(0, now).UTC()
	}
	o.mu.Unlock()
	return nil
}

// SetServer stores the archive's epoch and archive id without a replay (first contact).
func (o *Outbox) SetServer(ctx context.Context, epoch uint64, archiveID string) error {
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = put(ctx, tx, "epoch_seen", strconv.FormatUint(epoch, 10)); err != nil {
		return err
	}
	if err = put(ctx, tx, "archive_id", archiveID); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	o.mu.Lock()
	o.meta.EpochSeen, o.meta.ArchiveID = epoch, archiveID
	o.mu.Unlock()
	return nil
}

// Replay applies an epoch or archive change (the archive was restored or
// replaced): in one transaction every retained
// acked envelope and every acked tombstone with seq > hw becomes pending again, and the new epoch
// and archive id are stored. It reports a replay gap when hw+1 is older than the oldest retained
// seq.
func (o *Outbox) Replay(ctx context.Context, epoch uint64, archiveID string, hw uint64) (gapFrom, gapTo uint64, err error) {
	o.writeMu.Lock() // reads next_seq
	defer o.writeMu.Unlock()
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE envelopes SET state=0,attempts=0,next_attempt_at=0 WHERE state=2"); err != nil {
		return 0, 0, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE tombstones SET state=0 WHERE state=2 AND seq>?", hw); err != nil {
		return 0, 0, err
	}
	var oldest sql.NullInt64
	if err = tx.QueryRowContext(ctx, "SELECT min(seq) FROM (SELECT min(seq) AS seq FROM envelopes UNION ALL SELECT min(seq) FROM tombstones)").Scan(&oldest); err != nil {
		return 0, 0, err
	}
	o.mu.Lock()
	next := o.meta.NextSeq
	o.mu.Unlock()
	first := next
	if oldest.Valid {
		first = uint64(oldest.Int64)
	}
	if hw+1 < first {
		gapFrom, gapTo = hw+1, first-1
	}
	for k, v := range map[string]string{
		"epoch_seen": strconv.FormatUint(epoch, 10), "archive_id": archiveID, "hw": strconv.FormatUint(hw, 10),
		"replay_gap_from": strconv.FormatUint(gapFrom, 10), "replay_gap_to": strconv.FormatUint(gapTo, 10),
	} {
		if err = put(ctx, tx, k, v); err != nil {
			return 0, 0, err
		}
	}
	if err = o.commitPending(tx); err != nil {
		return 0, 0, err
	}
	o.mu.Lock()
	o.meta.EpochSeen, o.meta.ArchiveID, o.meta.HW = epoch, archiveID, hw
	o.meta.ReplayGapFrom, o.meta.ReplayGapTo = gapFrom, gapTo
	o.mu.Unlock()
	return gapFrom, gapTo, nil
}

// Envelopes have no codec column. If decoding fails, retain the raw
// bytes, copying them before the SQLite cursor can reuse the buffer.
func (o *Outbox) decodeStoredEnvelope(body []byte) []byte {
	raw, err := o.dec.DecodeAll(body, nil)
	if err != nil {
		return bytes.Clone(body)
	}
	return raw
}

// Dead is one dead letter.
type Dead struct {
	Seq      uint64
	Envelope []byte
}

// DeadLetters returns up to limit dead letters with reason (all reasons but superseded when
// reason is ""), with after < seq < before, in seq order.
func (o *Outbox) DeadLetters(ctx context.Context, reason string, after, before uint64, limit int) ([]Dead, error) {
	rows, err := o.read.QueryContext(ctx, `SELECT seq,body FROM envelopes WHERE state=3 AND dead_reason IS NOT 'superseded'
AND (?='' OR dead_reason=?) AND seq>? AND seq<? ORDER BY seq LIMIT ?`, reason, reason, after, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Dead
	for rows.Next() {
		var d Dead
		var body sql.RawBytes
		if err := rows.Scan(&d.Seq, &body); err != nil {
			return nil, err
		}
		d.Envelope = o.decodeStoredEnvelope(body)
		out = append(out, d)
	}
	return out, rows.Err()
}

// ErrNotDead is returned by Requeue when the old row is no longer a dead letter.
var ErrNotDead = errors.New("outbox: not a dead letter")

// Requeue replaces dead letter oldSeq by e in one transaction: the old row becomes state 3 /
// superseded first, then e is inserted with a new seq (same key and created_at as the caller
// passes). Returns the new seq.
func (o *Outbox) Requeue(ctx context.Context, oldSeq uint64, e NewEnvelope) (uint64, error) {
	if o.closed.Load() {
		return 0, ErrClosed
	}
	o.writeMu.Lock()
	defer o.writeMu.Unlock()
	meta := o.Meta()
	o.mu.Lock()
	o.fresh = nil
	o.mu.Unlock()
	now := o.opts.Now().UTC().UnixNano()
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, "UPDATE envelopes SET dead_reason='superseded',dead_at=? WHERE seq=? AND state=3 AND dead_reason IS NOT 'superseded'", now, oldSeq)
	if err != nil {
		return 0, err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return 0, ErrNotDead
	}
	seq := meta.NextSeq
	body, err := o.buildEnvelope(e, seq, meta.EpochSeen, meta.OutboxID)
	if err != nil {
		return 0, err
	}
	stored, _ := o.compress(body)
	if _, err = tx.ExecContext(ctx, `INSERT INTO envelopes(seq,kind,key,created_at,state,attempts,next_attempt_at,body,body_len,bytes_total)
VALUES(?,?,?,?,0,0,0,?,?,?)`, seq, string(e.Kind), e.Key, e.CreatedAt.UTC().UnixNano(), stored, len(body), len(stored)); err != nil {
		return 0, err
	}
	added, paths, err := o.putPieces(ctx, tx, e.Pieces, now, &pieceSet{seen: make(map[wire.Hash]bool)})
	defer func() {
		if err != nil {
			for _, path := range paths {
				_ = o.removeBlob(path)
			}
		}
	}()
	if err != nil {
		return 0, err
	}
	if err = putRefs(ctx, tx, seq, e.Refs); err != nil {
		return 0, err
	}
	if err = put(ctx, tx, "next_seq", strconv.FormatUint(seq+1, 10)); err != nil {
		return 0, err
	}
	if err = o.commitPending(tx); err != nil {
		return 0, err
	}
	o.blobBytes.Add(added)
	o.mu.Lock()
	o.meta.NextSeq = seq + 1
	o.mu.Unlock()
	return seq, nil
}

// Rekey moves a bare exchange completion that the archive answered conflict (it holds another
// lifecycle's completion of a reused RequestID at that key) to the completion's started_at key: the
// stored envelope is read back and inserted again at wire.ExchangeCompletionKeyAt with a new seq
// (ON CONFLICT DO NOTHING). A completion without started_at stays a conflict. It reports whether a
// new envelope was queued and, when one was, the completion's lifecycle_input_seq (0 when absent).
// An error means nothing was queued and the conflict must not be acked yet.
func (o *Outbox) Rekey(ctx context.Context, seq uint64) (bool, uint32, error) {
	if o.closed.Load() {
		return false, 0, ErrClosed
	}
	var stored []byte
	if err := o.read.QueryRowContext(ctx, "SELECT body FROM envelopes WHERE seq=? AND kind=?", seq, string(wire.KindExchangeDone)).Scan(&stored); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, 0, nil
		}
		return false, 0, err
	}
	env, err := wire.DecodeEnvelope(o.decodeStoredEnvelope(stored))
	if err != nil {
		return false, 0, err
	}
	var c wire.ExchangeCompletion
	if err := json.Unmarshal(env.Body, &c); err != nil {
		return false, 0, err
	}
	if c.StartedAt.IsZero() || env.Key != wire.ExchangeCompletionKey(c.RequestID) {
		return false, 0, nil
	}
	key := wire.ExchangeCompletionKeyAt(c.RequestID, c.StartedAt)
	if !wire.ValidKey(key) {
		return false, 0, nil
	}
	res, err := o.Write(ctx, []NewEnvelope{{Kind: env.Kind, Key: key, CreatedAt: env.CreatedAt, ExactRev: env.ExactRev, Refs: env.Refs, Body: env.Body}})
	if err != nil {
		return false, 0, err
	}
	if len(res.Inserted) != 1 {
		return false, 0, nil
	}
	return true, c.LifecycleInputSeq, nil
}

// ProbeWrite checks that a write transaction commits, without changing any data.
func (o *Outbox) ProbeWrite(ctx context.Context) error {
	tx, err := o.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE metadata SET value=value WHERE key='next_seq'"); err != nil {
		return err
	}
	return tx.Commit()
}
