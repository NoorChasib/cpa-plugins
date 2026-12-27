package outbox

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"sync/atomic"
	"time"

	sqlite "github.com/mattn/go-sqlite3"
)

const (
	defaultCheckpoint = "PRAGMA wal_autocheckpoint=256"
	trimAfterBurst    = "PRAGMA journal_size_limit=1048576"
)

// A cancellation can make database/sql replace the writer. Both pragmas
// belong to the connection and have no DSN option. Keep the restart limit
// after the first burst, even on a new connection.
type writerConnector struct {
	source  string
	bulkWAL *atomic.Bool
}

func (c writerConnector) Driver() driver.Driver {
	return &sqlite.SQLiteDriver{ConnectHook: func(conn *sqlite.SQLiteConn) error {
		query := defaultCheckpoint
		if c.bulkWAL.Load() {
			query += "; " + trimAfterBurst
		}
		_, err := conn.Exec(query, nil)
		return err
	}}
}

func (c writerConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.Driver().Open(c.source)
}

type preparer interface {
	PrepareContext(context.Context, string) (*sql.Stmt, error)
}

// SQLite applies these settings at prepare time. Re-executing a cached
// statement can report success without changing the setting.
func setPragma(ctx context.Context, c preparer, query string) error {
	s, err := c.PrepareContext(ctx, query)
	if err != nil {
		return err
	}
	defer s.Close()
	_, err = s.ExecContext(ctx)
	return err
}

func recentHistory(previous, now time.Time) bool {
	// Treat a pause longer than a short run of back-to-back commits as a
	// new workload. An active uploader cannot refresh this interval.
	gap := now.Sub(previous)
	return !previous.IsZero() && gap >= 0 && gap <= 5*time.Second
}

// Successive full histories dirty the same index pages. Allow one checkpoint
// to copy their latest values. A 32,768-frame window needs 128 MiB of 4 KiB
// pages, plus headers and the commit that crosses it. Stop extending the
// window if readers pin a large log. The 160 MiB cutoff allows 32 MiB
// beyond the window for an overshooting commit. Keep the window at most
// 1/32 of the cap and reserve four windows for WAL and database growth.
func (o *Outbox) canCoalesce(newBlobs int64) bool {
	if o.pageSize != 4096 || o.opts.CapBytes < 4<<30 {
		return false
	}
	size, wal, err := o.diskUsage()
	if err != nil || wal >= 160<<20 {
		return false
	}
	// New blobs have already consumed free space but are not in blobBytes
	// until commit. Include them in the cap calculation exactly once.
	return o.checkpointRoom(o.pressure(size + o.blobBytes.Load() + newBlobs))
}

func (o *Outbox) checkpointRoom(ps PressureState) bool {
	const margin = 512 << 20
	return ps.Level == PressureNormal && ps.Total > 0 && ps.Total < ps.Cap*8/10-margin &&
		ps.FSBytes > 0 && ps.Free > (1<<30)+margin &&
		o.freeSpaceGuard(ps.FSBytes) < (ps.Free-margin)/2
}

// Pin the connection through COMMIT and the restoration of its normal
// checkpoint schedule. Only Write and interleaved envelope ACKs opt in.
type writerBatch struct {
	conn     *sql.Conn
	tx       *sql.Tx
	extended bool
}

func (o *Outbox) beginBatch(ctx context.Context) (*writerBatch, error) {
	conn, err := o.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &writerBatch{conn: conn, tx: tx}, nil
}

func (o *Outbox) extendCheckpoint(ctx context.Context, batch *writerBatch, added int64) error {
	if !o.canCoalesce(added) {
		return nil
	}
	if !o.bulkWAL.Load() {
		if err := setPragma(ctx, batch.tx, trimAfterBurst); err != nil {
			return err
		}
		o.bulkWAL.Store(true)
	}
	batch.extended = true
	return setPragma(ctx, batch.tx, "PRAGMA wal_autocheckpoint=32768")
}

func (b *writerBatch) close() {
	_ = b.tx.Rollback()
	if b.extended {
		// Discard the connection on restore failure without turning a
		// committed batch into a retry.
		if err := setPragma(context.Background(), b.conn, defaultCheckpoint); err != nil {
			_ = b.conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}
	_ = b.conn.Close()
}

// DeferCheckpointUntilClose runs after all writers stop. Leave the final
// checkpoint to CloseContext so it cannot consume the deadline shared by
// the last counter save and the save of open request numbering. Both saves
// still sync the WAL before returning.
func (o *Outbox) DeferCheckpointUntilClose(ctx context.Context) {
	if o.bulkWAL.Load() {
		_ = setPragma(ctx, o.db, "PRAGMA wal_autocheckpoint=0")
	}
}
