package whatsapp

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/domain"
)

// sendOutcome is what a failed call that would create a WhatsApp message tells us about
// whether Meta has the message.
type sendOutcome int

const (
	// sendRetry: Meta did not take the message. Either nothing reached it (the connection
	// could not be made) or it refused with a rate limit or a server error. Sending again
	// cannot duplicate.
	sendRetry sendOutcome = iota
	// sendPermanent: Meta refused the message for good (a 4xx other than 429).
	sendPermanent
	// sendUncertain: the request may have reached Meta (a reset, a timeout waiting for the
	// answer, an answer we could not read). It may have been accepted, so it is never sent
	// again on its own: a second send could reach the customer twice.
	sendUncertain
)

// metaAPIServiceUnavailable is the Graph error code for downtime during an API update, the one
// Meta documents as safe to try again.
const metaAPIServiceUnavailable = 2

// classifySend sorts the error of a message-creating call. Only a failure to connect proves
// nothing was transmitted; anything else that is not Meta's own refusal is uncertain.
func classifySend(err error) sendOutcome {
	var me *MetaAPIError
	if errors.As(err, &me) {
		switch {
		case me.StatusCode == http.StatusTooManyRequests:
			return sendRetry
		case me.StatusCode == http.StatusServiceUnavailable && me.Code == metaAPIServiceUnavailable:
			// Meta's error 2, "API service": its API tier says it is down for an update and to try
			// again in a few minutes, so it did not process the request.
			return sendRetry
		case me.StatusCode >= 500:
			// 500, 502, 504 and a 503 with no Meta error body (an intermediary's) do not say Meta
			// left the message unprocessed (a timeout at its edge may follow acceptance). Meta
			// documents no idempotency for this call: unconfirmed, never resent on its own.
			return sendUncertain
		}
		return sendPermanent
	}
	var ns *notSentError
	if errors.As(err, &ns) {
		return sendRetry
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return sendRetry
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return sendRetry
	}
	return sendUncertain
}

// uploadRetryable reports whether a failed media upload may be tried again. An upload creates
// no message, only a media id, so repeating it after any failure but Meta's refusal is safe.
func uploadRetryable(err error) bool {
	var me *MetaAPIError
	if errors.As(err, &me) {
		return metaRetryable(err)
	}
	return true
}

// inflightKey marks a message whose send reached Meta's door and has no recorded answer. It
// is written before the call and removed with the answer, so a worker that died in between
// (a restart, a kill) is told apart from one that never sent.
const inflightKey = "provider_inflight_at"

// beginSend records that the message is about to be sent.
func (s *Service) beginSend(ctx context.Context, wid, msgID uuid.UUID) error {
	raw, _ := json.Marshal(map[string]any{inflightKey: time.Now().UTC().Format(time.RFC3339)})
	_, err := s.d.DB.Pool.Exec(ctx, `UPDATE messages SET delivery_meta = delivery_meta || $3::jsonb
		WHERE workspace_id = $1 AND id = $2`, wid, msgID, raw)
	return err
}

// endSend clears the mark after an answer that proves Meta did not take the message.
func (s *Service) endSend(ctx context.Context, wid, msgID uuid.UUID) error {
	_, err := s.d.DB.Pool.Exec(ctx, `UPDATE messages SET delivery_meta = delivery_meta - '`+inflightKey+`'
		WHERE workspace_id = $1 AND id = $2`, wid, msgID)
	return err
}

// sendFailed settles a failed message-creating call: a safe failure goes back to River until
// the last try, a refusal fails the message with Meta's reason, and an uncertain outcome
// fails it as unconfirmed, for the agent to check and resend.
func (s *Service) sendFailed(ctx context.Context, wid, msgID uuid.UUID, err error, lastTry bool) error {
	switch classifySend(err) {
	case sendRetry:
		if !lastTry {
			if eerr := s.endSend(ctx, wid, msgID); eerr != nil {
				return eerr
			}
			return err
		}
		return s.failMessage(ctx, wid, msgID, whatsappSendError(err))
	case sendUncertain:
		s.d.Log.Warn("whatsapp send outcome unknown", "message_id", msgID, "err", err)
		return s.failUnconfirmed(ctx, wid, msgID)
	}
	return s.failMessage(ctx, wid, msgID, whatsappSendError(err))
}

// unconfirmedReason is what the team reads on a message whose delivery could not be confirmed.
const unconfirmedReason = "WhatsApp may have received this message, but its delivery could not be confirmed. " +
	"Check the conversation in WhatsApp before sending it again."

// failUnconfirmed ends a send whose outcome is unknown. It is a failed message, so the agent can
// resend it, with delivery_meta.provider_status "unknown" saying why. There is no automatic
// reconciliation: Meta gave no message id, so a later receipt cannot be matched to it.
func (s *Service) failUnconfirmed(ctx context.Context, wid, msgID uuid.UUID) error {
	raw, _ := json.Marshal(map[string]any{"provider_status": "unknown", "provider_unknown_at": time.Now().UTC().Format(time.RFC3339)})
	return s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE messages SET delivery_status = 'failed', delivery_error = $3,
				delivery_meta = (delivery_meta - '`+inflightKey+`') || $4::jsonb
			WHERE workspace_id = $1 AND id = $2 AND delivery_status = 'pending'`, wid, msgID, unconfirmedReason, raw); err != nil {
			return err
		}
		return domain.PublishMessageUpdated(ctx, tx, wid, msgID)
	})
}

// notSentError marks a call that failed before its request was written to the connection
// (refused, DNS, connect or TLS failure and timeouts of those): nothing reached Meta.
type notSentError struct{ err error }

func (e *notSentError) Error() string { return e.err.Error() }
func (e *notSentError) Unwrap() error { return e.err }
