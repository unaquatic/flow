package backendflow

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/extension/protocol/internal/post"
)

// UsageURL is the endpoint of the backend that reports the subscription
// usage of an account this login signs in to.
const UsageURL = "https://chatgpt.com/backend-api/wham/usage"

var _ agent.UsageFlow = (*OAuth)(nil)

// Usage returns the subscription usage of the account auth authorizes, as
// ParseUsage reads it from o.UsageURL. A request that cannot be sent is a
// *agent.RequestError, and one the endpoint refuses a *agent.ResponseError
// of the provider ProviderID names.
func (o *OAuth) Usage(ctx context.Context, auth agent.Authorization) (agent.SubscriptionUsage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.UsageURL, nil)
	if err != nil {
		return agent.SubscriptionUsage{}, &agent.RequestError{Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+auth.Token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := post.Do(o.client(), string(ProviderID), req)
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

// UsageWindow is a window of a usage response, as ParseUsage reads it.
type UsageWindow struct {
	// UsedPercent is the share of the window used, in percent.
	UsedPercent float64 `json:"used_percent"`
	// LimitWindowSeconds is the window's length, in seconds.
	LimitWindowSeconds int64 `json:"limit_window_seconds"`
	// ResetAt is when the window resets, in seconds since the epoch, or
	// zero when the response does not say.
	ResetAt int64 `json:"reset_at"`
}

// ParseUsage decodes the body of a usage response: the account's plan, as
// plan_type, and under rate_limit the windows of its limits,
// primary_window and secondary_window, each the share of it used, in
// percent, as used_percent, its length in seconds, as
// limit_window_seconds, and when it resets, in seconds since the epoch, as
// reset_at. Each limit is named by the length of its window, as WindowName
// names it, and the shortest comes first, since which window is the
// primary one differs by plan. A window that is null or of no length is
// left out.
func ParseUsage(body []byte) (agent.SubscriptionUsage, error) {
	var r struct {
		PlanType  string `json:"plan_type"`
		RateLimit *struct {
			Primary   *UsageWindow `json:"primary_window"`
			Secondary *UsageWindow `json:"secondary_window"`
		} `json:"rate_limit"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return agent.SubscriptionUsage{}, fmt.Errorf("decode usage: %w", err)
	}
	u := agent.SubscriptionUsage{Plan: r.PlanType}
	if r.RateLimit == nil {
		return u, nil
	}
	var windows []UsageWindow
	for _, w := range []*UsageWindow{r.RateLimit.Primary, r.RateLimit.Secondary} {
		if w != nil && w.LimitWindowSeconds > 0 {
			windows = append(windows, *w)
		}
	}
	slices.SortStableFunc(windows, func(a, b UsageWindow) int { return cmp.Compare(a.LimitWindowSeconds, b.LimitWindowSeconds) })
	for _, w := range windows {
		l := agent.UsageLimit{Name: WindowName(time.Duration(w.LimitWindowSeconds) * time.Second), Used: w.UsedPercent}
		if w.ResetAt > 0 {
			l.Resets = time.Unix(w.ResetAt, 0)
		}
		u.Limits = append(u.Limits, l)
	}
	return u, nil
}

// WindowName returns the name of a limit whose window is d long: "Weekly"
// for a week, "Daily" for a day, its hours, rounded, for a shorter window,
// such as "5h", or its minutes under half an hour, such as "30m", and its
// days, rounded, for a longer one, such as "30d".
func WindowName(d time.Duration) string {
	const day = 24 * time.Hour
	switch {
	case d == 7*day:
		return "Weekly"
	case d == day:
		return "Daily"
	case d < 30*time.Minute:
		return fmt.Sprintf("%dm", int(d.Round(time.Minute)/time.Minute))
	case d < day:
		return fmt.Sprintf("%dh", int(d.Round(time.Hour)/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d.Round(day)/day))
	}
}
