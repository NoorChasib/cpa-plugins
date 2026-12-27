package state

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/health"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/protocol"
)

const CurrentVersion = 1

var ErrWriterSuperseded = errors.New("state writer was superseded")

type SuppressionKind string

const (
	AlertSuppression          SuppressionKind = "alert"
	RecoverySuppression       SuppressionKind = "recovery"
	QuotaWarningSuppression   SuppressionKind = "quota_warning"
	QuotaExhaustedSuppression SuppressionKind = "quota_exhausted"
)

type SuppressionRollback struct {
	AccountKey string
	Identity   string
	Kind       SuppressionKind
	Generation uint64
	WindowKey  string
	AttemptAt  time.Time
}

type suppressionRollbackSet struct {
	mu        sync.Mutex
	entries   map[SuppressionRollback]uint64
	committed uint64
}

type writerLease struct {
	mu        sync.Mutex
	owner     uint64
	rollbacks suppressionRollbackSet
}

var (
	writerLeases     sync.Map
	writerGeneration atomic.Uint64
)

func canonicalStatePath(path string) string {
	cleaned := filepath.Clean(path)
	if absolute, err := filepath.Abs(cleaned); err == nil {
		cleaned = absolute
	}

	// The state directory may not exist before the first save. Resolve the
	// nearest existing ancestor, then append the missing path components so
	// symlinked directory aliases share one process-local writer authority.
	// Resolve directory aliases only. Save atomically renames onto Path, so a
	// symlink in the final filename is intentionally replaced rather than written
	// through; treating that leaf as its target would change the lease key after
	// the first save.
	current := filepath.Dir(cleaned)
	missing := []string{filepath.Base(cleaned)}
	for {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return cleaned
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

func leaseFor(path string) *writerLease {
	path = canonicalStatePath(path)
	lease, _ := writerLeases.LoadOrStore(path, &writerLease{})
	return lease.(*writerLease)
}

// RegisterSuppressionRollback records an exact, process-local rollback before a
// monitor relinquishes its writer lease. Store.Load and Store.Save both apply
// registered rollbacks, so a replacement cannot inherit a five-minute marker
// for accepted work that was never attempted even if old filesystem I/O is
// still unwinding.
// The claimed lease pins the canonical path before shutdown. Registration
// never performs filesystem I/O or waits on the writer's commit mutex.
func (s Store) RegisterSuppressionRollback(rollback SuppressionRollback) {
	if s.lease == nil || rollback.AttemptAt.IsZero() {
		return
	}
	if (rollback.Kind == AlertSuppression || rollback.Kind == RecoverySuppression) && rollback.Generation == 0 {
		return
	}
	set := &s.lease.rollbacks
	set.mu.Lock()
	defer set.mu.Unlock()
	if s.writerToken < set.committed {
		return // A late copy of the hook cannot invalidate a replacement's work.
	}
	if set.entries == nil {
		set.entries = make(map[SuppressionRollback]uint64)
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	for existing := range set.entries {
		if existing.AttemptAt.Before(cutoff) {
			delete(set.entries, existing)
		}
	}
	set.entries[rollback] = max(set.entries[rollback], s.writerToken)
}

// A replacement replays older rollbacks when loading the previous writer's
// snapshot. Reapplying them to its own attempts could cancel a legitimate
// retry with the same timestamp. Retire old entries only after commit, so
// another replacement can still recover from a failed save.
func (set *suppressionRollbackSet) committedBy(writer uint64) {
	set.mu.Lock()
	defer set.mu.Unlock()
	if writer <= set.committed {
		return
	}
	set.committed = writer
	for key, owner := range set.entries {
		if owner < writer {
			delete(set.entries, key)
		}
	}
}

func applySuppressionRollbacks(path string, data *Data) {
	if data == nil || strings.TrimSpace(path) == "" || len(data.Accounts) == 0 {
		return
	}
	loaded, ok := writerLeases.Load(canonicalStatePath(path))
	if !ok {
		return
	}
	set := &loaded.(*writerLease).rollbacks
	set.mu.Lock()
	defer set.mu.Unlock()
	for rollback, owner := range set.entries {
		if owner < data.loadedBy {
			continue
		}
		account := data.Accounts[rollback.AccountKey]
		if account != nil && rollback.Identity != "" && account.Identity != rollback.Identity {
			account = nil
		}
		if account == nil && rollback.Identity != "" {
			var match *Account
			for _, candidate := range data.Accounts {
				if candidate == nil || candidate.Identity != rollback.Identity {
					continue
				}
				if match != nil {
					match = nil
					break
				}
				match = candidate
			}
			account = match
		}
		if account == nil {
			continue
		}
		switch rollback.Kind {
		case AlertSuppression:
			if account.IncidentGeneration == rollback.Generation && account.LastAlertAttemptGeneration == rollback.Generation && account.LastAlertAttemptAt.Equal(rollback.AttemptAt) {
				account.LastAlertAttemptAt = time.Time{}
				account.LastAlertAttemptGeneration = 0
			}
		case RecoverySuppression:
			if account.IncidentGeneration == rollback.Generation && account.LastRecoveryAttemptAt.Equal(rollback.AttemptAt) {
				account.LastRecoveryAttemptAt = time.Time{}
			}
		case QuotaWarningSuppression, QuotaExhaustedSuppression:
			// Weekly quota is independent of the health incident generation.
			q := &account.Quota
			if q.WindowKey != rollback.WindowKey {
				continue
			}
			if rollback.Kind == QuotaWarningSuppression && q.WarningAttemptAt.Equal(rollback.AttemptAt) {
				q.WarningAttemptAt = time.Time{}
			}
			if rollback.Kind == QuotaExhaustedSuppression && q.ExhaustedAttemptAt.Equal(rollback.AttemptAt) {
				q.ExhaustedAttemptAt = time.Time{}
			}
		}
	}
}

type Account struct {
	AccountKey                      string                   `json:"account_key"`
	Provider                        string                   `json:"provider"`
	AuthIndex                       string                   `json:"auth_index"`
	Label                           string                   `json:"label"`
	Identity                        string                   `json:"identity,omitempty"`
	Health                          health.State             `json:"health"`
	PreviousHealth                  health.State             `json:"previous_health,omitempty"`
	FirstDetectedAt                 time.Time                `json:"first_detected_at,omitempty"`
	LastChangedAt                   time.Time                `json:"last_changed_at,omitempty"`
	LastAlertAt                     time.Time                `json:"last_alert_at,omitempty"`
	LastAlertAttemptAt              time.Time                `json:"last_alert_attempt_at,omitempty"`
	LastAlertAttemptGeneration      uint64                   `json:"last_alert_attempt_generation,omitempty"`
	LastRecoveryAt                  time.Time                `json:"last_recovery_at,omitempty"`
	LastRecoveryAttemptAt           time.Time                `json:"last_recovery_attempt_at,omitempty"`
	LastReasonCode                  health.ReasonCode        `json:"last_reason_code,omitempty"`
	AlertSent                       bool                     `json:"alert_sent"`
	IncidentGeneration              uint64                   `json:"incident_generation,omitempty"`
	RecoveryPendingFrom             health.State             `json:"recovery_pending_from,omitempty"`
	SuspectSince                    time.Time                `json:"suspect_since,omitempty"`
	SuspectClass                    health.ConfirmationClass `json:"suspect_class,omitempty"`
	SuspectTarget                   health.State             `json:"suspect_target,omitempty"`
	SuspectReason                   health.ReasonCode        `json:"suspect_reason,omitempty"`
	RemovedAt                       time.Time                `json:"removed_at,omitempty"`
	LastSuccessfulHealthObservation time.Time                `json:"last_successful_health_observation,omitempty"`
	LastObservedAt                  time.Time                `json:"last_observed_at,omitempty"`
	CPAStatus                       string                   `json:"cpa_status,omitempty"`
	CPAUnavailable                  bool                     `json:"cpa_unavailable"`
	QuotaLimited                    bool                     `json:"quota_limited"`
	Quota                           QuotaState               `json:"quota,omitempty"`
}

// QuotaState stores one account's weekly usage and alert latches. A changed
// reset instant or downward crossing of the warning threshold rearms both.
type QuotaState struct {
	// Percent is the last observed used-percentage of the weekly window.
	Percent float64 `json:"percent,omitempty"`
	// ResetAt is the provider-reported end of the current weekly window.
	ResetAt time.Time `json:"reset_at,omitempty"`
	// ObservedAt is when Percent/ResetAt were last read successfully.
	ObservedAt time.Time `json:"observed_at,omitempty"`
	// LastPollAt is the last poll attempt, successful or not.
	LastPollAt time.Time `json:"last_poll_at,omitempty"`
	// LastError is a static, sanitized description of the last poll failure;
	// empty after a successful poll.
	LastError string `json:"last_error,omitempty"`
	// WindowKey identifies the weekly window the latches below belong to.
	WindowKey string `json:"window_key,omitempty"`
	// WarningSentAt / ExhaustedSentAt are set when Pushover accepted the
	// corresponding message for WindowKey.
	WarningSentAt   time.Time `json:"warning_sent_at,omitempty"`
	ExhaustedSentAt time.Time `json:"exhausted_sent_at,omitempty"`
	// WarningAttemptAt / ExhaustedAttemptAt suppress re-queueing while a
	// delivery is in flight or shortly after a failed one.
	WarningAttemptAt   time.Time `json:"warning_attempt_at,omitempty"`
	ExhaustedAttemptAt time.Time `json:"exhausted_attempt_at,omitempty"`

	// Runtime-only identity for outstanding deliveries. Neither reset time
	// nor the wall clock must change when the threshold rearms.
	rearmed *atomic.Bool
}

// Rearm clears both latches and invalidates work from the previous window.
func (q *QuotaState) Rearm(key string) {
	if q.rearmed != nil {
		q.rearmed.Store(true)
		q.rearmed = nil
	}
	q.WindowKey = key
	q.WarningSentAt = time.Time{}
	q.ExhaustedSentAt = time.Time{}
	q.WarningAttemptAt = time.Time{}
	q.ExhaustedAttemptAt = time.Time{}
}

// WatchWindow returns a check for a later rearm. A shutdown hook can use
// the check without acquiring the monitor lock.
func (q *QuotaState) WatchWindow() func() bool {
	if q.rearmed == nil {
		q.rearmed = new(atomic.Bool)
	}
	return q.rearmed.Load
}

// ClearSuspect resets confirmation metadata when an account is not carrying a
// valid typed suspicion.
func (a *Account) ClearSuspect() {
	a.SuspectSince = time.Time{}
	a.SuspectClass = health.ConfirmationNone
	a.SuspectTarget = health.Unknown
	a.SuspectReason = health.ReasonNone
}

type Data struct {
	// A claimed Load has already consumed rollbacks from prior writers.
	// Raw snapshots and unclaimed writes still need the full replay.
	loadedBy            uint64
	Version             int                 `json:"version"`
	UpdatedAt           time.Time           `json:"updated_at"`
	Accounts            map[string]*Account `json:"accounts"`
	LastSuccessfulSend  time.Time           `json:"last_successful_send,omitempty"`
	LastNotificationErr string              `json:"last_notification_error,omitempty"`
}

type Store struct {
	Path         string
	writerToken  uint64
	lease        *writerLease
	onContention func()
	beforeCommit func()
}

func (s *Store) Claim() error {
	return s.ClaimContext(context.Background())
}

func (s *Store) ClaimContext(ctx context.Context) error {
	if strings.TrimSpace(s.Path) == "" {
		return errors.New("state file path is not configured")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	lease := leaseFor(s.Path)
	for !lease.mu.TryLock() {
		if s.onContention != nil {
			s.onContention()
		}
		timer := time.NewTimer(time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	defer lease.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	token := writerGeneration.Add(1)
	if token == 0 {
		token = writerGeneration.Add(1)
	}
	lease.owner = token
	s.writerToken = token
	s.lease = lease
	return nil
}

func (s *Store) Release() {
	if s == nil || s.lease == nil {
		return
	}
	lease := s.lease
	lease.mu.Lock()
	if lease.owner == s.writerToken {
		lease.owner = 0
	}
	lease.mu.Unlock()
}

func NewData() Data {
	return Data{Version: CurrentVersion, Accounts: make(map[string]*Account)}
}

func Clone(data Data) Data {
	clone := data
	clone.Accounts = make(map[string]*Account, len(data.Accounts))
	for key, account := range data.Accounts {
		if account == nil {
			clone.Accounts[key] = nil
			continue
		}
		accountClone := *account
		clone.Accounts[key] = &accountClone
	}
	return clone
}

func (s Store) Load() (Data, error) {
	data := NewData()
	if strings.TrimSpace(s.Path) == "" {
		return data, errors.New("state file path is not configured")
	}
	// ReadFile also reports "not found" for a dangling symlink. Only an
	// absent entry is a first run. A failed read must not authorize a save.
	info, err := os.Lstat(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		data.loadedBy = s.writerToken
		return data, nil
	}
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		info, err = os.Stat(s.Path)
	}
	if err != nil {
		return data, fmt.Errorf("stat state file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return data, errors.New("state file is not a regular file")
	}
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		return data, fmt.Errorf("read state file: %w", err)
	}
	data, err = decode(raw)
	if err != nil {
		return data, err
	}
	applySuppressionRollbacks(s.Path, &data)
	data.loadedBy = s.writerToken
	return data, nil
}

// decode parses and normalizes a persisted state payload. It never returns
// partial data: any decode or version failure yields an empty state.
func decode(raw []byte) (Data, error) {
	// A missing version or accounts object cannot establish ownership.
	var data Data
	if err := json.Unmarshal(raw, &data); err != nil {
		return NewData(), fmt.Errorf("decode state file: %w", err)
	}
	if data.Version != CurrentVersion {
		return NewData(), fmt.Errorf("unsupported state version %d", data.Version)
	}
	if data.Accounts == nil {
		return NewData(), errors.New("state file has no accounts object")
	}
	for key, account := range data.Accounts {
		if account == nil {
			delete(data.Accounts, key)
			continue
		}
		account.AccountKey = key
		account.LastReasonCode = health.NormalizeReasonCode(string(account.LastReasonCode))
		if account.Health == health.Suspect {
			validClass := account.SuspectClass == health.ConfirmationTransient || account.SuspectClass == health.ConfirmationUnauthorized
			validTarget := account.SuspectTarget == health.CredentialDown || account.SuspectTarget == health.ReauthRequired
			if !validClass || !validTarget || account.SuspectReason == health.ReasonNone {
				account.ClearSuspect()
			} else {
				account.SuspectReason = health.NormalizeReasonCode(string(account.SuspectReason))
			}
		} else {
			account.ClearSuspect()
		}
	}
	if data.LastNotificationErr != "" {
		data.LastNotificationErr = "previous notification delivery failed"
	}
	return data, nil
}

func (s Store) Save(data Data) error {
	_, err := s.write(data, false)
	return err
}

// write returns whether the new state was published. A migration must never
// replace a destination that appeared while we were reading the old files.
func (s Store) write(data Data, createOnly bool) (bool, error) {
	if strings.TrimSpace(s.Path) == "" {
		return false, errors.New("state file path is not configured")
	}
	if data.loadedBy != s.writerToken {
		data.loadedBy = 0 // A different store may be saving an imported snapshot.
	}
	data.Version = CurrentVersion
	data.UpdatedAt = time.Now().UTC()
	if data.Accounts == nil {
		data.Accounts = make(map[string]*Account)
	}
	applySuppressionRollbacks(s.Path, &data)
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return false, fmt.Errorf("encode state file: %w", err)
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("create state directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return false, fmt.Errorf("create temporary state file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return false, fmt.Errorf("set state permissions: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		cleanup()
		return false, fmt.Errorf("write temporary state file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return false, fmt.Errorf("sync temporary state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return false, fmt.Errorf("close temporary state file: %w", err)
	}
	lease := leaseFor(s.Path)
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if lease.owner != s.writerToken {
		_ = os.Remove(tmpName)
		return false, ErrWriterSuperseded
	}
	if s.beforeCommit != nil {
		s.beforeCommit()
	}
	if createOnly {
		// Publish the synced temporary file under the new name atomically.
		// If links are unsupported the legacy files remain available.
		err = os.Link(tmpName, s.Path)
	} else {
		err = os.Rename(tmpName, s.Path)
	}
	if err != nil {
		_ = os.Remove(tmpName)
		return false, fmt.Errorf("publish state file: %w", err)
	}
	lease.rollbacks.committedBy(s.writerToken)
	if createOnly {
		if err := os.Remove(tmpName); err != nil {
			return true, fmt.Errorf("unlink temporary state file: %w", err)
		}
	}
	dirHandle, err := os.Open(dir)
	if err == nil {
		err = dirHandle.Sync()
		_ = dirHandle.Close()
	}
	if createOnly && err != nil {
		// Never discard a legacy copy without a durable replacement.
		return true, fmt.Errorf("sync state directory: %w", err)
	}
	return true, nil
}

// FileName is the default state file name. Its content is JSON, but the name
// deliberately does not end in ".json": current CPA loads every *.json file
// beneath the auth directory (recursively) as a credential, and the default
// state location lives beneath that directory.
const FileName = "state.ahp"

// LegacyFileName is the pre-0.3.1 default state file name. CPA listed it as an
// "Other" auth file and, because the plugin derived its state directory from
// that listing, each restart nested a fresh copy one level deeper.
const LegacyFileName = "state.json"

const (
	stateDirName  = ".plugin-state"
	pluginDirName = "account-health-pushover"
)

// DefaultPath returns the default state path beneath authDir.
func DefaultPath(authDir string) string {
	return filepath.Join(authDir, stateDirName, pluginDirName, FileName)
}

// IsPluginStatePath reports whether path has a ".plugin-state" component, i.e.
// it is a plugin-owned file that CPA listed as an auth file rather than a real
// credential. Such entries must never seed the auth-directory detection.
func IsPluginStatePath(path string) bool {
	path = strings.TrimSpace(path)
	normalized := strings.ReplaceAll(filepath.ToSlash(path), "\\", "/")
	for _, segment := range strings.Split(normalized, "/") {
		if segment == stateDirName {
			return true
		}
	}
	return false
}

// AuthDirectoryFromRoster returns the directory of the first roster entry that
// is a real on-disk auth file, or "" when the roster exposes none.
func AuthDirectoryFromRoster(roster []protocol.HostAuthFileEntry) string {
	for _, entry := range roster {
		path := strings.TrimSpace(entry.Path)
		if path == "" || IsPluginStatePath(path) {
			continue
		}
		return filepath.Dir(path)
	}
	return ""
}

// ListedAsCredential reports whether CPA would enumerate path as an auth file:
// a *.json file anywhere beneath authDir.
func ListedAsCredential(path, authDir string) bool {
	path = strings.TrimSpace(path)
	authDir = strings.TrimSpace(authDir)
	if path == "" || authDir == "" || !strings.HasSuffix(strings.ToLower(path), ".json") {
		return false
	}
	absPath, errPath := filepath.Abs(path)
	absDir, errDir := filepath.Abs(authDir)
	if errPath != nil || errDir != nil {
		return false
	}
	rel, err := filepath.Rel(absDir, absPath)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func ResolvePath(configured string, roster []protocol.HostAuthFileEntry) string {
	if configured = strings.TrimSpace(configured); configured != "" {
		if filepath.IsAbs(configured) {
			return configured
		}
		absolute, err := filepath.Abs(configured)
		if err == nil {
			return absolute
		}
		return configured
	}
	if authDir := AuthDirectoryFromRoster(roster); authDir != "" {
		return DefaultPath(authDir)
	}
	// A later roster may reveal the actual auth directory.
	return ""
}

// MigrateLegacy adopts state only at the default location discovered from
// real auth entries. The caller holds the writer lease. A true result means
// adoption committed even if cleanup subsequently failed.
func (s Store) MigrateLegacy(authDir string) (bool, error) {
	if authDir == "" || s.Path != DefaultPath(authDir) {
		return false, nil
	}
	if _, err := os.Lstat(s.Path); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("stat state file: %w", err)
	}

	data, files, err := scanLegacy(authDir)
	if err != nil || len(files) == 0 {
		return false, err
	}
	installed, err := s.write(data, true)
	if !installed && errors.Is(err, os.ErrExist) {
		return false, nil // load the destination that won the race
	}
	if err != nil {
		return installed, err
	}
	return true, removeLegacy(filepath.Dir(s.Path), files)
}

type legacyFile struct {
	path   string
	info   os.FileInfo
	digest [sha256.Size]byte
}

// Follow only the exact directory chain produced by the nesting bug. Never
// cross a link or treat an incomplete search as evidence of missing history.
func scanLegacy(dir string) (Data, []legacyFile, error) {
	var newest Data
	var newestTime time.Time
	var files []legacyFile
	for {
		for _, part := range []string{stateDirName, pluginDirName} {
			dir = filepath.Join(dir, part)
			info, err := os.Lstat(dir)
			if errors.Is(err, os.ErrNotExist) {
				return newest, files, nil
			}
			if err != nil {
				return Data{}, nil, fmt.Errorf("inspect legacy directory: %w", err)
			}
			if !info.IsDir() {
				return Data{}, nil, errors.New("unexpected legacy directory entry")
			}
		}
		path := filepath.Join(dir, LegacyFileName)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return Data{}, nil, fmt.Errorf("inspect legacy state: %w", err)
		}
		if !info.Mode().IsRegular() {
			return Data{}, nil, errors.New("legacy state is not a regular file")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return Data{}, nil, fmt.Errorf("read legacy state: %w", err)
		}
		data, err := decode(raw)
		if err != nil {
			return Data{}, nil, fmt.Errorf("legacy state: %w", err)
		}
		if len(files) == 0 || info.ModTime().After(newestTime) {
			newest, newestTime = data, info.ModTime()
		}
		files = append(files, legacyFile{path, info, sha256.Sum256(raw)})
	}
}

func removeLegacy(base string, files []legacyFile) error {
	for _, file := range files {
		info, err := os.Lstat(file.path)
		if err != nil {
			return err
		}
		if !os.SameFile(info, file.info) || info.Size() != file.info.Size() || !info.ModTime().Equal(file.info.ModTime()) {
			return errors.New("legacy file changed during migration")
		}
		// An in-place update can preserve the inode, size and timestamp.
		raw, err := os.ReadFile(file.path)
		if err != nil || sha256.Sum256(raw) != file.digest {
			return errors.New("legacy contents changed or unreadable during migration")
		}
		if err := os.Remove(file.path); err != nil {
			return fmt.Errorf("remove legacy state: %w", err)
		}
	}
	// Remove empty parents of the migrated copies, stopping at any sibling.
	for dir := filepath.Dir(files[len(files)-1].path); dir != base; dir = filepath.Dir(dir) {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			return err
		}
		if err := os.Remove(dir); err != nil {
			return err
		}
	}
	return nil
}

func PruneRemoved(data *Data, now time.Time, retention time.Duration) int {
	if data == nil || retention < 0 {
		return 0
	}
	pruned := 0
	for key, account := range data.Accounts {
		if account == nil || account.Health != health.Removed || account.RemovedAt.IsZero() {
			continue
		}
		if retention == 0 || !account.RemovedAt.Add(retention).After(now) {
			delete(data.Accounts, key)
			pruned++
		}
	}
	return pruned
}
