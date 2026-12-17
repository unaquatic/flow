package backendflow

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/unaquatic/flow/agent"
)

func TestParseUsage(t *testing.T) {
	tests := []struct {
		name string
		body string
		want agent.SubscriptionUsage
	}{
		{
			name: "both windows",
			body: `{"plan_type":"plus","rate_limit":{"allowed":true,"limit_reached":false,
				"primary_window":{"used_percent":6,"limit_window_seconds":18000,"reset_after_seconds":100,"reset_at":1738300000},
				"secondary_window":{"used_percent":24.5,"limit_window_seconds":604800,"reset_at":1738900000}},
				"credits":{"has_credits":false,"unlimited":false,"balance":"0"}}`,
			want: agent.SubscriptionUsage{Plan: "plus", Limits: []agent.UsageLimit{
				{Name: "5h", Used: 6, Resets: time.Unix(1738300000, 0)},
				{Name: "Weekly", Used: 24.5, Resets: time.Unix(1738900000, 0)},
			}},
		},
		{
			// A plan whose primary window is the longer one lists it last.
			name: "primary window longer",
			body: `{"plan_type":"free","rate_limit":{
				"primary_window":{"used_percent":50,"limit_window_seconds":604800,"reset_at":0},
				"secondary_window":{"used_percent":10,"limit_window_seconds":86400}}}`,
			want: agent.SubscriptionUsage{Plan: "free", Limits: []agent.UsageLimit{
				{Name: "Daily", Used: 10}, {Name: "Weekly", Used: 50},
			}},
		},
		{
			name: "one window",
			body: `{"plan_type":"pro","rate_limit":{"primary_window":{"used_percent":1,"limit_window_seconds":18000},"secondary_window":null}}`,
			want: agent.SubscriptionUsage{Plan: "pro", Limits: []agent.UsageLimit{{Name: "5h", Used: 1}}},
		},
		{name: "no rate limit", body: `{"plan_type":"team","rate_limit":null}`, want: agent.SubscriptionUsage{Plan: "team"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseUsage([]byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ParseUsage =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
	if _, err := ParseUsage([]byte(`not json`)); err == nil {
		t.Error("ParseUsage of text succeeded")
	}
}

func TestWindowName(t *testing.T) {
	for _, tt := range []struct {
		d    time.Duration
		want string
	}{
		{18000 * time.Second, "5h"}, {7 * 24 * time.Hour, "Weekly"}, {24 * time.Hour, "Daily"},
		{3*time.Hour + 20*time.Minute, "3h"}, {15 * time.Minute, "15m"}, {30 * 24 * time.Hour, "30d"},
	} {
		if got := WindowName(tt.d); got != tt.want {
			t.Errorf("WindowName(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}

// TestUsage checks that Usage asks the usage endpoint with the account's
// token, and reports a token it rejects as one that agent.Authorized
// replaces.
func TestUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"detail":"Unauthorized"}`)
			return
		}
		fmt.Fprint(w, `{"plan_type":"plus","rate_limit":{"primary_window":{"used_percent":6,"limit_window_seconds":18000}}}`)
	}))
	defer server.Close()
	oauth := NewOAuth()
	oauth.UsageURL = server.URL

	got, err := oauth.Usage(t.Context(), agent.Authorization{Kind: agent.CredentialOAuth, Token: "good"})
	if err != nil || got.Plan != "plus" || len(got.Limits) != 1 {
		t.Errorf("Usage = %+v, %v; want the plan and limit of the response", got, err)
	}
	_, err = oauth.Usage(t.Context(), agent.Authorization{Kind: agent.CredentialOAuth, Token: "stale"})
	if !agent.IsUnauthorized(err) {
		t.Errorf("rejected token error = %v, want a 401 response error", err)
	}
}
