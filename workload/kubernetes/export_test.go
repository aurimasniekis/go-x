package kubernetes

import "time"

// NameOf is the name of the objects of a workload generation.
var NameOf = nameOf

// SetPoll makes a platform poll more often than a real cluster needs.
func SetPoll(p *Platform, d time.Duration) { p.poll = d }

// SetRewrite makes the input of the gate be written again sooner.
func SetRewrite(p *Platform, d time.Duration) { p.rewrite = d }
