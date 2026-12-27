package outbox

import (
	"context"
	"database/sql"
	"iter"
	"slices"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

// StoredPieces yields the readable pieces in the archive's requested order.
// At most eight inline values (2 MiB) are prefetched. A blob file is opened
// only at its turn, and no cursor or transaction spans a network operation.
func (o *Outbox) StoredPieces(ctx context.Context, hashes []wire.Hash) iter.Seq2[wire.Hash, StoredPiece] {
	return func(yield func(wire.Hash, StoredPiece) bool) {
		for group := range slices.Chunk(hashes, 8) {
			if ctx.Err() != nil {
				return
			}
			var batch map[wire.Hash]StoredPiece
			if len(group) > 1 {
				// On a query or scan failure, fall back to single reads. One damaged
				// row must not subject its neighbors to missing-ref retries.
				batch, _ = o.readPieceBatch(ctx, group)
			}
			for _, h := range group {
				if ctx.Err() != nil {
					return
				}
				sp, ok := batch[h]
				var err error
				switch {
				case batch == nil:
					sp, err = o.StoredPiece(ctx, h)
				case !ok:
					continue
				case sp.Data == nil:
					sp.Data, err = o.readBlob(h)
				}
				if err == nil && !yield(h, sp) {
					return
				}
			}
		}
	}
}

func (o *Outbox) readPieceBatch(ctx context.Context, hashes []wire.Hash) (map[wire.Hash]StoredPiece, error) {
	args := make([]any, 1, len(hashes)+1)
	args[0] = BlobThreshold
	for i := range hashes {
		args = append(args, hashes[i][:])
	}
	// Enforce the prefetch bound even if a row did not come from our writer.
	rows, err := o.read.QueryContext(ctx, `SELECT hash,kind,content_type,codec,raw_len,inline IS NULL,
 CASE WHEN length(inline)<=? THEN inline END FROM pieces WHERE hash IN `+placeholders(len(hashes)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	batch := make(map[wire.Hash]StoredPiece, len(hashes))
	var hash sql.RawBytes
	var kind, codec int
	var ct sql.NullString
	var external bool
	for rows.Next() {
		var sp StoredPiece
		if err := rows.Scan(&hash, &kind, &ct, &codec, &sp.RawLen, &external, &sp.Data); err != nil {
			return nil, err
		}
		if !external && sp.Data == nil {
			return nil, ErrUnavailable
		}
		sp.Kind, sp.ContentType, sp.Zstd = wire.PieceKind(kind), ct.String, codec == 1
		var h wire.Hash
		copy(h[:], hash)
		batch[h] = sp
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return batch, nil
}
