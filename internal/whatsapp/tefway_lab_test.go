package whatsapp_test

import (
	"context"
	"os"
	"strings"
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

	"github.com/useopendesk/opendesk/internal/whatsapp"
)

// ACTUAL_PROVIDER_OFFLINE: the client against a real Tefway WhatsApp instance (the lab image)
// on an isolated network with no external egress, synthetic credentials and no paired account.
// Skipped unless TEFWAY_LAB_URL and TEFWAY_LAB_ADMIN point at one. It proves the wire formats
// the adapter relies on (create, configure, status, QR, history, delete); it cannot prove
// anything that needs a paired WhatsApp session.
func mustUUID() uuid.UUID { return uuid.New() }

func TestTefwayActualProviderOffline(t *testing.T) {
	url, admin := os.Getenv("TEFWAY_LAB_URL"), os.Getenv("TEFWAY_LAB_ADMIN")
	if url == "" || admin == "" {
		t.Skip("no lab provider (TEFWAY_LAB_URL, TEFWAY_LAB_ADMIN)")
	}
	cl, err := whatsapp.NewTestTefwayClient(url, admin)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	token := "lab-token-" + strings.Repeat("a", 24)
	secret := strings.Repeat("s", 40)
	id, err := cl.CreateSession(ctx, "lab-session", token, "http://lab-receiver.invalid:9/hook", secret)
	if err != nil || id == "" {
		t.Fatalf("create: %v", err)
	}
	defer func() {
		if err := cl.DeleteSession(context.Background(), id); err != nil {
			t.Errorf("delete: %v", err)
		}
		if err := cl.DeleteSession(context.Background(), id); err != nil {
			t.Errorf("delete is not idempotent: %v", err)
		}
	}()
	// A short signing secret and a wrong administrator credential are refused with typed errors.
	if _, err := cl.CreateSession(ctx, "x", "tok2-"+strings.Repeat("b", 24), "", "short"); !whatsapp.IsProviderKind(err, whatsapp.ProviderRejected) {
		t.Errorf("short secret: %v", err)
	}
	bad, _ := whatsapp.NewTestTefwayClient(url, "wrong-admin-credential")
	if _, err := bad.CreateSession(ctx, "x", "tok3-"+strings.Repeat("c", 24), "", secret); !whatsapp.IsProviderKind(err, whatsapp.ProviderUnauthorized) {
		t.Errorf("wrong admin credential: %v", err)
	}
	if _, err := cl.Status(ctx, "not-a-session-token"); !whatsapp.IsProviderKind(err, whatsapp.ProviderUnauthorized) {
		t.Errorf("unknown session token: %v", err)
	}
	if err := cl.Configure(ctx, token, "http://lab-receiver.invalid:9/hook", secret); err != nil {
		t.Fatalf("configure: %v", err)
	}
	info, err := cl.Status(ctx, token)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	state, reason := whatsapp.MapSessionStatus(info.Connected, info.LoggedIn, info.JID, info.QRWaiting)
	if state != whatsapp.StateStopped {
		t.Fatalf("fresh session maps to %s/%s (%+v)", state, reason, info)
	}
	// No QR before the session runs: a typed conflict, not an empty success.
	if _, err := cl.QR(ctx, token); !whatsapp.IsProviderKind(err, whatsapp.ProviderConflict) {
		t.Errorf("QR before start: %v", err)
	}
	// An unpaired, unconnected session: sending provably did not happen (no session).
	_, err = cl.SendText(ctx, token, "5511999990001", "synthetic", whatsapp.TefwayClientID(mustUUID()))
	if err == nil || whatsapp.ClassifySendOutcome(err) != 0 { // 0 = sendRetry
		t.Errorf("send without a session: %v (class %d)", err, whatsapp.ClassifySendOutcome(err))
	}
	// Start is accepted, but with no egress the provider never reaches WhatsApp: no QR appears and
	// the status stays "stopped". A QR (and everything after it) needs LIVE_VALIDATION_REQUIRED.
	if err := cl.Start(ctx, token); err != nil {
		t.Fatalf("start: %v", err)
	}
	time.Sleep(3 * time.Second)
	if info, err = cl.Status(ctx, token); err != nil {
		t.Fatalf("status after start: %v", err)
	}
	if state, _ = whatsapp.MapSessionStatus(info.Connected, info.LoggedIn, info.JID, info.QRWaiting); state != whatsapp.StateStopped || info.QRWaiting {
		t.Errorf("offline start: %s %+v", state, info)
	}
	if _, err := cl.QR(ctx, token); !whatsapp.IsProviderKind(err, whatsapp.ProviderConflict) {
		t.Errorf("QR with no egress: %v", err)
	}
	// Stop and logout on a session that is not running are no-ops.
	if err := cl.Disconnect(ctx, token); err != nil {
		t.Errorf("disconnect: %v", err)
	}
	if err := cl.Logout(ctx, token); err != nil {
		t.Errorf("logout: %v", err)
	}
	// History: empty, typed, paginated shape.
	chats, more, _, err := cl.ListChats(ctx, token, 0, 100)
	if err != nil || len(chats) != 0 || more {
		t.Errorf("chats: %v %v %v", chats, more, err)
	}
	page, err := cl.ListMessages(ctx, token, "5511999990001@s.whatsapp.net", 0, 100)
	if err != nil || len(page.Messages) != 0 || page.HasMore {
		t.Errorf("messages: %+v %v", page, err)
	}
}

// ACTUAL_PROVIDER_OFFLINE, through the product: the settings API of a workspace driving the real
// provider instance (isolated, no egress, no paired account): create, status, start, QR refusal,
// stop, logout and delete, then the provider no longer knows the session.
func TestTefwayProductAPIAgainstActualProviderOffline(t *testing.T) {
	url, admin := os.Getenv("TEFWAY_LAB_URL"), os.Getenv("TEFWAY_LAB_ADMIN")
	if url == "" || admin == "" {
		t.Skip("no lab provider (TEFWAY_LAB_URL, TEFWAY_LAB_ADMIN)")
	}
	var s *whatsapp.Service
	e := hdtest.New(t, tickets.Register, resources.Register, brands.Register, func(d *deps.Deps, api huma.API, r chi.Router) {
		s = whatsapp.New(d)
		whatsapp.Install(d, s)
		s.Register(api, r)
	})
	cl, err := whatsapp.NewTestTefwayClient(url, admin)
	if err != nil {
		t.Fatal(err)
	}
	s.SetTefwayClient(cl)
	ws := e.NewWorkspace()
	a := ws.Admin.As(ws)
	var c whatsapp.ConnectionView
	e.Do("POST", "/v1/whatsapp/tefway/connections", a, map[string]any{"name": "Lab QR"}).Want(t, 201).JSON(t, &c)
	base := "/v1/whatsapp/connections/" + c.ID.String()
	var sv whatsapp.SessionView
	e.Do("GET", base+"/session", a, nil).Want(t, 200).JSON(t, &sv)
	if sv.State != whatsapp.StateStopped || !sv.ProviderReachable {
		t.Fatalf("fresh: %+v", sv)
	}
	e.Do("POST", base+"/session/start", a, nil).Want(t, 200)
	time.Sleep(2 * time.Second)
	e.Do("GET", base+"/session/qr", a, nil).Want(t, 409) // no egress: no QR is ever produced
	e.Do("POST", base+"/session/stop", a, nil).Want(t, 200)
	e.Do("POST", base+"/session/logout", a, map[string]any{"confirm": true}).Want(t, 200)
	var raw []byte
	e.Scalar(`SELECT credentials_enc FROM whatsapp_connections WHERE id = $1`, &raw, c.ID)
	if len(raw) == 0 {
		t.Fatal("no sealed credentials")
	}
	e.Do("DELETE", base+"?delete_session=true", a, nil).Want(t, 204)
	e.Do("GET", base+"/session", a, nil).Want(t, 404)
}
