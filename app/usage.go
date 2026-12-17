package app

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/unaquatic/flow/agent"
)

// ProviderUsage is the subscription usage of one provider, as
// Accounts.Usages reports it.
type ProviderUsage struct {
	// Provider is the provider.
	Provider agent.ProviderID
	// Usage is the usage of its subscription, when Err is nil.
	Usage agent.SubscriptionUsage
	// Err is why its usage could not be read.
	Err error
}

// Usages returns the subscription usage of each registered provider whose
// requests go with a subscription login, in ID order: that of its active
// account, for a provider whose login flow reports it, as
// agent.Accounts.Usage reads it, and that of its own login, for an
// agent.UsageProvider, unless it is an agent.AmbientProvider whose
// credentials the environment lacks. It asks every provider at once, and
// returns once each has answered, or failed as ctx ended. A provider whose
// usage could not be read has its Err set; one that reports
// agent.ErrNoSubscription, as for an account that holds an API key, is left
// out.
func (c Accounts) Usages(ctx context.Context) []ProviderUsage {
	type ask struct {
		provider agent.ProviderID
		read     func(context.Context) (agent.SubscriptionUsage, error)
	}
	var asks []ask
	for _, t := range c.Providers() {
		has, err := c.app.accounts.HasUsage(t)
		switch {
		case err != nil:
			asks = append(asks, ask{t, func(context.Context) (agent.SubscriptionUsage, error) { return agent.SubscriptionUsage{}, err }})
		case has:
			asks = append(asks, ask{t, func(ctx context.Context) (agent.SubscriptionUsage, error) { return c.app.accounts.Usage(ctx, t) }})
		default:
			if p, ok := c.UsageProvider(t); ok {
				asks = append(asks, ask{t, p.SubscriptionUsage})
			}
		}
	}
	out := make([]ProviderUsage, len(asks))
	var wg sync.WaitGroup
	for i, a := range asks {
		wg.Go(func() {
			u, err := a.read(ctx)
			out[i] = ProviderUsage{Provider: a.provider, Usage: u, Err: err}
		})
	}
	wg.Wait()
	return slices.DeleteFunc(out, func(u ProviderUsage) bool { return errors.Is(u.Err, agent.ErrNoSubscription) })
}

// UsageProvider returns registered provider t as an agent.UsageProvider,
// and reports whether it is one whose credentials, when it is an
// agent.AmbientProvider, the environment holds.
func (c Accounts) UsageProvider(t agent.ProviderID) (agent.UsageProvider, bool) {
	p, ok := c.app.providers.Get(t)
	if !ok {
		return nil, false
	}
	up, ok := p.(agent.UsageProvider)
	if !ok {
		return nil, false
	}
	if a, ok := p.(agent.AmbientProvider); ok && !a.AmbientCredentials() {
		return nil, false
	}
	return up, true
}
