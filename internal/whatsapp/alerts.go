package whatsapp

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/useopendesk/opendesk/internal/helpdesk/hd"
	"github.com/useopendesk/opendesk/internal/jobs"
)

// NotifyDeliveryAlert is the in-app notification owners and admins get when accepted WhatsApp
// deliveries stall (contracts/whatsapp.md "Operational alerts").
const NotifyDeliveryAlert = "whatsapp_delivery_alert"

// Alert kinds. failed covers a delivery that failed and one whose job ran out of retries: both
// end as a failed delivery an admin must queue again.
const (
	alertStalePending = "stale_pending"
	alertFailed       = "failed"
	alertBacklog      = "backlog"
)

const (
	// alertPendingAfter is how long a delivery may stay pending before its number alerts.
	alertPendingAfter = 30 * time.Minute
	// alertBacklogAt is the pending count at which a number alerts as backlogged.
	alertBacklogAt = 100
	// alertRepeatAfter is how often an unresolved condition tells the admins again.
	alertRepeatAfter = 24 * time.Hour
	// alertLockKey serializes sweeps across processes (pg_try_advisory_xact_lock).
	alertLockKey = 0x57414c52 // "WALR"
)

type alertState struct {
	connID, wid uuid.UUID
	name        string
	pending     int64
	stale       int64
	failed      int64
	oldestAgeS  int64
}

type alertWorker struct {
	river.WorkerDefaults[jobs.WhatsAppAlertArgs]
	s *Service
}

func (w *alertWorker) Work(ctx context.Context, _ *river.Job[jobs.WhatsAppAlertArgs]) error {
	_, err := w.s.evaluateAlerts(ctx)
	return err
}

// evaluateAlerts compares every number's unresolved deliveries with its recorded alerts: a new
// condition alerts the workspace's owners and admins once, a cleared one forgets its alert so a
// later one alerts again, an unresolved one repeats after alertRepeatAfter. It runs in one
// transaction under an advisory lock, so concurrent sweeps and restarts never alert twice.
// It returns how many notifications' worth of alerts it raised.
func (s *Service) evaluateAlerts(ctx context.Context) (int, error) {
	raised := 0
	err := s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		var got bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, int64(alertLockKey)).Scan(&got); err != nil || !got {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT c.id, c.workspace_id, c.name,
				count(*) FILTER (WHERE e.status = 'pending'),
				count(*) FILTER (WHERE e.status = 'pending' AND e.received_at < now() - make_interval(secs => $1)),
				count(*) FILTER (WHERE e.status = 'failed'),
				COALESCE(extract(epoch FROM now() - min(e.received_at))::bigint, 0)
			FROM whatsapp_connections c JOIN whatsapp_inbound_events e ON e.connection_id = c.id
				AND e.workspace_id = c.workspace_id AND e.status IN ('pending', 'failed')
			GROUP BY c.id, c.workspace_id, c.name`, alertPendingAfter.Seconds())
		if err != nil {
			return err
		}
		states, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (alertState, error) {
			var a alertState
			err := r.Scan(&a.connID, &a.wid, &a.name, &a.pending, &a.stale, &a.failed, &a.oldestAgeS)
			return a, err
		})
		if err != nil {
			return err
		}
		active := map[[2]string]bool{}
		for _, a := range states {
			for kind, n := range map[string]int64{alertStalePending: a.stale, alertFailed: a.failed, alertBacklog: a.pending} {
				if kind == alertBacklog && n < alertBacklogAt/2 || kind != alertBacklog && n == 0 {
					continue
				}
				// A backlog that falls back under its threshold keeps its alert until it halves, so a
				// count that hovers around the threshold does not alert again at every crossing.
				active[[2]string{a.connID.String(), kind}] = true
				if kind == alertBacklog && n < alertBacklogAt {
					continue
				}
				// New alert, or the repeat of an unresolved one; false when it was told recently.
				var fire bool
				if err := tx.QueryRow(ctx, `WITH up AS (
						INSERT INTO whatsapp_event_alerts (connection_id, workspace_id, kind, alerted_at) VALUES ($1,$2,$3,now())
						ON CONFLICT (connection_id, kind) DO UPDATE SET alerted_at = now()
							WHERE whatsapp_event_alerts.alerted_at < now() - make_interval(secs => $4)
						RETURNING 1)
					SELECT EXISTS (SELECT 1 FROM up)`, a.connID, a.wid, kind, alertRepeatAfter.Seconds()).Scan(&fire); err != nil {
					return err
				}
				if !fire {
					continue
				}
				if err := s.notifyAdmins(ctx, tx, a, kind, n); err != nil {
					return err
				}
				raised++
			}
		}
		// Recovery: forget alerts whose condition is gone.
		old, err := tx.Query(ctx, `SELECT connection_id, kind FROM whatsapp_event_alerts`)
		if err != nil {
			return err
		}
		type key struct {
			id   uuid.UUID
			kind string
		}
		keys, err := pgx.CollectRows(old, func(r pgx.CollectableRow) (key, error) {
			var k key
			err := r.Scan(&k.id, &k.kind)
			return k, err
		})
		if err != nil {
			return err
		}
		for _, k := range keys {
			if !active[[2]string{k.id.String(), k.kind}] {
				if _, err := tx.Exec(ctx, `DELETE FROM whatsapp_event_alerts WHERE connection_id = $1 AND kind = $2`, k.id, k.kind); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return raised, err
}

// notifyAdmins sends one alert to the workspace's owners and admins. It names the number, the
// kind and a count: never a message body, a webhook payload or a credential.
func (s *Service) notifyAdmins(ctx context.Context, tx pgx.Tx, a alertState, kind string, count int64) error {
	rows, err := tx.Query(ctx, `SELECT user_id FROM members WHERE workspace_id = $1 AND role IN ('owner','admin') ORDER BY user_id`, a.wid)
	if err != nil {
		return err
	}
	admins, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, uid := range admins {
		if err := hd.Notify(ctx, tx, a.wid, uid, NotifyDeliveryAlert, nil, map[string]any{
			"connection_id": a.connID, "name": a.name, "kind": kind, "count": count,
			"oldest_age_minutes": a.oldestAgeS / 60,
		}); err != nil {
			return err
		}
	}
	return nil
}
