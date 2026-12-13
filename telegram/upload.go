package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
)

// InputFile is the file argument of a send method: a new upload, or a
// reference to a file Telegram already has. Create one with UploadFile or
// FileRef; the zero value is invalid and makes the method return
// ErrInvalidRequest.
//
// An InputFile holding a reader is consumed by the call that sends it:
// do not reuse it, and do not share the reader between goroutines.
type InputFile struct {
	name string
	r    io.Reader
	ref  string
}

// UploadFile returns an InputFile that uploads the bytes of r under the
// file name name (shown to the user for documents). The reader is read
// while the request is sent, so a large file is streamed, not buffered.
// The call honors its context even when r stalls, but a Read that blocks
// keeps one goroutine until it returns: use a reader that honors its own
// deadline or close.
// Telegram accepts photos up to 10 MB and other files up to 50 MB.
func UploadFile(name string, r io.Reader) InputFile {
	return InputFile{name: name, r: r}
}

// FileRef returns an InputFile that refers to a file Telegram already
// stores, by its file_id, or that Telegram downloads from an HTTP(S) URL.
func FileRef(fileIDOrURL string) InputFile {
	return InputFile{ref: fileIDOrURL}
}

// valid reports whether f holds exactly one of a reader and a reference.
func (f InputFile) valid() bool {
	return (f.r != nil) != (f.ref != "")
}

// Types of an InputMedia.
const (
	// InputMediaPhoto is a photo.
	InputMediaPhoto = "photo"
	// InputMediaVideo is a video.
	InputMediaVideo = "video"
	// InputMediaAudio is an audio file; an album of audio files holds only
	// audio files.
	InputMediaAudio = "audio"
	// InputMediaDocument is a general file; an album of documents holds
	// only documents.
	InputMediaDocument = "document"
)

// InputMedia is one item of the album SendMediaGroup sends.
type InputMedia struct {
	// Type is InputMediaPhoto, InputMediaVideo, InputMediaAudio or
	// InputMediaDocument.
	Type  string
	Media InputFile
	// Caption is 0-1024 characters; only the first item's caption is shown
	// for the album unless the items differ.
	Caption         string
	ParseMode       ParseMode
	CaptionEntities []MessageEntity
}

// form accumulates the fields and file parts of a multipart request.
type form struct {
	fields []formField
	files  []formFile
}

type formField struct{ name, value string }

type formFile struct {
	field, name string
	r           io.Reader
}

func (f *form) str(name, v string) {
	if v != "" {
		f.fields = append(f.fields, formField{name, v})
	}
}

func (f *form) num(name string, v int64) {
	if v != 0 {
		f.fields = append(f.fields, formField{name, strconv.FormatInt(v, 10)})
	}
}

func (f *form) flag(name string, v bool) {
	if v {
		f.fields = append(f.fields, formField{name, "true"})
	}
}

// json adds v, JSON encoded, unless it is nil, an empty slice or empty.
func (f *form) json(name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode %s: %w", name, err)
	}
	if s := string(b); s != "null" && s != "[]" {
		f.fields = append(f.fields, formField{name, s})
	}
	return nil
}

// file adds an InputFile under the field name: an upload becomes a file
// part, a reference a plain field.
func (f *form) file(field string, in InputFile) {
	if in.r != nil {
		name := in.name
		if name == "" {
			name = field
		}
		f.files = append(f.files, formFile{field, name, in.r})
		return
	}
	f.str(field, in.ref)
}

// common adds the fields every send method shares.
func (f *form) common(chatID, threadID int64, silent, protect bool, reply *ReplyParameters, markup ReplyMarkup) error {
	f.num("chat_id", chatID)
	f.num("message_thread_id", threadID)
	f.flag("disable_notification", silent)
	f.flag("protect_content", protect)
	if reply != nil {
		if err := f.json("reply_parameters", reply); err != nil {
			return err
		}
	}
	if markup != nil {
		if err := f.json("reply_markup", markup); err != nil {
			return err
		}
	}
	return nil
}

// caption adds the caption fields.
func (f *form) caption(text string, mode ParseMode, entities []MessageEntity) error {
	f.str("caption", text)
	f.str("parse_mode", string(mode))
	return f.json("caption_entities", entities)
}

// callMultipart sends f as multipart/form-data, streaming the file parts,
// and decodes the answer like call. The request body is produced by a
// goroutine that ends when the request does, whatever the outcome.
func (c *Client) callMultipart(ctx context.Context, method string, f *form, result any) error {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() { pw.CloseWithError(writeForm(mw, f)) }()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/bot"+c.cred.token+"/"+method, pr)
	if err != nil {
		_ = pr.CloseWithError(err)
		return c.transportError(method, err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	// net/http waits for the body writer before Do returns, so a stalled
	// source reader would hold the call past ctx; closing the pipe on ctx
	// done unblocks the transport.
	stop := context.AfterFunc(ctx, func() { _ = pr.CloseWithError(ctx.Err()) })
	defer stop()
	return c.roundTrip(ctx, method, req, result)
}

// writeForm writes the fields, then the files, and closes mw.
func writeForm(mw *multipart.Writer, f *form) error {
	for _, fl := range f.fields {
		if err := mw.WriteField(fl.name, fl.value); err != nil {
			return fmt.Errorf("write field: %w", err)
		}
	}
	for _, fl := range f.files {
		part, err := mw.CreateFormFile(fl.field, fl.name)
		if err != nil {
			return fmt.Errorf("write file part: %w", err)
		}
		if _, err := io.Copy(part, fl.r); err != nil {
			return fmt.Errorf("copy file: %w", err)
		}
	}
	return mw.Close() //nolint:wrapcheck // the error is already ours
}

func errBadFile(method, field string) error {
	return fmt.Errorf("telegram: %s: %w: %s must be made with UploadFile or FileRef", method, ErrInvalidRequest, field)
}

// SendDocumentParams are the parameters of sendDocument. ChatID and
// Document are required.
type SendDocumentParams struct {
	ChatID          int64
	MessageThreadID int64
	// Document is the file to send.
	Document        InputFile
	Caption         string
	ParseMode       ParseMode
	CaptionEntities []MessageEntity
	// DisableContentTypeDetection stops Telegram from guessing the file
	// type.
	DisableContentTypeDetection bool
	DisableNotification         bool
	ProtectContent              bool
	ReplyParameters             *ReplyParameters
	// ReplyMarkup is an *InlineKeyboardMarkup or a *ForceReply.
	ReplyMarkup ReplyMarkup
}

// SendDocument sends a general file as multipart/form-data and returns the
// message. It returns ErrInvalidRequest, without sending anything, for an
// invalid Document; a reader that fails mid-upload fails the call with a
// *TransportError. The reader is consumed.
func (c *Client) SendDocument(ctx context.Context, p *SendDocumentParams) (Message, error) {
	const method = "sendDocument"
	if p == nil {
		return Message{}, errNilParams(method)
	}
	if !p.Document.valid() {
		return Message{}, errBadFile(method, "Document")
	}
	var f form
	if err := f.common(p.ChatID, p.MessageThreadID, p.DisableNotification, p.ProtectContent, p.ReplyParameters, p.ReplyMarkup); err != nil {
		return Message{}, fmt.Errorf("telegram: %s: %w", method, err)
	}
	if err := f.caption(p.Caption, p.ParseMode, p.CaptionEntities); err != nil {
		return Message{}, fmt.Errorf("telegram: %s: %w", method, err)
	}
	f.flag("disable_content_type_detection", p.DisableContentTypeDetection)
	f.file("document", p.Document)
	var m Message
	err := c.callMultipart(ctx, method, &f, &m)
	return m, err
}

// SendPhotoParams are the parameters of sendPhoto. ChatID and Photo are
// required.
type SendPhotoParams struct {
	ChatID          int64
	MessageThreadID int64
	// Photo is the picture: at most 10 MB, 10000 pixels in width and
	// height combined.
	Photo           InputFile
	Caption         string
	ParseMode       ParseMode
	CaptionEntities []MessageEntity
	// HasSpoiler covers the photo with a spoiler animation.
	HasSpoiler          bool
	DisableNotification bool
	ProtectContent      bool
	ReplyParameters     *ReplyParameters
	// ReplyMarkup is an *InlineKeyboardMarkup or a *ForceReply.
	ReplyMarkup ReplyMarkup
}

// SendPhoto sends a photo as multipart/form-data and returns the message.
// Errors are those of SendDocument, with Photo as the checked file.
func (c *Client) SendPhoto(ctx context.Context, p *SendPhotoParams) (Message, error) {
	const method = "sendPhoto"
	if p == nil {
		return Message{}, errNilParams(method)
	}
	if !p.Photo.valid() {
		return Message{}, errBadFile(method, "Photo")
	}
	var f form
	if err := f.common(p.ChatID, p.MessageThreadID, p.DisableNotification, p.ProtectContent, p.ReplyParameters, p.ReplyMarkup); err != nil {
		return Message{}, fmt.Errorf("telegram: %s: %w", method, err)
	}
	if err := f.caption(p.Caption, p.ParseMode, p.CaptionEntities); err != nil {
		return Message{}, fmt.Errorf("telegram: %s: %w", method, err)
	}
	f.flag("has_spoiler", p.HasSpoiler)
	f.file("photo", p.Photo)
	var m Message
	err := c.callMultipart(ctx, method, &f, &m)
	return m, err
}

// SendMediaGroupParams are the parameters of sendMediaGroup. ChatID and
// 2-10 Media items are required.
type SendMediaGroupParams struct {
	ChatID          int64
	MessageThreadID int64
	Media           []InputMedia
	// DisableNotification and ProtectContent apply to the whole album.
	DisableNotification bool
	ProtectContent      bool
	ReplyParameters     *ReplyParameters
}

// SendMediaGroup sends an album of 2-10 photos, videos, audio files or
// documents as multipart/form-data and returns its messages. Uploaded
// items are attached as parts named file0, file1, ... and referenced from
// the media field with attach://. It returns ErrInvalidRequest, without
// sending anything, for a wrong item count, an unknown item Type or an
// invalid item file.
func (c *Client) SendMediaGroup(ctx context.Context, p *SendMediaGroupParams) ([]Message, error) {
	const method = "sendMediaGroup"
	if p == nil {
		return nil, errNilParams(method)
	}
	if len(p.Media) < 2 || len(p.Media) > 10 {
		return nil, fmt.Errorf("telegram: %s: %w: need 2-10 media items", method, ErrInvalidRequest)
	}
	var f form
	if err := f.common(p.ChatID, p.MessageThreadID, p.DisableNotification, p.ProtectContent, p.ReplyParameters, nil); err != nil {
		return nil, fmt.Errorf("telegram: %s: %w", method, err)
	}
	type item struct {
		Type            string          `json:"type"`
		Media           string          `json:"media"`
		Caption         string          `json:"caption,omitempty"`
		ParseMode       ParseMode       `json:"parse_mode,omitempty"`
		CaptionEntities []MessageEntity `json:"caption_entities,omitempty"`
	}
	items := make([]item, len(p.Media))
	for i, m := range p.Media {
		switch m.Type {
		case InputMediaPhoto, InputMediaVideo, InputMediaAudio, InputMediaDocument:
		default:
			return nil, fmt.Errorf("telegram: %s: %w: unknown media type %q", method, ErrInvalidRequest, m.Type)
		}
		if !m.Media.valid() {
			return nil, errBadFile(method, fmt.Sprintf("Media[%d].Media", i))
		}
		ref := m.Media.ref
		if m.Media.r != nil {
			field := "file" + strconv.Itoa(i)
			f.file(field, InputFile{name: m.Media.name, r: m.Media.r})
			ref = "attach://" + field
		}
		items[i] = item{m.Type, ref, m.Caption, m.ParseMode, m.CaptionEntities}
	}
	if err := f.json("media", items); err != nil {
		return nil, fmt.Errorf("telegram: %s: %w", method, err)
	}
	var msgs []Message
	if err := c.callMultipart(ctx, method, &f, &msgs); err != nil {
		return nil, err
	}
	return msgs, nil
}
