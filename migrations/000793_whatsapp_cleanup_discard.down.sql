CREATE OR REPLACE FUNCTION whatsapp_queue_session_cleanup() RETURNS trigger AS $$
BEGIN
    IF OLD.provider = 'tefway' AND OLD.session_id <> '' THEN
        INSERT INTO whatsapp_session_cleanups (session_id, provider_instance, workspace_id, connection_id)
        VALUES (OLD.session_id, OLD.provider_instance, OLD.workspace_id, OLD.id) ON CONFLICT DO NOTHING;
    END IF;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;
ALTER TABLE whatsapp_session_cleanups DROP COLUMN discard_unresolved;
