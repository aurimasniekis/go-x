package identity

import (
	"fmt"
	"strings"
)

// MaxNameLen is the length in bytes of the longest string [Name.String]
// writes: three parts of [MaxIDLen] bytes that are all escaped, and the two
// separators.
const MaxNameLen = 3*(3*MaxIDLen) + 2

// Name names a workload, or one lease of it, and gives it one string form for
// everything that takes a single string, such as a policy, a gateway or an
// audit log. [Lease.Name] returns the name of a lease. The zero Name is not
// valid. A Name is a comparable value, safe to copy and to read from many
// goroutines.
//
// The string form is
//
//	tenant/workload
//	tenant/workload@lease
//
// where in each part "%" is written "%25", "/" is written "%2F" and "@" is
// written "%40", and every other byte stands for itself. The "/" is always
// there: a workload without a tenant is "/workload". So a string holds exactly
// one "/" and at most one "@", and two different valid names never have the
// same string.
//
// The parts are not normalized: names that differ only in letter case or in
// Unicode form are different. Spaces and the characters that
// [unicode.IsControl] does not report, invisible ones included, are written as
// they are: quote the string where that matters.
type Name struct {
	// Tenant is [Claims.Tenant], "" in single-tenant use.
	Tenant string
	// WorkloadID is [Claims.WorkloadID].
	WorkloadID string
	// LeaseID is [Lease.ID], or "" to name the workload rather than one lease.
	LeaseID string
}

// Name returns the name of the lease: its tenant, workload ID and lease ID.
// Set [Name.LeaseID] to "" for the name of the workload.
func (l Lease) Name() Name {
	return Name{Tenant: l.Claims.Tenant, WorkloadID: l.Claims.WorkloadID, LeaseID: l.ID}
}

// String returns the string form of n, as documented on [Name], which
// [ParseName] reads back.
//
// It returns "" when n is not valid: WorkloadID is empty, or a part is longer
// than [MaxIDLen] bytes, is not valid UTF-8 or holds a control character. The
// tenant and workload ID of [Claims] that a [Manager] accepted are valid.
func (n Name) String() string {
	if checkKey(n.Tenant, n.WorkloadID) != nil || !validText(n.LeaseID, MaxIDLen) {
		return ""
	}
	s := escapeName(n.Tenant) + "/" + escapeName(n.WorkloadID)
	if n.LeaseID != "" {
		s += "@" + escapeName(n.LeaseID)
	}
	return s
}

// ParseName reads the string form of a [Name]. It accepts exactly the strings
// that [Name.String] writes for a valid name, so a name has one spelling: for
// example "%2f", "%41" and a trailing "@" are refused.
//
// It returns an error wrapping [ErrInvalidName], which does not repeat s.
// Parsing a string proves nothing about who sent it: authenticate the workload
// with [Manager.Authenticate].
func ParseName(s string) (Name, error) {
	if len(s) > MaxNameLen {
		return Name{}, fmt.Errorf("%w: longer than %d bytes", ErrInvalidName, MaxNameLen)
	}
	tenant, rest, ok := strings.Cut(s, "/")
	if !ok {
		return Name{}, fmt.Errorf("%w: no \"/\"", ErrInvalidName)
	}
	workloadID, leaseID, _ := strings.Cut(rest, "@")
	unescape := strings.NewReplacer("%25", "%", "%2F", "/", "%40", "@")
	n := Name{
		Tenant:     unescape.Replace(tenant),
		WorkloadID: unescape.Replace(workloadID),
		LeaseID:    unescape.Replace(leaseID),
	}
	// Writing the name again is the whole check of the spelling and the parts:
	// an invalid name gives "", which holds no "/".
	if n.String() != s {
		return Name{}, fmt.Errorf("%w: not the string of a valid name", ErrInvalidName)
	}
	return n, nil
}

// escapeName escapes the separators of a name's string, and "%" first.
func escapeName(s string) string {
	s = strings.ReplaceAll(s, "%", "%25")
	s = strings.ReplaceAll(s, "/", "%2F")
	return strings.ReplaceAll(s, "@", "%40")
}
