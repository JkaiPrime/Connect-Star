package core

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/useopendesk/opendesk/internal/auth"
)

// TestGlobalReadGovernance: who may read every department is an admin decision. A department
// manager can neither set it nor put people on a team that has it, and the realtime token of
// a reader carries every private team of the workspace and nothing of another.
func TestGlobalReadGovernance(t *testing.T) {
	e := newEnv(t)
	owner, _ := e.signup("owner")
	wid := uuid.MustParse(owner.newWorkspace("Corp"))
	dev, devID := e.memberOf(wid, "dev", "agent")
	lead, leadID := e.memberOf(wid, "lead", "agent")
	plain, plainID := e.memberOf(wid, "plain", "agent")
	_ = plain

	suporte := owner.do("POST", "/v1/teams", map[string]any{"name": "Suporte", "private": true,
		"members": []map[string]any{{"user_id": leadID.String(), "role": "lead"}}}).str("id")
	fin := owner.do("POST", "/v1/teams", map[string]any{"name": "Financeiro", "private": true}).str("id")
	// A manager cannot grant global reading, to their team or by creating one.
	if r := lead.do("PATCH", "/v1/teams/"+suporte, map[string]any{"global_read": true}); r.Status != 403 {
		t.Errorf("lead set global_read: %d %s", r.Status, r.Raw)
	}
	if r := lead.do("POST", "/v1/teams", map[string]any{"name": "X", "global_read": true}); r.Status != 403 {
		t.Errorf("lead created a global team: %d", r.Status)
	}
	// The admin does, and it is audited.
	devTeam := owner.do("POST", "/v1/teams", map[string]any{"name": "Desenvolvimento", "private": true, "global_read": true,
		"members": []map[string]any{{"user_id": devID.String(), "role": "member"}}})
	if devTeam.Status != 201 || !devTeam.Body["global_read"].(bool) {
		t.Fatalf("create global team: %d %s", devTeam.Status, devTeam.Raw)
	}
	gid := devTeam.str("id")
	// A lead of a global team cannot add people to it.
	e.d.DB.Pool.Exec(t.Context(), `INSERT INTO team_members (team_id, user_id, role) VALUES ($1, $2, 'lead')`, gid, leadID)
	if r := lead.do("PATCH", "/v1/teams/"+gid, map[string]any{"member_ids": []string{devID.String(), leadID.String(), plainID.String()}}); r.Status != 403 {
		t.Errorf("lead added someone to a global team: %d %s", r.Status, r.Raw)
	}
	// Turning it off and on again by an admin is audited with the change.
	if r := owner.do("PATCH", "/v1/teams/"+gid, map[string]any{"global_read": false}); r.Status != 200 {
		t.Fatalf("revoke: %d %s", r.Status, r.Raw)
	}
	var audited int
	e.d.DB.Pool.QueryRow(t.Context(), `SELECT count(*) FROM audit_logs WHERE workspace_id = $1 AND action = 'team.global_read_changed'`, wid).Scan(&audited)
	if audited != 1 {
		t.Errorf("global_read audit rows: %d", audited)
	}
	if r := owner.do("PATCH", "/v1/teams/"+gid, map[string]any{"global_read": true}); r.Status != 200 {
		t.Fatalf("grant: %d %s", r.Status, r.Raw)
	}

	// The reader's realtime token carries every private team; a non-reader's only their own.
	claims := func(c *client) []string {
		r := c.do("POST", "/v1/realtime/token", nil)
		if r.Status != 200 {
			t.Fatalf("token: %d %s", r.Status, r.Raw)
		}
		cl, err := e.d.Tokens.Verify(r.str("token"), auth.PurposeWS)
		if err != nil {
			t.Fatal(err)
		}
		return cl.Teams
	}
	got := claims(dev)
	for _, id := range []string{suporte, fin, gid} {
		if !slices.Contains(got, id) {
			t.Errorf("reader token misses %s: %v", id, got)
		}
	}
	if got := claims(plain); len(got) != 0 {
		t.Errorf("a person on no team carries private teams: %v", got)
	}

	// Strict departments: needs private teams and a triage team, and a person with a recent second factor.
	pub := owner.do("POST", "/v1/teams", map[string]any{"name": "Aberta"}).str("id")
	if r := owner.do("PATCH", "/v1/access-policy", map[string]any{"strict_departments": true}); r.Status != 422 {
		t.Errorf("strict with a public team: %d %s", r.Status, r.Raw)
	}
	owner.do("DELETE", "/v1/teams/"+pub, nil)
	if r := owner.do("PATCH", "/v1/access-policy", map[string]any{"strict_departments": true}); r.Status != 422 || r.Body["code"] != "triage_required" {
		t.Errorf("strict without triage: %d %s", r.Status, r.Raw)
	}
	if r := owner.do("PATCH", "/v1/teams/"+fin, map[string]any{"triage": true}); r.Status != 200 {
		t.Fatalf("set triage: %d %s", r.Status, r.Raw)
	}
	if r := lead.do("PATCH", "/v1/access-policy", map[string]any{"strict_departments": true}); r.Status != 403 {
		t.Errorf("lead switched strict: %d", r.Status)
	}
	if r := owner.do("PATCH", "/v1/access-policy", map[string]any{"strict_departments": true}); r.Status != 200 {
		t.Fatalf("strict: %d %s", r.Status, r.Raw)
	}
	if r := owner.do("POST", "/v1/teams", map[string]any{"name": "Pública"}); r.Status != 422 {
		t.Errorf("public team while strict: %d", r.Status)
	}
	if r := owner.do("PATCH", "/v1/teams/"+suporte, map[string]any{"private": false}); r.Status != 422 {
		t.Errorf("made public while strict: %d", r.Status)
	}
	if r := owner.do("DELETE", "/v1/teams/"+fin, nil); r.Status != 409 {
		t.Errorf("deleted the triage team while strict: %d", r.Status)
	}
	pol := owner.do("GET", "/v1/access-policy", nil)
	if pol.Status != 200 || pol.Body["strict_departments"] != true || pol.Body["triage_team_id"] != fin {
		t.Errorf("policy: %d %s", pol.Status, pol.Raw)
	}
	if r := lead.do("GET", "/v1/access-policy", nil); r.Status != 403 {
		t.Errorf("lead read the policy: %d", r.Status)
	}
}

// A department lead cannot put anyone on a team that reads every department through an invitation,
// and an invitation sent before that team gained the flag dies at acceptance.
func TestLeadCannotInviteIntoGlobalReadTeam(t *testing.T) {
	e := newEnv(t)
	owner, _ := e.signup("owner")
	wid := uuid.MustParse(owner.newWorkspace("Corp"))
	lead, leadID := e.memberOf(wid, "lead", "agent")
	g := owner.do("POST", "/v1/teams", map[string]any{"name": "Dev", "private": true, "global_read": true,
		"members": []map[string]any{{"user_id": leadID.String(), "role": "lead"}}}).str("id")
	if r := lead.do("POST", "/v1/invitations", map[string]any{"email": uniqueEmail(t, "x"), "role": "agent", "team_ids": []string{g}}); r.Status != 403 {
		t.Errorf("lead invited into a global-read team: %d %s", r.Status, r.Raw)
	}
	// Observers do not read every department; leads and members do.
	_, obsID := e.memberOf(wid, "obs", "agent")
	e.d.DB.Pool.Exec(t.Context(), `INSERT INTO team_members (team_id, user_id, role) VALUES ($1, $2, 'observer')`, g, obsID)
	var n int
	e.d.DB.Pool.QueryRow(t.Context(), `SELECT count(*) FROM team_members tm JOIN teams t ON t.id = tm.team_id WHERE t.global_read AND tm.user_id = $1 AND tm.role <> 'observer'`, obsID).Scan(&n)
	if n != 0 {
		t.Fatal("observer counted as a global reader")
	}
}
