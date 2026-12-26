package plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/cache"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/meter"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/protocol"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/quota"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/settings"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/warmup"
	"gopkg.in/yaml.v3"
)

const ID = "quota-cache"

// PluginName is the label CPA shows for the plugin on its Plugins page and in
// its logs, the same as the catalog's name. ID stays the configuration key,
// route and data-directory name.
const PluginName = "Quota Cache"

var Version = "0.11.0"

// rawManagementSchema is the first schema at which CPA hands this plugin's
// management JSON to the browser as it is. Below it, CPA HTML-escapes every
// string in it, so an apostrophe arrives as &#39;. Every supported CPA offers
// it, and nothing else this plugin does depends on the schema.
const rawManagementSchema = 6

type Host interface {
	ListAuth(context.Context) ([]protocol.HostAuthFileEntry, error)
	GetAuth(context.Context, string) ([]byte, error)
	HTTPDo(context.Context, protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error)
	Log(context.Context, string, string, map[string]any)
}

type Plugin struct {
	mu           sync.Mutex
	host         Host
	warmup       *warmup.Manager
	warmupDone   chan struct{}
	providerGate providerGate
	// Tests may supply a runner. Production sends warm-ups through CPA with
	// warmer, which lives as long as the plugin, so a model request it stopped
	// waiting for still holds off the next one after the cache reopens.
	warmupRunner warmup.Runner
	warmer       *warmup.CPA
	cache        *cache.Cache
	// claude, openai and google are the three API credits' lanes: Claude
	// Console organizations, OpenAI API organizations, and Google Cloud
	// Billing accounts. Each lane's stores and publisher run while the cache
	// does; its meter while it may count.
	claude, openai, google lane
	// refresh follows the refresh requests Quota Glance writes after a
	// banked reset. The poller owns it while the cache runs; nil otherwise.
	refresh        *refreshWatch
	opts           cache.Options
	cancel         context.CancelFunc
	done           chan struct{}
	wake           chan time.Duration
	terminal       bool
	statusMu       sync.Mutex
	statusReads    uint64
	lastStatusRead time.Time
	// schema is what the last accepted register or reconfigure answered: the
	// schema CPA offered, at most rawManagementSchema.
	schema atomic.Uint32
	// openRouterKey is the configured OpenRouter management key, or empty. The
	// fetcher reads it on every scan, so adding, rotating or removing the key
	// takes effect without restarting the writer.
	openRouterKey atomic.Pointer[string]
	// openAICosts is the configured OpenAI Admin API key and project filter,
	// with an empty key when none is configured. The fetcher reads it on
	// every scan, as it reads openRouterKey.
	openAICosts atomic.Pointer[openAICostsConfig]
	// configItems is how many items claude-api-credits lists in the
	// configuration, as the last configure read it. They are ignored, and only
	// counted.
	configItems atomic.Int64
	// roster is every Claude credential CPA last listed, for the page's
	// renewal dates. The fetcher fills it on every scan; it is held in memory
	// only, never written to a file or a log.
	roster atomic.Pointer[[]claudeCredential]

	// linkMu guards each lane's item list in force and its meter's
	// lifecycle. A configure and a stop take it under mu; the publishers'
	// ticks and the save route take it alone, so neither ever waits on mu,
	// which a stop holds while it waits for the publishers.
	linkMu sync.Mutex
	// metering is set while a meter may run: the cache runs and the last
	// configure was accepted. Guarded by linkMu, as each lane's
	// linkOrganizations is.
	metering bool
	// linkPath is the running cache's snapshot path, beside which each meter
	// keeps its file. Guarded by linkMu.
	linkPath string

	// trace, when a test sets it, is told each step of a stop as it begins,
	// and when the save route is about to apply an organizations batch.
	trace func(step string)
}

func New(host Host) *Plugin {
	p := &Plugin{host: host}
	p.claude.spec, p.openai.spec, p.google.spec = claudeSpec, openAISpec, googleSpec
	return p
}

func (p *Plugin) Handle(method string, raw []byte) (any, error) {
	switch method {
	case protocol.MethodPluginRegister, protocol.MethodPluginReconfigure:
		return p.configure(raw)
	case protocol.MethodPluginQuiesce:
		p.stop(false)
		return struct{}{}, nil
	case protocol.MethodUsageHandle:
		// CPA calls this once per upstream attempt, synchronously, on the one
		// goroutine every usage plugin shares; each meter only decodes and
		// enqueues, and keeps only the records of its own source. A record
		// that arrives while nothing is counting is lost, which the meter
		// records as a gap at its next start.
		now := time.Now().UTC()
		if m := p.claude.meter.Load(); m != nil {
			m.Offer(raw, now)
		}
		if m := p.openai.meter.Load(); m != nil {
			m.Offer(raw, now)
		}
		if m := p.google.meter.Load(); m != nil {
			m.Offer(raw, now)
		}
		return struct{}{}, nil
	case protocol.MethodManagementRegister:
		return protocol.ManagementRegistration{
			Routes: []protocol.ManagementRoute{
				{Method: "GET", Path: "/plugins/" + ID + "/status", Description: "Private cached quota observations and polling activity"},
				// No Menu: CPA would turn the route into a public resource.
				{Method: "POST", Path: "/plugins/" + ID + "/settings", Description: "Save Claude Console and OpenAI API organizations, Google Cloud billing accounts, API credit amounts, refill dates, billing readings and Claude renewal dates; requires the management key"},
				{Method: "POST", Path: "/plugins/" + ID + "/warmup", Description: "Queue idle Claude accounts for warm-up; requires warm-up enabled and the management key"},
			},
			Resources: []protocol.ResourceRoute{{Path: "/status", Menu: "Quota Cache", Description: "Quota cache status and polling history"}},
		}, nil
	case protocol.MethodManagementHandle:
		var req protocol.ManagementRequest
		if json.Unmarshal(raw, &req) != nil {
			return nil, errors.New("invalid management request")
		}
		if req.Method == "GET" && strings.TrimRight(req.Path, "/") == "/v0/resource/plugins/"+ID+"/status" {
			return sidebarResponse(), nil
		}
		if req.Method == "POST" && req.Path == settingsPath {
			return p.saveSettings(req), nil
		}
		if req.Method == "POST" && req.Path == warmupPath {
			return p.warmAll(), nil
		}
		if req.Method != "GET" || req.Path != "/v0/management/plugins/"+ID+"/status" {
			return response(404, map[string]string{"error": "not_found"}), nil
		}
		return p.status(), nil
	default:
		return nil, fmt.Errorf("unknown method: %s", method)
	}
}

// status answers the authenticated status route: the snapshot, the polling
// activity, and for each API credit its meter file, and the credit state and
// editor the page shows.
func (p *Plugin) status() protocol.ManagementResponse {
	p.mu.Lock()
	opts, current, claude, openai, google, refresh, warmer := p.opts, p.cache, p.claude.partsLocked(), p.openai.partsLocked(), p.google.partsLocked(), p.refresh, p.warmup
	p.mu.Unlock()
	if current == nil {
		return response(503, map[string]string{"error": "cache_stopped"})
	}
	snapshot, err := client.Load(opts.Path)
	if err != nil {
		return response(503, map[string]string{"error": "cache_unavailable"})
	}
	now := time.Now().UTC()
	p.statusMu.Lock()
	previous := p.lastStatusRead
	p.lastStatusRead, p.statusReads = now, p.statusReads+1
	reads := p.statusReads
	p.statusMu.Unlock()
	// The meter files beside the snapshot, when there is one it can read;
	// the page shows the count and never computes with it.
	apiMeter, _ := client.LoadMeter(client.MeterPath(opts.Path))
	openAIMeter, _ := client.LoadMeter(client.OpenAIMeterPath(opts.Path))
	googleMeter, _ := client.LoadMeter(client.GoogleMeterPath(opts.Path))
	state, openAIState, googleState := claude.publisher.LastState(), openai.publisher.LastState(), google.publisher.LastState()
	return response(200, struct {
		client.Snapshot
		GeneratedAt        time.Time        `json:"generated_at"`
		Running            bool             `json:"running"`
		CachePath          string           `json:"cache_path"`
		PollInterval       string           `json:"poll_interval"`
		RequestSpacing     string           `json:"request_spacing"`
		Activity           cache.Activity   `json:"activity"`
		StatusReads        uint64           `json:"status_reads"`
		PreviousStatusRead time.Time        `json:"previous_status_read"`
		APIMeter           *client.APIMeter `json:"api_meter,omitempty"`
		// CreditState is the published state as a reader sees it now, with
		// Quota Glance's default stale-after, so the two pages agree; null
		// before the first compute.
		CreditState *client.CreditState `json:"credit_state"`
		Editor      editorStatus        `json:"editor"`
		// OpenAIMeter, OpenAICredits and OpenAIEditor are the OpenAI API
		// credit's, as api_meter, credit_state and editor are Claude's.
		// openai_credits is null while the OpenAI lane publishes nothing.
		OpenAIMeter   *client.APIMeter    `json:"openai_meter,omitempty"`
		OpenAICredits *client.CreditState `json:"openai_credits"`
		OpenAIEditor  editorStatus        `json:"openai_editor"`
		// GoogleMeter, GoogleCredits and GoogleEditor are the Google Cloud
		// credit's, as the OpenAI keys are OpenAI's. The meter's unlinked
		// list is the credentials seen in traffic that no billing account
		// lists, and the editor's organizations list each billing account's
		// credentials. google_credits is null while the lane publishes
		// nothing.
		GoogleMeter   *client.APIMeter    `json:"google_meter,omitempty"`
		GoogleCredits *client.CreditState `json:"google_credits"`
		GoogleEditor  editorStatus        `json:"google_editor"`
		// StringsEscaped is set while CPA HTML-escapes this response's
		// strings, which the page then decodes. A boolean is never escaped.
		StringsEscaped bool `json:"strings_escaped"`
		// Refresh is the latest refresh after a banked reset.
		Refresh refreshStatus       `json:"refresh"`
		Warmup  *client.WarmupState `json:"warmup,omitempty"`
	}{snapshot, now, true, opts.Path, opts.Interval.String(), opts.Spacing.String(), current.Activity(), reads, previous, apiMeter,
		client.CreditsAt(state, now, client.DefaultCreditStaleAfter), p.editorOf(claude, state, snapshot, now),
		openAIMeter, client.CreditsAt(openAIState, now, client.DefaultCreditStaleAfter), p.editorOf(openai, openAIState, snapshot, now),
		googleMeter, client.CreditsAt(googleState, now, client.DefaultCreditStaleAfter), p.editorOf(google, googleState, snapshot, now),
		p.schema.Load() < rawManagementSchema, refreshStatusOf(current, refresh), warmupStatus(warmer, now)})
}

func response(status int, value any) protocol.ManagementResponse {
	raw, _ := json.Marshal(value)
	return protocol.ManagementResponse{StatusCode: status, Headers: http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-store"}}, Body: raw}
}

// configuration is quota-cache's block of CPA's configuration. It is decoded
// strictly: a key it does not name rejects the whole configure, so a key is
// never added to it lightly, since an older quota-cache would then refuse the
// configuration after a downgrade.
type configuration struct {
	WarmupEnabled   bool      `yaml:"warmup-enabled"`
	WarmupAllowlist yaml.Node `yaml:"warmup-allowlist"`
	WarmupModel     string    `yaml:"warmup-model"`
	WarmupEffort    string    `yaml:"warmup-effort"`
	WarmupHours     string    `yaml:"warmup-hours"`
	WarmupTimezone  string    `yaml:"warmup-timezone"`
	// WarmupCLIPath and WarmupProfileRoot named quota-cache 0.3.0's Claude
	// Code executable and profiles. Warm-ups go through CPA now, so both are
	// accepted, so that a configuration written for 0.3.0 still loads, and
	// ignored.
	WarmupCLIPath     string `yaml:"warmup-cli-path"`
	WarmupProfileRoot string `yaml:"warmup-profile-root"`
	Path              string `yaml:"cache-path"`
	Interval          string `yaml:"poll-interval"`
	Spacing           string `yaml:"request-spacing"`
	OpenRouterKey     string `yaml:"openrouter-management-key"`
	// OpenAIAdminKey and OpenAIAdminProjects read OpenAI's cost report for
	// the OpenAI API credit. Quota Cache 0.9.0 and older refuse a
	// configuration with either.
	OpenAIAdminKey      string `yaml:"openai-admin-key"`
	OpenAIAdminProjects string `yaml:"openai-admin-projects"`
	// CreditItems is claude-api-credits, where quota-cache 0.1.x listed its
	// organizations. They are listed on the page now, so its items are only
	// counted. It is decoded as raw nodes, as in 0.1.x, so a configuration
	// written for one still loads, and a value that is not a list still fails
	// the whole configuration, as any mistyped key does.
	CreditItems []yaml.Node    `yaml:"claude-api-credits"`
	Enabled     *bool          `yaml:"enabled"`
	Priority    *int           `yaml:"priority"`
	Store       map[string]any `yaml:"store"`
}

// configFields are the settings CPA's Plugins page offers in Quota Cache's
// Edit config, under Config fields in the Configure quota-cache dialog. Every
// key of configuration is one of them or is left out on purpose
// (TestEveryKeyIsOfferedOrLeftOutOnPurpose).
var configFields = []protocol.ConfigField{
	{Name: "cache-path", Type: "string", Description: "Shared private snapshot path; preserve across restarts. The organizations and values entered on the Quota Cache page are kept in files beside it, so move the whole directory when changing it"},
	{Name: "poll-interval", Type: "string", Description: "Least time between scheduled polls of one credential; a refresh after a banked reset polls sooner; default 15m"},
	{Name: "request-spacing", Type: "string", Description: "Minimum spacing between provider requests; default 10s"},
	{Name: "openrouter-management-key", Type: "string", Description: "OpenRouter management key for reading your account balance; empty disables it. It can also create and delete API keys, so give it an expiry"},
	{Name: "openai-admin-key", Type: "string", Description: "OpenAI Admin API key (sk-admin-...) of the organization whose OpenAI API credit is tracked, with Usage API read access; empty disables it. Quota Cache then reads the daily costs of that organization from the OpenAI cost report and uses them for settled days. An organization Owner creates it at platform.openai.com/settings/organization/admin-keys"},
	{Name: "openai-admin-projects", Type: "string", Description: "Comma-separated OpenAI project IDs the cost report counts, at most 16; empty counts the whole organization. Leave out a project whose keys Codex uses: the credit does not cover Codex usage through API keys"},
	{Name: "warmup-enabled", Type: "boolean", Description: "Warm idle Claude subscription windows with one short request CPA sends through each account; needs CPA v8.0.4 or newer; default false"},
	{Name: "warmup-allowlist", Type: "string", Description: "Comma-separated full Claude email addresses for automatic warm-ups and Warm all now. Omit the key for all eligible accounts. An empty string allows none."},
	{Name: "warmup-model", Type: "string", Description: "Model used only for warm-ups; default claude-haiku-5-5; changes apply without a restart"},
	{Name: "warmup-effort", Type: "enum", EnumValues: []string{"low", "medium", "high", "xhigh", "max"}, Description: "Warm-up effort; default low; the selected model must support it"},
	{Name: "warmup-hours", Type: "string", Description: "Daily automatic warm-up hours HH:MM-HH:MM; default 00:00-24:00; overnight ranges are supported"},
	{Name: "warmup-timezone", Type: "string", Description: "IANA timezone for warm-up hours; default UTC"},
}

func (p *Plugin) configure(raw []byte) (protocol.Registration, error) {
	// Held from the first check: an answer CPA rejects stops the meter, which
	// is done under linkMu, taken under p.mu.
	p.mu.Lock()
	defer p.mu.Unlock()
	var req protocol.LifecycleRequest
	if json.Unmarshal(raw, &req) != nil || req.SchemaVersion < 4 {
		return p.reject(errors.New("schema 4 or newer required"))
	}
	cfg := configuration{Path: client.DefaultPath, Interval: "15m", Spacing: "10s", WarmupModel: warmup.DefaultModel, WarmupEffort: "low", WarmupHours: "00:00-24:00", WarmupTimezone: "UTC"}
	if len(req.ConfigYAML) > 0 {
		decoder := yaml.NewDecoder(bytes.NewReader(req.ConfigYAML))
		decoder.KnownFields(true)
		if decoder.Decode(&cfg) != nil {
			return p.reject(errors.New("invalid quota-cache configuration"))
		}
	}
	interval, e1 := time.ParseDuration(cfg.Interval)
	spacing, e2 := time.ParseDuration(cfg.Spacing)
	if e1 != nil || e2 != nil || interval < time.Minute || interval > 24*time.Hour || spacing < time.Second || spacing > time.Hour || cfg.Path == "" {
		return p.reject(errors.New("invalid cache schedule or path"))
	}
	opts := cache.Options{Path: cfg.Path, Interval: interval, Spacing: spacing}
	// Compare locations, not the spelling of the path. CPA can rewrite a
	// relative default as an absolute path when saving user configuration.
	opts.Path, e1 = filepath.Abs(opts.Path)
	if e1 != nil {
		return p.reject(errors.New("cache path cannot be resolved"))
	}
	if p.terminal {
		return p.reject(errors.New("cache shut down"))
	}
	warmOpts := warmup.Defaults()
	if list := cfg.WarmupAllowlist; list.Kind != 0 {
		if list.Kind != yaml.ScalarNode || list.ShortTag() != "!!str" {
			return p.reject(errors.New("warmup-allowlist must be a string"))
		}
		if err := warmOpts.SetAllowlist(list.Value); err != nil {
			return p.reject(err)
		}
	}
	warmOpts.Enabled, warmOpts.Model, warmOpts.Effort = cfg.WarmupEnabled, cfg.WarmupModel, cfg.WarmupEffort
	warmOpts.Hours, warmOpts.Timezone, warmOpts.Spacing = cfg.WarmupHours, cfg.WarmupTimezone, spacing
	warmOpts, e1 = warmOpts.Validate()
	if e1 != nil {
		return p.reject(e1)
	}
	openAIProjects, ok := parseOpenAIAdminProjects(cfg.OpenAIAdminProjects)
	if !ok {
		return p.reject(errors.New("openai-admin-projects must list at most 16 OpenAI project IDs, separated by commas"))
	}
	if p.cache != nil && p.opts.Path != opts.Path {
		return p.reject(errors.New("cache path changes require native restart"))
	}
	if p.cache != nil && p.opts != opts {
		p.cache.SetSchedule(interval, spacing)
		// Keep only the latest requested spacing. This never starts a second poller
		// or cancels an in-flight provider request.
		select {
		case <-p.wake:
		default:
		}
		p.wake <- spacing
	}
	p.opts = opts
	// Stored before a writer starts, so its first scan already sees the keys.
	openRouterKey := strings.TrimSpace(cfg.OpenRouterKey)
	p.openRouterKey.Store(&openRouterKey)
	p.openAICosts.Store(&openAICostsConfig{key: strings.TrimSpace(cfg.OpenAIAdminKey), projects: openAIProjects})
	p.configItems.Store(int64(len(cfg.CreditItems)))
	if cfg.Enabled != nil && !*cfg.Enabled && p.cache != nil {
		p.closeLocked(client.MeterStopDisabled)
	}
	opened := false
	if p.cache == nil && (cfg.Enabled == nil || *cfg.Enabled) {
		// Only Claude's organizations are listed in the snapshot. OpenAI's
		// are in the OpenAI credit state alone.
		current, err := cache.Open(opts, hostFetcher{host: gatedHost{p.host, &p.providerGate}, openRouterKey: &p.openRouterKey, openAICosts: &p.openAICosts, apiCredits: &p.claude.apiCredits, roster: &p.roster})
		if err != nil {
			return p.reject(err)
		}
		p.opts, p.cache, opened = opts, current, true
		for _, l := range p.lanes() {
			// Neither store fails to open or writes anything when it does.
			l.store, l.organizations = settings.OpenFor(l.spec.settings, opts.Path), settings.OpenOrganizationsFor(l.spec.settings, opts.Path)
			l.publisher = newPublisher(opts.Path, Version, l.spec, l.store, l.itemsInForce, p.logLine)
			l.publisher.prepare = p.prepareTick(l, l.store, l.organizations)
		}
		p.refresh = newRefreshWatch(opts.Path)
		runner := p.warmupRunner
		if runner == nil {
			if p.warmer == nil {
				// A host without the model callbacks leaves every warm-up
				// failing with host_unsupported, before any request.
				host, _ := p.host.(warmup.Host)
				p.warmer = warmup.NewCPA(host)
			}
			runner = p.warmer
		}
		p.warmup = warmup.New(opts.Path, warmOpts, warmup.RunnerFunc(func(ctx context.Context, options warmup.Options, identity warmup.Identity) error {
			if !p.providerGate.acquire(ctx) {
				// Nothing was sent: a poll held the gate until the wait ended.
				return errors.New("runner_unavailable")
			}
			defer p.providerGate.release()
			return runner.Warm(ctx, options, identity)
		}), p.warmupRoster, func(id string, now time.Time) { current.RequestPoll(client.Key("claude", id), now) })
	}
	if p.warmup != nil {
		p.warmup.Configure(warmOpts)
	}
	now := time.Now().UTC()
	if p.cache != nil {
		for _, l := range p.lanes() {
			l.store.Sync()
			if l.store.Status().State == client.CreditSettingsUnreadable {
				p.host.Log(context.Background(), "warn", l.spec.settingsWarning, nil)
			}
			l.organizations.Sync()
		}
	}
	// Claude's meter runs while the cache does and at least one organization
	// is linked; OpenAI's and Google's whenever the cache does. The usage capability is
	// declared whenever the cache runs, so an organization added on the page
	// is counted from its first request. CPA rebuilds the capability from
	// each answer. With nothing linked Claude's meter file stays put, and the
	// next start carries on from it with a gap.
	p.linkMu.Lock()
	p.claude.linkOrganizations, p.openai.linkOrganizations, p.google.linkOrganizations = p.claude.organizations, p.openai.organizations, p.google.organizations
	p.metering, p.linkPath = p.cache != nil, opts.Path
	p.relinkLocked(now, true)
	p.linkMu.Unlock()
	if p.cache != nil && len(cfg.CreditItems) > 0 {
		p.host.Log(context.Background(), "info", "quota-cache keeps Claude Console organizations on its page; claude-api-credits in its configuration is ignored", nil)
	}
	if p.cache != nil && (cfg.WarmupCLIPath != "" || cfg.WarmupProfileRoot != "") {
		p.host.Log(context.Background(), "info", "quota-cache sends warm-ups through CPA; warmup-cli-path and warmup-profile-root in its configuration are ignored", nil)
	}
	if opened {
		ctx, cancel := context.WithCancel(context.Background())
		p.cancel, p.done = cancel, make(chan struct{})
		p.wake = make(chan time.Duration, 1)
		go p.run(ctx, p.cache, p.refresh, p.done, p.wake, spacing)
		p.warmupDone = make(chan struct{})
		go func(manager *warmup.Manager, done chan struct{}) { defer close(done); manager.Run(ctx) }(p.warmup, p.warmupDone)
		for _, l := range p.lanes() {
			l.publisher.start()
		}
	}
	for _, l := range p.lanes() {
		if l.publisher != nil {
			l.publisher.PublishNow()
		}
	}
	// What CPA holds the plugin to from this answer on, so the status says
	// whether CPA escapes its strings.
	p.schema.Store(min(req.SchemaVersion, rawManagementSchema))
	return protocol.Registration{SchemaVersion: p.schema.Load(), Metadata: protocol.Metadata{Name: PluginName, Version: Version, Author: "NoorChasib", GitHubRepository: "https://github.com/NoorChasib/cpa-plugins", ConfigFields: configFields},
		Capabilities: protocol.RegistrationCapabilities{UsagePlugin: p.cache != nil, ManagementAPI: true}}, nil
}

// relinkLocked brings every lane in line with its organizations file
// (relinkLaneLocked). The caller holds linkMu.
func (p *Plugin) relinkLocked(now time.Time, replaceFailed bool) {
	for _, l := range p.lanes() {
		p.relinkLaneLocked(l, now, replaceFailed)
	}
}

// relinkLaneLocked puts the lane's item list in force, from its organizations
// file, and brings its meter in line with it: the organizations it links, a
// meter opened from its file when one may run and none does, which records
// the gap, or the running one stopped with no_items when none is linked and
// the lane does not watch without one. With none linked and none running, the
// file keeps the stop its last run wrote. Only a configure, with
// replaceFailed, replaces a meter that stopped itself. While no meter may run,
// it stops one with disabled. The caller holds linkMu.
func (p *Plugin) relinkLaneLocked(l *lane, now time.Time, replaceFailed bool) {
	organizations := settings.Organizations{}
	if l.linkOrganizations != nil {
		organizations = l.linkOrganizations.Current()
	}
	configItems := 0
	if l.spec.countsConfigItems {
		configItems = int(p.configItems.Load())
	}
	items, state := itemsOf(organizations, configItems, l.spec.settings)
	l.apiCredits.Store(&items)
	l.itemsState.Store(&state)
	linked := linkedOrganizations(items, l.spec.settings.ListsCredentials())
	switch m := l.meter.Load(); {
	case !p.metering:
		l.stopMeter(client.MeterStopDisabled)
	case len(linked) == 0 && !l.spec.watchesWithoutItems:
		l.stopMeter(client.MeterStopNoItems)
	case m == nil || (replaceFailed && m.Failed()):
		// A meter that stopped itself is replaced from its file, which
		// records the gap.
		l.stopMeter(client.MeterStopFailed)
		l.meter.Store(meter.OpenFor(l.spec.meter, l.spec.meterPath(p.linkPath), linked, now, p.host))
	default:
		m.SetLinked(linked, now)
	}
}

// prepareTick is what each of the lane's publisher ticks does before it looks
// at the files: the settings store's Sync, which reopens a file that changed,
// then followOrganizations. store and organizations are the run's, which the
// tick holds on to rather than read under mu. It reports whether either may
// have changed what the state is computed from, so the tick computes even
// when no file's stamp changed, as when a file that could not be opened opens
// once its owner is fixed. It never takes mu.
func (p *Plugin) prepareTick(l *lane, store *settings.Store, organizations *settings.OrganizationStore) func(time.Time) bool {
	return func(now time.Time) bool {
		synced := store.Sync()
		return p.followOrganizations(l, organizations, now) || synced
	}
}

// followOrganizations brings the lane's item list in line with its
// organizations file: the store's Sync, which reopens an unreadable file once
// it is moved aside and sees a deleted one. When the organizations changed,
// the item list and the meter follow, with no configure. It reports whether
// the organizations changed. Each tick runs it, and so does the save route
// before and after an organizations batch. It never takes mu.
func (p *Plugin) followOrganizations(l *lane, organizations *settings.OrganizationStore, now time.Time) bool {
	if !organizations.Sync() {
		return false
	}
	p.linkMu.Lock()
	defer p.linkMu.Unlock()
	// A stop in progress has already let go of this run's stores.
	if l.linkOrganizations == organizations {
		p.relinkLaneLocked(l, now, false)
	}
	return true
}

func (p *Plugin) logLine(level, message string, fields map[string]any) {
	p.host.Log(context.Background(), level, message, fields)
}

// reject answers a configure with the error CPA is given. From that answer
// until a later configure succeeds, CPA keeps the plugin loaded but delivers
// it no usage records, so a meter left running would heartbeat as if it
// counted and the traffic of that window would vanish from the estimate.
// Instead every meter stops here, and the next good configure reopens each
// from its file, which records the window as a gap; until then no change on
// the page reopens one. The reason is disabled, the one of the fixed set that
// fits: to CPA the plugin is as good as switched off. The cache carries on;
// it needs no usage records. It is called under p.mu.
func (p *Plugin) reject(err error) (protocol.Registration, error) {
	if p.warmup != nil {
		p.warmup.Disable()
	}
	p.linkMu.Lock()
	p.metering = false
	for _, l := range p.lanes() {
		l.stopMeter(client.MeterStopDisabled)
	}
	p.linkMu.Unlock()
	return protocol.Registration{}, err
}

func (p *Plugin) run(ctx context.Context, current *cache.Cache, refresh *refreshWatch, done chan struct{}, wake <-chan time.Duration, spacing time.Duration) {
	defer close(done)
	ticker := time.NewTicker(spacing)
	defer ticker.Stop()
	checks := time.NewTicker(refreshCheckEvery)
	defer checks.Stop()
	var wait rosterWait
	// between is set when a refresh check brought the coming Step forward.
	// slot is set while the ticker is stopped until the slot such a Step left.
	between := false
	var slot <-chan time.Time
	for {
		started := time.Now()
		// A refresh request is acted on here, between polls, so the round it
		// starts begins with this Step.
		p.followRefresh(ctx, current, refresh, started.UTC())
		// A roster that is not ready yet is expected for a few seconds on every
		// CPA start, so it is not worth a warning unless it lasts. The status
		// page's activity shows it while it lasts.
		err := current.Step(ctx, started.UTC())
		if ctx.Err() == nil {
			if wait.observe(err, started) {
				p.host.Log(ctx, "warn", "quota-cache is still waiting for CPA to load credentials; saved observations are kept but not refreshed", nil)
			} else if err != nil && !errors.Is(err, cache.ErrRosterNotReady) {
				p.host.Log(ctx, "warn", "quota-cache refresh or persistence unavailable", nil)
			}
		}
		// A Step between ticks that polled left the next slot one spacing
		// after its poll, but the ticker kept its old beat: its next tick
		// would come before the slot and be turned away, and the round's
		// next poll would wait for the tick after, up to two spacings after
		// this one. So the ticker stops until the slot and keeps time from
		// there. After a Step between ticks that the spacing turned away, the
		// slot is the one the last poll left, which the old beat reaches at
		// about the same time.
		if between {
			if left := time.Until(current.NextRequest()); left > 0 {
				ticker.Stop()
				slot = time.After(left)
			}
		}
		between = false
		// Between ticks the refresh request file is checked on a timer of its
		// own. A request acted on there brings the next Step forward, so its
		// credential is polled at once if the spacing allows, rather than at
		// the next tick, up to a spacing away.
		for next := false; !next; {
			select {
			case <-ctx.Done():
				return
			case spacing = <-wake:
				ticker.Reset(spacing)
				slot, next = nil, true
			case <-ticker.C:
				next = true
			case <-slot:
				ticker.Reset(spacing)
				slot, next = nil, true
			case at := <-checks.C:
				next = p.followRefresh(ctx, current, refresh, at.UTC())
				between = next
			}
		}
	}
}

// rosterWaitWarnAfter is how long CPA may go on listing credentials it has not
// loaded before the wait is worth a warning. CPA attaches its auth manager
// seconds after it starts. A roster still not ready this long after the first
// one means it never will be, for example a host that never attaches the
// manager, and the snapshot would otherwise stop updating with nothing in the
// log. Polls only happen once per request spacing, so with a long spacing the
// warning comes at the first poll past this.
const rosterWaitWarnAfter = 5 * time.Minute

// rosterWait tracks one unbroken run of not-ready rosters.
type rosterWait struct {
	since  time.Time
	warned bool
}

// observe records one Step result and reports whether to warn now: once per
// wait, at the first not-ready result rosterWaitWarnAfter or more after the
// wait began. Any other result ends the wait.
func (w *rosterWait) observe(err error, now time.Time) bool {
	if !errors.Is(err, cache.ErrRosterNotReady) {
		*w = rosterWait{}
		return false
	}
	if w.since.IsZero() {
		w.since = now
	}
	if w.warned || now.Sub(w.since) < rosterWaitWarnAfter {
		return false
	}
	w.warned = true
	return true
}

func (p *Plugin) stop(final bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if final {
		p.terminal = true
	}
	// The stop's reason reaches the meter file: the next start records the
	// stop as a gap, since CPA keeps serving while a plugin is quiesced or
	// shut down.
	reason := client.MeterStopQuiesce
	if final {
		reason = client.MeterStopShutdown
	}
	if p.cache != nil {
		p.closeLocked(reason)
		return
	}
	p.linkMu.Lock()
	p.metering = false
	for _, l := range p.lanes() {
		l.stopMeter(reason)
	}
	p.linkMu.Unlock()
}
func (p *Plugin) Shutdown() { p.stop(true) }

// closeLocked stops what the running cache started, in the one order that
// keeps every write under the cache's writer lock and leaves each lane's last
// credit state saying its meter stopped:
//
//  1. the meters, each recording the stop with reason and saving;
//  2. the settings and organizations stores, each waiting for a save in
//     flight, so no later save can write;
//  3. the poller;
//  4. the publishers, each writing its state one last time over its stopped
//     meter's file;
//  5. the cache, releasing the writer lock.
//
// Each step acts on Claude's lane, then OpenAI's, then Google's. The caller
// holds p.mu.
func (p *Plugin) closeLocked(reason string) {
	p.step("meter")
	p.linkMu.Lock()
	p.metering = false
	for _, l := range p.lanes() {
		l.linkOrganizations = nil
		l.stopMeter(reason)
	}
	p.linkMu.Unlock()
	p.step("settings")
	for _, l := range p.lanes() {
		l.store.Close()
		l.organizations.Close()
	}
	p.step("poller")
	p.cancel()
	<-p.done
	if p.warmupDone != nil {
		<-p.warmupDone
	}
	p.step("publisher")
	for _, l := range p.lanes() {
		l.publisher.Stop()
	}
	p.step("cache")
	p.cache.Close()
	p.cache, p.refresh = nil, nil
	for _, l := range p.lanes() {
		l.store, l.organizations, l.publisher = nil, nil, nil
	}
	p.warmup, p.warmupDone = nil, nil
}

func (p *Plugin) step(name string) {
	if p.trace != nil {
		p.trace(name)
	}
}

type hostFetcher struct {
	host          Host
	openRouterKey *atomic.Pointer[string]
	openAICosts   *atomic.Pointer[openAICostsConfig]
	apiCredits    *atomic.Pointer[[]creditItem]
	// roster, when set, receives every Claude credential of each roster that
	// is ready, disabled ones included, for the page's renewal dates.
	roster *atomic.Pointer[[]claudeCredential]
}

func (f hostFetcher) credits() []creditItem {
	if f.apiCredits == nil {
		return nil
	}
	if items := f.apiCredits.Load(); items != nil {
		return *items
	}
	return nil
}

func (f hostFetcher) openRouter() string {
	if f.openRouterKey == nil {
		return ""
	}
	if key := f.openRouterKey.Load(); key != nil {
		return *key
	}
	return ""
}

func (f hostFetcher) costs() openAICostsConfig {
	if f.openAICosts == nil {
		return openAICostsConfig{}
	}
	if costs := f.openAICosts.Load(); costs != nil {
		return *costs
	}
	return openAICostsConfig{}
}

// openAICostsConfig is what reads OpenAI's cost report: the configured Admin
// API key, trimmed, and the project filter as parseOpenAIAdminProjects
// returns it. An empty key reads nothing.
type openAICostsConfig struct {
	key      string
	projects []string
}

// openAIProjectShape is an OpenAI project ID as openai-admin-projects lists
// one: proj_ and letters and digits, or anything else of these characters.
var openAIProjectShape = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// maxOpenAIAdminProjects is the most project IDs openai-admin-projects lists.
const maxOpenAIAdminProjects = 16

// parseOpenAIAdminProjects reads openai-admin-projects: project IDs separated
// by commas, each trimmed and shaped as openAIProjectShape says, at most
// maxOpenAIAdminProjects. They come back sorted and without repeats, so two
// spellings of one filter are one account. Blank is none: the whole
// organization. False for anything else.
func parseOpenAIAdminProjects(text string) ([]string, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return []string{}, true
	}
	parts := strings.Split(text, ",")
	if len(parts) > maxOpenAIAdminProjects {
		return nil, false
	}
	projects := make([]string, 0, len(parts))
	for _, part := range parts {
		project := strings.TrimSpace(part)
		if !openAIProjectShape.MatchString(project) {
			return nil, false
		}
		projects = append(projects, project)
	}
	sort.Strings(projects)
	return slices.Compact(projects), true
}

// openAICostsAccount names the cost report's account after a fingerprint of
// its key and its project filter, never the key itself, as openRouterAccount
// does. Rotating the key or changing the filter therefore retires the old
// entry, and its report, which may describe other projects, and polls the
// new one straight away.
func openAICostsAccount(key string, projects []string) string {
	sum := sha256.Sum256([]byte(key + "\x00" + strings.Join(projects, ",")))
	return "key-" + hex.EncodeToString(sum[:6])
}

// openRouterAccount names the OpenRouter account after a fingerprint of its
// key, never the key itself. Rotating the key therefore retires the old entry
// and polls the new one straight away, rather than leaving a corrected key
// waiting out the failure backoff its mistyped predecessor earned.
func openRouterAccount(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "key-" + hex.EncodeToString(sum[:6])
}

func (f hostFetcher) List(ctx context.Context) ([]cache.Account, error) {
	roster, err := f.host.ListAuth(ctx)
	if err != nil {
		return nil, err
	}
	accounts := []cache.Account{}
	claude := []claudeCredential{}
	unindexed := false
	for _, entry := range roster {
		provider := strings.ToLower(strings.TrimSpace(entry.Provider))
		if provider == "" {
			provider = strings.ToLower(strings.TrimSpace(entry.Type))
		}
		if provider == "claude" && entry.AuthIndex != "" && !entry.RuntimeOnly {
			claude = append(claude, claudeCredential{AuthIndex: entry.AuthIndex, Name: credentialName(entry, provider), Disabled: entry.Disabled})
		}
		if entry.Disabled || entry.RuntimeOnly || !quota.Supported(provider) {
			continue
		}
		if entry.AuthIndex == "" {
			unindexed = true
			continue
		}
		accounts = append(accounts, cache.Account{Provider: provider, AuthIndex: entry.AuthIndex})
	}
	// CPA sends plugin.register before its core auth manager exists, and until
	// the manager is attached host.auth.list falls back to reading the auth
	// directory (CPA internal/pluginhost/auth_callbacks.go,
	// listAuthFilesFromDisk). Those entries name each file but carry no
	// auth_index, the identity every snapshot entry is keyed by. Once the
	// manager is attached, every file-backed entry carries one. So a roster
	// whose usable credentials all lack it is CPA still starting, not CPA
	// holding none of them, and the cache must wait rather than prune. A mixed
	// roster is already authoritative; its index-less entries are skipped.
	if unindexed && len(accounts) == 0 {
		return nil, cache.ErrRosterNotReady
	}
	if f.roster != nil {
		f.roster.Store(&claude)
	}
	if key := f.openRouter(); key != "" {
		accounts = append(accounts, cache.Account{Provider: quota.OpenRouterProvider, AuthIndex: openRouterAccount(key)})
	}
	if costs := f.costs(); costs.key != "" {
		accounts = append(accounts, cache.Account{Provider: quota.OpenAICostsProvider, AuthIndex: openAICostsAccount(costs.key, costs.projects)})
	}
	// Every organization on the page is listed. None is ever polled: what an
	// organization spent comes from the meter, not from Anthropic.
	for _, item := range f.credits() {
		credit := item.credit
		accounts = append(accounts, cache.Account{Provider: client.ProviderAnthropicAPI, AuthIndex: item.id, Credit: &credit})
	}
	return accounts, nil
}
func (f hostFetcher) Fetch(ctx context.Context, account cache.Account, known *client.AccountDetails) (cache.Observation, error) {
	if account.Provider == quota.OpenRouterProvider {
		key := f.openRouter()
		// Removed or rotated since the scan that listed this account. The next
		// scan drops it; a request made with a key nobody configured any more
		// would be the wrong account's balance.
		if key == "" || openRouterAccount(key) != account.AuthIndex {
			return cache.Observation{}, errors.New("credential read failed")
		}
		doer := &captureDoer{host: f.host}
		observation, err := quota.FetchOpenRouter(ctx, doer, key, time.Now().UTC())
		return observed(doer, observation, err)
	}
	if account.Provider == quota.OpenAICostsProvider {
		costs := f.costs()
		// Removed, rotated or refiltered since the scan that listed this
		// account, as for OpenRouter.
		if costs.key == "" || openAICostsAccount(costs.key, costs.projects) != account.AuthIndex {
			return cache.Observation{}, errors.New("credential read failed")
		}
		// Every page of the report is the poll's own request: a 429 on the
		// second is the poll's rate limit, not an optional read's.
		doer := &captureDoer{host: f.host, pages: true}
		observation, err := quota.FetchOpenAICosts(ctx, doer, costs.key, costs.projects, time.Now().UTC())
		return observed(doer, observation, err)
	}
	if account.Provider == client.ProviderAnthropicAPI {
		// Never reached: the cache skips every account that carries a credit.
		// Should it ever ask, the answer is a refusal, not a request.
		return cache.Observation{}, errors.New("not polled")
	}
	raw, err := f.host.GetAuth(ctx, account.AuthIndex)
	if err != nil {
		return cache.Observation{}, errors.New("credential read failed")
	}
	doer := &captureDoer{host: f.host}
	now := time.Now().UTC()
	observation, err := quota.Fetch(ctx, doer, account.Provider, raw, now)
	// Account details only after a poll that will be recorded as a success: a
	// refused or rate-limited usage request says the credential or the
	// provider is in no state to answer more. They go to the host directly,
	// past the capturing doer, so their statuses are never mistaken for the
	// poll's: a 429 from a profile endpoint must not pause the provider or
	// back off a credential whose usage was read perfectly well.
	if err == nil && !doer.limited() {
		observation.ApplyDetails(quota.RefreshDetails(ctx, f.host, account.Provider, raw, known, now), now)
	}
	return observed(doer, observation, err)
}

// ReportFailure puts one line in CPA's log for each failed poll. The snapshot
// keeps only the last hundred polls and host HTTP traffic never reaches CPA's
// own log, so without this a rate limit older than the history cannot be
// dated. A 429 is a warning because it pauses every credential of its
// provider; any other failure backs off one credential, which the status page
// already shows, and is logged as info. The poll schedule bounds the volume.
// A line names only the provider, the opaque auth index already in the
// snapshot, the status and the schedule: never an email, token, file name,
// URL or response body.
func (f hostFetcher) ReportFailure(ctx context.Context, failure cache.Failure) {
	// A poll cut short by shutdown is not a failure worth a line.
	if ctx.Err() != nil {
		return
	}
	level, message := "info", "quota-cache poll failed; this credential is retried at next_attempt"
	fields := map[string]any{"provider": failure.Provider, "auth_index": failure.AuthIndex, "next_attempt": logTime(failure.NextAttempt)}
	switch {
	case failure.RateLimited && !failure.ProviderPause.IsZero():
		level, message = "warn", "quota-cache poll rate limited; this provider's credentials are paused"
	case failure.RateLimited:
		level, message = "warn", "quota-cache poll rate limited; this credential is retried at next_attempt"
	}
	if failure.HTTPStatus != 0 {
		fields["http_status"] = failure.HTTPStatus
	}
	if !failure.RetryAfter.IsZero() {
		fields["retry_after"] = logTime(failure.RetryAfter)
	}
	if !failure.ProviderPause.IsZero() {
		fields["provider_paused_until"] = logTime(failure.ProviderPause)
	}
	f.host.Log(ctx, level, message, fields)
}

func logTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func observed(doer *captureDoer, observation quota.Observation, err error) (cache.Observation, error) {
	result := cache.Observation{RequestSent: doer.sent, HTTPStatus: doer.status}
	if doer.limited() {
		return result, cache.RateLimited{RetryAfter: doer.retryAfter}
	}
	// A PollError carries one of a fixed set of messages, so it passes
	// through; anything else could hold provider text and is collapsed.
	var pollErr cache.PollError
	if errors.As(err, &pollErr) {
		return result, pollErr
	}
	if err != nil {
		return result, errors.New("quota fetch failed")
	}
	result.Percent, result.ResetAt, result.ObservedAt = observation.Percent, observation.ResetAt, observation.ObservedAt
	result.Quota, result.Windows = observation.Quota, observation.Windows
	result.Plan, result.TierName, result.RenewalAt = observation.Plan, observation.TierName, observation.RenewalAt
	result.AccountDetails = observation.AccountDetails
	result.OpenAICosts = observation.OpenAICosts
	return result, nil
}

// captureDoer records the poll's own request, the usage or credits read, which
// is always the first a fetch makes. A later request through it, Codex's reset
// inventory, is an optional read on top of a reading already in hand, so its
// status is never the poll's: like a profile 429, an inventory 429 must not
// discard a good usage reading, count as a rate limit, or pause the provider.
// With pages set, every request is the poll's own, the pages of one report,
// and the last one's status is the poll's.
type captureDoer struct {
	host       Host
	pages      bool
	status     int
	retryAfter time.Time
	sent       bool
}

// limited reports whether the poll's own request was refused with 429, which
// turns the whole poll into a rate limit.
func (d *captureDoer) limited() bool { return d.status == 429 }

func (d *captureDoer) HTTPDo(ctx context.Context, req protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	counts := !d.sent || d.pages
	d.sent = true
	response, err := d.host.HTTPDo(ctx, req)
	if !counts {
		return response, err
	}
	d.status, d.retryAfter = response.StatusCode, time.Time{}
	value := http.Header(response.Headers).Get("Retry-After")
	if seconds, e := strconv.ParseInt(value, 10, 32); e == nil && seconds > 0 {
		d.retryAfter = time.Now().Add(time.Duration(seconds) * time.Second)
	} else if date, e := http.ParseTime(value); e == nil {
		d.retryAfter = date
	}
	return response, err
}
