package whatsapp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/httpx"
	"github.com/useopendesk/opendesk/internal/jobs"
)

// The Tefway WhatsApp webhook (contracts/whatsapp.md "Tefway WhatsApp"): the provider posts
// one JSON event per delivery, signed with the session's own secret over the exact body
// (hex HMAC-SHA256 in x-hmac-signature). Message and receipt events are rewritten into the
// shape the Meta engine already applies and stored before the 2xx, so the same worker, the
// same recovery sweep and the same alerts serve both providers.

const tefwaySignatureHeader = "x-hmac-signature"

// outboundIDPrefix starts the id OpenDesk gives a message it sends; the rest is the message
// uuid in hex. The provider keeps it as the WhatsApp message id, so every receipt echoes it
// and a receipt for a send whose answer was lost finds its message.
const outboundIDPrefix = "OD"

// tefwayClientID is the provider message id of an OpenDesk message.
func tefwayClientID(messageID uuid.UUID) string {
	return outboundIDPrefix + strings.ToUpper(strings.ReplaceAll(messageID.String(), "-", ""))
}

var clientIDPattern = regexp.MustCompile(`^OD([0-9A-F]{32})$`)

// messageFromClientID is the OpenDesk message a provider id names, if it is one of ours.
func messageFromClientID(id string) (uuid.UUID, bool) {
	m := clientIDPattern.FindStringSubmatch(id)
	if m == nil {
		return uuid.Nil, false
	}
	u, err := uuid.Parse(m[1])
	return u, err == nil
}

// verifyTefwaySignature checks the hex HMAC-SHA256 of the raw body in constant time.
func verifyTefwaySignature(body []byte, header, secret string) bool {
	if secret == "" || header == "" {
		return false
	}
	got, err := hex.DecodeString(strings.TrimSpace(header))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// tefwayEnvelope is the provider's delivery: the event kind, the event itself and the
// session it belongs to.
type tefwayEnvelope struct {
	Type   string          `json:"type"`
	Event  json.RawMessage `json:"event"`
	UserID string          `json:"userID"`
}

type tefwayMessageEvent struct {
	Info struct {
		Chat      string    `json:"Chat"`
		Sender    string    `json:"Sender"`
		SenderAlt string    `json:"SenderAlt"`
		IsFromMe  bool      `json:"IsFromMe"`
		IsGroup   bool      `json:"IsGroup"`
		ID        string    `json:"ID"`
		PushName  string    `json:"PushName"`
		Timestamp time.Time `json:"Timestamp"`
	} `json:"Info"`
	Message struct {
		Conversation        string `json:"conversation"`
		ExtendedTextMessage *struct {
			Text string `json:"text"`
		} `json:"extendedTextMessage"`
		ImageMessage    *struct{ Caption string } `json:"imageMessage"`
		VideoMessage    *struct{ Caption string } `json:"videoMessage"`
		DocumentMessage *struct {
			Caption  string `json:"caption"`
			FileName string `json:"fileName"`
		} `json:"documentMessage"`
		AudioMessage    *struct{} `json:"audioMessage"`
		StickerMessage  *struct{} `json:"stickerMessage"`
		LocationMessage *struct {
			Name    string  `json:"name"`
			Address string  `json:"address"`
			Lat     float64 `json:"degreesLatitude"`
			Lng     float64 `json:"degreesLongitude"`
		} `json:"locationMessage"`
	} `json:"Message"`
}

type tefwayReceiptEvent struct {
	Chat       string    `json:"Chat"`
	Sender     string    `json:"Sender"`
	IsGroup    bool      `json:"IsGroup"`
	MessageIDs []string  `json:"MessageIDs"`
	Timestamp  time.Time `json:"Timestamp"`
	Type       string    `json:"Type"`
}

// identityKind says what a provider JID is. Only a phone JID (the user part is the number)
// becomes a contact; an @lid identity is a different identifier that is never merged into
// a phone contact without a verified link (provider contract: no automatic JID/LID fusion).
type identityKind int

const (
	identityPhone identityKind = iota
	identityLID
	identityOther
)

// normalizeJID drops the device suffix and tells the identity kind. The number of a phone
// JID is returned; other kinds return the JID as the provider wrote it, device stripped.
func normalizeJID(jid string) (string, identityKind) {
	user, server, ok := strings.Cut(jid, "@")
	if !ok {
		return jid, identityOther
	}
	if i := strings.IndexAny(user, ":"); i >= 0 {
		user = user[:i]
	}
	switch server {
	case "s.whatsapp.net", "c.us":
		if user != "" && strings.Trim(user, "0123456789") == "" {
			return user, identityPhone
		}
		return user + "@" + server, identityOther
	case "lid":
		return user + "@lid", identityLID
	}
	return user + "@" + server, identityOther
}

// tefwayOutcome is what one delivery turns into.
type tefwayOutcome struct {
	payload    []byte // Meta-shaped, stored for the worker; nil: nothing to store
	externalID string
	skip       string // a deliberate, documented drop (group, own message, unsupported event)
	failed     string // stored but not queued: needs an operator (unlinked identity)
}

// normalizeTefwayEvent rewrites a message or receipt event into the Meta payload shape and
// derives its dedup identity: provider, connection, session, event type and the stable
// provider ids (a receipt also by its kind and time, so a read does not collapse into the
// delivery before it).
func normalizeTefwayEvent(c connection, env tefwayEnvelope) (tefwayOutcome, error) {
	ref := tefwayPhoneRef(c.SessionID)
	key := func(parts ...string) string {
		h := sha256.New()
		for _, p := range append([]string{ProviderTefway, c.ID.String(), c.SessionID, env.Type}, parts...) {
			h.Write([]byte(p))
			h.Write([]byte{0})
		}
		return hex.EncodeToString(h.Sum(nil))
	}
	value := map[string]any{
		"messaging_product": "whatsapp",
		"metadata":          map[string]any{"phone_number_id": ref, "display_phone_number": c.DisplayPhone},
	}
	switch env.Type {
	case "Message":
		var e tefwayMessageEvent
		if err := json.Unmarshal(env.Event, &e); err != nil || e.Info.ID == "" {
			return tefwayOutcome{}, errors.New("message event not understood")
		}
		if e.Info.IsFromMe {
			return tefwayOutcome{skip: "own message"}, nil
		}
		if e.Info.IsGroup || strings.HasSuffix(e.Info.Chat, "@g.us") {
			return tefwayOutcome{skip: "group message"}, nil
		}
		from, kind := normalizeJID(e.Info.Chat)
		if kind == identityOther {
			return tefwayOutcome{skip: "unsupported chat kind"}, nil
		}
		// A LID chat whose stanza carries the phone JID WhatsApp itself supplied (SenderAlt, the
		// provider library's own LID-to-phone map entry) is that phone's conversation: a link the
		// provider verified, not one we guessed. Without it the identity stays unlinked.
		if kind == identityLID {
			if alt, altKind := normalizeJID(e.Info.SenderAlt); altKind == identityPhone {
				from, kind = alt, identityPhone
			}
		}
		msg := map[string]any{"from": from, "id": e.Info.ID, "timestamp": strconv.FormatInt(e.Info.Timestamp.Unix(), 10)}
		switch m := e.Message; {
		case m.Conversation != "":
			msg["type"], msg["text"] = "text", map[string]any{"body": m.Conversation}
		case m.ExtendedTextMessage != nil && m.ExtendedTextMessage.Text != "":
			msg["type"], msg["text"] = "text", map[string]any{"body": m.ExtendedTextMessage.Text}
		case m.ImageMessage != nil:
			msg["type"], msg["image"] = "image", map[string]any{"caption": m.ImageMessage.Caption}
		case m.VideoMessage != nil:
			msg["type"], msg["video"] = "video", map[string]any{"caption": m.VideoMessage.Caption}
		case m.DocumentMessage != nil:
			msg["type"], msg["document"] = "document", map[string]any{"caption": m.DocumentMessage.Caption, "filename": m.DocumentMessage.FileName}
		case m.AudioMessage != nil:
			msg["type"], msg["audio"] = "audio", map[string]any{}
		case m.StickerMessage != nil:
			msg["type"], msg["sticker"] = "sticker", map[string]any{}
		case m.LocationMessage != nil:
			msg["type"] = "location"
			msg["location"] = map[string]any{"name": m.LocationMessage.Name, "address": m.LocationMessage.Address,
				"latitude": m.LocationMessage.Lat, "longitude": m.LocationMessage.Lng}
		default:
			// A kind this adapter does not read (poll, contact card, reaction...): kept as a
			// visible placeholder, not dropped, so the agent knows the customer wrote.
			msg["type"] = "unsupported"
		}
		// Media bytes are not fetched: an image, audio or document arrives as its caption or a
		// placeholder (the provider's media durability is incomplete, contracts/whatsapp.md).
		value["messages"] = []any{msg}
		if e.Info.PushName != "" {
			value["contacts"] = []any{map[string]any{"wa_id": from, "profile": map[string]any{"name": e.Info.PushName}}}
		}
		out, err := wrapMetaPayload(c, value)
		return tefwayOutcome{payload: out, externalID: key(e.Info.Chat, e.Info.Sender, e.Info.ID), failed: lidReason(kind)}, err
	case "ReadReceipt":
		var e tefwayReceiptEvent
		if err := json.Unmarshal(env.Event, &e); err != nil || len(e.MessageIDs) == 0 {
			return tefwayOutcome{}, errors.New("receipt event not understood")
		}
		status := ""
		switch e.Type {
		case "":
			status = "delivered"
		case "read", "played":
			status = "read"
		}
		if status == "" || e.IsGroup {
			return tefwayOutcome{skip: "receipt kind not applied"}, nil
		}
		var statuses []any
		for _, id := range e.MessageIDs {
			st := map[string]any{"id": id, "status": status, "timestamp": strconv.FormatInt(e.Timestamp.Unix(), 10)}
			if m, ok := messageFromClientID(id); ok {
				st["biz_opaque_callback_data"] = m.String()
			}
			statuses = append(statuses, st)
		}
		out, err := wrapMetaPayload(c, map[string]any{"messaging_product": "whatsapp",
			"metadata": value["metadata"], "statuses": statuses})
		return tefwayOutcome{payload: out, externalID: key(e.Chat, e.Sender, strings.Join(e.MessageIDs, ","), e.Type, strconv.FormatInt(e.Timestamp.Unix(), 10))}, err
	}
	return tefwayOutcome{skip: "event not applied"}, nil
}

func lidReason(k identityKind) string {
	if k == identityLID {
		return "The customer wrote from a WhatsApp identity that is not linked to a phone number."
	}
	return ""
}

func wrapMetaPayload(c connection, value map[string]any) ([]byte, error) {
	return json.Marshal(map[string]any{"object": "whatsapp_business_account", "entry": []any{
		map[string]any{"id": c.SessionID, "changes": []any{map[string]any{"field": "messages", "value": value}}}}})
}

// tefwayWebhook receives one provider delivery. The connection is the URL's opaque id and
// must be a Tefway connection; the body is verified with that connection's own secret and
// must name its session; then the event is stored and queued (or the session state updated)
// in one transaction, and only then acknowledged. A failed commit is a 5xx: the provider
// retries.
func (s *Service) tefwayWebhook(w http.ResponseWriter, r *http.Request) {
	// Every session posts from the provider's one address: the refusal budget is per connection
	// too, so one session with a stale secret cannot lock out the others.
	bad := "whatsapp-hook-bad:" + httpx.ClientIP(s.d.Cfg.TrustProxy, s.d.Cfg.ProxyHops)(r) + ":" + chi.URLParam(r, "connection")
	if s.d.Limiter.Over(bad, badHooksPerMinute, time.Minute) {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	refuse := func(status int) {
		if !s.d.Limiter.Allow(bad, badHooksPerMinute, time.Minute) {
			status = http.StatusTooManyRequests
		}
		w.WriteHeader(status)
	}
	id, err := uuid.Parse(chi.URLParam(r, "connection"))
	if err != nil {
		refuse(http.StatusNotFound)
		return
	}
	c, err := loadConnectionByID(r.Context(), s.d.DB.Pool, id)
	if err != nil && !db.IsNotFound(err) {
		s.d.Log.Error("tefway whatsapp webhook: load connection", "connection_id", id, "err", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if db.IsNotFound(err) || c.provider() != ProviderTefway {
		refuse(http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		refuse(http.StatusRequestEntityTooLarge)
		return
	}
	creds, err := s.openTefwayCredentials(c)
	if err != nil {
		s.d.Log.Error("tefway whatsapp webhook: open credentials", "connection_id", c.ID, "err", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if !verifyTefwaySignature(body, r.Header.Get(tefwaySignatureHeader), creds.WebhookSecret) {
		s.d.Log.Warn("tefway whatsapp webhook signature refused", "connection_id", c.ID)
		refuse(http.StatusUnauthorized)
		return
	}
	var env tefwayEnvelope
	if err := json.Unmarshal(body, &env); err != nil || env.Type == "" {
		refuse(http.StatusBadRequest)
		return
	}
	// The signature proves the sender holds this connection's secret; the session it names
	// must still be this connection's, so a secret never serves another session's events.
	if env.UserID != "" && env.UserID != c.SessionID {
		refuse(http.StatusNotFound)
		return
	}
	if !s.d.Limiter.Allow("whatsapp-hook:"+c.ID.String(), webhookPerMinute, time.Minute) {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	if state, reason := sessionEventState(env.Type); state != "" {
		if err := s.applySessionEvent(r.Context(), c, state, reason); err != nil {
			s.d.Log.Error("tefway whatsapp webhook: session state", "connection_id", c.ID, "err", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	out, err := normalizeTefwayEvent(c, env)
	if err != nil {
		// Signed but not understood: acknowledged, as the Meta webhook does, so the provider
		// keeps delivering; nothing is stored.
		s.d.Log.Warn("tefway whatsapp webhook: event not understood", "connection_id", c.ID, "type", env.Type)
		w.WriteHeader(http.StatusOK)
		return
	}
	if out.payload == nil {
		s.d.Log.Info("tefway whatsapp webhook: event not applied", "connection_id", c.ID, "type", env.Type, "reason", out.skip)
		w.WriteHeader(http.StatusOK)
		return
	}
	err = s.storeTefwayEvent(r.Context(), c, out)
	if err != nil {
		s.d.Log.Error("tefway whatsapp webhook: store event", "connection_id", c.ID, "err", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// storeTefwayEvent stores one normalized event and queues it, in one transaction. A replay of
// an event already stored (same provider, connection, session, type and ids) stores nothing.
// An event that needs an operator (an unlinked identity) is stored failed and not queued, so
// it stays visible and recoverable.
func (s *Service) storeTefwayEvent(ctx context.Context, c connection, out tefwayOutcome) error {
	return s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		stored, ok, err := insertInboundEvent(ctx, tx, c.WorkspaceID, c.ID, out.externalID, out.payload)
		if err != nil || !ok {
			return err
		}
		if err := touchConnection(ctx, tx, c.ID); err != nil {
			return err
		}
		if out.failed != "" {
			return settleEvent(ctx, tx, c.WorkspaceID, stored, eventFailed, out.failed)
		}
		_, err = s.d.Jobs.InsertTx(ctx, tx, jobs.WhatsAppInboundArgs{WorkspaceID: c.WorkspaceID, ConnectionID: c.ID, EventID: stored},
			&river.InsertOpts{MaxAttempts: jobs.WhatsAppInboundAttempts})
		return err
	})
}

// openTefwayCredentials unseals a Tefway connection's token and webhook secret.
func (s *Service) openTefwayCredentials(c connection) (TefwayCredentials, error) {
	var creds TefwayCredentials
	if c.provider() != ProviderTefway || len(c.credentialsEnc) == 0 {
		return creds, errors.New("whatsapp: not a configured Tefway connection")
	}
	raw, err := s.d.Box.Open(c.credentialsEnc)
	if err != nil {
		return creds, err
	}
	if err := json.Unmarshal(raw, &creds); err != nil {
		return creds, err
	}
	return creds, nil
}

// applySessionEvent records a session event's state; a session that connects again also
// queues a history reconciliation, once per quarter hour, for what its webhooks missed.
func (s *Service) applySessionEvent(ctx context.Context, c connection, state, reason string) error {
	return s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		if err := s.setSessionState(ctx, tx, c.WorkspaceID, c.ID, state, reason, true); err != nil {
			return err
		}
		if state != StateConnected {
			return nil
		}
		// A signed event carries no time, so a delayed or replayed Connected must not undo a
		// revocation: only the provider's own current status (a settings read or a start) does.
		var now string
		if err := tx.QueryRow(ctx, `SELECT session_state FROM whatsapp_connections WHERE workspace_id = $1 AND id = $2`, c.WorkspaceID, c.ID).Scan(&now); err != nil {
			return err
		}
		if now != StateConnected {
			return nil
		}
		_, err := s.d.Jobs.InsertTx(ctx, tx, jobs.WhatsAppReconcileArgs{WorkspaceID: c.WorkspaceID, ConnectionID: c.ID},
			&river.InsertOpts{MaxAttempts: 3, UniqueOpts: river.UniqueOpts{ByArgs: true, ByPeriod: 15 * time.Minute}})
		return err
	})
}

// setSessionState records the state the provider reported. A revoked session stays revoked
// until the session reports connected or waiting for a QR again.
func (s *Service) setSessionState(ctx context.Context, q db.Querier, wid, id uuid.UUID, state, reason string, fromEvent ...bool) error {
	fromEvent = append(fromEvent, false)
	_, err := q.Exec(ctx, `UPDATE whatsapp_connections SET session_state = $3, session_state_reason = $4, session_state_at = now(),
			status = CASE WHEN $3 IN ('connected', 'awaiting_qr', 'starting') THEN 'connected' WHEN $3 IN ('revoked', 'failed') THEN 'error' ELSE status END,
			last_error = CASE WHEN $3 IN ('connected', 'awaiting_qr', 'starting') THEN '' WHEN $3 = 'revoked' THEN 'The WhatsApp session was logged out. Scan a new QR code to reconnect.'
				WHEN $3 = 'failed' THEN 'The WhatsApp session failed to connect.' ELSE last_error END,
			updated_at = now()
		WHERE workspace_id = $1 AND id = $2 AND provider = 'tefway'
			AND NOT (session_state = 'revoked' AND $3 IN ('disconnected', 'unknown', 'stopped'))
			AND NOT (session_state = 'revoked' AND $5 AND $3 <> 'revoked')`, wid, id, state, truncate(reason, 100), fromEvent[0])
	return err
}
