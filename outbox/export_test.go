package outbox

// SetBeforeClaim makes r call fn after a batch is read, before each row is
// marked as being sent.
func SetBeforeClaim(r *Relay, fn func(id string)) { r.beforeClaim = fn }

// Kicked takes a waiting kick from r and reports whether there was one.
func Kicked(r *Relay) bool {
	select {
	case <-r.kick:
		return true
	default:
		return false
	}
}
