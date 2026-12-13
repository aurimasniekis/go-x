package oidc

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/go-jose/go-jose/v4"
)

const maxIDTokenBytes = 64 << 10

func joseAlgs(algs []string) []jose.SignatureAlgorithm {
	out := make([]jose.SignatureAlgorithm, len(algs))
	for i, a := range algs {
		out[i] = jose.SignatureAlgorithm(a)
	}
	return out
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrTokenValidation, fmt.Sprintf(format, args...))
}

// parseToken verifies the signature of raw and returns the signing
// algorithm and the decoded payload.
func (c *Client) parseToken(keysFor func(kid string) ([]jose.JSONWebKey, error), raw string) (string, map[string]any, error) {
	if len(raw) == 0 || len(raw) > maxIDTokenBytes {
		return "", nil, invalid("token size")
	}
	jws, err := jose.ParseSignedCompact(raw, joseAlgs(c.cfg.algs))
	if err != nil {
		return "", nil, invalid("malformed token or algorithm not allowed")
	}
	if len(jws.Signatures) != 1 {
		return "", nil, invalid("expected exactly one signature")
	}
	hdr := jws.Signatures[0].Header
	keys, err := keysFor(hdr.KeyID)
	if err != nil {
		return "", nil, err
	}
	var payload []byte
	for i := range keys {
		if keys[i].Algorithm != "" && keys[i].Algorithm != hdr.Algorithm {
			continue
		}
		if p, err := jws.Verify(keys[i].Key); err == nil {
			payload = p
			break
		}
	}
	if payload == nil {
		return "", nil, invalid("bad signature")
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return "", nil, invalid("payload is not a json object")
	}
	return hdr.Algorithm, m, nil
}

// checkClaims applies the OpenID Connect Core validation rules to m.
func (c *Client) checkClaims(m map[string]any, p Provider, fs FlowState, alg, accessToken string) error {
	now, skew := c.now(), c.cfg.skew
	if iss, _ := m["iss"].(string); iss != p.Issuer {
		return invalid("issuer")
	}
	if sub, _ := m["sub"].(string); sub == "" {
		return invalid("missing subject")
	}
	auds := stringList(m["aud"])
	found := false
	for _, a := range auds {
		if a == p.ClientID {
			found = true
		}
	}
	if !found {
		return invalid("audience")
	}
	if azp, present := m["azp"]; present {
		if s, _ := azp.(string); s != p.ClientID {
			return invalid("authorized party")
		}
	} else if len(auds) > 1 {
		return invalid("missing authorized party")
	}
	exp, ok := timeClaim(m, "exp")
	if !ok {
		return invalid("missing expiry")
	}
	if now.After(exp.Add(skew)) {
		return invalid("expired")
	}
	iat, ok := timeClaim(m, "iat")
	if !ok {
		return invalid("missing issue time")
	}
	if iat.After(now.Add(skew)) {
		return invalid("issued in the future")
	}
	if _, present := m["nbf"]; present {
		nbf, ok := timeClaim(m, "nbf")
		if !ok {
			return invalid("bad not-before")
		}
		if nbf.After(now.Add(skew)) {
			return invalid("not yet valid")
		}
	}
	nonce, _ := m["nonce"].(string)
	if nonce == "" || subtle.ConstantTimeCompare(c.digest("nonce", []byte(nonce)), fs.NonceDigest) != 1 {
		return invalid("nonce")
	}
	if h, present := m["at_hash"]; present {
		if s, _ := h.(string); !atHashMatches(alg, accessToken, s) {
			return invalid("at_hash")
		}
	}
	return nil
}

// atHashMatches checks the at_hash claim: the left half of the hash of the
// access token, base64url encoded (OpenID Connect Core 3.1.3.6).
func atHashMatches(alg, accessToken, claim string) bool {
	if accessToken == "" || claim == "" {
		return false
	}
	var sum []byte
	if alg == "EdDSA" {
		s := sha512.Sum512([]byte(accessToken))
		sum = s[:]
	} else {
		s := sha256.Sum256([]byte(accessToken))
		sum = s[:]
	}
	want := base64.RawURLEncoding.EncodeToString(sum[:len(sum)/2])
	return subtle.ConstantTimeCompare([]byte(want), []byte(claim)) == 1
}

// checkStepUp enforces what the authorization request asked for: an acr
// among [Provider.ACRValues] on every flow that has any, and a fresh
// auth_time on re-authentication flows.
func (c *Client) checkStepUp(cl Claims, p Provider, fs FlowState) error {
	if len(p.ACRValues) > 0 && !slices.Contains(p.ACRValues, cl.ACR) {
		return fmt.Errorf("%w: acr not among the requested values", ErrStepUpFailed)
	}
	if !fs.Reauth {
		return nil
	}
	if cl.AuthTime.IsZero() {
		return fmt.Errorf("%w: no auth_time", ErrStepUpFailed)
	}
	if cl.AuthTime.Before(fs.StartedAt.Add(-c.cfg.skew)) {
		return fmt.Errorf("%w: authentication predates the request", ErrStepUpFailed)
	}
	return nil
}
