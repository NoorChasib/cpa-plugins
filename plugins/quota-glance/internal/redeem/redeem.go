// Package redeem spends one banked rate-limit reset: a Codex rate-limit reset
// credit, or a Claude reset grant.
//
// It is the only part of quota-glance that contacts a provider, and it runs
// only when the operator presses the button and confirms. Nothing on a timer,
// nothing on a rebuild, and nothing on a route that merely reads reaches this
// code. quota-cache still owns every scheduled request; this is a write, made
// once, on a person's instruction.
//
// The action is irreversible. A banked reset is consumed the moment the
// provider accepts the request — there is no unspend — so every guard here is
// about not making that request by accident: the credential must be on a
// provider this package knows, it must hold a reset the provider currently calls
// spendable, and the caller must have confirmed. The confirmation itself lives
// in the browser; what this package guarantees is that a request which arrives
// without one is refused.
//
// The other half of the job is the answer that never arrives. A spend request
// that times out, or comes back in a shape this code cannot read, may or may
// not have spent the reset, and the next press must not be able to spend a
// second one on the strength of not knowing. That is the journal in
// journal.go: the press after an unknown outcome repeats the same claim, with
// the same ids, rather than making a new one.
package redeem

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	qc "github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-glance/internal/protocol"
)

const (
	providerCodex  = "codex"
	providerClaude = "claude"

	// maxResponseBytes bounds a decoded provider response; real ones are a few
	// kilobytes.
	maxResponseBytes = 1 << 20

	// Timeout bounds the whole exchange, and is what the API gives a press. It
	// is generous because a caller who has already confirmed would rather wait
	// than be told the outcome is unknown — and it is the longest exchange,
	// Claude's, that sets it: two reads at readTimeout and one spend at
	// spendTimeout is 49 seconds. Reading the credential is an in-process call
	// to CPA and takes none of that in practice; if the reads ever do run so
	// long that the spend could not have its whole bound, the spend is not
	// sent at all (see spend).
	//
	// CPA puts no deadline of its own on a plugin's management route; the
	// browser does, at 65 seconds, and a reverse proxy in front of CPA commonly
	// does at 60. This bound sits under both, so the plugin always answers
	// before anything in front of it gives up and turns a clean answer into a
	// dropped connection. The cooldown clear that follows a confirmed reset
	// (cooldownTimeout) fits in what is left: 49 and 5 is 54.
	Timeout = 55 * time.Second

	// readTimeout bounds each request that only reads: Codex's inventory,
	// Claude's profile and grant status. The CPA console uses the same bound
	// for the same reads.
	readTimeout = 12 * time.Second

	// spendTimeout bounds the one request that can spend. 25 seconds is the
	// bound Claude Code itself puts on the claim. The spend request is only
	// ever sent with this much of the overall deadline left, so it is never cut
	// short by the exchange around it.
	spendTimeout = 25 * time.Second
)

// Outcomes reported to the caller. These are this plugin's vocabulary, not the
// provider's: the provider's own codes are mapped onto them so a new code
// upstream surfaces as something this plugin chose to say, never as raw text.
const (
	// OutcomeReset is a reset spent and windows cleared.
	OutcomeReset = "reset"
	// OutcomeNothingToReset means the provider accepted the request but no
	// window needed clearing. The credit is still gone: Codex consumes it on
	// acceptance, and saying otherwise would be a lie the operator acts on.
	OutcomeNothingToReset = "nothingToReset"
	// OutcomeNoCredit means there was nothing to spend by the time the request
	// landed — usually a count read from a snapshot that has since been spent
	// elsewhere, or a Claude grant the provider will not let be used right now
	// for a reason it does not name. Nothing was consumed.
	OutcomeNoCredit = "noCredit"
	// OutcomeFailed is a refusal this vocabulary has no better word for —
	// today, Claude saying resets are unavailable. Nothing was consumed.
	OutcomeFailed = "failed"
	// OutcomeNotLimited, OutcomeCooldown, OutcomePaused and OutcomeIneligible
	// are Claude's reasons for not spending, found either in the grant status
	// read before the claim or in the claim's own answer. Nothing was consumed
	// in any of them. Claude spends a grant only on an account that is at a
	// limit, not within a cooldown after the last one, on a grant that is not
	// paused, for an account that is eligible at all.
	OutcomeNotLimited = "notLimited"
	OutcomeCooldown   = "cooldown"
	OutcomePaused     = "paused"
	OutcomeIneligible = "ineligible"
	// OutcomeAlreadyUsed means the provider says the reset this claim names
	// was already consumed. On the press after an unknown outcome, that is the
	// earlier attempt having gone through.
	OutcomeAlreadyUsed = "alreadyUsed"
)

// What became of CPA's own routing cooldown on the credential, once the
// provider has confirmed a reset. CPA records a cooldown when a credential hits
// its limit and keeps skipping it until that cooldown ends, however the limit
// was lifted; left alone, a reset the provider honoured buys nothing until CPA
// stops waiting. So a confirmed reset is followed by clearing that one
// credential's cooldown in CPA, in process, through host.routing.reset_cooldown.
//
// It is reported beside the outcome rather than folded into it. The reset is
// spent whatever happens to the cooldown, and an answer that let a failure here
// read as a failed reset would invite the second press that spends another.
const (
	// CooldownCleared means CPA confirmed it cleared this credential's
	// cooldown and quota state.
	CooldownCleared = "cleared"
	// CooldownFailed means the clear was asked for and not confirmed: CPA
	// refused it, answered for a different credential, or did not answer.
	CooldownFailed = "failed"
	// CooldownUnsupported means this CPA has no host.routing.reset_cooldown
	// callback. Nothing was cleared.
	CooldownUnsupported = "unsupported"
	// CooldownUnconfirmed means the reset is reported because the provider
	// accepted the spend, but its answer did not say the reset was applied —
	// a Codex code this build does not know, or a body it could not read. That
	// is not enough to tell CPA its cooldown is stale, so it was left alone.
	CooldownUnconfirmed = "unconfirmed"

	// cooldownTimeout bounds the clear. It is an in-process call into CPA that
	// takes no time in practice, but CPA serves it under a lock a store reload
	// holds and then saves its cooldown state, which may be a database write,
	// with no deadline of its own. So the bound is enforced here, by not
	// waiting past it (see clearCooldown), and it fits inside Timeout after
	// the longest exchange.
	cooldownTimeout = 5 * time.Second
)

// Errors a caller turns into a status code. Every one of them is a fixed
// string: provider error text is never forwarded, because it is unbounded input
// that would land in a dashboard and a log.
var (
	// ErrUnsupportedProvider covers a credential on any provider other than
	// Codex and Claude. Banked resets exist nowhere else.
	ErrUnsupportedProvider = errors.New("banked resets exist only on Codex and Claude credentials")
	// ErrNoAccessToken and ErrNoAccountID mean the credential cannot
	// authenticate one request — an API-key login has no banked resets at all.
	ErrNoAccessToken = errors.New("credential has no usable access token")
	ErrNoAccountID   = errors.New("credential has no resolvable ChatGPT account id")
	// ErrUnavailable is a read that never reached the provider or never came
	// back. Nothing was spent: no spend request was sent.
	ErrUnavailable = errors.New("the provider could not be reached")
	// ErrRefused is the provider turning a request away — a read, or a spend
	// refused on authentication, which is checked before anything is spent.
	ErrRefused = errors.New("the provider refused the request")
	// ErrRateLimited is the provider throttling this account. A throttled
	// request is turned away before it is acted on, so nothing was spent.
	ErrRateLimited = errors.New("the provider is rate limiting this account")
	// ErrInFlight means a redemption against this credential is already under
	// way. Two presses that both reach the provider can spend two credits, and
	// the second one was never intended: a double-click, an impatient retry, a
	// second tab. Refusing the second is the only guard that holds, because the
	// first may already have passed its inventory check.
	ErrInFlight = errors.New("a redemption is already under way for this credential")
	// ErrOutcomeUnknown means a spend request was sent and no answer this code
	// can trust came back: the reset may have been spent. Pressing again before
	// the claim's retry window closes repeats the same claim, which cannot spend
	// a second. Redeem returns it as an *OutcomeUnknownError, which names that
	// instant.
	ErrOutcomeUnknown = errors.New("the provider may have spent the reset; the outcome is unknown")
	// ErrRetryWindowClosed means an unresolved claim's retry window closed
	// before this press could settle it. Whether that claim spent a reset is
	// still unknown, and it is no longer on record: the next press makes a new
	// claim, which spends a second reset if the first one went through.
	ErrRetryWindowClosed = errors.New("the outcome of an earlier claim is unknown and it can no longer be repeated")
	// ErrIdentityChanged means the credential now authenticates as a different
	// account than the one an unresolved claim was made for. Repeating that
	// claim against another account would be a different claim, so nothing is
	// sent until the retry window closes.
	ErrIdentityChanged = errors.New("the credential belongs to a different account than the unresolved claim")
	// ErrInvalidKind means the press named a kind of reset its provider does
	// not have: a Codex press naming any kind, since Codex's credits are all
	// one sort, or a Claude press naming none, or one outside full, Fable,
	// weekly and 5-hour. Claude's kinds refill different limits, and which
	// grant is claimed is what decides the kind spent, so a Claude press that
	// does not say which it means has no grant this package may pick for it.
	// The API checks the same before it gets here; this is the guard that
	// holds whatever the caller. Nothing was sent.
	ErrInvalidKind = errors.New("the press names no kind of reset this provider has")
	// ErrOtherKindUnresolved means the credential has an unresolved claim on
	// record for a different kind of reset than this press asks for. Redeem
	// returns it as an *OtherKindUnresolvedError, which names that kind and
	// when its window closes. Nothing was sent.
	ErrOtherKindUnresolved = errors.New("an unresolved claim for another kind of reset is on record for this credential")
)

// The kinds a Claude press may name. qc.ResetKindUnknown is deliberately not
// one: a grant this build cannot classify is counted on the card and never
// spent from here, because spending it would be a guess at what it refills.
var claudeKinds = map[string]bool{
	qc.ResetKindFull:    true,
	qc.ResetKindFable:   true,
	qc.ResetKindWeekly:  true,
	qc.ResetKindSession: true,
}

// kindFits reports whether kind is one a press on provider may name: none for
// Codex, and exactly one of claudeKinds for Claude.
func kindFits(provider, kind string) bool {
	if provider == providerClaude {
		return claudeKinds[kind]
	}
	return kind == ""
}

// OtherKindUnresolvedError is ErrOtherKindUnresolved together with the kind
// the unresolved claim was for and the instant its window closes.
//
// The press after an unknown outcome repeats that claim exactly, and the
// claim names one grant, of one kind. A press for another kind cannot repeat
// it, and must not make a fresh claim beside it either: if the earlier claim
// did spend, the account has had its reset, and the reader is owed that answer
// before a second reset of any kind is spent. So nothing is sent and the claim
// stays on record, for a press of its own kind to settle or for the window to
// close on.
type OtherKindUnresolvedError struct {
	// Kind is the kind of reset the unresolved claim was for.
	Kind string
	// RetryUntil is when that claim stops being repeated, the same instant its
	// own outcome_unknown named.
	RetryUntil time.Time
}

func (e *OtherKindUnresolvedError) Error() string { return ErrOtherKindUnresolved.Error() }

// Unwrap lets errors.Is(err, ErrOtherKindUnresolved) hold.
func (e *OtherKindUnresolvedError) Unwrap() error { return ErrOtherKindUnresolved }

// OutcomeUnknownError is ErrOutcomeUnknown together with the deadline that
// makes pressing again safe.
//
// The deadline is the claim's, fixed when the claim was first made, and no
// answer moves it: the provider matches a repeated request id against the
// original request, not against the latest copy. So every unknown answer names
// the same instant, and a reader told it can see how much of the window is
// left, where "ten minutes" restated on the third answer would promise minutes
// the claim no longer has.
type OutcomeUnknownError struct {
	// RetryUntil is when the claim stops being repeated. A press that starts
	// before it repeats the claim; one that has not sent the repeat by then
	// sends nothing and is answered ErrRetryWindowClosed.
	RetryUntil time.Time
}

func (e *OutcomeUnknownError) Error() string { return ErrOutcomeUnknown.Error() }

// Unwrap lets errors.Is(err, ErrOutcomeUnknown) hold, so a caller that needs
// only the kind of failure does not need the type.
func (e *OutcomeUnknownError) Unwrap() error { return ErrOutcomeUnknown }

// Host is the narrow set of callbacks this package needs. It is an interface
// so the plugin can withhold all of them when redemption is switched off: a nil
// Host is a redeemer that cannot make a request at all, which is a stronger
// guarantee than a flag consulted at the top of a function.
//
// ResetCooldown is CPA's host.routing.reset_cooldown. It is called only after
// a provider has confirmed a reset on the same credential, and it clears that
// credential's routing cooldown in CPA and nothing else: no provider request,
// no token file. A host without the callback answers
// protocol.ErrUnsupportedCallback.
type Host interface {
	GetAuth(context.Context, string) ([]byte, error)
	HTTPDo(context.Context, protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error)
	ResetCooldown(context.Context, string) (protocol.HostRoutingResetCooldownResponse, error)
}

// Result is one redemption attempt that ended in an answer.
type Result struct {
	Outcome string
	// The optional weekly reading from the same request that chose a
	// Fable grant. Only returned on an explicitly confirmed reset.
	FableBefore      *WeeklyReading
	FableConfirmedAt time.Time
	// WindowsReset is what the provider says it cleared. Zero is normal on
	// OutcomeNothingToReset and on every outcome that spent nothing.
	WindowsReset int
	// RemainingCount is how many resets the account still holds, counted from
	// the inventory read at the start of this exchange, less the one just
	// spent when one was. It is a floor rather than a fresh reading: it costs
	// no further request, and the next quota-cache poll replaces it with the
	// truth.
	//
	// On Claude it counts only resets of Kind. A reader told "1 left" after
	// spending a Fable reset would otherwise take it for a full reset left,
	// which is the mix-up the kinds exist to prevent.
	RemainingCount int
	// Kind is the kind of reset this press was for: one of the qc.ResetKind
	// values on Claude, and "" on Codex, whose credits are all one sort.
	Kind string
	// Cooldown is what became of CPA's routing cooldown on the credential:
	// one of the Cooldown values on a reset the provider confirmed, or on the
	// repeat of a claim the provider says was already spent, and
	// CooldownUnconfirmed on a reset reported without that confirmation. Empty
	// on every other outcome, which leaves the cooldown untouched.
	Cooldown string
	// MayHaveSpent means this press sent a spend request and nothing in its
	// answer proves that request spent nothing: the provider accepted it, said
	// the repeated claim was already spent, or gave no answer this code can
	// trust. Unlike the rest of Result it is also set beside ErrOutcomeUnknown
	// and ErrRetryWindowClosed. It is false on every press that sent no spend
	// request, or had it refused, whatever an earlier press did.
	MayHaveSpent bool
}

// Redeemer spends banked resets for one CPA instance. One lives for the life of
// the plugin, so its journal survives a reconfiguration: a claim left unknown a
// minute before the operator saved a setting is still the claim the next press
// repeats.
type Redeemer struct {
	host Host
	// now is the clock the retry window is measured on. It is a field so a
	// test can step past the window without waiting ten minutes.
	now func() time.Time
	// cooldownWait is how long a clear is waited for; zero means
	// cooldownTimeout. A field so a test of a wedged host need not wait
	// five seconds.
	cooldownWait time.Duration

	mu sync.Mutex
	// inFlight holds the credentials with a redemption under way, so a second
	// press cannot start a second exchange against the same account while the
	// first is still between its inventory read and its spend.
	inFlight map[string]bool
	// pending is the journal: per credential, the spend request whose answer
	// never arrived. See journal.go.
	pending map[string]pendingClaim
}

func New(host Host) *Redeemer {
	return &Redeemer{host: host, now: time.Now, inFlight: map[string]bool{}, pending: map[string]pendingClaim{}}
}

// claim reserves the credential, or reports that it is already reserved.
func (r *Redeemer) claim(authIndex string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inFlight[authIndex] {
		return false
	}
	if r.inFlight == nil {
		r.inFlight = map[string]bool{}
	}
	r.inFlight[authIndex] = true
	return true
}

func (r *Redeemer) release(authIndex string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.inFlight, authIndex)
}

// Enabled reports whether a redemption could be attempted at all.
func (r *Redeemer) Enabled() bool { return r != nil && r.host != nil }

// Redeem spends one reset against the named credential.
//
// The order is deliberate. The provider is asked what is spendable first, so
// the reset being spent is one the provider currently calls available rather
// than one a snapshot claimed minutes ago: a request built from stale evidence
// is how a second reset gets spent on an account that had one. If nothing is
// spendable, no spend request is made at all.
//
// The one exception is the press after an unknown outcome. That press repeats
// the earlier claim exactly, and skips the check, because the check would see
// the reset the earlier claim may have spent as gone and could pick another.
//
// kind is the kind of reset to spend. Claude's banked resets are not all
// alike — a full reset clears the 5-hour and weekly limits, a Fable reset only
// gives back to the weekly limit what Fable used — and the grant claimed is
// what decides which is spent, so a Claude press must name one, and only a
// grant of that kind is ever claimed for it. A Codex press names none. Either
// mismatch is ErrInvalidKind, before anything is sent.
func (r *Redeemer) Redeem(ctx context.Context, provider, authIndex, kind string) (Result, error) {
	if !r.Enabled() {
		return Result{}, ErrUnavailable
	}
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider != providerCodex && provider != providerClaude {
		return Result{}, ErrUnsupportedProvider
	}
	if !kindFits(provider, kind) {
		return Result{}, ErrInvalidKind
	}
	if !r.claim(authIndex) {
		return Result{}, ErrInFlight
	}
	defer r.release(authIndex)
	retry, isRetry := r.unresolved(authIndex, provider)
	if isRetry && retry.kind != kind {
		// The claim on record is for another kind, so this press can neither
		// repeat it nor make a claim beside it. The claim stays for a press of
		// its own kind; see OtherKindUnresolvedError.
		return Result{}, &OtherKindUnresolvedError{Kind: retry.kind, RetryUntil: retry.createdAt.Add(retryWindow)}
	}
	var result Result
	var err error
	if provider == providerClaude {
		result, err = r.redeemClaude(ctx, authIndex, kind, retry, isRetry)
	} else {
		result, err = r.redeemCodex(ctx, authIndex, retry, isRetry)
	}
	// The kind asked for, which on a repeat is the claim's own as well: a
	// claim of any other kind was refused above.
	result.Kind = kind
	return result, err
}

// answer is what one spend request's response proves.
type answer struct {
	kind   answerKind
	result Result
	err    error
	// confirmed means the provider said, in so many words, that the reset is
	// applied: a reset result, or — on the repeat of an unresolved claim — the
	// same claim reported already spent. It is the only authority for clearing
	// CPA's cooldown on the credential. An accepted spend whose answer could
	// not be read is still reported as a reset, but is not confirmed.
	confirmed bool
}

// spent reports whether the answer says this claim used a reset. Every settled
// answer does but one: Claude's "already used" on a fresh claim, which says
// another hand spent the grant first.
func (a answer) spent() bool {
	return a.kind == answerSettled && (a.confirmed || a.result.Outcome != OutcomeAlreadyUsed)
}

type answerKind int

const (
	// answerUnknown proves nothing: the reset may or may not have been spent.
	answerUnknown answerKind = iota
	// answerSettled is final whichever attempt it answers — a spend, or the
	// provider saying the claimed reset is already gone.
	answerSettled
	// answerRefused proves this request spent nothing, and proves nothing
	// about any request before it.
	answerRefused
)

// spend sends the one request that can consume a reset and reads its answer.
//
// The journal entry is written before the request leaves, and removed only on
// an answer that settles the claim. Everything else leaves it in place, so the
// next press within the retry window repeats this claim rather than making a
// new one.
//
// On a repeat, a refusal is reported as unknown rather than as the refusal. A
// claim refused now says nothing about whether the same claim went through a
// minute ago — Claude refuses a second reset inside its cooldown, which is
// exactly what it would say if the first one had worked.
func (r *Redeemer) spend(ctx context.Context, authIndex string, claim pendingClaim, isRetry bool,
	send func(context.Context) (protocol.HostHTTPResponse, error),
	interpret func(protocol.HostHTTPResponse) answer,
) (Result, error) {
	if isRetry && !r.withinWindow(claim) {
		// The window closed during the reads before this point. A request id
		// replayed after the provider has stopped matching it is a new claim
		// wearing an old name, so it is not sent; the next press starts fresh,
		// and the answer says so rather than promising another repeat.
		r.forget(authIndex)
		return Result{}, ErrRetryWindowClosed
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < spendTimeout {
		// Not enough of the exchange's deadline left to give the spend its
		// whole bound. Sending it anyway would turn a slow answer into an
		// unknown one, so it is not sent; nothing has been spent by this press.
		if isRetry {
			return Result{}, r.stillUnknown(authIndex, claim)
		}
		return Result{}, ErrUnavailable
	}
	if !isRetry {
		r.remember(authIndex, claim)
	}
	spendCtx, cancel := context.WithTimeout(ctx, spendTimeout)
	defer cancel()
	response, err := send(spendCtx)
	if err != nil {
		// A transport failure or a timeout after the request may have left. The
		// provider may have acted on it; nothing here can tell.
		return Result{MayHaveSpent: true}, r.stillUnknown(authIndex, claim)
	}
	got := interpret(response)
	switch {
	case got.kind == answerSettled, got.kind == answerRefused && !isRetry:
		// Forgotten before anything else happens, the cooldown clear included:
		// the claim is settled, and nothing that goes wrong after this point
		// may turn the next press into a repeat of it.
		r.forget(authIndex)
		result := got.result
		result.MayHaveSpent = got.spent()
		if got.err == nil {
			result.Cooldown = r.afterSpend(ctx, authIndex, got)
		}
		return result, got.err
	default:
		// No answer to trust, or a repeat refused: the refusal proves this
		// request spent nothing, whatever the claim it repeats did.
		return Result{MayHaveSpent: got.kind == answerUnknown}, r.stillUnknown(authIndex, claim)
	}
}

// afterSpend clears CPA's routing cooldown on the credential when the provider
// confirmed the reset, and says what came of it.
//
// It runs with the credential still reserved, so a second press cannot start
// until the clear has answered or its bound has passed (see clearCooldown),
// and it never contacts the provider: the reset is settled, and a clear that
// fails is reported as a reset spent with its cooldown still in place, never
// as a reason to spend again.
func (r *Redeemer) afterSpend(ctx context.Context, authIndex string, got answer) string {
	switch {
	case got.confirmed:
		return r.clearCooldown(ctx, authIndex)
	case got.result.Outcome == OutcomeReset:
		return CooldownUnconfirmed
	default:
		return ""
	}
}

// errClearPanicked stands in for a ResetCooldown call that panicked.
var errClearPanicked = errors.New("reset cooldown call failed")

// clearCooldown asks CPA to clear the credential's routing cooldown, and
// believes it only when the answer names the credential that was asked about.
//
// The context is detached from the press's own, so a press whose deadline ran
// down during the spend still gets the clear its confirmed reset is owed; the
// clear carries its own short bound instead.
//
// That bound is kept by not waiting, rather than by the context alone. The
// call into CPA is synchronous and takes no deadline across the ABI, so a
// context that expires does not stop it; a host that stalls would otherwise
// hold a press whose reset is already spent until the browser gave up, and
// its answer — the reset, and the cooldown left in place — would be lost. Past
// the bound the clear is reported as failed and the press answers; the call
// is left to finish on its own, and whatever it says then is discarded. It
// can only clear the cooldown that was asked about, never spend.
//
// No error text from the host is kept: what the caller learns is one of the
// Cooldown values.
func (r *Redeemer) clearCooldown(ctx context.Context, authIndex string) string {
	wait := r.cooldownWait
	if wait <= 0 {
		wait = cooldownTimeout
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
	defer cancel()
	type reply struct {
		response protocol.HostRoutingResetCooldownResponse
		err      error
	}
	// Buffered, so a call that outlives the wait can still deliver its
	// answer and end.
	done := make(chan reply, 1)
	go func() {
		// Nothing above this goroutine recovers, and in a native plugin a
		// panic that escaped it would abort CPA. A host call that panics is a
		// failed clear like any other; its value is never reported.
		defer func() {
			if recover() != nil {
				done <- reply{err: errClearPanicked}
			}
		}()
		response, err := r.host.ResetCooldown(ctx, authIndex)
		done <- reply{response, err}
	}()
	var got reply
	select {
	case got = <-done:
	case <-ctx.Done():
		// An answer that landed as the bound ran out still counts.
		select {
		case got = <-done:
		default:
			return CooldownFailed
		}
	}
	response, err := got.response, got.err
	switch {
	case errors.Is(err, protocol.ErrUnsupportedCallback):
		return CooldownUnsupported
	case err != nil:
		return CooldownFailed
	case strings.TrimSpace(response.AuthIndex) == "" || strings.TrimSpace(response.AuthIndex) != strings.TrimSpace(authIndex):
		// An answer for some other credential, or for none, is not this
		// credential's cooldown cleared.
		return CooldownFailed
	}
	return CooldownCleared
}

// stillUnknown is the answer to a press that leaves claim unresolved.
//
// Inside the claim's window it names the instant the window closes, so the
// reader is told exactly how long pressing again stays a repeat. Once the
// window has closed — during this press's reads, or while its repeat was in
// flight — the claim is dropped and the answer is ErrRetryWindowClosed
// instead: the next press is a fresh claim, and an answer still promising a
// repeat would be how a reader is talked into spending a second reset.
func (r *Redeemer) stillUnknown(authIndex string, claim pendingClaim) error {
	if !r.withinWindow(claim) {
		r.forget(authIndex)
		return ErrRetryWindowClosed
	}
	return &OutcomeUnknownError{RetryUntil: claim.createdAt.Add(retryWindow)}
}

// read sends one request that only reads, under its own bound.
func (r *Redeemer) read(ctx context.Context, request protocol.HostHTTPRequest) (protocol.HostHTTPResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	return r.host.HTTPDo(ctx, request)
}

// authDocument fetches the physical credential document. It holds OAuth tokens
// in full: callers decode the one or two fields a request needs and drop the
// rest, and it is never logged, persisted, rendered, or returned.
func (r *Redeemer) authDocument(ctx context.Context, authIndex string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	raw, err := r.host.GetAuth(ctx, authIndex)
	if err != nil {
		return nil, ErrUnavailable
	}
	return raw, nil
}

// readError maps a read's status onto this package's errors. A throttled read
// is said to be one, because it means "try later" and not "this will never
// work".
func readError(status int) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == 429:
		return ErrRateLimited
	default:
		return ErrRefused
	}
}

func decode(body []byte) (map[string]any, error) {
	if len(body) > maxResponseBytes {
		return nil, errors.New("response too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var root map[string]any
	if err := decoder.Decode(&root); err != nil || root == nil {
		return nil, errors.New("unreadable response")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, errors.New("unreadable response")
	}
	return root, nil
}

func stringOf(obj map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := obj[key].(string); ok {
			return value
		}
	}
	return ""
}

func intOf(obj map[string]any, keys ...string) int {
	for _, key := range keys {
		if n, ok := countOf(obj[key]); ok {
			return n
		}
	}
	return 0
}

// countOf reads a non-negative whole number, bounded so a hostile value cannot
// overflow arithmetic done with it. 3.0 counts as 3; 2.5 is not a count.
func countOf(value any) (int, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	if n, err := number.Int64(); err == nil {
		if n >= 0 && n < 1<<20 {
			return int(n), true
		}
		return 0, false
	}
	f, err := number.Float64()
	if err != nil || f < 0 || f >= 1<<20 || f != float64(int64(f)) {
		return 0, false
	}
	return int(f), true
}

// requestID is a random 128-bit value in the hyphenated form the providers' own
// clients send. It identifies one claim and carries nothing about the caller.
func requestID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	// Version 4, variant 1, so a server that validates the shape accepts it.
	raw[6] = raw[6]&0x0f | 0x40
	raw[8] = raw[8]&0x3f | 0x80
	hexed := hex.EncodeToString(raw)
	return strings.Join([]string{hexed[:8], hexed[8:12], hexed[12:16], hexed[16:20], hexed[20:]}, "-"), nil
}

// sortStable is an insertion sort over a handful of entries, kept here so the
// comparison reads beside the rule it implements.
func sortStable[T any](items []T, less func(a, b T) bool) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && less(items[j], items[j-1]); j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}
