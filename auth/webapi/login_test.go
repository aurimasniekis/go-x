package webapi_test

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

func TestPasswordLogin(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	c := e.newClient()

	// Anonymous: the sign-in page still learns the providers.
	r := c.get("/auth/me")
	c.wantStatus(r, http.StatusOK, "")
	if r.json()["authenticated"] != false || r.json()["user"] != nil {
		t.Fatalf("anonymous me: %s", r.Raw)
	}
	if got := r.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}

	// Wrong password and unknown user look the same.
	for name, user := range map[string]string{"wrong password": "alice", "unknown user": "nobody"} {
		r := c.post("/auth/login", map[string]string{"username": user, "password": "wrong password here"})
		if r.Status != http.StatusUnauthorized || r.code() != string(webapi.CodeInvalidCredentials) {
			t.Errorf("%s: %d %s", name, r.Status, r.Raw)
		}
		if got := r.Header.Get("Content-Type"); !strings.HasPrefix(got, "application/problem+json") {
			t.Errorf("%s: Content-Type %q", name, got)
		}
	}

	r = c.post("/auth/login", map[string]string{"username": "  Alice ", "password": goodPassword})
	c.wantStatus(r, http.StatusOK, "")
	me := r.json()
	if me["authenticated"] != true || me["mfa_required"] != false || me["limited"] != false || me["csrf_token"] == "" {
		t.Fatalf("login: %s", r.Raw)
	}
	if u, _ := me["user"].(map[string]any); u["id"] != "id-alice" || u["name"] != "alice Example" {
		t.Errorf("user: %v", u)
	}
	if perms, _ := me["permissions"].([]any); len(perms) != 2 {
		t.Errorf("permissions: %v", perms)
	}
	if roles, _ := me["roles"].([]any); len(roles) != 1 || roles[0] != "member" {
		t.Errorf("roles: %v", me["roles"])
	}
	if c.cookieValue("session") == "" {
		t.Fatal("no session cookie")
	}

	r = c.get("/auth/me")
	if r.json()["authenticated"] != true || r.json()["csrf_token"] != c.csrf {
		t.Errorf("me after login: %s", r.Raw)
	}

	// Logout needs the CSRF token, ends the session and clears the cookie.
	c.csrf = ""
	c.wantStatus(c.postEmpty("/auth/logout"), http.StatusForbidden, string(webapi.CodeCSRFFailed))
	c.csrf = r.str("csrf_token")
	c.wantStatus(c.postEmpty("/auth/logout"), http.StatusNoContent, "")
	if c.cookieValue("session") != "" {
		t.Error("cookie survives logout")
	}
	if c.get("/auth/me").json()["authenticated"] != false {
		t.Error("session survives logout")
	}
	// Logging out twice is fine.
	c.wantStatus(c.postEmpty("/auth/logout"), http.StatusNoContent, "")

	for _, want := range []string{"login:success", "login:failure", "logout:success"} {
		if !slices.Contains(e.actions(), want) {
			t.Errorf("audit lacks %s: %v", want, e.actions())
		}
	}
}

func TestLoginRequestValidation(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	c := e.newClient()
	for name, tc := range map[string]struct {
		body   any
		header reqOpt
		status int
	}{
		"empty fields":     {map[string]string{"username": "", "password": ""}, nil, http.StatusUnprocessableEntity},
		"unknown field":    {map[string]string{"username": "a", "password": "b", "admin": "yes"}, nil, http.StatusUnprocessableEntity},
		"not json":         {"just a string", nil, http.StatusUnprocessableEntity},
		"wrong media type": {map[string]string{"username": "a", "password": "b"}, withHeader("Content-Type", "text/plain"), http.StatusUnsupportedMediaType},
		"form media type":  {map[string]string{"username": "a", "password": "b"}, withHeader("Content-Type", "application/x-www-form-urlencoded"), http.StatusUnsupportedMediaType},
	} {
		var opts []reqOpt
		if tc.header != nil {
			opts = append(opts, tc.header)
		}
		if got := c.do(http.MethodPost, "/auth/login", tc.body, opts...); got.Status != tc.status {
			t.Errorf("%s: %d %s, want %d", name, got.Status, got.Raw, tc.status)
		}
	}
	c.wantStatus(c.get("/auth/nope"), http.StatusNotFound, "not_found")
}

func TestLoginWithTOTP(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	secret, _ := c.enableTOTP()
	c.wantStatus(c.postEmpty("/auth/logout"), http.StatusNoContent, "")

	// The password alone opens a limited session.
	r := c.post("/auth/login", map[string]string{"username": "alice", "password": goodPassword})
	c.wantStatus(r, http.StatusOK, "")
	if r.json()["mfa_required"] != true || r.json()["limited"] != true || len(r.list("permissions")) != 0 {
		t.Fatalf("limited login: %s", r.Raw)
	}
	// A limited session reaches the second factor and nothing else.
	for _, path := range []string{"/auth/tokens", "/auth/sessions"} {
		c.wantStatus(c.get(path), http.StatusUnauthorized, "mfa_required")
	}
	c.wantStatus(c.postEmpty("/auth/logout/others"), http.StatusUnauthorized, "mfa_required")
	c.wantStatus(c.postEmpty("/app/sensitive"), http.StatusUnauthorized, "mfa_required")
	c.wantStatus(c.get("/app/users"), http.StatusUnauthorized, "mfa_required")

	// Wrong code.
	c.wantStatus(c.post("/auth/login/2fa", map[string]string{"code": "000000"}), http.StatusUnauthorized, string(webapi.CodeInvalidCode))
	// Both or neither.
	c.wantStatus(c.post("/auth/login/2fa", map[string]string{"code": "1", "recovery_code": "2"}), http.StatusUnprocessableEntity, "validation_failed")
	c.wantStatus(c.post("/auth/login/2fa", map[string]string{}), http.StatusUnprocessableEntity, "validation_failed")

	before := c.cookieValue("session")
	// The enrollment redeemed the current step, so the next one is needed.
	code := e.totpCode(secret, 1)
	r = c.post("/auth/login/2fa", map[string]string{"code": code})
	c.wantStatus(r, http.StatusOK, "")
	if r.json()["limited"] != false || len(r.list("permissions")) != 2 {
		t.Fatalf("after 2fa: %s", r.Raw)
	}
	if after := c.cookieValue("session"); after == before || after == "" {
		t.Error("the session cookie was not rotated by the second factor")
	}
	c.wantStatus(c.get("/auth/sessions"), http.StatusOK, "")
	// 2fa on a full session is a conflict.
	c.wantStatus(c.post("/auth/login/2fa", map[string]string{"code": code}), http.StatusConflict, "conflict")

	// TOTP replay: the same code, redeemed already, is refused at the next
	// sign-in, even though it is still inside its time window.
	e.advance(30 * time.Second)
	c2 := e.newClient()
	r = c2.post("/auth/login", map[string]string{"username": "alice", "password": goodPassword})
	c2.wantStatus(r, http.StatusOK, "")
	c2.wantStatus(c2.post("/auth/login/2fa", map[string]string{"code": code}), http.StatusUnauthorized, string(webapi.CodeInvalidCode))
	// The next step's code works.
	c2.wantStatus(c2.post("/auth/login/2fa", map[string]string{"code": e.totpCode(secret, 1)}), http.StatusOK, "")
	for _, want := range []string{"mfa.verify:success", "mfa.verify:failure"} {
		if !slices.Contains(e.actions(), want) {
			t.Errorf("audit lacks %s: %v", want, e.actions())
		}
	}
}

func TestRecoveryCodeIsSingleUse(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	u := e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	_, codes := c.enableTOTP()
	if len(codes) != 10 {
		t.Fatalf("%d recovery codes", len(codes))
	}
	if e.users.UnusedCodes(u.ID) != 10 {
		t.Fatal("codes are not stored")
	}
	// Only digests are stored.
	stored, _ := e.users.UnusedRecoveryCodes(t.Context(), u.ID)
	for _, s := range stored {
		for _, code := range codes {
			if strings.Contains(string(s.Digest), code) {
				t.Fatal("a recovery code is stored in the clear")
			}
		}
	}
	c.postEmpty("/auth/logout")

	login := func(code string) resp {
		c := e.newClient()
		c.wantStatus(c.post("/auth/login", map[string]string{"username": "alice", "password": goodPassword}), http.StatusOK, "")
		return c.post("/auth/login/2fa", map[string]string{"recovery_code": code})
	}
	// Typed with other case, spaces and no hyphens, as users do.
	typed := strings.ToUpper(strings.ReplaceAll(codes[0], "-", " "))
	if r := login(typed); r.Status != http.StatusOK {
		t.Fatalf("first use: %d %s", r.Status, r.Raw)
	}
	if r := login(codes[0]); r.Status != http.StatusUnauthorized || r.code() != string(webapi.CodeInvalidCode) {
		t.Fatalf("second use: %d %s", r.Status, r.Raw)
	}
	if e.users.UnusedCodes(u.ID) != 9 {
		t.Errorf("unused codes = %d, want 9", e.users.UnusedCodes(u.ID))
	}
	if r := login(codes[1]); r.Status != http.StatusOK {
		t.Fatalf("another code: %d %s", r.Status, r.Raw)
	}
	if !slices.Contains(e.actions(), "mfa.recovery_code_used:success") {
		t.Errorf("audit: %v", e.actions())
	}
}

func TestEnrollment(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(_ *env, o *[]webapi.Option) {
		*o = append(*o, webapi.WithSealer(xorSealer{}), webapi.WithIssuer("Example App"))
	})
	u := e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")

	// Confirm before enroll, disable and regenerate while off.
	c.wantStatus(c.post("/auth/2fa/confirm", map[string]string{"code": "123456"}), http.StatusConflict, "conflict")
	c.wantStatus(c.postEmpty("/auth/2fa/disable"), http.StatusConflict, "conflict")
	c.wantStatus(c.postEmpty("/auth/2fa/recovery-codes"), http.StatusConflict, "conflict")

	r := c.postEmpty("/auth/2fa/enroll")
	c.wantStatus(r, http.StatusOK, "")
	uri := r.str("otpauth_uri")
	if !strings.HasPrefix(uri, "otpauth://totp/") || !strings.Contains(uri, "Example") {
		t.Errorf("uri = %q", uri)
	}
	first, err := otp.DecodeSecret(r.str("secret"))
	if err != nil {
		t.Fatal(err)
	}
	// The store never sees the secret in the clear.
	stored, _ := e.users.User(u.ID)
	if strings.Contains(string(stored.TOTPSecret), string(first)) || len(stored.TOTPSecret) == 0 {
		t.Fatalf("stored secret = %q", stored.TOTPSecret)
	}
	// Enrolling again gives a new secret; the first one no longer confirms.
	r = c.postEmpty("/auth/2fa/enroll")
	second, _ := otp.DecodeSecret(r.str("secret"))
	if bytes.Equal(first, second) {
		t.Fatal("enroll reused the secret")
	}
	c.wantStatus(c.post("/auth/2fa/confirm", map[string]string{"code": e.totpCode(first, 0)}), http.StatusUnauthorized, string(webapi.CodeInvalidCode))
	c.wantStatus(c.post("/auth/2fa/confirm", map[string]string{"code": ""}), http.StatusUnprocessableEntity, "validation_failed")

	r = c.post("/auth/2fa/confirm", map[string]string{"code": e.totpCode(second, 0)})
	c.wantStatus(r, http.StatusOK, "")
	me, _ := r.json()["me"].(map[string]any)
	if me["two_factor_enabled"] != true || me["limited"] != false {
		t.Errorf("me after confirm: %v", me)
	}
	// Already on.
	c.wantStatus(c.postEmpty("/auth/2fa/enroll"), http.StatusConflict, "conflict")

	// Regenerating gives a new set and discards the old one.
	r = c.postEmpty("/auth/2fa/recovery-codes")
	c.wantStatus(r, http.StatusOK, "")
	if n := len(r.list("recovery_codes")); n != 10 || e.users.UnusedCodes(u.ID) != 10 {
		t.Errorf("regenerated %d codes, %d stored", n, e.users.UnusedCodes(u.ID))
	}
	// Disable.
	c.wantStatus(c.postEmpty("/auth/2fa/disable"), http.StatusNoContent, "")
	after, _ := e.users.User(u.ID)
	if after.TOTPEnabled || len(after.TOTPSecret) != 0 || e.users.UnusedCodes(u.ID) != 0 {
		t.Errorf("after disable: %+v", after)
	}
	for _, want := range []string{"mfa.enroll_begin:success", "mfa.enable:success", "mfa.disable:success", "mfa.recovery_codes_regenerate:success"} {
		if !slices.Contains(e.actions(), want) {
			t.Errorf("audit lacks %s: %v", want, e.actions())
		}
	}
}

func TestStepUp(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	secret, codes := c.enableTOTP()
	_ = codes

	c.wantStatus(c.postEmpty("/app/sensitive"), http.StatusOK, "")
	e.advance(10 * time.Minute) // past the 5 minute window of the session manager

	// A service route and the module's own endpoints answer the same way.
	for _, tc := range []struct {
		path string
		body any
	}{
		{"/app/sensitive", nil},
		{"/auth/tokens", map[string]any{"name": "ci"}},
	} {
		// With 2FA on, tokens need a recent second factor as well; the
		// primary authentication is checked first.
		c.wantStatus(c.do(http.MethodPost, tc.path, tc.body), http.StatusUnauthorized, "reauth_required")
	}
	// Wrong password does not satisfy it, and is not "session expired".
	c.wantStatus(c.post("/auth/reauth", map[string]string{"password": "not the password"}), http.StatusUnauthorized, string(webapi.CodeInvalidCredentials))
	c.wantStatus(c.postEmpty("/app/sensitive"), http.StatusUnauthorized, "reauth_required")
	c.wantStatus(c.post("/auth/reauth", map[string]string{}), http.StatusUnprocessableEntity, "validation_failed")

	before := c.cookieValue("session")
	r := c.post("/auth/reauth", map[string]string{"password": goodPassword})
	c.wantStatus(r, http.StatusOK, "")
	if c.cookieValue("session") == before {
		t.Error("reauth did not rotate the session")
	}
	// Retry: the primary authentication is fresh now...
	c.wantStatus(c.postEmpty("/app/sensitive"), http.StatusOK, "")
	// ...but token issue also needs the second factor (2FA is on), and so does disabling it.
	c.wantStatus(c.post("/auth/tokens", map[string]any{"name": "ci"}), http.StatusUnauthorized, "mfa_required")
	c.wantStatus(c.postEmpty("/auth/2fa/disable"), http.StatusUnauthorized, "mfa_required")
	c.wantStatus(c.post("/auth/reauth", map[string]string{"code": "000000"}), http.StatusUnauthorized, string(webapi.CodeInvalidCode))
	c.wantStatus(c.post("/auth/reauth", map[string]string{"code": e.totpCode(secret, 1)}), http.StatusOK, "")
	c.wantStatus(c.post("/auth/tokens", map[string]any{"name": "ci"}), http.StatusCreated, "")
	c.wantStatus(c.postEmpty("/auth/2fa/disable"), http.StatusNoContent, "")
}

func TestChangePassword(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	c, other := e.newClient(), e.newClient()
	c.login("alice")
	other.login("alice")

	const newPW = "a brand new passphrase!"
	c.wantStatus(c.post("/auth/password", map[string]string{"current_password": "nope nope nope nope", "new_password": newPW}), http.StatusUnauthorized, string(webapi.CodeInvalidCredentials)) //nolint:gosec // test values
	r := c.post("/auth/password", map[string]string{"current_password": goodPassword, "new_password": "short"})
	c.wantStatus(r, http.StatusUnprocessableEntity, "validation_failed")
	if !strings.Contains(string(r.Raw), "new_password") {
		t.Errorf("no field error: %s", r.Raw)
	}
	before := c.cookieValue("session")
	c.wantStatus(c.post("/auth/password", map[string]string{"current_password": goodPassword, "new_password": newPW}), http.StatusOK, "")
	if c.cookieValue("session") == before {
		t.Error("session not rotated")
	}
	// The other session ended; this one lives.
	if other.get("/auth/me").json()["authenticated"] != false {
		t.Error("other session survives a password change")
	}
	if c.get("/auth/me").json()["authenticated"] != true {
		t.Error("current session ended")
	}
	fresh := e.newClient()
	fresh.wantStatus(fresh.post("/auth/login", map[string]string{"username": "alice", "password": goodPassword}), http.StatusUnauthorized, string(webapi.CodeInvalidCredentials))
	fresh.wantStatus(fresh.post("/auth/login", map[string]string{"username": "alice", "password": newPW}), http.StatusOK, "")
	if !slices.Contains(e.actions(), "password.change:success") {
		t.Errorf("audit: %v", e.actions())
	}
}

func TestSessions(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	e.addUser("bob", "member")
	a1, a2, b := e.newClient(), e.newClient(), e.newClient()
	a1.login("alice")
	a2.login("alice")
	b.login("bob")

	r := a1.get("/auth/sessions")
	a1.wantStatus(r, http.StatusOK, "")
	var list []map[string]any
	if err := jsonUnmarshal(r.Raw, &list); err != nil || len(list) != 2 {
		t.Fatalf("sessions: %s", r.Raw)
	}
	var current, otherID string
	for _, s := range list {
		if s["current"] == true {
			current, _ = s["id"].(string)
		} else {
			otherID, _ = s["id"].(string)
		}
	}
	if current == "" || otherID == "" {
		t.Fatalf("sessions: %s", r.Raw)
	}
	// Somebody else's session is "not found".
	bs := b.get("/auth/sessions")
	var bl []map[string]any
	_ = jsonUnmarshal(bs.Raw, &bl)
	a1.wantStatus(a1.delete("/auth/sessions/"+fmt.Sprint(bl[0]["id"])), http.StatusNotFound, "not_found")
	if b.get("/auth/me").json()["authenticated"] != true {
		t.Error("bob's session was revoked by alice")
	}
	a1.wantStatus(a1.delete("/auth/sessions/"+otherID), http.StatusNoContent, "")
	if a2.get("/auth/me").json()["authenticated"] != false {
		t.Error("revoked session still works")
	}
	// Revoking twice is harmless.
	a1.wantStatus(a1.delete("/auth/sessions/"+otherID), http.StatusNoContent, "")
}

func TestLogoutOthers(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	e.addUser("bob", "member")
	c1, c2, c3, bob := e.newClient(), e.newClient(), e.newClient(), e.newClient()
	c1.login("alice")
	c2.login("alice")
	c3.login("alice")
	bob.login("bob")

	r := c1.postEmpty("/auth/logout/others")
	c1.wantStatus(r, http.StatusOK, "")
	if r.json()["revoked"] != float64(2) {
		t.Errorf("revoked = %v", r.json()["revoked"])
	}
	if c1.get("/auth/me").json()["authenticated"] != true {
		t.Error("the current session was revoked")
	}
	for i, c := range []*client{c2, c3} {
		if c.get("/auth/me").json()["authenticated"] != false {
			t.Errorf("session %d survives logout/others", i+2)
		}
	}
	if bob.get("/auth/me").json()["authenticated"] != true {
		t.Error("another user's session was revoked")
	}
}
