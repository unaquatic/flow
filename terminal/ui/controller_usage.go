package ui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/app"
	"github.com/unaquatic/fluid/style"
	"github.com/unaquatic/fluid/textbuf"
)

// UsageTitle heads the notice /usage shows.
const UsageTitle = "Usage"

// UsageTimeout bounds how long /usage waits for the providers to report the
// usage of their subscriptions.
const UsageTimeout = 20 * time.Second

// UsageBarWidth is the width, in cells, of the bar that shows how much of a
// limit is used: a tenth of the limit each.
const UsageBarWidth = 10

// UsageBarFull and UsageBarEmpty are the cells of the usage bar: a full
// block for each tenth used, and a light shade for each tenth left.
const (
	UsageBarFull  = "█"
	UsageBarEmpty = "░"
)

// UsageLoadingText is what the indicator says while /usage reads the usage,
// as it names what a run is at, such as "Working [12s]".
const UsageLoadingText = "Usage [loading]"

// UsageLoadingIndicator returns the indicator /usage shows while it reads
// the usage: UsageLoadingText, a loading, whose marker blinks.
func UsageLoadingIndicator() EventIndicatorShow {
	return EventIndicatorShow{Text: UsageLoadingText, Loading: true}
}

// RequestUsage runs /usage: it asks the UI to read the subscription usage of
// every provider, off the event loop, since the providers answer over the
// network, as ReadUsage reads it, and then to show it, as ShowUsage does.
// Meanwhile the indicator shows UsageLoadingIndicator, unless it shows the
// time of a run in progress, which it keeps. A /usage while one reads does
// nothing.
func (s *Service) RequestUsage() []UIEvent {
	if s.state.UsageLoading {
		return nil
	}
	s.state.UsageLoading = true
	out := []UIEvent{EventUsageRequested{}}
	if !s.state.Working {
		out = append(out, UsageLoadingIndicator())
	}
	return out
}

// ReadUsage returns the subscription usage of each provider whose requests
// go with a subscription login, as app.Accounts.Usages reads it, waiting at
// most UsageTimeout. It reads no state of the UI's, so it may run off the
// event loop.
func (s *Service) ReadUsage() []app.ProviderUsage {
	ctx, cancel := context.WithTimeout(s.ctx, UsageTimeout)
	defer cancel()
	return s.app.Accounts().Usages(ctx)
}

// ShowUsage ends the reading RequestUsage started: it hides the indicator
// of the loading, while it still shows it, and shows usages, as ReadUsage
// reads them, in a notice titled UsageTitle, as UsageLines lays them out at
// now, each provider named as ProviderName names it.
func (s *Service) ShowUsage(usages []app.ProviderUsage, now time.Time) []UIEvent {
	s.state.UsageLoading = false
	sections := make([]UsageSection, len(usages))
	for i, u := range usages {
		sections[i] = UsageSection{Name: s.ProviderName(u.Provider), Usage: u.Usage, Err: u.Err}
	}
	return append([]UIEvent{EventLoadingHide{}}, s.AddNotice(Notice{Title: UsageTitle, Lines: UsageLines(sections, now, nil)})...)
}

// UsageSection is the part of the notice /usage shows that tells of one
// provider's subscription.
type UsageSection struct {
	// Name names the provider, as ProviderName names it.
	Name string
	// Usage is the usage of the provider's subscription.
	Usage agent.SubscriptionUsage
	// Err, when set, is why the usage could not be read, which the section
	// tells in its place.
	Err error
}

// NoUsageText is what the notice /usage shows says when no provider's
// requests go with a subscription login.
var NoUsageText = "No subscription logins: add one with " + CommandLogin.String()

// NoLimitsText is what a section of the notice /usage shows says when the
// provider reports no limits of the subscription.
const NoLimitsText = "No limits reported"

// DisabledLimitText is what the notice /usage shows says of a limit the
// account has not turned on, in place of how much of it is used.
const DisabledLimitText = "Not enabled"

// UsageLines returns the rows of the notice /usage shows of sections, a
// blank row between each two, or NoUsageText alone when there are none.
// Each section is headed by the provider's name, followed by its plan, dim
// and bracketed, such as "Provider A [pro]", and holds a row for each limit
// of its subscription, a dim label and its value, as UsageLimitValue gives
// it at now, the section's labels as wide, in cells, as its widest, since
// each provider names its limits in its own words. A section whose usage
// could not be read holds its error in their place, as UsageErrorText
// writes it, in th's danger color, and one of no limits NoLimitsText, dim.
// A nil th uses the default theme.
func UsageLines(sections []UsageSection, now time.Time, th *style.Theme) []style.StyledText {
	if len(sections) == 0 {
		return []style.StyledText{style.NewStyledText(style.Plain(NoUsageText))}
	}
	th = themeOrDefault(th)
	dim := style.New().WithFg(th.TextMuted).Func()
	danger := style.New().WithFg(th.Danger).Func()
	var lines []style.StyledText
	for i, sec := range sections {
		if i > 0 {
			lines = append(lines, style.StyledText{})
		}
		head := []style.TextChunk{style.Plain(sec.Name)}
		if sec.Err == nil && sec.Usage.Plan != "" {
			head = append(head, style.Plain(" "), dim(Tag(sec.Usage.Plan)))
		}
		lines = append(lines, style.NewStyledText(head...))
		switch {
		case sec.Err != nil:
			lines = append(lines, style.NewStyledText(danger(UsageErrorText(sec.Err))))
		case len(sec.Usage.Limits) == 0:
			lines = append(lines, style.NewStyledText(dim(NoLimitsText)))
		default:
			width := 0
			rows := make([]LabeledRow, len(sec.Usage.Limits))
			for j, l := range sec.Usage.Limits {
				width = max(width, textbuf.StringWidth(l.Name))
				rows[j] = LabeledRow{Label: l.Name, Value: UsageLimitValue(l, now, th)}
			}
			lines = append(lines, LabeledLines(rows, width+2, th)...)
		}
	}
	return lines
}

// UsageLimitValue returns how much of limit l is used, as the notice /usage
// shows it at now: a bar UsageBarWidth cells wide, a cell of UsageBarFull
// for each tenth used, rounded, and of UsageBarEmpty for each left, then the
// share used, rounded to a whole percent, such as " 48%", and then, dim,
// when the window resets, as FormatResetsIn writes it, such as "resets in
// 2h 13m". The cells used are in th's muted color, a grey lighter than
// the cells left, which are in its strong border color, and the share in
// its text color; both the cells used and the share are in th's warning
// color above 70%, and its danger color above 90%, as the context is. A limit the account has not turned on reads as
// DisabledLimitText instead, in th's muted color. A nil th uses the default
// theme.
func UsageLimitValue(l agent.UsageLimit, now time.Time, th *style.Theme) []style.TextChunk {
	th = themeOrDefault(th)
	if l.Disabled {
		return []style.TextChunk{style.New().WithFg(th.TextMuted).Func()(DisabledLimitText)}
	}
	used := min(max(l.Used, 0), 100)
	fill, share := th.TextMuted, th.TextBase
	switch {
	case used > contextDangerPercent:
		fill, share = th.Danger, th.Danger
	case used > contextWarnPercent:
		fill, share = th.Warning, th.Warning
	}
	full := int(math.Round(used / 100 * UsageBarWidth))
	chunks := []style.TextChunk{
		style.New().WithFg(fill).Func()(strings.Repeat(UsageBarFull, full)),
		style.New().WithFg(th.BorderStrong).Func()(strings.Repeat(UsageBarEmpty, UsageBarWidth-full)),
		style.New().WithFg(share).Func()(fmt.Sprintf(" %3.0f%%", used)),
	}
	if !l.Resets.IsZero() {
		chunks = append(chunks, style.New().WithFg(th.TextMuted).Func()("  "+FormatResetsIn(l.Resets.Sub(now))))
	}
	return chunks
}

// FormatResetsIn returns when a window that resets in d does, such as
// "resets in 4d 06h", "resets in 2h 13m" or "resets in 13m", rounded down
// to the minute, or "resets in <1m" under a minute, and "resets now" when d
// is not positive, as for a window that reset since its usage was read.
func FormatResetsIn(d time.Duration) string {
	const day = 24 * time.Hour
	switch {
	case d <= 0:
		return "resets now"
	case d < time.Minute:
		return "resets in <1m"
	case d < time.Hour:
		return fmt.Sprintf("resets in %dm", d/time.Minute)
	case d < day:
		return fmt.Sprintf("resets in %dh %02dm", d/time.Hour, d%time.Hour/time.Minute)
	default:
		return fmt.Sprintf("resets in %dd %02dh", d/day, d%day/time.Hour)
	}
}

// MaxUsageErrorBytes is the most bytes of an error that a section of the
// notice /usage shows tells, before it is cut short with an ellipsis.
const MaxUsageErrorBytes = 300

// UsageErrorText returns err, why a provider's usage could not be read, as
// a section of the notice /usage shows tells it, cut to MaxUsageErrorBytes:
// for an error response, its title and the message the provider gave, such
// as "provider-a response error (429): Slow down", and for another error,
// its message.
func UsageErrorText(err error) string {
	text := err.Error()
	if respErr, ok := errors.AsType[*agent.ResponseError](err); ok {
		text = respErr.Title()
		if msg := agent.OneLineBody(respErr.Message); msg != "" {
			text += ": " + msg
		}
	}
	return Truncate(text, MaxUsageErrorBytes)
}
