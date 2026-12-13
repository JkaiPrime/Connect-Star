-- Department access policy. A member of a team with global_read may read every ticket of the
-- workspace (reads only). triage marks the team that receives tickets nobody routed while the
-- workspace is strict (every team private, no ticket without a team).
ALTER TABLE teams ADD COLUMN global_read boolean NOT NULL DEFAULT false;
ALTER TABLE teams ADD COLUMN triage boolean NOT NULL DEFAULT false;
CREATE UNIQUE INDEX teams_one_triage ON teams (workspace_id) WHERE triage;
ALTER TABLE workspaces ADD COLUMN strict_departments boolean NOT NULL DEFAULT false;
-- A suspended member keeps their seat, history and teams but cannot reach the workspace until reactivated.
ALTER TABLE members ADD COLUMN suspended_at timestamptz;
