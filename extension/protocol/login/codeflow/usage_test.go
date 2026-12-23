package codeflow

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/unaquatic/flow/agent"
)

// usageBody is a usage response as the endpoint answers today: its limits
// list, of the session's, the week's of all models, and a model's of its
// own, the flat windows of the first two beside it, legacy keys of the
// models' that are null, and extra usage, in both its forms, turned off.
// The week's share used, as its list entry gives it, is rounded to a whole
// percent, unlike the flat window's.
const usageBody = `{
  "five_hour": {"utilization": 11.0, "utilization_precise": 10.6, "resets_at": "2026-04-10T16:50:00+00:00"},
  "seven_day": {"utilization": 46.5, "resets_at": "2026-04-12T04:00:00+00:00"},
  "seven_day_model_y": null,
  "codename": null,
  "extra_usage": {"is_enabled": false, "monthly_limit": null, "utilization": null},
  "limits": [
    {"kind": "session", "group": "session", "percent": 11, "severity": "normal",
     "resets_at": "2026-04-10T16:50:00+00:00", "scope": null, "is_active": false, "percent_precise": 10.6},
    {"kind": "weekly_all", "group": "weekly", "percent": 47, "severity": "normal",
     "resets_at": "2026-04-12T04:00:00+00:00", "scope": null, "is_active": true, "percent_precise": 46.5},
    {"kind": "weekly_scoped", "group": "weekly", "percent": 18, "severity": "normal",
     "resets_at": "2026-04-12T04:00:00+00:00",
     "scope": {"model": {"id": null, "display_name": "Model X"}, "surface": null},
     "is_active": false, "percent_precise": 17.9, "scope_key": "model_x"}
  ],
  "spend": {"used": {"amount_minor": 0, "currency": "USD", "exponent": 2}, "limit": null, "percent": 0, "enabled": false}
}`

// flatBody is a usage response of before the endpoint's limits list: every
// kind of window, under the key that names it: the five hours, the week, a
// model's week that has started and one's that has not, a model's the plan
// lacks, extra usage, and keys of no window.
const flatBody = `{
  "five_hour": {"utilization": 48.0, "resets_at": "2026-04-11T07:00:00.528743+00:00"},
  "seven_day": {"utilization": 19.0, "resets_at": "2026-04-17T00:59:59.951713+00:00"},
  "seven_day_model_y": {"utilization": 0.0, "resets_at": null},
  "seven_day_model_x": {"utilization": 3.5, "resets_at": "2026-04-16T03:00:00Z"},
  "seven_day_model_z": null,
  "extra_usage": {"is_enabled": true, "monthly_limit": 100.0, "used_credits": 12.5, "utilization": 12.5},
  "codename": null,
  "other": {"utilization": 3.0}
}`

func TestParseUsage(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	off := agent.UsageLimit{Name: ExtraUsageName, Disabled: true}
	const (
		session = "Current session"
		week    = "Current week (all models)"
		modelX  = "Current week (Model X)"
		modelY  = "Current week (Model Y)"
	)
	tests := []struct {
		name string
		body string
		want []agent.UsageLimit
	}{
		{name: "limits list", body: usageBody, want: []agent.UsageLimit{
			{Name: session, Used: 11, Resets: at("2026-04-10T16:50:00+00:00")},
			{Name: week, Used: 47, Resets: at("2026-04-12T04:00:00+00:00")},
			{Name: modelX, Used: 18, Resets: at("2026-04-12T04:00:00+00:00")},
			off,
		}},
		{
			// A scoped entry that names no model is named by its scope key,
			// and one of no percent has none used; an entry of another
			// group is named by it, and one that is no limit is left out.
			name: "limits list without names",
			body: `{"limits":[null,"other",
				{"kind":"weekly_scoped","group":"weekly","scope":{"model":{"display_name":null}},"scope_key":"model_y"},
				{"kind":"daily_all","group":"daily","percent":5},
				{"kind":"burst","group":"burst_window","percent":1}]}`,
			want: []agent.UsageLimit{{Name: modelY}, {Name: "Current day (all models)", Used: 5}, {Name: "Current burst window", Used: 1}},
		},
		{name: "flat windows", body: flatBody, want: []agent.UsageLimit{
			{Name: session, Used: 48, Resets: at("2026-04-11T07:00:00.528743+00:00")},
			{Name: week, Used: 19, Resets: at("2026-04-17T00:59:59.951713+00:00")},
			{Name: modelX, Used: 3.5, Resets: at("2026-04-16T03:00:00Z")},
			{Name: modelY, Used: 0},
			{Name: ExtraUsageName, Used: 12.5},
		}},
		{name: "flat windows beside an empty limits list", body: `{"limits":[],"five_hour":{"utilization":1}}`,
			want: []agent.UsageLimit{{Name: session, Used: 1}}},
		{name: "extra usage turned off", body: `{"five_hour":{"utilization":1,"resets_at":null},
			"extra_usage":{"is_enabled":false,"utilization":null}}`, want: []agent.UsageLimit{{Name: session, Used: 1}, off}},
		{name: "extra usage spent", body: `{"spend":{"enabled":true,"percent":30},"extra_usage":{"is_enabled":true,"utilization":29.5}}`,
			want: []agent.UsageLimit{{Name: ExtraUsageName, Used: 30}}},
		// Spend that says nothing of the extra usage leaves it to
		// extra_usage, and extra usage of no allowance is no limit.
		{name: "extra usage of spend unknown", body: `{"spend":{"used":null},"extra_usage":{"is_enabled":true,"utilization":7}}`,
			want: []agent.UsageLimit{{Name: ExtraUsageName, Used: 7}}},
		{name: "extra usage without allowance", body: `{"spend":{"enabled":true,"percent":null}}`},
		{name: "a reset time of another form", body: `{"five_hour":{"utilization":1,"resets_at":"soon"}}`,
			want: []agent.UsageLimit{{Name: session, Used: 1}}},
		{name: "no window", body: `{}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseUsage([]byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			if got.Plan != "" || !reflect.DeepEqual(got.Limits, tt.want) {
				t.Errorf("ParseUsage =\n%+v\nwant\n%+v", got.Limits, tt.want)
			}
		})
	}
	if _, err := ParseUsage([]byte(`[]`)); err == nil {
		t.Error("ParseUsage of a list succeeded")
	}
}

func TestWindowName(t *testing.T) {
	for key, want := range map[string]string{
		"five_hour": "Current session", "seven_day": "Current week (all models)",
		"seven_day_model_x": "Current week (Model X)", "seven_day_lab": "Current week (Lab)",
		"extra_usage": "", "limits": "", "seven_day_": "", "seven_day__": "", "codename": "",
	} {
		if got, ok := WindowName(key); got != want || ok != (want != "") {
			t.Errorf("WindowName(%q) = %q, %v; want %q", key, got, ok, want)
		}
	}
}

func TestLimitName(t *testing.T) {
	for _, tt := range []struct {
		group, scope, want string
	}{
		{"session", "", "Current session"}, {"weekly", AllModels, "Current week (all models)"},
		{"weekly", "Model X", "Current week (Model X)"}, {"daily", "", "Current day"},
		{"monthly", "", "Current month"}, {"burst_window", "", "Current burst window"},
	} {
		if got := LimitName(tt.group, tt.scope); got != tt.want {
			t.Errorf("LimitName(%q, %q) = %q, want %q", tt.group, tt.scope, got, tt.want)
		}
	}
}

func TestWords(t *testing.T) {
	for key, want := range map[string]string{"daily": "Daily", "model_x": "Model X", "_model__x_": "Model X", "": ""} {
		if got := Words(key); got != want {
			t.Errorf("Words(%q) = %q, want %q", key, got, want)
		}
	}
}

// TestUsage checks that Usage asks the usage endpoint with the account's
// token, as the endpoint takes it, and reports a token it rejects as one
// that agent.Authorized replaces.
func TestUsage(t *testing.T) {
	var header http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header
		switch r.Header.Get("Authorization") {
		case "Bearer good":
			fmt.Fprint(w, usageBody)
		case "Bearer limited":
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"Slow down"}}`)
		default:
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"type":"error","error":{"type":"authentication_error","message":"Invalid token"}}`)
		}
	}))
	defer server.Close()
	oauth := NewOAuth()
	oauth.UsageURL = server.URL

	got, err := oauth.Usage(t.Context(), agent.Authorization{Kind: agent.CredentialOAuth, Token: "good"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Limits) != 4 || got.Limits[2].Name != "Current week (Model X)" {
		t.Errorf("Usage = %+v, want the limits of the response", got)
	}
	if header.Get("Anthropic-Beta") != usageBeta || header.Get("User-Agent") != usageUserAgent {
		t.Errorf("headers = %v, want the OAuth beta and the usage user agent", header)
	}

	_, err = oauth.Usage(t.Context(), agent.Authorization{Kind: agent.CredentialOAuth, Token: "stale"})
	if !agent.IsUnauthorized(err) {
		t.Errorf("rejected token error = %v, want a 401 response error", err)
	}
	_, err = oauth.Usage(t.Context(), agent.Authorization{Kind: agent.CredentialOAuth, Token: "limited"})
	if respErr, ok := errors.AsType[*agent.ResponseError](err); !ok || respErr.StatusCode != http.StatusTooManyRequests || respErr.Message != "Slow down" {
		t.Errorf("throttled error = %v, want a 429 response error with its message", err)
	}
}
