package whatsapp

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/helpdesk/hd"
)

// tefwayClient is the instance's approved provider client, nil when the provider is off.
func (s *Service) tefwayClient() *TefwayClient {
	s.tefwayOnce.Do(func() {
		if s.d.Cfg.TefwayWhatsAppURL == "" {
			return
		}
		c, err := NewTefwayClient(s.d.Cfg.TefwayWhatsAppURL, s.d.Cfg.TefwayWhatsAppAdminToken, nil)
		if err != nil {
			s.d.Log.Error("tefway whatsapp provider disabled", "err", err)
			return
		}
		s.tefway = c
	})
	return s.tefway
}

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
	if out.Attachments > 0 {
		return s.failMessage(ctx, wid, out.ID, "Files cannot be sent on this WhatsApp connection yet.")
	}
	body := out.BodyText
	if body == "" {
		body = hd.HTMLToText(out.BodyHTML)
	}
	if len([]rune(body)) > maxTextRunes {
		return s.failMessage(ctx, wid, out.ID, "This message is longer than WhatsApp's limit of 4096 characters.")
	}
	creds, err := s.openTefwayCredentials(c)
	if err != nil {
		return s.failMessage(ctx, wid, out.ID, "This WhatsApp connection's credentials could not be read.")
	}
	cl := s.tefwayClient()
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
	raw, _ := json.Marshal(map[string]any{"provider_status": "sent", "provider_sent_at": time.Now().UTC().Format(time.RFC3339)})
	return s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE messages SET delivery_status = 'sent', provider_message_id = $3,
				delivery_error = '', delivery_meta = (delivery_meta - 'provider_inflight_at') || $4::jsonb
			WHERE workspace_id = $1 AND id = $2`, wid, out.ID, got, raw); err != nil {
			return err
		}
		return domain.PublishMessageUpdated(ctx, tx, wid, out.ID)
	})
}
