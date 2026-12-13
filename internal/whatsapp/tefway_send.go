package whatsapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/helpdesk/hd"
)

// sendTefway delivers one text reply through a Tefway WhatsApp session. The message's own id
// goes out as the provider message id and is written, with the in-flight mark, before the
// call: a receipt then finds the message even when the answer is lost. An accepted answer
// ends the message as sent; a refusal fails it; a failure that proves nothing was sent goes
// back to River; anything else is unconfirmed and never sent again on its own.
func (s *Service) sendTefway(ctx context.Context, c connection, out outboundMessage, waID string, lastTry bool) error {
	wid := c.WorkspaceID
	if whatsappTemplateFromMeta(out.DeliveryMeta) != nil {
		return s.failMessage(ctx, wid, out.ID, "Templates are not available on a QR-paired WhatsApp connection.")
	}
	if out.Attachments > 1 {
		return s.failMessage(ctx, wid, out.ID, "WhatsApp takes one file per message. Send the files one at a time.")
	}
	body := out.BodyText
	if body == "" {
		body = hd.HTMLToText(out.BodyHTML)
	}
	if out.Attachments == 1 {
		return s.sendTefwayMedia(ctx, c, out, body, waID, lastTry)
	}
	if len([]rune(body)) > maxTextRunes {
		return s.failMessage(ctx, wid, out.ID, "This message is longer than WhatsApp's limit of 4096 characters.")
	}
	creds, err := s.openTefwayCredentials(c)
	if err != nil {
		return s.failMessage(ctx, wid, out.ID, "This WhatsApp connection's credentials could not be read.")
	}
	cl := s.tefwayClientFor(c.instance())
	if cl == nil {
		// The provider is not configured on this instance: nothing was sent, try again later.
		if lastTry {
			return s.failMessage(ctx, wid, out.ID, "The WhatsApp provider is not available on this instance.")
		}
		return &ProviderError{Kind: ProviderUnavailable, Msg: "provider not configured"}
	}
	if err := s.beginSend(ctx, wid, out.ID); err != nil {
		return err
	}
	id := tefwayClientID(out.ID)
	got, err := cl.SendText(ctx, creds.SessionToken, waID, body, id)
	if err != nil {
		return s.sendFailed(ctx, wid, out.ID, err, lastTry)
	}
	return s.markTefwaySent(ctx, wid, out.ID, got)
}

// markTefwaySent ends an accepted send: the message is sent under the provider's message id.
func (s *Service) markTefwaySent(ctx context.Context, wid, id uuid.UUID, providerID string) error {
	raw, _ := json.Marshal(map[string]any{"provider_status": "sent", "provider_sent_at": time.Now().UTC().Format(time.RFC3339)})
	return s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE messages SET delivery_status = 'sent', provider_message_id = $3,
				delivery_error = '', delivery_meta = (delivery_meta - 'provider_inflight_at') || $4::jsonb
			WHERE workspace_id = $1 AND id = $2`, wid, id, providerID, raw); err != nil {
			return err
		}
		return domain.PublishMessageUpdated(ctx, tx, wid, id)
	})
}

// sendTefwayMedia delivers one reply with its one file: the file is streamed from storage to the
// provider as a data URL under the message's own id. It follows the text send's outcome contract:
// a refusal fails the message, a failure that proves nothing was sent goes back to River, anything
// else is unconfirmed and only an agent's explicit resend sends it again.
func (s *Service) sendTefwayMedia(ctx context.Context, c connection, out outboundMessage, caption, waID string, lastTry bool) error {
	wid := c.WorkspaceID
	var filename, contentType, storageKey string
	var sizeBytes int64
	err := s.d.DB.Pool.QueryRow(ctx, `SELECT filename, content_type, size_bytes, storage_key FROM attachments
		WHERE workspace_id = $1 AND message_id = $2 ORDER BY created_at LIMIT 1`, wid, out.ID).Scan(&filename, &contentType, &sizeBytes, &storageKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.failMessage(ctx, wid, out.ID, "This WhatsApp reply has no file to send.")
	}
	if err != nil {
		return err
	}
	kind := mediaKind(contentType)
	if limit := mediaSizeLimitTefway(kind); sizeBytes > limit {
		return s.failMessage(ctx, wid, out.ID, fmt.Sprintf("This file is larger than the limit for %s messages (%d MB).", kind, limit>>20))
	}
	caption = strings.TrimSpace(truncate(caption, maxCaptionRunes))
	if kind == "audio" && caption != "" {
		return s.failMessage(ctx, wid, out.ID, "WhatsApp shows no text with an audio message. Send the text as its own message.")
	}
	creds, err := s.openTefwayCredentials(c)
	if err != nil {
		return s.failMessage(ctx, wid, out.ID, "This WhatsApp connection's credentials could not be read.")
	}
	cl := s.tefwayClientFor(c.instance())
	if cl == nil {
		if lastTry {
			return s.failMessage(ctx, wid, out.ID, "The WhatsApp provider is not available on this instance.")
		}
		return &ProviderError{Kind: ProviderUnavailable, Msg: "provider not configured"}
	}
	body, err := s.d.Storage.Get(ctx, storageKey)
	if err != nil {
		return s.failMessage(ctx, wid, out.ID, "This reply's file could not be read.")
	}
	defer body.Close()
	if err := s.beginSend(ctx, wid, out.ID); err != nil {
		return err
	}
	got, err := cl.SendMedia(ctx, creds.SessionToken, waID, kind, contentType, filename, caption, tefwayClientID(out.ID), io.LimitReader(body, sizeBytes))
	if err != nil {
		return s.sendFailed(ctx, wid, out.ID, err, lastTry)
	}
	return s.markTefwaySent(ctx, wid, out.ID, got)
}
