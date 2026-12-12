DROP TRIGGER IF EXISTS whatsapp_connections_session_cleanup ON whatsapp_connections;
DROP FUNCTION IF EXISTS whatsapp_queue_session_cleanup();
DROP TABLE IF EXISTS whatsapp_session_cleanups;
DROP INDEX IF EXISTS whatsapp_connections_instance_uq;
ALTER TABLE whatsapp_connections
    DROP COLUMN IF EXISTS lifecycle_lease_until, DROP COLUMN IF EXISTS lifecycle_op,
    DROP COLUMN IF EXISTS lifecycle_epoch, DROP COLUMN IF EXISTS provider_instance;
