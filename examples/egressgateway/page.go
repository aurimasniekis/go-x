package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/network/egress"
	"github.com/aurimasniekis/go-x/pki/trust"
	"github.com/aurimasniekis/go-x/policy/revisions"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

//go:embed web
var web embed.FS

var errBadForm = errors.New("bad form")

// maxForm bounds what the page reads from a request.
const maxForm = 256 << 10

// pageHandler is the web page and, for followers, the policy documents.
//
// Anybody who can reach it can approve, publish and revoke: there is no login.
// It listens on loopback only, refuses other hosts' names (DNS rebinding) and
// refuses requests that another site made a browser send.
func (n *Node) pageHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { n.render(w, r, http.StatusOK, view{}) })
	// Only these two: the template beside them is not a page.
	for _, name := range []string{"/web/app.js", "/web/style.css"} {
		mux.Handle("GET "+name, http.FileServerFS(web))
	}
	mux.HandleFunc("GET /ca/{tenant}", n.serveBundle)
	n.action(mux, "POST /approve", func(ctx context.Context, r *http.Request) error { return n.decide(ctx, r, true) })
	n.action(mux, "POST /reject", func(ctx context.Context, r *http.Request) error { return n.decide(ctx, r, false) })
	n.action(mux, "POST /publish", n.publishForm)
	n.action(mux, "POST /lift", n.liftForm)
	n.action(mux, "POST /rotate", n.rotateForm)
	n.action(mux, "POST /revoke", n.revokeForm)
	n.action(mux, "POST /audit-store", n.auditStoreForm)
	n.action(mux, "POST /container/revoke", n.containerForm((*container).revoke))
	n.action(mux, "POST /container/close", n.containerForm((*container).close))
	mux.HandleFunc("POST /explain", n.explainForm)
	if n.store != nil && n.cfg.FollowerToken.Reveal() != "" {
		// Followers only ever get what the store serves them: documents, and
		// a place to report.
		mux.Handle("/revisions", revisions.Handler(n.store, n.authorizeFollower))
	}

	protected := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		if !loopbackHost(r.Host) {
			http.Error(w, "this page answers to loopback names only", http.StatusMisdirectedRequest)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxForm)
		protected.ServeHTTP(w, r)
	})
}

// loopbackHost reports whether the Host header names this machine. Without the
// check a foreign name that resolves to 127.0.0.1 is "same origin" to a
// browser.
func loopbackHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return err == nil && ip.IsLoopback()
}

func (n *Node) authorizeFollower(r *http.Request) (string, error) {
	want := "Bearer " + n.cfg.FollowerToken.Reveal()
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) != 1 {
		return "", errBadForm
	}
	// One token, one follower. Give every process its own credential and ID.
	return followerName, nil
}

// action is a state-changing form: it runs as the approver and goes back to
// the page, or shows why it did not work.
func (n *Node) action(mux *http.ServeMux, pattern string, do func(context.Context, *http.Request) error) {
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		ctx := audit.WithActor(r.Context(), audit.Actor{Kind: audit.KindUser, ID: approver})
		err := r.ParseForm()
		if err == nil {
			err = do(ctx, r)
		}
		if err != nil {
			n.render(w, r, http.StatusBadRequest, view{Problem: err.Error()})
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
}

func (n *Node) decide(ctx context.Context, r *http.Request, approve bool) error {
	if n.approvals == nil {
		return fmt.Errorf("%w: this gateway has no approvals", errBadForm)
	}
	// The version the approver saw, so that a changed request is not approved
	// unread. It is required: to the manager 0 means "any".
	version, err := strconv.ParseInt(r.PostFormValue("version"), 10, 64)
	if err != nil || version < 1 {
		return fmt.Errorf("%w: version is the number the page shows with the request", errBadForm)
	}
	_, err = n.approvals.Decide(ctx, r.PostFormValue("id"), approval.Vote{Actor: approver, Approve: approve, Version: version})
	return err
}

func (n *Node) publishForm(ctx context.Context, r *http.Request) error {
	expect, err := strconv.ParseInt(r.PostFormValue("expect"), 10, 64)
	if err != nil {
		return fmt.Errorf("%w: expect is the active revision number", errBadForm)
	}
	content := strings.ReplaceAll(r.PostFormValue("content"), "\r\n", "\n")
	_, err = n.Publish(ctx, r.PostFormValue("name"), []byte(content), expect)
	return err
}

// liftForm is apart from publishForm, so that nothing that is left out of a
// request can lift the emergency.
func (n *Node) liftForm(ctx context.Context, r *http.Request) error {
	expect, err := strconv.ParseInt(r.PostFormValue("expect"), 10, 64)
	if err != nil {
		return fmt.Errorf("%w: expect is the active revision number", errBadForm)
	}
	_, err = n.Lift(ctx, expect)
	return err
}

func (n *Node) rotateForm(ctx context.Context, r *http.Request) error {
	return n.Rotate(ctx, r.PostFormValue("tenant"), r.PostFormValue("step"))
}

func (n *Node) revokeForm(ctx context.Context, r *http.Request) error {
	id := r.PostFormValue("workload")
	for _, w := range n.workloads {
		if w.id() == id {
			// identity.WithOnRevoke disconnects what is open.
			_, err := n.identities.Revoke(ctx, w.tenant, w.name)
			return err
		}
	}
	return errUnknownWorkload
}

// containerForm does something to the container that -docker started.
func (n *Node) containerForm(do func(*container, context.Context) error) func(context.Context, *http.Request) error {
	return func(ctx context.Context, _ *http.Request) error {
		c := n.container.Load()
		if c == nil {
			return fmt.Errorf("%w: no container runs", errBadForm)
		}
		return do(c, ctx)
	}
}

func (n *Node) auditStoreForm(ctx context.Context, r *http.Request) error {
	state := r.PostFormValue("state")
	if state != "on" && state != "off" {
		return fmt.Errorf("%w: state is on or off", errBadForm)
	}
	// Record first: a switch that cannot be recorded does not happen.
	if err := n.record(ctx, "audit.store."+state, "audit_store", "audit-chain"); err != nil {
		return err
	}
	n.audit.store.off.Store(state == "off")
	return nil
}

func (n *Node) explainForm(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		n.render(w, r, http.StatusBadRequest, view{Problem: err.Error()})
		return
	}
	port, _ := strconv.Atoi(r.PostFormValue("port"))
	q := Question{
		Workload: r.PostFormValue("workload"), Action: r.PostFormValue("action"),
		Method: r.PostFormValue("method"), Scheme: "https",
		Host: r.PostFormValue("host"), Port: port, Path: r.PostFormValue("path"),
		Endpoint: r.PostFormValue("endpoint"),
	}
	explanation, err := n.Explain(r.Context(), q)
	v := view{Question: q}
	if err != nil {
		v.Problem = err.Error()
	} else {
		v.Explanation = &explanation
	}
	n.render(w, r, http.StatusOK, v)
}

func (n *Node) serveBundle(w http.ResponseWriter, r *http.Request) {
	tenant, ok := strings.CutSuffix(r.PathValue("tenant"), ".pem")
	if !ok {
		http.NotFound(w, r)
		return
	}
	trust.Handler(func(ctx context.Context) (trust.Bundle, error) { return n.bundle(ctx, tenant) }).ServeHTTP(w, r)
}

// view is everything the page shows. Every string in it may come from a
// policy, a request or an upstream: the template escapes it.
type view struct {
	Name, Proxy, Endpoint, Problem string
	Follower                       bool
	Question                       Question
	Explanation                    *egress.Explanation
	Container                      *containerView
	Documents                      []documentView
	Workloads                      []workloadView
	Approvals                      []approvalView
	Convergence                    []convergenceView
	AuditOff                       bool
	AuditPending, AuditDead        int64
	AuditLost                      uint64
	Events                         []eventView
}

// convergenceView is a report's sum with the expected gateways that it does
// not have: one that never reported is in none of its lists.
type convergenceView struct {
	revisions.Convergence
	Missing []string
	Done    bool // every expected gateway applies it, and nothing older runs
}

// expected names the gateways that should report. A follower token says that
// there is a second one.
func (n *Node) expected() []string {
	if n.cfg.FollowerToken.Reveal() == "" {
		return []string{n.name}
	}
	return []string{n.name, followerName}
}

type documentView struct {
	Name, Content, Digest, Problem string
	Number                         int64
	Sequence                       uint64
}

type workloadView struct {
	ID, Tenant, TLS, DNS string
	Active               bool
	Generations          []generationView
}

type generationView struct {
	Number      int64
	State, Root string
}

type approvalView struct {
	ID, Summary string
	Version     int64
}

type containerView struct {
	Image, Identity, State, Output string
	Closed                         bool
	Platform                       string
	Findings                       []isolation.Finding
	Waivers                        []isolation.Waiver
}

// show is what the page says about the container.
func (c *container) show(ctx context.Context) *containerView {
	output := c.logs(ctx)
	v := &containerView{
		Image: cmp.Or(c.n.cfg.image, containerImage), Identity: containerTenant + "/" + containerName + "@" + strconv.FormatInt(c.w.Generation(), 10),
		Output: output, Platform: c.report.Platform, Findings: c.report.Findings, Waivers: c.report.Waivers,
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v.Closed = c.closed
	v.State = cmp.Or(c.exit, "running")
	switch err := c.w.RevokeError(); {
	case c.closed:
		v.State = "closed: revoked and removed"
	case err != nil:
		v.State += "; revoking failed: " + err.Error()
	case c.revoked:
		v.State += "; revoked"
	}
	return v
}

type eventView struct {
	Time, Action, Outcome, Actor, Target, Reason, Details string
}

func (n *Node) render(w http.ResponseWriter, r *http.Request, status int, v view) {
	if err := n.fill(r.Context(), &v); err != nil {
		v.Problem = strings.TrimSpace(v.Problem + " " + err.Error())
	}
	t, err := template.ParseFS(web, "web/page.html")
	var page bytes.Buffer
	if err == nil {
		err = t.Execute(&page, v)
	}
	if err != nil {
		n.log.Error("render", "error", err.Error())
		http.Error(w, "cannot render the page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(page.Bytes())
}

func (n *Node) fill(ctx context.Context, v *view) error {
	v.Name, v.Proxy, v.Endpoint, v.Follower = n.name, n.proxyAddr, n.endpointURL, n.store == nil
	if c := n.container.Load(); c != nil {
		v.Container = c.show(ctx)
	}
	if v.Question.Host == "" {
		v.Question = Question{Action: egress.ActionRequest, Method: "GET", Host: hostAPI, Path: "/items"}
		if len(n.workloads) > 0 {
			v.Question.Port = int(n.workloads[0].network.tlsPort)
		}
	}
	for _, name := range []string{docAccess, docEmergency} {
		d := n.documents[name]
		dv := documentView{Name: name, Sequence: d.appliedHead().Sequence, Digest: d.appliedHead().Digest}
		if err := d.value.Status().LastError; err != nil {
			dv.Problem = err.Error()
		}
		r, head, err := d.load(ctx, revisions.Head{})
		if err != nil {
			dv.Problem = err.Error()
		}
		dv.Content, dv.Number = string(r.Content), head.Number
		v.Documents = append(v.Documents, dv)
		if n.store != nil && head.Sequence > 0 {
			c, err := n.store.Converged(ctx, name, head.Sequence)
			if err != nil {
				return err
			}
			missing := c.Missing(n.expected()...)
			v.Convergence = append(v.Convergence, convergenceView{Convergence: c, Missing: missing, Done: c.Done() && len(missing) == 0})
		}
	}
	for _, w := range n.workloads {
		_, err := n.identities.Validate(ctx, w.lease.ID)
		wv := workloadView{ID: w.id(), Tenant: w.tenant, TLS: w.network.tlsAddress, DNS: w.network.dnsAddress, Active: err == nil}
		generations, err := n.authority.Generations(ctx, w.tenant)
		if err != nil {
			return err
		}
		for i := range generations {
			g := &generations[i]
			wv.Generations = append(wv.Generations, generationView{
				Number: g.Number, State: string(g.State), Root: g.Root.Subject.CommonName,
			})
		}
		v.Workloads = append(v.Workloads, wv)
	}
	if n.approvals != nil {
		pending, err := n.approvals.List(ctx, approval.Filter{AllTenants: true, State: approval.Pending})
		if err != nil {
			return err
		}
		for i := range pending {
			p := &pending[i]
			// Summary escapes what is not printable, so that an approver is
			// not shown something else than what runs.
			summary, err := p.Summary()
			if err != nil {
				return err
			}
			v.Approvals = append(v.Approvals, approvalView{ID: p.ID, Version: p.Version, Summary: summary})
		}
	}
	return n.fillAudit(ctx, v)
}

func (n *Node) fillAudit(ctx context.Context, v *view) error {
	status, err := n.audit.buffer.Status(ctx)
	if err != nil {
		return err
	}
	v.AuditOff = n.audit.store.off.Load()
	v.AuditPending, v.AuditDead, v.AuditLost = status.Pending, status.Dead, status.Lost
	list, err := n.audit.chain.List(ctx, auditchain.ListOptions{Limit: 40})
	if err != nil {
		return err
	}
	for i := range list.Records {
		e := &list.Records[i].Event
		details, err := json.Marshal(e.Details)
		if err != nil {
			return fmt.Errorf("event details: %w", err)
		}
		v.Events = append(v.Events, eventView{
			Time: e.Time.Format(time.TimeOnly), Action: e.Action, Outcome: string(e.Outcome),
			Actor: e.Actor.ID, Target: strings.TrimSpace(e.Target.Kind + " " + e.Target.ID),
			Reason: e.Reason, Details: string(details),
		})
	}
	return nil
}
