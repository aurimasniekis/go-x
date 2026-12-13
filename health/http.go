package health

import (
	"encoding/json"
	"net/http"
)

// HTTPStatus returns the HTTP status the readiness handlers answer for s:
// 200 when ready, the [WithDegradedStatus] code (200 by default) when
// degraded, and 503 otherwise.
func (c *Checker) HTTPStatus(s Status) int {
	switch s {
	case StatusReady:
		return http.StatusOK
	case StatusDegraded:
		return c.cfg.degradedStatus
	default:
		return http.StatusServiceUnavailable
	}
}

// Liveness returns the liveness handler (/healthz, /livez): it answers 200
// with {"status":"ok"} whenever the process can serve HTTP. It runs no
// checks, so a failing dependency never makes an orchestrator restart the
// process. It answers GET and HEAD; other methods get 405.
func (c *Checker) Liveness() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, r, http.StatusOK, livenessBody{Status: "ok"})
	})
}

type livenessBody struct {
	Status string `json:"status"`
}

// Readiness returns the readiness handler (/readyz): it answers with the
// [Report] from [Checker.Evaluate] and the status from
// [Checker.HTTPStatus]. Check results carry only their public codes; the
// details are left out unless [WithDetails] is set. It answers GET and
// HEAD; other methods get 405.
func (c *Checker) Readiness() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed(w, r) {
			return
		}
		rep := c.Evaluate(r.Context())
		if !c.cfg.details {
			for i := range rep.Checks {
				rep.Checks[i].Detail = ""
			}
		}
		writeJSON(w, r, c.HTTPStatus(rep.Status), rep)
	})
}

// Details returns a handler like [Checker.Readiness] that always includes
// error details. Details may name paths, hosts and addresses: mount it
// behind authentication.
func (c *Checker) Details() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed(w, r) {
			return
		}
		rep := c.Evaluate(r.Context())
		writeJSON(w, r, c.HTTPStatus(rep.Status), rep)
	})
}

func allowed(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	return false
}

func writeJSON(w http.ResponseWriter, r *http.Request, code int, v any) {
	if !allowed(w, r) {
		return
	}
	body, err := json.Marshal(v)
	if err != nil { // unreachable: reports are plain data
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(append(body, '\n'))
}
