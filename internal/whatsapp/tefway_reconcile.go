package whatsapp

import (
	"context"
	"encoding/json"
	"time"

	"github.com/riverqueue/river"

	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/jobs"
)

// History reconciliation: the provider keeps a bounded per-chat message history (its
// retention, 500 messages a chat here), so a customer message whose webhook was lost, or
// that arrived while the session was down, can be read back and applied. It recovers only
// what that history holds: no receipts, no media bytes, nothing older than its retention.
const (
	reconcilePageSize    = 100 // the provider's page cap
	reconcileMaxPages    = 5   // per chat: its retention at the page size
	reconcileMaxChats    = 200
	reconcileChatPage    = 100
	reconcileRunDeadline = 3 * time.Minute
)

// reconcileReport counts what one run found.
type reconcileReport struct {
	Chats, Seen, Applied, Skipped, Unsupported, Unlinked int
	Partial                                              bool
}

type reconcileWorker struct {
	river.WorkerDefaults[jobs.WhatsAppReconcileArgs]
	s *Service
}

func (w *reconcileWorker) Work(ctx context.Context, job *river.Job[jobs.WhatsAppReconcileArgs]) error {
	s := w.s
	c, err := loadConnection(ctx, s.d.DB.Pool, job.Args.WorkspaceID, job.Args.ConnectionID)
	if err != nil {
		return nil // the connection is gone
	}
	if c.provider() != ProviderTefway {
		return nil
	}
	if suspended, err := domain.WorkspaceSuspended(ctx, s.d.DB.Pool, c.WorkspaceID); err != nil {
		return err
	} else if suspended {
		return nil
	}
	cl := s.tefwayClient()
	creds, cerr := s.openTefwayCredentials(c)
	if cl == nil || cerr != nil {
		return s.finishReconcile(ctx, c, "failed")
	}
	ctx, cancel := context.WithTimeout(ctx, reconcileRunDeadline)
	defer cancel()
	rep, err := s.reconcile(ctx, c, creds, cl)
	status := "complete"
	switch {
	case err != nil && IsProviderKind(err, ProviderUnavailable):
		// The provider is down: River tries again; the status stays running until it ends.
		if job.Attempt >= job.MaxAttempts {
			_ = s.finishReconcile(context.WithoutCancel(ctx), c, "failed")
		}
		return err
	case err != nil:
		status = "failed"
	case rep.Partial:
		status = "partial"
	}
	s.d.Log.Info("whatsapp history reconciled", "connection_id", c.ID, "status", status, "chats", rep.Chats, "applied", rep.Applied,
		"skipped", rep.Skipped, "unsupported", rep.Unsupported, "unlinked", rep.Unlinked)
	return s.finishReconcile(context.WithoutCancel(ctx), c, status)
}

func (s *Service) finishReconcile(ctx context.Context, c connection, status string) error {
	_, err := s.d.DB.Pool.Exec(ctx, `UPDATE whatsapp_connections SET reconcile_status = $3, reconciled_at = now() WHERE workspace_id = $1 AND id = $2`,
		c.WorkspaceID, c.ID, status)
	return err
}

// reconcile reads every known chat's history newest first and stores the customer messages
// OpenDesk lacks through the same path a webhook takes, with the same dedup identity, so a
// message already delivered live is not stored twice. A page cap or a cursor the provider
// no longer has makes the run partial, never silently complete.
func (s *Service) reconcile(ctx context.Context, c connection, creds TefwayCredentials, cl *TefwayClient) (reconcileReport, error) {
	var rep reconcileReport
	offset := 0
	for rep.Chats < reconcileMaxChats {
		chats, more, next, err := cl.ListChats(ctx, creds.SessionToken, offset, reconcileChatPage)
		if err != nil {
			return rep, err
		}
		for _, ch := range chats {
			if rep.Chats >= reconcileMaxChats {
				rep.Partial = true
				break
			}
			rep.Chats++
			if err := s.reconcileChat(ctx, c, creds, cl, ch.ChatJID, &rep); err != nil {
				return rep, err
			}
		}
		if !more {
			return rep, nil
		}
		offset = next
	}
	rep.Partial = true
	return rep, nil
}

func (s *Service) reconcileChat(ctx context.Context, c connection, creds TefwayCredentials, cl *TefwayClient, chat string, rep *reconcileReport) error {
	chatID, kind := normalizeJID(chat)
	if kind == identityOther {
		rep.Skipped++ // groups and broadcasts: unsupported chat kinds
		return nil
	}
	before := 0
	for page := 0; page < reconcileMaxPages; page++ {
		res, err := cl.ListMessages(ctx, creds.SessionToken, chat, before, reconcilePageSize)
		if IsProviderKind(err, ProviderNotFound) {
			rep.Partial = true // the cursor was pruned by the provider's retention
			return nil
		}
		if err != nil {
			return err
		}
		for _, m := range res.Messages {
			rep.Seen++
			if err := s.reconcileMessage(ctx, c, chat, chatID, m, rep); err != nil {
				return err
			}
		}
		if !res.HasMore || res.Next == 0 {
			return nil
		}
		before = res.Next
	}
	rep.Partial = true // more history than one run reads
	return nil
}

func (s *Service) reconcileMessage(ctx context.Context, c connection, chat, chatID string, m HistoryMessage, rep *reconcileReport) error {
	// Only the customer's messages: the history also holds this session's own sends.
	if sender, _ := normalizeJID(m.SenderJID); sender != chatID || m.MessageID == "" {
		rep.Skipped++
		return nil
	}
	var exists bool
	if err := s.d.DB.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM messages WHERE workspace_id = $1 AND provider_message_id = $2)`,
		c.WorkspaceID, m.MessageID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	ev := map[string]any{"Info": map[string]any{"Chat": chat, "Sender": m.SenderJID, "ID": m.MessageID, "Timestamp": m.Timestamp}}
	switch m.MessageType {
	case "text":
		ev["Message"] = map[string]any{"conversation": m.TextContent}
	case "image":
		ev["Message"] = map[string]any{"imageMessage": map[string]any{"caption": m.TextContent}}
		rep.Unsupported++
	case "video":
		ev["Message"] = map[string]any{"videoMessage": map[string]any{"caption": m.TextContent}}
		rep.Unsupported++
	case "document":
		ev["Message"] = map[string]any{"documentMessage": map[string]any{"caption": m.TextContent}}
		rep.Unsupported++
	case "audio":
		ev["Message"] = map[string]any{"audioMessage": map[string]any{}}
		rep.Unsupported++
	case "sticker":
		ev["Message"] = map[string]any{"stickerMessage": map[string]any{}}
		rep.Unsupported++
	case "location":
		ev["Message"] = map[string]any{"locationMessage": map[string]any{"name": m.TextContent}}
		rep.Unsupported++
	case "reaction", "delete", "edit", "protocol":
		rep.Skipped++ // not a customer message
		return nil
	default:
		ev["Message"] = map[string]any{}
		rep.Unsupported++
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	out, err := normalizeTefwayEvent(c, tefwayEnvelope{Type: "Message", Event: raw, UserID: c.SessionID})
	if err != nil || out.payload == nil {
		rep.Skipped++
		return nil
	}
	if out.failed != "" {
		rep.Unlinked++
	}
	if err := s.storeTefwayEvent(ctx, c, out); err != nil {
		return err
	}
	rep.Applied++
	return nil
}
