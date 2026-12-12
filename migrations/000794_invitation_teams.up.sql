-- Teams an invitation adds the person to when it is accepted. A team lead invites only into their own teams.
ALTER TABLE invitations ADD COLUMN team_ids uuid[] NOT NULL DEFAULT '{}';
