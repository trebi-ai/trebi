package channels

import "time"

// SetClock replaces the clock of the wait for files.
func (m *Media) SetClock(now func() time.Time) { m.now = now }
