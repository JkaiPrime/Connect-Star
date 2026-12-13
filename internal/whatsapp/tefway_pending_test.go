package whatsapp_test

import (
	"strings"
	"testing"
)

// MVP-03: a Tefway session that still holds undelivered events is never destroyed silently.
// SYNTHETIC_PROVIDER: the fake provider holds the events and mirrors the provider's refusal.
func TestTefwayDeletionKeepsUnresolvedProviderEventsUnlessExplicitlyDiscarded(t *testing.T) {
	h := newTfHarness(t)
	conn := h.connect(t)
	sid := h.sessionID(t, conn.ID)
	h.f.byID[sid].held = 3
	path := "/v1/whatsapp/connections/" + conn.ID.String()
	// Refused up front: nothing removed, the connection and the provider session stay.
	wantCode(t, h.e.Do("DELETE", path, h.ws.Admin.As(h.ws), nil).Want(t, 409), "whatsapp_provider_unresolved_events")
	if h.count(`SELECT count(*) FROM whatsapp_connections WHERE id = $1`, conn.ID) != 1 || h.f.byID[sid] == nil {
		t.Fatal("a refused deletion removed the connection or the session")
	}
	// Explicit discard needs the owner-level sign-in; a stale one is refused and still removes nothing.
	u := h.e.SignedIn(h.ws.Admin, false)
	h.e.Exec(`UPDATE sessions SET created_at = now() - interval '13 hours' WHERE user_id = $1`, u.ID)
	h.e.Do("DELETE", path+"?discard_unresolved=true", u.As(h.ws), nil).Want(t, 403)
	if h.f.byID[sid] == nil || h.count(`SELECT count(*) FROM whatsapp_connections WHERE id = $1`, conn.ID) != 1 {
		t.Fatal("an unauthorized discard removed data")
	}
	h.e.Do("DELETE", path+"?discard_unresolved=true", h.e.SignedIn(h.ws.Admin, true).As(h.ws), nil).Want(t, 204)
	if h.f.byID[sid] != nil {
		t.Fatal("the authorized discard left the provider session")
	}
	var detail string
	h.e.Scalar(`SELECT data::text FROM audit_logs WHERE workspace_id = $1 AND action = 'whatsapp.disconnected'`, &detail, h.ws.ID)
	if !strings.Contains(detail, `"discarded_provider": 3`) && !strings.Contains(detail, `"discarded_provider":3`) {
		t.Fatalf("the destruction was not audited with what it erased: %s", detail)
	}
}

// A provider that refuses later (events arrived after the check) keeps the row queued and
// retries; the explicit choice carried by the row, never a retry, erases.
func TestTefwayCleanupRowKeepsRefusedSessionAndRetriesSafely(t *testing.T) {
	h := newTfHarness(t)
	conn := h.connect(t)
	sid := h.sessionID(t, conn.ID)
	h.f.setDown(true) // the probe cannot answer; the removal is queued
	h.e.Do("DELETE", "/v1/whatsapp/connections/"+conn.ID.String(), h.ws.Admin.As(h.ws), nil).Want(t, 204)
	h.f.setDown(false)
	h.f.byID[sid].held = 2   // events arrived meanwhile
	for i := 0; i < 3; i++ { // repeated cleanup never erases them
		h.e.Exec(`UPDATE whatsapp_session_cleanups SET next_try_at = now() WHERE session_id = $1`, sid)
		_ = h.s.Prune(h.e.Ctx)
		if h.f.byID[sid] == nil || h.count(`SELECT count(*) FROM whatsapp_session_cleanups WHERE session_id = $1 AND discard_unresolved = false`, sid) != 1 {
			t.Fatalf("pass %d: the held session was erased or its row dropped", i)
		}
	}
	h.f.byID[sid].held = 0 // delivered meanwhile
	h.e.Exec(`UPDATE whatsapp_session_cleanups SET next_try_at = now() WHERE session_id = $1`, sid)
	_ = h.s.Prune(h.e.Ctx)
	if h.f.byID[sid] != nil || h.count(`SELECT count(*) FROM whatsapp_session_cleanups WHERE session_id = $1`, sid) != 0 {
		t.Fatal("a drained session was not destroyed")
	}
}

// A WhatsApp request enters the department the workspace's own routing rules choose (channel
// whatsapp), like email and the portal: no WhatsApp-specific routing exists.
func TestTefwayMessageIsRoutedToADepartmentByTheNativeChannelRule(t *testing.T) {
	h := newTfHarness(t)
	var team string
	h.e.Scalar(`INSERT INTO teams (workspace_id, name) VALUES ($1, 'Atendimento') RETURNING id::text`, &team, h.ws.ID)
	h.e.Exec(`INSERT INTO routing_rules (workspace_id, name, conditions, team_id, position) VALUES ($1, 'WhatsApp', '[{"field":"channel","op":"equals","value":"whatsapp"}]', $2, 0)`, h.ws.ID, team)
	h.inbound(t, "wamid.route1", "oi, preciso de ajuda")
	var got string
	h.e.Scalar(`SELECT COALESCE(team_id::text, '') FROM tickets WHERE id = $1`, &got, h.ticket(t))
	if got != team {
		t.Fatalf("the WhatsApp ticket was not routed to the department: %q", got)
	}
}

// G04: a stranded provider session is visible to an admin, retrying it is safe, and discarding
// what it holds needs the owner-level sign-in, is audited and is scoped to the admin's workspace.
func TestTefwayStrandedSessionIsVisibleAndRecoverableByAdmins(t *testing.T) {
	h := newTfHarness(t)
	conn := h.connect(t)
	sid := h.sessionID(t, conn.ID)
	h.f.setDown(true)
	h.e.Do("DELETE", "/v1/whatsapp/connections/"+conn.ID.String(), h.ws.Admin.As(h.ws), nil).Want(t, 204)
	h.f.setDown(false)
	h.f.byID[sid].held = 2
	h.e.Exec(`UPDATE whatsapp_session_cleanups SET next_try_at = now() WHERE session_id = $1`, sid)
	_ = h.s.Prune(h.e.Ctx)

	list := func() string {
		return string(h.e.Do("GET", "/v1/whatsapp/session-cleanups", h.ws.Admin.As(h.ws), nil).Want(t, 200).Body)
	}
	if body := list(); !strings.Contains(body, sid) || !strings.Contains(body, `"attempts":`) {
		t.Fatalf("the stranded session is not listed: %s", body)
	}
	h.e.Do("GET", "/v1/whatsapp/session-cleanups", h.ws.Agent.As(h.ws), nil).Want(t, 403)

	// Retrying is safe: the provider still refuses and nothing is erased.
	h.e.Do("POST", "/v1/whatsapp/session-cleanups/"+sid+"/retry", h.ws.Admin.As(h.ws), nil).Want(t, 202)
	_ = h.s.Prune(h.e.Ctx)
	if h.f.byID[sid] == nil || h.count(`SELECT count(*) FROM whatsapp_session_cleanups WHERE session_id = $1`, sid) != 1 {
		t.Fatal("a retry erased the held session")
	}
	h.e.Do("POST", "/v1/whatsapp/session-cleanups/nope/retry", h.ws.Admin.As(h.ws), nil).Want(t, 404)

	// Discarding needs the second factor and a recent sign-in; an agent cannot.
	h.e.Do("POST", "/v1/whatsapp/session-cleanups/"+sid+"/discard", h.ws.Agent.As(h.ws), nil).Want(t, 403)
	stale := h.e.SignedIn(h.ws.Admin, false)
	h.e.Exec(`UPDATE sessions SET created_at = now() - interval '13 hours' WHERE user_id = $1`, stale.ID)
	h.e.Do("POST", "/v1/whatsapp/session-cleanups/"+sid+"/discard", stale.As(h.ws), nil).Want(t, 403)
	if h.f.byID[sid] == nil {
		t.Fatal("an unauthorized discard erased the session")
	}
	h.e.Do("POST", "/v1/whatsapp/session-cleanups/"+sid+"/discard", h.e.SignedIn(h.ws.Admin, true).As(h.ws), nil).Want(t, 202)
	_ = h.s.Prune(h.e.Ctx)
	if h.f.byID[sid] != nil || h.count(`SELECT count(*) FROM whatsapp_session_cleanups WHERE session_id = $1`, sid) != 0 {
		t.Fatal("the authorized discard did not destroy the session")
	}
	if h.count(`SELECT count(*) FROM audit_logs WHERE workspace_id = $1 AND action IN ('whatsapp.session_cleanup_retried','whatsapp.session_cleanup_discarded')`, h.ws.ID) != 2 {
		t.Fatal("the retry and the discard were not both audited")
	}
}
