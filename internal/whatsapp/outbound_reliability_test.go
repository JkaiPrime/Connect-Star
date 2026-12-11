package whatsapp_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/jobs"
)

// graphStub answers Meta's messages endpoint with a script, one step per request.
type graphStub struct {
	srv   *httptest.Server
	calls atomic.Int32
}

func newGraphStub(t *testing.T, steps ...func(w http.ResponseWriter, r *http.Request)) *graphStub {
	t.Helper()
	g := &graphStub{}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(g.calls.Add(1))
		step := steps[len(steps)-1]
		if n <= len(steps) {
			step = steps[n-1]
		}
		step(w, r)
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func status(code int, retryAfter string) func(http.ResponseWriter, *http.Request) {
	return statusWith(code, retryAfter, `{"error":{"message":"scripted refusal","code":131000,"error_user_msg":"Scripted refusal."}}`)
}

// apiDown is Meta's documented "API service" downtime answer (error 2), safe to try again.
func apiDown() func(http.ResponseWriter, *http.Request) {
	return statusWith(503, "", `{"error":{"message":"Service temporarily unavailable","code":2,"error_user_msg":"Scripted refusal."}}`)
}

func statusWith(code int, retryAfter, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}
}

func accepted(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"messages":[{"id":"wamid.scripted"}]}`))
}

// reset closes the connection after reading the request, before any answer.
func reset(w http.ResponseWriter, _ *http.Request) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

type outbound struct {
	h   *harness
	tk  domain.Ticket
	msg domain.Message
	arg jobs.WhatsAppSendArgs
}

// newOutbound has the customer write, an agent reply and the reply's send job taken off the
// queue, so a test runs the attempts itself against its own Graph stub.
func newOutbound(t *testing.T, graph string) *outbound {
	t.Helper()
	h := newHarness(t)
	h.deliver(t, messageBody(phoneID, "wamid.in-"+uuid.NewString(), customer, "Hi"))
	tk := h.ticket(t)
	var msg domain.Message
	h.reply(t, h.ws.Agent, tk.ID, "Answer").Want(t, 201).JSON(t, &msg)
	raws := h.e.Jobs(jobs.WhatsAppSendArgs{}.Kind(), h.ws.ID)
	if len(raws) != 1 {
		t.Fatalf("%d send jobs", len(raws))
	}
	o := &outbound{h: h, tk: tk, msg: msg}
	_ = json.Unmarshal(raws[0], &o.arg)
	h.s.SetGraphURL(graph)
	return o
}

func (o *outbound) attempt(t *testing.T, n int) error {
	t.Helper()
	return o.h.s.SendAttempt(o.h.e.Ctx, o.arg, n)
}

func (o *outbound) now(t *testing.T) domain.Message { return o.h.message(t, o.tk.ID, o.msg.ID) }

func (o *outbound) wantPending(t *testing.T) {
	t.Helper()
	m := o.now(t)
	if m.DeliveryStatus != "pending" {
		t.Fatalf("message is %s (%v), want pending", m.DeliveryStatus, m.DeliveryMeta)
	}
	if _, marked := m.DeliveryMeta["provider_inflight_at"]; marked {
		t.Fatal("a safe failure left the in-flight mark")
	}
}

func (o *outbound) wantUnconfirmed(t *testing.T) {
	t.Helper()
	m := o.now(t)
	if m.DeliveryStatus != "failed" || m.DeliveryMeta["provider_status"] != "unknown" || !strings.Contains(m.DeliveryError, "could not be confirmed") {
		t.Fatalf("message is %s %v %q, want failed/unknown", m.DeliveryStatus, m.DeliveryMeta, m.DeliveryError)
	}
}

func TestSendRetriesServerErrorThenSucceeds(t *testing.T) {
	for name, first := range map[string]func(http.ResponseWriter, *http.Request){
		"503 api service": apiDown(), "429": status(429, "1"),
	} {
		t.Run(name, func(t *testing.T) {
			g := newGraphStub(t, first, accepted)
			o := newOutbound(t, g.srv.URL)
			if err := o.attempt(t, 1); err == nil {
				t.Fatal("a retryable refusal must go back to the queue")
			}
			o.wantPending(t)
			if err := o.attempt(t, 2); err != nil {
				t.Fatal(err)
			}
			m := o.now(t)
			if m.DeliveryStatus != "sent" || m.DeliveryMeta["provider_status"] != "sent" || g.calls.Load() != 2 {
				t.Fatalf("%s %v after %d calls", m.DeliveryStatus, m.DeliveryMeta, g.calls.Load())
			}
		})
	}
}

// Nothing reached Meta: retried until the last attempt, then failed with a definite reason.
func TestSendRetriesWhenNothingWasTransmitted(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	refused := closed.URL
	closed.Close()

	timeoutDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: network, Err: context.DeadlineExceeded}
	}
	cases := map[string]func(o *outbound){
		"connection refused": func(o *outbound) {},
		"dns failure":        func(o *outbound) { o.h.s.SetGraphURL("http://no-such-host.invalid") },
		"connect timeout": func(o *outbound) {
			o.h.s.SetHTTPClient(&http.Client{Transport: &http.Transport{DialContext: timeoutDial}})
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			o := newOutbound(t, refused)
			setup(o)
			for n := 1; n < jobs.WhatsAppSendAttempts; n++ {
				if err := o.attempt(t, n); err == nil {
					t.Fatalf("attempt %d must be retried", n)
				}
				o.wantPending(t)
			}
			if err := o.attempt(t, jobs.WhatsAppSendAttempts); err != nil {
				t.Fatal(err)
			}
			m := o.now(t)
			if m.DeliveryStatus != "failed" || m.DeliveryMeta["provider_status"] != "failed" {
				t.Fatalf("exhausted: %s %v", m.DeliveryStatus, m.DeliveryMeta)
			}
		})
	}
}

// The request may have been accepted: never sent again, failed as unconfirmed.
func TestSendUncertainOutcomeIsNotRetried(t *testing.T) {
	slow := func(w http.ResponseWriter, r *http.Request) { // accepted, but the answer is late
		time.Sleep(400 * time.Millisecond)
		accepted(w, r)
	}
	cases := map[string]struct {
		step   func(http.ResponseWriter, *http.Request)
		client *http.Client
	}{
		"connection reset":      {reset, nil},
		"response timeout":      {slow, &http.Client{Timeout: 100 * time.Millisecond}},
		"unreadable 200 answer": {func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("not json")) }, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			g := newGraphStub(t, tc.step, accepted)
			o := newOutbound(t, g.srv.URL)
			if tc.client != nil {
				o.h.s.SetHTTPClient(tc.client)
			}
			if err := o.attempt(t, 1); err != nil {
				t.Fatalf("an uncertain outcome is recorded, not retried: %v", err)
			}
			o.wantUnconfirmed(t)
			// River redelivering the job, or an agent's duplicate job, sends nothing more.
			_ = o.attempt(t, 2)
			time.Sleep(450 * time.Millisecond)
			if g.calls.Load() != 1 {
				t.Fatalf("%d requests, want exactly 1", g.calls.Load())
			}
			o.wantUnconfirmed(t)
		})
	}
}

func TestSendPermanentRejectionFailsAtOnce(t *testing.T) {
	g := newGraphStub(t, status(400, ""), accepted)
	o := newOutbound(t, g.srv.URL)
	if err := o.attempt(t, 1); err != nil {
		t.Fatal(err)
	}
	m := o.now(t)
	if m.DeliveryStatus != "failed" || m.DeliveryMeta["provider_status"] != "failed" || m.DeliveryError != "Scripted refusal." || g.calls.Load() != 1 {
		t.Fatalf("%s %v %q after %d calls", m.DeliveryStatus, m.DeliveryMeta, m.DeliveryError, g.calls.Load())
	}
}

func TestSendRetryExhaustionFailsWithTheProvidersReason(t *testing.T) {
	g := newGraphStub(t, apiDown())
	o := newOutbound(t, g.srv.URL)
	for n := 1; n < jobs.WhatsAppSendAttempts; n++ {
		if err := o.attempt(t, n); err == nil {
			t.Fatalf("attempt %d must be retried", n)
		}
		o.wantPending(t)
	}
	if err := o.attempt(t, jobs.WhatsAppSendAttempts); err != nil {
		t.Fatal(err)
	}
	m := o.now(t)
	if m.DeliveryStatus != "failed" || m.DeliveryError != "Scripted refusal." || g.calls.Load() != int32(jobs.WhatsAppSendAttempts) {
		t.Fatalf("%s %q after %d calls", m.DeliveryStatus, m.DeliveryError, g.calls.Load())
	}
}

// A worker that died between the mark and the answer comes back to a message that Meta may
// hold: the restart sends nothing.
func TestSendAfterProcessRestartDuringDispatchDoesNotResend(t *testing.T) {
	g := newGraphStub(t, accepted)
	o := newOutbound(t, g.srv.URL)
	o.h.e.Exec(`UPDATE messages SET delivery_meta = delivery_meta || '{"provider_inflight_at":"2026-01-01T00:00:00Z"}' WHERE id = $1`, o.msg.ID)
	if err := o.attempt(t, 2); err != nil {
		t.Fatal(err)
	}
	if g.calls.Load() != 0 {
		t.Fatalf("%d requests after a restart, want 0", g.calls.Load())
	}
	o.wantUnconfirmed(t)
}

func TestReceiptsDuplicatedAndOutOfOrder(t *testing.T) {
	g := newGraphStub(t, accepted)
	o := newOutbound(t, g.srv.URL)
	if err := o.attempt(t, 1); err != nil {
		t.Fatal(err)
	}
	h := o.h
	for _, st := range []string{"delivered", "delivered", "read", "read", "delivered", "sent", "failed"} {
		h.deliver(t, statusBody(phoneID, "wamid.scripted", st))
		m := o.now(t)
		if m.DeliveryStatus != "sent" {
			t.Fatalf("after %s the message is %s", st, m.DeliveryStatus)
		}
	}
	if m := o.now(t); m.DeliveryMeta["provider_status"] != "read" {
		t.Fatalf("final %v, want read", m.DeliveryMeta["provider_status"])
	}
	// A receipt for a message of another workspace's number changes nothing here.
	h.deliver(t, statusBody(phoneID, "wamid.unknown", "read"))
	if m := o.now(t); m.DeliveryMeta["provider_status"] != "read" {
		t.Fatal("an unrelated receipt changed the message")
	}
}

// With the production-shaped client (a total timeout, the default transport) a connect that
// hangs is a failure before the request was written, and a server that takes the request and
// never answers is uncertain.
func TestSendRealTransportShapes(t *testing.T) {
	hang, err := net.Listen("tcp", "127.0.0.1:0") // accepts the connection, never answers
	if err != nil {
		t.Fatal(err)
	}
	defer hang.Close()
	go func() {
		for {
			c, err := hang.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	short := &http.Client{Timeout: 300 * time.Millisecond}

	o := newOutbound(t, "http://"+hang.Addr().String())
	o.h.s.SetHTTPClient(short)
	if err := o.attempt(t, 1); err != nil {
		t.Fatal(err)
	}
	o.wantUnconfirmed(t) // written, no answer

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(accepted)) // the client does not trust its certificate
	defer tlsSrv.Close()
	o = newOutbound(t, tlsSrv.URL)
	o.h.s.SetHTTPClient(short)
	if err := o.attempt(t, 1); err == nil {
		t.Fatal("a TLS failure before the request was written must be retried")
	}
	o.wantPending(t)

	o = newOutbound(t, "http://10.255.255.1:81") // unroutable: the connect hangs or fails
	o.h.s.SetHTTPClient(short)
	if err := o.attempt(t, 1); err == nil {
		t.Fatal("a failed connect must be retried")
	}
	o.wantPending(t)

	for _, code := range []int{500, 502, 504} {
		g := newGraphStub(t, status(code, ""), accepted)
		o = newOutbound(t, g.srv.URL)
		if err := o.attempt(t, 1); err != nil {
			t.Fatal(err)
		}
		o.wantUnconfirmed(t)
		if g.calls.Load() != 1 {
			t.Fatalf("%d: %d requests", code, g.calls.Load())
		}
	}
}

// A 503 that is not Meta's documented "API service" answer (an intermediary's, or another Meta
// code) may follow acceptance: one request, no resend, an unconfirmed message.
func TestSendUnavailableWithoutErrorTwoIsUnconfirmed(t *testing.T) {
	for name, step := range map[string]func(http.ResponseWriter, *http.Request){
		"bare 503":        statusWith(503, "", "<html>upstream unavailable</html>"),
		"503 other error": status(503, ""),
	} {
		t.Run(name, func(t *testing.T) {
			g := newGraphStub(t, step, accepted)
			o := newOutbound(t, g.srv.URL)
			if err := o.attempt(t, 1); err != nil {
				t.Fatal(err)
			}
			o.wantUnconfirmed(t)
			if g.calls.Load() != 1 {
				t.Fatalf("%d requests, want 1", g.calls.Load())
			}
		})
	}
}
