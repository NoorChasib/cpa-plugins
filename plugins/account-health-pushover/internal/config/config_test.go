package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseDefaults(t *testing.T) {
	cfg, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ScanInterval != time.Minute || cfg.StartupGrace != 30*time.Second || cfg.TransientConfirmAfter != 10*time.Minute || cfg.UnauthorizedConfirmAfter != time.Minute || cfg.UsageRecheckDelay != 10*time.Second {
		t.Fatalf("unexpected default durations: %+v", cfg)
	}
	if !cfg.NotifyRecovery || cfg.NotifyDisabled || cfg.NotifyRemoved {
		t.Fatalf("unexpected notification defaults: %+v", cfg)
	}
	if strings.Join(cfg.Providers, ",") != "claude,codex,xai" {
		t.Fatalf("providers = %v", cfg.Providers)
	}
	if !cfg.ProviderEnabled("xai") || cfg.ProviderEnabled("gemini") {
		t.Fatalf("provider enablement wrong: %v", cfg.Providers)
	}
	if cfg.DisplayTimezone != "UTC" || cfg.DisplayTimezoneWarning != "" {
		t.Fatalf("display timezone default = %q warning=%q", cfg.DisplayTimezone, cfg.DisplayTimezoneWarning)
	}
	if cfg.QuotaAlerts || cfg.QuotaPollInterval != 15*time.Minute || cfg.QuotaWarningPercent != 95 || cfg.QuotaExhaustedPercent != 100 || cfg.QuotaNotificationPriority != 0 || cfg.QuotaHTTPTimeout != 15*time.Second {
		t.Fatalf("unexpected quota defaults: %+v", cfg)
	}
}

func TestParseQuotaAlerts(t *testing.T) {
	cfg, err := Parse([]byte("quota-alerts: true\nquota-poll-interval: 5m\nquota-warning-percent: 90\nquota-exhausted-percent: 99.5\nquota-notification-priority: 1\nquota-http-timeout: 20s\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.QuotaAlerts || cfg.QuotaPollInterval != 5*time.Minute || cfg.QuotaWarningPercent != 90 || cfg.QuotaExhaustedPercent != 99.5 || cfg.QuotaNotificationPriority != 1 || cfg.QuotaHTTPTimeout != 20*time.Second {
		t.Fatalf("quota config not parsed: %+v", cfg)
	}
	for _, test := range []struct {
		name string
		raw  string
	}{
		{"poll too frequent", "quota-poll-interval: 30s"},
		{"warning above exhausted", "quota-warning-percent: 100\nquota-exhausted-percent: 99"},
		{"NaN warning", "quota-warning-percent: .nan"},
		{"NaN exhaustion", "quota-exhausted-percent: .nan"},
		{"zero exhausted", "quota-exhausted-percent: 0"},
		{"warning above 100", "quota-warning-percent: 101"},
		{"warning equals exhausted", "quota-warning-percent: 80\nquota-exhausted-percent: 80"},
		{"zero warning", "quota-warning-percent: 0"},
		{"exhausted above 100", "quota-exhausted-percent: 101"},
		{"emergency quota priority", "quota-notification-priority: 2"},
		{"zero quota timeout", "quota-http-timeout: 0s"},
		{"huge quota timeout", "quota-http-timeout: 5m"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := Parse([]byte(test.raw)); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestDisplayTimezone(t *testing.T) {
	cfg, err := Parse([]byte("display-timezone: America/Los_Angeles\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DisplayTimezone != "America/Los_Angeles" || cfg.DisplayTimezoneWarning != "" {
		t.Fatalf("zone=%q warning=%q", cfg.DisplayTimezone, cfg.DisplayTimezoneWarning)
	}
	instant := time.Date(2026, time.September, 2, 1, 25, 36, 0, time.UTC)
	if got := cfg.FormatDisplayTime(instant, "unknown"); got != "Tue Sep 1 2026 - 6:25:36 PM PDT" {
		t.Fatalf("formatted = %q", got)
	}
	if got := cfg.FormatDisplayTime(time.Time{}, "unknown"); got != "unknown" {
		t.Fatalf("zero formatted = %q", got)
	}
	local, err := Parse([]byte("display-timezone: local\n"))
	if err != nil || local.DisplayTimezone != "Local" || local.DisplayLocation() != time.Local {
		t.Fatalf("local zone = %+v err=%v", local.DisplayTimezone, err)
	}
	unknown, err := Parse([]byte("display-timezone: Mars/Olympus_Mons\n"))
	if err != nil {
		t.Fatalf("unknown zone must degrade, got error %v", err)
	}
	if unknown.DisplayTimezone != "UTC" || !strings.Contains(unknown.DisplayTimezoneWarning, "Mars/Olympus_Mons") {
		t.Fatalf("unknown zone = %q warning=%q", unknown.DisplayTimezone, unknown.DisplayTimezoneWarning)
	}
}

func TestParseCompleteConfig(t *testing.T) {
	raw := []byte(`enabled: true
priority: 20
providers: [Codex, claude, codex]
scan-interval: 2m
startup-grace: 5s
transient-confirm-after: 15m
unauthorized-confirm-after: 2m
usage-recheck-delay: 12s
notify-recovery: false
notify-disabled: true
notify-removed: true
reminder-interval: 0
notification-coalesce-window: 2s
removed-state-retention: 48h
failure-notification-priority: 0
recovery-notification-priority: -1
pushover-app-token-env: CUSTOM_APP
pushover-user-key-env: CUSTOM_USER
pushover-app-token-file: /run/secrets/app
pushover-user-key-file: /run/secrets/user
pushover-device: phone
management-url: https://cpa.example.test/management
state-file: /var/lib/cpa-plugin/state.json
pushover-http-timeout: 7s
max-concurrent-checks: 8
`)
	cfg, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cfg.Providers, ",") != "claude,codex" {
		t.Fatalf("normalized providers = %v", cfg.Providers)
	}
	if cfg.ScanInterval != 2*time.Minute || cfg.StartupGrace != 5*time.Second || cfg.HTTPTimeout != 7*time.Second || cfg.UnauthorizedConfirmAfter != 2*time.Minute || cfg.UsageRecheckDelay != 12*time.Second {
		t.Fatalf("durations not parsed: %+v", cfg)
	}
	if cfg.TransientConfirmAfter != 15*time.Minute || cfg.NotificationCoalesceWindow != 2*time.Second || cfg.RemovedStateRetention != 48*time.Hour {
		t.Fatalf("incorrect confirmation, coalescing or retention durations: %+v", cfg)
	}
	if cfg.PushoverAppTokenEnv != "CUSTOM_APP" || cfg.PushoverUserKeyEnv != "CUSTOM_USER" || cfg.PushoverAppTokenFile != "/run/secrets/app" || cfg.PushoverUserKeyFile != "/run/secrets/user" || cfg.PushoverDevice != "phone" {
		t.Fatal("incorrect Pushover overrides")
	}
	if !cfg.Enabled || cfg.ManagementURL != "https://cpa.example.test/management" || cfg.StateFile != "/var/lib/cpa-plugin/state.json" {
		t.Fatal("incorrect plugin overrides")
	}
	if cfg.NotifyRecovery || !cfg.NotifyDisabled || !cfg.NotifyRemoved || cfg.ReminderInterval != 0 {
		t.Fatalf("booleans/reminder not parsed: %+v", cfg)
	}
	if cfg.FailurePriority != 0 || cfg.RecoveryPriority != -1 || cfg.MaxConcurrentChecks != 8 {
		t.Fatalf("numeric config not parsed: %+v", cfg)
	}
}

func TestParseRejectsUnsafeOrInvalidValues(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
	}{
		{"unsupported provider", "providers: [gemini]"},
		{"non-numeric CPA priority", "priority: high"},
		{"invalid duration", "scan-interval: tomorrow"},
		{"zero scan", "scan-interval: 0s"},
		{"emergency priority", "failure-notification-priority: 2"},
		{"bad env name", "pushover-app-token-env: BAD-NAME"},
		{"embedded URL credentials", "management-url: https://user:pass@example.com"},
		{"too many workers", "max-concurrent-checks: 99"},
		{"negative workers", "max-concurrent-checks: -5"},
		{"zero usage recheck delay", "usage-recheck-delay: 0s"},
		{"too short usage recheck delay", "usage-recheck-delay: 999ms"},
		{"usage recheck exceeds scan", "scan-interval: 5s\nusage-recheck-delay: 6s"},
		{"zero unauthorized confirmation", "unauthorized-confirm-after: 0s"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := Parse([]byte(test.raw)); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestResolveCredentialsPrefersEnvironment(t *testing.T) {
	cfg := Default()
	temp := t.TempDir()
	cfg.PushoverAppTokenFile = filepath.Join(temp, "app")
	cfg.PushoverUserKeyFile = filepath.Join(temp, "user")
	if err := os.WriteFile(cfg.PushoverAppTokenFile, []byte(strings.Repeat("F", 30)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.PushoverUserKeyFile, []byte(strings.Repeat("G", 30)), 0o600); err != nil {
		t.Fatal(err)
	}
	envApp := strings.Repeat("A", 30)
	envUser := strings.Repeat("B", 30)
	credentials, status := cfg.ResolveCredentials(func(name string) string {
		if name == cfg.PushoverAppTokenEnv {
			return envApp
		}
		if name == cfg.PushoverUserKeyEnv {
			return envUser
		}
		return ""
	})
	if status.State != "configured" || credentials.AppToken != envApp || credentials.UserKey != envUser {
		t.Fatalf("unexpected resolution: credentials=%+v status=%+v", credentials, status)
	}
}

func TestResolveCredentialsMissingAndInvalidAreSanitized(t *testing.T) {
	cfg := Default()
	_, missing := cfg.ResolveCredentials(func(string) string { return "" })
	if missing.State != "missing" || strings.Contains(missing.Error, DefaultAppTokenEnv) {
		t.Fatalf("missing status leaked details: %+v", missing)
	}
	secret := "short-secret"
	_, invalid := cfg.ResolveCredentials(func(string) string { return secret })
	if invalid.State != "invalid" || strings.Contains(invalid.Error, secret) {
		t.Fatalf("invalid status leaked secret: %+v", invalid)
	}
}

func TestPositiveFractionalQuotaSettings(t *testing.T) {
	cfg, err := Parse([]byte("quota-warning-percent: 0.25\nquota-exhausted-percent: 0.5\nquota-http-timeout: 500ms"))
	if err != nil || cfg.QuotaWarningPercent != 0.25 || cfg.QuotaExhaustedPercent != 0.5 || cfg.QuotaHTTPTimeout != 500*time.Millisecond {
		t.Fatalf("positive fractions rejected: %v", err)
	}
	for _, key := range []string{"quota-warning-percent", "quota-exhausted-percent", "quota-http-timeout"} {
		_, err := Parse([]byte(key + ": 0"))
		if err == nil || !strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "greater than 0") {
			t.Errorf("%s misleading lower bound: %v", key, err)
		}
	}
	if _, err := Parse([]byte("quota-exhausted-percent: 100\nquota-http-timeout: 1m")); err != nil {
		t.Fatal(err)
	}
}

func TestDurationParseOrderAndExplicitZero(t *testing.T) {
	keys := []string{"scan-interval", "startup-grace", "transient-confirm-after", "unauthorized-confirm-after", "usage-recheck-delay", "reminder-interval", "notification-coalesce-window", "removed-state-retention", "pushover-http-timeout", "quota-poll-interval", "quota-http-timeout"}
	for i, key := range keys {
		raw := ""
		for _, bad := range keys[i:] {
			raw += bad + ": invalid\n"
		}
		if _, err := Parse([]byte(raw)); err == nil || !strings.HasPrefix(err.Error(), key+":") {
			t.Errorf("want first error for %q, got %v", key, err)
		}
	}
	cfg, err := Parse([]byte("startup-grace: 0\nreminder-interval: 0\nnotification-coalesce-window: 0\nremoved-state-retention: 0\n"))
	if err != nil || cfg.StartupGrace != 0 || cfg.ReminderInterval != 0 || cfg.NotificationCoalesceWindow != 0 || cfg.RemovedStateRetention != 0 || cfg.ScanInterval != time.Minute {
		t.Fatalf("zero or omitted durations changed: %+v err=%v", cfg, err)
	}
}
