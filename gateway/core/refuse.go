package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// refusal is a response of the gateway itself.
type refusal struct {
	status  int
	code    string
	message string
	details map[string]string
	// keepDeadline leaves the connection's read deadline as it is: what set it
	// wants the reading to end at once, or there is nothing left to read.
	keepDeadline bool
}

// refusedBodyWait is the longest a client has to finish the body of a request
// that is refused or already answered, before the request ends regardless.
const refusedBodyWait = 5 * time.Second

func refuseUnauthenticated() *refusal {
	return &refusal{status: http.StatusProxyAuthRequired, code: "unauthenticated", message: "the gateway does not know this client"}
}

func refuseShutdown() *refusal {
	return &refusal{status: http.StatusServiceUnavailable, code: "shutting_down", message: "the gateway is shutting down"}
}

func refuseFlows() *refusal {
	return &refusal{status: http.StatusTooManyRequests, code: "too_many_flows", message: "too many open connections"}
}

func refuseUndecided() *refusal {
	return &refusal{status: http.StatusServiceUnavailable, code: "decision_unavailable", message: "the request could not be decided"}
}

func refuseRequest() *refusal {
	return &refusal{status: http.StatusBadRequest, code: "bad_request", message: "not a proxy request the gateway accepts"}
}

func refuseHost() *refusal {
	return &refusal{status: http.StatusBadRequest, code: "invalid_host", message: "the host is not in a form the gateway accepts"}
}

func refusePath() *refusal {
	return &refusal{status: http.StatusBadRequest, code: "invalid_path", message: "the path is not in a form the gateway accepts"}
}

func refuseIPLiteral() *refusal {
	return &refusal{status: http.StatusForbidden, code: "ip_literal", message: "IP addresses are not accepted as hosts"}
}

func refuseMethod() *refusal {
	return &refusal{status: http.StatusForbidden, code: "method_refused", message: "the method is not accepted"}
}

func refuseUpgrade() *refusal {
	return &refusal{status: http.StatusNotImplemented, code: "upgrade_unsupported", message: "the gateway does not support protocol upgrades"}
}

func refuseUpgradeDenied() *refusal {
	// The status of every upgrade in 0.1.0.
	return &refusal{status: http.StatusNotImplemented, code: "upgrade_unsupported", message: "the policy does not permit the upgrade to WebSocket"}
}

func refuseInternal() *refusal {
	return &refusal{status: http.StatusInternalServerError, code: "internal_error", message: "the gateway failed to handle the connection"}
}

func refuseUpgradeRules() *refusal {
	return &refusal{status: http.StatusForbidden, code: "upgrade_rules", message: "an upgraded connection cannot carry a body limit"}
}

func refuseTransform() *refusal {
	return &refusal{status: http.StatusForbidden, code: "transform_refused", message: "the policy asks for a header change the gateway does not make"}
}

func refuseResponseSize() *refusal {
	return &refusal{status: http.StatusBadGateway, code: "response_too_large", message: "the response is larger than allowed"}
}

// refuseEndpointClient is not a 407: the client does not think of the gateway
// as a proxy.
func refuseEndpointClient() *refusal {
	return &refusal{status: http.StatusUnauthorized, code: "unauthenticated", message: "the gateway does not know this client"}
}

func refuseEndpoint() *refusal {
	return &refusal{status: http.StatusNotFound, code: "unknown_endpoint", message: "no such endpoint"}
}

func refuseUnknownHost() *refusal {
	return &refusal{status: http.StatusMisdirectedRequest, code: "unknown_host", message: "the gateway is not served under this host name"}
}

func refuseCrossOrigin() *refusal {
	return &refusal{status: http.StatusForbidden, code: "cross_origin", message: "a request from another origin is not accepted"}
}

func refuseNoTLS() *refusal {
	return &refusal{status: http.StatusForbidden, code: "tls_required", message: "this endpoint needs TLS"}
}

func refuseService() *refusal {
	return &refusal{status: http.StatusForbidden, code: "no_service", message: "nothing is served on this port"}
}

func refuseHello() *refusal {
	return &refusal{status: http.StatusBadRequest, code: "bad_client_hello", message: "not a TLS ClientHello the gateway accepts"}
}

func refuseNoServerName() *refusal {
	return &refusal{status: http.StatusBadRequest, code: "no_server_name", message: "the ClientHello names no server"}
}

func refuseHiddenName() *refusal {
	return &refusal{status: http.StatusForbidden, code: "encrypted_client_hello", message: "the ClientHello may hide the server name"}
}

func refuseConnectVersion() *refusal {
	return &refusal{status: http.StatusHTTPVersionNotSupported, code: "connect_needs_http1", message: "CONNECT needs HTTP/1.1"}
}

func refuseMisdirected() *refusal {
	return &refusal{status: http.StatusMisdirectedRequest, code: "misdirected", message: "the server name or port and the Host header differ"}
}

func refuseTunnelRules() *refusal {
	return &refusal{status: http.StatusForbidden, code: "tunnel_unsupported", message: "a tunnel cannot carry a credential, a limit or a header change"}
}

func refuseTunnel() *refusal {
	return &refusal{status: http.StatusForbidden, code: "tunnel_refused", message: "opaque tunnels are not permitted"}
}

func refuseNoInspection() *refusal {
	return &refusal{status: http.StatusForbidden, code: "inspection_unavailable", message: "the gateway cannot inspect this connection"}
}

func refuseCredential() *refusal {
	return &refusal{status: http.StatusForbidden, code: "credential_refused", message: "the credential could not be attached"}
}

func refuseAudit() *refusal {
	return &refusal{status: http.StatusServiceUnavailable, code: "audit_unavailable", message: "the operation could not be recorded"}
}

func refuseBodySize() *refusal {
	return &refusal{status: http.StatusRequestEntityTooLarge, code: "body_too_large", message: "the request body is too large"}
}

func refuseAddress() *refusal {
	return &refusal{status: http.StatusForbidden, code: "address_blocked", message: "the host resolves to an address the gateway does not connect to"}
}

func refuseUpstream() *refusal {
	return &refusal{status: http.StatusBadGateway, code: "upstream_error", message: "the upstream server could not be reached or verified"}
}

// causeCode names why a flow's context ended.
func causeCode(cause error) string {
	switch {
	case errors.Is(cause, errDisconnected):
		return "disconnected"
	case errors.Is(cause, errCut):
		return "cut"
	case errors.Is(cause, errRevoked):
		return "revoked"
	case errors.Is(cause, errExpired):
		return "identity_expired"
	case errors.Is(cause, errShutdown):
		return "shutting_down"
	case errors.Is(cause, errIdle):
		return "idle"
	case errors.Is(cause, context.Canceled), errors.Is(cause, context.DeadlineExceeded):
		return "client_gone"
	}
	return "canceled"
}

// lostClient names the end of a flow whose client could not be reached: the
// cut's cause, if that is why.
func lostClient(f *flow) string {
	if f.ctx.Err() != nil {
		return causeCode(context.Cause(f.ctx))
	}
	return "client_gone"
}

// refusalFor answers a flow that was cut before anything was sent to the
// client.
func refusalFor(cause error) *refusal {
	r := &refusal{status: http.StatusForbidden, code: causeCode(cause), message: "the connection was cut", keepDeadline: true}
	if errors.Is(cause, errShutdown) {
		r.status = http.StatusServiceUnavailable
	}
	return r
}

// bodyWait is refusedBodyWait, or the read header timeout if that is shorter.
func (g *Gateway) bodyWait() time.Duration {
	if g.readHeaderTimeout > 0 {
		return min(refusedBodyWait, g.readHeaderTimeout)
	}
	return refusedBodyWait
}

type refusalBody struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Details map[string]string `json:"details,omitempty"`
}

func (g *Gateway) writeRefusal(w http.ResponseWriter, ref *refusal) {
	if !ref.keepDeadline {
		// The server reads the rest of the request body before it sends the
		// answer: a client that never finishes it must not hold the
		// connection. A writer without deadlines returns an error here.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(g.bodyWait()))
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if ref.status == http.StatusProxyAuthRequired && g.challenge != "" {
		h.Set("Proxy-Authenticate", g.challenge)
	}
	w.WriteHeader(ref.status)
	// The client is gone if this fails.
	_ = json.NewEncoder(w).Encode(refusalBody{Code: ref.code, Message: ref.message, Details: ref.details})
}
