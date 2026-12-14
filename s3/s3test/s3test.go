package s3test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"encoding/xml"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// SecretKey is the secret access key every Server verifies signatures
	// against.
	SecretKey = "s3test-secret-key" //nolint:gosec // fixed key of a test fake

	// Domain is the host name [Server.VirtualURL] uses. Requests for
	// <bucket>.Domain are served in the virtual-hosted style.
	Domain = "s3.test"

	// certName is a name in the httptest certificate.
	certName = "example.com"

	unsigned = "UNSIGNED-PAYLOAD"
)

// ModTime returns the modification time given to objects created by PUT or
// [Server.SetObject]: 2024-01-02T03:04:05Z. Change it per object with
// [Server.SetModTime].
func ModTime() time.Time { return time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC) }

// Server is an in-memory fake S3 service over TLS. It serves PUT, GET (whole
// or one "bytes=N-" / "bytes=N-M" range), HEAD, DELETE and ListObjectsV2
// (prefix, delimiter, max-keys, continuation tokens), in both the path-style
// (<url>/<bucket>/<key>) and virtual-hosted (<bucket>.[Domain]/<key>)
// addressing.
//
// Every request must carry a valid AWS Signature Version 4 for the access key
// given to [New] and [SecretKey]; a PUT body must match its
// x-amz-content-sha256 unless that is UNSIGNED-PAYLOAD. Buckets exist as soon
// as an object is stored in them.
//
// A Server is safe for concurrent use.
type Server struct {
	srv       *httptest.Server
	accessKey string

	mu       sync.Mutex
	objects  map[string]*object // "bucket/key"
	fail     func(*http.Request) int
	pageSize int
	now      func() time.Time
	requests int
	ranges   int
}

type object struct {
	data []byte
	mod  time.Time
}

// New starts a TLS server that accepts requests signed for accessKey and
// stops it when tb finishes.
func New(tb testing.TB, accessKey string) *Server {
	tb.Helper()
	s := &Server{accessKey: accessKey, objects: map[string]*object{}, pageSize: 1000}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(s.handle))
	tb.Cleanup(s.srv.Close)
	return s
}

// URL returns the endpoint for path-style addressing, an https URL on a
// loopback address. A client using it needs a policy that allows private
// addresses and [Server.CAPEM].
func (s *Server) URL() string { return s.srv.URL }

// VirtualURL returns an endpoint whose buckets are addressed as
// <bucket>.[Domain]. The name does not resolve: use it with
// [Server.HTTPClient].
func (s *Server) VirtualURL() string {
	_, port, _ := net.SplitHostPort(s.srv.Listener.Addr().String())
	return "https://" + net.JoinHostPort(Domain, port)
}

// CAPEM returns the server's certificate as a PEM bundle, for
// [github.com/aurimasniekis/go-x/s3.Config].CABundlePEM.
func (s *Server) CAPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.srv.Certificate().Raw})
}

// AccessKey returns the access key requests must be signed with.
func (s *Server) AccessKey() string { return s.accessKey }

// HTTPClient returns a client that trusts the server's certificate and
// connects to the server whatever host name the URL carries, which makes
// [Server.VirtualURL] reachable. Pass it to s3.WithHTTPClient. It follows
// no policy; it is for tests only.
func (s *Server) HTTPClient() *http.Client {
	tr, _ := s.srv.Client().Transport.(*http.Transport)
	tr = tr.Clone()
	addr := s.srv.Listener.Addr().String()
	var d net.Dialer
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return d.DialContext(ctx, network, addr)
	}
	tr.TLSClientConfig.ServerName = certName
	return &http.Client{Transport: tr}
}

// SetObject stores or replaces an object, modified at [ModTime].
func (s *Server) SetObject(bucket, key string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[bucket+"/"+key] = &object{data: append([]byte(nil), data...), mod: ModTime()}
}

// SetModTime changes an existing object's modification time. It does
// nothing for a missing object.
func (s *Server) SetModTime(bucket, key string, t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o := s.objects[bucket+"/"+key]; o != nil {
		o.mod = t.UTC()
	}
}

// Object returns a copy of a stored object's content.
func (s *Server) Object(bucket, key string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[bucket+"/"+key]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), o.data...), true
}

// Keys returns the keys stored in bucket, sorted.
func (s *Server) Keys(bucket string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keysLocked(bucket)
}

func (s *Server) keysLocked(bucket string) []string {
	var out []string
	for k := range s.objects {
		if b, key, ok := strings.Cut(k, "/"); ok && b == bucket {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// Fail sets a function consulted for every request before anything else. A
// non-zero result is answered as that HTTP status: 3xx statuses redirect to
// https://other.invalid/ (to test that redirects are refused), others carry
// an InternalError document. Nil removes it.
func (s *Server) Fail(fn func(r *http.Request) int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = fn
}

// PageSize sets the largest number of entries per listing page (default
// 1000), to exercise continuation tokens. Values below 1 mean 1000.
func (s *Server) PageSize(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n < 1 {
		n = 1000
	}
	s.pageSize = n
}

// MaxSkew is the clock difference the server tolerates once [Server.SetClock]
// enables the check, as real S3 does (RequestTimeTooSkewed beyond it).
const MaxSkew = 15 * time.Minute

// SetClock makes the server compare each request's X-Amz-Date, which must
// also match the credential scope day, with now and refuse it with
// SignatureDoesNotMatch beyond [MaxSkew]. Nil (the default) turns the check
// off.
func (s *Server) SetClock(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

// Requests returns the number of requests received, failed ones included.
func (s *Server) Requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// Ranges returns the number of GET requests that carried a Range header.
func (s *Server) Ranges() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ranges
}

type s3err struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string   `xml:"Code"`
	Message   string   `xml:"Message"`
	RequestID string   `xml:"RequestId"`
}

func (s *Server) writeErr(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	id := w.Header().Get("X-Amz-Request-Id")
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	_ = xml.NewEncoder(w).Encode(s3err{Code: code, Message: msg, RequestID: id})
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests++
	id := s.requests
	fail, pageSize := s.fail, s.pageSize
	s.mu.Unlock()
	w.Header().Set("X-Amz-Request-Id", "s3test-"+strconv.Itoa(id))

	if fail != nil {
		if st := fail(r); st != 0 {
			if st >= 300 && st < 400 {
				w.Header().Set("Location", "https://other.invalid/")
				w.WriteHeader(st)
				return
			}
			s.writeErr(w, r, st, "InternalError", "injected failure")
			return
		}
	}
	payload, ok := s.verify(r)
	if !ok {
		s.writeErr(w, r, http.StatusForbidden, "SignatureDoesNotMatch", "the request signature does not match")
		return
	}

	bucket, key := route(r)
	if bucket == "" {
		s.writeErr(w, r, http.StatusBadRequest, "InvalidBucketName", "no bucket")
		return
	}
	full := bucket + "/" + key
	switch {
	case r.Method == http.MethodGet && key == "" && r.URL.Query().Get("list-type") == "2":
		s.list(w, r, bucket, pageSize)
	case r.Method == http.MethodPut && key != "":
		s.put(w, r, full, payload)
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && key != "":
		s.get(w, r, full)
	case r.Method == http.MethodDelete && key != "":
		s.mu.Lock()
		delete(s.objects, full)
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		s.writeErr(w, r, http.StatusMethodNotAllowed, "MethodNotAllowed", r.Method)
	}
}

// route extracts the bucket and key from either addressing style.
func route(r *http.Request) (bucket, key string) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if b, ok := strings.CutSuffix(host, "."+Domain); ok {
		return b, strings.TrimPrefix(r.URL.Path, "/")
	}
	bucket, key, _ = strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	return bucket, key
}

func (s *Server) put(w http.ResponseWriter, r *http.Request, full, payload string) {
	body := make([]byte, 0, max(r.ContentLength, 0))
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil {
			break
		}
	}
	if int64(len(body)) != r.ContentLength {
		s.writeErr(w, r, http.StatusBadRequest, "IncompleteBody", "body shorter than Content-Length")
		return
	}
	if payload != unsigned {
		sum := sha256.Sum256(body)
		if payload != hex.EncodeToString(sum[:]) {
			s.writeErr(w, r, http.StatusBadRequest, "XAmzContentSHA256Mismatch", "payload hash mismatch")
			return
		}
	}
	s.mu.Lock()
	s.objects[full] = &object{data: body, mod: ModTime()}
	s.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (s *Server) get(w http.ResponseWriter, r *http.Request, full string) {
	s.mu.Lock()
	o := s.objects[full]
	rg := r.Header.Get("Range")
	if rg != "" && r.Method == http.MethodGet {
		s.ranges++
	}
	s.mu.Unlock()
	if o == nil {
		s.writeErr(w, r, http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
		return
	}
	w.Header().Set("Last-Modified", o.mod.Format(http.TimeFormat))
	if rg != "" && r.Method == http.MethodGet {
		start, end, ok := parseRange(rg, int64(len(o.data)))
		if !ok {
			s.writeErr(w, r, http.StatusRequestedRangeNotSatisfiable, "InvalidRange", "The requested range is not satisfiable")
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(o.data)))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(o.data[start : end+1])
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(o.data)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(o.data)
	}
}

// parseRange accepts one "bytes=N-" or "bytes=N-M" range within an object of
// size n.
func parseRange(h string, n int64) (start, end int64, ok bool) {
	spec, found := strings.CutPrefix(h, "bytes=")
	if !found || strings.Contains(spec, ",") {
		return 0, 0, false
	}
	a, b, found := strings.Cut(spec, "-")
	if !found {
		return 0, 0, false
	}
	start, err := strconv.ParseInt(a, 10, 64)
	if err != nil || start < 0 || start >= n {
		return 0, 0, false
	}
	end = n - 1
	if b != "" {
		e, err := strconv.ParseInt(b, 10, 64)
		if err != nil || e < start {
			return 0, 0, false
		}
		end = min(e, n-1)
	}
	return start, end, true
}

type listContent struct {
	Key          string `xml:"Key"`
	Size         int    `xml:"Size"`
	LastModified string `xml:"LastModified"`
}

type listResult struct {
	XMLName        xml.Name      `xml:"ListBucketResult"`
	Contents       []listContent `xml:"Contents"`
	CommonPrefixes []struct {
		Prefix string `xml:"Prefix"`
	} `xml:"CommonPrefixes"`
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken,omitempty"`
}

func (s *Server) list(w http.ResponseWriter, r *http.Request, bucket string, pageSize int) {
	q := r.URL.Query()
	prefix, delim, after := q.Get("prefix"), q.Get("delimiter"), q.Get("continuation-token")
	if mk, err := strconv.Atoi(q.Get("max-keys")); err == nil && mk > 0 {
		pageSize = min(pageSize, mk)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	type entry struct {
		name   string
		prefix bool
	}
	var entries []entry
	seen := map[string]bool{}
	for _, k := range s.keysLocked(bucket) {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		if delim != "" {
			if i := strings.Index(k[len(prefix):], delim); i >= 0 {
				cp := k[:len(prefix)+i+len(delim)]
				if !seen[cp] {
					seen[cp] = true
					entries = append(entries, entry{cp, true})
				}
				continue
			}
		}
		entries = append(entries, entry{k, false})
	}
	var res listResult
	n := 0
	for _, e := range entries {
		if after != "" && e.name <= after {
			continue
		}
		if n == pageSize {
			res.IsTruncated = true
			break
		}
		n++
		res.NextContinuationToken = e.name
		if e.prefix {
			res.CommonPrefixes = append(res.CommonPrefixes, struct {
				Prefix string `xml:"Prefix"`
			}{e.name})
			continue
		}
		o := s.objects[bucket+"/"+e.name]
		res.Contents = append(res.Contents, listContent{Key: e.name, Size: len(o.data), LastModified: o.mod.Format(time.RFC3339)})
	}
	if !res.IsTruncated {
		res.NextContinuationToken = ""
	}
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(res)
}

// verify checks the request's SigV4 Authorization header and returns the
// declared payload hash.
func (s *Server) verify(r *http.Request) (payload string, ok bool) {
	s.mu.Lock()
	now := s.now
	s.mu.Unlock()
	auth, found := strings.CutPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ")
	if !found {
		return "", false
	}
	fields := map[string]string{}
	for part := range strings.SplitSeq(auth, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		fields[k] = v
	}
	scope := strings.Split(fields["Credential"], "/")
	if len(scope) != 5 || scope[0] != s.accessKey || scope[3] != "s3" || scope[4] != "aws4_request" {
		return "", false
	}
	date := r.Header.Get("X-Amz-Date")
	payload = r.Header.Get("X-Amz-Content-Sha256")
	if date == "" || payload == "" || !strings.HasPrefix(date, scope[1]) {
		return "", false
	}

	names := strings.Split(fields["SignedHeaders"], ";")
	for _, need := range []string{"host", "x-amz-date", "x-amz-content-sha256"} {
		if !slices.Contains(names, need) {
			return "", false
		}
	}
	if now != nil {
		t, err := time.Parse("20060102T150405Z", date)
		if err != nil || t.Format("20060102") != scope[1] {
			return "", false
		}
		if d := now().Sub(t); d > MaxSkew || d < -MaxSkew {
			return "", false
		}
	}
	var hdrs strings.Builder
	for _, n := range names {
		v := r.Header.Get(n)
		if n == "host" {
			v = r.Host
		}
		hdrs.WriteString(n + ":" + strings.Join(strings.Fields(v), " ") + "\n")
	}
	canon := strings.Join([]string{
		r.Method, encode(r.URL.Path, true), canonQuery(r.URL.Query()),
		hdrs.String(), fields["SignedHeaders"], payload,
	}, "\n")
	sum := sha256.Sum256([]byte(canon))
	toSign := "AWS4-HMAC-SHA256\n" + date + "\n" + strings.Join(scope[1:], "/") + "\n" + hex.EncodeToString(sum[:])
	k := hmacSum([]byte("AWS4"+SecretKey), scope[1])
	k = hmacSum(k, scope[2])
	k = hmacSum(k, "s3")
	k = hmacSum(k, "aws4_request")
	return payload, hex.EncodeToString(hmacSum(k, toSign)) == fields["Signature"]
}

func canonQuery(q url.Values) string {
	type pair struct{ k, v string }
	var pairs []pair
	for k, vs := range q {
		for _, v := range vs {
			pairs = append(pairs, pair{encode(k, false), encode(v, false)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = p.k + "=" + p.v
	}
	return strings.Join(parts, "&")
}

func encode(s string, keepSlash bool) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' || c == '/' && keepSlash {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}
