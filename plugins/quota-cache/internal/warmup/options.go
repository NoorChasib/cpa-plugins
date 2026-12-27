// Package warmup primes idle Claude subscription windows with one short request
// CPA sends through the account it already holds. The plugin never reads,
// copies or routes the account's OAuth token for it.
package warmup

import (
	"errors"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // CPA containers need not install a system timezone database.
)

const DefaultModel = "claude-haiku-5-5"

type Options struct {
	Enabled                        bool
	Model, Effort, Hours, Timezone string
	Spacing                        time.Duration
	allowlist                      map[string]bool
	location                       *time.Location
	start, end                     int
}

// An omitted list preserves existing installations. An explicitly empty
// list permits nobody. Configure replaces the map, never mutating a live one.
func (o *Options) SetAllowlist(value string) error {
	allowed := make(map[string]bool)
	if strings.TrimSpace(value) != "" {
		for _, item := range strings.Split(value, ",") {
			email := strings.ToLower(strings.TrimSpace(item))
			address, err := mail.ParseAddress(email)
			if err != nil || address.Address != email || strings.Contains(email, "*") {
				return errors.New("warmup-allowlist requires comma-separated full email addresses")
			}
			allowed[email] = true
		}
	}
	o.allowlist = allowed
	return nil
}

func (o Options) allows(email string) bool {
	return o.allowlist == nil || o.allowlist[strings.ToLower(strings.TrimSpace(email))]
}

func Defaults() Options {
	return Options{Model: DefaultModel, Effort: "low", Hours: "00:00-24:00", Timezone: "UTC", Spacing: 10 * time.Second}
}

var modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
var clockTime = regexp.MustCompile(`^[0-9]{2}:[0-9]{2}$`)
var authIndex = regexp.MustCompile(`^[0-9a-f]{16}$`)

func (o Options) Validate() (Options, error) {
	invalid := errors.New("invalid warm-up model, effort, hours or timezone")
	if !modelName.MatchString(o.Model) || o.Spacing < time.Second {
		return o, invalid
	}
	switch o.Effort {
	case "low", "medium", "high", "xhigh", "max":
	default:
		return o, invalid
	}
	parts := strings.Split(o.Hours, "-")
	if len(parts) != 2 {
		return o, invalid
	}
	minute := func(value string, end bool) (int, bool) {
		if end && value == "24:00" {
			return 1440, true
		}
		if !clockTime.MatchString(value) {
			return 0, false
		}
		h, _ := strconv.Atoi(value[:2])
		m, _ := strconv.Atoi(value[3:])
		return h*60 + m, h < 24 && m < 60
	}
	var a, b bool
	o.start, a = minute(parts[0], false)
	o.end, b = minute(parts[1], true)
	var err error
	o.location, err = time.LoadLocation(o.Timezone)
	if !a || !b || o.start == o.end || err != nil {
		return o, invalid
	}
	return o, nil
}

func (o Options) withinHours(now time.Time) bool {
	local := now.In(o.location)
	minute := local.Hour()*60 + local.Minute()
	if o.start < o.end {
		return minute >= o.start && minute < o.end
	}
	return minute >= o.start || minute < o.end
}
