package main

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/network/egress"
)

// connectAnswer asks the proxy for a connection to host, on the port of the
// workload's services, and returns the status and everything it was answered.
func connectAnswer(t *testing.T, n *Node, w *workload, host string) (int, string) {
	t.Helper()
	address := net.JoinHostPort(host, strconv.Itoa(int(w.network.tlsPort)))
	var d net.Dialer
	conn, err := d.DialContext(timeout(t), "tcp", n.proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	credentials := base64.StdEncoding.EncodeToString([]byte(w.name + ":" + w.token))
	if _, err := fmt.Fprintf(conn, "CONNECT %[1]s HTTP/1.1\r\nHost: %[1]s\r\nProxy-Authorization: Basic %[2]s\r\n\r\n", address, credentials); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	// A tunnel that was opened has no body to read.
	answer, err := httputil.DumpResponse(resp, resp.StatusCode != http.StatusOK)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(answer)
}

// lookup sends one query for an address to the workload's DNS server, and
// returns the whole answer and the number of addresses in it.
func lookup(t *testing.T, w *workload, name string) (answer string, addresses int) {
	t.Helper()
	// ID 1, recursion desired, one question: the name, type A, class IN.
	query := []byte{0, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	for label := range strings.SplitSeq(name, ".") {
		query = append(append(query, byte(len(label))), label...)
	}
	query = append(query, 0, 0, 1, 0, 1)
	var d net.Dialer
	conn, err := d.DialContext(timeout(t), "udp", w.network.dnsAddress)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(query); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 1500)
	size, err := conn.Read(reply)
	if err != nil || size < 12 {
		t.Fatalf("answer of %d bytes: %v", size, err)
	}
	return string(reply[:size]), int(binary.BigEndian.Uint16(reply[6:]))
}

// secretRules is the first access document with one more rule, under a policy
// and a rule name that no workload may learn.
func secretRules(rule string) string {
	return strings.Replace(string(firstAccess), "id: access", "id: keep-secret-policy", 1) +
		"  - id: keep-secret-rule\n" + rule
}

func TestLookupIsExplainedToTheOperatorOnly(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	const name = "blocked.example.com"
	publish(t, n, docAccess, secretRules(`    when: destination.host == "blocked.example.com"
    result: {effect: allow, obligations: [{type: credential.use, parameters: {reference: api/token}}]}
`))
	if answer, addresses := lookup(t, w, name); addresses != 0 || strings.Contains(answer, "keep-secret") {
		t.Errorf("the workload got %d addresses: %q", addresses, answer)
	}
	// The same query gets an address for a name that a rule lists.
	if _, addresses := lookup(t, w, hostAPI); addresses != 1 {
		t.Fatalf("%s: %d addresses", hostAPI, addresses)
	}
	e, err := n.Explain(t.Context(), Question{Workload: w.id(), Action: egress.ActionResolve, Host: name})
	if err != nil || e.Resolution.Allow || e.Blocker == nil || e.Blocker.Rule != "keep-secret-rule" {
		t.Fatalf("explained as %+v, blocker %+v, %v", e.Resolution, e.Blocker, err)
	}
	_, page := onPage(t, n, "/explain", url.Values{"workload": {w.id()}, "action": {egress.ActionResolve}, "host": {name}})
	for _, want := range []string{"<strong>not answered</strong>", "Blocked by:", "keep-secret-rule", "keep-secret-policy", "credential.use"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not say %q", want)
		}
	}
	// A name that a rule lists is answered, and nothing blocks it.
	_, page = onPage(t, n, "/explain", url.Values{"workload": {w.id()}, "action": {egress.ActionResolve}, "host": {hostAPI}})
	if !strings.Contains(page, "<strong>answered</strong>") || strings.Contains(page, "Blocked by:") {
		t.Errorf("the page for an answered name:\n%s", page)
	}
}

func TestConflictingRulesAreExplainedToTheOperatorOnly(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	// The guard layer demands inspection of this host, and the rule a tunnel.
	publish(t, n, docAccess, secretRules(`    when: destination.host == "api.example.com"
    result: {effect: allow, obligations: [{type: tls.mode, parameters: {mode: passthrough}}]}
`))
	status, answer := connectAnswer(t, n, w, hostAPI)
	if status == http.StatusOK {
		// Inspected connections are accepted first and refused by request.
		_, answer = call(t, proxyClient(t, n, w, trusting(t, n, w.tenant)), http.MethodGet, serviceURL(w, hostAPI, "/items"), "")
		if refused(t, answer).Code == "" {
			t.Fatalf("the request was not refused: %s", answer)
		}
	}
	if strings.Contains(answer, "keep-secret") || strings.Contains(answer, "passthrough") {
		t.Errorf("the client got:\n%s", answer)
	}
	for _, action := range []string{egress.ActionConnect, egress.ActionRequest, egress.ActionResolve} {
		_, page := onPage(t, n, "/explain", url.Values{
			"workload": {w.id()}, "action": {action}, "method": {"GET"}, "host": {hostAPI},
			"port": {itoa(int64(w.network.tlsPort))}, "path": {"/items"},
		})
		for _, want := range []string{"Conflict: the rules demand both inspection and passthrough", "keep-secret-rule"} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: the page does not say %q", action, want)
			}
		}
	}
}

// What cannot be written as the gateway would write it is not asked about.
func TestExplainRefusesWhatItCannotAsk(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	good := Question{Workload: w.id(), Action: egress.ActionRequest, Method: "GET", Scheme: "https", Host: hostAPI, Port: 443, Path: "/items"}
	for name, change := range map[string]func(*Question){
		"a path in the host":      func(q *Question) { q.Host += "/admin" },
		"a query in the host":     func(q *Question) { q.Host += "?x" },
		"a port in the host":      func(q *Question) { q.Host += ":8443" },
		"digits before the path":  func(q *Question) { q.Path = "0/items" },
		"a path with a dot":       func(q *Question) { q.Path = "/items/../admin" },
		"a method with a space":   func(q *Question) { q.Method = "GET /" },
		"no host":                 func(q *Question) { q.Host = "" },
		"a port out of range":     func(q *Question) { q.Port = 70000 },
		"an unknown action":       func(q *Question) { q.Action = "file.read" },
		"a connection to nowhere": func(q *Question) { q.Action, q.Host = egress.ActionConnect, "" },
	} {
		q := good
		change(&q)
		if e, err := n.Explain(t.Context(), q); err == nil {
			t.Errorf("%s: explained as %+v", name, e.Verdict)
		}
	}
}
