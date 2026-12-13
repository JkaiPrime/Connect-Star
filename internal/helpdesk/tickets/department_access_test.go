package tickets_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/helpdesk/hd"
	"github.com/useopendesk/opendesk/internal/helpdesk/hdtest"
	"github.com/useopendesk/opendesk/internal/ids"
)

// TestDepartmentAccessMatrix: private departments isolate ordinary staff, a team with
// global_read reads every department of its own workspace and nothing more, and
// every write stays inside the departments a person is on.
func TestDepartmentAccessMatrix(t *testing.T) {
	e, ws := newEnv(t)
	other := e.NewWorkspace()
	uA := e.AddUser(ws, auth.RoleAgent, "Atendimento")
	uB := e.AddUser(ws, auth.RoleAgent, "Comercial")
	uAB := e.AddUser(ws, auth.RoleAgent, "Multi")
	dev := e.AddUser(ws, auth.RoleAgent, "Desenvolvimento")
	adm := e.AddUser(ws, auth.RoleAdmin, "Administracao")
	teamA := addPrivateTeam(t, e, ws, map[uuid.UUID]string{uA.ID: hd.TeamMember, uAB.ID: hd.TeamMember})
	teamB := addPrivateTeam(t, e, ws, map[uuid.UUID]string{uB.ID: hd.TeamMember, uAB.ID: hd.TeamMember})
	teamC := addPrivateTeam(t, e, ws, map[uuid.UUID]string{})
	global := addPrivateTeam(t, e, ws, map[uuid.UUID]string{dev.ID: hd.TeamMember})
	e.Exec(`UPDATE teams SET global_read = true WHERE id = $1`, global)
	// A global reader in another workspace never reaches this one.
	foreign := addPrivateTeam(t, e, other, map[uuid.UUID]string{other.Agent.ID: hd.TeamMember})
	e.Exec(`UPDATE teams SET global_read = true WHERE id = $1`, foreign)

	mk := func(team uuid.UUID, channel, subject string) domain.Ticket {
		var tk domain.Ticket
		e.Do("POST", "/v1/tickets", ws.Owner.As(ws), map[string]any{"subject": subject, "body_html": "<p>x</p>", "kind": "note",
			"team_id": team.String()}).Want(t, 201).JSON(t, &tk)
		e.Exec(`UPDATE tickets SET channel = $2 WHERE id = $1`, tk.ID, channel)
		return tk
	}
	// Owner is on no team: creating into a private team is allowed, reading is not.
	tA, tB, tC := mk(teamA, "whatsapp", "Alpha wa"), mk(teamB, "email", "Beta mail"), mk(teamC, "whatsapp", "Gamma wa")
	list := func(u hdtest.User, q string) []string {
		return ticketIDs(t, e.Do("GET", "/v1/tickets"+q, u.As(ws), nil).Want(t, 200))
	}
	want := func(name string, got []string, in, out []domain.Ticket) {
		t.Helper()
		for _, tk := range in {
			if !slices.Contains(got, tk.ID.String()) {
				t.Errorf("%s: missing %s", name, tk.Subject)
			}
		}
		for _, tk := range out {
			if slices.Contains(got, tk.ID.String()) {
				t.Errorf("%s: leaked %s", name, tk.Subject)
			}
		}
	}
	want("A", list(uA, ""), []domain.Ticket{tA}, []domain.Ticket{tB, tC})
	want("B", list(uB, ""), []domain.Ticket{tB}, []domain.Ticket{tA, tC})
	want("multi", list(uAB, ""), []domain.Ticket{tA, tB}, []domain.Ticket{tC})
	want("admin without global", list(adm, ""), nil, []domain.Ticket{tA, tB, tC})
	want("global", list(dev, ""), []domain.Ticket{tA, tB, tC}, nil)
	// Channel and search are projections of what the caller may already read.
	want("A whatsapp", list(uA, "?channel=whatsapp"), []domain.Ticket{tA}, []domain.Ticket{tC})
	want("A search", list(uA, "?q=Gamma"), nil, []domain.Ticket{tC})
	want("global whatsapp", list(dev, "?channel=whatsapp"), []domain.Ticket{tA, tC}, []domain.Ticket{tB})
	want("global search", list(dev, "?q=Beta"), []domain.Ticket{tB}, nil)
	want("other workspace reader", ticketIDs(t, e.Do("GET", "/v1/tickets", other.Agent.As(other), nil).Want(t, 200)), nil, []domain.Ticket{tA, tB, tC})
	e.Do("GET", "/v1/tickets/"+tA.ID.String(), other.Agent.As(other), nil).Want(t, 404)

	// Counters follow the same rule.
	var counts struct {
		Teams    map[string]struct{ Open, Unassigned int } `json:"teams"`
		Channels map[string]int                            `json:"channels"`
	}
	e.Do("GET", "/v1/tickets/counts", uA.As(ws), nil).Want(t, 200).JSON(t, &counts)
	// A department sees only its own tickets in a channel's count; a global reader sees every department's.
	if counts.Channels["whatsapp"] != 1 || counts.Channels["email"] != 0 {
		t.Errorf("A channel counts %+v", counts.Channels)
	}
	if _, ok := counts.Teams[teamC.String()]; ok || counts.Teams[teamA.String()].Open != 1 {
		t.Errorf("A counts %+v", counts.Teams)
	}
	e.Do("GET", "/v1/tickets/counts", dev.As(ws), nil).Want(t, 200).JSON(t, &counts)
	if counts.Teams[teamA.String()].Open != 1 || counts.Teams[teamB.String()].Open != 1 || counts.Teams[teamC.String()].Open != 1 {
		t.Errorf("global counts %+v", counts.Teams)
	}
	if counts.Channels["whatsapp"] != 2 || counts.Channels["email"] != 1 {
		t.Errorf("global channel counts %+v", counts.Channels)
	}

	// Reading: direct id, messages, activities. Unauthorized is the same 404 as a missing one.
	for _, p := range []string{"", "/messages", "/activities"} {
		e.Do("GET", "/v1/tickets/"+tC.ID.String()+p, dev.As(ws), nil).Want(t, 200)
		e.Do("GET", "/v1/tickets/"+tC.ID.String()+p, uA.As(ws), nil).Want(t, 404)
		e.Do("GET", "/v1/tickets/"+tC.ID.String()+p, adm.As(ws), nil).Want(t, 404)
	}
	// Reading is all a global reader gets: no reply, note, change, bulk change, merge or delete.
	path := "/v1/tickets/" + tC.ID.String()
	e.Do("POST", path+"/messages", dev.As(ws), map[string]any{"kind": "note", "body_html": "<p>n</p>"}).Want(t, 404)
	e.Do("POST", path+"/messages", dev.As(ws), map[string]any{"kind": "reply", "body_html": "<p>r</p>"}).Want(t, 404)
	e.Do("PATCH", path, dev.As(ws), map[string]any{"priority": "high"}).Want(t, 404)
	e.Do("PATCH", path, dev.As(ws), map[string]any{"assignee_id": dev.ID.String()}).Want(t, 404)
	e.Do("PATCH", path, dev.As(ws), map[string]any{"team_id": global.String()}).Want(t, 404)
	e.Do("DELETE", path, dev.As(ws), nil).Want(t, 404)
	e.Do("POST", "/v1/tickets/bulk", dev.As(ws), map[string]any{"ids": []string{tC.ID.String()}, "patch": map[string]any{"priority": "high"}}).Want(t, 404)
	e.Do("POST", "/v1/tickets/"+tA.ID.String()+"/merge", dev.As(ws), map[string]any{"into_id": tB.ID.String()}).Want(t, 404)

	// Revoking the team removes the access at once.
	e.Exec(`DELETE FROM team_members WHERE team_id = $1 AND user_id = $2`, global, dev.ID)
	want("revoked", list(dev, ""), nil, []domain.Ticket{tA, tB, tC})
	e.Do("GET", path, dev.As(ws), nil).Want(t, 404)
	e.Exec(`INSERT INTO team_members (team_id, user_id, role) VALUES ($1, $2, 'member')`, global, dev.ID)
	e.Exec(`UPDATE teams SET global_read = false WHERE id = $1`, global)
	e.Do("GET", path, dev.As(ws), nil).Want(t, 404)
}

// TestStrictDepartmentsHaveNoUnroutedTickets: with strict departments a ticket nobody routed
// goes to the triage team and cannot be left without a department.
func TestStrictDepartmentsHaveNoUnroutedTickets(t *testing.T) {
	e, ws := newEnv(t)
	triage := addPrivateTeam(t, e, ws, map[uuid.UUID]string{ws.Agent.ID: hd.TeamMember})
	e.Exec(`UPDATE teams SET triage = true WHERE id = $1`, triage)
	loose := createTicket(t, e, ws, map[string]any{"kind": "note"})
	e.Exec(`UPDATE workspaces SET strict_departments = true WHERE id = $1`, ws.ID)
	if loose.TeamID != nil {
		t.Fatalf("a non-strict workspace routed %v", loose.TeamID)
	}
	tk := createTicket(t, e, ws, map[string]any{"kind": "note"})
	if tk.TeamID == nil || *tk.TeamID != triage || tk.Routed == nil || tk.Routed.Via != "triage" {
		t.Fatalf("unrouted ticket: team %v routed %+v", tk.TeamID, tk.Routed)
	}
	// Someone outside the triage team does not see it.
	e.Do("GET", "/v1/tickets/"+tk.ID.String(), ws.Viewer.As(ws), nil).Want(t, 404)
	// Taking the department away is refused; moving to another is fine.
	e.Do("PATCH", "/v1/tickets/"+tk.ID.String(), ws.Agent.As(ws), map[string]any{"team_id": nil}).Want(t, 422)
	next := ids.New()
	e.Exec(`INSERT INTO teams (id, workspace_id, name, private) VALUES ($1, $2, 'Next', true)`, next, ws.ID)
	e.Do("PATCH", "/v1/tickets/"+tk.ID.String(), ws.Agent.As(ws), map[string]any{"team_id": next.String()}).Want(t, 200)
}

// Reports of a strict workspace count only the departments the caller may read; outside strict
// departments they keep counting every ticket.
func TestStrictReportsStayInsideTheCallersDepartments(t *testing.T) {
	e, ws := newEnv(t)
	mine := addPrivateTeam(t, e, ws, map[uuid.UUID]string{ws.Agent.ID: hd.TeamMember})
	theirs := addPrivateTeam(t, e, ws, map[uuid.UUID]string{})
	global := addPrivateTeam(t, e, ws, map[uuid.UUID]string{ws.Viewer.ID: hd.TeamMember})
	e.Exec(`UPDATE teams SET global_read = true WHERE id = $1`, global)
	for _, team := range []uuid.UUID{mine, theirs, theirs} {
		createTicket(t, e, ws, map[string]any{"kind": "note", "team_id": team.String()})
	}
	created := func(u hdtest.User) int {
		var rep struct {
			Created int `json:"created"`
		}
		e.Do("GET", "/v1/reports/overview", u.As(ws), nil).Want(t, 200).JSON(t, &rep)
		return rep.Created
	}
	if got := created(ws.Agent); got != 3 {
		t.Fatalf("a non-strict workspace counts every ticket: %d", got)
	}
	e.Exec(`UPDATE workspaces SET strict_departments = true WHERE id = $1`, ws.ID)
	if got := created(ws.Agent); got != 1 {
		t.Fatalf("strict: agent's report counted %d, want their department's 1", got)
	}
	if got := created(ws.Viewer); got != 3 {
		t.Fatalf("strict: global reader's report counted %d, want 3", got)
	}
}

// A transfer and a membership change at the same time settle to one consistent policy: the
// ticket ends in the department it was moved to, and nobody keeps access through the old one.
func TestConcurrentTransferAndMembershipChange(t *testing.T) {
	e, ws := newEnv(t)
	from := e.AddUser(ws, auth.RoleAgent, "From Member")
	leaver := e.AddUser(ws, auth.RoleAgent, "Leaver")
	dest := e.AddUser(ws, auth.RoleAgent, "Dest Member")
	teamA := addPrivateTeam(t, e, ws, map[uuid.UUID]string{from.ID: hd.TeamMember, leaver.ID: hd.TeamMember})
	teamB := addPrivateTeam(t, e, ws, map[uuid.UUID]string{dest.ID: hd.TeamMember})
	for round := 0; round < 10; round++ {
		var tk domain.Ticket
		e.Do("POST", "/v1/tickets", ws.Owner.As(ws), map[string]any{"subject": "Move me", "body_html": "<p>x</p>", "kind": "note", "team_id": teamA.String()}).Want(t, 201).JSON(t, &tk)
		e.Exec(`INSERT INTO team_members (team_id, user_id, role) VALUES ($1, $2, 'member') ON CONFLICT DO NOTHING`, teamA, leaver.ID)
		done := make(chan struct{}, 2)
		go func() {
			e.Do("PATCH", "/v1/tickets/"+tk.ID.String(), from.As(ws), map[string]any{"team_id": teamB.String()})
			done <- struct{}{}
		}()
		go func() {
			e.Exec(`DELETE FROM team_members WHERE team_id = $1 AND user_id = $2`, teamA, leaver.ID)
			done <- struct{}{}
		}()
		<-done
		<-done
		path := "/v1/tickets/" + tk.ID.String()
		e.Do("GET", path, dest.As(ws), nil).Want(t, 200)
		e.Do("GET", path, from.As(ws), nil).Want(t, 404)
		e.Do("GET", path, leaver.As(ws), nil).Want(t, 404)
	}
}

// A ticket trashed before its department was deleted comes back in the triage team, not to everyone.
func TestRestoredTicketOfADeletedDepartmentGoesToTriage(t *testing.T) {
	e, ws := newEnv(t)
	triage := addPrivateTeam(t, e, ws, map[uuid.UUID]string{})
	e.Exec(`UPDATE teams SET triage = true WHERE id = $1`, triage)
	gone := addPrivateTeam(t, e, ws, map[uuid.UUID]string{ws.Agent.ID: hd.TeamMember})
	var tk domain.Ticket
	e.Do("POST", "/v1/tickets", ws.Owner.As(ws), map[string]any{"subject": "Old", "body_html": "<p>x</p>", "kind": "note", "team_id": gone.String()}).Want(t, 201).JSON(t, &tk)
	e.Exec(`UPDATE tickets SET deleted_at = now() WHERE id = $1`, tk.ID)
	e.Exec(`UPDATE workspaces SET strict_departments = true WHERE id = $1`, ws.ID)
	e.Exec(`DELETE FROM teams WHERE id = $1`, gone)
	e.Do("POST", "/v1/tickets/"+tk.ID.String()+"/restore", ws.Admin.As(ws), nil).Want(t, 200)
	var team *uuid.UUID
	e.Scalar(`SELECT team_id FROM tickets WHERE id = $1`, &team, tk.ID)
	if team == nil || *team != triage {
		t.Fatalf("restored ticket team %v, want triage", team)
	}
	e.Do("GET", "/v1/tickets/"+tk.ID.String(), ws.Agent.As(ws), nil).Want(t, 404)
}
