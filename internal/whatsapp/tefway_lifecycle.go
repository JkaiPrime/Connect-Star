package whatsapp

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/audit"
	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/config"
	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/httpx"
)

// A Tefway session is owned by one connection on one operator-approved provider instance.
// Lifecycle operations (start, stop, logout, delete) hold a lease with an epoch; a state write
// carries the epoch it read under, so a slow or stale writer cannot overwrite a newer one. A
// session whose connection is removed, by any path, is destroyed from a durable queue.

const (
	defaultInstance = "default"
	leaseSeconds    = 60
)

// tefwayClientFor is the approved provider client of an instance, nil when the operator
// configured none by that id. The URL and credential come from configuration only.
func (s *Service) tefwayClientFor(instance string) *TefwayClient {
	s.tefwayOnce.Do(func() {
		s.tefway = map[string]*TefwayClient{}
		if s.d.Cfg.TefwayWhatsAppURL != "" {
			if c, err := NewTefwayClient(s.d.Cfg.TefwayWhatsAppURL, s.d.Cfg.TefwayWhatsAppAdminToken, nil); err != nil {
				s.d.Log.Error("tefway whatsapp provider disabled", "instance", defaultInstance, "err", err)
			} else {
				s.tefway[defaultInstance] = c
			}
		}
		for _, in := range s.d.Cfg.TefwayWhatsAppInstances {
			if c, err := NewTefwayClient(in.URL, in.AdminToken, nil); err != nil {
				s.d.Log.Error("tefway whatsapp provider disabled", "instance", in.ID, "err", err)
			} else {
				s.tefway[in.ID] = c
			}
		}
	})
	return s.tefway[instance]
}

// tefwayConfigured reports whether the operator approved any provider instance.
func (s *Service) tefwayConfigured() bool {
	s.tefwayClientFor(defaultInstance)
	return len(s.tefway) > 0
}

// instanceOf is the instance a connection runs on; a row that predates the column ran on the
// one global endpoint.
func (c connection) instance() string {
	if c.ProviderInstance == "" {
		return defaultInstance
	}
	return c.ProviderInstance
}

// instancesFor lists the instance ids a workspace may assign that no connection holds yet.
func (s *Service) instancesFor(ctx context.Context, wid uuid.UUID) ([]string, error) {
	s.tefwayClientFor(defaultInstance) // build the table
	rows, err := s.d.DB.Pool.Query(ctx, `SELECT provider_instance FROM whatsapp_connections WHERE provider = 'tefway'`)
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		taken[id] = true
	}
	rows.Close()
	if rows.Err() != nil {
		return nil, rows.Err()
	}
	cfg := map[string]config.TefwayInstance{}
	for _, in := range s.d.Cfg.TefwayWhatsAppInstances {
		cfg[in.ID] = in
	}
	var out []string
	for id := range s.tefway {
		if taken[id] {
			continue
		}
		if in, ok := cfg[id]; ok && len(in.Workspaces) > 0 && !slices.Contains(in.Workspaces, wid.String()) {
			continue
		}
		out = append(out, id)
	}
	slices.Sort(out)
	return out, nil
}

// chooseInstance validates the instance a workspace asks for; with none named, "default" if
// it is free, else the first free one this workspace may take.
func (s *Service) chooseInstance(ctx context.Context, wid uuid.UUID, asked string) (string, error) {
	free, err := s.instancesFor(ctx, wid)
	if err != nil {
		return "", httpx.Wrap(err)
	}
	asked = strings.TrimSpace(asked)
	switch {
	case asked != "" && slices.Contains(free, asked):
		return asked, nil
	case asked != "":
		return "", httpx.E(http.StatusUnprocessableEntity, "whatsapp_instance_unavailable", "That WhatsApp provider instance is not available to this workspace.")
	case slices.Contains(free, defaultInstance):
		return defaultInstance, nil
	case len(free) == 0:
		return "", httpx.E(http.StatusConflict, "whatsapp_instance_unavailable", "Every WhatsApp provider instance is in use. Ask your administrator to add one.")
	}
	// Free instances are interchangeable: the paired phone decides the number. The operator's
	// workspaces list is the authorization, so the first one this workspace may take will do.
	return free[0], nil
}

// withLease runs one lifecycle operation of a session alone. A second one, while the first
// holds the lease, is a 409. fn gets the epoch the lease took; state writes made under it
// are refused once a newer operation has taken the lease.
func (s *Service) withLease(ctx context.Context, c connection, op string, fn func(epoch int64) error) error {
	var epoch int64
	err := s.d.DB.Pool.QueryRow(ctx, `UPDATE whatsapp_connections SET lifecycle_epoch = lifecycle_epoch + 1, lifecycle_op = $3,
			lifecycle_lease_until = now() + make_interval(secs => $4)
		WHERE workspace_id = $1 AND id = $2 AND (lifecycle_lease_until IS NULL OR lifecycle_lease_until < now())
		RETURNING lifecycle_epoch`, c.WorkspaceID, c.ID, op, leaseSeconds).Scan(&epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.E(http.StatusConflict, "whatsapp_session_busy", "Another operation on this session is running. Try again in a moment.")
	}
	if err != nil {
		return httpx.Wrap(err)
	}
	defer func() {
		_, _ = s.d.DB.Pool.Exec(context.WithoutCancel(ctx), `UPDATE whatsapp_connections SET lifecycle_lease_until = NULL, lifecycle_op = ''
			WHERE workspace_id = $1 AND id = $2 AND lifecycle_epoch = $3`, c.WorkspaceID, c.ID, epoch)
	}()
	return fn(epoch)
}

// leaseHeld reports whether a lifecycle operation is running on the connection.
func leaseHeld(ctx context.Context, q db.Querier, wid, id uuid.UUID) (bool, error) {
	var held bool
	err := q.QueryRow(ctx, `SELECT COALESCE(lifecycle_lease_until > now(), false) FROM whatsapp_connections WHERE workspace_id = $1 AND id = $2`, wid, id).Scan(&held)
	return held, err
}

// cleanupBatch bounds one sweep of the destroy queue.
const cleanupBatch = 20

// runSessionCleanups destroys the provider sessions whose connection is gone. A row is
// claimed for five minutes, then removed once the provider confirms (a session it no longer
// has counts); a failure keeps the row and says why, for the next sweep.
func (s *Service) runSessionCleanups(ctx context.Context) {
	rows, err := s.d.DB.Pool.Query(ctx, `UPDATE whatsapp_session_cleanups SET next_try_at = now() + interval '5 minutes', attempts = attempts + 1
		WHERE session_id IN (SELECT session_id FROM whatsapp_session_cleanups WHERE next_try_at <= now() ORDER BY created_at LIMIT $1 FOR UPDATE SKIP LOCKED)
		RETURNING session_id, provider_instance`, cleanupBatch)
	if err != nil {
		s.d.Log.Error("whatsapp session cleanup: claim", "err", err)
		return
	}
	type job struct{ session, instance string }
	var todo []job
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.session, &j.instance); err == nil {
			todo = append(todo, j)
		}
	}
	rows.Close()
	for _, j := range todo {
		s.destroySession(ctx, j.session, j.instance)
	}
}

// destroySession deletes one provider session and its queue row; it reports whether the
// session is gone. The provider keeps a session that still holds undelivered events (a conflict,
// so the row stays queued) unless the row carries an explicit, audited discard_unresolved.
func (s *Service) destroySession(ctx context.Context, sessionID, instance string) bool {
	inst := instance
	if inst == "" {
		inst = defaultInstance
	}
	cl := s.tefwayClientFor(inst)
	var err error
	if cl == nil {
		err = errors.New("provider instance not configured")
	} else {
		var discard bool
		_ = s.d.DB.Pool.QueryRow(ctx, `SELECT discard_unresolved FROM whatsapp_session_cleanups WHERE session_id = $1`, sessionID).Scan(&discard)
		err = cl.DeleteSessionAt(context.WithoutCancel(ctx), sessionID, discard)
	}
	if err != nil {
		s.d.Log.Error("whatsapp: provider session not destroyed, kept queued", "instance", inst, "err", err)
		_, _ = s.d.DB.Pool.Exec(context.WithoutCancel(ctx), `UPDATE whatsapp_session_cleanups SET last_error = $2 WHERE session_id = $1`, sessionID, truncate(err.Error(), 200))
		return false
	}
	_, _ = s.d.DB.Pool.Exec(context.WithoutCancel(ctx), `DELETE FROM whatsapp_session_cleanups WHERE session_id = $1`, sessionID)
	return true
}

// setSessionStateAt is setSessionState for a writer that read under an epoch: a newer
// lifecycle operation makes it a no-op.
func (s *Service) setSessionStateAt(ctx context.Context, q db.Querier, c connection, state, reason string, epoch int64) error {
	return s.writeSessionState(ctx, q, c.WorkspaceID, c.ID, state, reason, false, epoch)
}

// unassignedPrefix starts the provider_instance of a session parked without an instance.
const unassignedPrefix = "unassigned-"

// assignInstance gives a parked session one of the free instances the operator configured, only
// when that instance's provider itself holds the session's token: the choice is the operator's
// list (never a URL a workspace typed) and the session must really be there. The lease and its
// epoch order it against any other lifecycle operation; the change is audited.
func (s *Service) assignInstance(ctx context.Context, p *auth.Principal, rawID, asked string) (ConnectionView, error) {
	c, err := s.loadWorkspaceConnection(ctx, p.WorkspaceID, rawID)
	if err != nil {
		return ConnectionView{}, err
	}
	if c.provider() != ProviderTefway {
		return ConnectionView{}, unsupportedHTTP("session", c.provider())
	}
	if !strings.HasPrefix(c.ProviderInstance, unassignedPrefix) {
		return ConnectionView{}, httpx.E(http.StatusConflict, "whatsapp_instance_assigned", "This session already has a provider instance.")
	}
	// Named: that instance alone. Not named: the free instances this workspace may take, and the one
	// whose provider holds this session is the answer.
	var candidates []string
	if strings.TrimSpace(asked) != "" {
		instance, err := s.chooseInstance(ctx, p.WorkspaceID, asked)
		if err != nil {
			return ConnectionView{}, err
		}
		candidates = []string{instance}
	} else if candidates, err = s.instancesFor(ctx, p.WorkspaceID); err != nil {
		return ConnectionView{}, httpx.Wrap(err)
	}
	if len(candidates) == 0 {
		return ConnectionView{}, httpx.E(http.StatusConflict, "whatsapp_instance_unavailable", "Every WhatsApp provider instance is in use. Ask your administrator to add one.")
	}
	creds, err := s.openTefwayCredentials(c)
	if err != nil {
		return ConnectionView{}, httpx.Wrap(err)
	}
	instance := ""
	for _, id := range candidates {
		cl := s.tefwayClientFor(id)
		if cl == nil {
			continue
		}
		_, err := cl.Status(ctx, creds.SessionToken)
		if err == nil {
			instance = id
			break
		}
		if !IsProviderKind(err, ProviderUnauthorized) && !IsProviderKind(err, ProviderNotFound) {
			return ConnectionView{}, providerHTTP(err)
		}
	}
	if instance == "" {
		return ConnectionView{}, httpx.E(http.StatusUnprocessableEntity, "whatsapp_instance_mismatch", "No available provider instance holds this session.")
	}
	err = s.withLease(ctx, c, "assign", func(epoch int64) error {
		return s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `UPDATE whatsapp_connections SET provider_instance = $3, updated_at = now()
				WHERE workspace_id = $1 AND id = $2 AND provider_instance = $4 AND lifecycle_epoch = $5`,
				c.WorkspaceID, c.ID, instance, c.ProviderInstance, epoch)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return httpx.Conflict("This session changed while it was being assigned. Try again.")
			}
			c.ProviderInstance = instance
			return audit.Log(ctx, tx, p, p.WorkspaceID, "whatsapp.instance_assigned", whatsappConnectionType, &c.ID, map[string]any{"provider": ProviderTefway, "instance": instance})
		})
	})
	if db.IsUniqueViolation(err, "whatsapp_connections_instance_uq") {
		return ConnectionView{}, httpx.Conflict("This WhatsApp provider instance is already in use.")
	}
	if err != nil {
		return ConnectionView{}, httpx.Wrap(err)
	}
	return s.view(c, false), nil
}
