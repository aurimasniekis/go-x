package egress

import (
	"context"
	"fmt"
	"strings"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

// Resolution answers a name lookup. The zero Resolution refuses.
type Resolution struct {
	Allow bool
	// AuditRequired: answer only if the lookup can be recorded.
	AuditRequired bool
}

// Resolve decides whether id may be given an answer for the name, as the action
// [ActionResolve] with port 0, for a DNS server in front of the gateway. Every
// layer is asked, so a name that no grant allows is refused. A permit grants
// nothing else: the connection is decided again.
//
// The name is compared in lower case without a trailing dot. A rule that asks
// for an approval, a credential, a limit or a header transform refuses. Errors are those of
// [Decider.Decide].
func (d *Decider) Resolve(ctx context.Context, id gateway.Identity, name string) (Resolution, error) {
	if err := ctx.Err(); err != nil {
		return Resolution{}, fmt.Errorf("egress: resolve: %w", err)
	}
	return d.resolve(ctx, id, name, nil)
}

// resolve is Resolve and, with a recorder, ExplainResolve.
func (d *Decider) resolve(ctx context.Context, id gateway.Identity, name string, record *recorder) (Resolution, error) {
	host, ok := hostName(strings.TrimSuffix(name, "."))
	if !ok || id.ID == "" {
		return Resolution{}, fmt.Errorf("%w: not a name or no identity", ErrUnsupported)
	}
	rules, err := d.rules(id)
	if err != nil {
		return Resolution{}, err
	}
	rules.record = record
	r, err := d.judge(ctx, rules, d.input(ActionResolve, id, host, 0), false)
	if err != nil {
		return Resolution{}, err
	}
	if r.effect != policy.EffectAllow || r.credential != "" || len(r.approvals) > 0 || r.maxBody != nil || r.inspects() {
		if r.effect != policy.EffectDeny {
			record.refusedLookup(r.blocker)
		}
		return Resolution{}, nil
	}
	return Resolution{Allow: true, AuditRequired: r.audit}, nil
}

// hostName returns an ASCII host name in lower case.
func hostName(s string) (string, bool) {
	if s == "" || len(s) > 253 {
		return "", false
	}
	for label := range strings.SplitSeq(s, ".") {
		if label == "" || len(label) > 63 {
			return "", false
		}
		for i := range len(label) {
			switch c := label[i]; {
			case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '-', c == '_':
			default:
				return "", false
			}
		}
	}
	return strings.ToLower(s), true // s is ASCII here
}
