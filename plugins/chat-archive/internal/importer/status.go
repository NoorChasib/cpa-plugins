package importer

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
)

// An absent state file is normal before the first run. Other failures
// must not become empty reports or expose a local path.
func reportingState(path string) (*State, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errors.New("cannot inspect importer state")
	}
	st, err := openState(path)
	if err != nil {
		return nil, errors.New("cannot open importer state")
	}
	return st, nil
}

// status prints cursors, backlog bytes, the last run, faults and dead letters by reason: counts, ids
// and times only. It does not take the lock: SQLite WAL lets it read beside a run.
func (e *Env) status() error {
	p := pathsFor(e.Home)
	cfg, cerr := loadConfig(p)
	if cerr != nil && !errors.Is(cerr, errNotEnrolled) {
		return cerr
	}
	if errors.Is(cerr, errNotEnrolled) {
		fmt.Fprintln(e.Stdout, "enrolled: no")
		cfg.Roots = DefaultRoots(e.Home)
	} else {
		fmt.Fprintf(e.Stdout, "enrolled: %s machine=%s label=%s\n", cfg.SourceID, cfg.MachineID, cfg.Label)
	}
	st, err := reportingState(p.StateDB)
	if err != nil {
		return err
	}
	if st == nil {
		fmt.Fprintln(e.Stdout, "state: none yet")
		return nil
	}
	defer st.Close()
	m, err := st.meta()
	if err != nil && !errors.Is(err, errNoMeta) {
		return err
	}
	fmt.Fprintf(e.Stdout, "outbox: %s next_seq=%d epoch_seen=%d archive=%s\n", m.OutboxID, m.NextSeq, m.EpochSeen, m.ArchiveID)
	if m.LastRunAt > 0 {
		fmt.Fprintf(e.Stdout, "last run: %s state=%s\n", time.Unix(m.LastRunAt, 0).UTC().Format(time.RFC3339), m.LastRunState)
	} else {
		fmt.Fprintln(e.Stdout, "last run: never")
	}
	faults := m.Faults
	if faults == "" {
		faults = "none"
	}
	fmt.Fprintf(e.Stdout, "faults: %s\n", faults)
	if m.AuthBackoffUntil > e.now().Unix() {
		fmt.Fprintf(e.Stdout, "uploads paused after a 401 until %s\n", time.Unix(m.AuthBackoffUntil, 0).UTC().Format(time.RFC3339))
	}
	curs, err := st.cursors()
	if err != nil {
		return err
	}
	files, err := discover(cfg.Roots)
	if err != nil {
		return err
	}
	backlogBytes, pending := backlog(files, curs)
	fmt.Fprintf(e.Stdout, "cursors: %d files tracked, %d of %d discovered files with new bytes, backlog %d bytes\n", len(curs), pending, len(files), backlogBytes)
	tombs, err := st.count(`SELECT count(*) FROM tombstones WHERE state='pending'`)
	if err != nil {
		return fmt.Errorf("count pending tombstones: %w", err)
	}
	fmt.Fprintf(e.Stdout, "tombstones pending: %d\n", tombs)
	by, err := st.deadByReason()
	if err != nil {
		return err
	}
	if len(by) == 0 {
		fmt.Fprintln(e.Stdout, "dead letters: none")
	}
	for _, state := range slices.Sorted(maps.Keys(by)) {
		fmt.Fprintf(e.Stdout, "dead letters (%s): %s\n", state, formatCounts(by[state]))
	}
	return nil
}

func formatCounts(counts map[string]int64) string {
	parts := make([]string, 0, len(counts))
	for _, k := range slices.Sorted(maps.Keys(counts)) {
		parts = append(parts, fmt.Sprintf("%s=%d", k, counts[k]))
	}
	return strings.Join(parts, " ")
}

// deadList prints dead letters: key, reason, rule ids, file key shape and time; never content.
func (e *Env) deadList(reason string) error {
	p := pathsFor(e.Home)
	st, err := reportingState(p.StateDB)
	if err != nil {
		return err
	}
	if st == nil {
		fmt.Fprintln(e.Stdout, "no dead letters")
		return nil
	}
	defer st.Close()
	rows, err := st.deadRows(reason, "", 0)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		fmt.Fprintln(e.Stdout, "no dead letters")
	}
	for _, d := range rows {
		rules := d.RuleIDs
		if rules == "" {
			rules = "-"
		}
		fmt.Fprintf(e.Stdout, "%s %s reason=%s rules=%s state=%s file=%s scan_gen=%d line=%d seq=%d\n",
			time.Unix(d.DeadAt, 0).UTC().Format(time.RFC3339), d.Key, d.Reason, rules, d.State,
			fileKeyShape(d.FileKey), d.ScanGen, d.LineOrdinal, d.Seq)
	}
	return nil
}
