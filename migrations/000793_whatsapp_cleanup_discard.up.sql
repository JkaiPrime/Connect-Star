-- A provider session with events it has not delivered is kept, not destroyed, unless the removal
-- was an explicit, authorized destruction: the connection's owner-level delete with
-- discard_unresolved, or deleting the workspace (a transaction that sets opendesk.discard_unresolved).
ALTER TABLE whatsapp_session_cleanups ADD COLUMN discard_unresolved boolean NOT NULL DEFAULT false;

CREATE OR REPLACE FUNCTION whatsapp_queue_session_cleanup() RETURNS trigger AS $$
BEGIN
    IF OLD.provider = 'tefway' AND OLD.session_id <> '' THEN
        INSERT INTO whatsapp_session_cleanups (session_id, provider_instance, workspace_id, connection_id, discard_unresolved)
        VALUES (OLD.session_id, OLD.provider_instance, OLD.workspace_id, OLD.id, COALESCE(current_setting('opendesk.discard_unresolved', true), '') = 'on')
        ON CONFLICT (session_id) DO UPDATE SET discard_unresolved = whatsapp_session_cleanups.discard_unresolved OR EXCLUDED.discard_unresolved;
    END IF;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;
