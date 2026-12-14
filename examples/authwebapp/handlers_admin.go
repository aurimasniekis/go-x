package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
)

// ---- admin pages (cookie sessions, RBAC) ---------------------------------

func (a *App) adminUsers(w http.ResponseWriter, r *http.Request, u User, _ session.Session) {
	a.adminPage(w, r, u, http.StatusOK, "")
}

func (a *App) adminPage(w http.ResponseWriter, r *http.Request, u User, status int, msg string) {
	if !a.can(u.ID, permUsersManage) {
		a.record(r, &u, audit.Event{Action: "admin.users", Outcome: audit.OutcomeDenied, Reason: "missing_permission"})
		a.fail(w, r, http.StatusForbidden, "You do not have access to this page.")
		return
	}
	users, err := a.users.listUsers(r.Context())
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	a.render(w, r, status, "admin", page{Title: "Users", User: &u, Error: msg, Data: users})
}

func (a *App) adminSetRole(w http.ResponseWriter, r *http.Request, u User, _ session.Session) {
	if !a.can(u.ID, permUsersManage) {
		a.record(r, &u, audit.Event{Action: "user.set_role", Outcome: audit.OutcomeDenied, Reason: "missing_permission"})
		a.fail(w, r, http.StatusForbidden, "You do not have access to this page.")
		return
	}
	id, role := r.PathValue("id"), rbac.Role(r.PostFormValue("role"))
	switch {
	case role != roleMember && role != roleAdmin:
		a.adminPage(w, r, u, http.StatusUnprocessableEntity, "Unknown role.")
		return
	case id == u.ID:
		a.adminPage(w, r, u, http.StatusUnprocessableEntity, "You cannot change your own role.")
		return
	}
	err := a.users.setRole(r.Context(), id, role)
	if err == nil {
		err = a.rbac.Reload(r.Context()) // swap in the new grants atomically
	}
	if errors.Is(err, errNotFound) {
		a.fail(w, r, http.StatusNotFound, "No such user.")
		return
	}
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	a.record(r, &u, audit.Event{
		Action: "user.set_role", Target: audit.Target{Kind: "user", ID: id},
		Details: map[string]any{"role": string(role)},
	})
	http.Redirect(w, r, "/admin/users", http.StatusSeeOther)
}

// ---- JSON API (bearer tokens, RBAC) ---------------------------------------

func (a *App) apiRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/me", a.bearer(permAccountRead, a.apiMe))
	m.HandleFunc("GET /api/users", a.bearer(permUsersRead, a.apiUsers))
}

type bearerHandler func(w http.ResponseWriter, r *http.Request, u User)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// bearer authenticates "Authorization: Bearer <token>" and checks that the
// token's scope, capped by what its owner still holds, includes perm.
// Cookies are ignored here, so none of this needs CSRF protection.
func (a *App) bearer(perm rbac.Permission, h bearerHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		rec, err := a.tokens.Authenticate(r.Context(), raw, clientIP(r))
		switch {
		case errors.Is(err, token.ErrInvalid): // unknown, revoked, expired: indistinguishable on purpose
			a.record(r, nil, audit.Event{Action: "api.auth", Outcome: audit.OutcomeFailure, Reason: "invalid_token"})
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		case err != nil:
			a.log.ErrorContext(r.Context(), "authenticate token", "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
			return
		}
		u, err := a.users.byID(r.Context(), rec.OwnerID)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		// Effective rights = the token's scope limited to the owner's
		// current permissions: demoting the owner shrinks the token at once.
		effective := rbac.Cap(a.rbac.Permissions(u.ID, domain), rec.Scope.Perms)
		if !rbac.Covers(effective, []rbac.Permission{perm}) {
			a.record(r, &u, audit.Event{
				Action: "api.request", Outcome: audit.OutcomeDenied, Reason: "missing_permission",
				Details: map[string]any{"permission": perm.String(), "token": rec.ID},
			})
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		h(w, r, u)
	}
}

func (a *App) apiMe(w http.ResponseWriter, _ *http.Request, u User) {
	var perms []string
	for _, p := range a.rbac.Permissions(u.ID, domain) {
		perms = append(perms, p.String())
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": u.ID, "username": u.Username, "permissions": perms})
}

func (a *App) apiUsers(w http.ResponseWriter, r *http.Request, _ User) {
	users, err := a.users.listUsers(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	type item struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Role     string `json:"role"`
	}
	out := make([]item, len(users))
	for i, u := range users {
		out[i] = item{u.ID, u.Username, string(u.Role)}
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}
