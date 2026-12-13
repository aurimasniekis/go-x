package interactive

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"
)

// secretsPattern names the directories [Client.Start] makes for secrets.
const secretsPattern = "claude-launch-*"

// sweepScript removes the secrets directories under $1 older than $2 minutes.
const sweepScript = `d=$1; [ -d "$d" ] || exit 0; exec find -H "$d" -mindepth 1 -maxdepth 1 -type d -user "$(id -u)" -name 'claude-launch-*' -mmin "+$2" -exec rm -rf -- {} +`

// SweepSecrets removes the secrets directories that [Client.Start] made on
// the host more than olderThan ago and that nothing deleted: left by a
// supervisor that crashed before the terminal started, or a terminal killed
// before its shim ran. olderThan is rounded up to whole minutes and must be at
// least one minute, longer than any launch takes; a directory is removed
// whether or not it is still wanted, so do not sweep with a short age while
// launches are in flight.
//
// It looks in the Client's secrets directory ([WithSecretsDir]), by default
// the host's temporary directory, and needs sh, find and rm on the host.
//
// Errors: [ErrInvalid] for an olderThan below a minute; the host's error.
func (c *Client) SweepSecrets(ctx context.Context, olderThan time.Duration) error {
	if olderThan < time.Minute {
		return fmt.Errorf("%w: sweep age %s is below a minute", ErrInvalid, olderThan)
	}
	mins := strconv.Itoa(int(math.Ceil(olderThan.Minutes())))
	dir := c.secretsDir
	if dir == "" {
		dir = "${TMPDIR:-/tmp}"
	}
	// A directory chosen with WithSecretsDir is passed as is; the default is
	// resolved by the shell on the host.
	script := sweepScript
	if c.secretsDir == "" {
		script = "set -- \"" + dir + "\" \"$2\"; " + sweepScript
	}
	if err := c.host.Command("sh", "-c", script, "sh", dir, mins).Run(ctx); err != nil {
		return fmt.Errorf("interactive: sweep secrets: %w", err)
	}
	return nil
}
