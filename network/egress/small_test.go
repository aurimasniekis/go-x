package egress_test

import (
	"errors"
	"testing"

	approval "github.com/aurimasniekis/go-x/approval/core"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
)

func TestApprovalsThatAreNil(t *testing.T) {
	t.Parallel()
	var none *approval.Manager
	var wrapped *counting
	for name, a := range map[string]egress.Approvals{"nil": nil, "nil manager": none, "nil wrapper": wrapped} {
		_, err := egress.New(serve(compile(t, grant())), serve(emergency(t)), egress.WithApprovals(a))
		if !errors.Is(err, egress.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The gateway's list is made from the settings of the levels.
func TestTunnelExceptions(t *testing.T) {
	t.Parallel()
	level := func(hosts ...string) egress.InspectionSettings {
		s := egress.InspectionSettings{Mode: egress.InspectionRequired}
		for _, h := range hosts {
			s.Exceptions = append(s.Exceptions, egress.Exception{Host: h, Port: 443})
		}
		return s
	}
	excepted, err := egress.TunnelExceptions(
		level("pinned.example.com", "192.0.2.1"),
		level("*.cdn.example.com", "2001:db8::1", "my_host.example.com"),
		egress.InspectionSettings{Mode: egress.InspectionSelective},
	)
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{
		"pinned.example.com": true, "192.0.2.1": true, "a.cdn.example.com": true, "2001:db8::1": true,
		"my_host.example.com": true, "api.example.com": false, "cdn.example.com": false,
	} {
		op := connectOp(host)
		if got := excepted(op); got != want {
			t.Errorf("%s: %t", host, got)
		}
	}
	op := connectOp("pinned.example.com")
	op.Port = 8443
	if excepted(op) {
		t.Error("another port is excepted")
	}
	none, err := egress.TunnelExceptions()
	if err != nil || none(gateway.Operation{Host: "a", Port: 1}) {
		t.Errorf("no levels: %v", err)
	}
	for name, s := range map[string]egress.InspectionSettings{
		"mode":      {Mode: "other"},
		"exception": level("UPPER.example.com"),
	} {
		if _, err := egress.TunnelExceptions(s); !errors.Is(err, egress.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
