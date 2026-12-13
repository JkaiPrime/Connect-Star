package core

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/audit"
	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/core/oauthgrant"
	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/events"
	"github.com/useopendesk/opendesk/internal/httpx"
)

// canSuspend: admins suspend agents and viewers (canManage), owners everyone but themselves.
// A department lead suspends an agent or viewer only when every team the person is on is a
// team the lead leads, so no one outside their department is reachable.
func canSuspend(ctx context.Context, q db.Querier, p *auth.Principal, target uuid.UUID, targetRole string) (bool, error) {
	if p.UserID == target {
		return false, nil
	}
	if canManage(p.Role, auth.Role(targetRole)) {
		return true, nil
	}
	if p.Role != auth.RoleAgent || (targetRole != string(auth.RoleAgent) && targetRole != string(auth.RoleViewer)) {
		return false, nil
	}
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM team_members x JOIN teams xt ON xt.id = x.team_id WHERE xt.workspace_id = $1 AND x.user_id = $2)
		AND NOT EXISTS (SELECT 1 FROM team_members tm JOIN teams t ON t.id = tm.team_id
			WHERE t.workspace_id = $1 AND tm.user_id = $2
			AND NOT EXISTS (SELECT 1 FROM team_members l WHERE l.team_id = tm.team_id AND l.user_id = $3 AND l.role = 'lead'))`,
		p.WorkspaceID, target, p.UserID).Scan(&ok)
	return ok, err
}

func (s *svc) registerSuspend(api huma.API) {
	tags := []string{"Members"}
	for _, suspend := range []bool{true, false} {
		op, path, summary := "reactivate-member", "/v1/members/{user_id}/reactivate", "Reactivate a suspended member"
		if suspend {
			op, path, summary = "suspend-member", "/v1/members/{user_id}/suspend", "Suspend a member"
		}
		register(s, api, huma.Operation{OperationID: op, Method: http.MethodPost, Path: path, Summary: summary, Tags: tags,
			Description: "Reversible. Suspending ends the person's access to this workspace at once (their other workspaces are untouched), unassigns their open tickets and keeps their history. Owners and admins, and a department lead for agents and viewers whose teams they all lead; never yourself or an owner."},
			func(ctx context.Context, in *struct {
				UserID string `path:"user_id"`
			}) (*struct{ Body CoreMember }, error) {
				p, err := requireUserWorkspace(ctx, auth.RoleAgent)
				if err != nil {
					return nil, httpx.Wrap(err)
				}
				uid, err := parseID(in.UserID, "Member")
				if err != nil {
					return nil, err
				}
				var out CoreMember
				err = s.tx(ctx, func(tx pgx.Tx) error {
					var role string
					if err := tx.QueryRow(ctx, `SELECT role FROM members WHERE workspace_id = $1 AND user_id = $2 FOR UPDATE`, p.WorkspaceID, uid).Scan(&role); err != nil {
						if db.IsNotFound(err) {
							return httpx.NotFound("Member")
						}
						return err
					}
					if ok, err := canSuspend(ctx, tx, p, uid, role); err != nil {
						return err
					} else if !ok {
						return httpx.Forbidden()
					}
					unassigned := int64(0)
					if suspend {
						if _, err := tx.Exec(ctx, `UPDATE members SET suspended_at = COALESCE(suspended_at, now()), availability = 'offline'
							WHERE workspace_id = $1 AND user_id = $2`, p.WorkspaceID, uid); err != nil {
							return err
						}
						tag, err := tx.Exec(ctx, `UPDATE tickets SET assignee_id = NULL, updated_at = now() WHERE workspace_id = $1 AND assignee_id = $2
							AND deleted_at IS NULL AND status IN ('open', 'pending', 'on_hold')`, p.WorkspaceID, uid)
						if err != nil {
							return err
						}
						unassigned = tag.RowsAffected()
						// AI clients the member connected over OAuth stop with the suspension.
						if _, err := oauthgrant.Revoke(ctx, tx, p, uid, p.WorkspaceID, uuid.Nil, oauthgrant.ReasonMemberRemoved); err != nil {
							return err
						}
					} else if _, err := tx.Exec(ctx, `UPDATE members SET suspended_at = NULL WHERE workspace_id = $1 AND user_id = $2`, p.WorkspaceID, uid); err != nil {
						return err
					}
					if out, err = loadMember(ctx, tx, p.WorkspaceID, uid); err != nil {
						return err
					}
					action := map[bool]string{true: "member.suspended", false: "member.reactivated"}[suspend]
					if _, err := events.Publish(ctx, tx, events.Event{WorkspaceID: p.WorkspaceID, Type: "member.updated",
						Data: map[string]any{"member": out}}); err != nil {
						return err
					}
					return audit.Log(ctx, tx, p, p.WorkspaceID, action, "user", &uid, map[string]any{"role": role, "unassigned": unassigned})
				})
				if err != nil {
					return nil, httpx.Wrap(err)
				}
				if suspend {
					s.disconnect(uid, uuid.Nil)
				}
				return &struct{ Body CoreMember }{out}, nil
			})
	}
}
