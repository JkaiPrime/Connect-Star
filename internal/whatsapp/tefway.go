package whatsapp

import (
	"errors"
	"fmt"
	"strings"
)

// The Tefway WhatsApp provider (contracts/whatsapp.md "Tefway WhatsApp"): a WhatsApp number
// paired by QR code through a Tefway WhatsApp instance, next to Meta's Cloud API. The two
// share the connection, delivery, ticket and message models; only the protocol differs.
const (
	ProviderMeta   = "meta"
	ProviderTefway = "tefway"
)

// Session states every provider maps into (the provider contract's canonical set). A
// provider reports only what it can tell apart: a state it cannot see is StateUnknown with
// the raw reason, never a guess.
const (
	StateStarting     = "starting"
	StateAwaitingQR   = "awaiting_qr"
	StateConnected    = "connected"
	StateReconnecting = "reconnecting"
	StateDisconnected = "disconnected"
	StateRevoked      = "revoked"
	StateFailed       = "failed"
	StateStopped      = "stopped"
	StateUnknown      = "unknown"
)

// Caps is what a provider can do. An operation without its capability returns a typed
// UnsupportedError and the app hides the control.
type Caps struct {
	Media             bool `json:"media"`
	Templates         bool `json:"templates"`
	Groups            bool `json:"groups"`
	HistorySync       bool `json:"history_sync"`
	Reactions         bool `json:"reactions"`
	Edits             bool `json:"edits"`
	EchoesCorrelation bool `json:"echoes_correlation"`
	StableEventIDs    bool `json:"stable_event_ids"`
	SignedWebhooks    bool `json:"signed_webhooks"`
	ReplyWindow       bool `json:"reply_window"`
}

// TefwayCaps is what the pinned Tefway WhatsApp adapter supports: media (images, documents,
// audio, video; durable pull on the way in, data URL on the way out) and groups (their own
// conversations; receipts of group sends are not applied). Templates are Meta's and are
// reported unsupported. EchoesCorrelation holds because the provider uses the client's
// message id as the WhatsApp message id and every receipt carries it.
var TefwayCaps = Caps{Media: true, Groups: true, HistorySync: true, EchoesCorrelation: true, StableEventIDs: true, SignedWebhooks: true}

// UnsupportedError is the typed result of an operation the connection's provider cannot do.
type UnsupportedError struct{ Op, Provider string }

func (e *UnsupportedError) Error() string {
	return fmt.Sprintf("%s is not supported by the %s provider", e.Op, e.Provider)
}

// IsUnsupported reports whether err is an UnsupportedError.
func IsUnsupported(err error) bool {
	var u *UnsupportedError
	return errors.As(err, &u)
}

var errNotMeta = errors.New("whatsapp: this operation is for Meta connections")

// TefwayCredentials is what a Tefway connection stores sealed: the session's token (the
// provider's per-session credential, sent only in a header) and the secret that signs the
// session's webhook deliveries. The provider's administrator credential is never stored per
// workspace: it is the instance's own configuration.
type TefwayCredentials struct {
	SessionToken  string `json:"session_token"`
	WebhookSecret string `json:"webhook_secret"`
}

// tefwayPhoneRef is the number reference a Tefway connection's conversations are keyed by:
// the shared thread and contact tables key by it where Meta uses the phone number ID. It is
// stable for the session and cannot collide with a Meta phone number ID (digits only).
func tefwayPhoneRef(sessionID string) string { return "tw:" + sessionID }

// mapSessionStatus turns the provider's status into a canonical state. The provider exposes
// two booleans, the paired JID and whether a QR is waiting; it cannot tell a reconnecting
// session from a dropped one, nor a remote logout from any other disconnect (that comes only
// from its LoggedOut event), so those are unknown with the raw reason rather than a claim.
func mapSessionStatus(connected, loggedIn bool, jid string, qrWaiting bool) (state, reason string) {
	switch {
	case connected && loggedIn:
		return StateConnected, ""
	case connected && qrWaiting:
		return StateAwaitingQR, ""
	case connected:
		return StateStarting, "connected_not_paired"
	case loggedIn:
		return StateUnknown, "paired_not_connected"
	case jid != "":
		return StateDisconnected, "no_active_client"
	default:
		return StateStopped, "no_session_client"
	}
}

// sessionEventState maps a provider session event to a state, "" when the event does not
// change it. Only LoggedOut is a revocation.
func sessionEventState(eventType string) (state, reason string) {
	switch eventType {
	case "Connected":
		return StateConnected, ""
	case "Disconnected":
		return StateDisconnected, "disconnected_event"
	case "LoggedOut":
		return StateRevoked, "logged_out"
	case "ConnectFailure", "ClientOutdated", "TemporaryBan", "StreamError":
		return StateFailed, strings.ToLower(eventType)
	}
	return "", ""
}
