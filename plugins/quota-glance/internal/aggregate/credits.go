package aggregate

import (
	"math/big"
	"strconv"
	"strings"
)

// Units a Credits figure is reported in.
const (
	creditsUnitCredits = "credits"
	creditsUnitUSD     = "usd"
)

// accountCreditsOf reads the one balance each provider reports as money the
// account can spend beyond its windows, and is nil for every other provider and
// whenever that balance is absent.
//
// Each provider names a different entry, and only that entry: Codex reports its
// credit balance under "credits", and Grok its prepaid dollars under "prepaid".
// Grok's other balances are monthly allowance and an on-demand cap, which are
// limits rather than money held, and printing one of them as "credit" would be
// a figure with the wrong meaning.
//
// It reads the last successful observation, stale or not, as the reset count
// does: a balance moves when the operator spends, and the credential's status
// already says how old the poll is.
func accountCreditsOf(r record) *Credits {
	if !r.hasEntry || r.entry.Quota == nil {
		return nil
	}
	switch r.identity.Provider {
	case "codex":
		balance, ok := r.entry.Quota.Balances["credits"]
		if !ok || balance.Unit != creditsUnitCredits {
			return nil
		}
		if balance.Unlimited != nil && *balance.Unlimited {
			return &Credits{Display: "Unlimited", Unlimited: true, Unit: creditsUnitCredits}
		}
		return finiteCredits(balance.Remaining, creditsUnitCredits)
	case "xai":
		balance, ok := r.entry.Quota.Balances["prepaid"]
		if !ok || balance.Unit != "usd_cents" {
			return nil
		}
		return finiteCredits(balance.Remaining, creditsUnitUSD)
	}
	return nil
}

// A short exponent can expand to an enormous comparison string. Bound the
// work before parsing and omit unsupported balances instead of rounding them
// to zero. The final bound applies after the conversion from cents.
func finiteCredits(text, unit string) *Credits {
	const maxPlaces = 1024
	if i := strings.IndexAny(text, "eEpP"); i >= 0 {
		// At most 64 input digits can cancel part of a negative exponent.
		if exp, err := strconv.Atoi(text[i+1:]); err != nil || exp < -maxPlaces-64 {
			return nil
		}
	}
	amount, ok := amountOf(text)
	if !ok {
		return nil
	}
	minPlaces, format := 0, creditsTextOf
	if unit == creditsUnitUSD {
		amount.Quo(amount, big.NewRat(100, 1))
		minPlaces, format = 2, moneyOf
	}
	places, exact := amount.FloatPrec()
	if !exact || places > maxPlaces {
		return nil
	}
	return &Credits{Display: format(amount), Amount: amount.FloatString(max(places, minPlaces)), Unit: unit}
}

// creditsTextOf prints a credit balance the way the dashboard shows it:
// thousands grouped, at most two decimals rounded half away from zero, and
// trailing zeros dropped, so 57706.149 is "57,706.15", 120.50 is "120.5", and
// anything that rounds to nothing is "0" rather than "0.00" or "-0".
//
// Credits are not money and carry no currency symbol. They are counted rather
// than priced, so a balance of 100 reads "100", not "100.00".
func creditsTextOf(amount *big.Rat) string {
	text := amount.FloatString(2)
	negative := strings.HasPrefix(text, "-")
	whole, fraction, _ := strings.Cut(strings.TrimPrefix(text, "-"), ".")
	fraction = strings.TrimRight(fraction, "0")
	text = groupThousands(whole)
	if fraction != "" {
		text += "." + fraction
	}
	if negative && text != "0" {
		return "-" + text
	}
	return text
}

// groupThousands puts a comma between every three digits of an unsigned whole
// number, counting from the right.
func groupThousands(whole string) string {
	grouped := make([]byte, 0, len(whole)+len(whole)/3)
	for i := range len(whole) {
		if i > 0 && (len(whole)-i)%3 == 0 {
			grouped = append(grouped, ',')
		}
		grouped = append(grouped, whole[i])
	}
	return string(grouped)
}
