package tickets

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/deps"
	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/helpdesk/hd"
	"github.com/useopendesk/opendesk/internal/helpdesk/kb"
	"github.com/useopendesk/opendesk/internal/helpdesk/wiki"
	"github.com/useopendesk/opendesk/internal/httpx"
	"github.com/useopendesk/opendesk/internal/products"
)

type ReportDay struct {
	Date    string `json:"date"`
	Created int    `json:"created"`
	Solved  int    `json:"solved"`
}

type ReportAgent struct {
	User                    domain.UserRef `json:"user"`
	Solved                  int            `json:"solved"`
	FirstResponseP50Minutes *float64       `json:"first_response_p50_minutes"`
}

// ReportTeam is one team's row of the overview; TeamID nil counts tickets without a team.
type ReportTeam struct {
	TeamID                  *uuid.UUID `json:"team_id"`
	Created                 int        `json:"created"`
	Solved                  int        `json:"solved"`
	OpenNow                 int        `json:"open_now"`
	FirstResponseP50Minutes *float64   `json:"first_response_p50_minutes"`
}

// ReportBrand is one brand's row of the overview.
type ReportBrand struct {
	BrandID                 uuid.UUID `json:"brand_id"`
	Created                 int       `json:"created"`
	Solved                  int       `json:"solved"`
	OpenNow                 int       `json:"open_now"`
	FirstResponseP50Minutes *float64  `json:"first_response_p50_minutes"`
}

// reportFilter narrows the overview to a team ("none": no team), a brand, a mailbox ("none":
// no mailbox) and a member's tickets (Assignee). TeamMembers is the workspace's
// settings.reports_team_members: a team's tickets are also those assigned to its leads and
// members. AgentRow, when set, keeps by_agent to that member's row: a member who sees their
// own row alone (onlineScope).
type reportFilter struct {
	Team        string
	Brand       string
	Mailbox     string
	Assignee    string
	TeamMembers bool
	AgentRow    *uuid.UUID
	// Hidden are the departments the caller may not read; set only while the workspace is strict
	// (reportScope), so reports of a strict workspace never count another department's tickets.
	Hidden []uuid.UUID
}

// reportsTeamMembersSQL is settings.reports_team_members (alias w), default false: in the
// reports, a team is its people (contracts/api.md "Agents report").
const reportsTeamMembersSQL = `COALESCE((w.settings ->> 'reports_team_members')::boolean, false)`

// teamMemberSQL is "the user in col is a lead or member of the team bound as $n" (observers
// watch a team without being on it), for a team of the workspace in wcol.
func teamMemberSQL(n int, col, wcol string) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM team_members tm JOIN teams tt ON tt.id = tm.team_id
		WHERE tm.team_id = $%[1]d::uuid AND tt.workspace_id = %[3]s AND tm.user_id = %[2]s AND tm.role <> 'observer')`, n, col, wcol)
}

// byMembers is whether a team id is picked and counts by its people.
func (f reportFilter) byMembers() bool {
	return f.TeamMembers && f.Team != "" && f.Team != hd.TeamNone
}

// sql binds the filter as $n and $n+1. Merged tickets count nowhere: a merge moved their
// messages, calls and threads to the ticket they went into and closed what was left, so they
// would make one conversation two tickets created, and the merge a solve.
//
// The mailbox is the one a ticket replies from (tickets.mailbox_id). It and the assignee are
// uuids validate parsed (or none for the mailbox), written in place so that every query keeps
// its arguments.
func (f reportFilter) sql(n int) string {
	members := ""
	if f.byMembers() {
		members = ` OR ` + teamMemberSQL(n, "t.assignee_id", "t.workspace_id")
	}
	s := fmt.Sprintf(` AND ($%[1]d = '' OR ($%[1]d = 'none' AND t.team_id IS NULL) OR t.team_id::text = $%[1]d%[3]s)
		AND ($%[2]d = '' OR t.brand_id::text = $%[2]d) AND t.merged_into_id IS NULL`, n, n+1, members)
	switch f.Mailbox {
	case "":
	case hd.TeamNone:
		s += ` AND t.mailbox_id IS NULL`
	default:
		s += ` AND t.mailbox_id = '` + uuid.MustParse(f.Mailbox).String() + `'`
	}
	if f.Assignee != "" {
		s += ` AND t.assignee_id = '` + uuid.MustParse(f.Assignee).String() + `'`
	}
	if len(f.Hidden) > 0 {
		ids := make([]string, len(f.Hidden))
		for i, h := range f.Hidden {
			ids[i] = `'` + h.String() + `'`
		}
		s += ` AND (t.team_id IS NULL OR t.team_id NOT IN (` + strings.Join(ids, ",") + `))`
	}
	return s
}

// reportScope is what a strict workspace hides from the caller's reports: the departments they may
// not read (global readers hide none). Outside strict departments reports count every ticket, as before.
func reportScope(ctx context.Context, q db.Querier, p *auth.Principal) ([]uuid.UUID, error) {
	var strict bool
	if err := q.QueryRow(ctx, `SELECT strict_departments FROM workspaces WHERE id = $1`, p.WorkspaceID).Scan(&strict); err != nil || !strict {
		return nil, err
	}
	return domain.ReadHiddenTeams(ctx, q, p)
}

// firstResponseSQL is a ticket's first response as the reports measure it (alias t): how long
// a customer waited for a person. It is first_responded_at, which only a person's public reply
// sets (author_type 'user': a member's, one whose account is gone, an imported agent's; Ollie,
// bots and automations write as 'system'), except none on a ticket the team started (a reply
// of the team's within a minute of the ticket's creation, before any customer message: an
// outbound email, a chat an agent opened), whose own first message would count as a first
// response of 0 minutes.
//
// The check reads messages_ticket_idx on a few rows, for tickets answered within a minute only.
const firstResponseSQL = `(CASE WHEN t.first_responded_at IS NULL THEN NULL
	WHEN t.first_responded_at <= t.created_at + interval '1 minute' AND EXISTS (SELECT 1 FROM messages fm
		WHERE fm.ticket_id = t.id AND fm.created_at <= t.created_at + interval '1 minute' AND fm.kind = 'reply'
			AND fm.direction = 'outbound' AND fm.deleted_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM messages fi WHERE fi.ticket_id = t.id AND fi.created_at <= fm.created_at
				AND fi.kind = 'reply' AND fi.direction = 'inbound' AND fi.deleted_at IS NULL)) THEN NULL
	ELSE t.first_responded_at END)`

func (f reportFilter) validate() (reportFilter, error) {
	f.Team, f.Brand = strings.TrimSpace(f.Team), strings.TrimSpace(f.Brand)
	if f.Team != "" && f.Team != hd.TeamNone {
		id, err := hd.ParseRef(f.Team, "team_id")
		if err != nil {
			return f, err
		}
		f.Team = id.String()
	}
	if f.Brand != "" {
		id, err := hd.ParseRef(f.Brand, "brand_id")
		if err != nil {
			return f, err
		}
		f.Brand = id.String()
	}
	if f.Mailbox = strings.TrimSpace(f.Mailbox); f.Mailbox != "" && f.Mailbox != hd.TeamNone {
		id, err := hd.ParseRef(f.Mailbox, "mailbox_id")
		if err != nil {
			return f, err
		}
		f.Mailbox = id.String()
	}
	if f.Assignee = strings.TrimSpace(f.Assignee); f.Assignee != "" {
		id, err := hd.ParseRef(f.Assignee, "assignee_id")
		if err != nil {
			return f, err
		}
		f.Assignee = id.String()
	}
	return f, nil
}

// Overview is GET /v1/reports/overview.
type ReportOverview struct {
	Created                 int            `json:"created"`
	Solved                  int            `json:"solved"`
	OpenNow                 int            `json:"open_now"`
	FirstResponseP50Minutes *float64       `json:"first_response_p50_minutes"`
	ResolutionP50Minutes    *float64       `json:"resolution_p50_minutes"`
	CSATAvg                 *float64       `json:"csat_avg"`
	CSATCount               int            `json:"csat_count"`
	SLABreached             int            `json:"sla_breached"`
	ByDay                   []ReportDay    `json:"by_day"`
	ByChannel               map[string]int `json:"by_channel"`
	BySeverity              map[string]int `json:"by_severity" doc:"Tickets created in the range by severity; none counts tickets without one"`
	ByAgent                 []ReportAgent  `json:"by_agent"`
	ByTeam                  []ReportTeam   `json:"by_team" doc:"Every team with tickets in the range or open now; team_id null counts tickets without a team"`
	ByBrand                 []ReportBrand  `json:"by_brand"`
}

// parseBound reads YYYY-MM-DD (a day in loc) or RFC 3339. endOfDay moves a date to the
// start of the next day so "to" is inclusive.
func parseBound(s string, loc *time.Location, endOfDay bool) (time.Time, bool, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, loc); err == nil {
		if endOfDay {
			t = t.AddDate(0, 0, 1)
		}
		return t, true, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true, nil
	}
	return time.Time{}, false, httpx.Validation("from and to must be YYYY-MM-DD or RFC 3339 timestamps")
}

func round1(v *float64) *float64 {
	if v == nil {
		return nil
	}
	r := math.Round(*v*10) / 10
	return &r
}

// reportPeriod reads a report's from and to in the workspace's timezone: the last 30 days
// by default, at most 366 days.
func reportPeriod(ctx context.Context, q db.Querier, wid uuid.UUID, fromS, toS string) (from, to time.Time, loc *time.Location, err error) {
	s, err := hd.LoadSettings(ctx, q, wid)
	if err != nil {
		return from, to, nil, err
	}
	loc = s.Location()
	to, ok, err := parseBound(toS, loc, true)
	if err != nil {
		return from, to, loc, err
	}
	if !ok {
		// Database-created events use the database clock. Use it for the default
		// report boundary too, so a small host/database clock skew cannot omit a
		// just-written event.
		if err := q.QueryRow(ctx, `SELECT now()`).Scan(&to); err != nil {
			return from, to, loc, err
		}
	}
	from, ok, err = parseBound(fromS, loc, false)
	if err != nil {
		return from, to, loc, err
	}
	if !ok {
		from = to.AddDate(0, 0, -30)
	}
	if !from.Before(to) {
		return from, to, loc, httpx.Validation("from must be before to")
	}
	if to.Sub(from) > 366*24*time.Hour {
		return from, to, loc, httpx.Validation("the range can be at most 366 days")
	}
	return from, to, loc, nil
}

func overview(ctx context.Context, q db.Querier, wid uuid.UUID, fromS, toS string, rf reportFilter) (ReportOverview, error) {
	o := ReportOverview{ByDay: []ReportDay{}, ByAgent: []ReportAgent{}, ByChannel: map[string]int{}, BySeverity: map[string]int{},
		ByTeam: []ReportTeam{}, ByBrand: []ReportBrand{}}
	rf, err := rf.validate()
	if err != nil {
		return o, err
	}
	if err := q.QueryRow(ctx, `SELECT `+reportsTeamMembersSQL+` FROM workspaces w WHERE w.id = $1`, wid).Scan(&rf.TeamMembers); err != nil {
		return o, err
	}
	from, to, loc, err := reportPeriod(ctx, q, wid, fromS, toS)
	if err != nil {
		return o, err
	}
	tz := loc.String()

	// Reports count every ticket, private teams' included, without subjects or contacts.
	base := `FROM tickets t WHERE t.workspace_id = $1 AND t.deleted_at IS NULL AND NOT t.spam` + rf.sql(4)
	var frP50, resP50, csatAvg *float64
	err = q.QueryRow(ctx, `SELECT
		(SELECT count(*) `+base+` AND t.created_at >= $2 AND t.created_at < $3),
		(SELECT count(*) `+base+` AND t.solved_at >= $2 AND t.solved_at < $3),
		(SELECT count(*) `+base+` AND t.status IN ('open', 'pending', 'on_hold')),
		(SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM `+firstResponseSQL+` - t.created_at) / 60) `+base+`
			AND t.created_at >= $2 AND t.created_at < $3 AND t.first_responded_at IS NOT NULL),
		(SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM t.solved_at - t.created_at) / 60) `+base+`
			AND t.solved_at >= $2 AND t.solved_at < $3),
		(SELECT avg(t.csat_score)::float8 `+base+` AND t.csat_score IS NOT NULL AND t.solved_at >= $2 AND t.solved_at < $3),
		(SELECT count(*) `+base+` AND t.csat_score IS NOT NULL AND t.solved_at >= $2 AND t.solved_at < $3),
		(SELECT count(DISTINCT a.ticket_id) FROM activities a JOIN tickets t ON t.id = a.ticket_id AND t.deleted_at IS NULL AND NOT t.spam
			WHERE a.workspace_id = $1 AND a.type = 'sla_breached' AND a.created_at >= $2 AND a.created_at < $3`+rf.sql(4)+`)`,
		wid, from, to, rf.Team, rf.Brand).Scan(&o.Created, &o.Solved, &o.OpenNow, &frP50, &resP50, &csatAvg, &o.CSATCount, &o.SLABreached)
	if err != nil {
		return o, err
	}
	o.FirstResponseP50Minutes, o.ResolutionP50Minutes = round1(frP50), round1(resP50)
	if csatAvg != nil {
		v := math.Round(*csatAvg*100) / 100
		o.CSATAvg = &v
	}

	base5 := `FROM tickets t WHERE t.workspace_id = $1 AND t.deleted_at IS NULL AND NOT t.spam` + rf.sql(5)
	rows, err := q.Query(ctx, `WITH days AS (
			SELECT generate_series(($2::timestamptz AT TIME ZONE $4)::date, (($3::timestamptz - interval '1 microsecond') AT TIME ZONE $4)::date,
				interval '1 day')::date AS day),
		c AS (SELECT (t.created_at AT TIME ZONE $4)::date AS day, count(*) AS n `+base5+` AND t.created_at >= $2 AND t.created_at < $3 GROUP BY 1),
		s AS (SELECT (t.solved_at AT TIME ZONE $4)::date AS day, count(*) AS n `+base5+` AND t.solved_at >= $2 AND t.solved_at < $3 GROUP BY 1)
		SELECT to_char(days.day, 'YYYY-MM-DD'), COALESCE(c.n, 0), COALESCE(s.n, 0)
		FROM days LEFT JOIN c USING (day) LEFT JOIN s USING (day) ORDER BY days.day`, wid, from, to, tz, rf.Team, rf.Brand)
	if err != nil {
		return o, err
	}
	o.ByDay, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReportDay, error) {
		var dc ReportDay
		err := r.Scan(&dc.Date, &dc.Created, &dc.Solved)
		return dc, err
	})
	if err != nil {
		return o, err
	}

	for _, c := range domain.Channels {
		o.ByChannel[c] = 0
	}
	rows, err = q.Query(ctx, `SELECT t.channel, count(*) `+base+` AND t.created_at >= $2 AND t.created_at < $3 GROUP BY t.channel`, wid, from, to, rf.Team, rf.Brand)
	if err != nil {
		return o, err
	}
	for rows.Next() {
		var ch string
		var n int
		if err := rows.Scan(&ch, &n); err != nil {
			rows.Close()
			return o, err
		}
		o.ByChannel[ch] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return o, err
	}

	for _, s := range hd.SeverityFilterValues {
		o.BySeverity[s] = 0
	}
	rows, err = q.Query(ctx, `SELECT COALESCE(t.severity, 'none'), count(*) `+base+` AND t.created_at >= $2 AND t.created_at < $3 GROUP BY 1`, wid, from, to, rf.Team, rf.Brand)
	if err != nil {
		return o, err
	}
	for rows.Next() {
		var sev string
		var n int
		if err := rows.Scan(&sev, &n); err != nil {
			rows.Close()
			return o, err
		}
		o.BySeverity[sev] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return o, err
	}

	// A team counted by its people lists its people alone, as the agents report does.
	agents := ""
	if rf.byMembers() {
		agents = ` AND ` + teamMemberSQL(4, "t.assignee_id", "t.workspace_id")
	}
	rows, err = q.Query(ctx, `SELECT u.id, u.name, u.email, u.avatar_url,
			count(*) FILTER (WHERE t.solved_at >= $2 AND t.solved_at < $3),
			percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM `+firstResponseSQL+` - t.created_at) / 60)
				FILTER (WHERE t.first_responded_at IS NOT NULL AND t.created_at >= $2 AND t.created_at < $3)
		FROM tickets t JOIN users u ON u.id = t.assignee_id
		JOIN members m ON m.workspace_id = t.workspace_id AND m.user_id = u.id
		WHERE t.workspace_id = $1 AND t.deleted_at IS NULL AND NOT t.spam`+rf.sql(4)+agents+`
			AND ($6::uuid IS NULL OR t.assignee_id = $6)
			AND ((t.solved_at >= $2 AND t.solved_at < $3) OR (t.created_at >= $2 AND t.created_at < $3))
		GROUP BY u.id, u.name, u.email, u.avatar_url
		ORDER BY 5 DESC, u.name LIMIT 100`, wid, from, to, rf.Team, rf.Brand, rf.AgentRow)
	if err != nil {
		return o, err
	}
	o.ByAgent, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReportAgent, error) {
		var a ReportAgent
		var p50 *float64
		err := r.Scan(&a.User.ID, &a.User.Name, &a.User.Email, &a.User.AvatarURL, &a.Solved, &p50)
		a.FirstResponseP50Minutes = round1(p50)
		return a, err
	})
	if err != nil {
		return o, err
	}
	if o.ByAgent == nil {
		o.ByAgent = []ReportAgent{}
	}

	// By team and by brand: created, solved, open now and first response, per group.
	group := func(col string) string {
		return `SELECT ` + col + `,
			count(*) FILTER (WHERE t.created_at >= $2 AND t.created_at < $3),
			count(*) FILTER (WHERE t.solved_at >= $2 AND t.solved_at < $3),
			count(*) FILTER (WHERE t.status IN ('open', 'pending', 'on_hold')),
			percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM ` + firstResponseSQL + ` - t.created_at) / 60)
				FILTER (WHERE t.first_responded_at IS NOT NULL AND t.created_at >= $2 AND t.created_at < $3)
			` + base + ` AND ((t.created_at >= $2 AND t.created_at < $3) OR (t.solved_at >= $2 AND t.solved_at < $3)
				OR t.status IN ('open', 'pending', 'on_hold'))
			GROUP BY 1 ORDER BY 2 DESC, 4 DESC, 1 LIMIT 500`
	}
	rows, err = q.Query(ctx, group("t.team_id"), wid, from, to, rf.Team, rf.Brand)
	if err != nil {
		return o, err
	}
	o.ByTeam, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReportTeam, error) {
		var x ReportTeam
		var p50 *float64
		err := r.Scan(&x.TeamID, &x.Created, &x.Solved, &x.OpenNow, &p50)
		x.FirstResponseP50Minutes = round1(p50)
		return x, err
	})
	if err != nil {
		return o, err
	}
	rows, err = q.Query(ctx, group("t.brand_id"), wid, from, to, rf.Team, rf.Brand)
	if err != nil {
		return o, err
	}
	o.ByBrand, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReportBrand, error) {
		var x ReportBrand
		var p50 *float64
		err := r.Scan(&x.BrandID, &x.Created, &x.Solved, &x.OpenNow, &p50)
		x.FirstResponseP50Minutes = round1(p50)
		return x, err
	})
	if o.ByTeam == nil {
		o.ByTeam = []ReportTeam{}
	}
	if o.ByBrand == nil {
		o.ByBrand = []ReportBrand{}
	}
	return o, err
}

// searchTickets is how many tickets GET /v1/search returns; the full list is GET /v1/tickets?q=.
const searchTickets = 8

// SearchResult is GET /v1/search.
type SearchResults struct {
	Tickets  []domain.Ticket  `json:"tickets"`
	Contacts []domain.Contact `json:"contacts"`
	Articles []kb.KbArticle   `json:"articles"`
	// WikiPages are the team's internal pages (contracts/wiki.md).
	WikiPages []wiki.WikiSearchHit `json:"wiki_pages"`
}

// search finds the caller's tickets, contacts, articles and wiki pages. brand narrows the articles to
// what that brand shows (its own and shared ones).
func search(ctx context.Context, q db.Querier, p *auth.Principal, query string, brand *uuid.UUID) (SearchResults, error) {
	res := SearchResults{Tickets: []domain.Ticket{}, Contacts: []domain.Contact{}, Articles: []kb.KbArticle{}, WikiPages: []wiki.WikiSearchHit{}}
	// A person signed in directly sees what their role allows; an API key or a person
	// acting through an OAuth grant only what its scopes allow.
	allowed := func(scope string) bool {
		return (p.Kind == auth.KindUser && p.GrantID == uuid.Nil) || p.HasScope(scope)
	}
	// Tickets off: contacts, articles and pages are still searched, its tickets never are.
	if allowed(auth.ScopeTicketsRead) && products.RequireTickets(ctx, q, p.WorkspaceID) == nil {
		lq, err := forCaller(ctx, q, p, listQuery{TicketFilters: hd.TicketFilters{Q: query}})
		if err != nil {
			return res, err
		}
		// For one address-like word, the tickets of that address come first: the customer's,
		// and those it wrote or was written to, before others that only mention the word.
		if domain.AddressQuery(query) != "" {
			byAddress := lq
			byAddress.byAddress = true
			page, err := listTickets(ctx, q, p.WorkspaceID, p.ActorUserID(), byAddress, "", "", searchTickets, "")
			if err != nil {
				return res, err
			}
			res.Tickets = page.Data
		}
		if len(res.Tickets) < searchTickets {
			page, err := listTickets(ctx, q, p.WorkspaceID, p.ActorUserID(), lq, "", "", searchTickets, "")
			if err != nil {
				return res, err
			}
			for _, t := range page.Data {
				if len(res.Tickets) < searchTickets && !slices.ContainsFunc(res.Tickets, func(x domain.Ticket) bool { return x.ID == t.ID }) {
					res.Tickets = append(res.Tickets, t)
				}
			}
		}
	}
	if allowed(auth.ScopeContactsRead) {
		args := []any{p.WorkspaceID, query, strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(query)) + "%"}
		cond := `ct.search @@ websearch_to_tsquery('simple', $2) OR ct.fields_search @@ websearch_to_tsquery('simple', $2)
			OR lower(ct.email::text) LIKE $3 OR lower(ct.name) LIKE $3 OR ` + domain.ExtraEmailLikeSQL("$3")
		if pq := prefixQuery(query); pq != "" {
			args = append(args, pq)
			cond += ` OR ct.search @@ to_tsquery('simple', $4) OR ct.fields_search @@ to_tsquery('simple', $4)`
		}
		if aq := domain.AddressQuery(query); aq != "" {
			args = append(args, aq)
			cond += ` OR ` + domain.ContactAddressSQL("ct", "$"+strconv.Itoa(len(args)))
		}
		rows, err := q.Query(ctx, domain.ContactSelect+` WHERE ct.workspace_id = $1 AND (`+cond+`) ORDER BY ct.updated_at DESC, ct.id LIMIT 5`, args...)
		if err != nil {
			return res, err
		}
		res.Contacts, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Contact, error) { return domain.ScanContact(r) })
		if err != nil {
			return res, err
		}
		if res.Contacts == nil {
			res.Contacts = []domain.Contact{}
		}
	}
	if allowed(auth.ScopeKBRead) {
		arts, err := kb.Search(ctx, q, p.WorkspaceID, query, 5, brand)
		if err != nil {
			return res, err
		}
		res.Articles = arts
	}
	if allowed(auth.ScopeWikiRead) {
		v, err := wiki.ViewerOf(ctx, q, p)
		if err != nil {
			return res, err
		}
		pages, err := wiki.Search(ctx, q, v, p.WorkspaceID, query, "", 5)
		if err != nil {
			return res, err
		}
		res.WikiPages = pages
	}
	return res, nil
}

func registerInsights(d *deps.Deps, api huma.API) {
	huma.Register(api, huma.Operation{OperationID: "search", Method: http.MethodGet, Path: "/v1/search",
		Summary: "Search tickets, contacts, articles and wiki pages", Tags: []string{"Search"},
		Description: "The top 8 tickets and top 5 of each other kind. API keys see only the kinds their scopes allow."},
		func(ctx context.Context, in *struct {
			Q       string `query:"q" required:"true" minLength:"1" maxLength:"200"`
			BrandID string `query:"brand_id" doc:"Articles of this brand and of every brand only"`
		}) (*struct{ Body SearchResults }, error) {
			p, err := requireAnyScope(ctx, auth.ScopeTicketsRead, auth.ScopeContactsRead, auth.ScopeKBRead, auth.ScopeWikiRead)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			q := strings.TrimSpace(in.Q)
			if q == "" {
				return nil, httpx.Validation("q is required")
			}
			var brand *uuid.UUID
			if strings.TrimSpace(in.BrandID) != "" {
				id, err := hd.ParseRef(in.BrandID, "brand_id")
				if err != nil {
					return nil, err
				}
				brand = &id
			}
			res, err := search(ctx, d.DB.Pool, p, q, brand)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body SearchResults }{res}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "report-overview", Method: http.MethodGet, Path: "/v1/reports/overview",
		Summary: "Helpdesk overview report", Tags: []string{"Reports"},
		Description: "from and to are YYYY-MM-DD (days in the workspace timezone, to inclusive) or RFC 3339. Default: the last 30 days. Spam, deleted and merged tickets are excluded. First response is how long a customer waited for a person's reply, never a bot's or an automation's: none on tickets the team started. team_id (or none), brand_id and mailbox_id (or none) narrow every figure, and assignee_id to the tickets assigned to one member; a member who is not an admin may only name themselves. " +
			"by_agent is personal, as the agents report: admins (and API keys) get every member's row, other members their own row alone."},
		func(ctx context.Context, in *struct {
			From       string `query:"from"`
			To         string `query:"to"`
			TeamID     string `query:"team_id" doc:"A team id, or none for tickets without a team"`
			BrandID    string `query:"brand_id"`
			MailboxID  string `query:"mailbox_id" doc:"A mailbox id: the tickets that reply from it. Or none for tickets without a mailbox (chat, phone, API)"`
			AssigneeID string `query:"assignee_id" doc:"A member: only the tickets assigned to them. Members who are not admins may only name themselves"`
		}) (*struct{ Body ReportOverview }, error) {
			p, err := auth.RequireWorkspace(ctx, auth.RoleViewer, auth.ScopeTicketsRead)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			if err := allowPerson(ctx, p, in.AssigneeID); err != nil {
				return nil, httpx.Wrap(err)
			}
			rf := reportFilter{Team: in.TeamID, Brand: in.BrandID, Mailbox: in.MailboxID, Assignee: in.AssigneeID}
			if rf.Hidden, err = reportScope(ctx, d.DB.Pool, p); err != nil {
				return nil, httpx.Wrap(err)
			}
			if scope, self := onlineScope(ctx, p); scope == onlineSelf {
				rf.AgentRow = self
			}
			o, err := overview(ctx, d.DB.Pool, p.WorkspaceID, in.From, in.To, rf)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body ReportOverview }{o}, nil
		})
}

// requireAnyScope accepts users with a workspace, and API keys holding any of scopes.
func requireAnyScope(ctx context.Context, scopes ...string) (*auth.Principal, error) {
	var last error
	for _, s := range scopes {
		p, err := auth.RequireWorkspace(ctx, auth.RoleViewer, s)
		if err == nil {
			return p, nil
		}
		last = err
	}
	return nil, last
}
