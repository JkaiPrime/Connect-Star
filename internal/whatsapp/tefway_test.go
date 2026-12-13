package whatsapp_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/useopendesk/opendesk/internal/deps"
	"github.com/useopendesk/opendesk/internal/helpdesk/brands"
	"github.com/useopendesk/opendesk/internal/helpdesk/hdtest"
	"github.com/useopendesk/opendesk/internal/helpdesk/resources"
	"github.com/useopendesk/opendesk/internal/helpdesk/tickets"
	"github.com/useopendesk/opendesk/internal/jobs"
	"github.com/useopendesk/opendesk/internal/whatsapp"
)

// Scenario labels (G04 adapter): SYNTHETIC_PROVIDER tests run against fakeTefway, a
// deterministic stand-in for a paired session; they prove OpenDesk's behavior, not WhatsApp's.
// The ACTUAL_PROVIDER_OFFLINE scenarios run in the lab against the real image (G04-adapter/lab).

const (
	adminTok = "provider-admin-credential"
	tfPhone  = "5511999990001"
)

type tfSession struct {
	id, token, secret, webhook string
	connected, loggedIn        bool
	held                       int // undelivered events the fake provider claims to hold
	jid                        string
	qr                         string
	chats                      []string
	history                    map[string][]map[string]any // chat -> newest first
}

// fakeTefway is the part of the Tefway WhatsApp API the adapter talks to, with the provider's
// envelope and its 500-with-a-reason failures.
type fakeTefway struct {
	mu         sync.Mutex
	sessions   map[string]*tfSession // by token
	byID       map[string]*tfSession
	n          int
	calls      []string
	sends      []map[string]any
	sendMode   string // ok | 400 | reset | 500 | slow
	down       bool   // every call answers 503
	sendStat   int
	badAuth    int
	queryTok   int
	redirect   string
	media      map[string]*tfMedia // attachment id -> file (SYNTHETIC_PROVIDER)
	mediaSends []map[string]any
	groupName  string
}

// tfMedia is one fake provider attachment: owned by the session token that received it.
type tfMedia struct {
	owner, state, reason, kind, mime string
	data                             []byte
	sum                              string // overrides the real hash when set (integrity test)
	pulls, retries                   int
	acks, ackFailures                int  // acknowledgments seen; how many next ones answer 500
	noAckRoute                       bool // an older provider: the route is unknown
}

func newFakeTefway() *fakeTefway {
	return &fakeTefway{sessions: map[string]*tfSession{}, byID: map[string]*tfSession{}, sendMode: "ok"}
}

func tfOK(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "success": true, "data": data})
}

func tfErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "success": false, "error": msg})
}

func (f *fakeTefway) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			tfErr(w, 503, "provider down")
			return
		}
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		if r.URL.Query().Has("token") || r.URL.Query().Has("Authorization") {
			f.queryTok++
		}
		if strings.HasPrefix(r.URL.Path, "/admin/") {
			if r.Header.Get("Authorization") != adminTok {
				f.badAuth++
				tfErr(w, 401, "unauthorized")
				return
			}
			switch {
			case r.Method == "POST" && r.URL.Path == "/admin/users":
				var b struct{ Name, Token, Webhook, Events, HmacKey string }
				var raw map[string]any
				_ = json.NewDecoder(r.Body).Decode(&raw)
				b.Token, _ = raw["token"].(string)
				b.Webhook, _ = raw["webhook"].(string)
				b.HmacKey, _ = raw["hmacKey"].(string)
				if len(b.HmacKey) < 32 {
					tfErr(w, 400, "HMAC key must be at least 32 characters long")
					return
				}
				f.n++
				s := &tfSession{id: fmt.Sprintf("sess%d%s", f.n, strings.ReplaceAll(uuid.NewString(), "-", "")[:12]), token: b.Token, secret: b.HmacKey, webhook: b.Webhook, history: map[string][]map[string]any{}}
				f.sessions[s.token], f.byID[s.id] = s, s
				tfOK(w, 201, map[string]any{"id": s.id})
			case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/unresolved"):
				id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/admin/users/"), "/unresolved")
				s := f.byID[id]
				if s == nil {
					tfErr(w, 404, "user not found")
					return
				}
				tfOK(w, 200, map[string]any{"unresolved_events": s.held, "unresolved_media": 0})
			case r.Method == "DELETE" && strings.HasSuffix(r.URL.Path, "/full"):
				id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/admin/users/"), "/full")
				s := f.byID[id]
				if s == nil {
					tfErr(w, 404, "no user found")
					return
				}
				if s.held > 0 && r.URL.Query().Get("discard_unresolved") != "true" { // SYNTHETIC_PROVIDER: it refuses to drop undelivered events
					tfErr(w, 409, "session has unresolved events")
					return
				}
				delete(f.sessions, s.token)
				delete(f.byID, id)
				tfOK(w, 200, map[string]any{"Details": "deleted"})
			default:
				tfErr(w, 404, "not found")
			}
			return
		}
		if f.redirect != "" {
			http.Redirect(w, r, f.redirect, http.StatusFound)
			return
		}
		s := f.sessions[r.Header.Get("token")]
		if s == nil {
			f.badAuth++
			tfErr(w, 401, "unauthorized")
			return
		}
		switch r.URL.Path {
		case "/session/status":
			tfOK(w, 200, map[string]any{"id": s.id, "connected": s.connected, "loggedIn": s.loggedIn, "jid": s.jid, "qrcode": s.qr, "token": s.token})
		case "/session/qr":
			if !s.connected {
				tfErr(w, 500, "not connected")
			} else if s.loggedIn {
				tfErr(w, 500, "already logged in")
			} else {
				tfOK(w, 200, map[string]any{"QRCode": s.qr})
			}
		case "/session/connect":
			if s.connected {
				tfErr(w, 409, "already connected")
				return
			}
			s.connected, s.qr = true, "data:image/png;base64,SYNTHETICQR"
			tfOK(w, 200, map[string]any{"Details": "Connected"})
		case "/session/disconnect":
			if !s.connected {
				tfErr(w, 500, "no session")
				return
			}
			s.connected, s.qr = false, ""
			tfOK(w, 200, map[string]any{"Details": "Disconnected"})
		case "/session/logout":
			s.connected, s.loggedIn, s.jid = false, false, ""
			tfOK(w, 200, map[string]any{"Details": "Logged out"})
		case "/session/hmac/config":
			var b struct {
				Key string `json:"hmac_key"`
			}
			_ = json.NewDecoder(r.Body).Decode(&b)
			s.secret = b.Key
			tfOK(w, 200, map[string]any{"Details": "configured"})
		case "/webhook":
			var b struct {
				URL string `json:"webhookurl"`
			}
			_ = json.NewDecoder(r.Body).Decode(&b)
			s.webhook = b.URL
			tfOK(w, 200, map[string]any{"Details": "set"})
		case "/chat/send/text":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			f.sends = append(f.sends, b)
			switch f.sendMode {
			case "400":
				tfErr(w, 400, "invalid Phone")
			case "500":
				tfErr(w, 500, "error sending message: write: broken pipe")
			case "nosession":
				tfErr(w, 500, "no session")
			case "slow":
				f.mu.Unlock()
				time.Sleep(600 * time.Millisecond)
				f.mu.Lock()
				tfOK(w, 200, map[string]any{"Details": "Sent", "Id": b["Id"]})
			case "reset":
				hj, _ := w.(http.Hijacker)
				c, _, _ := hj.Hijack()
				c.Close()
			default:
				tfOK(w, 200, map[string]any{"Details": "Sent", "Id": b["Id"], "Timestamp": time.Now().Unix()})
			}
		case "/chat/send/image", "/chat/send/video", "/chat/send/audio", "/chat/send/document":
			// The body is read in full: a stream cut short is an error, as the real provider's decoder would answer.
			var b map[string]any
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
				tfErr(w, 400, "could not decode Payload")
				return
			}
			b["_path"] = r.URL.Path
			f.mediaSends = append(f.mediaSends, b)
			switch f.sendMode {
			case "400":
				tfErr(w, 400, "invalid Phone")
			case "500":
				tfErr(w, 500, "error sending message: write: broken pipe")
			case "slow":
				f.mu.Unlock()
				time.Sleep(600 * time.Millisecond)
				f.mu.Lock()
				tfOK(w, 200, map[string]any{"Details": "Sent", "Id": b["Id"]})
			default:
				tfOK(w, 200, map[string]any{"Details": "Sent", "Id": b["Id"], "Timestamp": time.Now().Unix()})
			}
		case "/group/info":
			tfOK(w, 200, map[string]any{"Name": f.groupName, "JID": r.URL.Query().Get("groupJID")})
		case "/chat/conversations":
			var chats []map[string]any
			for _, c := range s.chats {
				chats = append(chats, map[string]any{"chat_jid": c})
			}
			tfOK(w, 200, map[string]any{"chats": chats, "has_more": false, "next_offset": len(chats)})
		case "/chat/messages":
			chat := r.URL.Query().Get("chat_jid")
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			before, _ := strconv.Atoi(r.URL.Query().Get("before"))
			all := s.history[chat]
			var page []map[string]any
			for _, m := range all {
				if before == 0 || int(m["id"].(int)) < before {
					page = append(page, m)
				}
			}
			more := len(page) > limit
			if more {
				page = page[:limit]
			}
			next := 0
			if len(page) > 0 {
				next = page[len(page)-1]["id"].(int)
			}
			tfOK(w, 200, map[string]any{"messages": page, "has_more": more, "next_before": next})
		default:
			if id, ok := strings.CutPrefix(r.URL.Path, "/chat/media/"); ok {
				f.serveMedia(w, r, s, id)
				return
			}
			tfErr(w, 404, "not found")
		}
	})
}

func (f *fakeTefway) serveMedia(w http.ResponseWriter, r *http.Request, s *tfSession, id string) {
	retry := strings.HasSuffix(id, "/retry")
	ack := strings.HasSuffix(id, "/ack")
	id = strings.TrimSuffix(strings.TrimSuffix(id, "/retry"), "/ack")
	m := f.media[id]
	if m == nil || m.owner != s.token {
		tfErr(w, 404, "media not found")
		return
	}
	if ack {
		switch {
		case m.noAckRoute:
			tfErr(w, 404, "not found")
		case m.ackFailures > 0:
			m.ackFailures--
			tfErr(w, 500, "media unavailable")
		case m.state != "stored":
			tfOK(w, 409, map[string]any{"state": m.state})
		default:
			m.acks++
			tfOK(w, 200, map[string]any{"acknowledged": true})
		}
		return
	}
	if retry {
		n := 0
		if m.state == "failed" {
			m.state, m.reason, n = "pending", "", 1
			m.retries++
		}
		tfOK(w, 200, map[string]any{"requeued": n})
		return
	}
	switch m.state {
	case "pending":
		tfOK(w, 202, map[string]any{"state": "pending"})
	case "failed":
		tfOK(w, 409, map[string]any{"state": "failed", "reason": m.reason})
	default:
		m.pulls++
		sum := m.sum
		if sum == "" {
			h := sha256.Sum256(m.data)
			sum = hex.EncodeToString(h[:])
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Media-Kind", m.kind)
		w.Header().Set("X-Media-Mime", m.mime)
		w.Header().Set("X-Media-SHA256", sum)
		w.Header().Set("Content-Length", strconv.Itoa(len(m.data)))
		w.WriteHeader(200)
		_, _ = w.Write(m.data)
	}
}

type tfHarness struct {
	e    *hdtest.Env
	ws   hdtest.WS
	s    *whatsapp.Service
	f    *fakeTefway
	srv  *httptest.Server
	conn whatsapp.ConnectionView
	sess *tfSession
}

func newTfHarness(t *testing.T) *tfHarness {
	t.Helper()
	f := newFakeTefway()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	var s *whatsapp.Service
	e := hdtest.New(t, tickets.Register, resources.Register, brands.Register, func(d *deps.Deps, api huma.API, r chi.Router) {
		s = whatsapp.New(d)
		whatsapp.Install(d, s)
		s.Register(api, r)
	})
	cl, err := whatsapp.NewTestTefwayClient(srv.URL, adminTok)
	if err != nil {
		t.Fatal(err)
	}
	// One instance per connection, and the test database is shared: ids no other test uses.
	pfx := "t" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	s.SetTefwayClient(cl, pfx+"a", pfx+"b", pfx+"c", pfx+"d", pfx+"e", pfx+"f")
	ws := e.NewWorkspace()
	h := &tfHarness{e: e, ws: ws, s: s, f: f, srv: srv}
	t.Cleanup(func() { e.Exec(`DELETE FROM whatsapp_inbound_events WHERE workspace_id = $1`, ws.ID) })
	h.conn = h.connect(t)
	h.sess = f.byID[h.sessionID(t, h.conn.ID)]
	return h
}

func (h *tfHarness) sessionID(t *testing.T, conn uuid.UUID) string {
	var id string
	h.e.Scalar(`SELECT session_id FROM whatsapp_connections WHERE id = $1`, &id, conn)
	return id
}

func (h *tfHarness) connect(t *testing.T) whatsapp.ConnectionView {
	t.Helper()
	var pv whatsapp.ProvidersView
	h.e.Do("GET", "/v1/whatsapp/providers", h.ws.Admin.As(h.ws), nil).Want(t, 200).JSON(t, &pv)
	var c whatsapp.ConnectionView
	h.e.Do("POST", "/v1/whatsapp/tefway/connections", h.ws.Admin.As(h.ws), map[string]any{"name": "Suporte QR", "instance": pv.TefwayInstances[0]}).Want(t, 201).JSON(t, &c)
	return c
}

func tfSign(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *tfHarness) post(t *testing.T, conn uuid.UUID, path string, body []byte, sig string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", h.e.Srv.URL+path+conn.String(), bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if sig != "" {
		req.Header.Set("x-hmac-signature", sig)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

const tfHook = "/v1/whatsapp/tefway/hooks/"

func (h *tfHarness) hook(t *testing.T, body []byte) int {
	return h.post(t, h.conn.ID, tfHook, body, tfSign(body, h.sess.secret))
}

func envelope(typ string, userID string, event any) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "event": event, "instanceName": "inst", "userID": userID})
	return b
}

func msgEvent(chat, id, text string, ts time.Time) map[string]any {
	return map[string]any{"Info": map[string]any{"Chat": chat, "Sender": chat, "IsFromMe": false, "IsGroup": false, "ID": id, "PushName": "Ana Souza", "Timestamp": ts.UTC().Format(time.RFC3339)},
		"Message": map[string]any{"conversation": text}}
}

func rcptEvent(chat, typ string, ts time.Time, ids ...string) map[string]any {
	return map[string]any{"Chat": chat, "Sender": chat, "IsGroup": false, "MessageIDs": ids, "Timestamp": ts.UTC().Format(time.RFC3339), "Type": typ}
}

func (h *tfHarness) drain(t *testing.T) {
	t.Helper()
	for i := 0; i < 20; i++ {
		n := 0
		for _, raw := range h.e.Jobs(jobs.WhatsAppInboundArgs{}.Kind(), h.ws.ID) {
			var a jobs.WhatsAppInboundArgs
			_ = json.Unmarshal(raw, &a)
			if err := h.s.ProcessInbound(h.e.Ctx, a); err != nil {
				t.Fatalf("inbound: %v", err)
			}
			n++
		}
		for _, raw := range h.e.Jobs(jobs.WhatsAppSendArgs{}.Kind(), h.ws.ID) {
			var a jobs.WhatsAppSendArgs
			_ = json.Unmarshal(raw, &a)
			if err := h.s.Send(h.e.Ctx, a); err != nil {
				t.Fatalf("send: %v", err)
			}
			n++
		}
		for _, raw := range h.e.Jobs(jobs.TicketTriggerArgs{}.Kind(), h.ws.ID) {
			var a jobs.TicketTriggerArgs
			_ = json.Unmarshal(raw, &a)
			if err := tickets.RunTrigger(h.e.Ctx, h.e.D, a); err != nil {
				t.Fatalf("trigger: %v", err)
			}
			n++
		}
		if n == 0 {
			return
		}
	}
	t.Fatal("jobs did not settle")
}

func (h *tfHarness) ticket(t *testing.T) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	h.e.Scalar(`SELECT wt.ticket_id FROM whatsapp_tickets wt WHERE wt.workspace_id = $1 AND wt.wa_id = $2 ORDER BY wt.created_at DESC LIMIT 1`, &id, h.ws.ID, tfPhone)
	return id
}

func (h *tfHarness) inbound(t *testing.T, id, text string) {
	t.Helper()
	if got := h.hook(t, envelope("Message", h.sess.id, msgEvent(tfPhone+"@s.whatsapp.net", id, text, time.Now()))); got != 200 {
		t.Fatalf("hook %d", got)
	}
	h.drain(t)
}

func (h *tfHarness) reply(t *testing.T, tid uuid.UUID, text string) uuid.UUID {
	t.Helper()
	var m struct {
		ID uuid.UUID `json:"id"`
	}
	h.e.Do("POST", "/v1/tickets/"+tid.String()+"/messages", h.ws.Agent.As(h.ws), map[string]any{"kind": "reply", "body_html": "<p>" + text + "</p>"}).Want(t, 201).JSON(t, &m)
	return m.ID
}

func (h *tfHarness) deliveryOf(t *testing.T, mid uuid.UUID) (status, providerStatus, providerID string) {
	t.Helper()
	row := h.e.D.DB.Pool.QueryRow(h.e.Ctx, `SELECT delivery_status, COALESCE(delivery_meta->>'provider_status',''), COALESCE(provider_message_id,'') FROM messages WHERE id = $1`, mid)
	if err := row.Scan(&status, &providerStatus, &providerID); err != nil {
		t.Fatal(err)
	}
	return
}

func hdtestBearer(token string, ws hdtest.WS) hdtest.Auth {
	return hdtest.Auth{Bearer: token, Workspace: ws.ID}
}
func hdtestAnon() hdtest.Auth { return hdtest.Auth{} }

func (f *fakeTefway) setDown(d bool)   { f.mu.Lock(); f.down = d; f.mu.Unlock() }
func (f *fakeTefway) setMode(m string) { f.mu.Lock(); f.sendMode = m; f.mu.Unlock() }
func (f *fakeTefway) sendCount() int   { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sends) }
func (f *fakeTefway) firstSend() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) == 0 {
		return nil
	}
	return f.sends[0]
}
