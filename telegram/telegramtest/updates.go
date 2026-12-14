package telegramtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
)

// ErrNoWebhook is returned by Deliver and DeliverRaw when no webhook is
// registered and the server has no WithWebhookTarget.
var ErrNoWebhook = errors.New("telegramtest: no webhook registered and no webhook target")

// webhookTimeout caps one webhook delivery.
const webhookTimeout = 10 * time.Second

// prepareLocked gives u the next update_id when it has none and makes its
// callback query answerable.
func (s *Server) prepareLocked(u *telegram.Update) {
	if u.UpdateID == 0 {
		u.UpdateID = s.nextUpd
	}
	if u.UpdateID >= s.nextUpd {
		s.nextUpd = u.UpdateID + 1
	}
	if q := u.CallbackQuery; q != nil && q.ID != "" {
		if _, ok := s.callbacks[q.ID]; !ok {
			s.callbacks[q.ID] = false
		}
	}
}

// PushUpdate queues u for getUpdates and returns its update_id, which is
// assigned when u has none. A callback query in u becomes answerable with
// answerCallbackQuery. It wakes a getUpdates that is waiting.
func (s *Server) PushUpdate(u telegram.Update) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prepareLocked(&u)
	s.updates = append(s.updates, u)
	close(s.updateCh)
	s.updateCh = make(chan struct{})
	return u.UpdateID
}

// Pending returns the updates getUpdates has not had confirmed yet.
func (s *Server) Pending() []telegram.Update {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]telegram.Update(nil), s.updates...)
}

func (s *Server) getUpdates(r *http.Request, p params) (any, *apiError) {
	limit := MaxUpdatesPerPoll
	if n, ok := p.int64("limit"); ok {
		if n < 1 || n > MaxUpdatesPerPoll {
			return nil, badRequest("limit must be within 1..100")
		}
		limit = int(n)
	}
	timeout, _ := p.int64("timeout")
	offset, hasOffset := p.int64("offset")
	deadline := time.NewTimer(min(time.Duration(max(timeout, 0))*time.Second, maxPollWait))
	defer deadline.Stop()
	for {
		s.mu.Lock()
		if s.webhook.URL != "" {
			s.mu.Unlock()
			return nil, &apiError{
				code: http.StatusConflict,
				desc: "Conflict: can't use getUpdates method while webhook is active; use deleteWebhook to delete the webhook first",
			}
		}
		if hasOffset {
			s.confirmLocked(offset)
		}
		if len(s.updates) > 0 || timeout <= 0 {
			n := min(limit, len(s.updates))
			out := append([]telegram.Update{}, s.updates[:n]...)
			s.mu.Unlock()
			return out, nil
		}
		ch := s.updateCh
		s.mu.Unlock()
		select {
		case <-ch:
		case <-deadline.C:
			timeout = 0
		case <-r.Context().Done():
			return []telegram.Update{}, nil
		}
	}
}

// confirmLocked drops the updates offset confirms: those below it, or for a
// negative offset all but the last -offset.
func (s *Server) confirmLocked(offset int64) {
	if offset < 0 {
		if keep := int(-offset); keep < len(s.updates) {
			s.updates = s.updates[len(s.updates)-keep:]
		}
		return
	}
	i := 0
	for i < len(s.updates) && s.updates[i].UpdateID < offset {
		i++
	}
	s.updates = s.updates[i:]
}

// Deliver posts u to the webhook as Telegram would: to the WithWebhookTarget
// URL or the one registered with setWebhook, with the registered secret
// token in telegram.SecretTokenHeader. It assigns an update_id when u has
// none and returns the HTTP status of the answer. A status outside 2xx is
// kept as the webhook's last error, which getWebhookInfo reports. It returns
// ErrNoWebhook when there is nowhere to post, and the transport error when
// the post fails.
func (s *Server) Deliver(ctx context.Context, u telegram.Update) (int, error) {
	s.mu.Lock()
	s.prepareLocked(&u)
	secret := s.secret
	s.mu.Unlock()
	body, err := json.Marshal(u)
	if err != nil {
		return 0, fmt.Errorf("telegramtest: encode update: %w", err)
	}
	return s.DeliverRaw(ctx, secret, body)
}

// DeliverRaw posts body to the webhook target with secret in
// telegram.SecretTokenHeader (no header when secret is empty), to test a
// wrong or missing secret, a malformed body or an oversized one. Its status
// and errors are those of Deliver.
func (s *Server) DeliverRaw(ctx context.Context, secret string, body []byte) (int, error) {
	s.mu.Lock()
	target := s.webhookTarget
	if target == "" {
		target = s.webhook.URL
	}
	s.mu.Unlock()
	if target == "" {
		return 0, ErrNoWebhook
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("telegramtest: build webhook request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if secret != "" {
		req.Header.Set(telegram.SecretTokenHeader, secret)
	}
	hc := &http.Client{
		Timeout:       webhookTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := hc.Do(req)
	if err != nil {
		s.webhookError(err.Error())
		return 0, fmt.Errorf("telegramtest: deliver update: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		s.webhookError(fmt.Sprintf("Wrong response from the webhook: %d %s", resp.StatusCode, http.StatusText(resp.StatusCode)))
	}
	return resp.StatusCode, nil
}

func (s *Server) webhookError(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.webhook.LastErrorDate = s.now().Unix()
	s.webhook.LastErrorMessage = msg
}

// WebhookSecret returns the secret_token registered with setWebhook, empty
// when none.
func (s *Server) WebhookSecret() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.secret
}
