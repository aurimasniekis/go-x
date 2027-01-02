package kubernetes

import "time"

// NameOf is the name of the objects of a workload generation.
var NameOf = nameOf

// SetPoll makes a platform poll more often than a real cluster needs.
func SetPoll(p *Platform, d time.Duration) { p.poll = d }
