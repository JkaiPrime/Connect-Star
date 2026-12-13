package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// TestTeamLeadInvitations: a team lead (the department manager) invites agents and viewers
// into the teams they lead, and nothing wider; an accepted invitation places the person on the
// invited teams only, once.
func TestTeamLeadInvitations(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner, _ := e.signup("owner")
	wid := uuid.MustParse(owner.newWorkspace("Lead Inc"))
	teamA := owner.do("POST", "/v1/teams", map[string]any{"name": "Financeiro"}).str("id")
	teamB := owner.do("POST", "/v1/teams", map[string]any{"name": "Suporte"}).str("id")
	lead, leadID := e.memberOf(wid, "lead", "agent")
	plain, _ := e.memberOf(wid, "plain", "agent")
	if _, err := e.d.DB.Pool.Exec(ctx, `INSERT INTO team_members (team_id, user_id, role) VALUES ($1, $2, 'lead')`, teamA, leadID); err != nil {
		t.Fatal(err)
	}

	// A plain agent has no invitation rights; a lead needs a team they lead.
	if r := plain.do("POST", "/v1/invitations", map[string]any{"email": uniqueEmail(t, "x"), "role": "agent", "team_ids": []string{teamA}}); r.Status != 403 {
		t.Errorf("agent who is not a lead invited: %d", r.Status)
	}
	for name, body := range map[string]map[string]any{
		"no team":    {"role": "agent"},
		"other team": {"role": "agent", "team_ids": []string{teamB}},
		"both teams": {"role": "agent", "team_ids": []string{teamA, teamB}},
		"admin role": {"role": "admin", "team_ids": []string{teamA}},
	} {
		body["email"] = uniqueEmail(t, "n")
		if r := lead.do("POST", "/v1/invitations", body); r.Status != 403 {
			t.Errorf("lead invited with %s: %d %s", name, r.Status, r.Raw)
		}
	}
	if r := lead.do("POST", "/v1/invitations", map[string]any{"email": uniqueEmail(t, "n"), "role": "agent", "team_ids": []string{uuid.NewString()}}); r.Status != 403 {
		t.Errorf("lead invited into an unknown team: %d", r.Status)
	}

	email := uniqueEmail(t, "newhire")
	r := lead.do("POST", "/v1/invitations", map[string]any{"email": email, "role": "agent", "team_ids": []string{teamA}})
	if r.Status != 201 {
		t.Fatalf("lead invite: %d %s", r.Status, r.Raw)
	}
	invID := r.str("id")
	_, text := e.lastMail(email)
	tok := tokenFromText(text, "/invite?token=")

	// The lead sees only invitations inside their teams, and cannot touch an admin's.
	adminInv := owner.do("POST", "/v1/invitations", map[string]any{"email": uniqueEmail(t, "adm"), "role": "agent"})
	if adminInv.Status != 201 {
		t.Fatalf("admin invite: %s", adminInv.Raw)
	}
	list := lead.do("GET", "/v1/invitations", nil)
	items, _ := list.Body["data"].([]any)
	if list.Status != 200 || len(items) != 1 {
		t.Errorf("lead list: %d %s", list.Status, list.Raw)
	}
	if r := lead.do("DELETE", "/v1/invitations/"+adminInv.str("id"), nil); r.Status != 404 {
		t.Errorf("lead revoked an invitation outside their teams: %d", r.Status)
	}
	if r := lead.do("POST", "/v1/invitations/"+adminInv.str("id")+"/resend", nil); r.Status != 404 {
		t.Errorf("lead resent an invitation outside their teams: %d", r.Status)
	}
	if r := lead.do("POST", "/v1/invitations/"+invID+"/link", nil); r.Status != 403 {
		t.Errorf("lead copied a link: %d", r.Status)
	}
	if r := lead.do("POST", "/v1/invitations/"+invID+"/resend", nil); r.Status != 200 {
		t.Errorf("lead resend own: %d %s", r.Status, r.Raw)
	}
	// Re-inviting an address an admin invited would replace that invitation: refused.
	if r := lead.do("POST", "/v1/invitations", map[string]any{"email": adminInv.str("email"), "role": "viewer", "team_ids": []string{teamA}}); r.Status != 409 {
		t.Errorf("lead replaced an admin invitation: %d %s", r.Status, r.Raw)
	}

	// An admin invitation, even into a team the lead leads, is not the lead's to see, resend, revoke or replace.
	adm := owner.do("POST", "/v1/invitations", map[string]any{"email": uniqueEmail(t, "adm2"), "role": "admin", "team_ids": []string{teamA}})
	if adm.Status != 201 {
		t.Fatalf("admin invite into a team: %d %s", adm.Status, adm.Raw)
	}
	if r := lead.do("DELETE", "/v1/invitations/"+adm.str("id"), nil); r.Status != 404 {
		t.Errorf("lead revoked an admin invitation: %d", r.Status)
	}
	if r := lead.do("POST", "/v1/invitations/"+adm.str("id")+"/resend", nil); r.Status != 404 {
		t.Errorf("lead resent an admin invitation: %d", r.Status)
	}
	if r := lead.do("POST", "/v1/invitations", map[string]any{"email": adm.str("email"), "role": "viewer", "team_ids": []string{teamA}}); r.Status != 409 {
		t.Errorf("lead replaced an admin invitation: %d", r.Status)
	}
	// Accepting places the person on teamA as a member, and only there; a replay finds nothing.
	hire := e.client()
	reg := hire.do("POST", "/v1/auth/register", map[string]any{"email": email, "password": goodPassword, "name": "New Hire", "invite_token": tok})
	if reg.Status != 200 {
		t.Fatalf("register: %d %s", reg.Status, reg.Raw)
	}
	hire.token = reg.str("access_token")
	if acc := hire.do("POST", "/v1/invitations/accept", map[string]any{"token": tok}); acc.Status != 200 {
		t.Fatalf("accept: %d %s", acc.Status, acc.Raw)
	}
	var inA, inB int
	hireID := e.userID(email)
	e.d.DB.Pool.QueryRow(ctx, `SELECT count(*) FROM team_members WHERE user_id = $1 AND team_id = $2 AND role = 'member'`, hireID, teamA).Scan(&inA)
	e.d.DB.Pool.QueryRow(ctx, `SELECT count(*) FROM team_members WHERE user_id = $1 AND team_id = $2`, hireID, teamB).Scan(&inB)
	if inA != 1 || inB != 0 {
		t.Errorf("team placement: A=%d B=%d", inA, inB)
	}
	if acc := hire.do("POST", "/v1/invitations/accept", map[string]any{"token": tok}); acc.Status != 404 {
		t.Errorf("replayed accept: %d", acc.Status)
	}
	// The new agent cannot invite or manage anyone.
	hire.workspace = wid.String()
	if r := hire.do("POST", "/v1/invitations", map[string]any{"email": uniqueEmail(t, "z"), "role": "agent", "team_ids": []string{teamA}}); r.Status != 403 {
		t.Errorf("new agent invited: %d", r.Status)
	}
}

// TestWorkspaceCreationClosed: with workspace creation closed a signed-in user cannot start a workspace.
func TestWorkspaceCreationClosed(t *testing.T) {
	e := newEnv(t)
	u, _ := e.signup("closed")
	e.d.Cfg.WorkspaceCreationClosed = true
	t.Cleanup(func() { e.d.Cfg.WorkspaceCreationClosed = false })
	if r := u.do("POST", "/v1/workspaces", map[string]any{"name": "Mine"}); r.Status != 403 || r.str("code") != "workspace_creation_disabled" {
		t.Errorf("closed creation: %d %s", r.Status, r.Raw)
	}
	if r := e.client().do("GET", "/v1/auth/config", nil); r.Body["workspace_creation_enabled"] != false {
		t.Errorf("config: %s", r.Raw)
	}
}
