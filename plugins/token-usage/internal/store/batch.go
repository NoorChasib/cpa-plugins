package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/NoorChasib/cpa-plugins/plugins/token-usage/internal/usage"
)

// Keep every statement below even SQLite's historical 999 parameter limit.
// Only placeholders are repeated here. All event and model values are bound.
func repeated(row string, n int) string {
	return row + strings.Repeat(","+row, n-1)
}

// Check IDs before admission. INSERT OR IGNORE would also ignore invalid
// counters, and a conflicting ID must not consume a model slot.
func storedIDs(ctx context.Context, tx *sql.Tx, events []usage.Event) (map[string]bool, error) {
	ids := make(map[string]bool, len(events))
	for chunk := range slices.Chunk(events, 512) {
		args := make([]any, len(chunk))
		for i := range chunk {
			args[i] = chunk[i].ID
		}
		rows, err := tx.QueryContext(ctx, "SELECT id FROM usage_events WHERE id IN ("+repeated("?", len(chunk))+")", args...)
		if err != nil {
			return nil, err
		}
		var id string
		for rows.Next() {
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			ids[id] = true
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

type modelKey struct{ provider, model string }

func modelArgs(keys []modelKey) []any {
	args := make([]any, 0, 2*len(keys))
	for _, k := range keys {
		args = append(args, k.provider, k.model)
	}
	return args
}

// Each distinct pair is looked up once per transaction. A false value
// denotes a candidate that has not yet been admitted.
func storedModels(ctx context.Context, tx *sql.Tx, events []usage.Event, ids map[string]bool) (map[modelKey]bool, error) {
	known := make(map[modelKey]bool)
	var keys []modelKey
	for i := range events {
		e := &events[i]
		key := modelKey{e.Provider, e.Model}
		if _, seen := known[key]; !seen && !ids[e.ID] {
			known[key] = false
			keys = append(keys, key)
		}
	}
	for chunk := range slices.Chunk(keys, 256) {
		q := "SELECT provider,model FROM model_keys WHERE provider=? AND model=?"
		if len(chunk) > 1 {
			q = "SELECT provider,model FROM model_keys WHERE (provider,model) IN (VALUES " + repeated("(?,?)", len(chunk)) + ")"
		}
		rows, err := tx.QueryContext(ctx, q, modelArgs(chunk)...)
		if err != nil {
			return nil, err
		}
		var key modelKey
		for rows.Next() {
			if err := rows.Scan(&key.provider, &key.model); err != nil {
				rows.Close()
				return nil, err
			}
			known[key] = true
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return known, nil
}

func insertEvents(ctx context.Context, tx *sql.Tx, events []*usage.Event) error {
	const row = "(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)"
	const batchSize = 32
	args := make([]any, 0, min(len(events), batchSize)*18)
	for chunk := range slices.Chunk(events, batchSize) {
		args = args[:0]
		for _, e := range chunk {
			d := e.Tokens
			args = append(args, e.ID, e.RequestedAt.UnixNano(), e.ReceivedAt.UnixNano(),
				e.Provider, e.ExecutorType, e.Model, e.Alias, e.Failed, e.Generate, e.Status, int64(e.Flags),
				d.InputTokens, d.OutputTokens, d.TotalTokens, d.ReasoningTokens, d.CachedTokens,
				d.CacheReadTokens, d.CacheCreationTokens)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO usage_events VALUES "+repeated(row, len(chunk)), args...); err != nil {
			return err
		}
	}
	return nil
}
