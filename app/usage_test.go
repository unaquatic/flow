package app

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/unaquatic/catalog/gateway"
	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/agent/agenttest"
	"github.com/unaquatic/flow/internal/catalog"
)

// usageTestFlow is a login flow that reports the usage of the subscription
// of a token as a plan named after it, and fails for the token "down".
type usageTestFlow struct{ noLogin }

func (usageTestFlow) Usage(_ context.Context, a agent.Authorization) (agent.SubscriptionUsage, error) {
	if a.Token == "down" {
		return agent.SubscriptionUsage{}, errors.New("usage endpoint down")
	}
	return agent.SubscriptionUsage{Plan: a.Token}, nil
}

// usageTestProvider is a provider whose requests go with a login of its
// own, which reports usage and err, and which the environment authorizes
// when ambient is set.
type usageTestProvider struct {
	agenttest.Provider
	ambient bool
	usage   agent.SubscriptionUsage
	err     error
}

func (p usageTestProvider) AmbientCredentials() bool { return p.ambient }

func (p usageTestProvider) SubscriptionUsage(context.Context) (agent.SubscriptionUsage, error) {
	return p.usage, p.err
}

// TestUsages checks that Usages reads the usage of the subscription of each
// provider's active login account, and of each provider whose own login
// reports it, in ID order, and leaves out the providers with no
// subscription.
func TestUsages(t *testing.T) {
	store := agent.AuthFile{Dir: t.TempDir()}
	save := func(pt agent.ProviderID, c agent.Credential) {
		t.Helper()
		id := agent.NewAccountID()
		err := store.Update(t.Context(), pt, func(e *agent.AuthEntry) error {
			e.Accounts[id], e.Active = c, id
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// provider-a's login reports its usage, provider-b's holds an API key,
	// provider-c's reports none as it fails, provider-d has no account,
	// and gw's login reports no usage at all.
	save(providerA, agent.OAuthToken{Access: "plan-a"})
	save(providerB, agent.APIKey("sk-b"))
	save("provider-c", agent.OAuthToken{Access: "down"})
	save("gw", agent.OAuthToken{Access: "plan-gw"})
	flows := map[agent.ProviderID]agent.LoginFlow{
		providerA: usageTestFlow{}, providerB: usageTestFlow{}, "provider-c": usageTestFlow{}, "provider-d": usageTestFlow{},
		"gw": noLogin{},
	}
	var providers []agent.Provider
	for _, id := range []agent.ProviderID{providerA, providerB, "provider-c", "provider-d", "gw"} {
		providers = append(providers, agenttest.Provider{ID: id})
	}
	// provider-u's own login reports its usage, provider-v has none,
	// provider-w's credentials are not in the environment, and
	// provider-x's login fails.
	providers = append(providers,
		usageTestProvider{Provider: agenttest.Provider{ID: "provider-u"}, ambient: true, usage: agent.SubscriptionUsage{Plan: "plan-u"}},
		usageTestProvider{Provider: agenttest.Provider{ID: "provider-v"}, ambient: true, err: fmt.Errorf("%w: logged out", agent.ErrNoSubscription)},
		usageTestProvider{Provider: agenttest.Provider{ID: "provider-w"}, usage: agent.SubscriptionUsage{Plan: "plan-w"}},
		usageTestProvider{Provider: agenttest.Provider{ID: "provider-x"}, ambient: true, err: errors.New("login expired")},
	)
	a := &App{
		accounts:  agent.NewAccounts(agent.AccountsConfig{Store: store, Flows: flows}),
		providers: agent.NewProviders(agent.ProviderOptions{Catalog: catalog.NewStore(gateway.StoreOptions{Dir: t.TempDir()})}, providers...),
	}

	got := a.Accounts().Usages(t.Context())
	want := []struct {
		provider agent.ProviderID
		plan     string
		err      string
	}{
		{provider: providerA, plan: "plan-a"},
		{provider: "provider-c", err: "usage endpoint down"},
		{provider: "provider-u", plan: "plan-u"},
		{provider: "provider-x", err: "login expired"},
	}
	if len(got) != len(want) {
		t.Fatalf("Usages = %+v, want %d providers", got, len(want))
	}
	for i, w := range want {
		g := got[i]
		gotErr := ""
		if g.Err != nil {
			gotErr = g.Err.Error()
		}
		if g.Provider != w.provider || g.Usage.Plan != w.plan || gotErr != w.err {
			t.Errorf("Usages[%d] = %s %+v %v, want %s of plan %q, error %q", i, g.Provider, g.Usage, g.Err, w.provider, w.plan, w.err)
		}
	}
}
