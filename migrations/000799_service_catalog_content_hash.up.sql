-- A catalog import that carries what the latest version already holds adds no version.
ALTER TABLE service_catalogs ADD COLUMN content_hash text;
