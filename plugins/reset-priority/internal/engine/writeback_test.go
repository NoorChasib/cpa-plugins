package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/reset-priority/internal/hostapi"
	"github.com/NoorChasib/cpa-plugins/plugins/reset-priority/internal/providers"
)

// richDoc builds an auth JSON doc with many unrelated fields, including
// nested structures, that must survive priority writes untouched.
func richDoc(name string) map[string]any {
	return map[string]any{
		"type":          "claude",
		"access_token":  token(name),
		"refresh_token": "refresh-" + token(name),
		"email":         name + "@example.com",
		"expired":       "2026-09-08T00:00:00Z",
		"priority":      "250", // string form: host parses trimmed decimals
		"custom_note":   "do not touch",
		"nested":        map[string]any{"keep": []any{1, 2, 3}, "flag": true, "note": "A & B"},
		"account_uuid":  "uuid-" + name,
	}
}

// The listed priority is independent of the physical JSON. In particular,
// an omitted list value is ambiguous even when the file already matches.
func (env *testEnv) setWritebackDoc(doc map[string]any, listed int) {
	env.host.setEntry(hostapi.AuthEntry{
		AuthIndex: "idx-a",
		Name:      "a.json",
		Provider:  "claude",
		Status:    "active",
		Source:    "file",
		Path:      "/auth/a.json",
		Priority:  listed,
	}, doc)
	env.claude.setReset(token("a"), day(1))
}

func TestWritebackMutatesOnlyPriority(t *testing.T) {
	env := newTestEnv(t, defaultConfig())
	original := richDoc("a")
	env.setWritebackDoc(original, 250)
	// Start from a physical representation that differs from json.Marshal's
	// compact, HTML-escaped output. The contract is decoded value equality.
	var physical bytes.Buffer
	encoder := json.NewEncoder(&physical)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(original); err != nil {
		t.Fatal(err)
	}
	env.host.docs["idx-a"] = physical.Bytes()
	env.reconcile()

	saves := env.host.savesFor("a.json")
	if len(saves) != 1 {
		t.Fatalf("saves = %d, want 1", len(saves))
	}
	saved := saves[0].Doc
	var priority int
	if err := json.Unmarshal(saved["priority"], &priority); err != nil || priority != 100 {
		t.Errorf("saved priority = %s, want 100", saved["priority"])
	}
	for key, wantVal := range original {
		if key == "priority" {
			continue
		}
		var gotVal any
		if err := json.Unmarshal(saved[key], &gotVal); err != nil {
			t.Fatalf("saved doc missing field %q", key)
		}
		var wantNorm any
		wantRaw, err := json.Marshal(wantVal)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(wantRaw, &wantNorm); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(gotVal, wantNorm) {
			t.Errorf("field %q changed: got %v, want %v", key, gotVal, wantNorm)
		}
	}
	if len(saved) != len(original) {
		t.Errorf("saved doc has %d fields, want %d", len(saved), len(original))
	}
}

func TestWritebackReplacesNullWithNumericSentinelOnce(t *testing.T) {
	env := newTestEnv(t, defaultConfig())
	doc := richDoc("a")
	doc["priority"] = nil
	env.host.setEntry(hostapi.AuthEntry{
		AuthIndex: "idx-a", Name: "a.json", Provider: "claude", Disabled: true,
		Source: "file", Path: "/auth/a.json",
	}, doc)
	env.reconcile()
	env.reconcile()
	saves := env.host.savesFor("a.json")
	if len(saves) != 1 || string(saves[0].Doc["priority"]) != "0" {
		t.Fatalf("expected one numeric zero save for null, got %d saves", len(saves))
	}
}

func TestWritebackComparesLargeIntegersExactly(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("priorities above 2^53 require a 64-bit int")
	}
	lower := int64(1) << 53
	for _, tc := range []struct {
		name          string
		listed, floor int64
		saves         int
	}{
		{"rounded list", lower, lower + 1, 0},
		{"omitted list", 0, lower, 1},
		{"rounded match", lower, lower, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaultConfig()
			cfg.PriorityFloor = int(tc.floor)
			env := newTestEnv(t, cfg)
			doc := richDoc("a")
			doc["priority"] = lower + 1
			env.setWritebackDoc(doc, int(tc.listed))
			env.reconcile()
			env.reconcile()
			if n := env.host.saveCount(); n != tc.saves {
				t.Errorf("saves = %d, want %d", n, tc.saves)
			}
			var got map[string]json.RawMessage
			if err := json.Unmarshal(env.host.docs["idx-a"], &got); err != nil {
				t.Fatal(err)
			}
			if raw := string(got["priority"]); raw != strconv.Itoa(cfg.PriorityFloor) {
				t.Errorf("physical priority = %s, want %d", raw, cfg.PriorityFloor)
			}
		})
	}
}

func TestPriorityNumberCompatibility(t *testing.T) {
	for _, raw := range []string{"100", "100.0", "1e2", "100.9", `" 100 "`} {
		if got, ok := parsePriorityRaw(json.RawMessage(raw)); !ok || got != 100 {
			t.Errorf("parsePriorityRaw(%s) = %d, %t, want 100, true", raw, got, ok)
		}
	}
	for _, raw := range []string{"", "null", " true ", "[]", "{}", `"bad"`} {
		if _, ok := parsePriorityRaw(json.RawMessage(raw)); ok {
			t.Errorf("accepted invalid priority %q", raw)
		}
	}
}

func TestWritebackNoWriteWhenPriorityAlreadyMatches(t *testing.T) {
	env := newTestEnv(t, defaultConfig())
	doc := richDoc("a")
	doc["priority"] = 100
	env.setWritebackDoc(doc, 100)
	env.reconcile()
	if got := env.host.saveCount(); got != 0 {
		t.Errorf("saves = %d, want 0 (priority already matches)", got)
	}

	// Repeated reconciliations stay write-free.
	env.clk.Advance(time.Hour)
	if got := env.host.saveCount(); got != 0 {
		t.Errorf("saves after hourly reconcile = %d, want 0", got)
	}
}

func TestWritebackAmbiguousListPriorityVerifiedByGetWithoutSave(t *testing.T) {
	// The list value is ambiguous (omitempty zero) but the latest physical
	// JSON already matches the target: a read happens, no save.
	env := newTestEnv(t, defaultConfig())
	doc := richDoc("a")
	doc["priority"] = 100
	env.setWritebackDoc(doc, 0)
	env.reconcile()
	assertPhysicalMatchVerified(t, env)
	if got := env.host.saveCount(); got != 0 {
		t.Errorf("saves = %d, want 0 (latest physical value already matches)", got)
	}
}

func assertPhysicalMatchVerified(t *testing.T, env *testEnv) {
	t.Helper()
	if got := env.host.getCalls; !slices.Equal(got, []string{"idx-a", "idx-a", "idx-a"}) {
		t.Fatalf("reads = %v, want validation, credential and physical verification", got)
	}
	row, ok := env.statusRow("a")
	if !ok || row.CurrentPriority == nil || *row.CurrentPriority != 100 || row.WriteError != "" {
		t.Fatalf("physical match was not verified in status: %+v", row)
	}
}

func TestWritebackReReadsLatestAndPreservesConcurrentChanges(t *testing.T) {
	// A concurrent token refresh lands between discovery and the write; the
	// saved document must carry the refreshed value (read latest, mutate
	// only priority).
	env := newTestEnv(t, defaultConfig())
	env.addAccount("claude", "a", day(1))
	reads := 0
	env.host.beforeGet = func(authIndex string) {
		if authIndex != "idx-a" {
			return
		}
		reads++
		if reads != 3 {
			return
		}
		env.host.mu.Lock()
		defer env.host.mu.Unlock()
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(env.host.docs[authIndex], &doc); err != nil {
			t.Fatal(err)
		}
		doc["refresh_token"] = json.RawMessage(`"rotated-by-concurrent-refresh"`)
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		env.host.docs[authIndex] = raw
	}
	env.reconcile()
	if reads != 3 || env.claude.callCount(token("a")) != 1 {
		t.Fatalf("expected rotation at the read after quota acquisition, got %d reads", reads)
	}

	saves := env.host.savesFor("a.json")
	if len(saves) == 0 {
		t.Fatalf("no save recorded")
	}
	last := saves[len(saves)-1].Doc
	var refresh string
	if err := json.Unmarshal(last["refresh_token"], &refresh); err != nil || refresh != "rotated-by-concurrent-refresh" {
		t.Errorf("saved refresh_token = %s, want the concurrently rotated value", last["refresh_token"])
	}
	var priority int
	if err := json.Unmarshal(last["priority"], &priority); err != nil || priority != 100 {
		t.Errorf("saved priority = %s, want 100", last["priority"])
	}
}

func TestWritebackRefusesDocumentReplacedWithNonOAuthAuth(t *testing.T) {
	env := newTestEnv(t, defaultConfig())
	env.addAccount("claude", "a", day(1))
	getCalls := 0
	env.host.beforeGet = func(authIndex string) {
		if authIndex != "idx-a" {
			return
		}
		getCalls++
		if getCalls != 3 { // validation, provider fetch, then read-before-write
			return
		}
		env.host.mu.Lock()
		defer env.host.mu.Unlock()
		raw, _ := json.Marshal(map[string]any{
			"type":        "claude",
			"api_key":     "<API_KEY_PLACEHOLDER>",
			"custom_note": "replacement must not be mutated",
		})
		env.host.docs[authIndex] = raw
	}

	env.reconcile()
	if got := env.host.saveCount(); got != 0 {
		t.Fatalf("non-OAuth replacement was saved %d times, want 0", got)
	}
	row, _ := env.statusRow("a")
	if !strings.Contains(row.WriteError, "OAuth credential shape") {
		t.Fatalf("write refusal was not surfaced: %q", row.WriteError)
	}
	if _, ok := env.host.docPriority(t, "idx-a"); ok {
		t.Fatalf("non-OAuth replacement unexpectedly gained a priority field")
	}
}

func TestWritebackOneFailedSaveDoesNotAbortOthers(t *testing.T) {
	env := newTestEnv(t, defaultConfig())
	env.addAccount("claude", "a", day(1))
	env.addAccount("claude", "b", day(2))
	env.addAccount("claude", "c", day(3))
	env.host.saveErr["b.json"] = errFake("disk full")
	env.reconcile()

	// a and c were written despite b's failure.
	env.assertPhysical(map[string]int{"a": 300, "c": 100})
	row, _ := env.statusRow("b")
	if row.WriteError == "" {
		t.Errorf("failed save not surfaced in status for b")
	}

	// The failure clears and the write is retried on the next pass.
	delete(env.host.saveErr, "b.json")
	env.clk.Advance(time.Hour)
	env.assertPhysical(map[string]int{"a": 300, "b": 200, "c": 100})
}

func TestDiscoverySkipsNewUnreadableAuth(t *testing.T) {
	env := newTestEnv(t, defaultConfig())
	env.addAccount("claude", "a", day(1))
	env.addAccount("claude", "b", day(2))
	env.host.getErr["idx-a"] = errFake("auth not found")
	env.reconcile()

	// a could not be validated from its physical OAuth JSON and therefore
	// never enters ranking/writeback. b is the only managed account.
	env.assertPhysical(map[string]int{"b": 100})
	if saves := env.host.savesFor("a.json"); len(saves) != 0 {
		t.Errorf("unreadable auth a was saved")
	}
	if _, ok := env.statusRow("a"); ok || env.claude.callCount(token("a")) != 0 {
		t.Error("new unreadable auth was admitted")
	}
}

func TestWritebackAuthDisappearsBetweenDiscoveryAndSave(t *testing.T) {
	env := newTestEnv(t, defaultConfig())
	env.addAccount("claude", "a", day(1))
	env.addAccount("claude", "b", day(2))
	reads := 0
	env.host.beforeGet = func(index string) {
		if index == "idx-a" {
			reads++
			if reads == 3 {
				env.host.removeEntry(index)
			}
		}
	}
	env.reconcile()
	if reads != 3 || env.claude.callCount(token("a")) != 1 {
		t.Fatalf("expected disappearance after quota acquisition, got %d reads", reads)
	}
	row, ok := env.statusRow("a")
	if !ok || !strings.Contains(row.WriteError, "read-before-write failed") || len(env.host.savesFor("a.json")) != 0 {
		t.Fatalf("missing auth should have a write error and no saves: %+v", row)
	}
	env.assertPhysical(map[string]int{"b": 100})
}

func TestDryRunPerformsZeroSaves(t *testing.T) {
	cfg := defaultConfig()
	cfg.DryRun = true
	env := newTestEnv(t, cfg)
	env.addAccount("claude", "a", day(1))
	env.addAccount("claude", "b", day(2))
	env.reconcile()

	if got := env.host.saveCount(); got != 0 {
		t.Fatalf("dry-run performed %d saves, want 0", got)
	}
	// Desired priorities are still computed, exposed, and scheduled.
	env.assertDesired(map[string]int{"a": 200, "b": 100})
	if !env.eng.Status().DryRun {
		t.Errorf("status does not report dry-run")
	}
	if env.eng.Status().NextDeadlineAt == nil {
		t.Errorf("dry-run did not schedule the deadline timer")
	}

	// Deadline demotions also stay write-free in dry-run.
	env.clk.AdvanceTo(day(1))
	env.async.drain()
	if got := env.host.saveCount(); got != 0 {
		t.Errorf("dry-run deadline handling performed %d saves, want 0", got)
	}
}

// blockedWriteRead holds the verification read after discovery and quota
// acquisition. The cleanup also releases it if an assertion fails.
func blockedWriteRead(t *testing.T) (*testEnv, chan<- struct{}, <-chan struct{}) {
	t.Helper()
	env := newTestEnv(t, defaultConfig())
	env.addAccount("claude", "a", day(1))

	writeReadStarted := make(chan struct{})
	releaseWriteRead := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseWriteRead:
		default:
			close(releaseWriteRead)
		}
	})
	getCalls := 0
	env.host.beforeGet = func(authIndex string) {
		if authIndex != "idx-a" {
			return
		}
		getCalls++
		if getCalls != 3 { // validation, provider fetch, then read-before-write
			return
		}
		close(writeReadStarted)
		<-releaseWriteRead
	}

	reconciled := env.startReconcile()
	waitForSignal(t, writeReadStarted, "reconcile did not reach the blocked read-before-write")
	return env, releaseWriteRead, reconciled
}

func TestDryRunReconfigureBlocksSaveAfterReadBeforeWrite(t *testing.T) {
	env, releaseWriteRead, reconciled := blockedWriteRead(t)

	dryRun := defaultConfig()
	dryRun.DryRun = true
	reconfigured := make(chan struct{})
	go func() {
		env.eng.Reconfigure(dryRun)
		close(reconfigured)
	}()
	waitForSignal(t, reconfigured, "dry-run reconfiguration did not return while a write read was blocked")

	close(releaseWriteRead)
	waitForSignal(t, reconciled, "reconcile did not finish after the write read was released")
	if got := env.host.saveCount(); got != 0 {
		t.Fatalf("dry-run reconfiguration allowed %d save(s) after it returned, want 0", got)
	}
}

func TestProviderOptOutInvalidatesWriteBlockedBeforeSaveAdmission(t *testing.T) {
	env, releaseWriteRead, reconciled := blockedWriteRead(t)

	cfg := defaultConfig()
	cfg.ManageClaude = false
	env.eng.Reconfigure(cfg)
	close(releaseWriteRead)
	waitForSignal(t, reconciled, "reconcile did not finish after the write read was released")
	if got := env.host.saveCount(); got != 0 {
		t.Fatalf("provider opt-out allowed %d stale save(s), want 0", got)
	}
}

func TestProviderOptOutStopsFetchBlockedBeforeProviderAdmission(t *testing.T) {
	env := newTestEnv(t, defaultConfig())
	env.addAccount("claude", "a", day(1))
	env.reconcile()
	before := env.claude.callCount(token("a"))

	readStarted := make(chan struct{})
	releaseRead := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseRead:
		default:
			close(releaseRead)
		}
	})
	env.host.beforeGet = func(authIndex string) {
		if authIndex != "idx-a" {
			return
		}
		close(readStarted)
		<-releaseRead
	}

	fetchDone := make(chan struct{})
	go func() {
		env.eng.fetchOne(context.Background(), "idx-a")
		close(fetchDone)
	}()
	waitForSignal(t, readStarted, "fetch did not reach the blocked credential read")

	cfg := defaultConfig()
	cfg.ManageClaude = false
	env.eng.Reconfigure(cfg)
	close(releaseRead)
	waitForSignal(t, fetchDone, "fetch did not finish after credential read release")
	if got := env.claude.callCount(token("a")); got != before {
		t.Fatalf("provider opt-out allowed %d new provider call(s), want 0", got-before)
	}
}

func TestProviderOptOutWaitsForAlreadyAdmittedProviderCall(t *testing.T) {
	env := newTestEnv(t, defaultConfig())
	env.addAccount("claude", "a", day(1))
	env.reconcile()

	call := newControlledFetch(providers.Observation{
		HasWeekly:  true,
		ResetAt:    day(2),
		ObservedAt: env.clk.Now(),
	})
	controlled := &controlledProvider{id: "claude", calls: []*controlledFetch{call}}
	env.eng.providers = map[string]providers.Provider{"claude": controlled}

	fetchDone := make(chan struct{})
	go func() {
		env.eng.fetchOne(context.Background(), "idx-a")
		close(fetchDone)
	}()
	waitForSignal(t, call.started, "provider call did not start")

	cfg := defaultConfig()
	cfg.ManageClaude = false
	reconfigured := make(chan struct{})
	go func() {
		env.eng.Reconfigure(cfg)
		close(reconfigured)
	}()
	select {
	case <-reconfigured:
		t.Fatal("provider opt-out returned while an admitted provider call was in flight")
	case <-time.After(20 * time.Millisecond):
	}

	close(call.release)
	waitForSignal(t, fetchDone, "provider fetch did not finish after release")
	waitForSignal(t, reconfigured, "provider opt-out did not return after admitted call completed")
}

func TestDryRunReconfigureWaitsForAlreadyAuthorizedSave(t *testing.T) {
	env := newTestEnv(t, defaultConfig())
	env.addAccount("claude", "a", day(1))

	saveStarted := make(chan struct{})
	releaseSave := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseSave:
		default:
			close(releaseSave)
		}
	})
	env.host.beforeSave = func(name string) {
		if name != "a.json" {
			return
		}
		close(saveStarted)
		<-releaseSave
	}

	reconciled := env.startReconcile()
	waitForSignal(t, saveStarted, "reconcile did not reach the blocked authorized save")

	dryRun := defaultConfig()
	dryRun.DryRun = true
	reconfigured := make(chan struct{})
	go func() {
		env.eng.Reconfigure(dryRun)
		close(reconfigured)
	}()
	select {
	case <-reconfigured:
		t.Fatal("dry-run reconfiguration returned while an authorized save was still in flight")
	case <-time.After(20 * time.Millisecond):
	}

	close(releaseSave)
	waitForSignal(t, reconfigured, "dry-run reconfiguration did not return after the authorized save completed")
	waitForSignal(t, reconciled, "reconcile did not finish after the authorized save completed")
	if got := env.host.saveCount(); got != 1 {
		t.Fatalf("save count = %d, want the one already-authorized save", got)
	}
}

func TestWritebackStringPriorityComparedNumerically(t *testing.T) {
	// A physical string priority equal to the target is a no-op.
	env := newTestEnv(t, defaultConfig())
	doc := richDoc("a")
	doc["priority"] = "100"
	env.setWritebackDoc(doc, 0)
	env.reconcile()
	assertPhysicalMatchVerified(t, env)
	if got := env.host.saveCount(); got != 0 {
		t.Errorf("saves = %d, want 0 (string \"100\" == 100)", got)
	}
}
