package telegram

import "encoding/json"

// ReplyMarkup is the extra interface of a sent message: an inline keyboard
// or a forced reply. It is the type of the ReplyMarkup field of
// SendMessageParams, EditMessageTextParams and the media methods' params.
// Only *InlineKeyboardMarkup and *ForceReply implement it; a nil
// ReplyMarkup sends none.
type ReplyMarkup interface {
	replyMarkup()
}

// Button styles for InlineKeyboardButton.Style.
const (
	// ButtonStylePrimary is a blue button.
	ButtonStylePrimary = "primary"
	// ButtonStyleSuccess is a green button.
	ButtonStyleSuccess = "success"
	// ButtonStyleDanger is a red button.
	ButtonStyleDanger = "danger"
)

// WebAppInfo describes a Web App the button opens.
type WebAppInfo struct {
	// URL is the https URL of the Web App.
	URL string `json:"url"`
}

// CopyTextButton is the text a button copies to the clipboard.
type CopyTextButton struct {
	// Text is the text to copy, 1-256 characters.
	Text string `json:"text"`
}

// InlineKeyboardButton is one button of an inline keyboard. Set exactly
// one of CallbackData, URL, WebApp and CopyText.
type InlineKeyboardButton struct {
	Text string `json:"text"`
	// CallbackData comes back in CallbackQuery.Data (1-64 bytes).
	CallbackData string `json:"callback_data,omitempty"`
	URL          string `json:"url,omitempty"`
	// WebApp opens a Web App when the button is tapped.
	WebApp *WebAppInfo `json:"web_app,omitempty"`
	// CopyText copies text to the clipboard when the button is tapped.
	CopyText *CopyTextButton `json:"copy_text,omitempty"`
	// Style colors the button: ButtonStylePrimary, ButtonStyleSuccess or
	// ButtonStyleDanger; empty is the default look.
	Style string `json:"style,omitempty"`
}

// InlineKeyboardMarkup is an inline keyboard attached to a message: rows
// of buttons. An empty keyboard, which removes the buttons in an edit,
// encodes as "inline_keyboard": []. Pass a pointer as a ReplyMarkup.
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

func (*InlineKeyboardMarkup) replyMarkup() {}

// ForceReply makes the user's client show a reply interface to the message
// it is attached to, as if the user had tapped Reply. Pass a pointer as a
// ReplyMarkup. Its JSON encoding always has "force_reply": true.
type ForceReply struct {
	// InputFieldPlaceholder is shown in the input field while the reply is
	// active (1-64 characters).
	InputFieldPlaceholder string `json:"input_field_placeholder,omitempty"`
	// Selective forces the reply only for the users mentioned in the text
	// or the sender of the replied-to message.
	Selective bool `json:"selective,omitempty"`
}

// MarshalJSON encodes f with "force_reply": true.
func (f ForceReply) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct { //nolint:wrapcheck // called by encoding/json, which adds its own context
		ForceReply            bool   `json:"force_reply"`
		InputFieldPlaceholder string `json:"input_field_placeholder,omitempty"`
		Selective             bool   `json:"selective,omitempty"`
	}{true, f.InputFieldPlaceholder, f.Selective})
}

func (*ForceReply) replyMarkup() {}
