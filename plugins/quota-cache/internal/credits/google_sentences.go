package credits

import (
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

// googleSentenceOf is a Google account's sentence for the issues whose Claude
// sentence names Console, an organization or a refill, or says something only
// true of a credit replaced each cycle, and for the issues only a Google
// account has. Every other issue it leaves to sentenceOf, whose words fit
// every provider: false.
func googleSentenceOf(a *creditAccount, issue string) (string, bool) {
	out := &a.out
	switch issue {
	case client.CreditIssueMeterMissing:
		return "Quota Cache has not saved its Google meter yet; counting starts when it next saves.", true
	case client.CreditIssueNeedsCredentials:
		return "No Gemini API key is assigned to this billing account. Assign its keys under Seen in traffic, where each one is listed once it has carried a request through CPA.", true
	case client.CreditIssueNeedsCredit:
		switch {
		case a.issues[client.CreditIssueNeedsRefillDate] && a.issues[client.CreditIssueNeedsReading]:
			return "Set this billing account's monthly credit and grant date, and enter an AI Studio reading.", true
		case a.issues[client.CreditIssueNeedsRefillDate]:
			return "Set this billing account's monthly credit and grant date.", true
		case a.issues[client.CreditIssueNeedsReading]:
			return "Set this billing account's monthly credit, and enter an AI Studio reading.", true
		}
		return "Set this billing account's monthly credit to count it in the total.", true
	case client.CreditIssueNeedsRefillDate:
		if a.issues[client.CreditIssueNeedsReading] {
			return "Set the grant date, and enter an AI Studio reading.", true
		}
		return "Set the grant date, so the grants after your AI Studio reading are added.", true
	case client.CreditIssueNeedsReading:
		if a.unused == client.CreditReadingBaselineIncomplete {
			return googleReadingUnusedSentenceOf(a.unused), true
		}
		return "Enter an AI Studio reading of the credit left. Google's credit carries over from month to month, so it cannot be worked out from the monthly credit alone.", true
	case client.CreditIssuePrepayEmpty:
		return "Google refused a request with 402 Payment Required: this billing account's Prepay balance is $0, so its credit is paused and its Gemini API requests fail until you add funds.", true
	case client.CreditIssueMeterStartedLate:
		return "Counting began after your AI Studio reading, so spend in between is missing.", true
	case client.CreditIssueMeterGap:
		return client.CreditSentenceGoogleMeterGap, true
	case client.CreditIssueZeroCredit:
		return "This billing account's monthly credit is set to $0.00.", true
	case client.CreditIssueOverCredit:
		// The overage is all the spend past the credit since the reading, kept
		// after a later grant adds to what is left: with money left, it was
		// past the credit before that grant, and is no longer.
		if a.left != nil && a.left.Sign() > 0 {
			return "Spend went " + out.OverageText + " past the credit before a later grant. Google bills spend past the credit to the billing account.", true
		}
		return "Spend is " + out.OverageText + " past the credit. Google bills spend past the credit to the billing account.", true
	case client.CreditIssueReadingOnRefillDay:
		return "This AI Studio reading was taken on a grant day. If AI Studio did not show that day's grant yet, enter a new reading once it does.", true
	case client.CreditIssueReadingUnused:
		return googleReadingUnusedSentenceOf(a.unused), true
	case client.CreditIssueNoTraffic:
		return "No Gemini API traffic on this billing account's keys has reached CPA since counting began.", true
	}
	return "", false
}

// googleReadingUnusedSentenceOf says why the stored AI Studio reading is not
// used. A Google reading is never before a refill: its grants stack.
func googleReadingUnusedSentenceOf(reason string) string {
	switch reason {
	case client.CreditReadingOtherOrganization:
		return "Your AI Studio reading was for a different billing account, so it is not used."
	case client.CreditReadingTooOld:
		return "Your AI Studio reading is over 40 days old, older than the meter keeps, so it is not used."
	case client.CreditReadingFuture:
		return "Your AI Studio reading is dated in the future, so it is not used."
	case client.CreditReadingBaselineIncomplete:
		return "The saved baseline may combine earlier usage at different prices. Enter a new AI Studio reading after the next UTC midnight."
	case client.CreditReadingCredentialsChanged:
		return "This billing account's keys changed after your AI Studio reading, so it is not used. Enter a new one."
	}
	return "Your AI Studio reading is not used."
}
