package telegram_test

import (
	"encoding/json"
	"testing"

	"github.com/aurimasniekis/go-x/telegram"
)

func TestReplyMarkupEncoding(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   telegram.ReplyMarkup
		want string
	}{
		{"inline keyboard", &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{{
			{Text: "a", CallbackData: "x", Style: telegram.ButtonStyleDanger},
			{Text: "b", WebApp: &telegram.WebAppInfo{URL: "https://example.com/app"}},
			{Text: "c", CopyText: &telegram.CopyTextButton{Text: "copy me"}},
		}}}, `{"inline_keyboard":[[{"text":"a","callback_data":"x","style":"danger"},{"text":"b","web_app":{"url":"https://example.com/app"}},{"text":"c","copy_text":{"text":"copy me"}}]]}`},
		{"empty keyboard", &telegram.InlineKeyboardMarkup{}, `{"inline_keyboard":[]}`},
		{"force reply", &telegram.ForceReply{}, `{"force_reply":true}`},
		{"force reply options", &telegram.ForceReply{InputFieldPlaceholder: "Name?", Selective: true}, `{"force_reply":true,"input_field_placeholder":"Name?","selective":true}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, err := json.Marshal(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if !jsonEqual(t, b, tt.want) {
				t.Fatalf("json = %s, want %s", b, tt.want)
			}
		})
	}
}

func TestSendMessageAcceptsForceReply(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{result: `{"message_id":1,"date":1,"chat":{"id":1,"type":"private"}}`}
	_, err := newClient(t, rt).SendMessage(t.Context(), &telegram.SendMessageParams{
		ChatID: 1, Text: "name?", ReplyMarkup: &telegram.ForceReply{InputFieldPlaceholder: "Name"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"chat_id":1,"text":"name?","reply_markup":{"force_reply":true,"input_field_placeholder":"Name"}}`
	if got := rt.requests()[0].Body; !jsonEqual(t, got, want) {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

func TestUpdateDecodesNewFields(t *testing.T) {
	t.Parallel()
	const raw = `{"update_id":1,"my_chat_member":{"chat":{"id":-5,"type":"group"},"from":{"id":2,"is_bot":false,"first_name":"A"},"date":9,
"old_chat_member":{"status":"member","user":{"id":3,"is_bot":true,"first_name":"B","has_topics_enabled":true,"allows_users_to_create_topics":true}},
"new_chat_member":{"status":"kicked","user":{"id":3,"is_bot":true,"first_name":"B"}}}}`
	var u telegram.Update
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatal(err)
	}
	m := u.MyChatMember
	if m == nil || m.NewChatMember.Status != "kicked" || m.Chat.ID != -5 || !m.OldChatMember.User.HasTopicsEnabled || !m.OldChatMember.User.AllowsUsersToCreateTopics {
		t.Fatalf("my_chat_member = %+v", m)
	}
	const msg = `{"message_id":1,"date":1,"chat":{"id":1,"type":"private"},"caption":"hi",
"caption_entities":[{"type":"custom_emoji","offset":0,"length":2,"custom_emoji_id":"55"}],
"forward_origin":{"type":"user","date":5,"sender_user":{"id":9,"is_bot":false,"first_name":"F"}},
"video":{"file_id":"v","file_unique_id":"u","width":1,"height":2,"duration":3},
"animation":{"file_id":"a","file_unique_id":"u"},"video_note":{"file_id":"n","file_unique_id":"u"},"sticker":{"file_id":"s","file_unique_id":"u"}}`
	var mm telegram.Message
	if err := json.Unmarshal([]byte(msg), &mm); err != nil {
		t.Fatal(err)
	}
	if len(mm.CaptionEntities) != 1 || mm.CaptionEntities[0].CustomEmojiID != "55" || mm.ForwardOrigin == nil || mm.ForwardOrigin.SenderUser.ID != 9 ||
		mm.Video == nil || mm.Animation == nil || mm.VideoNote == nil || mm.Sticker == nil {
		t.Fatalf("message = %+v", mm)
	}
}
