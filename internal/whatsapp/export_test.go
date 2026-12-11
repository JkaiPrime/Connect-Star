package whatsapp

import (
	"context"
	"net/http"
	"time"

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
