package ui

import "time"

// RequestUsage reads the subscription usage of every provider, as
// Service.ReadUsage reads it, on its own goroutine, since the providers
// answer over the network, which would hold up the event loop, and shows it
// back on the loop, as Service.ShowUsage does.
func (ui *UI) RequestUsage() {
	go func() {
		usages := ui.service.ReadUsage()
		ui.renderer.Enqueue(func() { ui.Apply(ui.service.ShowUsage(usages, time.Now())) })
	}()
}
