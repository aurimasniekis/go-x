package telegramtest

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
)

// Documented limits the fake enforces.
const (
	// MaxTextLen is the longest message text, in UTF-16 code units.
	MaxTextLen = 4096
	// MaxCaptionLen is the longest caption, in UTF-16 code units.
	MaxCaptionLen = 1024
	// MaxCallbackData is the longest callback_data, in bytes.
	MaxCallbackData = 64
	// MinMediaGroup is the fewest items of a media group.
	MinMediaGroup = 2
	// MaxMediaGroup is the most items of a media group.
	MaxMediaGroup = 10
	// MaxGetFileBytes is the largest file getFile serves.
	MaxGetFileBytes = 20 << 20
	// MaxUploadBytes is the largest upload; MaxPhotoUpload is the largest
	// photo.
	MaxUploadBytes = 50 << 20
	// MaxPhotoUpload is the largest photo upload.
	MaxPhotoUpload = 10 << 20
	// MaxCallbackAnswer is the longest answerCallbackQuery text, in UTF-16
	// code units.
	MaxCallbackAnswer = 200
	// MaxCommands is the most commands setMyCommands accepts.
	MaxCommands = 100
	// MaxDeleteMessages is the most messages deleteMessages accepts.
	MaxDeleteMessages = 100
	// MaxUpdatesPerPoll is the most updates one getUpdates returns.
	MaxUpdatesPerPoll = 100

	maxRequestBodySize = MaxUploadBytes + 1<<20
	// maxPollWait caps a long poll so a test never hangs on a large timeout.
	maxPollWait = 30 * time.Second
)

const (
	chatPrivate    = "private"
	chatSupergroup = "supergroup"
)

// Option configures New.
type Option func(*config)

type config struct {
	now           func() time.Time
	limits        Limits
	bot           telegram.User
	webhookTarget string
}

// WithClock sets the source of "now" for rate limiting, message dates and
// webhook error dates. The default is time.Now. A test that controls the
// clock sees 429 answers and their retry_after exactly. A nil now is
// ignored.
func WithClock(now func() time.Time) Option {
	return func(c *config) {
		if now != nil {
			c.now = now
		}
	}
}

// WithLimits sets the rate limits; zero fields keep their defaults.
func WithLimits(l Limits) Option { return func(c *config) { c.limits = l } }

// WithBot sets the bot getMe returns. The defaults are an ID taken from the
// token, first name "Test Bot" and username "telegramtest_bot"; IsBot is
// always true.
func WithBot(u telegram.User) Option { return func(c *config) { c.bot = u } }

// WithWebhookTarget makes Deliver post to target instead of the URL
// registered with setWebhook. setWebhook still checks that URL as Telegram
// does (https, port 443, 80, 88 or 8443), so a test can register a
// realistic URL and deliver to its own httptest server.
func WithWebhookTarget(target string) Option {
	return func(c *config) { c.webhookTarget = target }
}

// Call is one recorded request.
type Call struct {
	// Method is the Bot API method name.
	Method string
	// Params holds each parameter as sent: strings as they are, other JSON
	// values as JSON text.
	Params map[string]string
	// Files holds the multipart uploads by field name.
	Files map[string][]byte
	// Status is the HTTP status the fake answered.
	Status int
	// At is when the fake received the call, by its clock.
	At time.Time
}

type storedFile struct {
	id, uniqueID, path string
	size               int64
	content            []byte
}

// stored is a message the bot sent, with the reply markup the telegram
// Message type does not carry.
type stored struct {
	msg    telegram.Message
	markup json.RawMessage
}

type failure struct {
	code       int
	desc       string
	retryAfter int
}

// Server is a running fake Bot API server. It stops when the test that
// created it ends. It is safe for concurrent use by multiple goroutines.
type Server struct {
	srv   *httptest.Server
	token string
	now   func() time.Time

	mu            sync.Mutex
	bot           telegram.User
	limits        Limits
	webhookTarget string
	calls         []Call
	chats         map[int64]telegram.Chat
	blocked       map[int64]bool
	topics        map[int64]map[int64]*topic
	noTopics      map[int64]bool
	goneAll       map[int64]bool
	pinned        map[int64][]int64
	messages      map[int64]map[int64]*stored
	known         map[int64]map[int64]telegram.Message
	nextMsg       map[int64]int64
	files         map[string]*storedFile
	paths         map[string]*storedFile
	fail          map[string][]failure
	chatBuckets   map[int64]*bucket
	globalBucket  *bucket
	webhook       telegram.WebhookInfo
	secret        string
	updates       []telegram.Update
	nextUpd       int64
	updateCh      chan struct{}
	commands      []telegram.BotCommand
	menu          *telegram.MenuButton
	answers       []telegram.AnswerCallbackQueryParams
	callbacks     map[string]bool // callback query ID -> answered
	nextFile      int
	nextGroup     int
}

// New starts a fake server with a random token and stops it at test
// cleanup.
func New(tb testing.TB, opts ...Option) *Server {
	tb.Helper()
	cfg := config{now: time.Now}
	for _, o := range opts {
		o(&cfg)
	}
	cfg.limits = cfg.limits.withDefaults()
	s := &Server{
		token:         randomToken(),
		now:           cfg.now,
		bot:           cfg.bot,
		limits:        cfg.limits,
		webhookTarget: cfg.webhookTarget,
		chats:         map[int64]telegram.Chat{},
		blocked:       map[int64]bool{},
		topics:        map[int64]map[int64]*topic{},
		noTopics:      map[int64]bool{},
		goneAll:       map[int64]bool{},
		pinned:        map[int64][]int64{},
		messages:      map[int64]map[int64]*stored{},
		known:         map[int64]map[int64]telegram.Message{},
		nextMsg:       map[int64]int64{},
		files:         map[string]*storedFile{},
		paths:         map[string]*storedFile{},
		fail:          map[string][]failure{},
		chatBuckets:   map[int64]*bucket{},
		callbacks:     map[string]bool{},
		nextUpd:       1,
		updateCh:      make(chan struct{}),
	}
	s.globalBucket = newBucket(cfg.limits.GlobalPerSecond, cfg.limits.GlobalPerSecond, s.now())
	if s.bot.ID == 0 {
		id, _, _ := strings.Cut(s.token, ":")
		s.bot.ID, _ = strconv.ParseInt(id, 10, 64)
	}
	if s.bot.FirstName == "" {
		s.bot.FirstName = "Test Bot"
	}
	if s.bot.Username == "" {
		s.bot.Username = "telegramtest_bot"
	}
	s.bot.IsBot = true
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.serveHTTP))
	s.srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	s.srv.Start()
	tb.Cleanup(s.srv.Close)
	return s
}

// randomToken makes a token of the documented shape at run time, so the
// repository holds no token fixture.
func randomToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	id := 1_000_000_000 + binary.BigEndian.Uint32(b[:4])%1_000_000_000
	return fmt.Sprintf("%d:%s", id, base64.RawURLEncoding.EncodeToString(b[4:]))
}

// URL is the base URL to give telegram.WithBaseURL.
func (s *Server) URL() string { return s.srv.URL }

// Token is the bot token the fake accepts. It is random per Server.
func (s *Server) Token() string { return s.token }

// Bot returns the bot getMe answers with.
func (s *Server) Bot() telegram.User {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bot
}

// Close stops the server early. It also stops at test cleanup, and Close
// may be called more than once.
func (s *Server) Close() { s.srv.Close() }

// SetChat registers a chat. Unregistered chats are private when their ID is
// positive and supergroups when it is negative, as Telegram numbers them;
// getChat finds only registered chats.
func (s *Server) SetChat(c telegram.Chat) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chats[c.ID] = c
}

// Know registers a message a user sent, so the bot can reply to it with
// reply_parameters or pin it. It is not among Messages, which holds what the
// bot sent.
func (s *Server) Know(m telegram.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.known[m.Chat.ID] == nil {
		s.known[m.Chat.ID] = map[int64]telegram.Message{}
	}
	s.known[m.Chat.ID][m.MessageID] = m
}

// Block makes sends to chatID fail with 403 "bot was blocked by the user"
// until Unblock.
func (s *Server) Block(chatID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blocked[chatID] = true
}

// Unblock undoes Block.
func (s *Server) Unblock(chatID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.blocked, chatID)
}

// FailNext makes the next call of method answer with code and description,
// and with parameters.retry_after when retryAfter (seconds) is positive,
// before any other check. Failures queue up per method and are used in
// order, one per call.
func (s *Server) FailNext(method string, code int, description string, retryAfter int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[method] = append(s.fail[method], failure{code: code, desc: description, retryAfter: retryAfter})
}

// Calls returns the recorded calls, including those refused for a wrong
// token, in order: all of them, or only those of the given methods.
func (s *Server) Calls(methods ...string) []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Call
	for _, c := range s.calls {
		if len(methods) == 0 || slices.Contains(methods, c.Method) {
			out = append(out, c)
		}
	}
	return out
}

// Messages returns the messages currently in chatID (sent and not deleted,
// with edits applied), oldest first.
func (s *Server) Messages(chatID int64) []telegram.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]int64, 0, len(s.messages[chatID]))
	for id := range s.messages[chatID] {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := make([]telegram.Message, 0, len(ids))
	for _, id := range ids {
		out = append(out, s.messages[chatID][id].msg)
	}
	return out
}

// Keyboard returns the inline keyboard of a message the bot sent, or nil
// when it has none or the message does not exist.
func (s *Server) Keyboard(chatID, messageID int64) *telegram.InlineKeyboardMarkup {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.messages[chatID][messageID]
	if !ok || m.markup == nil {
		return nil
	}
	var kb telegram.InlineKeyboardMarkup
	if json.Unmarshal(m.markup, &kb) != nil {
		return nil
	}
	return &kb
}

// Commands returns the commands last set with setMyCommands.
func (s *Server) Commands() []telegram.BotCommand {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.commands)
}

// MenuButton returns the menu button last set with setChatMenuButton, or nil.
func (s *Server) MenuButton() *telegram.MenuButton {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.menu
}

// CallbackAnswers returns the answerCallbackQuery calls the fake accepted.
func (s *Server) CallbackAnswers() []telegram.AnswerCallbackQueryParams {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.answers)
}

// AddFile stores a file a user "sent" and returns its file_id for getFile.
// With content nil the file claims size bytes but has no content, to test
// the 20 MB getFile limit without allocating it; with content, size is
// ignored. The name's extension, when it is plain, ends the file_path.
func (s *Server) AddFile(name string, content []byte, size int64) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if content != nil {
		size = int64(len(content))
	}
	return s.storeFileLocked(name, content, size).id
}

// FileContent returns the content of an uploaded or added file by file_id.
func (s *Server) FileContent(fileID string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.files[fileID]
	if !ok {
		return nil, false
	}
	return f.content, true
}

func (s *Server) storeFileLocked(name string, content []byte, size int64) *storedFile {
	s.nextFile++
	n := s.nextFile
	ext := ""
	if i := strings.LastIndexByte(name, '.'); i >= 0 && i < len(name)-1 && validExt(name[i+1:]) {
		ext = name[i:]
	}
	f := &storedFile{
		id:       fmt.Sprintf("FILE%06d", n),
		uniqueID: fmt.Sprintf("U%06d", n),
		path:     fmt.Sprintf("documents/file_%d%s", n, ext),
		size:     size,
		content:  content,
	}
	s.files[f.id] = f
	s.paths[f.path] = f
	return f
}

func validExt(e string) bool {
	if len(e) > 8 {
		return false
	}
	for _, r := range e {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// apiError is a refusal in Telegram's envelope.
type apiError struct {
	code       int
	desc       string
	retryAfter int
}

func badRequest(format string, args ...any) *apiError {
	return &apiError{code: http.StatusBadRequest, desc: "Bad Request: " + fmt.Sprintf(format, args...)}
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/file/bot"):
		s.serveFile(w, strings.TrimPrefix(p, "/file/bot"))
	case strings.HasPrefix(p, "/bot"):
		token, method, _ := strings.Cut(strings.TrimPrefix(p, "/bot"), "/")
		if subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) != 1 {
			s.record(Call{Method: method, Status: http.StatusUnauthorized})
			writeEnvelope(w, nil, &apiError{code: http.StatusUnauthorized, desc: "Unauthorized"})
			return
		}
		s.serveMethod(w, r, method)
	default:
		writeEnvelope(w, nil, &apiError{code: http.StatusNotFound, desc: "Not Found"})
	}
}

func (s *Server) serveFile(w http.ResponseWriter, rest string) {
	token, path, _ := strings.Cut(rest, "/")
	if subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) != 1 {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	f, ok := s.paths[path]
	s.mu.Unlock()
	if !ok || f.content == nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(f.content)))
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(f.content)
}

// params is a request's parameters, normalised as Call.Params is.
type params map[string]string

func (p params) str(k string) string { return p[k] }

func (p params) int64(k string) (int64, bool) {
	v, ok := p[k]
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	return n, err == nil
}

func (p params) bool(k string) bool { return p[k] == "true" }

func (p params) json(k string, v any) error {
	raw, ok := p[k]
	if !ok {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		return fmt.Errorf("parameter %s: %w", k, err)
	}
	return nil
}

func parseRequest(r *http.Request) (params, map[string][]byte, *apiError) {
	out := params{}
	for k, v := range r.URL.Query() {
		out[k] = v[0]
	}
	r.Body = http.MaxBytesReader(nil, r.Body, maxRequestBodySize)
	ct, ctParams, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	files := map[string][]byte{}
	tooLarge := &apiError{code: http.StatusRequestEntityTooLarge, desc: "Request Entity Too Large"}
	switch ct {
	case "", "application/json":
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, nil, tooLarge
		}
		if len(bytes.TrimSpace(body)) == 0 {
			return out, files, nil
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(body, &m); err != nil {
			return nil, nil, badRequest("can't parse request JSON object")
		}
		for k, v := range m {
			var str string
			if len(v) > 0 && v[0] == '"' && json.Unmarshal(v, &str) == nil {
				out[k] = str
			} else {
				out[k] = string(v)
			}
		}
	case "application/x-www-form-urlencoded":
		if err := r.ParseForm(); err != nil {
			return nil, nil, badRequest("can't parse form")
		}
		for k, v := range r.PostForm {
			out[k] = v[0]
		}
	case "multipart/form-data":
		if ctParams["boundary"] == "" {
			return nil, nil, badRequest("no multipart boundary")
		}
		// The body is already bounded by MaxBytesReader above.
		if err := r.ParseMultipartForm(1 << 20); err != nil { //nolint:gosec // G120: bounded by MaxBytesReader
			return nil, nil, tooLarge
		}
		for k, v := range r.MultipartForm.Value {
			out[k] = v[0]
		}
		for k, fhs := range r.MultipartForm.File {
			f, err := fhs[0].Open()
			if err != nil {
				return nil, nil, badRequest("can't read file %s", k)
			}
			b, err := io.ReadAll(f)
			_ = f.Close()
			if err != nil {
				return nil, nil, badRequest("can't read file %s", k)
			}
			files[k] = b
		}
	default:
		return nil, nil, badRequest("unsupported content type")
	}
	return out, files, nil
}

func (s *Server) serveMethod(w http.ResponseWriter, r *http.Request, method string) {
	p, files, perr := parseRequest(r)
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}
	var result any
	aerr := perr
	if perr == nil {
		result, aerr = s.dispatch(r, method, p, files)
	}
	status := http.StatusOK
	if aerr != nil {
		status = aerr.code
	}
	s.record(Call{Method: method, Params: p, Files: files, Status: status})
	writeEnvelope(w, result, aerr)
}

func (s *Server) record(c Call) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c.At = s.now()
	s.calls = append(s.calls, c)
}

func writeEnvelope(w http.ResponseWriter, result any, e *apiError) {
	w.Header().Set("Content-Type", "application/json")
	if e != nil {
		body := map[string]any{"ok": false, "error_code": e.code, "description": e.desc}
		if e.retryAfter > 0 {
			body["parameters"] = map[string]any{"retry_after": e.retryAfter}
		}
		w.WriteHeader(e.code)
		_ = json.NewEncoder(w).Encode(body)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
}

// chatLocked returns the chat for id: registered, or derived from its sign.
func (s *Server) chatLocked(id int64) telegram.Chat {
	if c, ok := s.chats[id]; ok {
		return c
	}
	if id > 0 {
		return telegram.Chat{ID: id, Type: chatPrivate, FirstName: "User " + strconv.FormatInt(id, 10)}
	}
	return telegram.Chat{ID: id, Type: chatSupergroup, Title: "Group " + strconv.FormatInt(-id, 10)}
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }
