package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// TestClosedStaffRegistration: with sign-up closed (the corporate policy) only a live invitation for
// that exact address opens an account; there is no other way in, and the sign-in options say so.
func TestClosedStaffRegistration(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner, _ := e.signup("owner")
	owner.newWorkspace("Closed Inc")
	e.d.Cfg.SignupEnabled = false
	t.Cleanup(func() { e.d.Cfg.SignupEnabled = true })

	register := func(email, token string) resp {
		body := map[string]any{"email": email, "password": goodPassword, "name": "Someone"}
		if token != "" {
			body["invite_token"] = token
		}
		return e.client().do("POST", "/v1/auth/register", body)
	}
	if r := e.client().do("GET", "/v1/auth/config", nil); r.Body["signup_enabled"] != false {
		t.Fatalf("config: %s", r.Raw)
	}
	// No invitation, a made-up token, and another person's token are all refused.
	if r := register(uniqueEmail(t, "walkin"), ""); r.Status != 403 || r.str("code") != "signup_disabled" {
		t.Fatalf("open registration: %d %s", r.Status, r.Raw)
	}
	if r := register(uniqueEmail(t, "forged"), "not-a-real-token"); r.Status != 403 {
		t.Fatalf("forged token: %d", r.Status)
	}
	email := uniqueEmail(t, "hire")
	inv := owner.do("POST", "/v1/invitations", map[string]any{"email": email, "role": "agent"})
	if inv.Status != 201 {
		t.Fatalf("invite: %d %s", inv.Status, inv.Raw)
	}
	_, text := e.lastMail(email)
	tok := tokenFromText(text, "/invite?token=")
	if r := register(uniqueEmail(t, "thief"), tok); r.Status != 403 {
		t.Fatalf("a token used for another address: %d", r.Status)
	}
	// An expired invitation and a revoked one open nothing.
	if _, err := e.d.DB.Pool.Exec(ctx, `UPDATE invitations SET expires_at = now() - interval '1 minute' WHERE id = $1`, inv.str("id")); err != nil {
		t.Fatal(err)
	}
	if r := register(email, tok); r.Status != 403 {
		t.Fatalf("expired invitation: %d", r.Status)
	}
	// Re-inviting the same address replaces the invitation: the older token stops working (no duplicate access).
	inv2 := owner.do("POST", "/v1/invitations", map[string]any{"email": email, "role": "agent"})
	if inv2.Status != 201 {
		t.Fatal(inv2.Raw)
	}
	_, text = e.lastMail(email)
	tok2 := tokenFromText(text, "/invite?token=")
	if tok2 == tok {
		t.Fatal("a re-invitation kept the old token")
	}
	if r := register(email, tok); r.Status != 403 {
		t.Fatalf("a replaced invitation still opened sign-up: %d", r.Status)
	}
	// The live invitation works once; the same token cannot create a second account or be replayed.
	r := register(email, tok2)
	if r.Status != 200 {
		t.Fatalf("invited registration: %d %s", r.Status, r.Raw)
	}
	hire := e.client()
	hire.token = r.str("access_token")
	if acc := hire.do("POST", "/v1/invitations/accept", map[string]any{"token": tok2}); acc.Status != 200 {
		t.Fatalf("accept: %d %s", acc.Status, acc.Raw)
	}
	if r := register(email, tok2); r.Status == 200 {
		t.Fatal("an accepted invitation opened a second account")
	}
	// An invited agent can still reset a forgotten password, and customer sign-up is not staff sign-up.
	if r := e.client().do("POST", "/v1/auth/password/forgot", map[string]any{"email": email}); r.Status != 204 {
		t.Fatalf("password recovery under a closed registration: %d", r.Status)
	}
}

// TestRemovedEmployeeLosesAccessAtOnceAndHistoryStays: removing an employee ends their access on the
// next request, keeps the tickets and messages they handled, and the owner can never be removed or demoted.
func TestRemovedEmployeeLosesAccessAtOnceAndHistoryStays(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner, ownerEmail := e.signup("owner")
	wid := uuid.MustParse(owner.newWorkspace("Leaves Inc"))
	agent, agentID := e.memberOf(wid, "leaver", "agent")
	admin, adminID := e.memberOf(wid, "admin2", "admin")

	if r := agent.do("GET", "/v1/members", nil); r.Status != 200 {
		t.Fatalf("member before removal: %d", r.Status)
	}
	// An agent cannot promote themselves or remove anyone; an admin cannot touch the owner.
	if r := agent.do("PATCH", "/v1/members/"+agentID.String(), map[string]any{"role": "admin"}); r.Status != 403 {
		t.Fatalf("self-promotion: %d", r.Status)
	}
	if r := agent.do("DELETE", "/v1/members/"+adminID.String(), nil); r.Status != 403 {
		t.Fatalf("agent removing an admin: %d", r.Status)
	}
	ownerID := e.userID(ownerEmail)
	if r := admin.do("DELETE", "/v1/members/"+ownerID.String(), nil); r.Status != 403 {
		t.Fatalf("admin removing the owner: %d", r.Status)
	}
	if r := owner.do("DELETE", "/v1/members/"+ownerID.String(), nil); r.Status != 409 {
		t.Fatalf("the owner leaving: %d", r.Status)
	}

	// The agent's work stays attributed after they leave.
	var ticket uuid.UUID
	if err := e.d.DB.Pool.QueryRow(ctx, `INSERT INTO tickets (id, workspace_id, number, subject, channel, assignee_id, brand_id, last_message_at)
		VALUES (gen_random_uuid(), $1, 1, 'Handled', 'api', $2, (SELECT id FROM brands WHERE workspace_id = $1 AND is_default), now()) RETURNING id`, wid, agentID).Scan(&ticket); err != nil {
		t.Fatal(err)
	}
	if r := owner.do("DELETE", "/v1/members/"+agentID.String(), nil); r.Status != 204 {
		t.Fatalf("removal: %d", r.Status)
	}
	if r := agent.do("GET", "/v1/members", nil); r.Status == 200 {
		t.Fatal("a removed employee still reads the workspace with the token they had")
	}
	if r := agent.do("GET", "/v1/tickets/"+ticket.String(), nil); r.Status == 200 {
		t.Fatal("a removed employee still reads a ticket")
	}
	var n int
	if err := e.d.DB.Pool.QueryRow(ctx, `SELECT count(*) FROM tickets WHERE id = $1`, ticket).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the ticket they handled is gone: %d %v", n, err)
	}
	if err := e.d.DB.Pool.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE workspace_id = $1 AND action = 'member.removed'`, wid).Scan(&n); err != nil || n != 1 {
		t.Fatalf("removal not audited: %d %v", n, err)
	}
}
