package outbox

import (
	"encoding/binary"
	"fmt"
	"math/rand"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/canon"
	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func benchmarkOutbox(b *testing.B) *Outbox {
	b.Helper()
	o, err := Open(Options{Dir: filepath.Join(b.TempDir(), "data"), CapBytes: 1 << 40, Retention: 168 * time.Hour})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { o.Close() })
	return o
}

func history(n int) NewEnvelope {
	var ps []canon.Piece
	for i := range n {
		ps = append(ps, canon.NewPiece(wire.PieceText, "", []byte(fmt.Sprintf("history %d", i))))
	}
	return NewEnvelope{Kind: wire.KindExchangeBegin, Key: "history", CreatedAt: time.Unix(1, 0), Body: benchBody(map[string]any{"request_id": "history"}), Pieces: ps, Refs: benchRefs(ps)}
}

func BenchmarkPending(b *testing.B) {
	for _, n := range []int{1, wire.TargetCommitEnvelopes} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			o := benchmarkOutbox(b)
			e := history(4)
			batch := make([]NewEnvelope, n)
			for i := range batch {
				batch[i] = e
				batch[i].Key = strconv.Itoa(i)
			}
			if _, err := o.Write(ctx, batch); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				items, err := o.Pending(ctx, time.Now(), wire.TargetCommitEnvelopes, wire.TargetCommitBytes)
				if err != nil || len(items) != n || len(items[n-1].Refs) != 4 {
					b.Fatalf("pending=%d: %v", len(items), err)
				}
			}
		})
	}
}

func BenchmarkWriteHistory(b *testing.B) {
	for _, n := range []int{2, 340} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			o := benchmarkOutbox(b)
			e := history(n)
			if _, err := o.Write(ctx, []NewEnvelope{e}); err != nil {
				b.Fatal(err)
			}
			i := 0
			b.ReportAllocs()
			for b.Loop() {
				e.Key = strconv.Itoa(i)
				i++
				res, err := o.Write(ctx, []NewEnvelope{e})
				if err != nil || len(res.Inserted) != 1 {
					b.Fatalf("write %+v: %v", res, err)
				}
			}
		})
	}
}

// A byte-limited batch may use only a fraction of the candidate envelopes.
// Use pseudo-random bytes so the synthetic bodies are large on disk too.
func BenchmarkPendingByteLimit(b *testing.B) {
	o := benchmarkOutbox(b)
	pad := make([]byte, 32<<10)
	rand.New(rand.NewSource(1)).Read(pad)
	e := history(0)
	e.Body = benchBody(map[string]any{"data": pad})
	batch := make([]NewEnvelope, wire.TargetCommitEnvelopes)
	for i := range batch {
		batch[i] = e
		batch[i].Key = strconv.Itoa(i)
	}
	if _, err := o.Write(ctx, batch); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		items, err := o.Pending(ctx, time.Now(), wire.TargetCommitEnvelopes, 1<<20)
		if err != nil || len(items) != 23 {
			b.Fatalf("pending=%d: %v", len(items), err)
		}
	}
}

// Isolate page selection from the number of references. Reuse a real
// compressed body for all rows so the 100k setup does not time a full import.
func BenchmarkPendingBacklog(b *testing.B) {
	for _, n := range []int{1, 500, 100_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			o := benchmarkOutbox(b)
			e := history(0)
			if _, err := o.Write(ctx, []NewEnvelope{e}); err != nil {
				b.Fatal(err)
			}
			if n > 1 {
				_, err := o.db.Exec(`WITH RECURSIVE seqs(n) AS (VALUES(2) UNION ALL SELECT n+1 FROM seqs WHERE n<?)
    INSERT INTO envelopes(seq,kind,key,created_at,state,attempts,next_attempt_at,body,body_len,bytes_total)
    SELECT n,kind,CAST(n AS TEXT),created_at,0,0,0,body,body_len,bytes_total FROM seqs CROSS JOIN envelopes WHERE seq=1`, n)
				if err != nil {
					b.Fatal(err)
				}
			}
			for b.Loop() {
				items, err := o.Pending(ctx, time.Now(), 500, 8<<20)
				if err != nil || len(items) != min(n, 500) || items[len(items)-1].Seq != uint64(min(n, 500)) {
					b.Fatal(err, len(items))
				}
			}
		})
	}
}

func BenchmarkFreshPieces(b *testing.B) {
	for _, n := range []int{1, 2, 340} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			o := benchmarkOutbox(b)
			e := history(n)
			source := make([]byte, 768)
			rand.New(rand.NewSource(17)).Read(source)
			k := 0
			for b.Loop() {
				e.Key = fmt.Sprint(k)
				for i := range e.Pieces {
					k++
					payload := append([]byte(nil), source...)
					binary.LittleEndian.PutUint64(payload, uint64(k))
					p := canon.NewPiece(wire.PieceText, "", payload)
					e.Pieces[i], e.Refs[i] = p, p.Hash
				}
				res, err := o.Write(ctx, []NewEnvelope{e})
				if err != nil || len(res.Inserted) != 1 {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkUploadPieces(b *testing.B) {
	o := benchmarkOutbox(b)
	e := history(340)
	if _, err := o.Write(ctx, []NewEnvelope{e}); err != nil {
		b.Fatal(err)
	}
	b.Run("individual", func(b *testing.B) {
		for b.Loop() {
			for _, h := range e.Refs {
				if _, err := o.StoredPiece(ctx, h); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
	b.Run("batched", func(b *testing.B) {
		for b.Loop() {
			n := 0
			for range o.StoredPieces(ctx, e.Refs) {
				n++
			}
			if n != len(e.Refs) {
				b.Fatal("lost piece")
			}
		}
	})
}
