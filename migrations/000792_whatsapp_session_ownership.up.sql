-- A Tefway WhatsApp session runs on a provider instance the operator configured, one instance
-- per number: an instance belongs to one connection, whichever workspace asks. Lifecycle
-- operations on a session (start, stop, logout, delete) hold a short lease with a counter, so
-- two never run at once and a slow, stale one cannot write state over a newer one. A provider
-- session whose connection disappears, by any path, is destroyed from a durable queue.
ALTER TABLE whatsapp_connections
    ADD COLUMN provider_instance     text NOT NULL DEFAULT '',
    ADD COLUMN lifecycle_epoch       bigint NOT NULL DEFAULT 0,
    ADD COLUMN lifecycle_op          text NOT NULL DEFAULT '',
    ADD COLUMN lifecycle_lease_until timestamptz;
-- Sessions made before this ran on the one global endpoint: the oldest keeps it as "default"; one
-- instance never serves two numbers, so any other is parked under its own id until the operator
-- assigns it an instance.
UPDATE whatsapp_connections c SET provider_instance = CASE
    WHEN c.id = (SELECT x.id FROM whatsapp_connections x WHERE x.provider = 'tefway' ORDER BY x.created_at, x.id LIMIT 1) THEN 'default'
    ELSE 'unassigned-' || c.id::text END
WHERE c.provider = 'tefway';
CREATE UNIQUE INDEX whatsapp_connections_instance_uq ON whatsapp_connections(provider_instance) WHERE provider = 'tefway';

CREATE TABLE whatsapp_session_cleanups (
    session_id        text PRIMARY KEY,
    provider_instance text NOT NULL,
    workspace_id      uuid NOT NULL,
    connection_id     uuid NOT NULL,
    attempts          int NOT NULL DEFAULT 0,
    last_error        text NOT NULL DEFAULT '',
    created_at        timestamptz NOT NULL DEFAULT now(),
    next_try_at       timestamptz NOT NULL DEFAULT now()
);

CREATE FUNCTION whatsapp_queue_session_cleanup() RETURNS trigger AS $$
BEGIN
    IF OLD.provider = 'tefway' AND OLD.session_id <> '' THEN
        INSERT INTO whatsapp_session_cleanups (session_id, provider_instance, workspace_id, connection_id)
        VALUES (OLD.session_id, OLD.provider_instance, OLD.workspace_id, OLD.id) ON CONFLICT DO NOTHING;
    END IF;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;
CREATE TRIGGER whatsapp_connections_session_cleanup BEFORE DELETE ON whatsapp_connections
    FOR EACH ROW EXECUTE FUNCTION whatsapp_queue_session_cleanup();
