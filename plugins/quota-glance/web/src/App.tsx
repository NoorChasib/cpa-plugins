import { useQuery, useQueryClient } from "@tanstack/react-query"
import { useEffect, useState } from "react"

import { Access } from "./components/Access"
import { BalanceSections } from "./components/BalanceSections"
import { Banners } from "./components/Banner"
import { Footer } from "./components/Footer"
import { Header } from "./components/Header"
import { CreditSection } from "./components/CreditSection"
import { SignIn } from "./components/SignIn"
import { ProviderSection } from "./components/ProviderSection"
import { Skeleton } from "./components/Skeleton"
import type { Refusal } from "./lib/access"
import { useChecks } from "./lib/checking"
import { ConsoleUnansweredError, fetchSummary, NoSessionError, resetCache, summaryRefetchInterval } from "./lib/client"
import { resumeConsole, subscribeReads, useAccess } from "./lib/session"
import * as token from "./lib/token"
import type { Credential, Summary } from "./lib/types"

/** The provider whose section the monthly API credit belongs in. */
const CLAUDE = "claude"

/** The catalog, by id. Entries name a credential; they do not repeat it. */
function catalogOf(summary: Summary): Map<string, Credential> {
  return new Map(summary.credentials.map((credential) => [credential.id, credential]))
}

function Body({
  summary,
  offline,
  paused,
  onRedeemed,
}: {
  summary: Summary | undefined
  offline: boolean
  /** Reads have stopped until the reader asks again; the banner says why. */
  paused: boolean
  onRedeemed: () => void
}) {
  if (!summary) {
    // Nothing has ever arrived. If the request is still in flight that is a
    // first paint; if it failed there is no data to keep showing, and a
    // skeleton that never resolves would imply one is still coming.
    return offline ? (
      <p className="qg-empty">
        {paused
          ? "Nothing has loaded yet."
          : "Nothing has loaded yet. The dashboard keeps retrying; if this persists, check that the plugin is running."}
      </p>
    ) : (
      <Skeleton />
    )
  }

  // Keep credentials and entries in weekly order. Each row separately
  // identifies its next recovery.
  const providers = [...summary.providers].sort((a, b) => a.order - b.order)
  // The monthly API credit belongs to Claude and is shown in its section. An
  // install that reads Console organizations but has no Claude credential in
  // CPA still has a credit to show, so it gets a Claude section of its own
  // holding just that card. Absent from an older plugin, and null when Quota
  // Cache has no organization to show: either way, nothing.
  const apiCredits = summary.apiCredits ?? null
  const credentials = catalogOf(summary)
  const claudeHeld = summary.credentials.some((credential) => credential.provider === CLAUDE)
  const claudeShown = providers.some((provider) => provider.id === CLAUDE)
  const creditsOnly =
    (apiCredits || claudeHeld) && !claudeShown ? (
      <ProviderSection
        provider={{ id: CLAUDE, title: "Claude", order: 0, credentialCount: 0, rows: [] }}
        credentials={credentials}
        stale={summary.stale || offline || paused}
        apiCredits={apiCredits}
        onRedeemed={onRedeemed}
      />
    ) : null
  // The monthly OpenAI API credit is no provider's: its own section, after
  // the providers and before the balances, whether or not there are any
  // providers. Never under Codex, whose credentials are ChatGPT sign-ins this
  // credit does not cover. Absent from an older plugin and while Quota Cache
  // lists no OpenAI organization.
  const openAICredits = summary.openaiApiCredits ?? null
  const openAI = <CreditSection id="openai-api" credits={openAICredits} />
  // The Google Cloud credit is no provider's either: its own section, after
  // the OpenAI one. Never under a Google provider, whose credentials' quota is
  // not this credit. Absent from an older plugin and while Quota Cache lists
  // no Cloud Billing account.
  const googleCredits = summary.googleCloudCredits ?? null
  const google = <CreditSection id="google-cloud" credits={googleCredits} />
  // Below the quota providers, and whether or not there are any: a prepaid
  // balance belongs to no CPA credential, so an install with none still has
  // one to show.
  const held = summary.balances ?? []
  const balances = <BalanceSections balances={held} />
  return (
    <>
      {/* A new install may have credits or balances before its first quota provider. */}
      {providers.length === 0 && (
        <p className={`qg-empty ${held.length > 0 || creditsOnly || openAICredits || googleCredits ? "mb-[30px]" : ""}`}>
          No credentials with a quota provider yet. Once quota-cache polls one, its windows appear here.
        </p>
      )}
      {providers.map((provider) => (
        <ProviderSection
          key={provider.id}
          provider={provider}
          credentials={credentials}
          stale={summary.stale || offline || paused}
          apiCredits={provider.id === CLAUDE ? apiCredits : null}
          onRedeemed={onRedeemed}
        />
      ))}
      {creditsOnly}
      {openAI}
      {google}
      {balances}
    </>
  )
}

function Dashboard({
  summary,
  offline,
  sessionLoss,
  unanswered,
  actions,
  onSignIn,
  onRetry,
  onRedeemed,
}: {
  summary: Summary | undefined
  offline: boolean
  sessionLoss: "refused" | "signedOut" | null
  unanswered: boolean
  actions: React.ReactNode
  onSignIn: () => void
  onRetry: () => void
  onRedeemed: () => void
}) {
  return (
    // 820px wide at most, which is the CPA sidebar's page; the same layout
    // narrows to 400px for the menu bar's popover and 390px for a phone, both
    // of which load this exact page.
    <div className="qg-page">
      <Header summary={summary} offline={offline} actions={actions} />
      {summary?.warmup?.enabled && (
        <p className="qg-warmup" role="status">
          Claude warm-up · {summary.warmup.model} · {summary.warmup.effort} effort
          {summary.warmup.lastError
            ? " · unavailable"
            : ` · ${summary.warmup.accounts.filter((account) => account.state === "active").length} active`}
          {!summary.warmup.lastError && summary.warmup.accounts.some((account) => account.state === "warming") && " · warming"}
          {summary.warmup.accounts.some((account) => account.error) && " · check Quota Cache for account setup"}
        </p>
      )}
      <Banners
        summary={summary}
        offline={offline}
        sessionLoss={sessionLoss}
        unanswered={unanswered}
        onSignIn={onSignIn}
        onRetry={onRetry}
      />
      <Body summary={summary} offline={offline} paused={unanswered} onRedeemed={onRedeemed} />
      {summary && <Footer counters={summary.counters} />}
    </div>
  )
}

export function App() {
  const queryClient = useQueryClient()
  // Which ways in this browser has, re-read whenever one opens or closes —
  // here or in another tab — so the key in the header, the poll and the reset
  // buttons all follow it.
  const access = useAccess()
  // The reader asked for the sign-in screen: from the Access dialog, or from
  // the banner over figures whose credential was refused.
  const [signingIn, setSigningIn] = useState<"initial" | "dashboard" | null>(null)
  // Accounts Quota Cache was asked to poll after a banked reset. Starting one
  // re-renders here, which hands TanStack the faster interval at once.
  const checks = useChecks()

  const query = useQuery({
    queryKey: ["summary"],
    queryFn: ({ signal }) => fetchSummary(signal),
    // The endpoint is a memory read on the plugin and answers If-None-Match
    // with a 304, so a minute is cheap. Nothing downstream polls faster than
    // quota-cache does, so nothing is gained by asking more often — except
    // just after a banked reset, when quota-cache was asked to poll at once
    // and the page reads every five seconds until the account's new figures
    // arrive. While no way in is open there is nothing to ask with, and the
    // poll stops: a function, because TanStack keeps a fixed interval running
    // whatever the last attempt came to, and works it out again after every
    // read.
    refetchInterval: (current) => summaryRefetchInterval(checks, current.state.data),
    refetchIntervalInBackground: false,
    // A missing or rejected credential stays that way until the reader does
    // something about it; retrying only repeats the same rejection. A console
    // read that got no answer is not retried either: CPA may have counted it.
    retry: (failureCount, error) =>
      !(error instanceof NoSessionError || error instanceof ConsoleUnansweredError) && failureCount < 2,
  })

  // Another tab signed in or out of the console, saved a password, or latched
  // a key. A second's pause, because the console writes several keys for one
  // sign-in and each is its own event; then the document is asked for afresh
  // through whichever door is open now. A key refused anywhere stays held
  // back — this only re-reads — and a latch lifted or a password removed in
  // another tab is left to that tab's own request (access.ts rereadAfter).
  useEffect(() => {
    let timer: number | undefined
    const stop = subscribeReads(() => {
      window.clearTimeout(timer)
      timer = window.setTimeout(() => {
        resetCache()
        void queryClient.invalidateQueries({ queryKey: ["summary"] })
      }, 1000)
    })
    return () => {
      stop()
      window.clearTimeout(timer)
    }
  }, [queryClient])

  const refusal = query.error instanceof NoSessionError ? query.error : null
  const unanswered = query.error instanceof ConsoleUnansweredError
  // Access can open the form before the first summary, even after an
  // unanswered console request. Once a first summary arrives from another
  // tab’s sign-in, only a form opened over an existing dashboard stays up.
  const signIn = () => setSigningIn(query.data ? "dashboard" : "initial")
  const actions = <Access state={access} onSignIn={signIn} />
  const showSignIn = query.data ? signingIn === "dashboard" : refusal !== null || signingIn !== null
  const reason: Refusal | null =
    refusal?.reason ?? (access.tokenRefused ? "token" : (access.consoleLatch?.reason ?? null))

  return (
    <>
      {showSignIn && (
        <SignIn
          reason={reason}
          rejected={refusal ? refusal.hadCredential : reason !== null}
          actions={actions}
          onPassword={(value) => {
            token.write(value)
            resetCache()
            // Keep the last document while the new credential reads it. A
            // reset would briefly replace the cards and discard their state.
            void queryClient.invalidateQueries({ queryKey: ["summary"] })
            setSigningIn(null)
          }}
          onCancel={query.data ? () => setSigningIn(null) : undefined}
        />
      )}
      <div hidden={showSignIn}>
        <Dashboard
          summary={query.data}
          offline={query.isError}
          sessionLoss={refusal && query.data ? (refusal.hadCredential ? "refused" : "signedOut") : null}
          unanswered={unanswered}
          actions={actions}
          onSignIn={signIn}
          // One click, one ask: a lost console answer is never retried.
          onRetry={() => {
            resumeConsole()
            void query.refetch()
          }}
          onRedeemed={() => void query.refetch()}
        />
      </div>
    </>
  )
}
