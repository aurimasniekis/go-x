package telegramtest

import (
	"net/http"
	"strings"
)

type topic struct {
	name           string
	closed, absent bool
}

// maxTopicName is the longest forum topic name, in UTF-16 code units.
const maxTopicName = 128

// DisableTopics makes createForumTopic fail for chatID with "the chat is
// not a forum", like a chat whose topics are turned off.
func (s *Server) DisableTopics(chatID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noTopics[chatID] = true
}

// GoneTopics makes every send into a topic of chatID (any thread, even one
// just created) answer "message thread not found", like a chat whose topics
// all vanished: telegram.ErrTopicGone matches the error. Sends without a
// thread still work.
func (s *Server) GoneTopics(chatID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.goneAll[chatID] = true
}

// CloseTopic closes a topic: sends to it fail with TOPIC_CLOSED. It does
// nothing for a topic the fake did not create.
func (s *Server) CloseTopic(chatID, thread int64) {
	s.setTopic(chatID, thread, func(t *topic) { t.closed = true })
}

// DeleteTopic deletes a topic: sends to it fail with "message thread not
// found". It does nothing for a topic the fake did not create.
func (s *Server) DeleteTopic(chatID, thread int64) {
	s.setTopic(chatID, thread, func(t *topic) { t.absent = true })
}

func (s *Server) setTopic(chatID, thread int64, f func(*topic)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.topics[chatID][thread]; t != nil {
		f(t)
	}
}

// Topics returns the live topics created in a chat: thread ID to name.
func (s *Server) Topics(chatID int64) map[int64]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[int64]string{}
	for id, t := range s.topics[chatID] {
		if !t.absent {
			out[id] = t.name
		}
	}
	return out
}

// SetBotTopics sets what getMe reports about topics: has_topics_enabled
// (topic mode on in private chats) and allows_users_to_create_topics. It
// changes nothing else: createForumTopic works as DisableTopics says.
func (s *Server) SetBotTopics(hasTopics, allowsUserTopics bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bot.HasTopicsEnabled = hasTopics
	s.bot.AllowsUsersToCreateTopics = allowsUserTopics
}

// Pinned returns the IDs of the messages pinned in chatID, oldest pin
// first.
func (s *Server) Pinned(chatID int64) []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.pinned[chatID]...)
}

// editForumTopicLocked renames a topic (name up to 128 units; empty keeps
// it). A topic that does not exist or was deleted cannot be edited; a closed
// one can.
func (s *Server) editForumTopicLocked(p params) (any, *apiError) {
	chat, e := s.targetLocked(p)
	if e != nil {
		return nil, e
	}
	n, _ := p.int64("message_thread_id")
	t := s.topics[chat.ID][n]
	if t == nil || t.absent {
		return nil, badRequest("message thread not found")
	}
	name := p.str("name")
	if utf16Len(name) > maxTopicName {
		return nil, badRequest("topic name is invalid")
	}
	if name != "" {
		t.name = name
	}
	return true, nil
}

func (s *Server) createForumTopicLocked(p params) (any, *apiError) {
	chat, e := s.targetLocked(p)
	if e != nil {
		return nil, e
	}
	if s.noTopics[chat.ID] {
		return nil, badRequest("the chat is not a forum")
	}
	name := p.str("name")
	if n := utf16Len(name); n == 0 || n > maxTopicName || strings.TrimSpace(name) == "" {
		return nil, badRequest("topic name is invalid")
	}
	s.nextMsg[chat.ID]++
	id := s.nextMsg[chat.ID]
	if s.topics[chat.ID] == nil {
		s.topics[chat.ID] = map[int64]*topic{}
	}
	s.topics[chat.ID][id] = &topic{name: name}
	return map[string]any{"message_thread_id": id, "name": name, "icon_color": 7322096}, nil
}

// threadLocked refuses a send into a topic that was closed or deleted. A
// thread the fake never created is allowed.
func (s *Server) threadLocked(chatID int64, p params) *apiError {
	n, ok := p.int64("message_thread_id")
	if !ok || n == 0 {
		return nil
	}
	if s.goneAll[chatID] {
		return &apiError{code: http.StatusBadRequest, desc: "Bad Request: message thread not found"}
	}
	t := s.topics[chatID][n]
	switch {
	case t == nil:
		return nil
	case t.absent:
		return &apiError{code: http.StatusBadRequest, desc: "Bad Request: message thread not found"}
	case t.closed:
		return &apiError{code: http.StatusBadRequest, desc: "Bad Request: TOPIC_CLOSED"}
	}
	return nil
}
