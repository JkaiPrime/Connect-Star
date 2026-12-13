package svcreq

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/audit"
	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/deps"
	"github.com/useopendesk/opendesk/internal/helpdesk/hd"
	"github.com/useopendesk/opendesk/internal/httpx"
)

// revealsPerHour bounds how many sealed values one person reveals in an hour; every reveal is also audited.
const revealsPerHour = 30

// canReveal: the person holds the reveal permission, which is separate from reaching the ticket.
func canReveal(ctx context.Context, q db.Querier, p *auth.Principal) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM service_reveal_grants WHERE workspace_id = $1 AND user_id = $2)`, p.WorkspaceID, p.UserID).Scan(&ok)
	return ok, err
}

// SvcRevealGrant is a member who may reveal sealed personal data.
type SvcRevealGrant struct {
	UserID    uuid.UUID `json:"user_id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

func registerGrants(api huma.API, d *deps.Deps) {
	huma.Register(api, huma.Operation{OperationID: "list-service-reveal-grants", Method: http.MethodGet, Path: "/v1/service-reveal-grants",
		Summary: "Who may reveal sealed personal data of requests", Tags: tags},
		func(ctx context.Context, _ *struct{}) (*struct {
			Body struct {
				Data []SvcRevealGrant `json:"data"`
			}
		}, error) {
			p, err := requireAdmin(ctx, false)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			rows, err := d.DB.Pool.Query(ctx, `SELECT g.user_id, u.name, g.created_at FROM service_reveal_grants g JOIN users u ON u.id = g.user_id
				WHERE g.workspace_id = $1 ORDER BY u.name, g.user_id`, p.WorkspaceID)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			defer rows.Close()
			out := &struct {
				Body struct {
					Data []SvcRevealGrant `json:"data"`
				}
			}{}
			out.Body.Data = []SvcRevealGrant{}
			for rows.Next() {
				var g SvcRevealGrant
				if err := rows.Scan(&g.UserID, &g.Name, &g.CreatedAt); err != nil {
					return nil, httpx.Wrap(err)
				}
				out.Body.Data = append(out.Body.Data, g)
			}
			return out, httpx.Wrap(rows.Err())
		})

	huma.Register(api, huma.Operation{OperationID: "grant-service-reveal", Method: http.MethodPut, Path: "/v1/service-reveal-grants/{user_id}",
		Summary: "Allow a member to reveal sealed personal data", Description: "The member must be an agent or above; ticket access is not part of the grant.", Tags: tags, DefaultStatus: http.StatusNoContent},
		func(ctx context.Context, in *struct {
			UserID string `path:"user_id"`
		}) (*struct{}, error) {
			p, err := requireAdmin(ctx, true)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			uid, err := hd.ParseID(in.UserID, "Member")
			if err != nil {
				return nil, err
			}
			err = d.DB.Tx(ctx, func(tx pgx.Tx) error {
				tag, err := tx.Exec(ctx, `INSERT INTO service_reveal_grants (workspace_id, user_id, granted_by)
					SELECT workspace_id, user_id, $3 FROM members WHERE workspace_id = $1 AND user_id = $2 AND role IN ('owner', 'admin', 'agent')
					ON CONFLICT DO NOTHING`, p.WorkspaceID, uid, p.ActorUserID())
				if err != nil {
					return err
				}
				var ok bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM service_reveal_grants WHERE workspace_id = $1 AND user_id = $2)`, p.WorkspaceID, uid).Scan(&ok); err != nil {
					return err
				}
				if !ok {
					return httpx.NotFound("Member")
				}
				if tag.RowsAffected() == 0 {
					return nil // already granted: idempotent
				}
				return audit.Log(ctx, tx, p, p.WorkspaceID, "service_reveal.granted", "user", &uid, nil)
			})
			return nil, httpx.Wrap(err)
		})

	huma.Register(api, huma.Operation{OperationID: "revoke-service-reveal", Method: http.MethodDelete, Path: "/v1/service-reveal-grants/{user_id}",
		Summary: "Withdraw a member's permission to reveal sealed personal data", Tags: tags, DefaultStatus: http.StatusNoContent},
		func(ctx context.Context, in *struct {
			UserID string `path:"user_id"`
		}) (*struct{}, error) {
			p, err := requireAdmin(ctx, true)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			uid, err := hd.ParseID(in.UserID, "Member")
			if err != nil {
				return nil, err
			}
			err = d.DB.Tx(ctx, func(tx pgx.Tx) error {
				tag, err := tx.Exec(ctx, `DELETE FROM service_reveal_grants WHERE workspace_id = $1 AND user_id = $2`, p.WorkspaceID, uid)
				if err != nil || tag.RowsAffected() == 0 {
					return err
				}
				return audit.Log(ctx, tx, p, p.WorkspaceID, "service_reveal.revoked", "user", &uid, nil)
			})
			return nil, httpx.Wrap(err)
		})
}
