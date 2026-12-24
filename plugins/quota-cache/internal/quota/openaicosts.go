package quota

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/protocol"
)

// OpenAI's cost report is not a CPA credential either. It is read with an
// Admin API key of the organization (sk-admin-…, created by an Owner with
// Usage API read access) that the operator puts in this plugin's own
// configuration, and it is scheduled like any other account under
// OpenAICostsProvider.
//
// Verified against OpenAI's API reference on 2026-12-18
// (developers.openai.com/api/reference/resources/admin/subresources/
// organization/subresources/usage/methods/costs.md), and against the live API
// on 2026-12-24:
//
//	GET https://api.openai.com/v1/organization/costs
//	    ?start_time=<Unix seconds, inclusive>&bucket_width=1d&limit=<1-180>
//	    [&project_ids=<id>]... [&page=<next_page>]
//	    Authorization: Bearer <admin key>
//	    -> {object:"page", data:[{start_time, end_time, results:[{amount:
//	       {value, currency:"usd"}, ...}]}], has_more, next_page}
//
// project_ids is repeated without brackets, as the reference's own curl
// example repeats an array parameter, and filters as sent. Buckets are whole
// UTC days, and every day of the window comes back, days without spend
// included; OpenAI's cookbook capture shows the day in progress too. The
// openai-organization response header names the organization as its other API
// responses do. Usage paid from credit grants is reported at its price, so
// the amounts are before credits are applied.
const (
	OpenAICostsProvider = client.ProviderOpenAICosts
	openAICostsURL      = "https://api.openai.com/v1/organization/costs"
	// openAICostsLimit is the most buckets one page may hold, the
	// reference's maximum: the MeterDays+1 days asked for fit on one page.
	openAICostsLimit = 180
	// openAICostsPages is the most pages one poll follows. A report still
	// saying has_more after them is not one this poll can read.
	openAICostsPages = 3
	// maxOpenAICostsUSD bounds a day's sum as written: an exact decimal of at
	// most 64 characters, the longest amount the credit state reads.
	maxOpenAICostsUSD = 64
)

// FetchOpenAICosts reads the daily cost of the organization the key belongs
// to, limited to projects when any is given, from 00:00 UTC client.MeterDays
// days before now's UTC day. It returns the report on Observation.OpenAICosts
// with a quota of only its schema and observed_at.
//
// Every bucket's amounts are summed exactly, adjustments below zero
// included, and kept as a decimal string; the currency must be usd. A bucket
// with an empty results is a day with no spend, but one with no results at
// all says nothing about its day. That, a bucket that is not one UTC day from
// 00:00, a repeated bucket, a page past the third, a body over the response
// limit, or anything that is not the documented shape fails the poll with
// ErrInvalidResponse, and the last good report stays up, marked failed.
//
// Like OpenRouter's, the legacy ObservedAt is left zero: there is no weekly
// window, and quota.observed_at dates the observation.
func FetchOpenAICosts(ctx context.Context, doer Doer, key string, projects []string, now time.Time) (Observation, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return Observation{}, ErrNoAccessToken
	}
	now = now.UTC()
	start := client.MeterDayStart(now).Add(-client.MeterDays * 24 * time.Hour)
	query := openAICostsURL + "?start_time=" + strconv.FormatInt(start.Unix(), 10) + "&bucket_width=1d&limit=" + strconv.Itoa(openAICostsLimit)
	for _, project := range projects {
		query += "&project_ids=" + url.QueryEscape(project)
	}
	days := map[int64]*big.Rat{}
	organization, page := "", ""
	for n := 0; ; n++ {
		if n == openAICostsPages {
			return Observation{}, ErrInvalidResponse
		}
		target := query
		if page != "" {
			target += "&page=" + url.QueryEscape(page)
		}
		response, err := doer.HTTPDo(ctx, protocol.HostHTTPRequest{
			Method: "GET",
			URL:    target,
			Headers: map[string][]string{
				"Authorization": {"Bearer " + key},
				"Accept":        {"application/json"},
			},
		})
		if err != nil {
			return Observation{}, err
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return Observation{}, HTTPStatusError{StatusCode: response.StatusCode}
		}
		if len(response.Body) > maxResponseBytes {
			return Observation{}, ErrInvalidResponse
		}
		if n == 0 {
			// "" when absent or unreadable: the report then names no
			// organization, and the credit state matches it by elimination.
			organization, _ = client.NormalizeOpenAIOrganization(http.Header(response.Headers).Get("openai-organization"))
		}
		next, err := readOpenAICostsPage(response.Body, start, days)
		if err != nil {
			return Observation{}, err
		}
		if next == "" {
			break
		}
		page = next
	}
	report := &client.OpenAICostReport{
		Organization: organization,
		Projects:     append([]string{}, projects...),
		StartingAt:   start,
		FetchedAt:    now,
		Days:         make([]client.OpenAICostDay, 0, len(days)),
	}
	for at, sum := range days {
		usd, ok := exactDecimalText(sum)
		if !ok {
			return Observation{}, ErrInvalidResponse
		}
		report.Days = append(report.Days, client.OpenAICostDay{StartingAt: time.Unix(at, 0).UTC(), USD: usd})
	}
	sort.Slice(report.Days, func(i, j int) bool { return report.Days[i].StartingAt.Before(report.Days[j].StartingAt) })
	return Observation{
		Provider:    OpenAICostsProvider,
		Quota:       &client.Quota{Schema: 1, ObservedAt: now},
		OpenAICosts: report,
	}, nil
}

// openAICostsPage is one page of the cost report, as much of it as is read.
// Every other field is ignored, and a missing optional one is null: a bucket's
// end_time is "" then, and its results nil.
type openAICostsPage struct {
	Data *[]struct {
		StartTime json.Number `json:"start_time"`
		EndTime   json.Number `json:"end_time"`
		Results   *[]struct {
			Amount *struct {
				Value    json.Number `json:"value"`
				Currency string      `json:"currency"`
			} `json:"amount"`
		} `json:"results"`
	} `json:"data"`
	HasMore  bool    `json:"has_more"`
	NextPage *string `json:"next_page"`
}

// readOpenAICostsPage adds one page's buckets from start on into days, keyed
// by their start in Unix seconds, and returns the next page's cursor, "" when
// there is none.
func readOpenAICostsPage(body []byte, start time.Time, days map[int64]*big.Rat) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var page openAICostsPage
	if decoder.Decode(&page) != nil || page.Data == nil {
		return "", ErrInvalidResponse
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF {
		return "", ErrInvalidResponse
	}
	for _, bucket := range *page.Data {
		at, err := strconv.ParseInt(bucket.StartTime.String(), 10, 64)
		if err != nil || at%86400 != 0 || bucket.Results == nil {
			return "", ErrInvalidResponse
		}
		if end := bucket.EndTime.String(); end != "" && end != strconv.FormatInt(at+86400, 10) {
			return "", ErrInvalidResponse
		}
		sum := new(big.Rat)
		for _, result := range *bucket.Results {
			if result.Amount == nil || !strings.EqualFold(result.Amount.Currency, "usd") {
				return "", ErrInvalidResponse
			}
			value, ok := exactDecimal(result.Amount.Value)
			if !ok {
				return "", ErrInvalidResponse
			}
			sum.Add(sum, value)
		}
		if at < start.Unix() {
			continue
		}
		if _, seen := days[at]; seen {
			return "", ErrInvalidResponse
		}
		days[at] = sum
	}
	if !page.HasMore {
		return "", nil
	}
	if page.NextPage == nil || *page.NextPage == "" {
		return "", ErrInvalidResponse
	}
	return *page.NextPage, nil
}

// exactDecimal is a JSON number as the exact amount it writes, negative
// included, and false for one that is no finite decimal of at most 64
// characters.
func exactDecimal(n json.Number) (*big.Rat, bool) {
	text := n.String()
	if len(text) == 0 || len(text) > 64 || !decimalValue.MatchString(text) {
		return nil, false
	}
	// A number JSON encoders write with an exponent, 1.2e-05, is exact too.
	// One past 64 places either way is no amount, and an exact value of it
	// would be a number with as many digits as the exponent says.
	if at := strings.IndexAny(text, "eE"); at >= 0 {
		exponent, err := strconv.Atoi(text[at+1:])
		if err != nil || exponent < -maxOpenAICostsUSD || exponent > maxOpenAICostsUSD {
			return nil, false
		}
	}
	return new(big.Rat).SetString(text)
}

// exactDecimalText writes a sum of decimals exactly, with as many decimal
// places as it needs and no more: "0", "0.1", "-2.5". False when that is
// over maxOpenAICostsUSD characters.
func exactDecimalText(r *big.Rat) (string, bool) {
	// A sum of decimals has a denominator of twos and fives only, and needs
	// as many decimal places as the larger count.
	denominator := new(big.Int).Set(r.Denom())
	places := 0
	for _, factor := range []int64{2, 5} {
		count, divisor, remainder := 0, big.NewInt(factor), new(big.Int)
		for {
			quotient, mod := new(big.Int).QuoRem(denominator, divisor, remainder)
			if mod.Sign() != 0 {
				break
			}
			denominator, count = quotient, count+1
		}
		places = max(places, count)
	}
	if denominator.Cmp(big.NewInt(1)) != 0 || places > maxOpenAICostsUSD {
		return "", false
	}
	text := r.FloatString(places)
	if len(text) > maxOpenAICostsUSD {
		return "", false
	}
	return text, true
}
