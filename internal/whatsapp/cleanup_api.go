package whatsapp

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/audit"
	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/httpx"
)

// cleanupView is a provider session whose connection is gone but whose destruction has not been
// confirmed: stranded, so an admin sees it without database access (contracts/whatsapp.md).
type cleanupView struct {
	SessionID         string    `json:"session_id"`
	ConnectionID      string    `json:"connection_id"`
	Attempts          int       `json:"attempts"`
	LastError         string    `json:"last_error" doc:"Why the provider kept the session; empty before the first try"`
	CreatedAt         time.Time `json:"created_at"`
	NextTryAt         time.Time `json:"next_try_at"`
	DiscardUnresolved bool      `json:"discard_unresolved" doc:"The owner already chose to erase what the provider holds"`
}

// registerCleanupAPI mounts the stranded-session screen's three operations.
func (s *Service) registerCleanupAPI(api huma.API) {
	tags := []string{"WhatsApp"}
	huma.Register(api, huma.Operation{OperationID: "list-whatsapp-session-cleanups", Method: http.MethodGet,
		Path: "/v1/whatsapp/session-cleanups", Tags: tags, Summary: "Provider sessions kept after their connection was removed",
		Description: "A removed connection's provider session is destroyed once the provider confirms. One that still holds messages or files it has not delivered is kept and listed here."},
		func(ctx context.Context, _ *struct{}) (*struct {
			Body struct {
				Data []cleanupView `json:"data"`
			}
		}, error) {
			p, err := requireAdminUser(ctx)
			if err != nil {
				return nil, err
			}
			rows, err := s.d.DB.Pool.Query(ctx, `SELECT session_id, connection_id::text, attempts, last_error, created_at, next_try_at, discard_unresolved
				FROM whatsapp_session_cleanups WHERE workspace_id = $1 ORDER BY created_at, session_id LIMIT 200`, p.WorkspaceID)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (cleanupView, error) {
				var v cleanupView
				err := r.Scan(&v.SessionID, &v.ConnectionID, &v.Attempts, &v.LastError, &v.CreatedAt, &v.NextTryAt, &v.DiscardUnresolved)
				return v, err
			})
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			out := &struct {
				Body struct {
					Data []cleanupView `json:"data"`
				}
			}{}
			out.Body.Data = list
			return out, nil
		})

	huma.Register(api, huma.Operation{OperationID: "retry-whatsapp-session-cleanup", Method: http.MethodPost,
		Path: "/v1/whatsapp/session-cleanups/{session_id}/retry", Tags: tags, Summary: "Try destroying a kept provider session again",
		Description: "Safe: the provider still refuses while it holds undelivered messages or files, and nothing is erased.", DefaultStatus: http.StatusAccepted},
		func(ctx context.Context, in *struct {
			SessionID string `path:"session_id" maxLength:"200"`
		}) (*struct{}, error) {
			p, err := requireAdminUser(ctx)
			if err != nil {
				return nil, err
			}
			err = s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
				tag, err := tx.Exec(ctx, `UPDATE whatsapp_session_cleanups SET next_try_at = now() WHERE workspace_id = $1 AND session_id = $2`, p.WorkspaceID, in.SessionID)
				if err != nil {
					return err
				}
				if tag.RowsAffected() == 0 {
					return httpx.NotFound("Provider session")
				}
				return audit.Log(ctx, tx, p, p.WorkspaceID, "whatsapp.session_cleanup_retried", "whatsapp_session_cleanup", nil, map[string]any{"session_id": in.SessionID})
			})
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{}{}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "discard-whatsapp-session-cleanup", Method: http.MethodPost,
		Path: "/v1/whatsapp/session-cleanups/{session_id}/discard", Tags: tags, Summary: "Erase what a kept provider session still holds and destroy it",
		Description:   "An audited choice that needs a recent sign-in and the second factor: the messages and files the provider still holds are erased and WhatsApp will not send them again.",
		DefaultStatus: http.StatusAccepted},
		func(ctx context.Context, in *struct {
			SessionID string `path:"session_id" maxLength:"200"`
		}) (*struct{}, error) {
			p, err := requireAdminUser(ctx)
			if err != nil {
				return nil, err
			}
			err = s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
				ok, err := auth.PassesStepUp(ctx, tx, p)
				if err != nil {
					return err
				}
				if !ok {
					return httpx.E(http.StatusForbidden, "reauth_required", "Sign in again with your second factor, if enabled, to erase what the provider holds.")
				}
				tag, err := tx.Exec(ctx, `UPDATE whatsapp_session_cleanups SET discard_unresolved = true, next_try_at = now() WHERE workspace_id = $1 AND session_id = $2`, p.WorkspaceID, in.SessionID)
				if err != nil {
					return err
				}
				if tag.RowsAffected() == 0 {
					return httpx.NotFound("Provider session")
				}
				return audit.Log(ctx, tx, p, p.WorkspaceID, "whatsapp.session_cleanup_discarded", "whatsapp_session_cleanup", nil, map[string]any{"session_id": in.SessionID})
			})
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{}{}, nil
		})
}
