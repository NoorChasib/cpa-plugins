import { useId, useState } from "react"

import { APICreditsCard } from "./APICredits"
import { SectionHead } from "./ProviderSection"
import { GOOGLE_COPY } from "../lib/apicredits"
import { CARD, cardKey, openedKeys, setOpened } from "../lib/collapsed"
import { quotaCacheURL } from "../lib/session"
import type { APICredits } from "../lib/types"

/**
 * The Google Cloud credit's section, and the first half of its card's fold
 * key, "google-cloud:@api-credits". No provider in the document has this id:
 * CPA's Google providers are gemini, gemini-cli, gemini-interactions, vertex,
 * aistudio and antigravity, so the fold is the card's alone.
 */
export const GOOGLE_SECTION = "google-cloud"

/**
 * The monthly Google Cloud credit a Google AI Pro or Ultra plan grants one
 * Cloud Billing account through the Google Developer Program, in a section of
 * its own below the quota providers and the OpenAI API credit.
 *
 * Under no Google provider. Those sections are sign-ins and keys, whose quota
 * is not this credit, and the credit pays for whatever the billing account
 * is billed. It is the Claude card in Google's words, with a grant each month
 * stacking on what is left, linking to the Google section of Quota Cache's
 * page, where its values are entered, and a billing account with no key to
 * the card above it, where keys are assigned. Nothing when Quota Cache
 * publishes no Google credit.
 */
export function GoogleCreditsSection({ credits }: { credits: APICredits | null }) {
  const headingID = useId()
  // Read once at mount, as a provider section reads its folds.
  const [opened, setOpenedKeys] = useState(openedKeys)
  if (!credits) return null
  const key = cardKey(GOOGLE_SECTION, CARD.apiCredits)

  return (
    <section className="qg-prov" aria-labelledby={headingID}>
      <SectionHead id={headingID} title="Google Cloud" />
      <APICreditsCard
        credits={credits}
        copy={GOOGLE_COPY}
        link={quotaCacheURL("google-cloud-credits")}
        keysLink={quotaCacheURL("google-billing-accounts")}
        open={opened.has(key)}
        onToggle={() => setOpenedKeys(setOpened(key, !opened.has(key)))}
      />
    </section>
  )
}
