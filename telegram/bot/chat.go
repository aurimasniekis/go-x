package bot

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
)

// maxDeleteMessages is the most message IDs deleteMessages accepts.
const maxDeleteMessages = 100

// EditMessageReplyMarkupParams are the parameters of editMessageReplyMarkup.
// Name the message with ChatID and MessageID, or with InlineMessageID for a
// message sent in inline mode.
type EditMessageReplyMarkupParams struct {
	ChatID          int64  `json:"chat_id,omitempty"`
	MessageID       int64  `json:"message_id,omitempty"`
	InlineMessageID string `json:"inline_message_id,omitempty"`
	// ReplyMarkup is the new inline keyboard. A nil or empty one removes
	// the buttons.
	ReplyMarkup *InlineKeyboardMarkup `json:"reply_markup"`
}

// EditMessageReplyMarkup replaces, or with an empty keyboard removes, the
// inline keyboard of a message. It returns the edited message, or the zero
// Message for an inline message. An edit that changes nothing fails with an
// *Error matching ErrNotModified.
func (c *Client) EditMessageReplyMarkup(ctx context.Context, p *EditMessageReplyMarkupParams) (Message, error) {
	if p == nil {
		return Message{}, errNilParams("editMessageReplyMarkup")
	}
	q := *p
	if q.ReplyMarkup == nil {
		q.ReplyMarkup = &InlineKeyboardMarkup{}
	}
	return c.editCall(ctx, "editMessageReplyMarkup", &q)
}

// DeleteMessage deletes a message. Telegram refuses messages older than 48
// hours in most chats and answers with a 400 *Error.
func (c *Client) DeleteMessage(ctx context.Context, chatID, messageID int64) error {
	params := struct {
		ChatID    int64 `json:"chat_id"`
		MessageID int64 `json:"message_id"`
	}{chatID, messageID}
	return c.call(ctx, "deleteMessage", params, nil)
}

// DeleteMessages deletes 1-100 messages of one chat in one call. Messages
// that cannot be deleted are skipped by Telegram without an error. It
// returns ErrInvalidRequest, without sending anything, for no IDs or more
// than 100.
func (c *Client) DeleteMessages(ctx context.Context, chatID int64, messageIDs []int64) error {
	if len(messageIDs) == 0 || len(messageIDs) > maxDeleteMessages {
		return fmt.Errorf("bot: deleteMessages: %w: need 1-%d message IDs", ErrInvalidRequest, maxDeleteMessages)
	}
	params := struct {
		ChatID     int64   `json:"chat_id"`
		MessageIDs []int64 `json:"message_ids"`
	}{chatID, messageIDs}
	return c.call(ctx, "deleteMessages", params, nil)
}

// GetChat returns the up-to-date information about a chat. Only the fields
// Chat declares are decoded; use Call for the rest.
func (c *Client) GetChat(ctx context.Context, chatID int64) (Chat, error) {
	params := struct {
		ChatID int64 `json:"chat_id"`
	}{chatID}
	var chat Chat
	err := c.call(ctx, "getChat", params, &chat)
	return chat, err
}

// LeaveChat makes the bot leave a group, supergroup or channel.
func (c *Client) LeaveChat(ctx context.Context, chatID int64) error {
	params := struct {
		ChatID int64 `json:"chat_id"`
	}{chatID}
	return c.call(ctx, "leaveChat", params, nil)
}

// PinChatMessageParams are the parameters of pinChatMessage.
type PinChatMessageParams struct {
	ChatID    int64 `json:"chat_id"`
	MessageID int64 `json:"message_id"`
	// DisableNotification pins without notifying the members.
	DisableNotification bool `json:"disable_notification,omitempty"`
}

// PinChatMessage pins a message in a chat. The bot needs the right to pin
// messages (or to edit messages in a channel).
func (c *Client) PinChatMessage(ctx context.Context, p *PinChatMessageParams) error {
	if p == nil {
		return errNilParams("pinChatMessage")
	}
	return c.call(ctx, "pinChatMessage", p, nil)
}

// UnpinChatMessageParams are the parameters of unpinChatMessage.
type UnpinChatMessageParams struct {
	ChatID int64 `json:"chat_id"`
	// MessageID is the message to unpin; zero unpins the most recent
	// pinned message.
	MessageID int64 `json:"message_id,omitempty"`
}

// UnpinChatMessage unpins a message, or the most recent pinned one when
// MessageID is zero.
func (c *Client) UnpinChatMessage(ctx context.Context, p *UnpinChatMessageParams) error {
	if p == nil {
		return errNilParams("unpinChatMessage")
	}
	return c.call(ctx, "unpinChatMessage", p, nil)
}

// WebhookInfo is the webhook status GetWebhookInfo returns.
//
// Its fmt and slog output hides the URL's path and query, which can be
// secrets, but its JSON encoding is the wire format with the complete URL:
// never log or store the JSON form. The %p verb is not covered by Format.
type WebhookInfo struct {
	// URL is the registered webhook URL, empty when none is set.
	URL                  string `json:"url"`
	HasCustomCertificate bool   `json:"has_custom_certificate"`
	PendingUpdateCount   int    `json:"pending_update_count"`
	IPAddress            string `json:"ip_address,omitempty"`
	// LastErrorDate is the Unix time in seconds of the last delivery error.
	LastErrorDate    int64    `json:"last_error_date,omitempty"`
	LastErrorMessage string   `json:"last_error_message,omitempty"`
	MaxConnections   int      `json:"max_connections,omitempty"`
	AllowedUpdates   []string `json:"allowed_updates,omitempty"`
}

// Format implements fmt.Formatter for every verb. It omits the URL's path
// and query.
func (w WebhookInfo) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "bot.WebhookInfo{Host: %q, Pending: %d, LastError: %q}",
		webhookHost(w.URL), w.PendingUpdateCount, w.LastErrorMessage)
}

// LogValue implements slog.LogValuer; see Format.
func (w WebhookInfo) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("host", webhookHost(w.URL)),
		slog.Int("pending_update_count", w.PendingUpdateCount),
		slog.String("last_error_message", w.LastErrorMessage),
	)
}

// webhookHost returns only the host of a webhook URL.
func webhookHost(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Host
	}
	return ""
}

// GetWebhookInfo returns the current webhook status. The URL, which may
// carry a secret path, is part of the answer; see WebhookInfo for logging.
func (c *Client) GetWebhookInfo(ctx context.Context) (WebhookInfo, error) {
	var w WebhookInfo
	err := c.call(ctx, "getWebhookInfo", nil, &w)
	return w, err
}

// BotCommand is one entry of the bot's command menu.
type BotCommand struct { //nolint:revive // name kept from the telegram module for a drop-in move
	// Command is the text without the slash: 1-32 characters of a-z, 0-9
	// and _.
	Command string `json:"command"`
	// Description is 1-256 characters.
	Description string `json:"description"`
}

// Scopes of a BotCommandScope.
const (
	// CommandScopeDefault applies to everyone not covered by a narrower
	// scope.
	CommandScopeDefault = "default"
	// CommandScopeAllPrivateChats applies to every private chat.
	CommandScopeAllPrivateChats = "all_private_chats"
	// CommandScopeAllGroupChats applies to every group and supergroup.
	CommandScopeAllGroupChats = "all_group_chats"
	// CommandScopeAllChatAdministrators applies to every group
	// administrator.
	CommandScopeAllChatAdministrators = "all_chat_administrators"
	// CommandScopeChat applies to one chat (BotCommandScope.ChatID).
	CommandScopeChat = "chat"
	// CommandScopeChatAdministrators applies to the administrators of one
	// chat.
	CommandScopeChatAdministrators = "chat_administrators"
	// CommandScopeChatMember applies to one member of one chat.
	CommandScopeChatMember = "chat_member"
)

// BotCommandScope selects whom a command list applies to. Type is one of
// the CommandScope constants; ChatID is required for the chat scopes and
// UserID for CommandScopeChatMember.
type BotCommandScope struct { //nolint:revive // name kept from the telegram module for a drop-in move
	Type   string `json:"type"`
	ChatID int64  `json:"chat_id,omitempty"`
	UserID int64  `json:"user_id,omitempty"`
}

// SetMyCommandsParams are the parameters of setMyCommands.
type SetMyCommandsParams struct {
	// Commands is the list of 0-100 commands; an empty list removes the
	// commands of the scope and language.
	Commands []BotCommand `json:"commands"`
	// Scope selects whom the list applies to; nil means the default scope.
	Scope *BotCommandScope `json:"scope,omitempty"`
	// LanguageCode is a two-letter ISO 639-1 code; empty applies to users
	// without a more specific list.
	LanguageCode string `json:"language_code,omitempty"`
}

// SetMyCommands changes the bot's command menu. It returns
// ErrInvalidRequest, without sending anything, for more than 100 commands.
func (c *Client) SetMyCommands(ctx context.Context, p *SetMyCommandsParams) error {
	if p == nil {
		return errNilParams("setMyCommands")
	}
	if len(p.Commands) > 100 {
		return fmt.Errorf("bot: setMyCommands: %w: at most 100 commands", ErrInvalidRequest)
	}
	q := *p
	if q.Commands == nil {
		q.Commands = []BotCommand{}
	}
	return c.call(ctx, "setMyCommands", &q, nil)
}

// Types of a MenuButton.
const (
	// MenuButtonCommands shows the bot's command list.
	MenuButtonCommands = "commands"
	// MenuButtonWebApp launches a Web App.
	MenuButtonWebApp = "web_app"
	// MenuButtonDefault falls back to the default menu button.
	MenuButtonDefault = "default"
)

// MenuButton is the bot's menu button in a private chat. Type is one of
// the MenuButton constants; Text and WebApp are set only for
// MenuButtonWebApp.
type MenuButton struct {
	Type   string      `json:"type"`
	Text   string      `json:"text,omitempty"`
	WebApp *WebAppInfo `json:"web_app,omitempty"`
}

// SetChatMenuButtonParams are the parameters of setChatMenuButton.
type SetChatMenuButtonParams struct {
	// ChatID is the private chat to change; zero changes the default menu
	// button.
	ChatID int64 `json:"chat_id,omitempty"`
	// MenuButton is the new button; nil means MenuButtonDefault.
	MenuButton *MenuButton `json:"menu_button,omitempty"`
}

// SetChatMenuButton changes the bot's menu button in a private chat, or
// the default one.
func (c *Client) SetChatMenuButton(ctx context.Context, p *SetChatMenuButtonParams) error {
	if p == nil {
		return errNilParams("setChatMenuButton")
	}
	return c.call(ctx, "setChatMenuButton", p, nil)
}

// ForumTopic is a forum topic as CreateForumTopic returns it.
type ForumTopic struct {
	// MessageThreadID is the topic's ID, the MessageThreadID of its
	// messages.
	MessageThreadID   int64  `json:"message_thread_id"`
	Name              string `json:"name"`
	IconColor         int    `json:"icon_color"`
	IconCustomEmojiID string `json:"icon_custom_emoji_id,omitempty"`
}

// CreateForumTopicParams are the parameters of createForumTopic.
type CreateForumTopicParams struct {
	ChatID int64  `json:"chat_id"`
	Name   string `json:"name"`
	// IconColor is one of 7322096, 16766590, 13338331, 9367192, 16749490
	// or 16478047; zero lets Telegram choose.
	IconColor         int    `json:"icon_color,omitempty"`
	IconCustomEmojiID string `json:"icon_custom_emoji_id,omitempty"`
}

// CreateForumTopic creates a topic in a forum supergroup (or in a private
// chat with topics enabled) and returns it. The bot needs the right to
// manage topics. It returns ErrInvalidRequest, without sending anything,
// for a Name that is empty or longer than 128 characters.
func (c *Client) CreateForumTopic(ctx context.Context, p *CreateForumTopicParams) (ForumTopic, error) {
	if p == nil {
		return ForumTopic{}, errNilParams("createForumTopic")
	}
	if n := len([]rune(p.Name)); n == 0 || n > 128 {
		return ForumTopic{}, fmt.Errorf("bot: createForumTopic: %w: the name must be 1-128 characters", ErrInvalidRequest)
	}
	var t ForumTopic
	err := c.call(ctx, "createForumTopic", p, &t)
	return t, err
}

// EditForumTopicParams are the parameters of editForumTopic.
type EditForumTopicParams struct {
	ChatID          int64 `json:"chat_id"`
	MessageThreadID int64 `json:"message_thread_id"`
	// Name is the new name; empty keeps the current one.
	Name string `json:"name,omitempty"`
	// IconCustomEmojiID is the new icon: nil keeps it, a pointer to the
	// empty string removes it.
	IconCustomEmojiID *string `json:"icon_custom_emoji_id,omitempty"`
}

// EditForumTopic renames a topic or changes its icon. A topic that no
// longer exists fails with an *Error matching ErrTopicGone; an edit that
// changes nothing fails with one matching ErrNotModified.
func (c *Client) EditForumTopic(ctx context.Context, p *EditForumTopicParams) error {
	if p == nil {
		return errNilParams("editForumTopic")
	}
	return c.call(ctx, "editForumTopic", p, nil)
}
