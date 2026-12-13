package whatsapp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/displayname"
	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/httpx"
)

// A Tefway customer is a phone number or a WhatsApp @lid identity. A LID writes as a contact
// of its own (no phone is derived from it); when WhatsApp supplies the phone with a message
// (SenderAlt), that is provider evidence and links the LID to the phone: later messages
// resolve to the phone's contact, the LID's tickets move to the phone's conversation and its
// provisional contact folds into the phone's. Two phones for one LID are a conflict: nothing
// is merged and the LID keeps writing as itself. Names never link anything.

const identityLinked, identityConflict = "linked", "conflict"

// resolvedIdentity is the conversation key and contact a message applies to.
type resolvedIdentity struct {
	WaID    string
	Contact domain.PhoneContact
}

func isLID(from string) bool { return strings.HasSuffix(from, "@lid") }

// resolveIdentity returns where a message from m.From belongs. A phone sender is the usual
// phone contact. A LID sender is serialized per LID so concurrent messages create one
// provisional contact and one link.
func resolveIdentity(ctx context.Context, log *slog.Logger, tx pgx.Tx, c connection, m ParsedMessage) (resolvedIdentity, error) {
	if !isLID(m.From) || c.provider() != ProviderTefway {
		pc, err := domain.ContactByPhone(ctx, tx, c.WorkspaceID, m.From, m.ContactName)
		return resolvedIdentity{WaID: m.From, Contact: pc}, err
	}
	ref, lid := c.PhoneNumberID, m.From
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "wa-lid:"+c.WorkspaceID.String()+":"+ref+":"+lid); err != nil {
		return resolvedIdentity{}, err
	}
	phone, state, err := linkedPhone(ctx, tx, c.WorkspaceID, ref, lid)
	if err != nil {
		return resolvedIdentity{}, err
	}
	if m.FromAlt != "" && strings.Trim(m.FromAlt, "0123456789") == "" {
		switch {
		case state == "":
			if err := adoptLink(ctx, log, tx, c, lid, m.FromAlt, m.ContactName); err != nil {
				return resolvedIdentity{}, err
			}
			phone, state, err = linkedPhone(ctx, tx, c.WorkspaceID, ref, lid)
			if err != nil {
				return resolvedIdentity{}, err
			}
		case phone != m.FromAlt && state == identityLinked:
			if _, err := tx.Exec(ctx, `UPDATE whatsapp_identity_links SET state = 'conflict', conflict_phone = $4, updated_at = now()
				WHERE workspace_id = $1 AND phone_number_id = $2 AND lid = $3`, c.WorkspaceID, ref, lid, m.FromAlt); err != nil {
				return resolvedIdentity{}, err
			}
			state = identityConflict
		}
	}
	if state == identityLinked {
		pc, err := domain.ContactByPhone(ctx, tx, c.WorkspaceID, phone, m.ContactName)
		return resolvedIdentity{WaID: phone, Contact: pc}, err
	}
	// Unresolved (or conflicting): the LID is its own customer.
	var contactID uuid.UUID
	err = tx.QueryRow(ctx, `SELECT contact_id FROM whatsapp_contacts WHERE workspace_id = $1 AND phone_number_id = $2 AND wa_id = $3`,
		c.WorkspaceID, ref, lid).Scan(&contactID)
	if errors.Is(err, pgx.ErrNoRows) {
		contactID, err = domain.ContactWithoutPhone(ctx, tx, c.WorkspaceID, m.ContactName)
	}
	if err != nil {
		return resolvedIdentity{}, err
	}
	var blocked bool
	if err := tx.QueryRow(ctx, `SELECT blocked FROM contacts WHERE workspace_id = $1 AND id = $2`, c.WorkspaceID, contactID).Scan(&blocked); err != nil {
		return resolvedIdentity{}, err
	}
	return resolvedIdentity{WaID: lid, Contact: domain.PhoneContact{ID: contactID, Blocked: blocked}}, nil
}

// linkedPhone is the link a LID has in this session: its phone and state, "" state for none.
func linkedPhone(ctx context.Context, tx pgx.Tx, wid uuid.UUID, ref, lid string) (phone, state string, err error) {
	err = tx.QueryRow(ctx, `SELECT phone, state FROM whatsapp_identity_links WHERE workspace_id = $1 AND phone_number_id = $2 AND lid = $3`,
		wid, ref, lid).Scan(&phone, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	return phone, state, err
}

// adoptLink records the link and moves what the LID already has onto the phone: its tickets'
// conversation key and its provisional contact, folded into the phone's contact. A fold the
// contacts refuse (blocked against not blocked, two external ids) leaves both contacts alone
// and the LID unlinked, so nothing is merged against the product's own rules.
func adoptLink(ctx context.Context, log *slog.Logger, tx pgx.Tx, c connection, lid, phone, name string) error {
	ref := c.PhoneNumberID
	var prov uuid.UUID
	hasProv := true
	if err := tx.QueryRow(ctx, `SELECT contact_id FROM whatsapp_contacts WHERE workspace_id = $1 AND phone_number_id = $2 AND wa_id = $3`,
		c.WorkspaceID, ref, lid).Scan(&prov); errors.Is(err, pgx.ErrNoRows) {
		hasProv = false
	} else if err != nil {
		return err
	}
	sp, err := tx.Begin(ctx) // savepoint: a refused fold must leave nothing behind
	if err != nil {
		return err
	}
	fail := func(err error) error { _ = sp.Rollback(ctx); return err }
	dst, err := domain.ContactByPhone(ctx, sp, c.WorkspaceID, phone, name)
	if err != nil {
		return fail(err)
	}
	if hasProv && prov != dst.ID {
		if _, err := domain.MergeContacts(ctx, sp, c.WorkspaceID, prov, dst.ID); err != nil {
			_ = sp.Rollback(ctx)
			// Only the contacts' own rules (409/422) leave the LID unlinked and its own customer; anything else,
			// a lock or a lost row included, is returned so the delivery is tried again, never skipped.
			var he *httpx.Error
			if errors.As(err, &he) && (he.Status == http.StatusConflict || he.Status == http.StatusUnprocessableEntity) {
				log.Warn("whatsapp identity link refused by the contacts' rules", "connection_id", c.ID, "code", he.Code)
				return nil
			}
			return err
		}
	}
	if _, err := sp.Exec(ctx, `UPDATE whatsapp_tickets SET wa_id = $4 WHERE workspace_id = $1 AND phone_number_id = $2 AND wa_id = $3`,
		c.WorkspaceID, ref, lid, phone); err != nil {
		return fail(err)
	}
	if _, err := sp.Exec(ctx, `INSERT INTO whatsapp_identity_links (workspace_id, phone_number_id, lid, phone) VALUES ($1,$2,$3,$4)
		ON CONFLICT DO NOTHING`, c.WorkspaceID, ref, lid, phone); err != nil {
		return fail(err)
	}
	return sp.Commit(ctx)
}

// resolveGroup returns the conversation of a group: its JID is the wa_id and a contact of its
// own stands for it. A participant never becomes a contact, so a group is never merged into a
// person's conversation and no name is ever matched.
func resolveGroup(ctx context.Context, tx pgx.Tx, c connection, m ParsedMessage, name string) (resolvedIdentity, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "wa-group:"+c.WorkspaceID.String()+":"+c.PhoneNumberID+":"+m.From); err != nil {
		return resolvedIdentity{}, err
	}
	var contactID uuid.UUID
	err := tx.QueryRow(ctx, `SELECT contact_id FROM whatsapp_contacts WHERE workspace_id = $1 AND phone_number_id = $2 AND wa_id = $3`,
		c.WorkspaceID, c.PhoneNumberID, m.From).Scan(&contactID)
	if errors.Is(err, pgx.ErrNoRows) {
		if name == "" {
			name = "WhatsApp group"
		}
		contactID, err = domain.ContactWithoutPhone(ctx, tx, c.WorkspaceID, name)
	}
	if err != nil {
		return resolvedIdentity{}, err
	}
	var blocked bool
	if err := tx.QueryRow(ctx, `SELECT blocked FROM contacts WHERE workspace_id = $1 AND id = $2`, c.WorkspaceID, contactID).Scan(&blocked); err != nil {
		return resolvedIdentity{}, err
	}
	return resolvedIdentity{WaID: m.From, Contact: domain.PhoneContact{ID: contactID, Blocked: blocked}}, nil
}

// groupLabel is the subject to name a new group's contact with, read from the provider before
// the transaction and only when the group has no contact yet; "" when it is known or unreadable.
func (s *Service) groupLabel(ctx context.Context, c connection, jid string) string {
	var known bool
	if err := s.d.DB.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM whatsapp_contacts WHERE workspace_id = $1 AND phone_number_id = $2 AND wa_id = $3)`,
		c.WorkspaceID, c.PhoneNumberID, jid).Scan(&known); err != nil || known {
		return ""
	}
	cl := s.tefwayClientFor(c.instance())
	creds, err := s.openTefwayCredentials(c)
	if cl == nil || err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return cl.GroupName(ctx, creds.SessionToken, jid)
}

// groupMeta is delivery_meta.group of a group message: the participant as a phone when WhatsApp
// supplied or this session already linked it, else the LID as itself, and the name they wrote
// under, for display only.
func groupMeta(ctx context.Context, tx pgx.Tx, c connection, m ParsedMessage) map[string]any {
	g := map[string]any{"jid": m.From}
	p := m.Group.Participant
	if isLID(p) {
		g["participant_lid"] = p
		if m.Group.ParticipantAlt != "" && strings.Trim(m.Group.ParticipantAlt, "0123456789") == "" {
			p = m.Group.ParticipantAlt
		} else if phone, state, err := linkedPhone(ctx, tx, c.WorkspaceID, c.PhoneNumberID, p); err == nil && state == identityLinked {
			p = phone
		}
	}
	g["participant"] = p
	if n := displayname.Clean(m.Group.Name, displayname.Person); n != "" {
		g["name"] = n
	}
	return g
}

// replyTarget is the message a reply answers, when it is in the same ticket: its id, direction
// and the start of its text. Another ticket's message is never shown.
func replyTarget(ctx context.Context, tx pgx.Tx, c connection, ticketID uuid.UUID, providerID string) map[string]any {
	if providerID == "" {
		return nil
	}
	var id uuid.UUID
	var dir, text string
	if err := tx.QueryRow(ctx, `SELECT id, direction, left(body_text, 160) FROM messages WHERE workspace_id = $1 AND ticket_id = $2 AND provider_message_id = $3`,
		c.WorkspaceID, ticketID, providerID).Scan(&id, &dir, &text); err != nil {
		return nil
	}
	return map[string]any{"message_id": id, "direction": dir, "excerpt": text}
}
