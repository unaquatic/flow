package agent

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrNoSubscription reports a provider whose requests go with no
// subscription login, whose usage no limits bound: one with no account, or
// whose active account holds an API key.
var ErrNoSubscription = errors.New("no subscription")

// SubscriptionUsage is how much of the limits of a provider subscription an
// account has used, as the provider reports it.
type SubscriptionUsage struct {
	// Plan names the subscription's plan, such as "pro", or is empty when
	// the provider does not say.
	Plan string
	// Limits are the subscription's limits, the shortest window first.
	Limits []UsageLimit
}

// UsageLimit is one limit of a subscription: how much of what it allows in
// a window of time has been used.
type UsageLimit struct {
	// Name names the limit, such as "5h" or "Weekly".
	Name string
	// Used is the share of the limit used, in percent, from 0 to 100.
	Used float64
	// Resets is when the window starts afresh, or the zero time when the
	// provider does not say, as for a window that has not started.
	Resets time.Time
	// Disabled reports a limit the account has not turned on, such as
	// usage it may buy past its plan's limits, which it does not. Used
	// and Resets are then zero.
	Disabled bool
}

// UsageFlow is a LoginFlow whose provider reports the subscription usage of
// the accounts it signs in to.
type UsageFlow interface {
	// Usage returns the subscription usage of the account that a, an
	// OAuth authorization of the flow's, authorizes. A token the provider
	// rejects is a *ResponseError of status 401, so that Authorized
	// replaces it.
	Usage(ctx context.Context, a Authorization) (SubscriptionUsage, error)
}

// UsageProvider is a Provider whose requests go with a login of its own,
// rather than an account of flow's, such as an AmbientProvider's that a
// command runs, and that reports the subscription usage of that login.
type UsageProvider interface {
	Provider
	// SubscriptionUsage returns the subscription usage of the provider's
	// login. It reports ErrNoSubscription when there is no such login.
	SubscriptionUsage(ctx context.Context) (SubscriptionUsage, error)
}

// HasUsage reports whether Usage reports the subscription usage of provider
// t: whether its login flow is a UsageFlow and its active account holds an
// OAuth token. It refreshes no token.
func (s *Accounts) HasUsage(t ProviderID) (bool, error) {
	if _, ok := s.flows[t].(UsageFlow); !ok {
		return false, nil
	}
	accts, err := s.accounts(t)
	if err != nil {
		return false, err
	}
	sel, ok := accts.selected()
	if !ok {
		return false, nil
	}
	_, oauth := sel.cred.(OAuthToken)
	return oauth, nil
}

// Usage returns the subscription usage of the active account of provider t,
// as the UsageFlow of t's login flow reports it, with the account's OAuth
// token, which it refreshes as Authorize does, and replaces as Authorized
// does when the provider rejects it. It reports errors.ErrUnsupported when
// t's flow reports no usage, ErrNotAuthenticated when t has no account, and
// ErrNoSubscription when the active account holds an API key.
func (s *Accounts) Usage(ctx context.Context, t ProviderID) (SubscriptionUsage, error) {
	flow, ok := s.flows[t].(UsageFlow)
	if !ok {
		return SubscriptionUsage{}, fmt.Errorf("%s usage: %w", t, errors.ErrUnsupported)
	}
	return Authorized(ctx, s.For(t), func(a Authorization) (SubscriptionUsage, error) {
		if a.Kind != CredentialOAuth {
			return SubscriptionUsage{}, fmt.Errorf("%w: %s uses an API key", ErrNoSubscription, t)
		}
		return flow.Usage(ctx, a)
	})
}
