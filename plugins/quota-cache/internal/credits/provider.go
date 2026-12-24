package credits

import (
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// Provider is which monthly API credit a state is computed for: the document
// it is published as, its price table and the words its sentences use. The
// rules, the order they apply in and the pool are the same for every
// provider, so one state reads like the other, but for a credit whose grants
// stack, Google's, which is rolled forward from a reading instead.
type Provider struct {
	// id is the document's CreditDocument.Provider: "" for Claude, whose
	// api_credits has never carried one.
	id    string
	title string
	// accountPrefix begins every account id an organization of this provider
	// has; an id without it is not one whose stored values can be edited
	// (settingsOf's cacheTooOld).
	accountPrefix string
	// entryProvider is the provider of the snapshot entry each item is taken
	// as.
	entryProvider string
	pricing       client.CreditPricing
	// priceDay prices one UTC day of usage at the rates in force that day:
	// day is the 00:00 UTC start of the meter's day bucket the usage is in.
	// A window is priced day by day (priceDays), so a price that changes
	// inside it applies only from its day.
	priceDay func(day time.Time, usage []client.MeterUsage) costs
	// sentence, when set, is the provider's own sentence for an issue; false
	// falls back to sentenceOf's, whose words fit every provider.
	sentence func(a *creditAccount, issue string) (string, bool)
	// costReports is whether the provider reads Input.OpenAICosts: OpenAI's
	// alone.
	costReports bool
	// grantModel is the document's CreditDocument.GrantModel:
	// client.CreditGrantModelStacking for Google, whose rules differ
	// (judgeStacking, stackingPoolOf), and "" for the others.
	grantModel string
}

// Claude is the monthly Claude API credit of the Console organizations
// quota-cache lists, published in client.CreditsPath. Input.Provider nil is
// Claude.
var Claude = &Provider{
	id:            "",
	title:         "Monthly API Credit",
	accountPrefix: "org-",
	entryProvider: client.ProviderAnthropicAPI,
	pricing:       client.CreditPricing{AsOf: pricingAsOf, Source: pricingSource, CacheWrites: pricingCacheWrites},
	priceDay:      claudePriceDay,
}

// OpenAI is the monthly OpenAI API credit of the OpenAI API organizations
// quota-cache lists, published in client.OpenAICreditsPath and metered from
// CPA's openai-compatibility traffic.
var OpenAI = &Provider{
	id:            client.ProviderOpenAIAPI,
	title:         "Monthly OpenAI API Credit",
	accountPrefix: client.OpenAICreditAccountPrefix,
	entryProvider: client.ProviderOpenAIAPI,
	pricing:       client.CreditPricing{AsOf: openAIPricingAsOf, Source: openAIPricingSource, CacheWrites: openAIPricingCacheWrites},
	priceDay:      openAIPriceDay,
	sentence:      openAISentenceOf,
	costReports:   true,
}

// Google is the Google Cloud credit of the Cloud Billing accounts quota-cache
// lists, published in client.GoogleCreditsPath and metered from CPA's Gemini
// API-key and Vertex traffic on each account's credentials. Its grants stack
// (client.CreditGrantModelStacking).
var Google = &Provider{
	id:            client.ProviderGoogleCloud,
	title:         "Google Cloud Credit",
	accountPrefix: client.GoogleCreditAccountPrefix,
	entryProvider: client.ProviderGoogleCloud,
	pricing:       client.CreditPricing{AsOf: googlePricingAsOf, Source: googlePricingSource, CacheWrites: googlePricingCacheWrites},
	priceDay:      googlePriceDay,
	sentence:      googleSentenceOf,
	grantModel:    client.CreditGrantModelStacking,
}
