package identity

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"unicode"
	"unicode/utf8"
)

// Limits on [Claims].
const (
	// MaxIDLen is the longest WorkloadID, Tenant or Parent in bytes.
	MaxIDLen = 256
	// MaxAttributes is the largest number of attributes.
	MaxAttributes = 64
	// MaxAttributeKeyLen is the longest attribute key in bytes.
	MaxAttributeKeyLen = 128
	// MaxAttributeValueLen is the longest attribute value in bytes.
	MaxAttributeValueLen = 1024
	// MaxClaimsSize is the largest size of the claims as a whole, in bytes of
	// the JSON that encoding/json writes for them. It bounds what is stored
	// and decoded on every [Manager.Authenticate].
	MaxClaimsSize = 4096
)

// Claims are the trusted facts about a workload, set by whoever creates the
// enrollment. The workload cannot add to them or change them.
//
// WorkloadID is required. Every string must be valid UTF-8 without control
// characters and within the Max limits of this package; attribute keys must
// not be empty. The module does not interpret Parent or Attributes.
type Claims struct {
	// WorkloadID names the workload and stays the same across re-enrollment.
	// It is unique within a tenant, not across tenants.
	WorkloadID string `json:"workload_id"`
	// Tenant is the isolation boundary, "" in single-tenant use.
	Tenant string `json:"tenant,omitempty"`
	// Parent optionally names what started the workload. It is a fact for the
	// application's rules: revoking the parent does not revoke this workload.
	Parent string `json:"parent,omitempty"`
	// Attributes are further trusted facts, such as the project or image.
	Attributes map[string]string `json:"attributes,omitempty"`
}

// clone returns a copy that shares no memory with c.
func (c Claims) clone() Claims {
	c.Attributes = maps.Clone(c.Attributes)
	return c
}

// validate returns an error wrapping [ErrInvalidClaims] when c breaks the
// documented limits. Errors name the field, never its value.
func (c Claims) validate() error {
	if err := checkKey(c.Tenant, c.WorkloadID); err != nil {
		return err
	}
	if !validText(c.Parent, MaxIDLen) {
		return fmt.Errorf("%w: parent", ErrInvalidClaims)
	}
	if len(c.Attributes) > MaxAttributes {
		return fmt.Errorf("%w: more than %d attributes", ErrInvalidClaims, MaxAttributes)
	}
	for k, v := range c.Attributes {
		if k == "" || !validText(k, MaxAttributeKeyLen) {
			return fmt.Errorf("%w: attribute key", ErrInvalidClaims)
		}
		if !validText(v, MaxAttributeValueLen) {
			return fmt.Errorf("%w: attribute value", ErrInvalidClaims)
		}
	}
	if data, err := json.Marshal(c); err != nil || len(data) > MaxClaimsSize {
		return fmt.Errorf("%w: more than %d bytes in all", ErrInvalidClaims, MaxClaimsSize)
	}
	return nil
}

// checkKey validates the pair that names a workload.
func checkKey(tenant, workloadID string) error {
	if !validText(tenant, MaxIDLen) {
		return fmt.Errorf("%w: tenant", ErrInvalidClaims)
	}
	if workloadID == "" || !validText(workloadID, MaxIDLen) {
		return fmt.Errorf("%w: workload ID", ErrInvalidClaims)
	}
	return nil
}

// validText reports whether s is at most limit bytes of UTF-8 without control
// characters. Invalid UTF-8 is refused because a store that keeps claims as
// JSON would change it.
func validText(s string, limit int) bool {
	if len(s) > limit || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// ownerOf is the token owner of a workload's records. Escaping keeps the "/"
// between the parts unambiguous, so no two (tenant, workload) pairs share an
// owner.
func ownerOf(tenant, workloadID string) string {
	return "workload:" + url.QueryEscape(tenant) + "/" + url.QueryEscape(workloadID)
}
