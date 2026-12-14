package telegramtest

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
)

// messageMaxAge is how old a message may be and still be deleted.
const messageMaxAge = 48 * time.Hour

// dispatch runs one method. Descriptions copy Telegram's where they are
// known; the others are the fake's own and start with "Bad Request: ".
func (s *Server) dispatch(r *http.Request, method string, p params, files map[string][]byte) (any, *apiError) {
	s.mu.Lock()
	if q := s.fail[method]; len(q) > 0 {
		f := q[0]
		s.fail[method] = q[1:]
		s.mu.Unlock()
		return nil, &apiError{code: f.code, desc: f.desc, retryAfter: f.retryAfter}
	}
	s.mu.Unlock()
	if method == "getUpdates" {
		return s.getUpdates(r, p)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch method {
	case "getMe":
		return s.bot, nil
	case "getChat":
		// Like Telegram, only a chat the bot is in is found: a registered one.
		id, _ := p.int64("chat_id")
		if c, ok := s.chats[id]; ok && id != 0 {
			return c, nil
		}
		return nil, badRequest("chat not found")
	case "leaveChat":
		id, ok := p.int64("chat_id")
		if !ok || id == 0 {
			return nil, badRequest("chat not found")
		}
		if s.chatLocked(id).Type == chatPrivate {
			return nil, badRequest("chat member status can't be changed in private chats")
		}
		return true, nil
	case "setWebhook":
		return s.setWebhookLocked(p)
	case "deleteWebhook":
		s.webhook = telegram.WebhookInfo{}
		s.secret = ""
		if p.bool("drop_pending_updates") {
			s.updates = nil
		}
		return true, nil
	case "getWebhookInfo":
		w := s.webhook
		if w.URL != "" {
			w.PendingUpdateCount = len(s.updates)
		}
		return w, nil
	case "createForumTopic":
		return s.createForumTopicLocked(p)
	case "editForumTopic":
		return s.editForumTopicLocked(p)
	case "pinChatMessage":
		return s.pinLocked(p)
	case "unpinChatMessage":
		return s.unpinLocked(p)
	case "sendMessage":
		return s.sendMessageLocked(p)
	case "editMessageText":
		return s.editMessageTextLocked(p)
	case "editMessageReplyMarkup":
		return s.editReplyMarkupLocked(p)
	case "deleteMessage":
		return s.deleteMessageLocked(p)
	case "deleteMessages":
		return s.deleteMessagesLocked(p)
	case "answerCallbackQuery":
		return s.answerCallbackLocked(p)
	case "setMyCommands":
		return s.setMyCommandsLocked(p)
	case "setChatMenuButton":
		return s.setMenuButtonLocked(p)
	case "getFile":
		f, ok := s.files[p.str("file_id")]
		if !ok {
			return nil, badRequest("invalid file_id")
		}
		if f.size > MaxGetFileBytes {
			return nil, badRequest("file is too big")
		}
		return telegram.File{FileID: f.id, FileUniqueID: f.uniqueID, FileSize: f.size, FilePath: f.path}, nil
	case "sendDocument":
		return s.sendFileLocked(p, files, "document")
	case "sendPhoto":
		return s.sendFileLocked(p, files, "photo")
	case "sendMediaGroup":
		return s.sendMediaGroupLocked(p, files)
	default:
		return nil, &apiError{code: http.StatusNotFound, desc: "Not Found"}
	}
}

func (s *Server) setMyCommandsLocked(p params) (any, *apiError) {
	var cmds []telegram.BotCommand
	if err := p.json("commands", &cmds); err != nil {
		return nil, badRequest("can't parse commands JSON object")
	}
	if len(cmds) > MaxCommands {
		return nil, badRequest("too many commands")
	}
	s.commands = cmds
	return true, nil
}

func (s *Server) setMenuButtonLocked(p params) (any, *apiError) {
	var mb telegram.MenuButton
	if err := p.json("menu_button", &mb); err != nil {
		return nil, badRequest("can't parse menu button JSON object")
	}
	if mb.Type == telegram.MenuButtonWebApp && (mb.WebApp == nil || !strings.HasPrefix(mb.WebApp.URL, "https://")) {
		return nil, badRequest("web app URL must be https")
	}
	s.menu = &mb
	return true, nil
}

// reSecret is setWebhook's secret_token alphabet.
var reSecret = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)

func (s *Server) setWebhookLocked(p params) (any, *apiError) {
	raw := p.str("url")
	if raw == "" {
		s.webhook = telegram.WebhookInfo{}
		s.secret = ""
		return true, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, badRequest("bad webhook: An HTTPS URL must be provided for webhook")
	}
	switch u.Port() {
	case "", "443", "80", "88", "8443":
	default:
		return nil, badRequest("bad webhook: Webhook can be set up only on ports 80, 88, 443 or 8443")
	}
	secret, hasSecret := p["secret_token"]
	if hasSecret && !reSecret.MatchString(secret) {
		return nil, badRequest("bad webhook: secret token contains unallowed characters")
	}
	maxConn := 40
	if n, ok := p.int64("max_connections"); ok {
		if n < 1 || n > 100 {
			return nil, badRequest("bad webhook: max_connections must be within 1..100")
		}
		maxConn = int(n)
	}
	var allowed []string
	if err := p.json("allowed_updates", &allowed); err != nil {
		return nil, badRequest("can't parse allowed_updates")
	}
	if p.bool("drop_pending_updates") {
		s.updates = nil
	}
	s.webhook = telegram.WebhookInfo{URL: raw, MaxConnections: maxConn, AllowedUpdates: allowed}
	s.secret = secret
	return true, nil
}

// targetLocked resolves chat_id for a send, edit or delete: the chat must be
// given and not have blocked the bot, and the send must fit the rate limits.
func (s *Server) targetLocked(p params) (telegram.Chat, *apiError) {
	id, ok := p.int64("chat_id")
	if !ok || id == 0 {
		return telegram.Chat{}, badRequest("chat not found")
	}
	if s.blocked[id] {
		return telegram.Chat{}, &apiError{code: http.StatusForbidden, desc: "Forbidden: bot was blocked by the user"}
	}
	chat := s.chatLocked(id)
	if e := s.rateLimitLocked(chat); e != nil {
		return telegram.Chat{}, e
	}
	return chat, nil
}

func (s *Server) newMessageLocked(chat telegram.Chat, p params) *stored {
	s.nextMsg[chat.ID]++
	bot := s.bot
	m := &stored{msg: telegram.Message{MessageID: s.nextMsg[chat.ID], From: &bot, Chat: chat, Date: s.now().Unix()}}
	if n, ok := p.int64("message_thread_id"); ok && n != 0 {
		m.msg.MessageThreadID = n
		m.msg.IsTopicMessage = true
	}
	if s.messages[chat.ID] == nil {
		s.messages[chat.ID] = map[int64]*stored{}
	}
	s.messages[chat.ID][m.msg.MessageID] = m
	return m
}

// lookupLocked finds a message of chatID: one the bot sent, or one a user
// sent that was registered with Know.
func (s *Server) lookupLocked(chatID, id int64) (telegram.Message, bool) {
	if m, ok := s.messages[chatID][id]; ok {
		return m.msg, true
	}
	m, ok := s.known[chatID][id]
	return m, ok
}

func (s *Server) replyLocked(chat telegram.Chat, p params) (*telegram.Message, *apiError) {
	var rp telegram.ReplyParameters
	if err := p.json("reply_parameters", &rp); err != nil {
		return nil, badRequest("can't parse reply parameters JSON object")
	}
	if rp.MessageID == 0 {
		return nil, nil
	}
	m, ok := s.lookupLocked(chat.ID, rp.MessageID)
	if !ok {
		return nil, badRequest("message to be replied not found")
	}
	m.ReplyToMessage = nil
	return &m, nil
}

func checkText(text string) *apiError {
	switch n := utf16Len(text); {
	case n == 0 || strings.TrimSpace(text) == "":
		return badRequest("message text is empty")
	case n > MaxTextLen:
		return badRequest("message is too long")
	}
	return nil
}

func (s *Server) sendMessageLocked(p params) (any, *apiError) {
	chat, e := s.targetLocked(p)
	if e != nil {
		return nil, e
	}
	text := p.str("text")
	if e := checkText(text); e != nil {
		return nil, e
	}
	ents, e := entities(p, "entities", text)
	if e != nil {
		return nil, e
	}
	kb, e := markup(p, chat)
	if e != nil {
		return nil, e
	}
	reply, e := s.replyLocked(chat, p)
	if e != nil {
		return nil, e
	}
	if e := s.threadLocked(chat.ID, p); e != nil {
		return nil, e
	}
	m := s.newMessageLocked(chat, p)
	m.msg.Text, m.msg.Entities, m.markup, m.msg.ReplyToMessage = text, ents, kb, reply
	return m.msg, nil
}

func (s *Server) existingLocked(chat telegram.Chat, p params, what string) (*stored, *apiError) {
	id, _ := p.int64("message_id")
	m, ok := s.messages[chat.ID][id]
	if !ok {
		return nil, badRequest("message to %s not found", what)
	}
	return m, nil
}

const notModified = "message is not modified: specified new message content and reply markup are exactly the same as a current content and reply markup of the message"

func (s *Server) editMessageTextLocked(p params) (any, *apiError) {
	chat, e := s.targetLocked(p)
	if e != nil {
		return nil, e
	}
	m, e := s.existingLocked(chat, p, "edit")
	if e != nil {
		return nil, e
	}
	if m.msg.Text == "" {
		return nil, badRequest("there is no text in the message to edit")
	}
	text := p.str("text")
	if e := checkText(text); e != nil {
		return nil, e
	}
	ents, e := entities(p, "entities", text)
	if e != nil {
		return nil, e
	}
	kb, e := markup(p, chat)
	if e != nil {
		return nil, e
	}
	if text == m.msg.Text && sameJSON(ents, m.msg.Entities) && sameJSON(kb, m.markup) {
		return nil, badRequest(notModified)
	}
	m.msg.Text, m.msg.Entities, m.markup, m.msg.EditDate = text, ents, kb, s.now().Unix()
	return m.msg, nil
}

func (s *Server) editReplyMarkupLocked(p params) (any, *apiError) {
	chat, e := s.targetLocked(p)
	if e != nil {
		return nil, e
	}
	m, e := s.existingLocked(chat, p, "edit")
	if e != nil {
		return nil, e
	}
	kb, e := markup(p, chat)
	if e != nil {
		return nil, e
	}
	if sameJSON(kb, m.markup) {
		return nil, badRequest(notModified)
	}
	m.markup, m.msg.EditDate = kb, s.now().Unix()
	return m.msg, nil
}

func (s *Server) tooOldLocked(m *stored) bool {
	return s.now().Sub(time.Unix(m.msg.Date, 0)) > messageMaxAge
}

func (s *Server) deleteMessageLocked(p params) (any, *apiError) {
	chat, e := s.targetLocked(p)
	if e != nil {
		return nil, e
	}
	m, e := s.existingLocked(chat, p, "delete")
	if e != nil {
		return nil, e
	}
	if s.tooOldLocked(m) {
		return nil, badRequest("message can't be deleted")
	}
	s.forgetLocked(chat.ID, m.msg.MessageID)
	return true, nil
}

func (s *Server) forgetLocked(chatID, id int64) {
	delete(s.messages[chatID], id)
	s.pinned[chatID] = slices.DeleteFunc(s.pinned[chatID], func(x int64) bool { return x == id })
}

// deleteMessagesLocked deletes 1-100 messages. Missing messages and
// messages older than 48 hours are skipped.
func (s *Server) deleteMessagesLocked(p params) (any, *apiError) {
	chat, e := s.targetLocked(p)
	if e != nil {
		return nil, e
	}
	var ids []int64
	if err := p.json("message_ids", &ids); err != nil {
		return nil, badRequest("can't parse message identifiers JSON object")
	}
	if len(ids) < 1 || len(ids) > MaxDeleteMessages {
		return nil, badRequest("message identifiers must be %d-%d", 1, MaxDeleteMessages)
	}
	for _, id := range ids {
		if m, ok := s.messages[chat.ID][id]; ok && !s.tooOldLocked(m) {
			s.forgetLocked(chat.ID, id)
		}
	}
	return true, nil
}

func (s *Server) pinLocked(p params) (any, *apiError) {
	chat, e := s.targetLocked(p)
	if e != nil {
		return nil, e
	}
	id, _ := p.int64("message_id")
	if _, ok := s.lookupLocked(chat.ID, id); !ok {
		return nil, badRequest("message to pin not found")
	}
	if !slices.Contains(s.pinned[chat.ID], id) {
		s.pinned[chat.ID] = append(s.pinned[chat.ID], id)
	}
	return true, nil
}

// unpinLocked unpins message_id, or the most recent pinned message (the
// latest sent, as Telegram orders pins by message) when it is missing.
func (s *Server) unpinLocked(p params) (any, *apiError) {
	chat, e := s.targetLocked(p)
	if e != nil {
		return nil, e
	}
	id, _ := p.int64("message_id")
	list := s.pinned[chat.ID]
	switch {
	case len(list) == 0:
	case id == 0:
		latest := 0
		for i := 1; i < len(list); i++ {
			if s.sentBeforeLocked(chat.ID, list[latest], list[i]) {
				latest = i
			}
		}
		s.pinned[chat.ID] = slices.Delete(list, latest, latest+1)
	default:
		s.pinned[chat.ID] = slices.DeleteFunc(list, func(x int64) bool { return x == id })
	}
	return true, nil
}

// sentBeforeLocked reports whether message a was sent before message b:
// by date, then by ID.
func (s *Server) sentBeforeLocked(chatID, a, b int64) bool {
	ma, _ := s.lookupLocked(chatID, a)
	mb, _ := s.lookupLocked(chatID, b)
	if ma.Date != mb.Date {
		return ma.Date < mb.Date
	}
	return a < b
}

func (s *Server) answerCallbackLocked(p params) (any, *apiError) {
	id := p.str("callback_query_id")
	answered, ok := s.callbacks[id]
	if !ok || answered {
		return nil, badRequest("query is too old and response timeout expired or query ID is invalid")
	}
	text := p.str("text")
	if utf16Len(text) > MaxCallbackAnswer {
		return nil, badRequest("callback answer text is too long")
	}
	s.callbacks[id] = true
	s.answers = append(s.answers, telegram.AnswerCallbackQueryParams{
		CallbackQueryID: id, Text: text, ShowAlert: p.bool("show_alert"), URL: p.str("url"),
	})
	return true, nil
}

// inputFileLocked resolves a file parameter: "attach://<name>" names a
// multipart part, an empty value means a part named after the parameter, an
// http(s) URL is taken as fetched by Telegram (empty content), anything
// else must be a file_id the fake issued.
func (s *Server) inputFileLocked(val, param string, files map[string][]byte) (content []byte, existing *storedFile, e *apiError) {
	if name, ok := strings.CutPrefix(val, "attach://"); ok {
		b, ok := files[name]
		if !ok {
			return nil, nil, badRequest("can't find attached file %q", name)
		}
		return b, nil, nil
	}
	if val == "" {
		if b, ok := files[param]; ok {
			return b, nil, nil
		}
		return nil, nil, badRequest("there is no %s in the request", param)
	}
	if strings.HasPrefix(val, "https://") || strings.HasPrefix(val, "http://") {
		return []byte{}, nil, nil
	}
	f, ok := s.files[val]
	if !ok {
		return nil, nil, badRequest("wrong file identifier/HTTP URL specified")
	}
	return nil, f, nil
}

// mediaLocked attaches the file val resolves to as kind to m.
func (s *Server) mediaLocked(kind, val, param string, files map[string][]byte, m *telegram.Message) *apiError {
	content, f, e := s.inputFileLocked(val, param, files)
	if e != nil {
		return e
	}
	if f == nil {
		limit := int64(MaxUploadBytes)
		if kind == "photo" {
			limit = MaxPhotoUpload
		}
		if int64(len(content)) > limit {
			return &apiError{code: http.StatusRequestEntityTooLarge, desc: "Request Entity Too Large"}
		}
		f = s.storeFileLocked("upload", content, int64(len(content)))
	}
	switch kind {
	case "photo":
		m.Photo = []telegram.PhotoSize{{FileID: f.id, FileUniqueID: f.uniqueID, Width: 1280, Height: 720, FileSize: f.size}}
	case "video":
		m.Video = &telegram.Video{FileID: f.id, FileUniqueID: f.uniqueID, FileSize: f.size}
	case "audio":
		m.Audio = &telegram.Audio{FileID: f.id, FileUniqueID: f.uniqueID, FileSize: f.size}
	default:
		m.Document = &telegram.Document{FileID: f.id, FileUniqueID: f.uniqueID, FileSize: f.size}
	}
	return nil
}

func caption(p params, key, entKey string) (string, []telegram.MessageEntity, *apiError) {
	c := p.str(key)
	if utf16Len(c) > MaxCaptionLen {
		return "", nil, badRequest("message caption is too long")
	}
	ents, e := entities(p, entKey, c)
	return c, ents, e
}

func (s *Server) sendFileLocked(p params, files map[string][]byte, kind string) (any, *apiError) {
	chat, e := s.targetLocked(p)
	if e != nil {
		return nil, e
	}
	capText, capEnts, e := caption(p, "caption", "caption_entities")
	if e != nil {
		return nil, e
	}
	kb, e := markup(p, chat)
	if e != nil {
		return nil, e
	}
	reply, e := s.replyLocked(chat, p)
	if e != nil {
		return nil, e
	}
	if e := s.threadLocked(chat.ID, p); e != nil {
		return nil, e
	}
	var media telegram.Message
	if e := s.mediaLocked(kind, p.str(kind), kind, files, &media); e != nil {
		return nil, e
	}
	m := s.newMessageLocked(chat, p)
	m.msg.Photo, m.msg.Document = media.Photo, media.Document
	m.msg.Caption, m.msg.CaptionEntities, m.markup, m.msg.ReplyToMessage = capText, capEnts, kb, reply
	return m.msg, nil
}

// sendMediaGroupLocked counts an album as one send against the rate limits:
// Telegram does not document how albums count, and counting each item would
// make a 10-item album impossible under a burst of 3.
func (s *Server) sendMediaGroupLocked(p params, files map[string][]byte) (any, *apiError) {
	chat, e := s.targetLocked(p)
	if e != nil {
		return nil, e
	}
	var media []struct {
		Type            string                   `json:"type"`
		Media           string                   `json:"media"`
		Caption         string                   `json:"caption"`
		CaptionEntities []telegram.MessageEntity `json:"caption_entities"`
	}
	if err := p.json("media", &media); err != nil {
		return nil, badRequest("can't parse media JSON object")
	}
	if len(media) < MinMediaGroup || len(media) > MaxMediaGroup {
		return nil, badRequest("media group must have %d-%d items", MinMediaGroup, MaxMediaGroup)
	}
	docs := 0
	for _, it := range media {
		switch it.Type {
		case telegram.InputMediaDocument:
			docs++
		case telegram.InputMediaPhoto, telegram.InputMediaVideo, telegram.InputMediaAudio:
		default:
			return nil, badRequest("unsupported media type %q", it.Type)
		}
	}
	if docs != 0 && docs != len(media) {
		return nil, badRequest("documents can be grouped only with documents")
	}
	reply, e := s.replyLocked(chat, p)
	if e != nil {
		return nil, e
	}
	if e := s.threadLocked(chat.ID, p); e != nil {
		return nil, e
	}
	built := make([]telegram.Message, len(media))
	for i, it := range media {
		if utf16Len(it.Caption) > MaxCaptionLen {
			return nil, badRequest("message caption is too long")
		}
		if e := checkEntities(it.Caption, it.CaptionEntities); e != nil {
			return nil, e
		}
		if e := s.mediaLocked(it.Type, it.Media, "", files, &built[i]); e != nil {
			return nil, e
		}
		built[i].Caption, built[i].CaptionEntities = it.Caption, it.CaptionEntities
	}
	s.nextGroup++
	group := "MG" + strconv.Itoa(s.nextGroup)
	out := make([]telegram.Message, len(media))
	for i := range built {
		m := s.newMessageLocked(chat, p)
		b := built[i]
		m.msg.Photo, m.msg.Document, m.msg.Video, m.msg.Audio = b.Photo, b.Document, b.Video, b.Audio
		m.msg.Caption, m.msg.CaptionEntities = b.Caption, b.CaptionEntities
		m.msg.MediaGroupID, m.msg.ReplyToMessage = group, reply
		out[i] = m.msg
	}
	return out, nil
}

// entities parses and checks an entities parameter against text.
func entities(p params, key, text string) ([]telegram.MessageEntity, *apiError) {
	var ents []telegram.MessageEntity
	if err := p.json(key, &ents); err != nil {
		return nil, badRequest("can't parse entities JSON object")
	}
	if e := checkEntities(text, ents); e != nil {
		return nil, e
	}
	return ents, nil
}

// checkEntities enforces: offsets and lengths in UTF-16 units inside the
// text, overlapping entities nest, pre and code contain nothing, and
// blockquotes do not nest.
func checkEntities(text string, ents []telegram.MessageEntity) *apiError {
	n := utf16Len(text)
	for _, e := range ents {
		if e.Offset < 0 || e.Length < 1 || e.Offset+e.Length > n {
			return badRequest("can't parse entities: entity %s at %d+%d is outside the text (%d UTF-16 units)", e.Type, e.Offset, e.Length, n)
		}
		if e.Type == "text_link" && e.URL == "" {
			return badRequest("can't parse entities: text_link without url")
		}
	}
	sorted := slices.Clone(ents)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Offset != sorted[j].Offset {
			return sorted[i].Offset < sorted[j].Offset
		}
		return sorted[i].Length > sorted[j].Length
	})
	var open []telegram.MessageEntity
	for _, e := range sorted {
		for len(open) > 0 && open[len(open)-1].Offset+open[len(open)-1].Length <= e.Offset {
			open = open[:len(open)-1]
		}
		for _, o := range open {
			if e.Offset+e.Length > o.Offset+o.Length {
				return badRequest("can't parse entities: entities %s and %s overlap without nesting", o.Type, e.Type)
			}
			if o.Type == "pre" || o.Type == "code" {
				return badRequest("can't parse entities: %s can't contain other entities", o.Type)
			}
			if isQuote(o.Type) && isQuote(e.Type) {
				return badRequest("can't parse entities: blockquotes can't be nested")
			}
		}
		open = append(open, e)
	}
	return nil
}

func isQuote(t string) bool { return t == "blockquote" || t == "expandable_blockquote" }

// markup parses and checks reply_markup. It returns the inline keyboard's
// JSON to keep on the message, or nil for none or a forced reply.
func markup(p params, chat telegram.Chat) (json.RawMessage, *apiError) {
	raw, ok := p["reply_markup"]
	if !ok || raw == "" || raw == "null" {
		return nil, nil
	}
	var m struct {
		InlineKeyboard [][]map[string]json.RawMessage `json:"inline_keyboard"`
		ForceReply     bool                           `json:"force_reply"`
	}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, badRequest("can't parse reply keyboard markup JSON object")
	}
	if m.InlineKeyboard == nil {
		if m.ForceReply {
			return nil, nil
		}
		return nil, badRequest("unsupported reply markup")
	}
	for _, row := range m.InlineKeyboard {
		for _, b := range row {
			if e := checkButton(b, chat); e != nil {
				return nil, e
			}
		}
	}
	if len(m.InlineKeyboard) == 0 {
		return nil, nil // an empty keyboard is no keyboard
	}
	return json.RawMessage(raw), nil
}

func checkButton(b map[string]json.RawMessage, chat telegram.Chat) *apiError {
	var text string
	if err := json.Unmarshal(b["text"], &text); err != nil || text == "" {
		return badRequest("can't parse inline keyboard button: text must be non-empty")
	}
	// The fields of which exactly one must be set.
	actions := 0
	for _, k := range []string{
		"url", "callback_data", "web_app", "login_url", "switch_inline_query",
		"switch_inline_query_current_chat", "switch_inline_query_chosen_chat", "copy_text", "callback_game", "pay",
	} {
		if _, ok := b[k]; ok {
			actions++
		}
	}
	if actions != 1 {
		return badRequest("can't parse inline keyboard button: exactly one action field is required")
	}
	if raw, ok := b["callback_data"]; ok {
		var data string
		if err := json.Unmarshal(raw, &data); err != nil || len(data) < 1 || len(data) > MaxCallbackData {
			return badRequest("BUTTON_DATA_INVALID")
		}
	}
	if _, ok := b["web_app"]; ok && chat.Type != chatPrivate {
		return badRequest("BUTTON_TYPE_INVALID")
	}
	return nil
}

func sameJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(normNull(x), normNull(y))
}

// normNull treats empty slices, nil slices and nil values alike.
func normNull(b []byte) []byte {
	if s := string(b); s == "[]" || s == "" {
		return []byte("null")
	}
	return b
}
