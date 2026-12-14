package sendqueue_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
	"github.com/aurimasniekis/go-x/telegram/sendqueue"
)

func TestLimitsValidate(t *testing.T) {
	t.Parallel()

	mod := func(f func(*sendqueue.Limits)) sendqueue.Limits {
		l := sendqueue.DefaultLimits()
		f(&l)

		return l
	}

	tests := []struct {
		name    string
		l       sendqueue.Limits
		wantErr string // substring; empty means valid
	}{
		{"defaults", sendqueue.DefaultLimits(), ""},
		{"maximums", sendqueue.Limits{
			GlobalPerSecond: sendqueue.MaxGlobalPerSecond, ChatPerSecond: sendqueue.MaxChatPerSecond,
			ChatBurst: sendqueue.MaxChatBurst, GroupPerMinute: sendqueue.MaxGroupPerMinute,
			QueueTotal: sendqueue.MaxQueueTotal, QueuePerChat: sendqueue.MaxQueuePerChat,
		}, ""},
		{"zero value", sendqueue.Limits{}, "GlobalPerSecond"},
		{"global too fast", mod(func(l *sendqueue.Limits) { l.GlobalPerSecond = 31 }), "GlobalPerSecond"},
		{"chat too fast", mod(func(l *sendqueue.Limits) { l.ChatPerSecond = 2 }), "ChatPerSecond"},
		{"burst too big", mod(func(l *sendqueue.Limits) { l.ChatBurst = 4 }), "ChatBurst"},
		{"group too fast", mod(func(l *sendqueue.Limits) { l.GroupPerMinute = 21 }), "GroupPerMinute"},
		{"queue too big", mod(func(l *sendqueue.Limits) { l.QueueTotal = sendqueue.MaxQueueTotal + 1 }), "QueueTotal"},
		{"per chat above total", mod(func(l *sendqueue.Limits) { l.QueueTotal = 10; l.QueuePerChat = 11 }), "must not exceed"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.l.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate = %v", err)
				}

				return
			}

			if !errors.Is(err, sendqueue.ErrInvalidOption) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("Validate = %v, want ErrInvalidOption mentioning %q", err, tc.wantErr)
			}
		})
	}
}

func TestNew(t *testing.T) {
	t.Parallel()

	cl, err := telegram.New("123456:abcdefghijklmnopqrstuvwxyzABCDEFGHI")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		client *telegram.Client
		opts   []sendqueue.Option
		ok     bool
	}{
		{"defaults", cl, nil, true},
		{"nil client", nil, nil, false},
		{"bad workers", cl, []sendqueue.Option{sendqueue.WithWorkers(0)}, false},
		{"bad limits", cl, []sendqueue.Option{sendqueue.WithLimits(sendqueue.Limits{})}, false},
		{"nil clock is ignored", cl, []sendqueue.Option{sendqueue.WithClock(nil)}, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			q, err := sendqueue.New(tc.client, tc.opts...)
			if tc.ok != (err == nil) {
				t.Fatalf("New = %v, %v", q, err)
			}

			if err != nil && !errors.Is(err, sendqueue.ErrInvalidOption) {
				t.Errorf("error %v does not wrap ErrInvalidOption", err)
			}
		})
	}
}

func TestStringers(t *testing.T) {
	t.Parallel()

	for p := sendqueue.Interactive; p <= sendqueue.Bulk; p++ {
		if strings.HasPrefix(p.String(), "Priority(") {
			t.Errorf("%d has no name", p)
		}
	}

	if got := sendqueue.Priority(9).String(); got != "Priority(9)" {
		t.Errorf("String = %q", got)
	}

	for k := sendqueue.EventSent; k <= sendqueue.EventQueueWait; k++ {
		if strings.HasPrefix(k.String(), "EventKind(") {
			t.Errorf("%d has no name", k)
		}
	}

	if got := sendqueue.EventKind(99).String(); got != "EventKind(99)" {
		t.Errorf("String = %q", got)
	}
}
