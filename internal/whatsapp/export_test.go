package whatsapp

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/useopendesk/opendesk/internal/deps"
	"github.com/useopendesk/opendesk/internal/jobs"
)

// SetGraphURL points the engine at a fake Graph API.
func (s *Service) SetGraphURL(u string) { s.graphURL = u }

// Install makes s the engine For(d) answers, so the ticket routes reach a test's fake Meta.
func Install(d *deps.Deps, s *Service) { services.Store(d, s) }

// ProcessInbound runs the inbound job's work, which the tests drive in place of the queue.
func (s *Service) ProcessInbound(ctx context.Context, a jobs.WhatsAppInboundArgs) error {
	return (&inboundWorker{s: s}).Work(ctx, &river.Job[jobs.WhatsAppInboundArgs]{Args: a})
}

// Send runs the send job's work as its last attempt, so a refusal fails the message.
func (s *Service) Send(ctx context.Context, a jobs.WhatsAppSendArgs) error {
	job := &river.Job[jobs.WhatsAppSendArgs]{Args: a}
	job.JobRow = &rivertype.JobRow{Attempt: jobs.WhatsAppSendAttempts, MaxAttempts: jobs.WhatsAppSendAttempts}
	return (&sendWorker{s: s}).Work(ctx, job)
}

// Prune runs the prune job's work.
func (s *Service) Prune(ctx context.Context) error {
	return (&pruneWorker{s: s}).Work(ctx, &river.Job[jobs.WhatsAppPruneArgs]{})
}

// RecoverPending queues the pending deliveries older than minAge that have no live job.
func (s *Service) RecoverPending(ctx context.Context, minAge time.Duration) (int, error) {
	return s.recoverPending(ctx, minAge)
}

// ProcessInboundAttempt runs the inbound job as attempt n of max.
func (s *Service) ProcessInboundAttempt(ctx context.Context, a jobs.WhatsAppInboundArgs, n, max int) error {
	job := &river.Job[jobs.WhatsAppInboundArgs]{Args: a}
	job.JobRow = &rivertype.JobRow{Attempt: n, MaxAttempts: max}
	return (&inboundWorker{s: s}).Work(ctx, job)
}

// SetHTTPClient replaces the client the engine calls Meta with.
func (s *Service) SetHTTPClient(c *http.Client) { s.http = c }

// SendAttempt runs the send job as attempt n of WhatsAppSendAttempts.
func (s *Service) SendAttempt(ctx context.Context, a jobs.WhatsAppSendArgs, n int) error {
	job := &river.Job[jobs.WhatsAppSendArgs]{Args: a}
	job.JobRow = &rivertype.JobRow{Attempt: n, MaxAttempts: jobs.WhatsAppSendAttempts}
	return (&sendWorker{s: s}).Work(ctx, job)
}

// EvaluateAlerts runs one operational alert sweep and returns how many alerts it raised.
func (s *Service) EvaluateAlerts(ctx context.Context) (int, error) { return s.evaluateAlerts(ctx) }

// SetTefwayClient points the engine at a fake Tefway WhatsApp provider.
func (s *Service) SetTefwayClient(c *TefwayClient, instances ...string) {
	s.tefwayOnce.Do(func() {})
	s.tefway = map[string]*TefwayClient{}
	if len(instances) == 0 {
		instances = []string{defaultInstance}
	}
	for _, id := range instances {
		s.tefway[id] = c
	}
}

// NewTestTefwayClient builds a client for a test server, whatever its scheme or host.
func NewTestTefwayClient(rawURL, admin string) (*TefwayClient, error) {
	return NewTefwayClient(rawURL, admin, nil)
}

// Reconcile runs the reconciliation job's work as its last attempt.
func (s *Service) Reconcile(ctx context.Context, a jobs.WhatsAppReconcileArgs) error {
	job := &river.Job[jobs.WhatsAppReconcileArgs]{Args: a}
	job.JobRow = &rivertype.JobRow{Attempt: 3, MaxAttempts: 3}
	return (&reconcileWorker{s: s}).Work(ctx, job)
}

// Exported seams of the Tefway adapter's pure functions, for the table tests.
var (
	MapSessionStatus    = mapSessionStatus
	NormalizeJID        = func(j string) (string, int) { n, k := normalizeJID(j); return n, int(k) }
	VerifyTefwaySig     = verifyTefwaySignature
	TefwayClientID      = tefwayClientID
	MessageFromClientID = messageFromClientID
	SessionEventState   = sessionEventState
	ClassifySendOutcome = func(err error) int { return int(classifySend(err)) }
)

// SendOnce runs the send job's work as an early attempt: a retryable failure is returned to
// the caller as River would see it, and the message stays pending.
func (s *Service) SendOnce(ctx context.Context, a jobs.WhatsAppSendArgs) error {
	job := &river.Job[jobs.WhatsAppSendArgs]{Args: a}
	job.JobRow = &rivertype.JobRow{Attempt: 1, MaxAttempts: jobs.WhatsAppSendAttempts}
	return (&sendWorker{s: s}).Work(ctx, job)
}

// SetTefwaySendTimeout shortens the send timeout and returns a function that restores it.
func SetTefwaySendTimeout(d time.Duration) func() {
	old := tefwaySendTimeout
	tefwaySendTimeout = d
	return func() { tefwaySendTimeout = old }
}

// SetSessionStateAt writes a session state as a lifecycle writer that read under epoch.
func (s *Service) SetSessionStateAt(ctx context.Context, wid, id uuid.UUID, state string, epoch int64) error {
	return s.writeSessionState(ctx, s.d.DB.Pool, wid, id, state, "", false, epoch)
}

// TestClient is the client registered for an instance.
func (s *Service) TestClient(instance string) *TefwayClient { return s.tefway[instance] }

// PullMedia runs one pull of an incoming attachment, as an early attempt.
func (s *Service) PullMedia(ctx context.Context, a jobs.WhatsAppMediaArgs) error {
	return s.pullTefwayMedia(ctx, a)
}

// PullMediaLastAttempt runs the pull job's work as its last attempt.
func (s *Service) PullMediaLastAttempt(ctx context.Context, a jobs.WhatsAppMediaArgs) error {
	job := &river.Job[jobs.WhatsAppMediaArgs]{Args: a}
	job.JobRow = &rivertype.JobRow{Attempt: jobs.WhatsAppMediaAttempts, MaxAttempts: jobs.WhatsAppMediaAttempts}
	return (&mediaWorker{s: s}).Work(ctx, job)
}

// SetTefwayMediaSendTimeout shortens the media send timeout and returns a function that restores it.
func SetTefwayMediaSendTimeout(d time.Duration) func() {
	old := tefwayMediaSendTimeout
	tefwayMediaSendTimeout = d
	return func() { tefwayMediaSendTimeout = old }
}

// SetMediaPendingMax changes how long a pull waits for a provider still downloading.
func SetMediaPendingMax(d time.Duration) func() {
	old := mediaPendingMax
	mediaPendingMax = d
	return func() { mediaPendingMax = old }
}

// NormalizeTefwayForTest rewrites a provider delivery for the connection and session given.
func NormalizeTefwayForTest(connID uuid.UUID, sessionID string, typ string, event, attachment []byte) ([]byte, string, string, error) {
	env := tefwayEnvelope{Type: typ, Event: event, UserID: sessionID}
	if attachment != nil {
		env.Attachment = &tefwayAttachment{}
		if err := json.Unmarshal(attachment, env.Attachment); err != nil {
			return nil, "", "", err
		}
	}
	out, err := normalizeTefwayEvent(connection{ID: connID, SessionID: sessionID, Provider: ProviderTefway}, env)
	return out.payload, out.externalID, out.skip, err
}

// SetTefwayInstanceClient registers a provider client for one more instance id.
func (s *Service) SetTefwayInstanceClient(instance string, c *TefwayClient) { s.tefway[instance] = c }
