ALTER TABLE members DROP COLUMN suspended_at;
ALTER TABLE workspaces DROP COLUMN strict_departments;
DROP INDEX teams_one_triage;
ALTER TABLE teams DROP COLUMN triage;
ALTER TABLE teams DROP COLUMN global_read;
