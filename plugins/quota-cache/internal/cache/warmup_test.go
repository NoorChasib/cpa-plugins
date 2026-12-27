package cache

import (
	"errors"
	"testing"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

func TestWarmupRefreshRespectsSpacingAndPollBackoff(t *testing.T) {
	c, fetcher, options := fixture(t)
	key := client.Key("claude", "one")
	step(t, c, fetcher.now)
	if !c.RequestPoll(key, fetcher.now) {
		t.Fatal("targeted refresh refused")
	}
	step(t, c, fetcher.now.Add(time.Second))
	if fetcher.calls != 1 {
		t.Fatal("warm-up refresh bypassed global request spacing")
	}
	fetcher.failure = errors.New("provider unavailable")
	step(t, c, fetcher.now.Add(options.Spacing))
	if c.RequestPoll(key, fetcher.now.Add(options.Spacing)) {
		t.Fatal("warm-up refresh bypassed failed-poll backoff")
	}
	if c.RoundRemaining() != 0 {
		t.Fatal("one warm-up started an all-account reset round")
	}
}

func TestWarmupRefreshSurvivesScheduleChange(t *testing.T) {
	for _, interval := range []time.Duration{15 * time.Minute, 30 * time.Minute} {
		t.Run(interval.String(), func(t *testing.T) {
			c, f, options := fixture(t)
			f.accounts = append(f.accounts, Account{Provider: "claude", AuthIndex: "two"})
			step(t, c, f.now)
			step(t, c, f.now.Add(options.Spacing))
			key, sibling := client.Key("claude", "one"), client.Key("claude", "two")
			before := c.data.Entries[sibling]
			now := f.now.Add(options.Spacing)
			if !c.RequestPoll(key, now) || c.RoundRemaining() != 0 || c.data.Entries[sibling].NextAttempt != before.NextAttempt {
				t.Fatal("request must target only the warmed credential")
			}
			spacing := 2 * options.Spacing
			c.SetSchedule(interval, spacing)
			step(t, c, now.Add(options.Spacing))
			if f.calls != 2 {
				t.Fatal("bypassed longer spacing")
			}
			step(t, c, now.Add(spacing))
			step(t, c, now.Add(2*spacing))
			s := load(t, options.Path)
			if f.calls != 3 || !s.Entries[key].LastAttempt.Equal(now.Add(spacing)) || !s.Entries[sibling].LastAttempt.Equal(before.LastAttempt) || c.RoundRemaining() != 0 {
				t.Fatalf("only the warmed credential should be polled at the next slot: calls=%d entries=%+v", f.calls, s.Entries)
			}
		})
	}
}
