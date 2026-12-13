ALTER TABLE brands DROP COLUMN kb_author_display;
DROP INDEX wiki_page_revisions_number_idx;
ALTER TABLE wiki_page_revisions DROP COLUMN restored_from, DROP COLUMN summary, DROP COLUMN number;
DROP TABLE kb_article_revisions;
ALTER TABLE kb_articles DROP COLUMN version;
