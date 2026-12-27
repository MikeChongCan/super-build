package slots

import "time"

type observation struct{ since, last time.Time }

// A stalled waiter can't count unobserved seconds as sustained headroom.
func (o *observation) ready(now time.Time, idle bool, running []record) bool {
	for _, r := range running {
		if r.Since.IsZero() || now.Sub(r.Since) < 90*time.Second || r.Repository == "" || r.Alone {
			idle = false
			break
		}
	}
	if !idle {
		*o = observation{}
		return false
	}
	if o.since.IsZero() || now.Sub(o.last) > 2*pollInterval {
		o.since = now
	}
	o.last = now
	return now.Sub(o.since) >= 10*time.Second
}
