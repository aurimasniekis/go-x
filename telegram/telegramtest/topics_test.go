package telegramtest_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
)

func TestForumTopics(t *testing.T) {
	t.Parallel()
	const chat = int64(-100)
	tests := []struct {
		name string
		prep func(*fakeEnv) int64 // returns the thread to send into
		want func(error) bool
	}{
		{name: "live topic", prep: func(e *fakeEnv) int64 { return e.topic("work") }, want: func(err error) bool { return err == nil }},
		{name: "closed topic", prep: func(e *fakeEnv) int64 {
			id := e.topic("work")
			e.srv.CloseTopic(chat, id)
			return id
		}, want: func(err error) bool {
			var e *telegram.Error
			return errors.As(err, &e) && strings.Contains(e.Description, "TOPIC_CLOSED") && !telegram.IsTopicGone(err)
		}},
		{name: "deleted topic", prep: func(e *fakeEnv) int64 {
			id := e.topic("work")
			e.srv.DeleteTopic(chat, id)
			return id
		}, want: telegram.IsTopicGone},
		{name: "all topics gone", prep: func(e *fakeEnv) int64 {
			id := e.topic("work")
			e.srv.GoneTopics(chat)
			return id
		}, want: telegram.IsTopicGone},
		{name: "unknown thread is allowed", prep: func(*fakeEnv) int64 { return 999 }, want: func(err error) bool { return err == nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv, c, _ := setup(t)
			e := &fakeEnv{t: t, srv: srv, c: c, chat: chat}
			thread := tt.prep(e)
			m, err := c.SendMessage(t.Context(), &telegram.SendMessageParams{ChatID: chat, MessageThreadID: thread, Text: "x"})
			if !tt.want(err) {
				t.Fatalf("SendMessage into the topic: %v", err)
			}
			if err == nil && (m.MessageThreadID != thread || !m.IsTopicMessage) {
				t.Errorf("message = %+v, want thread %d and is_topic_message", m, thread)
			}
			if _, err := send(t, c, chat, "no topic"); err != nil {
				t.Errorf("a send without a thread should work: %v", err)
			}
		})
	}
}

type fakeEnv struct {
	t   *testing.T
	srv interface {
		CloseTopic(int64, int64)
		DeleteTopic(int64, int64)
		GoneTopics(int64)
	}
	c    *telegram.Client
	chat int64
}

func (e *fakeEnv) topic(name string) int64 {
	e.t.Helper()
	ft, err := e.c.CreateForumTopic(e.t.Context(), &telegram.CreateForumTopicParams{ChatID: e.chat, Name: name})
	if err != nil {
		e.t.Fatalf("CreateForumTopic: %v", err)
	}
	return ft.MessageThreadID
}

func TestCreateAndEditTopics(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	const chat = int64(-100)
	ft, err := c.CreateForumTopic(t.Context(), &telegram.CreateForumTopicParams{ChatID: chat, Name: "one"})
	if err != nil || ft.Name != "one" || ft.MessageThreadID == 0 {
		t.Fatalf("CreateForumTopic = %+v, %v", ft, err)
	}
	if err := c.EditForumTopic(t.Context(), &telegram.EditForumTopicParams{ChatID: chat, MessageThreadID: ft.MessageThreadID, Name: "renamed"}); err != nil {
		t.Fatalf("EditForumTopic: %v", err)
	}
	if got := srv.Topics(chat); len(got) != 1 || got[ft.MessageThreadID] != "renamed" {
		t.Fatalf("Topics = %v, want the renamed topic", got)
	}
	srv.CloseTopic(chat, ft.MessageThreadID)
	if err := c.EditForumTopic(t.Context(), &telegram.EditForumTopicParams{ChatID: chat, MessageThreadID: ft.MessageThreadID, Name: "closed"}); err != nil {
		t.Errorf("a closed topic can be renamed: %v", err)
	}
	srv.DeleteTopic(chat, ft.MessageThreadID)
	err = c.EditForumTopic(t.Context(), &telegram.EditForumTopicParams{ChatID: chat, MessageThreadID: ft.MessageThreadID, Name: "x"})
	if !telegram.IsTopicGone(err) {
		t.Errorf("EditForumTopic on a deleted topic: %v, want ErrTopicGone", err)
	}
	if got := srv.Topics(chat); len(got) != 0 {
		t.Errorf("Topics = %v, want none after DeleteTopic", got)
	}
	// Closing or deleting a topic the fake never created changes nothing.
	srv.CloseTopic(chat, 12345)
	srv.DeleteTopic(chat, 12345)
	err = c.EditForumTopic(t.Context(), &telegram.EditForumTopicParams{ChatID: chat, MessageThreadID: 12345, Name: "x"})
	if !telegram.IsTopicGone(err) {
		t.Errorf("EditForumTopic on an unknown topic: %v, want ErrTopicGone", err)
	}
}

func TestDisableTopics(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	const chat = int64(-100)
	srv.DisableTopics(chat)
	_, err := c.CreateForumTopic(t.Context(), &telegram.CreateForumTopicParams{ChatID: chat, Name: "x"})
	var e *telegram.Error
	if !errors.As(err, &e) || e.Code != 400 || !strings.Contains(e.Description, "not a forum") {
		t.Fatalf("CreateForumTopic = %v, want 400 not a forum", err)
	}
	// Other chats are unaffected.
	if _, err := c.CreateForumTopic(t.Context(), &telegram.CreateForumTopicParams{ChatID: -200, Name: "x"}); err != nil {
		t.Fatalf("CreateForumTopic in another chat: %v", err)
	}
}

func TestSetBotTopics(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	srv.SetBotTopics(true, true)
	me, err := c.GetMe(t.Context())
	if err != nil || !me.HasTopicsEnabled || !me.AllowsUsersToCreateTopics || !me.IsBot {
		t.Fatalf("GetMe = %+v, %v", me, err)
	}
	if me.ID != c.BotID() {
		t.Errorf("bot id %d != token id %d", me.ID, c.BotID())
	}
}

func TestTopicMessagesAreKeptApart(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	const chat = int64(-100)
	one, _ := c.CreateForumTopic(t.Context(), &telegram.CreateForumTopicParams{ChatID: chat, Name: "one"})
	for _, th := range []int64{one.MessageThreadID, 0, one.MessageThreadID} {
		if _, err := c.SendMessage(t.Context(), &telegram.SendMessageParams{ChatID: chat, MessageThreadID: th, Text: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for _, m := range srv.Messages(chat) {
		if m.MessageThreadID == one.MessageThreadID {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d messages in the topic, want 2", n)
	}
}
