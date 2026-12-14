package bot_test

import (
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/telegram/bot"
)

// part is one decoded multipart part.
type part struct {
	filename string
	body     string
}

// parseMultipart decodes a recorded multipart request body.
func parseMultipart(t *testing.T, r recorded) map[string]part {
	t.Helper()
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" {
		t.Fatalf("Content-Type = %q (%v)", r.Header.Get("Content-Type"), err)
	}
	mr := multipart.NewReader(strings.NewReader(string(r.Body)), params["boundary"])
	parts := map[string]part{}
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			return parts
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		parts[p.FormName()] = part{p.FileName(), string(b)}
	}
}

const sentMessage = `{"message_id":8,"date":1,"chat":{"id":1,"type":"private"}}`

func TestSendDocument(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{result: sentMessage}
	m, err := newClient(t, rt).SendDocument(t.Context(), &bot.SendDocumentParams{
		ChatID: 1, MessageThreadID: 3,
		Document: bot.UploadFile("report.txt", strings.NewReader("hello")),
		Caption:  "<b>r</b>", ParseMode: bot.ParseModeHTML,
		CaptionEntities:             []bot.MessageEntity{{Type: "bold", Offset: 0, Length: 1}},
		DisableContentTypeDetection: true, DisableNotification: true, ProtectContent: true,
		ReplyParameters: &bot.ReplyParameters{MessageID: 4},
		ReplyMarkup:     &bot.ForceReply{},
	})
	if err != nil || m.MessageID != 8 {
		t.Fatalf("SendDocument = %+v, %v", m, err)
	}
	req := rt.requests()[0]
	if !strings.HasSuffix(req.Path, "/sendDocument") {
		t.Fatalf("path = %s", req.Path)
	}
	got := parseMultipart(t, req)
	want := map[string]string{
		"chat_id": "1", "message_thread_id": "3", "caption": "<b>r</b>", "parse_mode": "HTML",
		"disable_content_type_detection": "true", "disable_notification": "true", "protect_content": "true",
		"reply_parameters": `{"message_id":4}`, "reply_markup": `{"force_reply":true}`,
		"caption_entities": `[{"type":"bold","offset":0,"length":1}]`,
	}
	for k, v := range want {
		if got[k].body != v || got[k].filename != "" {
			t.Errorf("field %s = %+v, want %q", k, got[k], v)
		}
	}
	if d := got["document"]; d.filename != "report.txt" || d.body != "hello" {
		t.Errorf("document part = %+v", d)
	}
}

func TestSendPhotoByReference(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{result: sentMessage}
	_, err := newClient(t, rt).SendPhoto(t.Context(), &bot.SendPhotoParams{
		ChatID: 1, Photo: bot.FileRef("AgACfileid"), HasSpoiler: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := parseMultipart(t, rt.requests()[0])
	if got["photo"] != (part{"", "AgACfileid"}) || got["has_spoiler"].body != "true" || got["chat_id"].body != "1" {
		t.Fatalf("parts = %+v", got)
	}
}

func TestSendPhotoUploadDefaultName(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{result: sentMessage}
	_, err := newClient(t, rt).SendPhoto(t.Context(), &bot.SendPhotoParams{
		ChatID: 1, Photo: bot.UploadFile("", strings.NewReader("png")),
	})
	if err != nil {
		t.Fatal(err)
	}
	if p := parseMultipart(t, rt.requests()[0])["photo"]; p != (part{"photo", "png"}) {
		t.Fatalf("photo part = %+v", p)
	}
}

func TestSendMediaGroup(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{result: "[" + sentMessage + "," + sentMessage + "]"}
	msgs, err := newClient(t, rt).SendMediaGroup(t.Context(), &bot.SendMediaGroupParams{
		ChatID: 1, DisableNotification: true,
		Media: []bot.InputMedia{
			{Type: bot.InputMediaPhoto, Media: bot.UploadFile("a.png", strings.NewReader("AAA")), Caption: "first", ParseMode: bot.ParseModeHTML},
			{Type: bot.InputMediaPhoto, Media: bot.FileRef("https://example.com/b.png")},
			{Type: bot.InputMediaPhoto, Media: bot.UploadFile("c.png", strings.NewReader("CCC"))},
		},
	})
	if err != nil || len(msgs) != 2 {
		t.Fatalf("SendMediaGroup = %d messages, %v", len(msgs), err)
	}
	got := parseMultipart(t, rt.requests()[0])
	wantMedia := `[{"type":"photo","media":"attach://file0","caption":"first","parse_mode":"HTML"},{"type":"photo","media":"https://example.com/b.png"},{"type":"photo","media":"attach://file2"}]`
	if !jsonEqual(t, []byte(got["media"].body), wantMedia) {
		t.Errorf("media = %s", got["media"].body)
	}
	if got["file0"] != (part{"a.png", "AAA"}) || got["file2"] != (part{"c.png", "CCC"}) {
		t.Errorf("file parts = %+v", got)
	}
	if _, ok := got["file1"]; ok {
		t.Error("file1 part present for a reference item")
	}
	if got["disable_notification"].body != "true" {
		t.Errorf("disable_notification = %+v", got["disable_notification"])
	}
}

func TestUploadInvalid(t *testing.T) {
	t.Parallel()
	r := func() io.Reader { return strings.NewReader("x") }
	photo := bot.InputMedia{Type: bot.InputMediaPhoto, Media: bot.FileRef("a")}
	tests := []struct {
		name string
		call func(c *bot.Client) error
	}{
		{"document nil", func(c *bot.Client) error { _, err := c.SendDocument(t.Context(), nil); return err }},
		{"document zero file", func(c *bot.Client) error {
			_, err := c.SendDocument(t.Context(), &bot.SendDocumentParams{ChatID: 1})
			return err
		}},
		{"photo nil", func(c *bot.Client) error { _, err := c.SendPhoto(t.Context(), nil); return err }},
		{"photo zero file", func(c *bot.Client) error {
			_, err := c.SendPhoto(t.Context(), &bot.SendPhotoParams{ChatID: 1, Photo: bot.UploadFile("x", nil)})
			return err
		}},
		{"group nil", func(c *bot.Client) error { _, err := c.SendMediaGroup(t.Context(), nil); return err }},
		{"group one item", func(c *bot.Client) error {
			_, err := c.SendMediaGroup(t.Context(), &bot.SendMediaGroupParams{Media: []bot.InputMedia{photo}})
			return err
		}},
		{"group eleven items", func(c *bot.Client) error {
			_, err := c.SendMediaGroup(t.Context(), &bot.SendMediaGroupParams{Media: make([]bot.InputMedia, 11)})
			return err
		}},
		{"group unknown type", func(c *bot.Client) error {
			_, err := c.SendMediaGroup(t.Context(), &bot.SendMediaGroupParams{Media: []bot.InputMedia{photo, {Type: "gif", Media: bot.UploadFile("a", r())}}})
			return err
		}},
		{"group bad file", func(c *bot.Client) error {
			_, err := c.SendMediaGroup(t.Context(), &bot.SendMediaGroupParams{Media: []bot.InputMedia{photo, {Type: bot.InputMediaPhoto}}})
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt := &fakeRT{result: "true"}
			if err := tt.call(newClient(t, rt)); !errors.Is(err, bot.ErrInvalidRequest) {
				t.Fatalf("err = %v, want ErrInvalidRequest", err)
			}
			if n := len(rt.requests()); n != 0 {
				t.Fatalf("%d requests sent", n)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("disk on fire") }

func TestUploadReaderFailure(t *testing.T) {
	t.Parallel()
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		// Like net/http's transport, fail the request when the body fails.
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return nil, err
		}
		return respond(http.StatusOK, `{"ok":true,"result":`+sentMessage+"}"), nil
	})
	_, err := newClient(t, rt).SendDocument(t.Context(), &bot.SendDocumentParams{
		ChatID: 1, Document: bot.UploadFile("f", failingReader{}),
	})
	if _, ok := errors.AsType[*bot.TransportError](err); !ok {
		t.Fatalf("err = %v, want *TransportError", err)
	}
	if bot.IsPermanent(err) {
		t.Fatal("a failing reader is not permanent")
	}
}

func TestUploadAPIError(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) {
		return respond(http.StatusBadRequest, `{"ok":false,"error_code":400,"description":"Bad Request: message thread not found"}`), nil
	}}
	_, err := newClient(t, rt).SendPhoto(t.Context(), &bot.SendPhotoParams{ChatID: 1, Photo: bot.FileRef("x")})
	if !bot.IsTopicGone(err) || !bot.IsPermanent(err) {
		t.Fatalf("err = %v", err)
	}
}

// stallReader signals when Read is first called, then blocks until release
// is closed.
type stallReader struct {
	started chan struct{}
	release chan struct{}
}

func (s *stallReader) Read([]byte) (int, error) {
	select {
	case <-s.started:
	default:
		close(s.started)
	}
	<-s.release
	return 0, io.EOF
}

func TestSendDocumentContextWhileReaderStalls(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	t.Cleanup(srv.Close)
	sr := &stallReader{started: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() { close(sr.release) })

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-sr.started
		cancel()
	}()
	c := newClient(t, http.DefaultTransport, bot.WithBaseURL(srv.URL))
	_, err := c.SendDocument(ctx, &bot.SendDocumentParams{ChatID: 1, Document: bot.UploadFile("a.bin", sr)})
	var te *bot.TransportError
	if !errors.As(err, &te) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want *TransportError wrapping context.Canceled", err)
	}
}

func TestSendMessageTypedNilReplyMarkup(t *testing.T) {
	t.Parallel()
	var kb *bot.InlineKeyboardMarkup
	var fr *bot.ForceReply
	for name, mk := range map[string]bot.ReplyMarkup{"keyboard": kb, "force reply": fr} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rt := &fakeRT{result: sentMessage}
			p := &bot.SendMessageParams{ChatID: 1, Text: "x", ReplyMarkup: mk}
			if _, err := newClient(t, rt).SendMessage(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			if body := rt.requests()[0].Body; !jsonEqual(t, body, `{"chat_id":1,"text":"x"}`) {
				t.Fatalf("body = %s", body)
			}
		})
	}
}
