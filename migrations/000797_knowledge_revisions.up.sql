-- Help-center article history. History starts with this migration: articles that exist now have
-- no earlier revisions and none are invented. A revision is immutable; restoring adds a new one.
ALTER TABLE kb_articles ADD COLUMN version integer NOT NULL DEFAULT 1;

CREATE TABLE kb_article_revisions (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    article_id   uuid NOT NULL REFERENCES kb_articles(id) ON DELETE CASCADE,
    number       integer NOT NULL CHECK (number > 0),
    title        text NOT NULL,
    excerpt      text NOT NULL DEFAULT '',
    body_html    text NOT NULL DEFAULT '',
    status       text NOT NULL CHECK (status IN ('draft', 'published')),
    author_id    uuid REFERENCES users(id) ON DELETE SET NULL,
    summary      text NOT NULL DEFAULT '' CHECK (length(summary) <= 300),
    note         text NOT NULL DEFAULT '' CHECK (length(note) <= 2000),
    restored_from integer,
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (article_id, number)
);
CREATE INDEX kb_article_revisions_ws_idx ON kb_article_revisions(workspace_id, article_id, number DESC);
CREATE INDEX kb_article_revisions_author_idx ON kb_article_revisions(author_id) WHERE author_id IS NOT NULL;

-- The wiki already keeps snapshots; they gain a number and a summary.
ALTER TABLE wiki_page_revisions ADD COLUMN number integer, ADD COLUMN summary text NOT NULL DEFAULT '' CHECK (length(summary) <= 300), ADD COLUMN restored_from integer;
UPDATE wiki_page_revisions r SET number = s.n
    FROM (SELECT id, row_number() OVER (PARTITION BY page_id ORDER BY created_at, id) AS n FROM wiki_page_revisions) s WHERE s.id = r.id;
ALTER TABLE wiki_page_revisions ALTER COLUMN number SET NOT NULL;
CREATE UNIQUE INDEX wiki_page_revisions_number_idx ON wiki_page_revisions(page_id, number);

-- How the public help center names an article's authors: by name or not at all.
ALTER TABLE brands ADD COLUMN kb_author_display text NOT NULL DEFAULT 'name' CHECK (kb_author_display IN ('name', 'hidden'));
