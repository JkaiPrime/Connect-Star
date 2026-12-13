package whatsapp

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/useopendesk/opendesk/internal/helpdesk/hd"
	"github.com/useopendesk/opendesk/internal/httpx"
	"github.com/useopendesk/opendesk/internal/ids"
	"github.com/useopendesk/opendesk/internal/jobs"
)

// Incoming Tefway media (contracts/whatsapp.md "Tefway media"). The message is stored first with
// its caption or placeholder; its file is a separate pull job that never removes the message.
// The state lives in the message's delivery_meta.media so the thread shows it and an agent can
// act on it: pending, stored, or failed with a reason code.

// tefwayMediaPrefix marks a provider attachment id in the Meta-shaped payload, so it can never
// be taken for a Meta media id.
const tefwayMediaPrefix = "tw:"

// Reason codes an agent sees (web maps them to words). They are a fixed vocabulary.
const (
	mediaReasonUnavailable = "unavailable" // the provider could not (yet) serve it
	mediaReasonTooLarge    = "too_large"
	mediaReasonRefused     = "refused"   // an executable or an unreadable type
	mediaReasonIntegrity   = "integrity" // the bytes did not match their hash
)

// mediaPendingMax is how long a pull waits for a provider that is still downloading.
var mediaPendingMax = 24 * time.Hour

// mediaPendingSnooze is the wait between looks at a pending attachment.
var mediaPendingSnooze = 30 * time.Second

// tefwayMediaMeta is delivery_meta.media of an inbound message.
type tefwayMediaMeta struct {
	State      string `json:"state"`
	Attachment string `json:"attachment"`
	Kind       string `json:"kind"`
	Filename   string `json:"filename,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

func tefwayAttachmentID(mediaID string) (string, bool) {
	id, ok := strings.CutPrefix(mediaID, tefwayMediaPrefix)
	return id, ok && attachmentIDPattern.MatchString(id)
}

type mediaWorker struct {
	river.WorkerDefaults[jobs.WhatsAppMediaArgs]
	s *Service
}

func (w *mediaWorker) Timeout(*river.Job[jobs.WhatsAppMediaArgs]) time.Duration {
	return tefwayMediaPullTimeout + time.Minute
}

func (w *mediaWorker) Work(ctx context.Context, job *river.Job[jobs.WhatsAppMediaArgs]) error {
	err := w.s.pullTefwayMedia(ctx, job.Args)
	var snooze *river.JobSnoozeError
	if err != nil && !errors.As(err, &snooze) && job.JobRow != nil && job.Attempt >= job.MaxAttempts {
		// Out of attempts: the message keeps its text, the file's state says why it is missing.
		w.s.d.Log.Error("whatsapp media failed after every attempt", "message_id", job.Args.MessageID, "err", err)
		if serr := w.s.setMediaState(context.WithoutCancel(ctx), job.Args, mediaFailed, mediaReasonUnavailable); serr != nil {
			return serr
		}
		return nil
	}
	return err
}

// pullTefwayMedia fetches one attachment and links it. A permanent outcome is recorded and
// returns nil; a transient one returns an error (River retries) or a snooze while the provider
// is still downloading.
func (s *Service) pullTefwayMedia(ctx context.Context, a jobs.WhatsAppMediaArgs) error {
	var meta []byte
	var created time.Time
	err := s.d.DB.Pool.QueryRow(ctx, `SELECT delivery_meta, created_at FROM messages WHERE workspace_id = $1 AND id = $2 AND direction = 'inbound'`,
		a.WorkspaceID, a.MessageID).Scan(&meta, &created)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // the message is gone
	}
	if err != nil {
		return err
	}
	var cur struct {
		Media tefwayMediaMeta `json:"media"`
	}
	_ = json.Unmarshal(meta, &cur)
	if cur.Media.Attachment != a.AttachmentID {
		return nil // another file
	}
	// A file already stored here is acknowledged again: an earlier acknowledgment may not have reached the provider.
	alreadyStored := cur.Media.State == mediaStored
	c, err := loadConnection(ctx, s.d.DB.Pool, a.WorkspaceID, a.ConnectionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	creds, err := s.openTefwayCredentials(c)
	if err != nil {
		if alreadyStored {
			return nil
		}
		return s.setMediaState(ctx, a, mediaFailed, mediaReasonUnavailable)
	}
	cl := s.tefwayClientFor(c.instance())
	if cl == nil {
		return &ProviderError{Kind: ProviderUnavailable, Msg: "provider not configured"}
	}
	if alreadyStored {
		return ackTefwayMedia(ctx, cl, creds.SessionToken, a.AttachmentID)
	}
	res, err := cl.FetchMedia(ctx, creds.SessionToken, a.AttachmentID)
	switch {
	case IsProviderKind(err, ProviderNotFound), IsProviderKind(err, ProviderUnauthorized), IsProviderKind(err, ProviderRejected):
		return s.setMediaState(ctx, a, mediaFailed, mediaReasonUnavailable)
	case err != nil:
		return err
	}
	switch res.State {
	case mediaPending:
		if time.Since(created) > mediaPendingMax {
			return s.setMediaState(ctx, a, mediaFailed, mediaReasonUnavailable)
		}
		return river.JobSnooze(mediaPendingSnooze)
	case mediaFailed:
		return s.setMediaState(ctx, a, mediaFailed, safeMediaReason(res.Reason))
	}
	defer res.Body.Close()
	reason, err := s.storeTefwayMedia(ctx, c, a, cur.Media, res)
	if err != nil {
		return err
	}
	if reason != "" {
		// Refused here for good (too large, refused type, integrity): the provider's copy is no longer owed to anyone.
		if err := s.setMediaState(ctx, a, mediaFailed, reason); err != nil {
			return err
		}
		_ = res.Body.Close() // the unread body must not hold the connection the acknowledgment needs
		return ackTefwayMedia(ctx, cl, creds.SessionToken, a.AttachmentID)
	}
	// Only now is the file durably ours: the transaction that linked it has committed.
	return ackTefwayMedia(ctx, cl, creds.SessionToken, a.AttachmentID)
}

// ackTefwayMedia confirms the import to the provider. A provider that does not know the route or
// the file (older candidates, a deleted session) has nothing to release; anything else retries the job.
func ackTefwayMedia(ctx context.Context, cl *TefwayClient, token, id string) error {
	err := cl.AckMedia(ctx, token, id)
	if IsProviderKind(err, ProviderNotFound) || IsProviderKind(err, ProviderUnauthorized) || IsProviderKind(err, ProviderRejected) {
		return nil
	}
	return err
}

// safeMediaReason keeps the provider's reason code to its known vocabulary.
func safeMediaReason(r string) string {
	switch r {
	case "expired", "integrity", "too_large", "disk_full", "unavailable", "unsupported":
		return r
	}
	return mediaReasonUnavailable
}

// storeTefwayMedia checks the file, stores it and links it to the message in one transaction.
// A refusal the retry cannot change is returned as a reason (empty: stored).
func (s *Service) storeTefwayMedia(ctx context.Context, c connection, a jobs.WhatsAppMediaArgs, m tefwayMediaMeta, res *MediaFetch) (string, error) {
	kind := m.Kind
	if kind == "voice" {
		kind = "audio"
	}
	if kind == "sticker" {
		kind = "image"
	}
	limit := mediaSizeLimitTefway(kind)
	if res.Size <= 0 || res.Size > limit {
		return mediaReasonTooLarge, nil
	}
	br := bufio.NewReaderSize(res.Body, mediaSniffBytes)
	head, err := br.Peek(mediaSniffBytes)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return "", err
	}
	filename := mediaFilename(kind, m.Filename, res.Mime)
	if hd.IsExecutable(head, filename) {
		return mediaReasonRefused, nil
	}
	contentType := hd.DetectType(head, filename)
	filename = mediaFilename(kind, m.Filename, contentType)
	id := ids.New()
	key := "workspaces/" + c.WorkspaceID.String() + "/attachments/" + id.String()
	sum, count := sha256.New(), int64(0)
	body := io.TeeReader(io.LimitReader(br, res.Size+1), writerFunc(func(p []byte) (int, error) { count += int64(len(p)); return sum.Write(p) }))
	if err := s.d.Storage.Put(ctx, key, body, res.Size, contentType); err != nil {
		_ = s.d.Storage.Delete(context.WithoutCancel(ctx), key)
		return "", fmt.Errorf("store whatsapp media: %w", err)
	}
	if count != res.Size || (res.SHA256 != "" && hex.EncodeToString(sum.Sum(nil)) != res.SHA256) {
		_ = s.d.Storage.Delete(context.WithoutCancel(ctx), key)
		return mediaReasonIntegrity, nil
	}
	linked := false
	err = s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		var body, html, state string
		err := tx.QueryRow(ctx, `SELECT body_text, body_html, COALESCE(delivery_meta->'media'->>'state', '') FROM messages WHERE workspace_id = $1 AND id = $2 AND direction = 'inbound' FOR UPDATE`,
			a.WorkspaceID, a.MessageID).Scan(&body, &html, &state)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || state == mediaStored { // a concurrent pull already linked the file
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO attachments (id, workspace_id, message_id, filename, content_type, size_bytes, storage_key, inline)
			VALUES ($1,$2,$3,$4,$5,$6,$7,false)`, id, a.WorkspaceID, a.MessageID, filename, contentType, res.Size, key); err != nil {
			return err
		}
		// A file that arrived needs no "[image]" placeholder under it; a caption stays.
		if body == placeholderFor(m.Kind) {
			if _, err := tx.Exec(ctx, `UPDATE messages SET body_text = '', body_html = '' WHERE workspace_id = $1 AND id = $2`, a.WorkspaceID, a.MessageID); err != nil {
				return err
			}
		}
		if err := setMediaMetaTx(ctx, tx, a, mediaStored, ""); err != nil {
			return err
		}
		linked = true
		return domain.PublishMessageUpdated(ctx, tx, a.WorkspaceID, a.MessageID)
	})
	if err != nil || !linked {
		_ = s.d.Storage.Delete(context.WithoutCancel(ctx), key) // nothing references the object
	}
	return "", err
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// mediaSizeLimitTefway is the file size this adapter stores and sends for a kind: the
// instance's attachment cap, and the provider's 16 MB cap for media other than documents.
func mediaSizeLimitTefway(kind string) int64 {
	if kind != "document" && hd.MaxAttachmentBytes > 16<<20 {
		return 16 << 20
	}
	return hd.MaxAttachmentBytes
}

// setMediaState records the state of a message's file and tells the team.
func (s *Service) setMediaState(ctx context.Context, a jobs.WhatsAppMediaArgs, state, reason string) error {
	return s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		if err := setMediaMetaTx(ctx, tx, a, state, reason); err != nil {
			return err
		}
		return domain.PublishMessageUpdated(ctx, tx, a.WorkspaceID, a.MessageID)
	})
}

// setMediaMetaTx writes delivery_meta.media; a file already stored is never downgraded.
func setMediaMetaTx(ctx context.Context, tx pgx.Tx, a jobs.WhatsAppMediaArgs, state, reason string) error {
	patch, _ := json.Marshal(map[string]any{"state": state, "reason": reason})
	_, err := tx.Exec(ctx, `UPDATE messages SET delivery_meta = jsonb_set(delivery_meta, '{media}', COALESCE(delivery_meta->'media', '{}'::jsonb) || $3::jsonb)
		WHERE workspace_id = $1 AND id = $2 AND direction = 'inbound' AND COALESCE(delivery_meta->'media'->>'attachment', '') = $4
			AND COALESCE(delivery_meta->'media'->>'state', '') <> 'stored'`, a.WorkspaceID, a.MessageID, patch, a.AttachmentID)
	return err
}

// registerTefwayMediaAPI mounts the agent's retry of a file that did not arrive.
func (s *Service) registerTefwayMediaAPI(api huma.API) {
	huma.Register(api, huma.Operation{OperationID: "retry-whatsapp-media", Method: http.MethodPost,
		Path: "/v1/whatsapp/messages/{id}/media/retry", Tags: []string{"WhatsApp"}, Summary: "Retry a WhatsApp attachment that did not arrive",
		Description: "Asks the provider for the file again and pulls it. The message itself is never changed."},
		func(ctx context.Context, in *struct {
			ID string `path:"id"`
		}) (*struct {
			Body struct {
				Queued bool `json:"queued"`
			}
		}, error) {
			p, err := auth.RequireWorkspace(ctx, auth.RoleAgent, auth.ScopeTicketsWrite)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			mid, err := hd.ParseID(in.ID, "Message")
			if err != nil {
				return nil, err
			}
			out := &struct {
				Body struct {
					Queued bool `json:"queued"`
				}
			}{}
			err = s.retryTefwayMedia(ctx, p, mid)
			if err != nil {
				return nil, err
			}
			out.Body.Queued = true
			return out, nil
		})
}

func (s *Service) retryTefwayMedia(ctx context.Context, p *auth.Principal, messageID uuid.UUID) error {
	var meta []byte
	var ticketID uuid.UUID
	err := s.d.DB.Pool.QueryRow(ctx, `SELECT delivery_meta, ticket_id FROM messages WHERE workspace_id = $1 AND id = $2 AND direction = 'inbound'`,
		p.WorkspaceID, messageID).Scan(&meta, &ticketID)
	if db.IsNotFound(err) {
		return httpx.NotFound("Message")
	}
	if err != nil {
		return httpx.Wrap(err)
	}
	// A ticket of a private team is a 404 to a member who may not see it.
	if _, err := domain.LoadReadableTicket(ctx, s.d.DB.Pool, p, ticketID); err != nil {
		if db.IsNotFound(err) {
			return httpx.NotFound("Message")
		}
		return httpx.Wrap(err)
	}
	var cur struct {
		Media tefwayMediaMeta `json:"media"`
	}
	_ = json.Unmarshal(meta, &cur)
	if cur.Media.Attachment == "" || cur.Media.State != mediaFailed {
		return httpx.E(http.StatusConflict, "media_not_failed", "This file did not fail, so there is nothing to retry.")
	}
	cid, err := s.connectionOfMessage(ctx, p.WorkspaceID, ticketID)
	if err != nil {
		return httpx.Wrap(err)
	}
	c, creds, cl, err := s.tefwayFor(ctx, p.WorkspaceID, cid.String())
	if err != nil {
		return err
	}
	// Ask the provider to retry its own download first: a failed state there is the usual cause.
	// A provider that is not reachable leaves the pull to try again on its own.
	if _, rerr := cl.RetryMedia(ctx, creds.SessionToken, cur.Media.Attachment); rerr != nil && !IsProviderKind(rerr, ProviderNotFound) {
		return providerHTTP(rerr)
	}
	args := jobs.WhatsAppMediaArgs{WorkspaceID: c.WorkspaceID, ConnectionID: c.ID, MessageID: messageID, AttachmentID: cur.Media.Attachment}
	return s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		patch, _ := json.Marshal(map[string]any{"state": mediaPending, "reason": ""})
		if _, err := tx.Exec(ctx, `UPDATE messages SET delivery_meta = jsonb_set(delivery_meta, '{media}', delivery_meta->'media' || $3::jsonb)
			WHERE workspace_id = $1 AND id = $2 AND delivery_meta->'media'->>'state' = 'failed'`, p.WorkspaceID, messageID, patch); err != nil {
			return err
		}
		if _, err := s.d.Jobs.InsertTx(ctx, tx, args, &river.InsertOpts{MaxAttempts: jobs.WhatsAppMediaAttempts}); err != nil {
			return err
		}
		return domain.PublishMessageUpdated(ctx, tx, p.WorkspaceID, messageID)
	})
}

// connectionOfMessage is the connection that holds a ticket's WhatsApp conversation.
func (s *Service) connectionOfMessage(ctx context.Context, wid, ticketID uuid.UUID) (uuid.UUID, error) {
	c, _, err := ticketConnection(ctx, s.d.DB.Pool, wid, ticketID)
	if err != nil {
		return uuid.Nil, err
	}
	return c.ID, nil
}
