package ui

import (
	"time"

	"github.com/unaquatic/fluid/style"
)

// IndicatorTick is how often the time a run has taken is brought up to date
// in the indicator.
const IndicatorTick = time.Second

// ShowIndicator displays IndicatorText of e between the transcript and the
// input, with e's detail right under it, and while it shows the time of a
// run in progress, or a loading, blinks the markers.
func (ui *UI) ShowIndicator(e EventIndicatorShow) {
	if e.Working {
		e.Text = ui.WorkingText(e.Elapsed)
	}
	ui.indicatorError = e.Error
	ui.indicatorLoading = e.Loading
	ui.indicatorLabel.SetStyledContent(IndicatorText(e, ui.ErrorFg()))
	ui.ShowIndicatorDetail(e)
	ui.indicatorBox.SetGone(false)
	ui.ShowIndicatorMarker()
	ui.SyncBlink()
}

// WorkingText returns the indicator's text for the turn in progress, which
// has taken elapsed so far: the step at work, which the transcript hides as
// ChatMessageBox.GroupRows does, and then how long that step has taken, such
// as "Thinking [4s]", or the turn's elapsed when the step's start is not
// known; or FormatWorking's "Working [26s]", the turn's time, while no step
// is hidden.
func (ui *UI) WorkingText(elapsed time.Duration) string {
	for cm := range ui.Bubbles() {
		if label := cm.StepLabel(); cm.Working && label != "" {
			took := elapsed
			if start := cm.StepStart(); !start.IsZero() {
				took = time.Since(start)
			}
			return label + " [" + FormatDuration(took) + "]"
		}
	}
	return FormatWorking(elapsed)
}

// SyncWorkingIndicator shows the step at work in the indicator at once, as
// it changes, rather than at the next tick.
func (ui *UI) SyncWorkingIndicator() {
	ui.Apply(ui.service.TickIndicator())
}

// ErrorFg returns the color of the marker and the "Error" an error starts
// with in the indicator: the theme's Danger.
func (ui *UI) ErrorFg() style.Color { return themeOrDefault(ui.theme).Danger }

// IndicatorErrorTitle starts the line of an error in the indicator, under a
// reply, and in a notice.
const IndicatorErrorTitle = "Error"

// IndicatorText returns the line the indicator shows for e: its text, in the
// indicator's color, or, when e has a hint or is a loading, its text and
// then a space and the hint, if any, all in mutedFg. An error's text follows
// IndicatorErrorTitle, in errorFg, and a space, in mutedFg.
func IndicatorText(e EventIndicatorShow, errorFg style.Color) style.StyledText {
	if e.Error {
		return style.NewStyledText(
			style.TextChunk{Text: IndicatorErrorTitle, Fg: errorFg},
			style.TextChunk{Text: " " + e.Text, Fg: mutedFg},
		)
	}
	if e.Hint == "" && !e.Loading {
		return style.NewStyledText(style.Plain(e.Text))
	}
	chunks := []style.TextChunk{{Text: e.Text, Fg: mutedFg}}
	if e.Hint != "" {
		chunks = append(chunks, style.TextChunk{Text: " " + e.Hint, Fg: mutedFg})
	}
	return style.NewStyledText(chunks...)
}

// TickIndicator brings the time a run has taken up to date every
// IndicatorTick, as Tick does, through enqueue, which runs a function on the
// event loop, until done is closed.
func (ui *UI) TickIndicator(enqueue func(func()), done <-chan struct{}) {
	ticker := time.NewTicker(IndicatorTick)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			enqueue(ui.Tick)
		}
	}
}

// Tick brings the time the turn in progress has taken up to date: in the
// indicator, and in the worked time of the slash menu's status row while the
// menu is open.
func (ui *UI) Tick() {
	ui.Apply(ui.service.TickIndicator())
	if ui.service.TurnElapsed() > 0 {
		ui.SyncSlashStatus()
	}
}

// ShowIndicatorDetail shows e's detail right under the indicator's line,
// JSON highlighted as code is, or hides it when e has none.
func (ui *UI) ShowIndicatorDetail(e EventIndicatorShow) {
	if ui.indicatorDetail == nil {
		return
	}
	ui.indicatorDetail.SetGone(e.Detail == "")
	if e.Detail != "" {
		ui.indicatorDetailText.SetStyledContent(ui.DetailText(e.Detail, e.JSON))
	}
}

// DetailText returns detail as the indicator shows it under its line, as
// HighlightDetail gives it with the UI's highlighter.
func (ui *UI) DetailText(detail string, isJSON bool) style.StyledText {
	return HighlightDetail(ui.highlighter, detail, isJSON)
}

// HideIndicator dismisses the indicator.
func (ui *UI) HideIndicator() {
	ui.indicatorBox.SetGone(true)
	ui.indicatorError = false
	ui.indicatorLoading = false
	ui.SyncBlink()
}

// HideLoading dismisses the indicator while it shows a loading, as
// EventIndicatorShow.Loading marks it, and leaves it as it is otherwise, as
// when the time of a run or an error took its place.
func (ui *UI) HideLoading() {
	if ui.indicatorLoading {
		ui.HideIndicator()
	}
}

// SyncBlink blinks the markers while the indicator shows the time of a run
// in progress, or a loading, shown as the blink starts, and stops it
// otherwise, showing the markers again.
func (ui *UI) SyncBlink() {
	on := ui.indicatorBox.Visible() && (ui.service.state.Working || ui.indicatorLoading)
	was := ui.blink.On.Load()
	if on && !was {
		ui.blink.Start = time.Now()
	}
	if on != was {
		ui.blink.Off = false
		ui.indicatorMarker.RequestRender()
		ui.RepaintTextMarkers()
	}
	ui.blink.On.Store(on)
	ui.blink.SyncRows()
}

// ShowIndicatorMarker shows the marker before the indicator's text while a
// turn is in progress, or the indicator shows an error or a loading, in its
// left padding, as a tool call shows its marker, in the color
// IndicatorMarkerFg gives it, and hides it otherwise. The text stays where
// it is either way.
func (ui *UI) ShowIndicatorMarker() {
	if ui.indicatorMarker == nil {
		return
	}
	StyleMarker(ui.indicatorMarker, ui.service.state.MarkerShape, ui.IndicatorMarkerFg())
	show := ui.service.state.Working || ui.indicatorError || ui.indicatorLoading
	if ui.indicatorMarker.Visible() == show {
		return
	}
	ui.indicatorMarker.SetGone(!show)
	margin := 0
	if show {
		margin = -PaddingX
	}
	SetEdge(ui.indicatorRow, &ui.indicatorRow.LayoutNode().MarginLeft, margin)
}

// IndicatorMarkerFg returns the color of the marker before the indicator's
// text: ErrorFg while it shows an error, and the theme's TextMuted otherwise.
func (ui *UI) IndicatorMarkerFg() style.Color {
	if ui.indicatorError {
		return ui.ErrorFg()
	}
	return themeOrDefault(ui.theme).TextMuted
}

// IndicatorMarkerHidden reports whether the marker before the indicator's
// text is hidden: while the blink runs and turns it off.
func (ui *UI) IndicatorMarkerHidden() bool {
	return ui.blink.On.Load() && ui.blink.Off
}

// RepaintTextMarkers repaints the text that every bubble is writing, so that
// each draws its marker as the blink now shows it.
func (ui *UI) RepaintTextMarkers() {
	for cm := range ui.Bubbles() {
		cm.RepaintWritingMarkers()
	}
}

// AnimateBlink checks the blink every BlinkTick while the markers blink,
// through enqueue, which runs a function on the event loop, until done is
// closed. It leaves the event loop alone while the blink is stopped.
func (ui *UI) AnimateBlink(enqueue func(func()), done <-chan struct{}) {
	ticker := time.NewTicker(BlinkTick)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case now := <-ticker.C:
			if ui.blink.On.Load() {
				enqueue(func() { ui.StepBlink(now) })
			}
		}
	}
}

// StepBlink shows or hides the blinking markers as BlinkOff tells at now,
// while the blink runs, and repaints them when that changed: the marker
// before the indicator's time, those of the text replies are writing, and
// those of the rows whose content is busy. The repaint leaves the layout as
// it is, since only the markers change.
func (ui *UI) StepBlink(now time.Time) {
	if !ui.blink.On.Load() {
		return
	}
	off := BlinkOff(ui.blink.Start, now)
	if off == ui.blink.Off {
		return
	}
	ui.blink.Off = off
	ui.indicatorMarker.RequestRender()
	ui.RepaintTextMarkers()
	ui.blink.SyncRows()
}
