package ui

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/app"
	"github.com/unaquatic/flow/extension"
	"github.com/unaquatic/fluid/style"
)

// usageNow is the time the usage of the tests is read at.
var usageNow = time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)

// usageSections are a section of every kind: a provider's limits, named as
// they are of a provider-b login, the first in the warning color, one past
// the danger color, one at none used with no reset time, and one not turned
// on; another provider's, named more shortly, as a provider-a login names
// them; one's that could not be read; and one's of no limits.
func usageSections() []UsageSection {
	return []UsageSection{
		{Name: "Provider A", Usage: agent.SubscriptionUsage{Plan: "pro", Limits: []agent.UsageLimit{
			{Name: "Current session", Used: 76, Resets: usageNow.Add(2*time.Hour + 13*time.Minute)},
			{Name: "Current week (all models)", Used: 19, Resets: usageNow.Add(4*24*time.Hour + 6*time.Hour)},
			{Name: "Current week (Model X)", Used: 96, Resets: usageNow.Add(3 * time.Minute)},
			{Name: "Current week (Model Y)", Used: 0},
			{Name: "Extra usage", Disabled: true},
		}}},
		{Name: "Provider B", Usage: agent.SubscriptionUsage{Plan: "plus", Limits: []agent.UsageLimit{
			{Name: "5h", Used: 6, Resets: usageNow.Add(3*time.Hour + 40*time.Minute)},
			{Name: "Weekly", Used: 24, Resets: usageNow.Add(5*24*time.Hour + 2*time.Hour)},
		}}},
		{Name: "Provider C", Err: &agent.ResponseError{Provider: "provider-c", StatusCode: http.StatusTooManyRequests, Message: "Slow down"}},
		{Name: "Provider D", Usage: agent.SubscriptionUsage{Plan: "team"}},
	}
}

// TestUsageLines checks the rows of the notice /usage shows, each section's
// labels as wide as its widest.
func TestUsageLines(t *testing.T) {
	var got []string
	for _, line := range UsageLines(usageSections(), usageNow, nil) {
		got = append(got, line.PlainText())
	}
	want := []string{
		"Provider A [pro]",
		"Current session            ████████░░  76%  resets in 2h 13m",
		"Current week (all models)  ██░░░░░░░░  19%  resets in 4d 06h",
		"Current week (Model X)     ██████████  96%  resets in 3m",
		"Current week (Model Y)     ░░░░░░░░░░   0%",
		"Extra usage                " + DisabledLimitText,
		"",
		"Provider B [plus]",
		"5h      █░░░░░░░░░   6%  resets in 3h 40m",
		"Weekly  ██░░░░░░░░  24%  resets in 5d 02h",
		"",
		"Provider C",
		"provider-c response error (429): Slow down",
		"",
		"Provider D [team]",
		NoLimitsText,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("UsageLines =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if none := UsageLines(nil, usageNow, nil); len(none) != 1 || none[0].PlainText() != NoUsageText {
		t.Errorf("UsageLines of no sections = %q, want %q", JoinStyledLines(none).PlainText(), NoUsageText)
	}
}

// TestUsageLimitValue checks that a limit's cells used show in the muted
// grey and its share in the text color, both in the warning color above
// 70% and the danger color above 90%, the cells left in the strong border
// color.
func TestUsageLimitValue(t *testing.T) {
	th := DefaultTheme()
	for _, tt := range []struct {
		used        float64
		fill, share style.Color
	}{
		{0, th.TextMuted, th.TextBase}, {70, th.TextMuted, th.TextBase}, {71, th.Warning, th.Warning},
		{90, th.Warning, th.Warning}, {91, th.Danger, th.Danger}, {120, th.Danger, th.Danger},
	} {
		chunks := UsageLimitValue(agent.UsageLimit{Used: tt.used}, usageNow, th)
		if len(chunks) != 3 || chunks[0].Fg != tt.fill || chunks[1].Fg != th.BorderStrong || chunks[2].Fg != tt.share {
			t.Errorf("used %v%%: chunks %+v, want the cells used in %v and the share in %v", tt.used, chunks, tt.fill, tt.share)
		}
		if bar := chunks[0].Text + chunks[1].Text; strings.Count(bar, UsageBarFull)+strings.Count(bar, UsageBarEmpty) != UsageBarWidth {
			t.Errorf("used %v%%: bar %q is not %d cells", tt.used, bar, UsageBarWidth)
		}
	}
	off := UsageLimitValue(agent.UsageLimit{Disabled: true, Used: 50}, usageNow, th)
	if len(off) != 1 || off[0].Text != DisabledLimitText || off[0].Fg != th.TextMuted {
		t.Errorf("disabled limit: chunks %+v, want %q alone, muted", off, DisabledLimitText)
	}
}

func TestFormatResetsIn(t *testing.T) {
	for _, tt := range []struct {
		d    time.Duration
		want string
	}{
		{-time.Minute, "resets now"}, {0, "resets now"}, {30 * time.Second, "resets in <1m"},
		{13*time.Minute + 59*time.Second, "resets in 13m"}, {2*time.Hour + 5*time.Minute, "resets in 2h 05m"},
		{4*24*time.Hour + 6*time.Hour + 30*time.Minute, "resets in 4d 06h"},
	} {
		if got := FormatResetsIn(tt.d); got != tt.want {
			t.Errorf("FormatResetsIn(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}

func TestUsageErrorText(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want string
	}{
		{&agent.ResponseError{Provider: "provider-a", StatusCode: 401, Message: "Invalid token", ResponseBody: `{"error":{"message":"Invalid token"}}`},
			"provider-a response error (401): Invalid token"},
		{&agent.ResponseError{Provider: "provider-a", StatusCode: 502}, "provider-a response error (502)"},
		{errors.New("login expired"), "login expired"},
		{errors.New(strings.Repeat("x", MaxUsageErrorBytes+10)), strings.Repeat("x", MaxUsageErrorBytes) + "…"},
	} {
		if got := UsageErrorText(tt.err); got != tt.want {
			t.Errorf("UsageErrorText(%v) = %q, want %q", tt.err, got, tt.want)
		}
	}
}

// usageLoginFlow is a login of provider-b whose device login signs in at
// once, and which reports the usage of the subscription of the account.
type usageLoginFlow struct{ noLogin }

func (usageLoginFlow) Device(context.Context, func(agent.LoginPrompt)) (agent.OAuthToken, error) {
	return agent.OAuthToken{Access: "token"}, nil
}

func (usageLoginFlow) Usage(context.Context, agent.Authorization) (agent.SubscriptionUsage, error) {
	return agent.SubscriptionUsage{Plan: "pro", Limits: []agent.UsageLimit{{Name: "5h", Used: 48}}}, nil
}

// usageLoginExtension replaces provider-b's login with usageLoginFlow.
type usageLoginExtension struct{}

func (usageLoginExtension) Name() string { return "test_usage_login" }

func (usageLoginExtension) LoginFlows() map[agent.ProviderID]agent.LoginFlow {
	return map[agent.ProviderID]agent.LoginFlow{providerB: usageLoginFlow{}}
}

// TestUsageCommand checks that /usage asks the UI to read the usage, adding
// nothing to the transcript yet, and that the usage read shows in a notice
// titled UsageTitle, which names each provider as the catalog does.
func TestUsageCommand(t *testing.T) {
	s, a := newTestService(t, func(context.Context, extension.Host) (extension.Extension, error) {
		return usageLoginExtension{}, nil
	})
	s.InitSession(t.Context(), "")
	before := len(s.Messages())
	if out := s.HandleSubmit("/usage"); !slices.Contains(out, UIEvent(EventUsageRequested{})) || len(s.Messages()) != before {
		t.Fatalf("/usage = %#v, want EventUsageRequested and no notice yet", out)
	}
	s.ShowUsage(nil, usageNow)

	if got := s.ReadUsage(); len(got) != 0 {
		t.Errorf("ReadUsage with no account = %+v, want none", got)
	}
	if _, err := a.Accounts().Login(t.Context(), providerB, "", agent.LoginDevice); err != nil {
		t.Fatal(err)
	}
	usages := s.ReadUsage()
	if len(usages) != 1 || usages[0].Provider != providerB || usages[0].Err != nil {
		t.Fatalf("ReadUsage = %+v, want provider-b's usage", usages)
	}

	out := s.ShowUsage(usages, usageNow)
	n, ok := toastOf(out[len(out)-1])
	if !ok || n.Title != UsageTitle || n.Surface != NoticeBar {
		t.Fatalf("ShowUsage = %+v, want a bar notice titled %s", out, UsageTitle)
	}
	if got := JoinStyledLines(n.Lines).PlainText(); !strings.HasPrefix(got, "Provider B [pro]\n5h ") {
		t.Errorf("notice =\n%s\nwant provider-b's limits under its name", got)
	}
	none := s.ShowUsage([]app.ProviderUsage{}, usageNow)
	if got := JoinStyledLines(none[len(none)-1].(EventMessageAdded).Msg.Notice.Lines).PlainText(); got != NoUsageText {
		t.Errorf("notice of no usage = %q, want %q", got, NoUsageText)
	}
}

// TestUsageLoading checks that /usage shows the loading in the indicator
// while it reads, but not over the time of a run in progress, that a /usage
// meanwhile does nothing, and that the usage read hides the loading.
func TestUsageLoading(t *testing.T) {
	s, _ := newTestService(t)
	s.InitSession(t.Context(), "")
	if out := s.RequestUsage(); !slices.Equal(out, []UIEvent{EventUsageRequested{}, UsageLoadingIndicator()}) {
		t.Fatalf("/usage = %#v, want the request and the loading indicator", out)
	}
	if out := s.RequestUsage(); len(out) != 0 {
		t.Errorf("/usage while one reads = %#v, want nothing", out)
	}
	if out := s.ShowUsage(nil, usageNow); len(out) == 0 || out[0] != UIEvent(EventLoadingHide{}) {
		t.Errorf("ShowUsage = %#v, want the loading hidden first", out)
	}

	s.state.Working = true
	if out := s.RequestUsage(); !slices.Equal(out, []UIEvent{EventUsageRequested{}}) {
		t.Errorf("/usage during a run = %#v, want the request alone, the run's time kept", out)
	}
}
