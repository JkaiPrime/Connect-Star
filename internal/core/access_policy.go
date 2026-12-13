package core

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/audit"
	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/httpx"
)

// Department access policy (contracts/teams.md "Strict departments" and "Global reading").
// It adds no role system: a department is a team, a manager is its lead, and reading every
// department is a flag on a team whose members an admin chooses.

// requireGlobalReadAdmin gates a change to who reads every department: a person who is an
// admin, with a recent second factor. API keys and department leads never grant it.
func (s *svc) requireGlobalReadAdmin(ctx context.Context, p *auth.Principal) error {
	if p.Kind != auth.KindUser || !p.Role.AtLeast(auth.RoleAdmin) || p.GrantID != uuid.Nil || p.Assistant {
		return httpx.E(http.StatusForbidden, "forbidden", "Only an admin can choose who reads every department.")
	}
	return s.requireMFA(ctx, p)
}

func workspaceStrict(ctx context.Context, q db.Querier, wid uuid.UUID) (bool, error) {
	var v bool
	err := q.QueryRow(ctx, `SELECT strict_departments FROM workspaces WHERE id = $1`, wid).Scan(&v)
	return v, err
}

func teamAccessFlags(ctx context.Context, q db.Querier, wid, id uuid.UUID) (global, triage bool, err error) {
	err = q.QueryRow(ctx, `SELECT global_read, triage FROM teams WHERE workspace_id = $1 AND id = $2`, wid, id).Scan(&global, &triage)
	return
}

// clearTriage drops the workspace's current triage team; the caller sets the new one.
func clearTriage(ctx context.Context, q db.Querier, wid uuid.UUID) error {
	_, err := q.Exec(ctx, `UPDATE teams SET triage = false WHERE workspace_id = $1 AND triage`, wid)
	return err
}

type accessPolicyMember struct {
	UserID     uuid.UUID    `json:"user_id"`
	Role       string       `json:"role"`
	Teams      []TeamMember `json:"teams" doc:"Here team_id is in the user_id field of each entry: the department and the person's role in it"`
	GlobalRead bool         `json:"global_read" doc:"Reads every department through a team with global_read; reads only"`
}

type accessPolicy struct {
	StrictDepartments bool                 `json:"strict_departments" doc:"Every team is private and a ticket without a team goes to the triage team"`
	TriageTeamID      *uuid.UUID           `json:"triage_team_id"`
	GlobalReadTeamIDs []uuid.UUID          `json:"global_read_team_ids"`
	Members           []accessPolicyMember `json:"members" doc:"Effective access of every member: departments (team id in user_id) and whether they read every department"`
}

func (s *svc) loadAccessPolicy(ctx context.Context, q db.Querier, wid uuid.UUID) (accessPolicy, error) {
	out := accessPolicy{GlobalReadTeamIDs: []uuid.UUID{}, Members: []accessPolicyMember{}}
	if err := q.QueryRow(ctx, `SELECT w.strict_departments,
		(SELECT id FROM teams WHERE workspace_id = w.id AND triage),
		COALESCE((SELECT array_agg(id ORDER BY name) FROM teams WHERE workspace_id = w.id AND global_read), '{}')
		FROM workspaces w WHERE w.id = $1`, wid).Scan(&out.StrictDepartments, &out.TriageTeamID, &out.GlobalReadTeamIDs); err != nil {
		return out, err
	}
	rows, err := q.Query(ctx, `SELECT m.user_id, m.role::text,
		COALESCE((SELECT json_agg(json_build_object('user_id', tm.team_id, 'role', tm.role) ORDER BY t.name)
			FROM team_members tm JOIN teams t ON t.id = tm.team_id WHERE t.workspace_id = m.workspace_id AND tm.user_id = m.user_id), '[]'),
		EXISTS (SELECT 1 FROM team_members tm JOIN teams t ON t.id = tm.team_id
			WHERE t.workspace_id = m.workspace_id AND t.global_read AND tm.user_id = m.user_id)
		FROM members m WHERE m.workspace_id = $1 ORDER BY m.created_at, m.user_id`, wid)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var m accessPolicyMember
		var teams []byte
		if err := rows.Scan(&m.UserID, &m.Role, &teams, &m.GlobalRead); err != nil {
			return out, err
		}
		if err := json.Unmarshal(teams, &m.Teams); err != nil {
			return out, err
		}
		out.Members = append(out.Members, m)
	}
	return out, rows.Err()
}

func (s *svc) registerAccessPolicy(api huma.API) {
	tags := []string{"Teams"}
	register(s, api, huma.Operation{OperationID: "get-access-policy", Method: http.MethodGet, Path: "/v1/access-policy",
		Summary: "Review department access", Tags: tags,
		Description: "Admins, people only: the strict-departments switch, the triage team, the teams that read every department and each member's effective access."},
		func(ctx context.Context, in *struct{}) (*struct{ Body accessPolicy }, error) {
			p, err := auth.RequireWorkspace(ctx, auth.RoleAdmin, auth.ScopeSettingsRead)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			if p.Kind != auth.KindUser {
				return nil, httpx.Forbidden()
			}
			out, err := s.loadAccessPolicy(ctx, s.d.DB.Pool, p.WorkspaceID)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body accessPolicy }{out}, nil
		})

	register(s, api, huma.Operation{OperationID: "update-access-policy", Method: http.MethodPatch, Path: "/v1/access-policy",
		Summary: "Switch strict departments", Tags: tags,
		Description: "Admins, people only, with a recent second factor. Turning it on needs every team private and a triage team (422 teams_not_private, triage_required); tickets without a team move to the triage team."},
		func(ctx context.Context, in *struct {
			Body struct {
				StrictDepartments bool `json:"strict_departments"`
			}
		}) (*struct{ Body accessPolicy }, error) {
			p, err := auth.RequireWorkspace(ctx, auth.RoleAdmin, auth.ScopeSettingsWrite)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			if err := s.requireGlobalReadAdmin(ctx, p); err != nil {
				return nil, httpx.Wrap(err)
			}
			var triage *uuid.UUID
			err = s.tx(ctx, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1::text || ':teams'))`, p.WorkspaceID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR UPDATE`, p.WorkspaceID); err != nil {
					return err
				}
				if in.Body.StrictDepartments {
					var open int
					if err := tx.QueryRow(ctx, `SELECT count(*) FROM teams WHERE workspace_id = $1 AND NOT private`, p.WorkspaceID).Scan(&open); err != nil {
						return err
					}
					if open > 0 {
						return httpx.E(422, "teams_not_private", "Make every team private first.")
					}
					if err := tx.QueryRow(ctx, `SELECT id FROM teams WHERE workspace_id = $1 AND triage`, p.WorkspaceID).Scan(&triage); err != nil {
						if db.IsNotFound(err) {
							return httpx.E(422, "triage_required", "Choose a triage team first.")
						}
						return err
					}
					// The flag first, under the workspace lock CreateTicket also takes: nothing is created unrouted in between.
					if _, err := tx.Exec(ctx, `UPDATE workspaces SET strict_departments = true WHERE id = $1`, p.WorkspaceID); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, `UPDATE tickets SET team_id = $2, routed = '{"via": "triage"}'::jsonb
						WHERE workspace_id = $1 AND team_id IS NULL AND deleted_at IS NULL`, p.WorkspaceID, triage); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(ctx, `UPDATE workspaces SET strict_departments = $2 WHERE id = $1`, p.WorkspaceID, in.Body.StrictDepartments); err != nil {
					return err
				}
				if triage != nil {
					// Clients drop what moved out of their sight and refetch their lists.
					if err := publishPrivacyChange(ctx, tx, p.WorkspaceID, *triage, true); err != nil {
						return err
					}
					t, err := loadTeam(ctx, tx, p.WorkspaceID, *triage)
					if err != nil {
						return err
					}
					if err := publishTeam(ctx, tx, p.WorkspaceID, "updated", t); err != nil {
						return err
					}
				}
				return audit.Log(ctx, tx, p, p.WorkspaceID, "workspace.strict_departments_changed", "workspace", &p.WorkspaceID,
					map[string]any{"strict_departments": in.Body.StrictDepartments})
			})
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			out, err := s.loadAccessPolicy(ctx, s.d.DB.Pool, p.WorkspaceID)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body accessPolicy }{out}, nil
		})
}
