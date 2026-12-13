package whatsapp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/useopendesk/opendesk/internal/helpdesk/hdtest"
	"github.com/useopendesk/opendesk/internal/jobs"
	"github.com/useopendesk/opendesk/internal/whatsapp"
)

// ---- pure functions (SYNTHETIC_PROVIDER: no provider involved) ----

func TestTefwayStateMapping(t *testing.T) {
	cases := []struct {
		connected, loggedIn bool
		jid                 string
		qr                  bool
		state, reason       string
	}{
		{true, true, "5511@s.whatsapp.net", false, whatsapp.StateConnected, ""},
		{true, false, "", true, whatsapp.StateAwaitingQR, ""},
		{true, false, "", false, whatsapp.StateStarting, "connected_not_paired"},
		// The provider cannot tell reconnecting from dropped: unknown with the raw reason.
		{false, true, "5511@s.whatsapp.net", false, whatsapp.StateUnknown, "paired_not_connected"},
		{false, false, "5511@s.whatsapp.net", false, whatsapp.StateDisconnected, "no_active_client"},
		{false, false, "", false, whatsapp.StateStopped, "no_session_client"},
	}
	for _, c := range cases {
		st, reason := whatsapp.MapSessionStatus(c.connected, c.loggedIn, c.jid, c.qr)
		if st != c.state || reason != c.reason {
			t.Errorf("%+v -> %s/%s", c, st, reason)
		}
	}
	// Only the provider's LoggedOut event is a revocation; nothing reports reconnecting.
	for ev, want := range map[string]string{"LoggedOut": whatsapp.StateRevoked, "Connected": whatsapp.StateConnected, "Disconnected": whatsapp.StateDisconnected, "TemporaryBan": whatsapp.StateFailed, "Message": ""} {
		if got, _ := whatsapp.SessionEventState(ev); got != want {
			t.Errorf("%s -> %q want %q", ev, got, want)
		}
	}
}

func TestTefwayJIDNormalizationNeverFusesIdentities(t *testing.T) {
	cases := map[string]struct {
		out  string
		kind int
	}{
		"5511999990001@s.whatsapp.net":    {"5511999990001", 0},
		"5511999990001:12@s.whatsapp.net": {"5511999990001", 0}, // device suffix: same account
		"5511999990001@c.us":              {"5511999990001", 0},
		"123456789012345@lid":             {"123456789012345@lid", 1}, // a LID stays a LID
		"551199990001@s.whatsapp.net":     {"551199990001", 0},        // no ninth digit: its own identifier
		"120363@g.us":                     {"120363@g.us", 2},
	}
	for in, want := range cases {
		if out, kind := whatsapp.NormalizeJID(in); out != want.out || kind != want.kind {
			t.Errorf("%s -> %s/%d want %s/%d", in, out, kind, want.out, want.kind)
		}
	}
	a, _ := whatsapp.NormalizeJID("5511999990001@s.whatsapp.net")
	b, _ := whatsapp.NormalizeJID("551199990001@s.whatsapp.net")
	if a == b {
		t.Fatal("numbers with and without the ninth digit were merged")
	}
}

func TestTefwaySignatureAndClientIDs(t *testing.T) {
	body := []byte(`{"type":"Message"}`)
	if !whatsapp.VerifyTefwaySig(body, tfSign(body, "s3cret"), "s3cret") {
		t.Fatal("valid signature refused")
	}
	for name, sig := range map[string]string{"empty": "", "wrong key": tfSign(body, "other"), "not hex": "zz", "prefix": "sha256=" + tfSign(body, "s3cret"), "other body": tfSign([]byte("x"), "s3cret")} {
		if whatsapp.VerifyTefwaySig(body, sig, "s3cret") {
			t.Errorf("%s accepted", name)
		}
	}
	if whatsapp.VerifyTefwaySig(body, tfSign(body, ""), "") {
		t.Fatal("an empty secret verified a signature")
	}
	id := uuid.New()
	got, ok := whatsapp.MessageFromClientID(whatsapp.TefwayClientID(id))
	if !ok || got != id {
		t.Fatalf("client id round trip: %v %v", got, ok)
	}
	if _, ok := whatsapp.MessageFromClientID("3EB0ABCDEF"); ok {
		t.Fatal("a provider-generated id was taken for ours")
	}
}

func TestTefwayClientEndpointIsConstrained(t *testing.T) {
	for _, bad := range []string{"", "ftp://x", "https://user:pw@provider.example", "https://provider.example/path", "https://provider.example?x=1",
		"http://provider.example", "http://8.8.8.8", "https://", "javascript:alert(1)"} {
		if _, err := whatsapp.NewTestTefwayClient(bad, "adm"); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, ok := range []string{"https://provider.example", "http://127.0.0.1:8080", "http://tefway-whatsapp:8080", "http://10.1.2.3:8080", "http://localhost:9"} {
		if _, err := whatsapp.NewTestTefwayClient(ok, "adm"); err != nil {
			t.Errorf("refused %q: %v", ok, err)
		}
	}
	if _, err := whatsapp.NewTestTefwayClient("https://provider.example", ""); err == nil {
		t.Fatal("accepted an empty administrator credential")
	}
}

// ---- client behavior against the fake (SYNTHETIC_PROVIDER) ----

func TestTefwayClientHeadersRedirectsAndBounds(t *testing.T) {
	f := newFakeTefway()
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	cl, _ := whatsapp.NewTestTefwayClient(srv.URL, adminTok)
	ctx := context.Background()
	id, err := cl.CreateSession(ctx, "n", "tok-1", "https://api.example/hook", strings.Repeat("k", 40))
	if err != nil || id == "" {
		t.Fatalf("create: %v", err)
	}
	if _, err := cl.Status(ctx, "tok-1"); err != nil {
		t.Fatal(err)
	}
	if f.queryTok != 0 {
		t.Fatalf("a credential rode in a URL query %d times", f.queryTok)
	}
	// A wrong session token is a typed refusal.
	if _, err := cl.Status(ctx, "nope"); !whatsapp.IsProviderKind(err, whatsapp.ProviderUnauthorized) {
		t.Fatalf("wrong token: %v", err)
	}
	// A redirect is never followed: the credential must not travel to another host.
	var hits int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { atomic.AddInt32(&hits, 1) }))
	defer other.Close()
	f.redirect = other.URL
	if _, err := cl.Status(ctx, "tok-1"); err == nil || atomic.LoadInt32(&hits) != 0 {
		t.Fatalf("redirect followed (%d hits) or accepted: %v", hits, err)
	}
	f.redirect = ""
	// The error never carries the URL or a token.
	_, err = cl.Status(ctx, "nope")
	if strings.Contains(err.Error(), srv.URL) || strings.Contains(err.Error(), "nope") {
		t.Fatalf("error leaks: %v", err)
	}
	// An oversized answer is refused, not buffered.
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"code":200,"success":true,"data":{"x":"`))
		w.Write(bytes.Repeat([]byte("a"), 3<<20))
		w.Write([]byte(`"}}`))
	}))
	defer big.Close()
	bc, _ := whatsapp.NewTestTefwayClient(big.URL, adminTok)
	if _, err := bc.Status(ctx, "t"); !whatsapp.IsProviderKind(err, whatsapp.ProviderUnknown) {
		t.Fatalf("oversized answer: %v", err)
	}
	// Nothing listening: the request provably never left.
	dead := httptest.NewServer(http.NotFoundHandler())
	addr := dead.URL
	dead.Close()
	dc, _ := whatsapp.NewTestTefwayClient(addr, adminTok)
	if _, err := dc.SendText(ctx, "t", "1", "hi", "OD1"); !whatsapp.IsProviderKind(err, whatsapp.ProviderUnavailable) {
		t.Fatalf("unreachable: %v", err)
	}
	// Context cancellation is honored and is not a "never sent" proof.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := cl.Status(cctx, "tok-1"); err == nil {
		t.Fatal("canceled context ignored")
	}
}

// ---- provider selection, authorization and isolation ----

func TestTefwayProviderSelectionAndConfiguration(t *testing.T) {
	h := newTfHarness(t)
	var p whatsapp.ProvidersView
	h.e.Do("GET", "/v1/whatsapp/providers", h.ws.Admin.As(h.ws), nil).Want(t, 200).JSON(t, &p)
	if !p.Meta || !p.Tefway {
		t.Fatalf("providers %+v", p)
	}
	if h.conn.Provider != "tefway" || h.conn.SessionState != "stopped" || h.conn.Capabilities == nil || !h.conn.Capabilities.Media || !h.conn.Capabilities.Groups || h.conn.Capabilities.Templates || !h.conn.Capabilities.EchoesCorrelation {
		t.Fatalf("connection %+v", h.conn)
	}
	if h.conn.WebhookURL != "" || h.conn.PhoneNumberID != "" {
		t.Fatalf("a QR connection exposes Meta or webhook fields: %+v", h.conn)
	}
	// The provider got the instance credential in a header only, and a signing secret.
	if h.f.badAuth != 0 || len(h.sess.secret) < 32 || !strings.HasSuffix(h.sess.webhook, "/v1/whatsapp/tefway/hooks/"+h.conn.ID.String()) {
		t.Fatalf("provider setup: badAuth=%d secret=%d webhook=%s", h.f.badAuth, len(h.sess.secret), h.sess.webhook)
	}
	// Credentials are sealed: neither the token nor the secret is readable in the row.
	var raw []byte
	h.e.Scalar(`SELECT credentials_enc FROM whatsapp_connections WHERE id = $1`, &raw, h.conn.ID)
	if bytes.Contains(raw, []byte(h.sess.token)) || bytes.Contains(raw, []byte(h.sess.secret)) {
		t.Fatal("credentials stored in the clear")
	}
	// The list never shows credentials, and a Meta connection keeps working beside it.
	var list struct {
		Data []whatsapp.ConnectionView `json:"data"`
	}
	r := h.e.Do("GET", "/v1/whatsapp/connections", h.ws.Admin.As(h.ws), nil).Want(t, 200)
	r.JSON(t, &list)
	if strings.Contains(string(r.Body), h.sess.token) || strings.Contains(string(r.Body), h.sess.secret) || len(list.Data) != 1 || list.Data[0].Provider != "tefway" {
		t.Fatalf("list %s", r.Body)
	}
	// The Meta-only routes answer a typed unsupported result for a QR connection.
	wantCode(t, h.e.Do("POST", "/v1/whatsapp/connections/"+h.conn.ID.String()+"/test", h.ws.Admin.As(h.ws), nil).Want(t, 501), "unsupported")
	wantCode(t, h.e.Do("POST", "/v1/whatsapp/connections/"+h.conn.ID.String()+"/subscribe", h.ws.Admin.As(h.ws), nil).Want(t, 501), "unsupported")
	// The Meta webhook routes do not serve a QR connection, nor the QR route a Meta one.
	body := []byte(`{}`)
	if got := h.post(t, h.conn.ID, "/v1/whatsapp/hooks/", body, "sha256="+tfSign(body, h.sess.secret)); got != 404 {
		t.Fatalf("Meta webhook on a QR connection: %d", got)
	}
}

func TestTefwayRoutesAreAdminOnlyAndWorkspaceScoped(t *testing.T) {
	h := newTfHarness(t)
	base := "/v1/whatsapp/connections/" + h.conn.ID.String()
	for _, u := range []hdtestUser{{"agent", h.ws.Agent}, {"viewer", h.ws.Viewer}} {
		for _, rt := range [][2]string{{"POST", "/v1/whatsapp/tefway/connections"}, {"GET", base + "/session"}, {"POST", base + "/session/start"},
			{"GET", base + "/session/qr"}, {"POST", base + "/session/stop"}, {"POST", base + "/session/logout"}, {"POST", base + "/reconcile"}, {"GET", "/v1/whatsapp/providers"}} {
			if got := h.e.Do(rt[0], rt[1], u.u.As(h.ws), bodyFor(rt[1])).Status; got != 403 {
				t.Errorf("%s %s %s: %d", u.name, rt[0], rt[1], got)
			}
		}
	}
	// An API key never runs a QR session, whatever its scopes.
	key := h.e.APIKey(h.ws, "settings:write", "tickets:read")
	if got := h.e.Do("GET", base+"/session/qr", hdtestBearer(key, h.ws), nil).Status; got != 403 {
		t.Errorf("api key: %d", got)
	}
	// Another workspace's admin cannot see, start, scan or delete this session.
	other := h.e.NewWorkspace()
	for _, rt := range [][2]string{{"GET", base + "/session"}, {"POST", base + "/session/start"}, {"GET", base + "/session/qr"}, {"POST", base + "/session/stop"},
		{"POST", base + "/session/logout"}, {"POST", base + "/reconcile"}, {"DELETE", base}} {
		if got := h.e.Do(rt[0], rt[1], other.Admin.As(other), bodyFor(rt[1])).Status; got != 404 {
			t.Errorf("cross-workspace %s %s: %d", rt[0], rt[1], got)
		}
	}
	// Unauthenticated: refused.
	if got := h.e.Do("GET", base+"/session/qr", hdtestAnon(), nil).Status; got != 401 {
		t.Errorf("anonymous: %d", got)
	}
	if h.sess.connected {
		t.Fatal("a refused request reached the provider")
	}
}

// ---- session lifecycle and the QR ----

func TestTefwaySessionLifecycleAndQR(t *testing.T) {
	h := newTfHarness(t)
	base := "/v1/whatsapp/connections/" + h.conn.ID.String()
	admin := h.ws.Admin.As(h.ws)
	// Not started: no QR, typed conflict, and nothing was stored about one.
	wantCode(t, h.e.Do("GET", base+"/session/qr", admin, nil).Want(t, 409), "whatsapp_qr_unavailable")
	var sv whatsapp.SessionView
	h.e.Do("POST", base+"/session/start", admin, nil).Want(t, 200).JSON(t, &sv)
	if sv.State != whatsapp.StateAwaitingQR || !sv.ProviderReachable || !sv.QRAvailable {
		t.Fatalf("after start %+v", sv)
	}
	// Starting again is a no-op (the provider answers 409 already connected).
	h.e.Do("POST", base+"/session/start", admin, nil).Want(t, 200)
	r := h.e.Do("GET", base+"/session/qr", admin, nil).Want(t, 200)
	if !strings.Contains(r.Header.Get("Cache-Control"), "no-store") || r.Header.Get("Pragma") != "no-cache" {
		t.Fatalf("QR cache headers: %v", r.Header)
	}
	if !strings.Contains(string(r.Body), "SYNTHETICQR") {
		t.Fatalf("qr body %s", r.Body)
	}
	// The QR is nowhere in the database.
	var dump string
	h.e.Scalar(`SELECT (SELECT string_agg(c::text, ' ') FROM whatsapp_connections c) || coalesce((SELECT string_agg(e::text, ' ') FROM whatsapp_inbound_events e), '')`, &dump)
	if strings.Contains(dump, "SYNTHETICQR") {
		t.Fatal("the QR was persisted")
	}
	// The scan completes: the session reports connected.
	h.sess.loggedIn, h.sess.jid, h.sess.qr = true, tfPhone+":3@s.whatsapp.net", ""
	h.e.Do("GET", base+"/session", admin, nil).Want(t, 200).JSON(t, &sv)
	if sv.State != whatsapp.StateConnected || sv.QRAvailable {
		t.Fatalf("after scan %+v", sv)
	}
	var phone string
	h.e.Scalar(`SELECT display_phone FROM whatsapp_connections WHERE id = $1`, &phone, h.conn.ID)
	if phone != "+"+tfPhone {
		t.Fatalf("display phone %q", phone)
	}
	// The QR route refuses once paired.
	wantCode(t, h.e.Do("GET", base+"/session/qr", admin, nil).Want(t, 409), "whatsapp_qr_unavailable")
	// Stop keeps the pairing; stopping again is a no-op.
	h.e.Do("POST", base+"/session/stop", admin, nil).Want(t, 200).JSON(t, &sv)
	if sv.State != whatsapp.StateStopped {
		t.Fatalf("after stop %+v", sv)
	}
	h.e.Do("POST", base+"/session/stop", admin, nil).Want(t, 200)
	// Logout needs an explicit confirmation and is audited.
	h.e.Do("POST", base+"/session/logout", admin, map[string]any{"confirm": false}).Want(t, 422)
	h.e.Do("POST", base+"/session/logout", admin, map[string]any{"confirm": true}).Want(t, 200)
	var n int
	h.e.Scalar(`SELECT count(*) FROM audit_logs WHERE workspace_id = $1 AND action = 'whatsapp.session_logout'`, &n, h.ws.ID)
	if n != 1 {
		t.Fatalf("logout audited %d times", n)
	}
}

func TestTefwayProviderUnavailableIsNotAState(t *testing.T) {
	h := newTfHarness(t)
	base := "/v1/whatsapp/connections/" + h.conn.ID.String()
	admin := h.ws.Admin.As(h.ws)
	h.e.Do("POST", base+"/session/start", admin, nil).Want(t, 200)
	h.sess.loggedIn, h.sess.jid, h.sess.qr = true, tfPhone+"@s.whatsapp.net", ""
	h.e.Do("GET", base+"/session", admin, nil).Want(t, 200)
	h.srv.Close()
	var sv whatsapp.SessionView
	h.e.Do("GET", base+"/session", admin, nil).Want(t, 200).JSON(t, &sv)
	if sv.ProviderReachable || sv.State != whatsapp.StateConnected {
		t.Fatalf("unreachable provider changed the state: %+v", sv)
	}
	wantCode(t, h.e.Do("POST", base+"/session/start", admin, nil).Want(t, 503), "whatsapp_provider_unavailable")
}

// ---- inbound: authentication, replay, dedup, ordering, durability ----

func TestTefwayWebhookAuthentication(t *testing.T) {
	h := newTfHarness(t)
	body := envelope("Message", h.sess.id, msgEvent(tfPhone+"@s.whatsapp.net", "A1", "oi", time.Now()))
	count := func() int {
		var n int
		h.e.Scalar(`SELECT count(*) FROM whatsapp_inbound_events WHERE workspace_id = $1`, &n, h.ws.ID)
		return n
	}
	// A second connection with its own secret: its signature must not open the first.
	second := h.connect(t)
	secondSess := h.f.byID[h.sessionID(t, second.ID)]
	for name, sig := range map[string]string{"unsigned": "", "wrong secret": tfSign(body, "other"), "not hex": "zz",
		"other session's secret": tfSign(body, secondSess.secret), "other body": tfSign([]byte("x"), h.sess.secret)} {
		if got := h.post(t, h.conn.ID, tfHook, body, sig); got != 401 {
			t.Errorf("%s: %d", name, got)
		}
	}
	if count() != 0 {
		t.Fatalf("%d events stored from refused requests", count())
	}
	if got := h.post(t, uuid.New(), tfHook, body, tfSign(body, h.sess.secret)); got != 404 {
		t.Fatalf("unknown connection: %d", got)
	}
	// A correctly signed event that names another session is not this connection's.
	foreign := envelope("Message", secondSess.id, msgEvent(tfPhone+"@s.whatsapp.net", "A2", "oi", time.Now()))
	if got := h.post(t, h.conn.ID, tfHook, foreign, tfSign(foreign, h.sess.secret)); got != 404 {
		t.Fatalf("event of another session: %d", got)
	}
	// Not JSON, signed: refused before storage.
	bad := []byte("not json")
	if got := h.post(t, h.conn.ID, tfHook, bad, tfSign(bad, h.sess.secret)); got != 400 {
		t.Fatalf("signed non-JSON: %d", got)
	}
	if got := h.post(t, h.conn.ID, tfHook, body, tfSign(body, h.sess.secret)); got != 200 || count() != 1 {
		t.Fatalf("valid delivery: %d, %d stored", got, count())
	}
	// Oversized bodies are refused.
	huge := append([]byte(`{"type":"Message","pad":"`), bytes.Repeat([]byte("a"), 3<<20)...)
	if got := h.post(t, h.conn.ID, tfHook, huge, tfSign(huge, h.sess.secret)); got != 413 {
		t.Fatalf("oversized body: %d", got)
	}
}

func TestTefwayInboundOpensOneTicketAndDeduplicates(t *testing.T) {
	h := newTfHarness(t)
	h.inbound(t, "AC1", "My invoice is wrong")
	tid := h.ticket(t)
	// A replay of the same signed body, and a retry of the same provider id in a new body, add nothing.
	body := envelope("Message", h.sess.id, msgEvent(tfPhone+"@s.whatsapp.net", "AC1", "My invoice is wrong", time.Now()))
	for i := 0; i < 3; i++ {
		if got := h.hook(t, body); got != 200 {
			t.Fatalf("replay %d: %d", i, got)
		}
	}
	h.drain(t)
	var n int
	h.e.Scalar(`SELECT count(*) FROM messages WHERE ticket_id = $1 AND direction = 'inbound'`, &n, tid)
	if n != 1 {
		t.Fatalf("%d inbound messages after replays", n)
	}
	h.inbound(t, "AC2", "Still there?")
	if h.ticket(t) != tid {
		t.Fatal("a second message opened a second ticket")
	}
	h.e.Scalar(`SELECT count(*) FROM messages WHERE ticket_id = $1 AND direction = 'inbound'`, &n, tid)
	if n != 2 {
		t.Fatalf("%d inbound messages", n)
	}
	// The ticket carries the QR connection's conversation and no reply window.
	var st whatsapp.TicketState
	h.e.Do("GET", "/v1/tickets/"+tid.String()+"/whatsapp", h.ws.Agent.As(h.ws), nil).Want(t, 200).JSON(t, &st)
	if st.Provider != "tefway" || !st.WindowOpen || st.ConnectionID == nil || *st.ConnectionID != h.conn.ID {
		t.Fatalf("ticket state %+v", st)
	}
}

func TestTefwayDedupIdentityDistinguishesEventKinds(t *testing.T) {
	h := newTfHarness(t)
	h.inbound(t, "AC1", "hello")
	chat := tfPhone + "@s.whatsapp.net"
	// A receipt that shares the message id with the message above is its own event, and a read
	// does not collapse into the delivery before it.
	now := time.Now()
	for _, b := range [][]byte{
		envelope("ReadReceipt", h.sess.id, rcptEvent(chat, "", now, "AC1")),
		envelope("ReadReceipt", h.sess.id, rcptEvent(chat, "read", now.Add(time.Second), "AC1")),
	} {
		if got := h.hook(t, b); got != 200 {
			t.Fatal(got)
		}
	}
	var n int
	h.e.Scalar(`SELECT count(*) FROM whatsapp_inbound_events WHERE workspace_id = $1`, &n, h.ws.ID)
	if n != 3 {
		t.Fatalf("%d events stored, want message + delivered + read = 3", n)
	}
	// The same message id on another connection (another session) is not a duplicate.
	second := h.connect(t)
	s2 := h.f.byID[h.sessionID(t, second.ID)]
	b := envelope("Message", s2.id, msgEvent(chat, "AC1", "hello", now))
	if got := h.post(t, second.ID, tfHook, b, tfSign(b, s2.secret)); got != 200 {
		t.Fatal(got)
	}
	h.e.Scalar(`SELECT count(*) FROM whatsapp_inbound_events WHERE workspace_id = $1`, &n, h.ws.ID)
	if n != 4 {
		t.Fatalf("%d events, want 4", n)
	}
}

func TestTefwayPersistBeforeAckAndRecovery(t *testing.T) {
	h := newTfHarness(t)
	body := envelope("Message", h.sess.id, msgEvent(tfPhone+"@s.whatsapp.net", "P1", "persist me", time.Now()))
	// The store fails: not acknowledged, so the provider retries and nothing is lost.
	h.e.Exec(`ALTER TABLE whatsapp_inbound_events RENAME TO whatsapp_inbound_events_off`)
	got := h.hook(t, body)
	h.e.Exec(`ALTER TABLE whatsapp_inbound_events_off RENAME TO whatsapp_inbound_events`)
	if got < 500 {
		t.Fatalf("a failed commit was acknowledged with %d", got)
	}
	// The provider's retry now stores it; it is durable before the worker has run (a restart
	// here loses nothing: the sweep and River apply it).
	if got := h.hook(t, body); got != 200 {
		t.Fatalf("retry: %d", got)
	}
	var status string
	h.e.Scalar(`SELECT status FROM whatsapp_inbound_events WHERE workspace_id = $1`, &status, h.ws.ID)
	if status != "pending" {
		t.Fatalf("stored as %q before processing", status)
	}
	n, err := h.s.RecoverPending(h.e.Ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = n
	h.drain(t)
	h.e.Scalar(`SELECT status FROM whatsapp_inbound_events WHERE workspace_id = $1`, &status, h.ws.ID)
	if status != "applied" {
		t.Fatalf("after recovery %q", status)
	}
}

func TestTefwayReceiptsOutOfOrderDuplicateAndLate(t *testing.T) {
	h := newTfHarness(t)
	h.inbound(t, "AC1", "hello")
	tid := h.ticket(t)
	mid := h.reply(t, tid, "On it")
	h.drain(t)
	st, ps, pid := h.deliveryOf(t, mid)
	if st != "sent" || ps != "sent" || pid != whatsapp.TefwayClientID(mid) {
		t.Fatalf("after send: %s %s %s", st, ps, pid)
	}
	chat := tfPhone + "@s.whatsapp.net"
	now := time.Now()
	send := func(typ string, d time.Duration) {
		b := envelope("ReadReceipt", h.sess.id, rcptEvent(chat, typ, now.Add(d), pid))
		if got := h.hook(t, b); got != 200 {
			t.Fatal(got)
		}
		h.drain(t)
	}
	send("read", 2*time.Second) // read first,
	send("", 0)                 // then a late delivery,
	send("", 0)                 // and a duplicate of it.
	if _, ps, _ := h.deliveryOf(t, mid); ps != "read" {
		t.Fatalf("status regressed to %s", ps)
	}
	// A receipt kind this channel does not show changes nothing.
	send("read-self", 3*time.Second)
	if _, ps, _ := h.deliveryOf(t, mid); ps != "read" {
		t.Fatalf("status %s", ps)
	}
}

func TestTefwayUnsupportedInboundStaysVisible(t *testing.T) {
	h := newTfHarness(t)
	now := time.Now()
	// Media is not transferred, but it is not dropped: the ticket shows a placeholder and caption.
	img := msgEvent(tfPhone+"@s.whatsapp.net", "IMG1", "", now)
	img["Message"] = map[string]any{"imageMessage": map[string]any{"caption": "the receipt", "mimetype": "image/jpeg"}}
	if got := h.hook(t, envelope("Message", h.sess.id, img)); got != 200 {
		t.Fatal(got)
	}
	h.drain(t)
	var body string
	h.e.Scalar(`SELECT body_text FROM messages WHERE ticket_id = $1 AND direction = 'inbound'`, &body, h.ticket(t))
	if body != "the receipt" {
		t.Fatalf("media message body %q", body)
	}
	// A poll (or any kind the adapter does not read) is a placeholder, not a drop.
	poll := msgEvent(tfPhone+"@s.whatsapp.net", "POLL1", "", now)
	poll["Message"] = map[string]any{"pollCreationMessage": map[string]any{"name": "x"}}
	h.hook(t, envelope("Message", h.sess.id, poll))
	h.drain(t)
	var n int
	h.e.Scalar(`SELECT count(*) FROM messages WHERE ticket_id = $1 AND direction = 'inbound' AND body_text = '[unsupported]'`, &n, h.ticket(t))
	if n != 1 {
		t.Fatalf("unsupported kind stored %d times", n)
	}
	// Own messages are acknowledged and not stored; a group is its own conversation (see the group tests).
	var events0 int
	h.e.Scalar(`SELECT count(*) FROM whatsapp_inbound_events WHERE workspace_id = $1`, &events0, h.ws.ID)
	own := msgEvent(tfPhone+"@s.whatsapp.net", "OWN1", "mine", now)
	own["Info"].(map[string]any)["IsFromMe"] = true
	if got := h.hook(t, envelope("Message", h.sess.id, own)); got != 200 {
		t.Fatal(got)
	}
	var events1 int
	h.e.Scalar(`SELECT count(*) FROM whatsapp_inbound_events WHERE workspace_id = $1`, &events1, h.ws.ID)
	if events1 != events0 {
		t.Fatalf("own messages were stored (%d -> %d)", events0, events1)
	}
}

func TestTefwaySessionEventsDoNotLoseData(t *testing.T) {
	h := newTfHarness(t)
	h.inbound(t, "AC1", "before")
	// An accepted event waiting for its worker while the session drops and is revoked.
	if got := h.hook(t, envelope("Message", h.sess.id, msgEvent(tfPhone+"@s.whatsapp.net", "AC2", "pending one", time.Now()))); got != 200 {
		t.Fatal(got)
	}
	for _, ev := range []string{"Disconnected", "LoggedOut", "Disconnected"} {
		if got := h.hook(t, envelope(ev, h.sess.id, map[string]any{})); got != 200 {
			t.Fatal(got)
		}
	}
	var state string
	h.e.Scalar(`SELECT session_state FROM whatsapp_connections WHERE id = $1`, &state, h.conn.ID)
	if state != whatsapp.StateRevoked {
		t.Fatalf("state %s: a later Disconnected must not hide a revocation", state)
	}
	h.drain(t)
	var n int
	h.e.Scalar(`SELECT count(*) FROM messages WHERE ticket_id = $1 AND direction = 'inbound'`, &n, h.ticket(t))
	if n != 2 {
		t.Fatalf("%d messages after the session was revoked, want 2", n)
	}
	// A delayed or replayed Connected does not undo the revocation and queues nothing.
	for i := 0; i < 3; i++ {
		h.hook(t, envelope("Connected", h.sess.id, map[string]any{}))
	}
	h.e.Scalar(`SELECT session_state FROM whatsapp_connections WHERE id = $1`, &state, h.conn.ID)
	if state != whatsapp.StateRevoked || len(h.e.Jobs(jobs.WhatsAppReconcileArgs{}.Kind(), h.ws.ID)) != 0 {
		t.Fatalf("state %s after a replayed Connected", state)
	}
	// The provider's own status is what clears it: the admin starts the session and it reports connected.
	base := "/v1/whatsapp/connections/" + h.conn.ID.String()
	h.sess.connected, h.sess.loggedIn, h.sess.jid = true, true, tfPhone+"@s.whatsapp.net"
	var sv whatsapp.SessionView
	h.e.Do("GET", base+"/session", h.ws.Admin.As(h.ws), nil).Want(t, 200).JSON(t, &sv)
	if sv.State != whatsapp.StateConnected {
		t.Fatalf("after the provider reported connected: %+v", sv)
	}
	// Now a Connected event is a real reconnection: one reconciliation, not one per event.
	h.hook(t, envelope("Disconnected", h.sess.id, map[string]any{}))
	for i := 0; i < 3; i++ {
		h.hook(t, envelope("Connected", h.sess.id, map[string]any{}))
	}
	if jobsN := len(h.e.Jobs(jobs.WhatsAppReconcileArgs{}.Kind(), h.ws.ID)); jobsN != 1 {
		t.Fatalf("%d reconciliation jobs queued", jobsN)
	}
}

// ---- outbound ----

func TestTefwayOutboundAccepted(t *testing.T) {
	h := newTfHarness(t)
	h.inbound(t, "AC1", "hello")
	tid := h.ticket(t)
	mid := h.reply(t, tid, "Hi Ana")
	h.drain(t)
	st, ps, pid := h.deliveryOf(t, mid)
	if st != "sent" || ps != "sent" || pid != whatsapp.TefwayClientID(mid) {
		t.Fatalf("%s %s %s", st, ps, pid)
	}
	if h.f.sendCount() != 1 || h.f.firstSend()["Id"] != pid || h.f.firstSend()["Phone"] != tfPhone || h.f.firstSend()["Body"] != "Hi Ana" {
		t.Fatalf("provider request %+v", h.f.firstSend())
	}
	// Free-form: no 24-hour window on a QR connection, even with an old customer message.
	h.e.Exec(`UPDATE whatsapp_contacts SET last_inbound_at = now() - interval '5 days' WHERE workspace_id = $1`, h.ws.ID)
	mid2 := h.reply(t, tid, "Later")
	h.drain(t)
	if st, _, _ := h.deliveryOf(t, mid2); st != "sent" {
		t.Fatalf("an old conversation was refused: %s", st)
	}
}

func TestTefwayOutboundOutcomes(t *testing.T) {
	cases := []struct {
		mode, wantStatus, wantProvider string
		sends                          int
	}{
		{"400", "failed", "failed", 1},    // rejected: final
		{"500", "failed", "unknown", 1},   // may have been sent: unconfirmed
		{"reset", "failed", "unknown", 1}, // reset after the write: unconfirmed
		{"nosession", "pending", "", 1},   // the provider had no running session: nothing was sent, retryable
	}
	for _, c := range cases {
		t.Run(c.mode, func(t *testing.T) {
			h := newTfHarness(t)
			h.inbound(t, "AC1", "hello")
			tid := h.ticket(t)
			h.f.setMode(c.mode)
			mid := h.reply(t, tid, "answer")
			// One run of the worker: as River would, a retryable error leaves the message pending.
			for _, raw := range h.e.Jobs(jobs.WhatsAppSendArgs{}.Kind(), h.ws.ID) {
				var a jobs.WhatsAppSendArgs
				_ = json.Unmarshal(raw, &a)
				err := h.s.SendOnce(h.e.Ctx, a)
				if c.wantStatus == "pending" && err == nil {
					t.Fatal("a retryable failure was swallowed")
				}
			}
			st, ps, _ := h.deliveryOf(t, mid)
			if st != c.wantStatus || ps != c.wantProvider {
				t.Fatalf("%s: delivery %s/%s", c.mode, st, ps)
			}
			// Whatever happened, nothing sends it again on its own: a second pass finds no job
			// and a repeated drain adds no request.
			h.drain(t)
			if h.f.sendCount() != c.sends {
				t.Fatalf("%s: %d provider requests", c.mode, h.f.sendCount())
			}
		})
	}
}

func TestTefwayUnknownOutcomeResolvesByLateReceiptAndNeedsAnAgentToResend(t *testing.T) {
	h := newTfHarness(t)
	h.inbound(t, "AC1", "hello")
	tid := h.ticket(t)
	h.f.setMode("reset")
	mid := h.reply(t, tid, "was it sent?")
	h.drain(t)
	if st, ps, pid := h.deliveryOf(t, mid); st != "failed" || ps != "unknown" || pid != "" {
		t.Fatalf("%s %s %q", st, ps, pid)
	}
	h.f.setMode("ok")
	h.drain(t)
	if h.f.sendCount() != 1 {
		t.Fatalf("the unknown message was sent again on its own (%d requests)", h.f.sendCount())
	}
	// The provider echoes our id in the receipt: the late delivery resolves the message.
	chat := tfPhone + "@s.whatsapp.net"
	if got := h.hook(t, envelope("ReadReceipt", h.sess.id, rcptEvent(chat, "", time.Now(), whatsapp.TefwayClientID(mid)))); got != 200 {
		t.Fatal(got)
	}
	h.drain(t)
	st, ps, pid := h.deliveryOf(t, mid)
	if st != "sent" || ps != "delivered" || pid != whatsapp.TefwayClientID(mid) {
		t.Fatalf("after the late receipt: %s %s %s", st, ps, pid)
	}
	// A receipt echoing another workspace's message id changes nothing here.
	other := newTfHarness(t)
	other.inbound(t, "ZZ1", "x")
	otherMsg := other.reply(t, other.ticket(t), "theirs")
	other.drain(t)
	_, _, otherBefore := other.deliveryOf(t, otherMsg)
	if got := h.hook(t, envelope("ReadReceipt", h.sess.id, rcptEvent(chat, "read", time.Now(), whatsapp.TefwayClientID(otherMsg)))); got != 200 {
		t.Fatal(got)
	}
	h.drain(t)
	if st, ps, pid := other.deliveryOf(t, otherMsg); pid != otherBefore || ps != "sent" || st != "sent" {
		t.Fatalf("another workspace's message changed: %s %s %s", st, ps, pid)
	}
	// An agent's explicit reply is a new message with a new provider id.
	mid2 := h.reply(t, tid, "sending again, confirmed")
	h.drain(t)
	if _, _, pid2 := h.deliveryOf(t, mid2); pid2 == whatsapp.TefwayClientID(mid) || pid2 == "" || h.f.sendCount() != 2 {
		t.Fatalf("manual resend: %q, %d requests", pid2, h.f.sendCount())
	}
}

func TestTefwayUnsupportedOperationsAreTyped(t *testing.T) {
	h := newTfHarness(t)
	h.inbound(t, "AC1", "hello")
	tid := h.ticket(t)
	// A template row bound to the QR connection (templates are Meta's): the send route answers
	// the typed unsupported result and nothing reaches the provider.
	tmpl := uuid.New()
	h.e.Exec(`INSERT INTO whatsapp_templates (id, workspace_id, connection_id, meta_template_id, name, language, category, status, header_type, body_content)
		VALUES ($1,$2,$3,'1','order_update','en','UTILITY','APPROVED','','Hello')`, tmpl, h.ws.ID, h.conn.ID)
	r := h.e.Do("POST", "/v1/tickets/"+tid.String()+"/whatsapp-template", h.ws.Agent.As(h.ws), map[string]any{"template_id": tmpl.String()}).Want(t, 501)
	wantCode(t, r, "unsupported")
	// Template sync skips QR connections instead of calling Meta with a session token.
	h.e.Do("POST", "/v1/whatsapp/templates/sync", h.ws.Admin.As(h.ws), map[string]any{"connection_id": h.conn.ID.String()}).Want(t, 501)
	if h.f.sendCount() != 0 {
		t.Fatal("a template reached the provider")
	}
	// A file now goes out through the provider's document route (the media tests cover every kind).
	file := uuid.New()
	key := "workspaces/" + h.ws.ID.String() + "/attachments/" + file.String()
	content := []byte("%PDF-1.4 invoice")
	if err := h.e.D.Storage.Put(h.e.Ctx, key, bytes.NewReader(content), int64(len(content)), "application/pdf"); err != nil {
		t.Fatal(err)
	}
	h.e.Exec(`INSERT INTO attachments (id, workspace_id, filename, content_type, size_bytes, storage_key, uploaded_by) VALUES ($1,$2,'invoice.pdf','application/pdf',$3,$4,$5)`,
		file, h.ws.ID, len(content), key, h.ws.Agent.ID)
	var m struct {
		ID uuid.UUID `json:"id"`
	}
	h.e.Do("POST", "/v1/tickets/"+tid.String()+"/messages", h.ws.Agent.As(h.ws), map[string]any{"kind": "reply", "body_html": "<p>see attached</p>", "attachment_ids": []string{file.String()}}).Want(t, 201).JSON(t, &m)
	h.drain(t)
	if st, _, _ := h.deliveryOf(t, m.ID); st != "sent" || h.f.sendCount() != 0 || h.f.mediaSendCount() != 1 {
		t.Fatalf("file reply: %s, %d text requests, %d media requests", st, h.f.sendCount(), h.f.mediaSendCount())
	}
	if !whatsapp.IsUnsupported(&whatsapp.UnsupportedError{Op: "media", Provider: "tefway"}) || whatsapp.IsUnsupported(errors.New("x")) {
		t.Fatal("IsUnsupported")
	}
}

// ---- history reconciliation ----

func hist(id int, chat, sender, msgID, typ, text string, ts time.Time) map[string]any {
	return map[string]any{"id": id, "chat_jid": chat, "sender_jid": sender, "message_id": msgID, "message_type": typ,
		"text_content": text, "timestamp": ts.UTC().Format(time.RFC3339)}
}

func TestTefwayReconciliationAppliesMissedMessagesOnce(t *testing.T) {
	h := newTfHarness(t)
	chat := tfPhone + "@s.whatsapp.net"
	own := "5511000000000@s.whatsapp.net"
	now := time.Now()
	h.inbound(t, "LIVE1", "delivered live")
	h.sess.chats = []string{chat, "120363000@g.us"}
	// Newest first, ids descending, more than one provider page (the test page size is the client's 100,
	// so use 250 filler messages to force three pages).
	var msgs []map[string]any
	id := 1000
	msgs = append(msgs, hist(id, chat, chat, "MISSED-IMG", "image", "a photo", now)) // unsupported media: visible placeholder
	id--
	msgs = append(msgs, hist(id, chat, own, "OUT1", "text", "our own send", now)) // not a customer message
	id--
	for i := 0; i < 250; i++ {
		msgs = append(msgs, hist(id, chat, chat, "OLD"+strings.Repeat("x", 0)+itoa(i), "text", "old "+itoa(i), now.Add(-time.Duration(i+1)*time.Minute)))
		id--
	}
	msgs = append(msgs, hist(id, chat, chat, "LIVE1", "text", "delivered live", now.Add(-time.Hour))) // already applied
	h.sess.history[chat] = msgs
	if err := h.s.Reconcile(h.e.Ctx, jobs.WhatsAppReconcileArgs{WorkspaceID: h.ws.ID, ConnectionID: h.conn.ID}); err != nil {
		t.Fatal(err)
	}
	h.drain(t)
	var status string
	h.e.Scalar(`SELECT reconcile_status FROM whatsapp_connections WHERE id = $1`, &status, h.conn.ID)
	// 5 pages of 100 hold the 253 messages, so this run is complete; a 6th would make it partial.
	if status != "complete" {
		t.Fatalf("status %s", status)
	}
	var n int
	h.e.Scalar(`SELECT count(*) FROM messages WHERE ticket_id = $1 AND direction = 'inbound'`, &n, h.ticket(t))
	if n != 1+1+250 { // the live one, the image placeholder, the 250 old
		t.Fatalf("%d inbound messages", n)
	}
	var img int
	h.e.Scalar(`SELECT count(*) FROM messages WHERE ticket_id = $1 AND body_text = 'a photo'`, &img, h.ticket(t))
	if img != 1 {
		t.Fatalf("the unsupported media message was not preserved (%d)", img)
	}
	// Idempotent: a second run, and a replayed live event, add nothing.
	if err := h.s.Reconcile(h.e.Ctx, jobs.WhatsAppReconcileArgs{WorkspaceID: h.ws.ID, ConnectionID: h.conn.ID}); err != nil {
		t.Fatal(err)
	}
	h.drain(t)
	var n2 int
	h.e.Scalar(`SELECT count(*) FROM messages WHERE ticket_id = $1 AND direction = 'inbound'`, &n2, h.ticket(t))
	if n2 != n {
		t.Fatalf("second run added %d messages", n2-n)
	}
}

func itoa(i int) string {
	return strings.TrimSpace(strings.Join([]string{string(rune('0' + i/100%10)), string(rune('0' + i/10%10)), string(rune('0' + i%10))}, ""))
}

func TestTefwayReconciliationIsPartialWhenHistoryExceedsOneRunAndIsolatedPerSession(t *testing.T) {
	h := newTfHarness(t)
	chat := tfPhone + "@s.whatsapp.net"
	h.sess.chats = []string{chat}
	var msgs []map[string]any
	for i := 0; i < 600; i++ { // more than reconcileMaxPages * page size
		msgs = append(msgs, hist(2000-i, chat, chat, "M"+itoa(i), "text", "m", time.Now().Add(-time.Duration(i)*time.Second)))
	}
	h.sess.history[chat] = msgs
	// A second connection with history of its own: this run must not read it.
	second := h.connect(t)
	s2 := h.f.byID[h.sessionID(t, second.ID)]
	s2.chats = []string{chat}
	s2.history[chat] = []map[string]any{hist(9, chat, chat, "OTHER-SESSION", "text", "not yours", time.Now())}
	if err := h.s.Reconcile(h.e.Ctx, jobs.WhatsAppReconcileArgs{WorkspaceID: h.ws.ID, ConnectionID: h.conn.ID}); err != nil {
		t.Fatal(err)
	}
	var status string
	h.e.Scalar(`SELECT reconcile_status FROM whatsapp_connections WHERE id = $1`, &status, h.conn.ID)
	if status != "partial" {
		t.Fatalf("a run that could not read all of the history reported %q", status)
	}
	var n int
	h.e.Scalar(`SELECT count(*) FROM whatsapp_inbound_events WHERE workspace_id = $1 AND connection_id = $2`, &n, h.ws.ID, h.conn.ID)
	if n != 500 {
		t.Fatalf("%d events stored, want the provider's retention of 500", n)
	}
	h.e.Scalar(`SELECT count(*) FROM whatsapp_inbound_events WHERE payload::text LIKE '%OTHER-SESSION%'`, &n)
	if n != 0 {
		t.Fatal("another session's history was read")
	}
}

func TestTefwayReconciliationSurvivesAnUnavailableProvider(t *testing.T) {
	h := newTfHarness(t)
	h.srv.Close()
	err := h.s.Reconcile(h.e.Ctx, jobs.WhatsAppReconcileArgs{WorkspaceID: h.ws.ID, ConnectionID: h.conn.ID})
	if err == nil {
		t.Fatal("an unreachable provider ended the run as complete")
	}
	var status string
	h.e.Scalar(`SELECT reconcile_status FROM whatsapp_connections WHERE id = $1`, &status, h.conn.ID)
	if status == "complete" {
		t.Fatal("status complete")
	}
}

// ---- provider deletion ----

func TestTefwayDeletingAConnectionDestroysItsSessionDurably(t *testing.T) {
	h := newTfHarness(t)
	conn2 := h.connect(t)
	s2id := h.sessionID(t, conn2.ID)
	// The provider is down when the connection is removed: the row goes, the session is queued.
	h.f.setDown(true)
	h.e.Do("DELETE", "/v1/whatsapp/connections/"+conn2.ID.String(), h.ws.Admin.As(h.ws), nil).Want(t, 204)
	if h.f.byID[s2id] == nil {
		t.Fatal("the session vanished while the provider was down")
	}
	var queued int
	h.e.Scalar(`SELECT count(*) FROM whatsapp_session_cleanups WHERE session_id = $1`, &queued, s2id)
	if queued != 1 {
		t.Fatalf("session not queued for destruction (%d)", queued)
	}
	// The provider is back: the sweep (after its claim window) destroys it, once, and clears the queue.
	h.f.setDown(false)
	h.e.Exec(`UPDATE whatsapp_session_cleanups SET next_try_at = now() WHERE session_id = $1`, s2id)
	if err := h.s.Prune(h.e.Ctx); err != nil {
		t.Fatal(err)
	}
	if h.f.byID[s2id] != nil {
		t.Fatal("the provider session was kept")
	}
	h.e.Scalar(`SELECT count(*) FROM whatsapp_session_cleanups WHERE session_id = $1`, &queued, s2id)
	if queued != 0 {
		t.Fatal("a destroyed session is still queued")
	}
	// Workspace deletion removes connections by cascade: the same trigger queues them.
	conn3 := h.connect(t)
	s3id := h.sessionID(t, conn3.ID)
	h.e.Exec(`DELETE FROM workspaces WHERE id = $1`, h.ws.ID)
	h.e.Scalar(`SELECT count(*) FROM whatsapp_session_cleanups WHERE session_id = $1`, &queued, s3id)
	if queued != 1 {
		t.Fatalf("a deleted workspace's session was not queued (%d)", queued)
	}
	h.e.Exec(`UPDATE whatsapp_session_cleanups SET next_try_at = now()`)
	_ = h.s.Prune(h.e.Ctx)
	if h.f.byID[s3id] != nil {
		t.Fatal("a deleted workspace left its provider session running")
	}
}

func TestTefwayMigrationDefaultsAndConstraints(t *testing.T) {
	h := newTfHarness(t)
	// A row written the way the Meta engine writes it (no provider column) is a Meta connection.
	meta := newHarness(t)
	var p, state string
	meta.e.Scalar(`SELECT provider FROM whatsapp_connections WHERE id = $1`, &p, meta.conn.ID)
	meta.e.Scalar(`SELECT session_state FROM whatsapp_connections WHERE id = $1`, &state, meta.conn.ID)
	if p != "meta" || state != "" || meta.conn.Provider != "meta" {
		t.Fatalf("existing connection: provider=%q state=%q view=%q", p, state, meta.conn.Provider)
	}
	if meta.conn.Capabilities != nil || meta.conn.SessionState != "" {
		t.Fatalf("a Meta connection shows Tefway fields: %+v", meta.conn)
	}
	// The unique session index and the provider check are enforced by the schema.
	_, err := h.e.D.DB.Pool.Exec(h.e.Ctx, `UPDATE whatsapp_connections SET provider = 'bogus' WHERE id = $1`, h.conn.ID)
	if err == nil {
		t.Fatal("provider check missing")
	}
	_, err = h.e.D.DB.Pool.Exec(h.e.Ctx, `UPDATE whatsapp_connections SET session_state = 'bogus' WHERE id = $1`, h.conn.ID)
	if err == nil {
		t.Fatal("session_state check missing")
	}
	other := h.connect(t)
	_, err = h.e.D.DB.Pool.Exec(h.e.Ctx, `UPDATE whatsapp_connections SET session_id = $2 WHERE id = $1`, other.ID, h.sessionID(t, h.conn.ID))
	if err == nil {
		t.Fatal("two connections may share one provider session")
	}
}

// ---- fixtures produced by the provider's own pinned library (ACTUAL_PROVIDER format) ----

func TestTefwayProviderNativeFixtures(t *testing.T) {
	raw, err := os.ReadFile("testdata/tefway/events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	h := newTfHarness(t)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 10 {
		t.Fatalf("%d fixtures", len(lines))
	}
	// Rewrite only the session id the provider put in userID; the event bodies are untouched.
	post := func(line string) int {
		var env map[string]any
		_ = json.Unmarshal([]byte(line), &env)
		env["userID"] = h.sess.id
		b, _ := json.Marshal(env)
		return h.hook(t, b)
	}
	for i, line := range lines {
		if got := post(line); got != 200 {
			t.Fatalf("fixture %d answered %d", i, got)
		}
	}
	h.drain(t)
	var texts []string
	rows, err := h.e.D.DB.Pool.Query(h.e.Ctx, `SELECT body_text FROM messages WHERE workspace_id = $1 AND direction = 'inbound' ORDER BY created_at, id`, h.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		texts = append(texts, s)
	}
	rows.Close()
	// oi, link, the LID customer's "lid" (a provisional customer), [image caption "foto"], and nothing for the own-message echo or the receipts' messages.
	want := map[string]bool{"oi": true, "link": true, "lid": true, "foto": true}
	if len(texts) != 4 {
		t.Fatalf("inbound bodies %v", texts)
	}
	for _, s := range texts {
		if !want[s] {
			t.Fatalf("unexpected body %q in %v", s, texts)
		}
	}
	var failed int
	h.e.Scalar(`SELECT count(*) FROM whatsapp_inbound_events WHERE workspace_id = $1 AND status = 'failed'`, &failed, h.ws.ID)
	if failed != 0 { // a LID sender is a provisional customer, not a failed event
		t.Fatalf("%d failed events", failed)
	}
	var state string
	h.e.Scalar(`SELECT session_state FROM whatsapp_connections WHERE id = $1`, &state, h.conn.ID)
	// The fixtures end LoggedOut, Connected, Disconnected: a revocation survives both later events.
	if state != whatsapp.StateRevoked {
		t.Fatalf("session state %s, want revoked", state)
	}
}

var _ = bytes.NewReader
var _ = context.Background
var _ = httptest.NewServer

type hdtestUser struct {
	name string
	u    hdtest.User
}

// bodyFor is the valid body of a route, so a refusal under test is the authorization one.
func bodyFor(path string) any {
	switch {
	case strings.HasSuffix(path, "/session/logout"):
		return map[string]any{"confirm": true}
	case strings.HasSuffix(path, "/tefway/connections"):
		return map[string]any{}
	}
	return nil
}

func TestTefwayLIDChatWithProviderSuppliedPhoneIsThatPhonesConversation(t *testing.T) {
	h := newTfHarness(t)
	e := msgEvent("123456789012345@lid", "LIDOK", "from a LID chat", time.Now())
	e["Info"].(map[string]any)["SenderAlt"] = tfPhone + "@s.whatsapp.net"
	if got := h.hook(t, envelope("Message", h.sess.id, e)); got != 200 {
		t.Fatal(got)
	}
	h.drain(t)
	var n int
	h.e.Scalar(`SELECT count(*) FROM messages WHERE ticket_id = $1 AND body_text = 'from a LID chat'`, &n, h.ticket(t))
	var failed int
	h.e.Scalar(`SELECT count(*) FROM whatsapp_inbound_events WHERE workspace_id = $1 AND status = 'failed'`, &failed, h.ws.ID)
	if n != 1 || failed != 0 {
		t.Fatalf("messages %d, failed events %d", n, failed)
	}
}

func TestTefwayOutboundTimeoutIsUnconfirmedAndNeverResent(t *testing.T) {
	defer whatsapp.SetTefwaySendTimeout(150 * time.Millisecond)()
	h := newTfHarness(t)
	h.inbound(t, "AC1", "hello")
	tid := h.ticket(t)
	h.f.setMode("slow")
	mid := h.reply(t, tid, "slow answer")
	h.drain(t)
	st, ps, pid := h.deliveryOf(t, mid)
	if st != "failed" || ps != "unknown" || pid != "" {
		t.Fatalf("after a timeout: %s %s %q", st, ps, pid)
	}
	h.f.setMode("ok")
	h.drain(t)
	if h.f.sendCount() != 1 {
		t.Fatalf("a timed-out send was repeated (%d requests)", h.f.sendCount())
	}
}

// A signed event has no time or sequence: a delayed or reordered one must not leave a state the
// provider no longer reports. The provider's current status settles it; a revocation stays.
func TestTefwayStaleSessionEventsAreSettledByTheProvider(t *testing.T) {
	h := newTfHarness(t)
	state := func() string {
		var s string
		h.e.Scalar(`SELECT session_state FROM whatsapp_connections WHERE id = $1`, &s, h.conn.ID)
		return s
	}
	h.sess.connected, h.sess.loggedIn, h.sess.jid = true, true, tfPhone+"@s.whatsapp.net"
	h.hook(t, envelope("Disconnected", h.sess.id, map[string]any{})) // late: the session already reconnected
	if got := state(); got != whatsapp.StateConnected {
		t.Fatalf("a stale Disconnected left %s while the provider reports connected", got)
	}
	h.sess.connected, h.sess.loggedIn = false, false
	h.hook(t, envelope("Connected", h.sess.id, map[string]any{})) // late: the session dropped since
	if got := state(); got != whatsapp.StateDisconnected {
		t.Fatalf("a stale Connected left %s while the provider reports disconnected", got)
	}
	h.hook(t, envelope("LoggedOut", h.sess.id, map[string]any{}))
	h.sess.connected = true
	h.hook(t, envelope("Disconnected", h.sess.id, map[string]any{}))
	if got := state(); got != whatsapp.StateRevoked {
		t.Fatalf("a later event undid a revocation: %s", got)
	}
}
