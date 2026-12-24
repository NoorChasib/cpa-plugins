package plugin

import (
	"slices"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/settings"
)

// creditItem is one organization on quota-cache's page whose monthly API
// credit is tracked: a Claude Console organization, an OpenAI API
// organization, or a Google Cloud Billing account. It holds nothing but what
// reaches the snapshot or the credit state; the organization id links it to
// its lane's meter, or for a billing account its credentials do, and no key
// is read from it.
type creditItem struct {
	id     string
	credit client.APICredit
	// credentials are a Google billing account's CPA auth indexes, which its
	// lane's meter counts in its place; nil for every other item.
	// credentialsChangedAt is when they were last set.
	credentials          []string
	credentialsChangedAt time.Time
}

// linkedOrganizations is what the meter counts: the organization of every
// item, or with credentials every item's credentials, each listed once,
// since the file gives each to one billing account at most.
func linkedOrganizations(items []creditItem, credentials bool) []string {
	linked := make([]string, 0, len(items))
	for _, item := range items {
		if credentials {
			linked = append(linked, item.credentials...)
			continue
		}
		linked = append(linked, item.credit.OrganizationID)
	}
	return linked
}

// itemsOf is the item list quota-cache counts and lists, with the credit
// state's organizations block: the organizations file's, and nothing else.
// With no file there is no organization yet; with one that cannot be read
// there is none either, and a running Claude meter stops as when the last one
// is removed.
// configItems is how many items claude-api-credits lists in the
// configuration, which are ignored. provider names each item's account id,
// and a Google item keeps its credentials and when they last changed.
func itemsOf(orgs settings.Organizations, configItems int, provider *settings.Provider) ([]creditItem, client.CreditOrganizations) {
	block := client.CreditOrganizations{State: orgs.State, Revision: settings.RevisionText(orgs.Revision), ConfigItemsIgnored: configItems}
	if block.State == "" {
		block.State = client.OrganizationsStateMissing
	}
	items := make([]creditItem, 0, len(orgs.Items))
	for i, item := range orgs.Items {
		items = append(items, creditItem{id: provider.AccountOf(item), credit: client.APICredit{Label: item.Label, Position: i, OrganizationID: item.OrganizationID},
			credentials: slices.Clone(item.Credentials), credentialsChangedAt: item.CredentialsChangedAt})
	}
	return items, block
}
