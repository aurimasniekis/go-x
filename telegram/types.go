package telegram

import "time"

// ParseMode selects how Telegram parses entities in a message text.
type ParseMode string

// Parse modes. The empty ParseMode sends plain text (or explicit
// Entities).
const (
	// ParseModeHTML parses a subset of HTML tags; escape user text with
	// html.EscapeString.
	ParseModeHTML ParseMode = "HTML"
	// ParseModeMarkdownV2 parses Telegram's MarkdownV2 syntax.
	ParseModeMarkdownV2 ParseMode = "MarkdownV2"
)

// Update kinds for GetUpdatesParams.AllowedUpdates and
// SetWebhookParams.AllowedUpdates: the names of the Update fields.
const (
	// UpdateMessage is the kind of Update.Message: a new incoming message.
	UpdateMessage = "message"
	// UpdateEditedMessage is the kind of Update.EditedMessage: an edit of a
	// message the bot can see.
	UpdateEditedMessage = "edited_message"
	// UpdateChannelPost is the kind of Update.ChannelPost: a new post in a
	// channel the bot is in.
	UpdateChannelPost = "channel_post"
	// UpdateEditedChannelPost is the kind of Update.EditedChannelPost: an
	// edit of a channel post.
	UpdateEditedChannelPost = "edited_channel_post"
	// UpdateCallbackQuery is the kind of Update.CallbackQuery: a tap on an
	// inline keyboard button.
	UpdateCallbackQuery = "callback_query"
	// UpdateMyChatMember is the kind of Update.MyChatMember: the bot's own
	// membership in a chat changed (added, removed, blocked by a user).
	UpdateMyChatMember = "my_chat_member"
)

// User is a Telegram user or bot.
type User struct {
	ID           int64  `json:"id"`
	IsBot        bool   `json:"is_bot"`
	FirstName    string `json:"first_name"`
	LastName     string `json:"last_name,omitempty"`
	Username     string `json:"username,omitempty"`
	LanguageCode string `json:"language_code,omitempty"`
	// HasTopicsEnabled is set by GetMe for a bot whose private chats have
	// topics enabled.
	HasTopicsEnabled bool `json:"has_topics_enabled,omitempty"`
	// AllowsUsersToCreateTopics is set by GetMe for a bot whose users may
	// create topics in their private chat with it.
	AllowsUsersToCreateTopics bool `json:"allows_users_to_create_topics,omitempty"`
}

// Chat is a private chat, group, supergroup or channel.
type Chat struct {
	ID int64 `json:"id"`
	// Type is "private", "group", "supergroup" or "channel".
	Type      string `json:"type"`
	Title     string `json:"title,omitempty"`
	Username  string `json:"username,omitempty"`
	FirstName string `json:"first_name,omitempty"`
	LastName  string `json:"last_name,omitempty"`
	IsForum   bool   `json:"is_forum,omitempty"`
	// Description and InviteLink are set only by GetChat.
	Description string `json:"description,omitempty"`
	InviteLink  string `json:"invite_link,omitempty"`
}

// MessageEntity marks a special part of a message text: a command, a
// link, bold text, ... Offset and Length count UTF-16 code units.
type MessageEntity struct {
	Type     string `json:"type"`
	Offset   int    `json:"offset"`
	Length   int    `json:"length"`
	URL      string `json:"url,omitempty"`
	User     *User  `json:"user,omitempty"`
	Language string `json:"language,omitempty"`
	// CustomEmojiID is set for the "custom_emoji" type.
	CustomEmojiID string `json:"custom_emoji_id,omitempty"`
}

// PhotoSize is one size of a photo; Message.Photo lists them from the
// smallest to the largest.
type PhotoSize struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// Document is a general file attached to a message.
type Document struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	FileName     string `json:"file_name,omitempty"`
	MimeType     string `json:"mime_type,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// Audio is a music file attached to a message.
type Audio struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Duration     int    `json:"duration"`
	Title        string `json:"title,omitempty"`
	FileName     string `json:"file_name,omitempty"`
	MimeType     string `json:"mime_type,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// Voice is a voice note attached to a message.
type Voice struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Duration     int    `json:"duration"`
	MimeType     string `json:"mime_type,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// Video is a video file attached to a message.
type Video struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Duration     int    `json:"duration"`
	FileName     string `json:"file_name,omitempty"`
	MimeType     string `json:"mime_type,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// Animation is a GIF or an H.264/MPEG-4 AVC video without sound attached to
// a message.
type Animation struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Duration     int    `json:"duration"`
	FileName     string `json:"file_name,omitempty"`
	MimeType     string `json:"mime_type,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// VideoNote is a round video message.
type VideoNote struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Length       int    `json:"length"`
	Duration     int    `json:"duration"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// Sticker is a sticker attached to a message.
type Sticker struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Type         string `json:"type,omitempty"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Emoji        string `json:"emoji,omitempty"`
	SetName      string `json:"set_name,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// MessageOrigin says where a forwarded message came from. Type is "user",
// "hidden_user", "chat" or "channel"; the other fields depend on it.
type MessageOrigin struct {
	Type string `json:"type"`
	// Date is the Unix time in seconds the original message was sent.
	Date int64 `json:"date"`
	// SenderUser is set for type "user".
	SenderUser *User `json:"sender_user,omitempty"`
	// SenderUserName is set for type "hidden_user".
	SenderUserName string `json:"sender_user_name,omitempty"`
	// SenderChat is set for type "chat"; Chat for type "channel".
	SenderChat      *Chat  `json:"sender_chat,omitempty"`
	Chat            *Chat  `json:"chat,omitempty"`
	MessageID       int64  `json:"message_id,omitempty"`
	AuthorSignature string `json:"author_signature,omitempty"`
}

// Message is a message in a chat. It carries the fields most bots read;
// use Client.Call with your own type for the rest.
type Message struct {
	MessageID int64 `json:"message_id"`
	// MessageThreadID is the forum topic the message belongs to.
	MessageThreadID int64 `json:"message_thread_id,omitempty"`
	From            *User `json:"from,omitempty"`
	// SenderChat is set for messages sent on behalf of a chat (channel
	// posts, anonymous group administrators).
	SenderChat *Chat `json:"sender_chat,omitempty"`
	// Date is the Unix time in seconds the message was sent; see Time. It
	// is zero for an inaccessible message in a CallbackQuery.
	Date           int64           `json:"date"`
	Chat           Chat            `json:"chat"`
	ReplyToMessage *Message        `json:"reply_to_message,omitempty"`
	EditDate       int64           `json:"edit_date,omitempty"`
	MediaGroupID   string          `json:"media_group_id,omitempty"`
	Text           string          `json:"text,omitempty"`
	Entities       []MessageEntity `json:"entities,omitempty"`
	Caption        string          `json:"caption,omitempty"`
	// CaptionEntities mark the special parts of Caption.
	CaptionEntities []MessageEntity `json:"caption_entities,omitempty"`
	// ForwardOrigin is set for a forwarded message.
	ForwardOrigin *MessageOrigin `json:"forward_origin,omitempty"`
	// IsTopicMessage is set for a message sent in a forum topic.
	IsTopicMessage bool        `json:"is_topic_message,omitempty"`
	Photo          []PhotoSize `json:"photo,omitempty"`
	Document       *Document   `json:"document,omitempty"`
	Audio          *Audio      `json:"audio,omitempty"`
	Voice          *Voice      `json:"voice,omitempty"`
	Video          *Video      `json:"video,omitempty"`
	Animation      *Animation  `json:"animation,omitempty"`
	VideoNote      *VideoNote  `json:"video_note,omitempty"`
	Sticker        *Sticker    `json:"sticker,omitempty"`
}

// Time returns Date as a UTC time, or the zero time when Date is zero.
func (m *Message) Time() time.Time {
	if m.Date == 0 {
		return time.Time{}
	}
	return time.Unix(m.Date, 0).UTC()
}

// CallbackQuery is a tap on an inline keyboard button. Answer every one
// with Client.AnswerCallbackQuery, or the user's client keeps showing a
// progress indicator.
type CallbackQuery struct {
	ID   string `json:"id"`
	From User   `json:"from"`
	// Message is the message with the button; nil for a message sent in
	// inline mode, which InlineMessageID names instead.
	Message         *Message `json:"message,omitempty"`
	InlineMessageID string   `json:"inline_message_id,omitempty"`
	ChatInstance    string   `json:"chat_instance"`
	// Data is the button's callback_data (1-64 bytes).
	Data string `json:"data,omitempty"`
}

// Update is one incoming update. At most one of its pointer fields is set;
// all are nil for kinds this type does not carry.
type Update struct {
	// UpdateID increases by one per update. Pass the largest one seen plus
	// one as GetUpdatesParams.Offset to confirm the updates before it.
	UpdateID          int64          `json:"update_id"`
	Message           *Message       `json:"message,omitempty"`
	EditedMessage     *Message       `json:"edited_message,omitempty"`
	ChannelPost       *Message       `json:"channel_post,omitempty"`
	EditedChannelPost *Message       `json:"edited_channel_post,omitempty"`
	CallbackQuery     *CallbackQuery `json:"callback_query,omitempty"`
	// MyChatMember is set when the bot's own membership in a chat changed.
	MyChatMember *ChatMemberUpdated `json:"my_chat_member,omitempty"`
}

// ChatMember is a user's membership in a chat. It carries the status and
// the user; use Client.Call with your own type for the permission flags.
type ChatMember struct {
	// Status is "creator", "administrator", "member", "restricted", "left"
	// or "kicked".
	Status string `json:"status"`
	User   User   `json:"user"`
}

// ChatMemberUpdated is a change of a chat member's status, as delivered in
// Update.MyChatMember for the bot itself.
type ChatMemberUpdated struct {
	Chat Chat `json:"chat"`
	// From is the user who made the change.
	From User `json:"from"`
	// Date is the Unix time in seconds of the change.
	Date          int64      `json:"date"`
	OldChatMember ChatMember `json:"old_chat_member"`
	NewChatMember ChatMember `json:"new_chat_member"`
}

// File is a file ready to download, as GetFile returns it.
type File struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	// FileSize is the size in bytes, zero when unknown.
	FileSize int64 `json:"file_size,omitempty"`
	// FilePath is the relative path Download fetches. Telegram keeps it
	// valid for at least an hour; call GetFile again after that.
	FilePath string `json:"file_path,omitempty"`
}

// LinkPreviewOptions controls the link preview of a message.
type LinkPreviewOptions struct {
	IsDisabled bool `json:"is_disabled,omitempty"`
	// URL is the link to preview instead of the first one in the text.
	URL string `json:"url,omitempty"`
}

// ReplyParameters makes a message a reply.
type ReplyParameters struct {
	MessageID int64 `json:"message_id"`
	// ChatID is the chat of the message replied to, when it is not the
	// chat the reply goes to.
	ChatID                   int64 `json:"chat_id,omitempty"`
	AllowSendingWithoutReply bool  `json:"allow_sending_without_reply,omitempty"`
}
