ALTER TABLE kb_articles DROP CONSTRAINT kb_articles_service_fk;
ALTER TABLE kb_articles DROP COLUMN service_definition_id;
DROP TABLE service_requests;
DROP TABLE service_definition_versions;
DROP TABLE service_definitions;
DROP TABLE service_catalog_links;
DROP TABLE service_catalog_items;
DROP TABLE service_catalogs;
