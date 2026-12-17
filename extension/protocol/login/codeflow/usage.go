package codeflow

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/extension/protocol/internal/post"
)

// UsageURL is the endpoint that reports the subscription usage of an
// account this login signs in to.
const UsageURL = "https://api.anthropic.com/api/oauth/usage"

const (
	// usageBeta is the beta that the usage endpoint takes OAuth tokens
	// under.
	usageBeta = "oauth-2025-04-20"
	// usageUserAgent identifies the client to the usage endpoint, which
	// throttles other clients hard.
	usageUserAgent = "claude-code/2.1.326"
)

var _ agent.UsageFlow = (*OAuth)(nil)

// Usage returns the subscription usage of the account auth authorizes, as
// FetchUsage reads it from a.UsageURL.
func (a *OAuth) Usage(ctx context.Context, auth agent.Authorization) (agent.SubscriptionUsage, error) {
	return FetchUsage(ctx, a.client(), a.UsageURL, auth.Token)
}

// FetchUsage returns the subscription usage of the account whose OAuth
// access token is token, as ParseUsage reads it from the endpoint at url,
// UsageURL or a test's, which client asks. A request that cannot be sent
// is a *agent.RequestError, and one the endpoint refuses a
// *agent.ResponseError of the provider ProviderID names.
func FetchUsage(ctx context.Context, client *http.Client, url, token string) (agent.SubscriptionUsage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return agent.SubscriptionUsage{}, &agent.RequestError{Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Anthropic-Beta", usageBeta)
	req.Header.Set("User-Agent", usageUserAgent)
	resp, err := post.Do(client, string(ProviderID), req)
	if err != nil {
		return agent.SubscriptionUsage{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return agent.SubscriptionUsage{}, &agent.ResponseParseError{Err: err}
	}
	u, err := ParseUsage(body)
	if err != nil {
		return agent.SubscriptionUsage{}, &agent.ResponseParseError{Err: err}
	}
	return u, nil
}

// ExtraUsageName names the limit of the usage an account may buy past its
// plan's limits.
const ExtraUsageName = "Extra usage"

// Limit is an entry of the limits list of a usage response, as ParseUsage
// reads it.
type Limit struct {
	// Kind is what the limit bounds, such as session, weekly_all, or
	// weekly_scoped for one scoped to a model.
	Kind string `json:"kind"`
	// Group is the window the limit is of, such as session or weekly.
	Group string `json:"group"`
	// Percent is the share of the limit used, in percent, rounded to a
	// whole number as the endpoint reports it. Nil is none used.
	Percent *float64 `json:"percent"`
	// ResetsAt is when the window resets, in RFC 3339 form, or nil when
	// it has not started.
	ResetsAt *string `json:"resets_at"`
	// Scope is what a scoped limit bounds, or nil for one of all models.
	Scope *struct {
		// Model is the model the limit bounds, by the name the endpoint
		// shows it by.
		Model *struct {
			DisplayName string `json:"display_name"`
		} `json:"model"`
	} `json:"scope"`
	// ScopeKey names what a scoped limit bounds, in snake_case, such as
	// model_x.
	ScopeKey string `json:"scope_key"`
}

// AllModels is the scope of a limit over all models, as in "Current week
// (all models)".
const AllModels = "all models"

// Name returns the name of l, as LimitName gives it of its group: scoped
// to the model it bounds, by the model's name, or by its scope key's words,
// each capitalized, when the endpoint names no model, such as "Current
// week (Model X)"; to AllModels when its kind, such as weekly_all, ends in
// _all; and to nothing otherwise, as "Current session" is.
func (l Limit) Name() string {
	scope := ""
	if l.Scope != nil && l.Scope.Model != nil {
		scope = strings.TrimSpace(l.Scope.Model.DisplayName)
	}
	if scope == "" && l.ScopeKey != "" {
		scope = Words(l.ScopeKey)
	}
	if scope == "" && strings.HasSuffix(l.Kind, "_all") {
		scope = AllModels
	}
	return LimitName(cmp.Or(l.Group, l.Kind), scope)
}

// LimitName returns the name of a limit for group and scope: "Current",
// the window noun from WindowNoun, and scope in parentheses when
// non-empty, such as "Current session", "Current week (all models)" or
// "Current week (Model X)".
func LimitName(group, scope string) string {
	name := "Current " + WindowNoun(group)
	if scope == "" {
		return name
	}
	return name + " (" + scope + ")"
}

// WindowNoun returns the noun for a window group: "session" for session,
// "week" for weekly, "day" for daily, "month" for monthly, and the group's
// words otherwise.
func WindowNoun(group string) string {
	switch group {
	case "weekly":
		return "week"
	case "daily":
		return "day"
	case "monthly":
		return "month"
	}
	return strings.Join(strings.FieldsFunc(group, func(r rune) bool { return r == '_' }), " ")
}

// Words returns key, a word or words in snake_case, as words apart, each
// capitalized, such as "Model X" of model_x.
func Words(key string) string {
	words := strings.FieldsFunc(key, func(r rune) bool { return r == '_' })
	for i, w := range words {
		r, size := utf8.DecodeRuneInString(w)
		words[i] = string(unicode.ToUpper(r)) + w[size:]
	}
	return strings.Join(words, " ")
}

// UsageWindow is a window of a usage response, under the key that names
// it, as ParseUsage reads it: the form the endpoint reported limits in
// before its limits list, which it still reports beside it.
type UsageWindow struct {
	// Utilization is the share of the window used, in percent, or nil
	// when the account's plan has no such window.
	Utilization *float64 `json:"utilization"`
	// ResetsAt is when the window resets, in RFC 3339 form, or nil when
	// it has not started.
	ResetsAt *string `json:"resets_at"`
}

// ExtraUsage is the usage an account may buy past its plan's limits, as a
// usage response reports it: as spend, and before that as extra_usage,
// whose fields this holds as well.
type ExtraUsage struct {
	// Enabled reports whether the account buys it, as spend says.
	Enabled *bool `json:"enabled"`
	// Percent is the share of its allowance used, in percent, as spend
	// says, or nil when it has none.
	Percent *float64 `json:"percent"`
	// IsEnabled reports whether the account buys it, as extra_usage says.
	IsEnabled *bool `json:"is_enabled"`
	// Utilization is the share of its allowance used, in percent, as
	// extra_usage says, or nil when it has none.
	Utilization *float64 `json:"utilization"`
}

// Limit returns e as the limit ExtraUsageName names, and reports whether it
// is one: a disabled limit while the account does not buy extra usage, and
// otherwise the share of its allowance used, as spend or extra_usage
// reports them. It is none when e says neither, or the account buys it with
// no allowance.
func (e ExtraUsage) Limit() (agent.UsageLimit, bool) {
	enabled, used := cmp.Or(e.Enabled, e.IsEnabled), cmp.Or(e.Percent, e.Utilization)
	switch {
	case enabled == nil:
		return agent.UsageLimit{}, false
	case !*enabled:
		return agent.UsageLimit{Name: ExtraUsageName, Disabled: true}, true
	case used == nil:
		return agent.UsageLimit{}, false
	}
	return agent.UsageLimit{Name: ExtraUsageName, Used: *used}, true
}

// ParseUsage decodes a usage response. Its limits list holds an entry for
// each limit of the account's plan, named as Limit.Name names them and in
// the endpoint's order: the session's, the week's of all models, and then
// the week's of each model with its own limit, scoped to it. A response
// without the list, as from before the endpoint had one, holds each limit
// as a UsageWindow under the key that names it, as WindowName gives its
// name, in that order. After them comes the extra usage, as
// ExtraUsage.Limit gives it from spend, or else from extra_usage. The
// response names no plan.
func ParseUsage(body []byte) (agent.SubscriptionUsage, error) {
	var r struct {
		Limits     []json.RawMessage `json:"limits"`
		Spend      *ExtraUsage       `json:"spend"`
		ExtraUsage *ExtraUsage       `json:"extra_usage"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return agent.SubscriptionUsage{}, fmt.Errorf("decode usage: %w", err)
	}
	var u agent.SubscriptionUsage
	if len(r.Limits) > 0 {
		u.Limits = ParseLimits(r.Limits)
	} else {
		limits, err := ParseWindows(body)
		if err != nil {
			return agent.SubscriptionUsage{}, err
		}
		u.Limits = limits
	}
	for _, extra := range []*ExtraUsage{r.Spend, r.ExtraUsage} {
		if extra == nil {
			continue
		}
		if l, ok := extra.Limit(); ok {
			u.Limits = append(u.Limits, l)
			break
		}
	}
	return u, nil
}

// ParseLimits converts the entries of a usage response's limits list to
// UsageLimits, in order, named as Limit.Name names them. An entry with no
// percent has none used, and an entry that is not a Limit is skipped.
func ParseLimits(entries []json.RawMessage) []agent.UsageLimit {
	var limits []agent.UsageLimit
	for _, msg := range entries {
		var l Limit
		if json.Unmarshal(msg, &l) != nil || cmp.Or(l.Group, l.Kind) == "" {
			continue
		}
		limit := agent.UsageLimit{Name: l.Name(), Resets: resetTime(l.ResetsAt)}
		if l.Percent != nil {
			limit.Used = *l.Percent
		}
		limits = append(limits, limit)
	}
	return limits
}

// ParseWindows returns the limits a usage response holds as a UsageWindow
// under the key that names each, as WindowName gives its name: the window
// of five hours, five_hour, the one of a week, seven_day, and the one of a
// week of each model with a limit of its own, such as seven_day_model_x, in
// that order, the models' by key. A window whose utilization is null, as
// for a plan without it, and a key of another shape, are left out.
func ParseWindows(body []byte) ([]agent.UsageLimit, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode usage: %w", err)
	}
	type keyed struct {
		key   string
		limit agent.UsageLimit
	}
	var found []keyed
	for key, msg := range raw {
		name, ok := WindowName(key)
		if !ok {
			continue
		}
		var w UsageWindow
		if json.Unmarshal(msg, &w) != nil || w.Utilization == nil {
			continue
		}
		found = append(found, keyed{key, agent.UsageLimit{Name: name, Used: *w.Utilization, Resets: resetTime(w.ResetsAt)}})
	}
	slices.SortFunc(found, func(a, b keyed) int {
		return cmp.Or(cmp.Compare(windowRank(a.key), windowRank(b.key)), strings.Compare(a.key, b.key))
	})
	var limits []agent.UsageLimit
	for _, k := range found {
		limits = append(limits, k.limit)
	}
	return limits, nil
}

// resetTime returns the time at, in RFC 3339 form, names, or the zero time
// when at is nil or of another form.
func resetTime(at *string) time.Time {
	if at == nil {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, *at)
	if err != nil {
		return time.Time{}
	}
	return t
}

// The keys of a usage response that WindowName names.
const (
	fiveHourKey  = "five_hour"
	sevenDayKey  = "seven_day"
	modelWeekKey = sevenDayKey + "_"
)

// WindowName returns the name of the limit a usage response holds under
// key, as a UsageWindow, as LimitName gives it of the limits list's entry
// of the same limit, and reports whether key holds one: "Current session"
// for five_hour, "Current week (all models)" for seven_day, and "Current
// week" and the model's words, each capitalized, for the weekly window of a
// model, such as "Current week (Model X)" for seven_day_model_x.
func WindowName(key string) (string, bool) {
	switch key {
	case fiveHourKey:
		return LimitName("session", ""), true
	case sevenDayKey:
		return LimitName("weekly", AllModels), true
	}
	model, ok := strings.CutPrefix(key, modelWeekKey)
	if !ok || strings.Trim(model, "_") == "" {
		return "", false
	}
	return LimitName("weekly", Words(model)), true
}

// windowRank orders the limits ParseWindows reads by the key that holds
// each.
func windowRank(key string) int {
	switch key {
	case fiveHourKey:
		return 0
	case sevenDayKey:
		return 1
	default:
		return 2
	}
}
