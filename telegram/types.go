package telegram

import (
	"encoding/json"
	"time"
)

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
)

// User is a Telegram user or bot.
type User struct {
	ID           int64  `json:"id"`
	IsBot        bool   `json:"is_bot"`
	FirstName    string `json:"first_name"`
	LastName     string `json:"last_name,omitempty"`
	Username     string `json:"username,omitempty"`
	LanguageCode string `json:"language_code,omitempty"`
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
	Photo          []PhotoSize     `json:"photo,omitempty"`
	Document       *Document       `json:"document,omitempty"`
	Audio          *Audio          `json:"audio,omitempty"`
	Voice          *Voice          `json:"voice,omitempty"`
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

// InlineKeyboardButton is one button of an inline keyboard. Set exactly
// one of CallbackData and URL.
type InlineKeyboardButton struct {
	Text string `json:"text"`
	// CallbackData comes back in CallbackQuery.Data (1-64 bytes).
	CallbackData string `json:"callback_data,omitempty"`
	URL          string `json:"url,omitempty"`
}

// InlineKeyboardMarkup is an inline keyboard attached to a message: rows
// of buttons. An empty keyboard, which removes the buttons in an edit,
// encodes as "inline_keyboard": [].
type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

// MarshalJSON encodes a nil InlineKeyboard as an empty list, which
// Telegram requires.
func (m InlineKeyboardMarkup) MarshalJSON() ([]byte, error) {
	type plain InlineKeyboardMarkup
	if m.InlineKeyboard == nil {
		m.InlineKeyboard = [][]InlineKeyboardButton{}
	}
	return json.Marshal(plain(m)) //nolint:wrapcheck // called by encoding/json, which adds its own context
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
