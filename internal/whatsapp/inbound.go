package whatsapp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/helpdesk/hd"
	"github.com/useopendesk/opendesk/internal/helpdesk/routing"
	"github.com/useopendesk/opendesk/internal/jobs"
	"github.com/useopendesk/opendesk/internal/products"
	"github.com/useopendesk/opendesk/internal/whatsapp/thread"
)

// inboundWorker applies one verified Meta delivery: the messages in it become ticket
// messages, the statuses in it update what we sent.
type inboundWorker struct {
	river.WorkerDefaults[jobs.WhatsAppInboundArgs]
	s *Service
}

func (w *inboundWorker) Work(ctx context.Context, job *river.Job[jobs.WhatsAppInboundArgs]) error {
	status, reason, err := w.apply(ctx, job.Args)
	if err != nil {
		var snooze *river.JobSnoozeError
		if job.JobRow != nil && job.Attempt >= job.MaxAttempts && !errors.As(err, &snooze) {
			// Out of attempts: the delivery stays stored as failed, visible to the team and
			// queued again by an admin once the cause is fixed.
			w.s.d.Log.Error("whatsapp delivery failed after every attempt", "event_id", job.Args.EventID, "err", err)
			if serr := settleEvent(context.WithoutCancel(ctx), w.s.d.DB.Pool, job.Args.WorkspaceID, job.Args.EventID, eventFailed, safeEventReason(err)); serr != nil {
				w.s.d.Log.Error("whatsapp delivery not marked failed", "event_id", job.Args.EventID, "err", serr)
			}
		}
		return err
	}
	if status != "" {
		return settleEvent(ctx, w.s.d.DB.Pool, job.Args.WorkspaceID, job.Args.EventID, status, reason)
	}
	return nil
}

// apply applies the delivery and says how it ended: applied or dropped, with the reason for a
// drop. An empty status means the delivery is gone and there is nothing to record.
func (w *inboundWorker) apply(ctx context.Context, args jobs.WhatsAppInboundArgs) (status, reason string, err error) {
	s := w.s
	connID, payload, err := loadInboundEvent(ctx, s.d.DB.Pool, args.WorkspaceID, args.EventID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Its connection was removed, or an applied delivery was pruned.
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	c, err := loadConnection(ctx, s.d.DB.Pool, args.WorkspaceID, connID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	// A suspended workspace's deliveries are acknowledged and dropped, as the phone engine
	// does: nothing changes tickets and nothing is sent while the workspace is suspended.
	if suspended, err := domain.WorkspaceSuspended(ctx, s.d.DB.Pool, c.WorkspaceID); err != nil {
		return "", "", err
	} else if suspended {
		s.d.Log.Info("whatsapp delivery dropped: workspace suspended", "connection_id", c.ID)
		return eventDropped, "workspace suspended", nil
	}
	// While Tickets is off the delivery stays stored and pending; the job snoozes until it
	// is on again (products.Reactivate wakes it), as the phone engine's events do.
	if err := products.Hold(ctx, s.d.DB.Pool, c.WorkspaceID); err != nil {
		return "", "", products.SnoozeHeld(err)
	}
	payloadData, err := ParsePayload(payload)
	if err != nil {
		// Verified but not understood: acknowledged so Meta keeps the webhook on.
		s.d.Log.Warn("whatsapp delivery not understood", "connection_id", c.ID, "err", err)
		return eventDropped, "payload not understood", nil
	}
	var errs []error
	for _, m := range payloadData.ExtractMessages() {
		if err := w.ingest(ctx, c, m); err != nil {
			s.d.Log.Error("whatsapp message not applied", "connection_id", c.ID, "wa_message_id", m.ID, "err", err)
			errs = append(errs, err)
		}
	}
	for _, st := range payloadData.ExtractStatuses() {
		if err := w.applyStatus(ctx, c, st); err != nil {
			s.d.Log.Error("whatsapp status not applied", "connection_id", c.ID, "wa_message_id", st.MessageID, "err", err)
			errs = append(errs, err)
		}
	}
	for _, ts := range payloadData.ExtractTemplateStatuses() {
		if err := w.s.applyTemplateStatus(ctx, c, ts); err != nil {
			s.d.Log.Error("whatsapp template status not applied", "connection_id", c.ID, "template", ts.MessageTemplateName, "err", err)
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return "", "", err
	}
	return eventApplied, "", nil
}

// ingest applies one inbound WhatsApp message: the contact, the 24-hour window, the ticket
// (reusing an open one), and the message itself. All of it is one transaction with the
// ticket's and message's events.
func (w *inboundWorker) ingest(ctx context.Context, c connection, m ParsedMessage) error {
	s := w.s
	if m.ID == "" || m.From == "" {
		return nil
	}
	// Kinds that carry nothing to answer, or that would open a ticket on their own.
	switch m.Type {
	case "reaction", "ephemeral", "request_welcome", "system":
		return nil
	}
	// Meta posts every number of an app to one callback; the payload's number decides the
	// connection. A mismatch means the URL named another number of the same app.
	if m.PhoneNumberID != "" && m.PhoneNumberID != c.PhoneNumberID {
		other, err := loadConnectionByPhoneNumber(ctx, s.d.DB.Pool, c.WorkspaceID, m.PhoneNumberID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		c = other
	}
	at := m.Timestamp
	if at.IsZero() {
		at = time.Now().UTC()
	}
	text := strings.TrimSpace(m.Text)
	if text == "" {
		text = strings.TrimSpace(m.Caption)
	}
	if text == "" {
		text = placeholderFor(m.Type)
	}
	text = truncate(text, 10000)
	// Meta's retry of a message already applied: the window was advanced with it.
	var exists bool
	if err := s.d.DB.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM messages WHERE workspace_id = $1 AND provider_message_id = $2)`,
		c.WorkspaceID, m.ID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	subject := truncate(text, 80)
	if subject == "" {
		subject = "WhatsApp message"
	}
	// Media is fetched before the transaction: the download is slow and may fail, and only
	// its stored copy joins the ticket. A file that will never be usable leaves the
	// placeholder text in place; a refusal that may pass is returned for River to retry.
	var media *inboundAttachment
	// A Tefway attachment is pulled after the message is stored (tefway_media.go); only a Meta
	// media id is fetched here.
	attID, tefwayMedia := "", false
	if c.provider() == ProviderTefway {
		attID, tefwayMedia = tefwayAttachmentID(m.MediaID)
	}
	isGroup := c.provider() == ProviderTefway && m.Group != nil && strings.HasSuffix(m.From, "@g.us")
	groupName := ""
	if isGroup {
		groupName = s.groupLabel(ctx, c, m.From)
	}
	if m.MediaID != "" && !tefwayMedia && c.provider() != ProviderTefway {
		var err error
		if media, err = s.prepareInboundMedia(ctx, c, m); err != nil {
			return err
		}
	}
	// A file that came through needs no "[image]" placeholder under it; the attachment is
	// the message. A caption stays as the text.
	bodyText := text
	if media != nil && strings.TrimSpace(m.Text) == "" && strings.TrimSpace(m.Caption) == "" {
		bodyText = ""
	}
	linked := false
	err := s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		var id resolvedIdentity
		var err error
		if isGroup {
			id, err = resolveGroup(ctx, tx, c, m, groupName)
		} else {
			id, err = resolveIdentity(ctx, s.d.Log, tx, c, m)
		}
		if err != nil {
			return err
		}
		pc, waID := id.Contact, id.WaID
		if pc.Blocked {
			return nil
		}
		touchName := m.ContactName
		if isGroup {
			touchName = groupName
		}
		if err := thread.Touch(ctx, tx, c.WorkspaceID, c.PhoneNumberID, waID, pc.ID, touchName, at); err != nil {
			return err
		}
		ticketID, err := thread.OpenTicket(ctx, tx, c.WorkspaceID, c.PhoneNumberID, waID)
		newTicket := false
		if errors.Is(err, pgx.ErrNoRows) {
			newTicket = true
			ticketID, err = createTicketFor(ctx, s, tx, c, pc.ID, waID, subject, text)
		}
		if err != nil {
			return err
		}
		// The attachment row is inserted unattached: AddMessage links the uploads of the
		// message it inserts, and an inbound file has no uploader to match.
		var attIDs []uuid.UUID
		if media != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO attachments (id, workspace_id, filename, content_type, size_bytes, storage_key, inline)
				VALUES ($1,$2,$3,$4,$5,$6,false)`,
				media.ID, c.WorkspaceID, media.Filename, media.ContentType, media.SizeBytes, media.StorageKey); err != nil {
				return err
			}
			attIDs = []uuid.UUID{media.ID}
		}
		msg, err := domain.AddMessage(ctx, tx, s.d.Jobs, domain.NewMessage{
			WorkspaceID:     c.WorkspaceID,
			TicketID:        ticketID,
			Kind:            "reply",
			Direction:       "inbound",
			AuthorType:      "contact",
			AuthorContactID: &pc.ID,
			BodyHTML:        hd.TextToHTML(bodyText),
			BodyText:        bodyText,
			DeliveryStatus:  "none",
			AttachmentIDs:   attIDs,
			// A ticket this message opened runs the new-ticket work (auto-triage, SLA
			// policies, notifications) with the message as its body, like the widget's
			// first message. A message on an open ticket is a customer reply.
			Trigger:   ticketTrigger(newTicket),
			CreatedAt: at,
		})
		if err != nil {
			return err
		}
		meta := map[string]any{}
		if tefwayMedia {
			meta["media"] = tefwayMediaMeta{State: mediaPending, Attachment: attID, Kind: m.Type, Filename: m.Filename}
		}
		if isGroup {
			meta["group"] = groupMeta(ctx, tx, c, m)
		}
		if rt := replyTarget(ctx, tx, c, ticketID, m.ContextID); rt != nil {
			meta["reply_to"] = rt
		}
		rawMeta, _ := json.Marshal(meta)
		_, err = tx.Exec(ctx, `UPDATE messages SET provider_message_id = $3, delivery_meta = delivery_meta || $4::jsonb WHERE workspace_id = $1 AND id = $2`,
			c.WorkspaceID, msg.ID, m.ID, rawMeta)
		if err != nil {
			return err
		}
		if tefwayMedia {
			if _, err := s.d.Jobs.InsertTx(ctx, tx, jobs.WhatsAppMediaArgs{WorkspaceID: c.WorkspaceID, ConnectionID: c.ID, MessageID: msg.ID, AttachmentID: attID},
				&river.InsertOpts{MaxAttempts: jobs.WhatsAppMediaAttempts}); err != nil {
				return err
			}
		}
		linked = true
		return nil
	})
	if db.IsUniqueViolation(err, "messages_ws_provider_msgid_uq") {
		// A parallel run of this delivery applied the message first; its transaction won and
		// this one left nothing behind.
		err = nil
	}
	if media != nil && (err != nil || !linked) {
		// The transaction left no message for the file: nothing references the object.
		_ = s.d.Storage.Delete(context.WithoutCancel(ctx), media.StorageKey)
	}
	return err
}

// createTicketFor opens a WhatsApp ticket for the contact, routing it like any other ticket,
// and records the conversation it carries.
func createTicketFor(ctx context.Context, s *Service, tx pgx.Tx, c connection, contactID uuid.UUID, waID, subject, body string) (uuid.UUID, error) {
	res, err := routing.Resolve(ctx, tx, routing.Input{WorkspaceID: c.WorkspaceID, Channel: domain.ChannelWhatsApp,
		BrandID: c.BrandID, ContactID: &contactID, Subject: subject, Body: body})
	if err != nil {
		// Routing is best effort: a ticket with no team is better than a dropped message.
		s.d.Log.Warn("whatsapp ticket routing failed", "connection_id", c.ID, "err", err)
		res = routing.Result{}
	}
	brandID := c.BrandID
	t, err := domain.CreateTicket(ctx, tx, domain.NewTicket{WorkspaceID: c.WorkspaceID, Subject: subject,
		Channel: domain.ChannelWhatsApp, ContactID: &contactID, BrandID: &brandID, TeamID: res.TeamID,
		Routed: res.Routed, RequiredSkillIDs: res.RequiredSkillIDs})
	if err != nil {
		return uuid.Nil, err
	}
	if err := thread.Link(ctx, tx, c.WorkspaceID, t.ID, c.PhoneNumberID, waID); err != nil {
		return uuid.Nil, err
	}
	if rule := res.RuleID(); rule != nil {
		if err := routing.Count(ctx, tx, *rule); err != nil {
			return uuid.Nil, err
		}
	}
	return t.ID, nil
}

// ticketTrigger is what a message's ticket trigger is: the first message of a ticket this
// delivery opened runs the new-ticket work (auto-triage, SLA policies, notifications) with
// the message as its body; a message on an open ticket keeps its own derived trigger.
func ticketTrigger(newTicket bool) string {
	if newTicket {
		return jobs.TriggerTicketCreated
	}
	return ""
}

// applyStatus applies Meta's delivery report to the message it is about.
func (w *inboundWorker) applyStatus(ctx context.Context, c connection, st ParsedStatus) error {
	s := w.s
	if st.MessageID == "" || st.Status == "" {
		return nil
	}
	at := st.Timestamp
	if at.IsZero() {
		at = time.Now().UTC()
	}
	patch := map[string]any{"provider_status": st.Status, "provider_status_updated_at": at.Format(time.RFC3339)}
	if st.ErrorCode != 0 {
		patch["provider_error_code"] = st.ErrorCode
	}
	if st.UserMsg != "" {
		patch["provider_error"] = st.UserMsg
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	rank := statusRank(st.Status)
	if rank == 0 {
		// A status this channel does not show (Meta adds kinds over time).
		return nil
	}
	status, detail := "sent", ""
	if st.Status == "failed" {
		status, detail = "failed", truncate(st.UserMsg, 500)
	}
	return s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		// Meta's reports may arrive out of order: a status only moves forward, so a late
		// "delivered" never replaces "read".
		var msgID uuid.UUID
		err := tx.QueryRow(ctx, `UPDATE messages SET
				delivery_status = $3,
				delivery_error = CASE WHEN $3 = 'failed' THEN $4 ELSE messages.delivery_error END,
				delivery_meta = messages.delivery_meta || $5::jsonb
			WHERE workspace_id = $1 AND provider_message_id = $2 AND direction = 'outbound'
				AND delivery_status <> 'failed'
				AND (CASE messages.delivery_meta->>'provider_status'
					WHEN 'sent' THEN 1 WHEN 'delivered' THEN 2 WHEN 'read' THEN 3 WHEN 'failed' THEN 4 ELSE 0 END) < $6
			RETURNING id`, c.WorkspaceID, st.MessageID, status, detail, raw, rank).Scan(&msgID)
		if errors.Is(err, pgx.ErrNoRows) {
			// A receipt for a send whose answer was lost: the echoed message id finds it. Only a
			// message with no Meta id and an unknown or unanswered send is matched, so a known
			// message never changes id and a receipt cannot touch another workspace's message.
			ref, perr := uuid.Parse(st.Ref)
			if perr != nil {
				return nil
			}
			late, _ := json.Marshal(map[string]any{"provider_status": st.Status, "provider_status_updated_at": at.Format(time.RFC3339),
				"provider_reconciled_by_receipt": true})
			err = tx.QueryRow(ctx, `UPDATE messages SET provider_message_id = $3, delivery_status = $4,
					delivery_error = CASE WHEN $4 = 'failed' THEN $5 ELSE '' END,
					delivery_meta = (messages.delivery_meta - '`+inflightKey+`') || $6::jsonb
				WHERE workspace_id = $1 AND id = $2 AND direction = 'outbound' AND provider_message_id IS NULL
					AND (messages.delivery_meta->>'provider_status' = 'unknown' OR messages.delivery_meta ? '`+inflightKey+`')
				RETURNING id`, c.WorkspaceID, ref, st.MessageID, status, detail, late).Scan(&msgID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
		}
		if err != nil {
			return err
		}
		return domain.PublishMessageUpdated(ctx, tx, c.WorkspaceID, msgID)
	})
}

// statusRank orders Meta's delivery statuses: sent, then delivered, then read. Failed ranks
// with read, so it replaces sent or delivered but never a message the customer read. 0 is a
// status this channel does not apply.
func statusRank(status string) int {
	switch status {
	case "sent":
		return 1
	case "delivered":
		return 2
	case "read", "failed":
		return 3
	}
	return 0
}

// placeholderFor names a message kind whose payload carries no text the agent can read.
func placeholderFor(kind string) string {
	switch kind {
	case "image":
		return "[image]"
	case "video":
		return "[video]"
	case "audio", "voice":
		return "[audio]"
	case "document":
		return "[document]"
	case "sticker":
		return "[sticker]"
	case "location":
		return "[location]"
	default:
		return "[" + kind + "]"
	}
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// safeEventReason is what a client may read about a failed delivery: Meta's own user message
// when it gave one, otherwise a fixed text. The raw error goes to the log, never to a client.
func safeEventReason(err error) string {
	var me *MetaAPIError
	if errors.As(err, &me) && me.UserMsg != "" {
		return me.UserMsg
	}
	return "The delivery could not be applied. An admin can queue it again."
}
