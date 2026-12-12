package whatsapp

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/ids"
	"github.com/useopendesk/opendesk/internal/jobs"
	"github.com/useopendesk/opendesk/internal/whatsapp/thread"
)

// connectionColumns is the select list scanConnection reads.
const connectionColumns = `c.id, c.workspace_id, c.brand_id, c.name, c.phone_number_id, c.waba_id,
	c.display_phone, c.verified_name, c.api_version, c.status, c.last_error, c.last_event_at,
	c.created_at, c.updated_at, c.credentials_enc, c.provider, c.session_id, c.session_state,
	c.session_state_reason, c.session_state_at, c.reconciled_at, c.reconcile_status, c.provider_instance, c.lifecycle_epoch`

func scanConnection(row pgx.Row) (connection, error) {
	var c connection
	err := row.Scan(&c.ID, &c.WorkspaceID, &c.BrandID, &c.Name, &c.PhoneNumberID, &c.WABAID,
		&c.DisplayPhone, &c.VerifiedName, &c.APIVersion, &c.Status, &c.LastError, &c.LastEventAt,
		&c.CreatedAt, &c.UpdatedAt, &c.credentialsEnc, &c.Provider, &c.SessionID, &c.SessionState,
		&c.SessionStateReason, &c.SessionStateAt, &c.ReconciledAt, &c.ReconcileStatus, &c.ProviderInstance, &c.LifecycleEpoch)
	return c, err
}

// loadConnectionByID reads one connection by id, for the public webhook before a workspace
// is known.
func loadConnectionByID(ctx context.Context, q db.Querier, id uuid.UUID) (connection, error) {
	return scanConnection(q.QueryRow(ctx, `SELECT `+connectionColumns+` FROM whatsapp_connections c WHERE c.id = $1`, id))
}

// loadConnection reads one connection by id.
func loadConnection(ctx context.Context, q db.Querier, wid, id uuid.UUID) (connection, error) {
	return scanConnection(q.QueryRow(ctx, `SELECT `+connectionColumns+` FROM whatsapp_connections c
		WHERE c.workspace_id = $1 AND c.id = $2`, wid, id))
}

// listConnections lists a workspace's connections.
func listConnections(ctx context.Context, q db.Querier, wid uuid.UUID) ([]connection, error) {
	rows, err := q.Query(ctx, `SELECT `+connectionColumns+` FROM whatsapp_connections c
		WHERE c.workspace_id = $1 ORDER BY c.created_at`, wid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []connection
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// loadConnectionByPhoneNumber reads the workspace's connection for a number. Meta posts every
// number of an app to one callback URL, so the payload's phone_number_id decides the connection.
func loadConnectionByPhoneNumber(ctx context.Context, q db.Querier, wid uuid.UUID, phoneNumberID string) (connection, error) {
	return scanConnection(q.QueryRow(ctx, `SELECT `+connectionColumns+` FROM whatsapp_connections c
		WHERE c.workspace_id = $1 AND c.phone_number_id = $2`, wid, phoneNumberID))
}

// insertConnection stores a new connection.
func insertConnection(ctx context.Context, q db.Querier, c connection) error {
	_, err := q.Exec(ctx, `INSERT INTO whatsapp_connections (id, workspace_id, brand_id, name, phone_number_id,
		waba_id, display_phone, verified_name, api_version, status, last_error, created_by, created_at, updated_at, credentials_enc,
		provider, session_id, session_state, provider_instance)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`, c.ID, c.WorkspaceID, c.BrandID, c.Name,
		c.PhoneNumberID, c.WABAID, c.DisplayPhone, c.VerifiedName, c.APIVersion, c.Status, c.LastError,
		c.CreatedBy, c.CreatedAt, c.UpdatedAt, c.credentialsEnc, c.provider(), c.SessionID, c.SessionState, c.ProviderInstance)
	return err
}

// updateConnection stores a connection's mutable fields: name, credentials, the account it
// points at and its health.
func updateConnection(ctx context.Context, q db.Querier, c connection) error {
	_, err := q.Exec(ctx, `UPDATE whatsapp_connections SET name = $3, phone_number_id = $4, waba_id = $5,
		display_phone = $6, verified_name = $7, api_version = $8, status = $9, last_error = $10,
		credentials_enc = $11, updated_at = $12 WHERE workspace_id = $1 AND id = $2`, c.WorkspaceID, c.ID,
		c.Name, c.PhoneNumberID, c.WABAID, c.DisplayPhone, c.VerifiedName, c.APIVersion, c.Status,
		c.LastError, c.credentialsEnc, c.UpdatedAt)
	return err
}

// deleteConnection removes a connection, its inbound events and its templates; the API refuses it while an event is
// unresolved unless an admin chose to discard them. Its tickets
// and their windows stay with the number, for when it is connected again.
func deleteConnection(ctx context.Context, q db.Querier, wid, id uuid.UUID) error {
	_, err := q.Exec(ctx, `DELETE FROM whatsapp_connections WHERE workspace_id = $1 AND id = $2`, wid, id)
	return err
}

// lockConnection takes the connection's row lock for the rest of the transaction.
func lockConnection(ctx context.Context, q db.Querier, wid, id uuid.UUID) error {
	var one int
	return q.QueryRow(ctx, `SELECT 1 FROM whatsapp_connections WHERE workspace_id = $1 AND id = $2 FOR UPDATE`, wid, id).Scan(&one)
}

// countUnresolved counts a number's accepted deliveries that were not applied or dropped.
func countUnresolved(ctx context.Context, q db.Querier, connID uuid.UUID) (pending, failed int64, err error) {
	err = q.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'pending'), count(*) FILTER (WHERE status = 'failed')
		FROM whatsapp_inbound_events WHERE connection_id = $1`, connID).Scan(&pending, &failed)
	return
}

func withDiscard(m, extra map[string]any) map[string]any {
	for k, v := range extra {
		m[k] = v
	}
	return m
}

// insertInboundEvent stores a verified Meta delivery. false means Meta's retry of one already
// stored, so the dispatcher stops here.
func insertInboundEvent(ctx context.Context, q db.Querier, wid, connID uuid.UUID, externalID string, payload []byte) (uuid.UUID, bool, error) {
	id := ids.New()
	tag, err := q.Exec(ctx, `INSERT INTO whatsapp_inbound_events (id, workspace_id, connection_id, external_event_id, payload, received_at)
		VALUES ($1,$2,$3,$4,$5,now()) ON CONFLICT (connection_id, external_event_id) DO NOTHING`, id, wid, connID, externalID, json.RawMessage(payload))
	if err != nil {
		return uuid.Nil, false, err
	}
	return id, tag.RowsAffected() == 1, nil
}

// loadInboundEvent reads one stored delivery by id.
func loadInboundEvent(ctx context.Context, q db.Querier, wid, id uuid.UUID) (connID uuid.UUID, payload []byte, err error) {
	err = q.QueryRow(ctx, `SELECT connection_id, payload FROM whatsapp_inbound_events
		WHERE workspace_id = $1 AND id = $2`, wid, id).Scan(&connID, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil, pgx.ErrNoRows
	}
	return connID, payload, err
}

// touchConnection records the latest delivery on a connection and clears its error.
func touchConnection(ctx context.Context, q db.Querier, id uuid.UUID) error {
	_, err := q.Exec(ctx, `UPDATE whatsapp_connections SET last_event_at = now(), status = 'connected', last_error = '' WHERE id = $1`, id)
	return err
}

// markConnectionError records why a connection cannot send, so the settings page can say it.
func markConnectionError(ctx context.Context, q db.Querier, id uuid.UUID, msg string) error {
	_, err := q.Exec(ctx, `UPDATE whatsapp_connections SET status = 'error', last_error = $2 WHERE id = $1`, id, msg)
	return err
}

// errNoConversation and errDisconnected are why a ticket's WhatsApp message cannot go out.
var (
	errNoConversation = errors.New("ticket has no whatsapp conversation")
	errDisconnected   = errors.New("ticket's whatsapp number is not connected")
)

// ticketConnection is where a ticket's messages go out: its conversation (thread.ForTicket)
// and the connection that holds the conversation's number now, so a number disconnected and
// connected again keeps its tickets.
func ticketConnection(ctx context.Context, q db.Querier, wid, ticketID uuid.UUID) (connection, thread.Thread, error) {
	th, err := thread.ForTicket(ctx, q, wid, ticketID)
	if errors.Is(err, pgx.ErrNoRows) {
		return connection{}, th, errNoConversation
	}
	if err != nil {
		return connection{}, th, err
	}
	if th.ConnectionID == nil {
		return connection{}, th, errDisconnected
	}
	c, err := loadConnection(ctx, q, wid, *th.ConnectionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return connection{}, th, errDisconnected
	}
	return c, th, err
}

// Where an accepted delivery stands. Only applied and dropped ones are ever pruned.
const (
	eventPending = "pending" // accepted, not applied yet (or Tickets is off)
	eventApplied = "applied" // its messages and receipts are in
	eventFailed  = "failed"  // every attempt failed; kept until recovered
	eventDropped = "dropped" // acknowledged on purpose: nothing to apply (suspended workspace, unreadable body)
)

// settleEvent records how a delivery ended. A failed one may later become applied or
// pending again; an applied or dropped one is final.
func settleEvent(ctx context.Context, q db.Querier, wid, id uuid.UUID, status, reason string) error {
	_, err := q.Exec(ctx, `UPDATE whatsapp_inbound_events SET status = $3, last_error = $4,
			settled_at = CASE WHEN $3 = 'pending' THEN NULL ELSE now() END
		WHERE workspace_id = $1 AND id = $2 AND status IN ('pending', 'failed')`, wid, id, status, truncate(reason, 500))
	return err
}

// pruneEvents removes deliveries that were applied or dropped more than eventRetention ago.
// A pending or failed one is never removed: it is a message Meta will not send again.
func pruneEvents(ctx context.Context, q db.Querier) error {
	_, err := q.Exec(ctx, `DELETE FROM whatsapp_inbound_events
		WHERE status IN ('applied', 'dropped') AND received_at < now() - make_interval(secs => $1)`, eventRetention.Seconds())
	return err
}

// recoverBatch bounds one sweep; the next run takes the rest.
const recoverBatch = 200

// recoverPending queues the pending deliveries older than minAge that have no live inbound
// job: the job was discarded, lost with a restored database, or predates the status column.
// Rows are locked while queued, so two sweeps never queue one delivery twice. A delivery
// held while Tickets is off keeps its snoozed job and is left alone.
func (s *Service) recoverPending(ctx context.Context, minAge time.Duration) (int, error) {
	n := 0
	err := s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		// A job River discarded (a panic, or a worker killed on its last attempt) never marked
		// its delivery: it is failed and visible, not queued again for ever.
		failed, err := tx.Exec(ctx, `UPDATE whatsapp_inbound_events e SET status = 'failed', settled_at = now(),
				last_error = 'The delivery could not be applied. An admin can queue it again.'
			WHERE e.status = 'pending' AND e.received_at < now() - $1::interval
				AND EXISTS (SELECT 1 FROM river_job j WHERE j.kind = 'whatsapp.inbound' AND j.args->>'event_id' = e.id::text AND j.state = 'discarded')
				AND NOT EXISTS (SELECT 1 FROM river_job j WHERE j.kind = 'whatsapp.inbound' AND j.args->>'event_id' = e.id::text
					AND j.state IN ('available', 'pending', 'retryable', 'running', 'scheduled'))`, minAge.String())
		if err != nil {
			return err
		}
		if failed.RowsAffected() > 0 {
			s.d.Log.Warn("whatsapp deliveries whose job gave up marked failed", "count", failed.RowsAffected())
		}
		rows, err := tx.Query(ctx, `SELECT e.id, e.workspace_id, e.connection_id FROM whatsapp_inbound_events e
			WHERE e.status = 'pending' AND e.received_at < now() - $1::interval
				AND NOT EXISTS (SELECT 1 FROM river_job j WHERE j.kind = 'whatsapp.inbound' AND j.args->>'event_id' = e.id::text
					AND j.state IN ('available', 'pending', 'retryable', 'running', 'scheduled'))
			ORDER BY e.received_at LIMIT $2 FOR UPDATE OF e SKIP LOCKED`, minAge.String(), recoverBatch)
		if err != nil {
			return err
		}
		var list []jobs.WhatsAppInboundArgs
		for rows.Next() {
			var a jobs.WhatsAppInboundArgs
			if err := rows.Scan(&a.EventID, &a.WorkspaceID, &a.ConnectionID); err != nil {
				rows.Close()
				return err
			}
			list = append(list, a)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, a := range list {
			// Checked again with the row locked: a sweep that committed its job after this one
			// took its snapshot must not be queued over.
			var live bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM river_job j WHERE j.kind = 'whatsapp.inbound' AND j.args->>'event_id' = $1::text
				AND j.state IN ('available', 'pending', 'retryable', 'running', 'scheduled'))`, a.EventID).Scan(&live); err != nil {
				return err
			}
			if live {
				continue
			}
			n++
			if _, err := s.d.Jobs.InsertTx(ctx, tx, a, &river.InsertOpts{MaxAttempts: jobs.WhatsAppInboundAttempts}); err != nil {
				return err
			}
		}
		return nil
	})
	return n, err
}

// requeueFailedEvent puts one failed delivery of the workspace back in the queue. The
// delivery is applied by the same idempotent path as the first time, so what was already
// applied is not applied twice. false means there was no failed delivery with that id.
func (s *Service) requeueFailedEvent(ctx context.Context, tx pgx.Tx, wid, id uuid.UUID) (bool, error) {
	var a jobs.WhatsAppInboundArgs
	err := tx.QueryRow(ctx, `UPDATE whatsapp_inbound_events SET status = 'pending', settled_at = NULL
		WHERE workspace_id = $1 AND id = $2 AND status = 'failed' RETURNING id, workspace_id, connection_id`, wid, id).
		Scan(&a.EventID, &a.WorkspaceID, &a.ConnectionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, err = s.d.Jobs.InsertTx(ctx, tx, a, &river.InsertOpts{MaxAttempts: jobs.WhatsAppInboundAttempts})
	return err == nil, err
}

// eventReport is what an admin sees of the deliveries: counts by state and the failed ones.
type eventReport struct {
	Counts        map[string]int64 `json:"counts"`
	OldestPending *time.Time       `json:"oldest_pending,omitempty"`
	Failed        []failedEvent    `json:"failed"`
}

type failedEvent struct {
	ID           uuid.UUID `json:"id"`
	ConnectionID uuid.UUID `json:"connection_id"`
	ReceivedAt   time.Time `json:"received_at"`
	Error        string    `json:"error"`
}

// maxFailedListed bounds the failed list; the count is always complete.
const maxFailedListed = 100

func loadEventReport(ctx context.Context, q db.Querier, wid uuid.UUID) (eventReport, error) {
	rep := eventReport{Counts: map[string]int64{eventPending: 0, eventApplied: 0, eventFailed: 0, eventDropped: 0}, Failed: []failedEvent{}}
	rows, err := q.Query(ctx, `SELECT status, count(*), min(received_at) FROM whatsapp_inbound_events WHERE workspace_id = $1 GROUP BY status`, wid)
	if err != nil {
		return rep, err
	}
	for rows.Next() {
		var st string
		var n int64
		var oldest time.Time
		if err := rows.Scan(&st, &n, &oldest); err != nil {
			rows.Close()
			return rep, err
		}
		rep.Counts[st] = n
		if st == eventPending {
			rep.OldestPending = &oldest
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}
	frows, err := q.Query(ctx, `SELECT id, connection_id, received_at, last_error FROM whatsapp_inbound_events
		WHERE workspace_id = $1 AND status = 'failed' ORDER BY received_at LIMIT $2`, wid, maxFailedListed)
	if err != nil {
		return rep, err
	}
	rep.Failed, err = pgx.CollectRows(frows, func(r pgx.CollectableRow) (failedEvent, error) {
		var f failedEvent
		err := r.Scan(&f.ID, &f.ConnectionID, &f.ReceivedAt, &f.Error)
		return f, err
	})
	if rep.Failed == nil {
		rep.Failed = []failedEvent{}
	}
	return rep, err
}
