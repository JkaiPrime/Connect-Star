-- One row per active operational alert about a WhatsApp number's accepted deliveries. The row is
-- the durable "already told the admins" marker: it makes the alert once per condition across
-- restarts and concurrent sweeps, is removed when the condition clears (so a new one alerts
-- again) and is refreshed when an unresolved condition is repeated after the re-alert interval.
-- It holds no message content.
CREATE TABLE whatsapp_event_alerts (
    connection_id uuid NOT NULL REFERENCES whatsapp_connections(id) ON DELETE CASCADE,
    workspace_id  uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    kind          text NOT NULL CHECK (kind IN ('stale_pending', 'failed', 'backlog')),
    alerted_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (connection_id, kind)
);
CREATE INDEX whatsapp_event_alerts_ws_idx ON whatsapp_event_alerts(workspace_id);
