package telegram

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// GetMe returns the bot's own user. It is the cheapest way to check that
// a token works: a revoked token fails with an *Error matching
// ErrUnauthorized.
func (c *Client) GetMe(ctx context.Context) (User, error) {
	var u User
	err := c.call(ctx, "getMe", nil, &u)
	return u, err
}

// SendMessageParams are the parameters of sendMessage. ChatID and Text are
// required; Text is 1-4096 characters after entity parsing.
type SendMessageParams struct {
	// ChatID is the target chat: a user ID, or a negative group, supergroup
	// or channel ID.
	ChatID int64 `json:"chat_id"`
	// MessageThreadID is the forum topic to post in.
	MessageThreadID     int64               `json:"message_thread_id,omitempty"`
	Text                string              `json:"text"`
	ParseMode           ParseMode           `json:"parse_mode,omitempty"`
	Entities            []MessageEntity     `json:"entities,omitempty"`
	LinkPreviewOptions  *LinkPreviewOptions `json:"link_preview_options,omitempty"`
	DisableNotification bool                `json:"disable_notification,omitempty"`
	ProtectContent      bool                `json:"protect_content,omitempty"`
	ReplyParameters     *ReplyParameters    `json:"reply_parameters,omitempty"`
	ReplyMarkup         ReplyMarkup         `json:"reply_markup,omitempty"`
}

// SendMessage sends a text message and returns it as Telegram stored it.
// Errors are *Error (for example ErrForbidden when the user blocked the
// bot, or a 400 with MigrateToChatID set) or *TransportError.
func (c *Client) SendMessage(ctx context.Context, p *SendMessageParams) (Message, error) {
	if p == nil {
		return Message{}, errNilParams("sendMessage")
	}
	// A typed nil pointer in the interface would encode as null; send none.
	switch mk := p.ReplyMarkup.(type) {
	case *InlineKeyboardMarkup:
		if mk == nil {
			cp := *p
			cp.ReplyMarkup = nil
			p = &cp
		}
	case *ForceReply:
		if mk == nil {
			cp := *p
			cp.ReplyMarkup = nil
			p = &cp
		}
	}
	var m Message
	err := c.call(ctx, "sendMessage", p, &m)
	return m, err
}

// EditMessageTextParams are the parameters of editMessageText. Name the
// message with ChatID and MessageID, or with InlineMessageID for a message
// sent in inline mode.
type EditMessageTextParams struct {
	ChatID             int64               `json:"chat_id,omitempty"`
	MessageID          int64               `json:"message_id,omitempty"`
	InlineMessageID    string              `json:"inline_message_id,omitempty"`
	Text               string              `json:"text"`
	ParseMode          ParseMode           `json:"parse_mode,omitempty"`
	Entities           []MessageEntity     `json:"entities,omitempty"`
	LinkPreviewOptions *LinkPreviewOptions `json:"link_preview_options,omitempty"`
	// ReplyMarkup is the new inline keyboard. An empty
	// InlineKeyboardMarkup removes the buttons. A ForceReply is not
	// accepted by Telegram on an edit.
	ReplyMarkup *InlineKeyboardMarkup `json:"reply_markup,omitempty"`
}

// EditMessageText replaces the text of a message and returns the edited
// message; for an inline message, whose edit Telegram answers with true,
// it returns the zero Message. An edit that changes nothing fails with an
// *Error matching ErrNotModified.
func (c *Client) EditMessageText(ctx context.Context, p *EditMessageTextParams) (Message, error) {
	if p == nil {
		return Message{}, errNilParams("editMessageText")
	}
	return c.editCall(ctx, "editMessageText", p)
}

// editCall runs an edit method whose answer is the edited message, or true
// for an inline message (the zero Message).
func (c *Client) editCall(ctx context.Context, method string, p any) (Message, error) {
	var raw json.RawMessage
	if err := c.call(ctx, method, p, &raw); err != nil {
		return Message{}, err
	}
	var m Message
	if bytes.Equal(bytes.TrimSpace(raw), []byte("true")) {
		return m, nil
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return Message{}, &Error{Method: method, Code: http.StatusOK, Description: "cannot decode result"}
	}
	return m, nil
}

// AnswerCallbackQueryParams are the parameters of answerCallbackQuery.
type AnswerCallbackQueryParams struct {
	CallbackQueryID string `json:"callback_query_id"`
	// Text is shown to the user as a notification (0-200 characters);
	// empty shows nothing.
	Text string `json:"text,omitempty"`
	// ShowAlert shows Text as an alert the user must dismiss.
	ShowAlert bool   `json:"show_alert,omitempty"`
	URL       string `json:"url,omitempty"`
	// CacheTime is how long clients may cache the answer, rounded down to
	// whole seconds.
	CacheTime time.Duration `json:"-"`
}

// AnswerCallbackQuery answers a button tap. Telegram accepts an answer
// only for a short time after the tap; a late one fails with a 400
// *Error, which is permanent.
func (c *Client) AnswerCallbackQuery(ctx context.Context, p *AnswerCallbackQueryParams) error {
	if p == nil {
		return errNilParams("answerCallbackQuery")
	}
	type wire struct {
		*AnswerCallbackQueryParams
		CacheTime int64 `json:"cache_time,omitempty"`
	}
	return c.call(ctx, "answerCallbackQuery", wire{p, int64(p.CacheTime / time.Second)}, nil)
}

// GetUpdatesParams are the parameters of getUpdates.
type GetUpdatesParams struct {
	// Offset is the first update to return: the largest UpdateID seen plus
	// one. Asking for it confirms every update before it, which Telegram
	// then forgets.
	Offset int64
	// Limit is the most updates to return, 1-100; zero means 100.
	Limit int
	// Timeout is how long Telegram holds the request open when there is
	// no update (long polling). Telegram counts whole seconds, so a
	// fraction is rounded up: 500ms is sent as one second, never as zero,
	// which would make the poll loop spin. Zero returns at once. The
	// context and any HTTP client timeout must allow for it.
	Timeout time.Duration
	// AllowedUpdates lists the update kinds to receive (UpdateMessage,
	// ...). Nil keeps the previous setting; an empty, non-nil list
	// receives every kind except a few Telegram sends only on request.
	AllowedUpdates []string
}

// GetUpdates long-polls for updates. It fails with an *Error matching
// ErrConflict while a webhook is set (call DeleteWebhook first) or when
// another process polls with the same token. A negative Timeout or Limit
// returns ErrInvalidRequest.
func (c *Client) GetUpdates(ctx context.Context, p GetUpdatesParams) ([]Update, error) {
	if p.Timeout < 0 || p.Limit < 0 {
		return nil, fmt.Errorf("telegram: getUpdates: %w: negative timeout or limit", ErrInvalidRequest)
	}
	timeout := int64(p.Timeout / time.Second)
	if p.Timeout%time.Second != 0 {
		timeout++ // round a fraction up, never down to zero
	}
	wire := struct {
		Offset         int64    `json:"offset,omitempty"`
		Limit          int      `json:"limit,omitempty"`
		Timeout        int64    `json:"timeout,omitempty"`
		AllowedUpdates []string `json:"allowed_updates,omitempty"`
	}{p.Offset, p.Limit, timeout, p.AllowedUpdates}
	var params any = wire
	if p.AllowedUpdates != nil && len(p.AllowedUpdates) == 0 {
		// omitempty drops an empty list, but it means "all kinds".
		params = struct {
			Offset         int64    `json:"offset,omitempty"`
			Limit          int      `json:"limit,omitempty"`
			Timeout        int64    `json:"timeout,omitempty"`
			AllowedUpdates []string `json:"allowed_updates"`
		}(wire)
	}
	var updates []Update
	if err := c.call(ctx, "getUpdates", params, &updates); err != nil {
		return nil, err
	}
	return updates, nil
}

// SecretTokenHeader is the request header in which Telegram sends a
// webhook's secret token.
const SecretTokenHeader = "X-Telegram-Bot-Api-Secret-Token" //nolint:gosec // a header name, not a credential

// SetWebhookParams are the parameters of setWebhook.
//
// Its fmt and slog output hides the secret token and the URL's path and
// query, but its JSON encoding (encoding/json, or a slog JSON handler that
// marshals it as a plain value) is the wire format and includes secret_token
// and the complete URL. Never log or store the JSON form. The %p verb is not
// covered by Format: do not print a SetWebhookParams with it.
type SetWebhookParams struct {
	// URL is the absolute https URL Telegram posts updates to.
	URL string `json:"url"`
	// SecretToken, when set, comes back in SecretTokenHeader of every
	// webhook request: 1-256 characters of A-Z, a-z, 0-9, _ and -.
	// crypto/rand.Text returns a suitable one.
	SecretToken string `json:"secret_token,omitempty"`
	// AllowedUpdates lists the update kinds to receive; nil keeps the
	// previous setting.
	AllowedUpdates []string `json:"allowed_updates,omitempty"`
	// MaxConnections is the most simultaneous webhook connections, 1-100;
	// zero means Telegram's default of 40.
	MaxConnections     int  `json:"max_connections,omitempty"`
	DropPendingUpdates bool `json:"drop_pending_updates,omitempty"`
}

// SetWebhook registers the webhook. It returns ErrInvalidRequest, without
// sending anything, for a URL that is not an absolute https URL without
// credentials or for a malformed secret token. The secret token and
// the URL (which may carry a secret path or query) never appear in an error.
func (c *Client) SetWebhook(ctx context.Context, p *SetWebhookParams) error {
	if p == nil {
		return errNilParams("setWebhook")
	}
	u, err := url.Parse(p.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return fmt.Errorf("telegram: setWebhook: %w: the URL must be an absolute https URL without credentials", ErrInvalidRequest)
	}
	if p.SecretToken != "" && !validSecretToken(p.SecretToken) {
		return fmt.Errorf("telegram: setWebhook: %w: the secret token must be 1-256 characters of A-Z, a-z, 0-9, _ and -", ErrInvalidRequest)
	}
	secrets := []string{p.SecretToken, p.URL}
	if path := u.EscapedPath(); len(path) > 1 {
		secrets = append(secrets, path, u.Path)
	}
	if u.RawQuery != "" {
		secrets = append(secrets, u.RawQuery)
	}
	return c.call(ctx, "setWebhook", p, nil, secrets...)
}

// Format implements fmt.Formatter for every verb. It omits SecretToken and
// the webhook URL's path and query, which can be secrets.
func (p SetWebhookParams) Format(f fmt.State, _ rune) {
	host := ""
	if u, err := url.Parse(p.URL); err == nil {
		host = u.Host
	}
	_, _ = fmt.Fprintf(f, "telegram.SetWebhookParams{Host: %q, SecretToken set: %t}", host, p.SecretToken != "")
}

// LogValue implements slog.LogValuer; see Format.
func (p SetWebhookParams) LogValue() slog.Value {
	host := ""
	if u, err := url.Parse(p.URL); err == nil {
		host = u.Host
	}
	return slog.GroupValue(slog.String("host", host), slog.Bool("secret_token_set", p.SecretToken != ""))
}

// DeleteWebhook removes the webhook, which GetUpdates needs. With
// dropPending, Telegram also discards updates not delivered yet.
func (c *Client) DeleteWebhook(ctx context.Context, dropPending bool) error {
	params := struct {
		DropPendingUpdates bool `json:"drop_pending_updates,omitempty"`
	}{dropPending}
	return c.call(ctx, "deleteWebhook", params, nil)
}

// CheckSecretToken reports whether the webhook request r carries secret
// in SecretTokenHeader, exactly once. It compares in constant time and
// returns false when secret is empty.
func CheckSecretToken(r *http.Request, secret string) bool {
	if r == nil {
		return false
	}
	got := r.Header.Values(SecretTokenHeader)
	if secret == "" || len(got) != 1 {
		return false
	}
	a, b := sha256.Sum256([]byte(got[0])), sha256.Sum256([]byte(secret))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// validSecretToken reports whether s is a valid webhook secret token.
func validSecretToken(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for i := range len(s) {
		if !isTokenChar(s[i]) {
			return false
		}
	}
	return true
}

// GetFile prepares a file for Download: it returns the file's size and the
// path to fetch it from. The public Bot API refuses files larger than
// 20 MB with a 400 *Error.
func (c *Client) GetFile(ctx context.Context, fileID string) (File, error) {
	params := struct {
		FileID string `json:"file_id"`
	}{fileID}
	var f File
	err := c.call(ctx, "getFile", params, &f)
	return f, err
}

// Download copies the file f, as GetFile returned it, to w and returns the
// number of bytes written. The download URL contains the token, so it is
// fetched here and never handed out.
//
// It returns ErrInvalidRequest when f has no valid FilePath (the absolute
// paths of a self-hosted server in local mode are not supported),
// ErrTooLarge when the file is larger than the client's limit (before
// writing anything when the size is known up front, otherwise after
// writing exactly the limit), an *Error for a non-200 status, a
// *TransportError when reading fails, and the writer's error, wrapped,
// when writing fails.
func (c *Client) Download(ctx context.Context, f File, w io.Writer) (int64, error) {
	const method = "download"
	if !validFilePath(f.FilePath) {
		return 0, fmt.Errorf("telegram: %s: %w: missing or invalid file path", method, ErrInvalidRequest)
	}
	if f.FileSize > c.maxDownload {
		return 0, fmt.Errorf("telegram: %s: %w: %d bytes, limit %d", method, ErrTooLarge, f.FileSize, c.maxDownload)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/file/bot"+c.cred.token+"/"+f.FilePath, http.NoBody)
	if err != nil {
		return 0, c.transportError(method, err)
	}
	resp, err := c.send(ctx, method, req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, &Error{Method: method, Code: resp.StatusCode, Description: http.StatusText(resp.StatusCode)}
	}
	if resp.ContentLength > c.maxDownload {
		return 0, fmt.Errorf("telegram: %s: %w: %d bytes, limit %d", method, ErrTooLarge, resp.ContentLength, c.maxDownload)
	}
	src := &readTracker{r: io.LimitReader(resp.Body, c.maxDownload)}
	n, err := io.Copy(w, src)
	switch {
	case err != nil && src.err != nil:
		return n, c.transportError(method, src.err)
	case err != nil:
		return n, fmt.Errorf("telegram: %s: write: %w", method, err)
	}
	var probe [1]byte
	if m, _ := io.ReadFull(resp.Body, probe[:]); m > 0 {
		return n, fmt.Errorf("telegram: %s: %w: more than %d bytes", method, ErrTooLarge, c.maxDownload)
	}
	return n, nil
}

// readTracker remembers the error its reader returned, so Download can
// tell read failures from write failures.
type readTracker struct {
	r   io.Reader
	err error
}

func (t *readTracker) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		t.err = err
	}
	return n, err //nolint:wrapcheck // io.Copy expects the reader's own errors, io.EOF included
}

// validFilePath accepts the relative paths getFile returns
// ("documents/file_7.pdf"): segments of A-Z, a-z, 0-9, _, - and ., none of
// them "." or "..". Anything else is refused rather than escaped.
func validFilePath(p string) bool {
	if p == "" || len(p) > 512 {
		return false
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		for i := range len(seg) {
			if !isTokenChar(seg[i]) && seg[i] != '.' {
				return false
			}
		}
	}
	return true
}

// errNilParams is the error for a nil parameter struct.
func errNilParams(method string) error {
	return fmt.Errorf("telegram: %s: %w: nil parameters", method, ErrInvalidRequest)
}
