package core

import (
	"testing"

	"github.com/google/uuid"
)

// TestMemberSuspension: suspending ends access to one workspace at once, keeps the history and
// the other workspaces, and is bounded by who may suspend whom. Reactivating restores it.
func TestMemberSuspension(t *testing.T) {
	e := newEnv(t)
	owner, ownerEmail := e.signup("owner")
	wid := uuid.MustParse(owner.newWorkspace("Corp"))
	admin, adminID := e.memberOf(wid, "admin", "admin")
	lead, leadID := e.memberOf(wid, "lead", "agent")
	emp, empID := e.memberOf(wid, "emp", "agent")
	_, strangerID := e.memberOf(wid, "stranger", "agent")
	tr := owner.do("POST", "/v1/teams", map[string]any{"name": "Suporte", "private": true,
		"members": []map[string]any{{"user_id": leadID.String(), "role": "lead"}, {"user_id": empID.String(), "role": "member"}}})
	if tr.Status != 201 {
		t.Fatalf("team: %d %s", tr.Status, tr.Raw)
	}
	team := tr.str("id")
	other2 := owner.do("POST", "/v1/teams", map[string]any{"name": "Outro", "private": true,
		"members": []map[string]any{{"user_id": strangerID.String(), "role": "member"}}}).str("id")
	_, _ = team, other2
	// A lead reaches only people wholly inside their own department; nobody suspends themselves or an owner.
	if r := lead.do("POST", "/v1/members/"+strangerID.String()+"/suspend", nil); r.Status != 403 {
		t.Errorf("lead suspended outside the department: %d", r.Status)
	}
	if r := lead.do("POST", "/v1/members/"+adminID.String()+"/suspend", nil); r.Status != 403 {
		t.Errorf("lead suspended an admin: %d", r.Status)
	}
	if r := admin.do("POST", "/v1/members/"+adminID.String()+"/suspend", nil); r.Status != 403 {
		t.Errorf("admin suspended themselves: %d", r.Status)
	}
	if r := emp.do("POST", "/v1/members/"+leadID.String()+"/suspend", nil); r.Status != 403 {
		t.Errorf("employee suspended a lead: %d", r.Status)
	}
	if r := admin.do("POST", "/v1/members/"+e.userID(ownerEmail).String()+"/suspend", nil); r.Status != 403 {
		t.Errorf("admin suspended the owner: %d", r.Status)
	}
	if r := emp.do("GET", "/v1/teams", nil); r.Status != 200 {
		t.Fatalf("employee before: %d", r.Status)
	}
	r := lead.do("POST", "/v1/members/"+empID.String()+"/suspend", nil)
	if r.Status != 200 || r.Body["suspended_at"] == nil {
		t.Fatalf("lead suspend: %d %s", r.Status, r.Raw)
	}
	// Access ends at once with the same token; the person's other workspaces are untouched.
	if r := emp.do("GET", "/v1/teams", nil); r.Status == 200 {
		t.Errorf("suspended member still reads the workspace: %d", r.Status)
	}
	var kept int
	e.d.DB.Pool.QueryRow(t.Context(), `SELECT count(*) FROM members WHERE user_id = $1 AND workspace_id = $2 AND suspended_at IS NOT NULL`, empID, wid).Scan(&kept)
	if kept != 1 {
		t.Errorf("membership not kept suspended: %d", kept)
	}
	if r := lead.do("POST", "/v1/members/"+empID.String()+"/reactivate", nil); r.Status != 200 || r.Body["suspended_at"] != nil {
		t.Fatalf("reactivate: %d %s", r.Status, r.Raw)
	}
	if r := emp.do("GET", "/v1/teams", nil); r.Status != 200 {
		t.Errorf("reactivated member locked out: %d", r.Status)
	}
	var audited int
	e.d.DB.Pool.QueryRow(t.Context(), `SELECT count(*) FROM audit_logs WHERE workspace_id = $1 AND action IN ('member.suspended','member.reactivated')`, wid).Scan(&audited)
	if audited != 2 {
		t.Errorf("audit rows: %d", audited)
	}
}

// TestInvitationRevalidatedAtAcceptance: an invitation sent by a department lead dies when the
// lead stops leading that department.
func TestInvitationRevalidatedAtAcceptance(t *testing.T) {
	e := newEnv(t)
	owner, _ := e.signup("owner")
	wid := uuid.MustParse(owner.newWorkspace("Corp"))
	team := owner.do("POST", "/v1/teams", map[string]any{"name": "Suporte", "private": true}).str("id")
	lead, leadID := e.memberOf(wid, "lead", "agent")
	e.d.DB.Pool.Exec(t.Context(), `INSERT INTO team_members (team_id, user_id, role) VALUES ($1, $2, 'lead')`, team, leadID)
	email := uniqueEmail(t, "hire")
	if r := lead.do("POST", "/v1/invitations", map[string]any{"email": email, "role": "agent", "team_ids": []string{team}}); r.Status != 201 {
		t.Fatalf("invite: %d %s", r.Status, r.Raw)
	}
	_, text := e.lastMail(email)
	tok := tokenFromText(text, "/invite?token=")
	// The lead is demoted to an ordinary member of the team before the invitation is used.
	e.d.DB.Pool.Exec(t.Context(), `UPDATE team_members SET role = 'member' WHERE team_id = $1 AND user_id = $2`, team, leadID)
	hire := e.client()
	reg := hire.do("POST", "/v1/auth/register", map[string]any{"email": email, "password": goodPassword, "name": "New Hire", "invite_token": tok})
	if reg.Status == 200 {
		hire.token = reg.str("access_token")
		if acc := hire.do("POST", "/v1/invitations/accept", map[string]any{"token": tok}); acc.Status != 404 {
			t.Errorf("accepted an invitation whose issuer lost leadership: %d %s", acc.Status, acc.Raw)
		}
	}
	var n int
	e.d.DB.Pool.QueryRow(t.Context(), `SELECT count(*) FROM members m JOIN users u ON u.id = m.user_id WHERE m.workspace_id = $1 AND u.email = $2`, wid, email).Scan(&n)
	if n != 0 {
		t.Errorf("joined anyway: %d", n)
	}
}
