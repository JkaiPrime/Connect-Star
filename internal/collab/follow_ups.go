package collab

import (
	"context"
	"errors"
	"html"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/email"
	"github.com/useopendesk/opendesk/internal/httpx"
	"github.com/useopendesk/opendesk/internal/ids"
	"github.com/useopendesk/opendesk/internal/jobs"
)

// Follow-ups (contracts/collab.md "Follow-ups"): a send may ask for a follow-up after a
// number of hours. When it is due and nobody has written in the conversation since the
// message it follows, the member's own follow-up text goes out as a reply in it, from the
// same address to the same To and Cc, with their signature. Any later message stops it: a
// reply from someone else (replied), or one from the account itself (stopped). The texts
// are the member's (Settings → Mail follow-ups) and are copied when the email is sent.

const (
	FollowUpScheduled = "scheduled"
	FollowUpSending   = "sending"
	FollowUpSent      = "sent"
	FollowUpReplied   = "replied"
	FollowUpStopped   = "stopped"
	FollowUpCancelled = "cancelled"
	FollowUpFailed    = "failed"
)

const (
	// maxFollowUpHours bounds a follow-up's delay: 30 days.
	maxFollowUpHours = 720
	// maxFollowUpHTML bounds a follow-up text.
	maxFollowUpHTML = 20000
	// followUpDueBatch bounds the follow-ups one due transaction takes.
	followUpDueBatch = 200
	// followUpSyncWait is how long a due follow-up waits for its account to sync before it
	// fails: until then a reply may not have been fetched.
	followUpSyncWait = 24 * time.Hour
	// defaultSecondAfterHours is when the second follow-up goes by default: 3 days.
	defaultSecondAfterHours = 72
)

// FollowUpSettings are a member's follow-up texts.
type FollowUpSettings struct {
	// Configured: the first follow-up has text, so sends can ask for follow-ups.
	Configured       bool   `json:"configured"`
	FirstHTML        string `json:"first_html"`
	SecondHTML       string `json:"second_html"`
	SecondAfterHours int    `json:"second_after_hours"`
	SkipWeekends     bool   `json:"skip_weekends"`
}

// FollowUp is one of the caller's follow-ups (Settings → Mail follow-ups).
type FollowUp struct {
	ID        uuid.UUID  `json:"id"`
	AccountID uuid.UUID  `json:"account_id"`
	ThreadID  uuid.UUID  `json:"thread_id"`
	Subject   string     `json:"subject"`
	To        []Address  `json:"to"`
	Step      int        `json:"step"`
	DueAt     time.Time  `json:"due_at"`
	Status    string     `json:"status" enum:"scheduled,sending,sent,replied,stopped,cancelled,failed"`
	Reason    string     `json:"reason"`
	EndedAt   *time.Time `json:"ended_at"`
}

// ThreadFollowUp is the conversation's next follow-up, whoever scheduled it.
type ThreadFollowUp struct {
	ID    uuid.UUID       `json:"id"`
	Step  int             `json:"step"`
	DueAt time.Time       `json:"due_at"`
	By    *domain.UserRef `json:"by"`
	Mine  bool            `json:"mine"`
	// BodyHTML is the text it sends (sanitized when the member saved it), so the conversation can show it.
	BodyHTML string `json:"body_html"`
}

// followUpPlan is a follow-up a send asks for, with the texts copied from the settings.
type followUpPlan struct {
	UserID         uuid.UUID
	Step           int
	Hours          int
	BodyHTML       string
	NextHTML       string
	NextAfterHours int
	SkipWeekends   bool
	TimeZone       string
}

// afterSend is what a send asks of the stored message's conversation, in the transaction
// that stores it: a snooze (Send and snooze) and a follow-up.
type afterSend struct {
	SnoozeUntil time.Time
	FollowUp    *followUpPlan
}

// blankHTML reports HTML with no text and no image.
func blankHTML(v string) bool {
	return strings.TrimSpace(email.HTMLToText(v)) == "" && !strings.Contains(strings.ToLower(v), "<img")
}

// cleanFollowUpText sanitizes a follow-up text with the signature allowlist; blank is "".
func cleanFollowUpText(v string) (string, error) {
	if len(v) > maxFollowUpHTML {
		return "", httpx.Validation("A follow-up text is too long.")
	}
	v = email.SanitizeSettingsHTML(v)
	if blankHTML(v) {
		return "", nil
	}
	return v, nil
}

// followUpLocation is a time zone by IANA name, UTC when unknown.
func followUpLocation(name string) *time.Location {
	if name == "" || name == "Local" {
		return time.UTC
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC
	}
	return loc
}

// followUpDue is when a follow-up hours after from is due. With skipWeekends, one that
// would go on a Saturday or Sunday in tz goes on Monday at the same time of day.
func followUpDue(from time.Time, hours int, tz string, skipWeekends bool) time.Time {
	due := from.Add(time.Duration(hours) * time.Hour)
	if !skipWeekends {
		return due.UTC()
	}
	local := due.In(followUpLocation(tz))
	switch local.Weekday() {
	case time.Saturday:
		local = local.AddDate(0, 0, 2)
	case time.Sunday:
		local = local.AddDate(0, 0, 1)
	}
	return local.UTC()
}

// loadFollowUpSettings reads a member's follow-up texts, the defaults when never saved.
func loadFollowUpSettings(ctx context.Context, q db.Querier, wid, user uuid.UUID) (FollowUpSettings, error) {
	out := FollowUpSettings{SecondAfterHours: defaultSecondAfterHours, SkipWeekends: true}
	err := q.QueryRow(ctx, `SELECT first_html, second_html, second_after_hours, skip_weekends FROM collab_follow_up_prefs
		WHERE workspace_id = $1 AND user_id = $2`, wid, user).Scan(&out.FirstHTML, &out.SecondHTML, &out.SecondAfterHours, &out.SkipWeekends)
	if err != nil && !db.IsNotFound(err) {
		return out, err
	}
	out.Configured = out.FirstHTML != ""
	return out, nil
}

// followUpFor is the follow-up a send asks for (hours 0: none), checked before the provider
// is contacted.
func (s *service) followUpFor(ctx context.Context, p *auth.Principal, hours int, tz string) (*followUpPlan, error) {
	if hours == 0 {
		return nil, nil
	}
	if hours < 1 || hours > maxFollowUpHours {
		return nil, httpx.Validation("Choose a follow-up within 30 days.")
	}
	st, err := loadFollowUpSettings(ctx, s.d.DB.Pool, p.WorkspaceID, p.UserID)
	if err != nil {
		return nil, httpx.Wrap(err)
	}
	if !st.Configured {
		return nil, httpx.E(422, "follow_up_not_set_up", "Write your follow-up text in Settings → Mail follow-ups first.")
	}
	if followUpLocation(tz) == time.UTC {
		tz = "UTC"
	}
	return &followUpPlan{UserID: p.UserID, Step: 1, Hours: hours, BodyHTML: st.FirstHTML, NextHTML: st.SecondHTML,
		NextAfterHours: st.SecondAfterHours, SkipWeekends: st.SkipWeekends, TimeZone: tz}, nil
}

// afterSend applies what a send asks of the stored message's conversation, in tx.
func (p *pass) afterSend(ctx context.Context, tx pgx.Tx, messageID uuid.UUID, after afterSend) error {
	if err := p.snoozeAfterSend(ctx, tx, messageID, after.SnoozeUntil); err != nil {
		return err
	}
	return scheduleFollowUp(ctx, tx, p.a.WorkspaceID, messageID, after.FollowUp, time.Now())
}

// scheduleFollowUp schedules a follow-up of the stored message messageID, in tx.
func scheduleFollowUp(ctx context.Context, tx pgx.Tx, wid, messageID uuid.UUID, plan *followUpPlan, now time.Time) error {
	if plan == nil {
		return nil
	}
	due := followUpDue(now, plan.Hours, plan.TimeZone, plan.SkipWeekends)
	_, err := tx.Exec(ctx, `INSERT INTO collab_follow_ups (id, workspace_id, account_id, thread_id, after_message_id, user_id, step,
			body_html, next_html, next_after_hours, skip_weekends, time_zone, due_at)
		SELECT $1, m.workspace_id, m.account_id, m.thread_id, m.id, $4, $5, $6, $7, $8, $9, $10, $11
		FROM collab_messages m WHERE m.workspace_id = $2 AND m.id = $3`,
		ids.New(), wid, messageID, plan.UserID, plan.Step, plan.BodyHTML, plan.NextHTML, plan.NextAfterHours, plan.SkipWeekends,
		plan.TimeZone, due)
	return err
}

// stopFollowUps ends the conversation's scheduled follow-ups that a newly stored message
// came after, in tx: replied when someone else wrote it, stopped when the account did.
func (p *pass) stopFollowUps(ctx context.Context, tx pgx.Tx, threadID, id uuid.UUID, messageID string, sentAt time.Time, in *newMessage, from string) error {
	var has bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM collab_follow_ups WHERE thread_id = $1 AND status = 'scheduled')`,
		threadID).Scan(&has); err != nil || !has {
		return err
	}
	status := FollowUpReplied
	if p.ownMessage(ctx, tx, in, from) {
		status = FollowUpStopped
	}
	_, err := tx.Exec(ctx, `UPDATE collab_follow_ups f SET status = $5, ended_at = now(), updated_at = now()
		FROM collab_messages fm
		WHERE f.workspace_id = $1 AND f.thread_id = $2 AND f.status = 'scheduled' AND fm.id = f.after_message_id
			AND fm.id <> $3 AND ($4 = '' OR fm.message_id <> $4) AND $6 > fm.sent_at`,
		p.a.WorkspaceID, threadID, id, messageID, status, sentAt)
	return err
}

// ownMessage reports a new message the account wrote: sent from opendesk, filed in Sent, or
// from one of its addresses.
func (p *pass) ownMessage(ctx context.Context, q db.Querier, in *newMessage, from string) bool {
	if in.SentBy != nil {
		return true
	}
	if sent := p.roleFolder(RoleSent); sent != nil {
		for _, f := range in.State.FolderIDs {
			if f == sent.ID {
				return true
			}
		}
	}
	if strings.EqualFold(from, p.a.Email) {
		return true
	}
	idents, err := accountIdentities(ctx, q, p.a)
	if err != nil {
		return false
	}
	for _, x := range idents {
		if strings.EqualFold(x.Email, from) {
			return true
		}
	}
	return false
}

// followUpDueArgs is the periodic job that hands due follow-ups to collab.send_follow_up.
type followUpDueArgs struct{}

func (followUpDueArgs) Kind() string { return "collab.follow_ups_due" }

type followUpDueWorker struct {
	river.WorkerDefaults[followUpDueArgs]
	s *service
}

func (w *followUpDueWorker) Work(ctx context.Context, _ *river.Job[followUpDueArgs]) error {
	return w.s.queueDueFollowUps(ctx)
}

// followUpSendArgs sends one follow-up.
type followUpSendArgs struct {
	WorkspaceID uuid.UUID `json:"workspace_id"`
	FollowUpID  uuid.UUID `json:"follow_up_id"`
}

func (followUpSendArgs) Kind() string { return "collab.send_follow_up" }

type followUpSendWorker struct {
	river.WorkerDefaults[followUpSendArgs]
	s *service
}

func (w *followUpSendWorker) Timeout(*river.Job[followUpSendArgs]) time.Duration {
	return sessionTimeout + time.Minute
}

func (w *followUpSendWorker) Work(ctx context.Context, job *river.Job[followUpSendArgs]) error {
	return w.s.sendFollowUp(ctx, job.Args.WorkspaceID, job.Args.FollowUpID, job.Attempt >= job.MaxAttempts)
}

// queueDueFollowUps marks due follow-ups sending and queues a send of each.
func (s *service) queueDueFollowUps(ctx context.Context) error {
	for {
		n := 0
		err := s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `WITH due AS (
					SELECT id FROM collab_follow_ups WHERE status = 'scheduled' AND due_at <= now()
					ORDER BY due_at LIMIT $1 FOR UPDATE SKIP LOCKED)
				UPDATE collab_follow_ups f SET status = 'sending', updated_at = now()
				FROM due WHERE f.id = due.id RETURNING f.workspace_id, f.id`, followUpDueBatch)
			if err != nil {
				return err
			}
			list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (followUpSendArgs, error) {
				var a followUpSendArgs
				return a, r.Scan(&a.WorkspaceID, &a.FollowUpID)
			})
			if err != nil {
				return err
			}
			n = len(list)
			for _, a := range list {
				if _, err := s.d.Jobs.InsertTx(ctx, tx, a, &river.InsertOpts{Queue: jobs.QueueEmail, MaxAttempts: 6}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil || n < followUpDueBatch {
			return err
		}
	}
}

// followUpRow is a stored follow-up.
type followUpRow struct {
	ID, WorkspaceID, AccountID, ThreadID, AfterMessageID, UserID uuid.UUID
	Step                                                         int
	BodyHTML, NextHTML                                           string
	NextAfterHours                                               int
	SkipWeekends                                                 bool
	TimeZone, Status                                             string
	DueAt                                                        time.Time
}

func loadFollowUp(ctx context.Context, q db.Querier, wid, id uuid.UUID) (*followUpRow, error) {
	var f followUpRow
	err := q.QueryRow(ctx, `SELECT id, workspace_id, account_id, thread_id, after_message_id, user_id, step, body_html, next_html,
		next_after_hours, skip_weekends, time_zone, status, due_at FROM collab_follow_ups WHERE workspace_id = $1 AND id = $2`, wid, id).
		Scan(&f.ID, &f.WorkspaceID, &f.AccountID, &f.ThreadID, &f.AfterMessageID, &f.UserID, &f.Step, &f.BodyHTML, &f.NextHTML,
			&f.NextAfterHours, &f.SkipWeekends, &f.TimeZone, &f.Status, &f.DueAt)
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// followUpFailure is a reason a follow-up cannot go out that trying again does not change.
type followUpFailure struct{ msg string }

func (e *followUpFailure) Error() string { return e.msg }

// sendFollowUp sends a follow-up marked sending, unless the conversation moved on meanwhile.
func (s *service) sendFollowUp(ctx context.Context, wid, id uuid.UUID, lastAttempt bool) error {
	f, err := loadFollowUp(ctx, s.d.DB.Pool, wid, id)
	if db.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if f.Status != FollowUpSending {
		return nil
	}
	if suspended, err := domain.WorkspaceSuspended(ctx, s.d.DB.Pool, wid); err != nil {
		return err
	} else if suspended {
		return s.endFollowUp(ctx, f, FollowUpFailed, "The workspace is suspended.")
	}
	if err := s.pauseIfInactive(ctx, wid); err != nil {
		return err
	}
	err = s.deliverFollowUp(ctx, f)
	if err == nil {
		return nil
	}
	var snooze *river.JobSnoozeError
	if errors.As(err, &snooze) {
		return err
	}
	var ff *followUpFailure
	var pe *providerError
	var ie *imapError
	switch {
	case errors.As(err, &ff):
		return s.endFollowUp(ctx, f, FollowUpFailed, ff.msg)
	case isReconnect(err), errors.As(err, &pe) && pe.permanent, errors.As(err, &ie) && ie.permanent, lastAttempt:
		s.log.Warn("collab follow-up not sent", "workspace_id", wid, "follow_up_id", id, "err", err)
		if ferr := s.endFollowUp(ctx, f, FollowUpFailed, safeError(err)); ferr != nil {
			return ferr
		}
		if lastAttempt {
			return nil
		}
		return river.JobCancel(err)
	}
	return err
}

// endFollowUp ends a follow-up still to go out with a status and reason, and tells everyone
// who sees the conversation.
func (s *service) endFollowUp(ctx context.Context, f *followUpRow, status, reason string) error {
	return s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE collab_follow_ups SET status = $3, reason = $4, ended_at = now(), updated_at = now()
			WHERE workspace_id = $1 AND id = $2 AND status IN ('scheduled', 'sending')`, f.WorkspaceID, f.ID, status, reason)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return s.publishChanged(ctx, tx, f.WorkspaceID, &f.AccountID, []uuid.UUID{f.ThreadID}, false)
	})
}

// deliverFollowUp checks the member may still send it and nobody wrote since, then composes
// it as a reply to the message it follows and sends it through the provider.
func (s *service) deliverFollowUp(ctx context.Context, f *followUpRow) error {
	pool := s.d.DB.Pool
	var role auth.Role
	if err := pool.QueryRow(ctx, `SELECT role FROM members WHERE workspace_id = $1 AND user_id = $2 AND suspended_at IS NULL`, f.WorkspaceID, f.UserID).Scan(&role); err != nil {
		if db.IsNotFound(err) {
			return &followUpFailure{"The person who scheduled it is no longer a member."}
		}
		return err
	}
	p := &auth.Principal{Kind: auth.KindUser, UserID: f.UserID, WorkspaceID: f.WorkspaceID, Role: role}
	if !canAct(p) {
		return &followUpFailure{"The person who scheduled it can no longer send mail."}
	}
	a, err := visibleAccount(ctx, pool, p, f.AccountID)
	if db.IsNotFound(err) {
		return &followUpFailure{"The mail account is no longer theirs to send from."}
	}
	if err != nil {
		return err
	}
	if a.Reconnect {
		return &followUpFailure{"Connect " + a.Email + " again to send from it."}
	}
	thread, err := visibleThread(ctx, pool, p, f.ThreadID)
	if db.IsNotFound(err) {
		return &followUpFailure{"The person who scheduled it no longer sees the conversation."}
	}
	if err != nil {
		return err
	}
	orig, err := scanMessage(pool.QueryRow(ctx, `SELECT `+messageColumns+` FROM collab_messages m WHERE m.workspace_id = $1 AND m.id = $2`,
		f.WorkspaceID, f.AfterMessageID))
	if db.IsNotFound(err) {
		return nil // deleted: the row goes with it
	}
	if err != nil {
		return err
	}
	// A reply that came in just before it was due may not be fetched yet: it waits for a
	// sync that started after it was due.
	if a.LastSyncedAt == nil || a.LastSyncedAt.Before(f.DueAt) {
		if time.Since(f.DueAt) > followUpSyncWait {
			return &followUpFailure{"The account has not synced since it was due, so a reply may be missing."}
		}
		if err := s.queueSync(ctx, pool, a.ID); err != nil {
			return err
		}
		return river.JobSnooze(time.Minute)
	}
	idents, err := accountIdentities(ctx, pool, a)
	if err != nil {
		return err
	}
	if ended, err := s.endIfAnswered(ctx, f, orig, ownAddresses(a, idents)); err != nil || ended {
		return err
	}
	from, ok := usableSender(a, idents, orig.From.Email)
	if !ok {
		return &followUpFailure{orig.From.Email + " can no longer send from this account."}
	}
	filler := s.fillerFor(pool, f.WorkspaceID, f.UserID)
	if from.Name, err = filler.fromName(ctx, a, from.Name); err != nil {
		return err
	}
	sig, err := filler.signature(ctx, identitySignature(a, idents, from.Email), from.Email, from.Name)
	if err != nil {
		return err
	}
	emails := func(list []Address) []string {
		out := make([]string, 0, len(list))
		for _, x := range list {
			out = append(out, x.Email)
		}
		return out
	}
	out, err := s.compose(ctx, p, target{a: a, orig: orig, thread: thread}, composeIn{Mode: ModeReply, To: emails(orig.To), Cc: emails(orig.Cc),
		BodyHTML: followUpBody(f.BodyHTML, sig, orig, followUpLocation(f.TimeZone)), FromEmail: from.Email, NeedRecipients: true})
	if err != nil {
		var he *httpx.Error
		if errors.As(err, &he) && he.Status < 500 {
			return &followUpFailure{he.Detail}
		}
		return err
	}
	// Cancelled while it was being composed: it is not sent.
	if tag, err := pool.Exec(ctx, `UPDATE collab_follow_ups SET updated_at = now() WHERE id = $1 AND status = 'sending'`, f.ID); err != nil {
		return err
	} else if tag.RowsAffected() == 0 {
		return nil
	}
	prov, err := s.provider(ctx, a)
	if err != nil {
		return err
	}
	defer prov.Close()
	sctx, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()
	ref, err := prov.Send(sctx, out.Raw, SendInfo{From: out.From, Recipients: out.Recipients, ThreadRemoteID: thread.RemoteID})
	if err != nil {
		return err
	}
	// It went out: what is left is bookkeeping, which must not send it again.
	ctx = context.WithoutCancel(ctx)
	if _, err := pool.Exec(ctx, `UPDATE collab_follow_ups SET status = 'sent', ended_at = now(), updated_at = now() WHERE id = $1`, f.ID); err != nil {
		s.log.Warn("collab follow-up sent but not recorded", "follow_up_id", f.ID, "err", err)
		return nil
	}
	var next *followUpPlan
	if f.Step < 2 && f.NextHTML != "" {
		next = &followUpPlan{UserID: f.UserID, Step: f.Step + 1, Hours: f.NextAfterHours, BodyHTML: f.NextHTML,
			SkipWeekends: f.SkipWeekends, TimeZone: f.TimeZone}
	}
	mid, err := s.storeSent(ctx, a, out.Raw, ref, f.UserID, &thread.ID, afterSend{FollowUp: next})
	if err != nil {
		s.log.Warn("collab follow-up sent but not stored", "account_id", a.ID, "err", err)
		return nil
	}
	if _, err := pool.Exec(ctx, `UPDATE collab_follow_ups SET sent_message_id = $2 WHERE id = $1`, f.ID, mid); err != nil {
		s.log.Warn("collab follow-up message not linked", "follow_up_id", f.ID, "err", err)
	}
	return nil
}

// endIfAnswered ends a follow-up whose conversation has a message after the one it follows:
// replied, or stopped when the account wrote it.
func (s *service) endIfAnswered(ctx context.Context, f *followUpRow, orig *messageRow, own []string) (bool, error) {
	var mine bool
	err := s.d.DB.Pool.QueryRow(ctx, `SELECT m.sent_by IS NOT NULL OR lower(m.from_addr->>'email') = ANY($5)
		FROM collab_messages m WHERE m.workspace_id = $1 AND m.thread_id = $2 AND m.id <> $3 AND NOT m.draft AND m.sent_at > $4
			AND ($6 = '' OR m.message_id <> $6)
		ORDER BY m.sent_at LIMIT 1`, f.WorkspaceID, f.ThreadID, orig.ID, orig.SentAt, own, orig.MessageID).Scan(&mine)
	if db.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	status := FollowUpReplied
	if mine {
		status = FollowUpStopped
	}
	return true, s.endFollowUp(ctx, f, status, "")
}

// followUpBody is a follow-up's HTML: the text, the signature, then the message it follows
// quoted, so it reads on its own.
func followUpBody(text, sig string, orig *messageRow, loc *time.Location) string {
	body := text
	if strings.TrimSpace(sig) != "" {
		body += `<p></p><div class="od-signature">` + sig + `</div>`
	}
	who := orig.From.Email
	if orig.From.Name != "" {
		who = orig.From.Name + " <" + orig.From.Email + ">"
	}
	header := "On " + orig.SentAt.In(loc).Format("Mon, Jan 2, 2006 at 3:04 PM") + ", " + who + " wrote:"
	return body + `<div class="gmail_quote"><div>` + html.EscapeString(header) + `</div>` +
		`<blockquote class="gmail_quote" style="margin:0 0 0 .8ex;border-left:1px solid #ccc;padding-left:1ex">` + orig.BodyHTML + `</blockquote></div>`
}

// threadFollowUp is the conversation's next follow-up, nil for none.
func threadFollowUp(ctx context.Context, q db.Querier, p *auth.Principal, threadID uuid.UUID) (*ThreadFollowUp, error) {
	var out ThreadFollowUp
	var user uuid.UUID
	err := q.QueryRow(ctx, `SELECT id, step, due_at, user_id, body_html FROM collab_follow_ups
		WHERE workspace_id = $1 AND thread_id = $2 AND status IN ('scheduled', 'sending') ORDER BY due_at, id LIMIT 1`,
		p.WorkspaceID, threadID).Scan(&out.ID, &out.Step, &out.DueAt, &user, &out.BodyHTML)
	if db.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	refs, err := userRefs(ctx, q, []uuid.UUID{user})
	if err != nil {
		return nil, err
	}
	if r, ok := refs[user]; ok {
		out.By = &r
	}
	out.Mine = user == p.UserID
	return &out, nil
}

type followUpSettingsIn struct {
	FirstHTML        string `json:"first_html,omitempty" maxLength:"20000" doc:"Empty: no follow-ups"`
	SecondHTML       string `json:"second_html,omitempty" maxLength:"20000" doc:"Empty: no second follow-up"`
	SecondAfterHours *int   `json:"second_after_hours,omitempty" minimum:"1" maximum:"720" doc:"Left out: unchanged"`
	SkipWeekends     *bool  `json:"skip_weekends,omitempty" doc:"Left out: unchanged"`
}

func (s *service) registerFollowUpRoutes(api huma.API) {
	collabOp(api, huma.Operation{OperationID: "get-collab-follow-up-settings", Method: http.MethodGet, Path: "/v1/collab/follow-up-settings",
		Summary: "Get my follow-up texts"},
		func(ctx context.Context, _ *struct{}) (*struct{ Body FollowUpSettings }, error) {
			p, err := s.require(ctx, auth.RoleAgent)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			st, err := loadFollowUpSettings(ctx, s.d.DB.Pool, p.WorkspaceID, p.UserID)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body FollowUpSettings }{st}, nil
		})

	collabOp(api, huma.Operation{OperationID: "put-collab-follow-up-settings", Method: http.MethodPut, Path: "/v1/collab/follow-up-settings",
		Summary: "Save my follow-up texts"},
		func(ctx context.Context, in *struct{ Body followUpSettingsIn }) (*struct{ Body FollowUpSettings }, error) {
			p, err := s.require(ctx, auth.RoleAgent)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			first, err := cleanFollowUpText(in.Body.FirstHTML)
			if err != nil {
				return nil, err
			}
			second, err := cleanFollowUpText(in.Body.SecondHTML)
			if err != nil {
				return nil, err
			}
			if first == "" && second != "" {
				return nil, httpx.Validation("Write the first follow-up before the second.")
			}
			cur, err := loadFollowUpSettings(ctx, s.d.DB.Pool, p.WorkspaceID, p.UserID)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			hours, skip := cur.SecondAfterHours, cur.SkipWeekends
			if in.Body.SecondAfterHours != nil {
				hours = *in.Body.SecondAfterHours
			}
			if in.Body.SkipWeekends != nil {
				skip = *in.Body.SkipWeekends
			}
			if _, err := s.d.DB.Pool.Exec(ctx, `INSERT INTO collab_follow_up_prefs (workspace_id, user_id, first_html, second_html,
					second_after_hours, skip_weekends) VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (workspace_id, user_id) DO UPDATE SET first_html = $3, second_html = $4, second_after_hours = $5,
					skip_weekends = $6, updated_at = now()`, p.WorkspaceID, p.UserID, first, second, hours, skip); err != nil {
				return nil, httpx.Wrap(err)
			}
			st, err := loadFollowUpSettings(ctx, s.d.DB.Pool, p.WorkspaceID, p.UserID)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body FollowUpSettings }{st}, nil
		})

	collabOp(api, huma.Operation{OperationID: "list-collab-follow-ups", Method: http.MethodGet, Path: "/v1/collab/follow-ups",
		Summary: "List my follow-ups: scheduled first, then recent outcomes"},
		func(ctx context.Context, _ *struct{}) (*struct {
			Body struct {
				FollowUps []FollowUp `json:"follow_ups"`
			}
		}, error) {
			p, err := s.require(ctx, auth.RoleAgent)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			rows, err := s.d.DB.Pool.Query(ctx, `SELECT f.id, f.account_id, f.thread_id, t.subject, m.to_addrs, f.step, f.due_at, f.status,
					f.reason, f.ended_at
				FROM collab_follow_ups f
				JOIN collab_threads t ON t.id = f.thread_id
				JOIN collab_messages m ON m.id = f.after_message_id
				WHERE f.workspace_id = $1 AND f.user_id = $2 AND `+threadVisibleSQL("t", "$2")+`
				ORDER BY (f.status IN ('scheduled', 'sending')) DESC,
					CASE WHEN f.status IN ('scheduled', 'sending') THEN f.due_at END,
					COALESCE(f.ended_at, f.updated_at) DESC, f.id
				LIMIT 100`, p.WorkspaceID, p.UserID)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (FollowUp, error) {
				var x FollowUp
				err := r.Scan(&x.ID, &x.AccountID, &x.ThreadID, &x.Subject, &x.To, &x.Step, &x.DueAt, &x.Status, &x.Reason, &x.EndedAt)
				if x.To == nil {
					x.To = []Address{}
				}
				return x, err
			})
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			out := &struct {
				Body struct {
					FollowUps []FollowUp `json:"follow_ups"`
				}
			}{}
			out.Body.FollowUps = list
			if out.Body.FollowUps == nil {
				out.Body.FollowUps = []FollowUp{}
			}
			return out, nil
		})

	collabOp(api, huma.Operation{OperationID: "cancel-collab-follow-up", Method: http.MethodDelete, Path: "/v1/collab/follow-ups/{id}",
		Summary: "Cancel a follow-up that has not gone out", DefaultStatus: http.StatusNoContent},
		func(ctx context.Context, in *struct {
			ID string `path:"id"`
		}) (*struct{}, error) {
			p, err := s.require(ctx, auth.RoleAgent)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			id, err := parseID(in.ID, "Follow-up")
			if err != nil {
				return nil, err
			}
			f, err := loadFollowUp(ctx, s.d.DB.Pool, p.WorkspaceID, id)
			if err != nil {
				return nil, notFound(err, "Follow-up")
			}
			// Whoever can answer the conversation can stop its follow-up, as answering would.
			if _, err := visibleThread(ctx, s.d.DB.Pool, p, f.ThreadID); err != nil {
				return nil, notFound(err, "Follow-up")
			}
			if f.Status != FollowUpScheduled && f.Status != FollowUpSending {
				return nil, httpx.E(409, "follow_up_ended", "This follow-up has already gone out or ended.")
			}
			if err := s.endFollowUp(ctx, f, FollowUpCancelled, ""); err != nil {
				return nil, httpx.Wrap(err)
			}
			return nil, nil
		})
}
