package agent

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"
)

// usageFlow is a LoginFlow that reports the subscription usage of the
// tokens it was given, which it rejects as unauthorized when reject says.
type usageFlow struct {
	*fakeFlow
	// reject reports whether the provider rejects token.
	reject func(token string) bool
	// tokens are the tokens Usage was given, in order.
	tokens []string
}

func (f *usageFlow) Usage(_ context.Context, a Authorization) (SubscriptionUsage, error) {
	f.tokens = append(f.tokens, a.Token)
	if f.reject != nil && f.reject(a.Token) {
		return SubscriptionUsage{}, &ResponseError{Provider: string(testProviderA), StatusCode: http.StatusUnauthorized}
	}
	return SubscriptionUsage{Plan: a.Token, Limits: []UsageLimit{{Name: "5h", Used: 42}}}, nil
}

// TestUsage checks that Usage asks the flow for the usage of the active
// account's OAuth token, and that it reports an API key, no account, and a
// flow that reports no usage.
func TestUsage(t *testing.T) {
	later := time.Now().Add(time.Hour)
	tests := []struct {
		name    string
		key     APIKey
		entry   AuthEntry
		noUsage bool // the flow reports no usage
		want    string
		wantErr error
		has     bool
	}{
		{name: "oauth", entry: AuthEntry{Active: idWork, Accounts: map[AccountID]Credential{idWork: OAuthToken{Access: "tok", Expiry: later}}},
			want: "tok", has: true},
		{name: "api key", entry: AuthEntry{Active: idHome, Accounts: map[AccountID]Credential{idHome: APIKey("sk")}},
			wantErr: ErrNoSubscription},
		{name: "config key", key: "sk-config", wantErr: ErrNoSubscription},
		{name: "no account", wantErr: ErrNotAuthenticated},
		{name: "flow without usage", noUsage: true,
			entry:   AuthEntry{Active: idWork, Accounts: map[AccountID]Credential{idWork: OAuthToken{Access: "tok"}}},
			wantErr: errors.ErrUnsupported},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var flow LoginFlow = &usageFlow{fakeFlow: noRefresh(t)}
			if tt.noUsage {
				flow = noRefresh(t)
			}
			s := newAccounts(t, tt.key, flow)
			if tt.entry.Accounts != nil {
				store(t, s, tt.entry)
			}
			if has, err := s.HasUsage(testProviderA); err != nil || has != tt.has {
				t.Errorf("HasUsage = %v, %v; want %v", has, err, tt.has)
			}
			got, err := s.Usage(t.Context(), testProviderA)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Usage error = %v, want %v", err, tt.wantErr)
			}
			if got.Plan != tt.want {
				t.Errorf("Usage = %+v, want that of token %q", got, tt.want)
			}
		})
	}
}

// TestUsageRejected checks that Usage refreshes a token the provider
// rejects, saves it, and asks again with the new one.
func TestUsageRejected(t *testing.T) {
	refreshed := 0
	flow := &usageFlow{
		fakeFlow: &fakeFlow{refresh: func(context.Context, OAuthToken) (OAuthToken, error) {
			refreshed++
			return OAuthToken{Access: "new", Expiry: time.Now().Add(time.Hour)}, nil
		}},
		reject: func(token string) bool { return token == "old" },
	}
	s := newAccounts(t, "", flow)
	store(t, s, AuthEntry{Active: idWork, Accounts: map[AccountID]Credential{
		idWork: OAuthToken{Access: "old", Refresh: "r", Expiry: time.Now().Add(time.Hour)},
	}})
	got, err := s.Usage(t.Context(), testProviderA)
	if err != nil || got.Plan != "new" {
		t.Fatalf("Usage = %+v, %v; want that of the refreshed token", got, err)
	}
	if refreshed != 1 || !slices.Equal(flow.tokens, []string{"old", "new"}) {
		t.Errorf("refreshed %d times, asked with %q; want once, with old then new", refreshed, flow.tokens)
	}
	if tok := saved(t, s).Accounts[idWork].(OAuthToken); tok.Access != "new" {
		t.Errorf("saved token = %q, want the refreshed one", tok.Access)
	}
}
