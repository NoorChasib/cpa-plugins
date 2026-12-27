package monitor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/health"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/notifier"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/quota"
	"github.com/NoorChasib/cpa-plugins/plugins/account-health-pushover/internal/state"
	quotaclient "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// QuotaHost is the optional host surface required for weekly-quota polling.
// It is a separate interface so hosts (and test fakes) that only support
// health monitoring keep working; quota alerts are then reported as
// unavailable rather than failing the plugin.
type QuotaHost interface {
	// GetAuth returns the raw physical credential JSON. The document contains
	// OAuth tokens. Standalone polling passes it straight to quota.Fetch for
	// temporary decoding and selection of authentication and routing fields.
	GetAuth(context.Context, string) ([]byte, error)
	HTTPDo(context.Context, protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error)
}

const (
	quotaWarningKind   = string(state.QuotaWarningSuppression)
	quotaExhaustedKind = string(state.QuotaExhaustedSuppression)
	quotaHostWarning   = "quota-alerts is enabled but the host does not expose host.auth.get/host.http.do; weekly quota polling is disabled"
	quotaCacheMaxAge   = 30 * time.Minute
	// Persisted in Quota.LastError until a new observation is accepted.
	quotaCacheWaiting = "waiting for a fresh quota cache observation after account change"
)

// A source binds one reconciled roster entry to the runtime account. The
// roster may supply a label or file name while get_runtime adds an email.
// Replace the binding on a move so even a move back invalidates old reads.
type quotaSource struct {
	account             *state.Account
	rosterID, runtimeID string
	after               time.Time
}

func (s *quotaSource) matchesRoster(entry protocol.HostAuthFileEntry) bool {
	if health.IdentityFingerprint(entry) != s.rosterID {
		return false
	}
	if s.rosterID == s.runtimeID {
		return true
	}
	// Only a stronger runtime identifier explains a mismatch. Two distinct
	// emails, labels or file names still conflict even on a successful scan.
	if strings.TrimSpace(entry.Email) != "" {
		return false
	}
	return strings.HasPrefix(s.runtimeID, entry.Provider+"|email|") ||
		(strings.TrimSpace(entry.Label) == "" && strings.HasPrefix(s.runtimeID, entry.Provider+"|label|"))
}

// Capture loaded identities before the first scan can move their rows.
func (m *Monitor) initQuotaSourcesLocked() {
	if !m.cfg.QuotaAlerts || m.quotaHost == nil {
		return
	}
	m.quotaSources = make(map[string]*quotaSource, len(m.data.Accounts))
	// The saved roster has no rows for indices vacated by a move. Keep
	// the original save time fixed, even as new scans save newer state.
	if m.cfg.QuotaCachePath != "" && len(m.data.Accounts) != 0 {
		m.quotaSavedAt = m.data.UpdatedAt
		if now := m.now().UTC(); m.quotaSavedAt.After(now) || m.quotaSavedAt.IsZero() {
			m.quotaSavedAt = now
		}
	}
	for key, account := range m.data.Accounts {
		if account == nil {
			continue
		}
		if account.Health == health.Removed {
			m.quotaSources[key] = &quotaSource{after: account.RemovedAt}
			continue
		}
		source := &quotaSource{account: account, runtimeID: account.Identity, rosterID: account.Identity}
		// The last state save includes moves made on roster evidence alone,
		// when a failed runtime read left LastObservedAt at the old index.
		if account.Quota.LastError == quotaCacheWaiting {
			source.after = m.quotaSavedAt
		}
		m.quotaSources[key] = source
	}
}

func (m *Monitor) reconcileQuotaSourcesLocked(candidates []protocol.HostAuthFileEntry, runtimeIdentities map[string]string, now time.Time) {
	if m.quotaSources == nil {
		return
	}
	// A snapshot identifies the provider and index only. Invalidate both
	// ends of a move and remember vacant indices until old readings expire.
	for key, prior := range m.quotaSources {
		if prior.account == nil {
			// A retained Removed row is still evidence of prior ownership.
			if m.data.Accounts[key] == nil && now.Sub(prior.after) > quotaCacheMaxAge {
				delete(m.quotaSources, key)
			}
			continue
		}
		if m.data.Accounts[key] == prior.account && prior.account.Health != health.Removed {
			continue
		}
		m.quotaSources[key] = &quotaSource{after: now}
		if prior.account.AccountKey != key && m.cfg.QuotaCachePath != "" {
			// Correlation can already have moved this account even if
			// get_runtime failed. Mark the account here and bind its new
			// index only after all expired slots have been removed.
			prior.account.Quota.LastError = quotaCacheWaiting
		}
	}
	for _, entry := range candidates {
		key := health.AccountKey(entry.Provider, entry.AuthIndex)
		account := m.data.Accounts[key]
		id, ok := runtimeIdentities[key]
		if account == nil || !ok || id != account.Identity || account.Health == health.Removed {
			continue
		}
		source := quotaSource{account: account, runtimeID: id, rosterID: health.IdentityFingerprint(entry)}
		if prior := m.quotaSources[key]; prior != nil {
			if prior.account == account && prior.runtimeID == id && prior.rosterID == source.rosterID {
				continue
			}
			source.after = prior.after
			if prior.account != account || prior.runtimeID != id {
				source.after = now
				if m.cfg.QuotaCachePath != "" {
					account.Quota.LastError = quotaCacheWaiting
				}
			}
		} else if account.Quota.LastError == quotaCacheWaiting {
			// A move onto an empty or expired slot is still a move.
			source.after = now
		} else if !m.quotaSavedAt.IsZero() && now.Sub(m.quotaSavedAt) <= quotaCacheMaxAge {
			// A newly seen index may have been vacated before restart.
			// A reading newer than the save is eligible immediately.
			source.after = m.quotaSavedAt
			account.Quota.LastError = quotaCacheWaiting
		}
		m.quotaSources[key] = &source
	}
}

func (m *Monitor) quotaSourceLocked(key string) *quotaSource {
	source := m.quotaSources[key]
	if source == nil || source.account == nil || source.account != m.data.Accounts[key] ||
		source.account.Health == health.Removed || source.runtimeID != source.account.Identity {
		return nil
	}
	return source
}

// QuotaStatus is the account-level quota view in status JSON.
type QuotaStatus struct {
	Percent         *float64  `json:"percent,omitempty"`
	ResetAt         time.Time `json:"reset_at,omitempty"`
	ObservedAt      time.Time `json:"observed_at,omitempty"`
	LastPollAt      time.Time `json:"last_poll_at,omitempty"`
	LastError       string    `json:"last_error,omitempty"`
	WarningSentAt   time.Time `json:"warning_sent_at,omitempty"`
	ExhaustedSentAt time.Time `json:"exhausted_sent_at,omitempty"`
}

func quotaStatusOf(account *state.Account) *QuotaStatus {
	q := account.Quota
	if q.ObservedAt.IsZero() && q.LastPollAt.IsZero() {
		return nil
	}
	status := &QuotaStatus{
		ResetAt:         q.ResetAt,
		ObservedAt:      q.ObservedAt,
		LastPollAt:      q.LastPollAt,
		LastError:       q.LastError,
		WarningSentAt:   q.WarningSentAt,
		ExhaustedSentAt: q.ExhaustedSentAt,
	}
	if !q.ObservedAt.IsZero() {
		percent := q.Percent
		status.Percent = &percent
	}
	return status
}

// quotaLoop polls provider usage endpoints on the configured interval. It
// starts after the startup attempt or an earlier successful manual check.
// PollQuota skips missing rows and can pick them up on subsequent polls.
func (m *Monitor) quotaLoop() {
	defer m.loopWG.Done()
	select {
	case <-m.ctx.Done():
		return
	case <-m.baselined:
	}
	// Publish the schedule before the first poll so a snapshot taken during
	// the startup read already shows when the next one is due.
	m.setNextQuotaPoll(m.now().Add(m.cfg.QuotaPollInterval))
	_ = m.PollQuota(m.ctx, "startup")
	ticker := time.NewTicker(m.cfg.QuotaPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			_ = m.PollQuota(m.ctx, "periodic")
			m.setNextQuotaPoll(m.now().Add(m.cfg.QuotaPollInterval))
		case <-m.quotaSignals:
			_ = m.PollQuota(m.ctx, "management")
		}
	}
}

// RequestQuotaPoll asks the quota loop to poll soon without blocking the
// caller. It is a no-op when quota alerts are disabled.
func (m *Monitor) RequestQuotaPoll() {
	if m.quotaHost == nil || !m.cfg.QuotaAlerts {
		return
	}
	select {
	case m.quotaSignals <- struct{}{}:
	default:
	}
}

func (m *Monitor) setNextQuotaPoll(next time.Time) {
	m.stateMu.Lock()
	if !m.retiring.Load() && !m.retired {
		m.status.NextQuotaPoll = next.UTC()
	}
	m.stateMu.Unlock()
}

// PollQuota reads every supported account's weekly window once and applies
// threshold latches. Provider errors are recorded per account and never abort
// the pass; a roster failure is recorded on the status snapshot.
func (m *Monitor) PollQuota(ctx context.Context, trigger string) error {
	if m.quotaHost == nil || !m.cfg.QuotaAlerts {
		return nil
	}
	if !m.beginOperation() {
		return ErrStopping
	}
	defer m.operations.Done()
	if m.isRetired() {
		return ErrStopping
	}
	now := m.now().UTC()
	roster, err := m.host.ListAuth(ctx)
	if err != nil {
		if m.isRetired() {
			return ErrStopping
		}
		m.recordQuotaPollFailure(now, "host.auth.list failed; previous quota state was retained")
		return err
	}
	candidates := health.Discover(roster, m.cfg)

	// The same auth index can be reused while a provider call is in flight.
	// Bind both successful and failed reads to the row selected under lock.
	type result struct {
		entry       protocol.HostAuthFileEntry
		source      *quotaSource
		observation quota.Observation
		err         error
	}
	m.stateMu.RLock()
	if !m.stateLoaded {
		m.stateMu.RUnlock()
		return nil
	}
	items := make([]result, 0, len(candidates))
	for _, candidate := range candidates {
		if !quota.Supported(candidate.Provider) {
			continue
		}
		key := health.AccountKey(candidate.Provider, candidate.AuthIndex)
		source := m.quotaSourceLocked(key)
		if source == nil || !source.matchesRoster(candidate) {
			continue
		}
		items = append(items, result{entry: candidate, source: source})
	}
	m.stateMu.RUnlock()

	// Filtering preserves discovery order. Each worker fills only its own
	// result, so completion order cannot reorder account updates.
	fetch := m.quotaReader()
	semaphore := make(chan struct{}, m.cfg.MaxConcurrentChecks)
	var wg sync.WaitGroup
	for i := range items {
		wg.Add(1)
		go func() {
			defer wg.Done()
			target := &items[i]
			select {
			case semaphore <- struct{}{}:
			case <-ctx.Done():
				target.err = ctx.Err()
				return
			}
			defer func() { <-semaphore }()
			target.observation, target.err = fetch(ctx, target.entry, now)
		}()
	}
	wg.Wait()
	if m.isRetired() {
		return ErrStopping
	}

	m.stateMu.Lock()
	if m.retiring.Load() || m.retired {
		m.stateMu.Unlock()
		return ErrStopping
	}
	failed := 0
	for _, item := range items {
		key := health.AccountKey(item.entry.Provider, item.entry.AuthIndex)
		if m.quotaSourceLocked(key) != item.source {
			continue
		}
		account := item.source.account
		account.Quota.LastPollAt = now
		if m.cfg.QuotaCachePath != "" {
			if account.Quota.LastError == quotaCacheWaiting && (item.source.after.IsZero() || !item.observation.ObservedAt.After(item.source.after)) {
				failed++
				continue
			}
			// A restored snapshot must not rewind an accepted reading.
			if item.err == nil && item.observation.ObservedAt.Before(account.Quota.ObservedAt) {
				item.err = quotaclient.ErrUnavailable
			}
		}
		if item.err != nil {
			failed++
			account.Quota.LastError = sanitizeQuotaError(item.err)
			continue
		}
		account.Quota.LastError = ""
		m.applyQuotaLocked(account, item.observation, now)
	}
	persistErr := m.persistLocked()
	m.status.LastQuotaPoll = now
	m.status.Accounts = accountStatuses(m.data, m.cfg.ReminderInterval)
	if failed > 0 {
		m.status.LastQuotaPollError = fmt.Sprintf("%d of %d usage reads failed; see account rows", failed, len(items))
	} else {
		m.status.LastQuotaPollError = ""
	}
	m.stateMu.Unlock()
	if persistErr != nil {
		m.host.Log(ctx, "warn", "account-health quota state persistence failed", map[string]any{"trigger": safeField(trigger)})
	}
	if failed > 0 {
		m.host.Log(ctx, "warn", "one or more weekly quota reads failed", map[string]any{"trigger": safeField(trigger), "failed": failed})
	}
	return persistErr
}

// quotaReader is scoped to one poll. Cache-only workers share one snapshot
// (or one read error). An empty poll does no disk I/O, and the next poll
// reopens the file even if the previous load failed.
func (m *Monitor) quotaReader() func(context.Context, protocol.HostAuthFileEntry, time.Time) (quota.Observation, error) {
	path := m.cfg.QuotaCachePath
	if path == "" {
		return m.fetchProviderQuota
	}
	// A reading can be published or expire while listing accounts or
	// loading the file. Publish the check time with the snapshot so every
	// worker uses the same instant, independent of the poll start time.
	var readAt time.Time
	load := sync.OnceValues(func() (quotaclient.Snapshot, error) {
		snapshot, err := quotaclient.Load(path)
		readAt = m.now().UTC()
		return snapshot, err
	})
	return func(_ context.Context, entry protocol.HostAuthFileEntry, _ time.Time) (quota.Observation, error) {
		snapshot, err := load()
		if err != nil {
			return quota.Observation{}, err
		}
		cached, err := snapshot.Fresh(entry.Provider, entry.AuthIndex, readAt, quotaCacheMaxAge)
		if err != nil {
			return quota.Observation{}, err
		}
		return quota.Observation{Provider: cached.Provider, Percent: cached.Percent, ResetAt: cached.ResetAt, ObservedAt: cached.ObservedAt}, nil
	}
}

// fetchProviderQuota reads one account's usage window, bounding the wait on
// the synchronous host callbacks with the configured timeout. A callback that
// outlives the timeout keeps its native admission and drains at shutdown.
func (m *Monitor) fetchProviderQuota(ctx context.Context, entry protocol.HostAuthFileEntry, now time.Time) (quota.Observation, error) {
	timeoutCtx, cancel := context.WithTimeout(ctx, m.cfg.QuotaHTTPTimeout)
	defer cancel()
	type outcome struct {
		observation quota.Observation
		err         error
	}
	done := make(chan outcome, 1)
	go func() {
		raw, err := m.quotaHost.GetAuth(timeoutCtx, entry.AuthIndex)
		if err != nil {
			done <- outcome{err: err}
			return
		}
		observation, err := quota.Fetch(timeoutCtx, m.quotaHost, entry.Provider, raw, now)
		done <- outcome{observation: observation, err: err}
	}()
	select {
	case result := <-done:
		return result.observation, result.err
	case <-timeoutCtx.Done():
		return quota.Observation{}, timeoutCtx.Err()
	}
}

// applyQuotaLocked records an observation and enqueues threshold
// notifications. Caller holds stateMu.
func (m *Monitor) applyQuotaLocked(account *state.Account, observation quota.Observation, now time.Time) {
	q := &account.Quota
	windowKey := quotaWindowKey(observation)
	previousPercent := q.Percent
	hadObservation := !q.ObservedAt.IsZero()
	q.Percent = observation.Percent
	q.ResetAt = observation.ResetAt
	q.ObservedAt = observation.ObservedAt

	// A reset change or a drop below warning after reaching the threshold
	// rearms both alerts, even if the reset instant stayed the same.
	newWindow := q.WindowKey != windowKey
	if !newWindow && hadObservation && observation.Percent < m.cfg.QuotaWarningPercent && previousPercent >= m.cfg.QuotaWarningPercent {
		newWindow = true
	}
	if newWindow {
		q.Rearm(windowKey)
	}

	switch {
	case observation.Percent >= m.cfg.QuotaExhaustedPercent:
		if q.ExhaustedSentAt.IsZero() && due(q.ExhaustedAttemptAt, notificationRetryAfter, now) {
			if m.enqueueQuotaLocked(account, quotaExhaustedKind, now) {
				q.ExhaustedAttemptAt = now
			}
		}
	case observation.Percent >= m.cfg.QuotaWarningPercent:
		if q.WarningSentAt.IsZero() && q.ExhaustedSentAt.IsZero() && due(q.WarningAttemptAt, notificationRetryAfter, now) {
			if m.enqueueQuotaLocked(account, quotaWarningKind, now) {
				q.WarningAttemptAt = now
			}
		}
	}
}

func quotaWindowKey(observation quota.Observation) string {
	if observation.ResetAt.IsZero() {
		return ""
	}
	return observation.ResetAt.UTC().Format(time.RFC3339)
}

func (m *Monitor) enqueueQuotaLocked(account *state.Account, kind string, now time.Time) bool {
	if m.retiring.Load() || m.retired {
		return false
	}
	expired := account.Quota.WatchWindow()
	abandon := m.deliveryAbandon(account, kind, 0, now)
	job := notifier.Job{
		Message: m.quotaMessage(account, kind),
		Abandon: func() {
			if !expired() && abandon != nil {
				abandon()
			}
		},
		Valid: func() bool {
			m.stateMu.RLock()
			defer m.stateMu.RUnlock()
			if expired() || !m.quotaAttemptCurrentLocked(account, kind, now) {
				return false
			}
			if kind == quotaExhaustedKind {
				return account.Quota.ExhaustedSentAt.IsZero()
			}
			return account.Quota.WarningSentAt.IsZero() && account.Quota.ExhaustedSentAt.IsZero()
		},
		Callback: m.quotaDeliveryCallback(account, kind, now, expired),
	}
	if !m.dispatcher.Enqueue(job) {
		m.data.LastNotificationErr = "notification queue is unavailable"
		return false
	}
	return true
}

// Rearming clears both attempts. A previously queued or in-flight message
// must not deliver or latch the rearmed window, even with the same reset.
func (m *Monitor) quotaAttemptCurrentLocked(account *state.Account, kind string, at time.Time) bool {
	if !m.accountCurrentLocked(account) || account.Health == health.Removed {
		return false
	}
	if kind == quotaExhaustedKind {
		return account.Quota.ExhaustedAttemptAt.Equal(at)
	}
	return account.Quota.WarningAttemptAt.Equal(at)
}

func (m *Monitor) quotaDeliveryCallback(account *state.Account, kind string, attemptAt time.Time, expired func() bool) func(notifier.DeliveryResult) {
	return func(result notifier.DeliveryResult) {
		m.stateMu.Lock()
		defer m.stateMu.Unlock()
		if m.retiring.Load() || m.retired {
			return
		}
		current := !expired() && m.quotaAttemptCurrentLocked(account, kind, attemptAt)
		q := &account.Quota
		switch {
		case result.Unattempted:
			if current {
				if kind == quotaExhaustedKind {
					q.ExhaustedAttemptAt = time.Time{}
				} else {
					q.WarningAttemptAt = time.Time{}
				}
				m.rollbackPending.Store(true)
			}
			return
		case result.Accepted:
			m.data.LastSuccessfulSend = result.At
			m.data.LastNotificationErr = ""
			if current {
				if kind == quotaExhaustedKind {
					q.ExhaustedSentAt = result.At
				} else {
					q.WarningSentAt = result.At
				}
			}
		default:
			m.data.LastNotificationErr = result.Error
		}
		_ = m.persistLocked()
		m.status.Accounts = accountStatuses(m.data, m.cfg.ReminderInterval)
	}
}

func (m *Monitor) quotaMessage(account *state.Account, kind string) notifier.Message {
	provider := titleProvider(account.Provider)
	percent := account.Quota.Percent
	remaining := 100 - percent
	reset := m.formatTime(account.Quota.ResetAt)
	var title, body string
	if kind == quotaExhaustedKind {
		title = fmt.Sprintf("CLIProxyAPI: %s weekly limit reached", provider)
		body = fmt.Sprintf("%s has used %s of its weekly limit.\nResets: %s\nOther healthy accounts will continue routing if available.", account.Label, formatPercent(percent), reset)
	} else {
		title = fmt.Sprintf("CLIProxyAPI: %s weekly limit almost used", provider)
		body = fmt.Sprintf("%s has used %s of its weekly limit (%s remaining).\nResets: %s", account.Label, formatPercent(percent), formatPercent(remaining), reset)
	}
	if m.cfg.ManagementURL != "" {
		body += "\nManagement: " + m.cfg.ManagementURL
	}
	return notifier.Message{
		Kind:     kind,
		Title:    title,
		Body:     body,
		Priority: m.cfg.QuotaNotificationPriority,
		Provider: provider,
		Label:    account.Label,
		Reason:   kind,
	}
}

func formatPercent(value float64) string {
	if value == float64(int64(value)) {
		return fmt.Sprintf("%d%%", int64(value))
	}
	return fmt.Sprintf("%.1f%%", value)
}

func (m *Monitor) recordQuotaPollFailure(now time.Time, message string) {
	m.stateMu.Lock()
	if !m.retiring.Load() && !m.retired {
		m.status.LastQuotaPoll = now
		m.status.LastQuotaPollError = message
	}
	m.stateMu.Unlock()
}

// sanitizeQuotaError converts provider, transport and host errors to safe
// status text without exposing upstream bodies or filesystem details.
func sanitizeQuotaError(err error) string {
	var statusErr quota.HTTPStatusError
	switch {
	case errors.As(err, &statusErr):
		switch {
		case statusErr.StatusCode == 401 || statusErr.StatusCode == 403:
			return fmt.Sprintf("usage endpoint rejected the credential (HTTP %d)", statusErr.StatusCode)
		case statusErr.StatusCode == 429:
			return "usage endpoint rate limited the poll (HTTP 429)"
		case statusErr.StatusCode >= 500:
			return fmt.Sprintf("usage endpoint unavailable (HTTP %d)", statusErr.StatusCode)
		default:
			return statusErr.Error()
		}
	case errors.Is(err, context.DeadlineExceeded):
		return "usage request timed out"
	case errors.Is(err, context.Canceled), errors.Is(err, ErrStopping):
		return "usage request cancelled"
	case errors.Is(err, quota.ErrUnsupportedProvider), errors.Is(err, quota.ErrNoAccessToken), errors.Is(err, quota.ErrNoAccountID), errors.Is(err, quota.ErrInvalidResponse), errors.Is(err, quota.ErrNoWeeklyWindow):
		return err.Error()
	}
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "host.auth.get"):
		return "host.auth.get failed"
	case strings.Contains(text, "host.http.do"):
		return "host.http.do failed"
	case strings.Contains(text, "shutting down"):
		return "usage request cancelled"
	}
	return "usage request failed"
}
