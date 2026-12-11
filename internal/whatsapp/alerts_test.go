package whatsapp_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/useopendesk/opendesk/internal/whatsapp"
)

func (h *harness) alerts(t *testing.T, kind string) (notes, rows int) {
	t.Helper()
	h.e.Scalar(`SELECT count(*) FROM notifications WHERE workspace_id = $1 AND type = 'whatsapp_delivery_alert' AND data->>'kind' = $2`, &notes, h.ws.ID, kind)
	h.e.Scalar(`SELECT count(*) FROM whatsapp_event_alerts WHERE workspace_id = $1 AND kind = $2`, &rows, h.ws.ID, kind)
	return
}

func (h *harness) sweep(t *testing.T, s *whatsapp.Service) int {
	t.Helper()
	n, err := s.EvaluateAlerts(h.e.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// ageMinutes makes a delivery older without settling it.
func (h *harness) ageMinutes(t *testing.T, id any, min int) {
	t.Helper()
	h.e.Exec(`UPDATE whatsapp_inbound_events SET received_at = now() - make_interval(mins => $2) WHERE id = $1`, id, min)
}

func TestAlertStalePendingOncePerConditionAcrossSweepsAndRestart(t *testing.T) {
	h := newHarness(t)
	a := h.accept(t, messageBody(phoneID, "wamid.s1", customer, "secret customer text"))
	h.sweep(t, h.s)
	if notes, rows := h.alerts(t, "stale_pending"); notes != 0 || rows != 0 {
		t.Fatal("a fresh pending delivery alerted")
	}
	h.ageMinutes(t, a.EventID, 45)
	h.sweep(t, h.s)
	// Owner and admin are told; the agent and the viewer are not.
	if notes, rows := h.alerts(t, "stale_pending"); notes != 2 || rows != 1 {
		t.Fatalf("notes=%d rows=%d", notes, rows)
	}
	for i := 0; i < 3; i++ {
		h.sweep(t, h.s)
	}
	// A restarted process is a new service over the same database.
	h.sweep(t, whatsapp.New(h.e.D))
	if notes, _ := h.alerts(t, "stale_pending"); notes != 2 {
		t.Fatalf("repeated sweeps notified again: %d", notes)
	}
	var agent int
	h.e.Scalar(`SELECT count(*) FROM notifications WHERE user_id = ANY($1) AND type = 'whatsapp_delivery_alert'`, &agent, []any{h.ws.Agent.ID, h.ws.Viewer.ID})
	if agent != 0 {
		t.Fatalf("non-admins notified: %d", agent)
	}
	// No content: not the text, nor the payload.
	var data string
	h.e.Scalar(`SELECT data::text FROM notifications WHERE workspace_id = $1 AND type = 'whatsapp_delivery_alert' LIMIT 1`, &data, h.ws.ID)
	if strings.Contains(data, "secret customer text") || strings.Contains(data, customer) || strings.Contains(data, appSecret) {
		t.Fatalf("alert carries content: %s", data)
	}
}

func TestAlertConcurrentSweepsRaiseOnce(t *testing.T) {
	h := newHarness(t)
	a := h.accept(t, messageBody(phoneID, "wamid.c1", customer, "hi"))
	h.ageMinutes(t, a.EventID, 45)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := h.s.EvaluateAlerts(h.e.Ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if notes, rows := h.alerts(t, "stale_pending"); notes != 2 || rows != 1 {
		t.Fatalf("notes=%d rows=%d", notes, rows)
	}
}

func TestAlertRecoveryAndReAlert(t *testing.T) {
	h := newHarness(t)
	a := h.accept(t, messageBody(phoneID, "wamid.r1", customer, "hi"))
	h.ageMinutes(t, a.EventID, 45)
	h.sweep(t, h.s)
	// Unresolved for a day: told again, once.
	h.e.Exec(`UPDATE whatsapp_event_alerts SET alerted_at = now() - interval '25 hours'`)
	h.sweep(t, h.s)
	h.sweep(t, h.s)
	if notes, _ := h.alerts(t, "stale_pending"); notes != 4 {
		t.Fatalf("repeat after 24h: %d", notes)
	}
	// Applied: the alert is forgotten.
	h.drain(t)
	h.sweep(t, h.s)
	if _, rows := h.alerts(t, "stale_pending"); rows != 0 {
		t.Fatal("alert survived recovery")
	}
	// A new stalled delivery alerts again at once.
	b := h.accept(t, messageBody(phoneID, "wamid.r2", customer, "again"))
	h.ageMinutes(t, b.EventID, 45)
	h.sweep(t, h.s)
	if notes, rows := h.alerts(t, "stale_pending"); notes != 6 || rows != 1 {
		t.Fatalf("new condition: notes=%d rows=%d", notes, rows)
	}
}

func TestAlertFailedAndBacklog(t *testing.T) {
	h := newHarness(t)
	a := h.accept(t, messageBody(phoneID, "wamid.f1", customer, "hi"))
	h.e.Exec(`UPDATE whatsapp_inbound_events SET status = 'failed', last_error = 'boom' WHERE id = $1`, a.EventID)
	h.sweep(t, h.s)
	if notes, rows := h.alerts(t, "failed"); notes != 2 || rows != 1 {
		t.Fatalf("failed: notes=%d rows=%d", notes, rows)
	}
	h.e.Exec(`INSERT INTO whatsapp_inbound_events (id, workspace_id, connection_id, external_event_id, payload)
		SELECT gen_random_uuid(), $1, $2, 'bulk' || g, '{}' FROM generate_series(1, 100) g`, h.ws.ID, h.conn.ID)
	t.Cleanup(func() { h.e.Exec(`DELETE FROM whatsapp_inbound_events WHERE connection_id = $1`, h.conn.ID) })
	h.sweep(t, h.s)
	if notes, rows := h.alerts(t, "backlog"); notes != 2 || rows != 1 {
		t.Fatalf("backlog: notes=%d rows=%d", notes, rows)
	}
	// Retry (failed -> pending) clears the failed alert on the next sweep.
	h.e.Do("POST", "/v1/whatsapp/events/"+a.EventID.String()+"/retry", h.ws.Admin.As(h.ws), nil).Want(t, 202)
	h.sweep(t, h.s)
	if _, rows := h.alerts(t, "failed"); rows != 0 {
		t.Fatal("failed alert survived the retry")
	}
}

func TestAlertIsolatedPerWorkspace(t *testing.T) {
	h := newHarness(t)
	other := h.e.NewWorkspace()
	a := h.accept(t, messageBody(phoneID, "wamid.i1", customer, "hi"))
	h.ageMinutes(t, a.EventID, 45)
	h.sweep(t, h.s)
	var n int
	h.e.Scalar(`SELECT count(*) FROM notifications WHERE workspace_id = $1 AND type = 'whatsapp_delivery_alert'`, &n, other.ID)
	if n != 0 {
		t.Fatalf("another workspace was notified: %d", n)
	}
	// An event row claiming another workspace for this connection is not counted for it.
	h.e.Exec(`UPDATE whatsapp_inbound_events SET workspace_id = $1 WHERE id = $2`, other.ID, a.EventID)
	h.e.Exec(`DELETE FROM whatsapp_event_alerts WHERE workspace_id = ANY($1)`, []any{h.ws.ID, other.ID})
	h.e.Exec(`DELETE FROM notifications WHERE workspace_id = ANY($1)`, []any{h.ws.ID, other.ID})
	h.sweep(t, h.s)
	h.e.Scalar(`SELECT count(*) FROM notifications WHERE type = 'whatsapp_delivery_alert' AND workspace_id = ANY($1)`, &n, []any{h.ws.ID, other.ID})
	if n != 0 {
		t.Fatalf("a mismatched row alerted: %d", n)
	}
}

func TestDisconnectRefusedWhileDeliveriesUnresolved(t *testing.T) {
	h := newHarness(t)
	a := h.accept(t, messageBody(phoneID, "wamid.d1", customer, "keep me"))
	path := "/v1/whatsapp/connections/" + h.conn.ID.String()
	wantCode(t, h.e.Do("DELETE", path, h.ws.Admin.As(h.ws), nil).Want(t, 409), "whatsapp_unresolved_deliveries")
	if h.eventCount(t) != 1 || h.eventStatus(t, a.EventID) != "pending" {
		t.Fatal("pending delivery lost")
	}
	h.e.Exec(`UPDATE whatsapp_inbound_events SET status = 'failed' WHERE id = $1`, a.EventID)
	h.e.Do("DELETE", path, h.ws.Admin.As(h.ws), nil).Want(t, 409)
	if h.eventCount(t) != 1 {
		t.Fatal("failed delivery lost")
	}
	// Recovery: queued again, applied, then the number can go and come back.
	h.e.Do("POST", "/v1/whatsapp/events/"+a.EventID.String()+"/retry", h.ws.Admin.As(h.ws), nil).Want(t, 202)
	h.drain(t)
	if h.eventStatus(t, a.EventID) != "applied" {
		t.Fatal("delivery not applied")
	}
	h.e.Do("DELETE", path, h.ws.Admin.As(h.ws), nil).Want(t, 204)
	h.connect(t, phoneID)
	if m, tk := h.inboundMessages(t, "wamid.d1"); m != 1 || tk != 1 {
		t.Fatalf("messages=%d tickets=%d", m, tk)
	}
}

func TestDiscardUnresolvedIsExplicitAuditedAndAdminOnly(t *testing.T) {
	h := newHarness(t)
	h.accept(t, messageBody(phoneID, "wamid.x1", customer, "bye"))
	path := "/v1/whatsapp/connections/" + h.conn.ID.String() + "?discard_unresolved=true"
	h.e.Do("DELETE", path, h.ws.Agent.As(h.ws), nil).Want(t, 403)
	if h.eventCount(t) != 1 {
		t.Fatal("an agent erased a delivery")
	}
	other := h.e.NewWorkspace()
	h.e.Do("DELETE", path, other.Admin.As(other), nil).Want(t, 404)
	if h.eventCount(t) != 1 {
		t.Fatal("another workspace's admin erased a delivery")
	}
	h.e.Do("DELETE", path, h.e.SignedIn(h.ws.Admin, false).As(h.ws), nil).Want(t, 204)
	if h.eventCount(t) != 0 {
		t.Fatal("explicit discard did not erase")
	}
	var detail string
	h.e.Scalar(`SELECT data::text FROM audit_logs WHERE workspace_id = $1 AND action = 'whatsapp.disconnected'`, &detail, h.ws.ID)
	if !strings.Contains(detail, `"discarded_pending": 1`) && !strings.Contains(detail, `"discarded_pending":1`) {
		t.Fatalf("discard not audited: %s", detail)
	}
}

func TestDisconnectWithOnlySettledDeliveriesWorks(t *testing.T) {
	h := newHarness(t)
	h.deliver(t, messageBody(phoneID, "wamid.ok", customer, "done"))
	h.e.Do("DELETE", "/v1/whatsapp/connections/"+h.conn.ID.String(), h.ws.Admin.As(h.ws), nil).Want(t, 204)
}

// A delivery Meta got a 200 for is never lost to a disconnect that raced it.
func TestConcurrentDisconnectAndWebhookNeverLoseAnAckedDelivery(t *testing.T) {
	h := newHarness(t)
	for i := 0; i < 6; i++ {
		var wg sync.WaitGroup
		var acked, status int
		var mu sync.Mutex
		for j := 0; j < 4; j++ {
			wg.Add(1)
			go func(j int) {
				defer wg.Done()
				body := messageBody(phoneID, fmt.Sprintf("wamid.race%d.%d", i, j), customer, "x")
				if h.post(t, h.conn.ID, body, sign(body, appSecret)) == 200 {
					mu.Lock()
					acked++
					mu.Unlock()
				}
			}(j)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			status = h.e.Do("DELETE", "/v1/whatsapp/connections/"+h.conn.ID.String(), h.ws.Admin.As(h.ws), nil).Status
		}()
		wg.Wait()
		switch status {
		case 204:
			if acked != 0 {
				t.Fatalf("iteration %d: %d acked deliveries vanished with the number", i, acked)
			}
			h.conn = h.connect(t, phoneID)
		case 409:
			var got int
			h.e.Scalar(`SELECT count(*) FROM whatsapp_inbound_events WHERE connection_id = $1 AND status = 'pending'`, &got, h.conn.ID)
			if got != acked {
				t.Fatalf("iteration %d: acked %d, stored %d", i, acked, got)
			}
			h.e.Exec(`UPDATE whatsapp_inbound_events SET status = 'applied' WHERE workspace_id = $1`, h.ws.ID)
		default:
			t.Fatalf("delete answered %d", status)
		}
	}
}

func TestConcurrentDisconnectAndRetryKeepTheDelivery(t *testing.T) {
	h := newHarness(t)
	a := h.accept(t, messageBody(phoneID, "wamid.rt", customer, "x"))
	h.e.Exec(`UPDATE whatsapp_inbound_events SET status = 'failed' WHERE id = $1`, a.EventID)
	var wg sync.WaitGroup
	codes := make([]int, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		codes[0] = h.e.Do("POST", "/v1/whatsapp/events/"+a.EventID.String()+"/retry", h.ws.Admin.As(h.ws), nil).Status
	}()
	go func() {
		defer wg.Done()
		codes[1] = h.e.Do("DELETE", "/v1/whatsapp/connections/"+h.conn.ID.String(), h.ws.Admin.As(h.ws), nil).Status
	}()
	wg.Wait()
	if codes[1] != 409 || h.eventCount(t) != 1 {
		t.Fatalf("retry=%d delete=%d events=%d", codes[0], codes[1], h.eventCount(t))
	}
}

// With a second factor enabled, erasing deliveries needs a session that passed it.
func TestDiscardUnresolvedNeedsTheSecondFactor(t *testing.T) {
	h := newHarness(t)
	h.accept(t, messageBody(phoneID, "wamid.mfa", customer, "keep"))
	h.e.Exec(`UPDATE users SET totp_enabled = true WHERE id = $1`, h.ws.Admin.ID)
	path := "/v1/whatsapp/connections/" + h.conn.ID.String() + "?discard_unresolved=true"
	if got := h.e.Do("DELETE", path, h.e.SignedIn(h.ws.Admin, false).As(h.ws), nil).Status; got < 400 || got >= 500 {
		t.Fatalf("without the second factor: %d", got)
	}
	if h.eventCount(t) != 1 {
		t.Fatal("delivery erased without the second factor")
	}
	u := h.e.SignedIn(h.ws.Admin, true)
	h.e.Do("DELETE", path, u.As(h.ws), nil).Want(t, 204)
	if h.eventCount(t) != 0 {
		t.Fatal("verified discard did not erase")
	}
}

// A sign-in older than the owner-level window does not authorize erasing deliveries either.
func TestDiscardUnresolvedNeedsARecentSignIn(t *testing.T) {
	h := newHarness(t)
	h.accept(t, messageBody(phoneID, "wamid.old", customer, "keep"))
	u := h.e.SignedIn(h.ws.Admin, false)
	h.e.Exec(`UPDATE sessions SET created_at = now() - interval '13 hours' WHERE user_id = $1`, u.ID)
	path := "/v1/whatsapp/connections/" + h.conn.ID.String() + "?discard_unresolved=true"
	h.e.Do("DELETE", path, u.As(h.ws), nil).Want(t, 403)
	if h.eventCount(t) != 1 {
		t.Fatal("delivery erased on a stale sign-in")
	}
}

// A brand holding a WhatsApp number cannot be deleted around the disconnect guard.
func TestBrandWithAWhatsAppNumberCannotBeDeleted(t *testing.T) {
	h := newHarness(t)
	var brand struct {
		ID string `json:"id"`
	}
	h.e.Do("POST", "/v1/brands", h.ws.Admin.As(h.ws), map[string]any{"name": "Second", "slug": "second-" + h.ws.Slug}).Want(t, 201).JSON(t, &brand)
	h.e.Exec(`UPDATE whatsapp_connections SET brand_id = $2 WHERE id = $1`, h.conn.ID, brand.ID)
	h.accept(t, messageBody(phoneID, "wamid.brand", customer, "keep"))
	wantCode(t, h.e.Do("DELETE", "/v1/brands/"+brand.ID, h.ws.Admin.As(h.ws), nil).Want(t, 409), "brand_in_use")
	if h.eventCount(t) != 1 {
		t.Fatal("brand deletion reached the deliveries")
	}
}

// A backlog hovering around its threshold alerts once, and is forgotten only when it halves.
func TestBacklogAlertHasHysteresis(t *testing.T) {
	h := newHarness(t)
	h.e.Exec(`INSERT INTO whatsapp_inbound_events (id, workspace_id, connection_id, external_event_id, payload)
		SELECT gen_random_uuid(), $1, $2, 'b' || g, '{}' FROM generate_series(1, 100) g`, h.ws.ID, h.conn.ID)
	h.sweep(t, h.s)
	trim := func(keep int) {
		h.e.Exec(`DELETE FROM whatsapp_inbound_events WHERE connection_id = $1 AND external_event_id NOT IN (
			SELECT external_event_id FROM whatsapp_inbound_events WHERE connection_id = $1 ORDER BY external_event_id LIMIT $2)`, h.conn.ID, keep)
	}
	trim(60)
	h.sweep(t, h.s)
	h.e.Exec(`INSERT INTO whatsapp_inbound_events (id, workspace_id, connection_id, external_event_id, payload)
		SELECT gen_random_uuid(), $1, $2, 'c' || g, '{}' FROM generate_series(1, 45) g`, h.ws.ID, h.conn.ID)
	h.sweep(t, h.s)
	if notes, rows := h.alerts(t, "backlog"); notes != 2 || rows != 1 {
		t.Fatalf("oscillation alerted again: notes=%d rows=%d", notes, rows)
	}
	trim(20)
	h.sweep(t, h.s)
	if _, rows := h.alerts(t, "backlog"); rows != 0 {
		t.Fatal("alert kept after the backlog halved")
	}
}
