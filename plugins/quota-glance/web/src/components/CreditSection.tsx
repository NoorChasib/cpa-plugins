import { useId, useState } from "react"

import { APICreditsCard } from "./APICredits"
import { SectionHead } from "./ProviderSection"
import { GOOGLE_COPY, OPENAI_COPY } from "../lib/apicredits"
import { CARD, cardKey, openedKeys, setOpened } from "../lib/collapsed"
import { quotaCacheURL } from "../lib/session"
import type { APICredits } from "../lib/types"

// These IDs also namespace the persisted @api-credits folds. Each section
// groups credits independently of the quota provider list.
const SECTIONS = {
  // A ChatGPT plan can grant monthly credit to an OpenAI API organization.
  "openai-api": { title: "OpenAI API", copy: OPENAI_COPY, destination: "openai-api-credits" },
  // Google Cloud grants stack on the remaining balance of a billing account.
  // Its key assignments have a separate destination on Quota Cache's page.
  "google-cloud": { title: "Google Cloud", copy: GOOGLE_COPY, destination: "google-cloud-credits" },
} as const

/** Each section keeps its own fold preference while its credit is absent. */
export function CreditSection({ id, credits }: { id: keyof typeof SECTIONS; credits: APICredits | null }) {
  const headingID = useId()
  // Read once at mount, as a provider section reads its folds.
  const [opened, setOpenedKeys] = useState(openedKeys)
  if (!credits) return null
  const key = cardKey(id, CARD.apiCredits)
  const { title, copy, destination } = SECTIONS[id]

  return (
    <section className="qg-prov" aria-labelledby={headingID}>
      <SectionHead id={headingID} title={title} />
      <APICreditsCard
        credits={credits}
        copy={copy}
        link={quotaCacheURL(destination)}
        keysLink={id === "google-cloud" ? quotaCacheURL("google-billing-accounts") : undefined}
        open={opened.has(key)}
        onToggle={() => setOpenedKeys(setOpened(key, !opened.has(key)))}
      />
    </section>
  )
}
