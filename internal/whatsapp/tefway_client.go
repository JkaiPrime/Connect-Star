package whatsapp

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Bounds for every call to the provider.
const (
	tefwayMaxResponse   = 2 << 20
	tefwayCallTimeout   = 15 * time.Second
	tefwayHistoryRetain = 500 // messages kept per chat by the provider for this session
)

// tefwaySendTimeout bounds one send; it is a variable so a test can prove a timeout ends in an
// unconfirmed outcome.
var tefwaySendTimeout = 30 * time.Second

// tefwayEvents are the provider events a session subscribes to: messages and receipts to
// apply, session events to track state. Nothing else (no QR event: a QR never leaves the
// provider except through the authenticated QR route).
var tefwayEvents = []string{"Message", "ReadReceipt", "Connected", "Disconnected", "LoggedOut", "ConnectFailure", "ClientOutdated", "TemporaryBan", "StreamError"}

var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ProviderKind classifies a provider failure by what it proves about the call.
type ProviderKind int

const (
	// ProviderUnavailable: the request provably never reached the provider (no connection).
	ProviderUnavailable ProviderKind = iota + 1
	// ProviderRejected: the provider answered and refused this request for good.
	ProviderRejected
	ProviderUnauthorized
	ProviderNotFound
	ProviderConflict
	// ProviderUnknown: the request may have been processed (timeout or reset after the write,
	// a 5xx, an answer that could not be read). Never retried automatically for a send.
	ProviderUnknown
)

// ProviderError is a typed provider failure. Msg is the provider's own short reason; it never
// carries the URL, a token or a request body.
type ProviderError struct {
	Kind   ProviderKind
	Status int
	Msg    string
}

func (e *ProviderError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("whatsapp provider (%d): %s", e.Status, e.Msg)
	}
	return fmt.Sprintf("whatsapp provider: status %d", e.Status)
}

// TefwayClient is a typed client of one Tefway WhatsApp instance. The base URL is the
// operator's configuration, never a workspace's; redirects are never followed, so a header
// credential cannot be forwarded to another host.
type TefwayClient struct {
	base  *url.URL
	admin string
	hc    *http.Client
}

// NewTefwayClient checks the operator's endpoint and builds the client. HTTPS is required
// except for a loopback address, a private IP literal or a single-label service name, the
// shapes of a provider on a private network.
func NewTefwayClient(rawURL, adminToken string, hc *http.Client) (*TefwayClient, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("TEFWAY_WHATSAPP_URL must be an http(s) origin without credentials, path or query")
	}
	if u.Scheme == "http" && !privateHost(u.Hostname()) {
		return nil, errors.New("TEFWAY_WHATSAPP_URL must use https unless it is a loopback, private or single-label host")
	}
	if adminToken == "" {
		return nil, errors.New("TEFWAY_WHATSAPP_ADMIN_TOKEN is required with TEFWAY_WHATSAPP_URL")
	}
	u.Path = ""
	if hc == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12} // verified, system roots
		tr.Proxy = nil
		tr.DisableCompression = true // a media body keeps its Content-Length
		hc = &http.Client{Transport: tr}
	}
	c := *hc
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &TefwayClient{base: u, admin: adminToken, hc: &c}, nil
}

func privateHost(host string) bool {
	if host == "localhost" || (!strings.Contains(host, ".") && !strings.Contains(host, ":")) {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && (ip.IsLoopback() || ip.IsPrivate())
}

// envelope is the provider's answer: {"code","success","data"} or {"code","success":false,"error"}.
type envelope struct {
	Code    int             `json:"code"`
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	Data    json.RawMessage `json:"data"`
}

type authKind int

const (
	authSession authKind = iota // the session's token, header "token"
	authAdmin                   // the instance's administrator credential, header "Authorization"
)

// do sends one request and returns the decoded envelope. The credential goes only in a
// header; the body of the answer is read up to tefwayMaxResponse. send marks a call whose
// transmission outcome matters: any failure after the request was written is then unknown.
func (c *TefwayClient) do(ctx context.Context, method, path string, query url.Values, ak authKind, secret string, body any, timeout time.Duration) (*envelope, error) {
	u := *c.base
	u.Path = path
	u.RawQuery = query.Encode()
	var rdr io.Reader
	switch b := body.(type) {
	case nil:
	case io.Reader: // a streamed body (media): the caller wrote the JSON
		rdr = b
	default:
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, &ProviderError{Kind: ProviderRejected, Msg: "request could not be encoded"}
		}
		rdr = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rdr)
	if err != nil {
		return nil, &ProviderError{Kind: ProviderRejected, Msg: "request could not be built"}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if ak == authAdmin {
		req.Header.Set("Authorization", secret)
	} else {
		req.Header.Set("token", secret)
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return nil, transportErr(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, tefwayMaxResponse+1))
	if err != nil || len(raw) > tefwayMaxResponse {
		return nil, &ProviderError{Kind: ProviderUnknown, Status: res.StatusCode, Msg: "answer unreadable"}
	}
	var env envelope
	jsonErr := json.Unmarshal(raw, &env)
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		if jsonErr != nil {
			return nil, &ProviderError{Kind: ProviderUnknown, Status: res.StatusCode, Msg: "answer unreadable"}
		}
		return &env, nil
	}
	return nil, statusErr(res.StatusCode, env.Error)
}

// transportErr tells a request that never connected (safe to retry) from one that may have
// been written (unknown). Nothing of the URL is kept: a *url.Error embeds it.
func transportErr(err error) error {
	var op *net.OpError
	var dns *net.DNSError
	switch {
	case errors.As(err, &dns):
		return &ProviderError{Kind: ProviderUnavailable, Msg: "provider unreachable"}
	case errors.As(err, &op) && op.Op == "dial":
		return &ProviderError{Kind: ProviderUnavailable, Msg: "provider unreachable"}
	case errors.Is(err, context.DeadlineExceeded):
		return &ProviderError{Kind: ProviderUnknown, Msg: "provider timed out"}
	case errors.Is(err, context.Canceled):
		return &ProviderError{Kind: ProviderUnknown, Msg: "request canceled"}
	}
	return &ProviderError{Kind: ProviderUnknown, Msg: "transport error"}
}

// statusErr classifies an HTTP failure. The provider answers most failures with 500 and a
// short reason, so the few reasons that prove "nothing was done" are matched by text; any
// other 5xx stays unknown.
func statusErr(status int, reason string) error {
	reason = truncate(reason, 200)
	e := &ProviderError{Status: status, Msg: reason}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		e.Kind = ProviderUnauthorized
	case status == http.StatusNotFound:
		e.Kind = ProviderNotFound
	case status == http.StatusConflict:
		e.Kind = ProviderConflict
	case status >= 400 && status < 500:
		e.Kind = ProviderRejected
	case status == http.StatusInternalServerError && (reason == "no session" || reason == "not connected" || reason == "already logged in"):
		e.Kind = ProviderConflict
	default:
		e.Kind = ProviderUnknown
	}
	return e
}

// IsProviderKind reports whether err is a ProviderError of the given kind.
func IsProviderKind(err error, k ProviderKind) bool {
	var pe *ProviderError
	return errors.As(err, &pe) && pe.Kind == k
}

func decodeData(env *envelope, out any) error {
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return &ProviderError{Kind: ProviderUnknown, Status: env.Code, Msg: "answer unreadable"}
	}
	return nil
}

// CreateSession creates the provider session for a new connection: its token, webhook URL,
// signing secret and event subscription, with the history the reconciliation reads. It
// returns the provider's session id.
func (c *TefwayClient) CreateSession(ctx context.Context, name, token, webhookURL, hmacSecret string) (string, error) {
	env, err := c.do(ctx, http.MethodPost, "/admin/users", nil, authAdmin, c.admin, map[string]any{
		"name": name, "token": token, "webhook": webhookURL, "events": strings.Join(tefwayEvents, ","),
		"hmacKey": hmacSecret, "history": tefwayHistoryRetain,
	}, tefwayCallTimeout)
	if err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := decodeData(env, &out); err != nil {
		return "", err
	}
	if !sessionIDPattern.MatchString(out.ID) {
		return "", &ProviderError{Kind: ProviderUnknown, Status: env.Code, Msg: "answer has no usable session id"}
	}
	return out.ID, nil
}

// Configure sets the session's webhook URL, events and signing secret again; it is how a
// rotated secret or a moved API URL reaches the provider.
func (c *TefwayClient) Configure(ctx context.Context, token, webhookURL, hmacSecret string) error {
	if _, err := c.do(ctx, http.MethodPost, "/session/hmac/config", nil, authSession, token, map[string]any{"hmac_key": hmacSecret}, tefwayCallTimeout); err != nil {
		return err
	}
	_, err := c.do(ctx, http.MethodPost, "/webhook", nil, authSession, token, map[string]any{"webhookurl": webhookURL, "events": tefwayEvents}, tefwayCallTimeout)
	return err
}

// Start connects the session; the provider then waits for a QR scan or resumes a paired one.
// Already connected is success.
func (c *TefwayClient) Start(ctx context.Context, token string) error {
	_, err := c.do(ctx, http.MethodPost, "/session/connect", nil, authSession, token, map[string]any{"Subscribe": tefwayEvents, "Immediate": true}, tefwayCallTimeout)
	if IsProviderKind(err, ProviderConflict) {
		var pe *ProviderError
		if errors.As(err, &pe) && strings.Contains(pe.Msg, "already connected") {
			return nil
		}
	}
	return err
}

// SessionInfo is what the provider reports about a session; the QR itself is never read here.
type SessionInfo struct {
	Connected bool
	LoggedIn  bool
	JID       string
	QRWaiting bool
}

// Status reads the session's state. An unreachable provider is an error, never a state.
func (c *TefwayClient) Status(ctx context.Context, token string) (SessionInfo, error) {
	env, err := c.do(ctx, http.MethodGet, "/session/status", nil, authSession, token, nil, tefwayCallTimeout)
	if err != nil {
		return SessionInfo{}, err
	}
	var out struct {
		Connected bool   `json:"connected"`
		LoggedIn  bool   `json:"loggedIn"`
		JID       string `json:"jid"`
		QRCode    string `json:"qrcode"`
	}
	if err := decodeData(env, &out); err != nil {
		return SessionInfo{}, err
	}
	return SessionInfo{Connected: out.Connected, LoggedIn: out.LoggedIn, JID: out.JID, QRWaiting: out.QRCode != ""}, nil
}

// QR returns the pairing QR (a data URL or code string, as the provider has it). A session
// that is not waiting for a scan answers ProviderConflict.
func (c *TefwayClient) QR(ctx context.Context, token string) (string, error) {
	env, err := c.do(ctx, http.MethodGet, "/session/qr", nil, authSession, token, nil, tefwayCallTimeout)
	if err != nil {
		return "", err
	}
	var out struct {
		QRCode string `json:"QRCode"`
	}
	if err := decodeData(env, &out); err != nil {
		return "", err
	}
	if out.QRCode == "" {
		return "", &ProviderError{Kind: ProviderConflict, Status: env.Code, Msg: "no QR is waiting"}
	}
	return out.QRCode, nil
}

// Disconnect stops the session's connection and keeps the pairing; a session with no running
// client is already stopped.
func (c *TefwayClient) Disconnect(ctx context.Context, token string) error {
	return c.idempotent(c.do(ctx, http.MethodPost, "/session/disconnect", nil, authSession, token, map[string]any{}, tefwayCallTimeout))
}

// Logout ends the pairing: the next start needs a new QR.
func (c *TefwayClient) Logout(ctx context.Context, token string) error {
	return c.idempotent(c.do(ctx, http.MethodPost, "/session/logout", nil, authSession, token, map[string]any{}, tefwayCallTimeout))
}

func (c *TefwayClient) idempotent(_ *envelope, err error) error {
	if IsProviderKind(err, ProviderConflict) {
		return nil // "no session" / "not connected": already stopped
	}
	return err
}

// DeleteSession removes the session and its data from the provider.
func (c *TefwayClient) DeleteSession(ctx context.Context, sessionID string) error {
	return c.DeleteSessionAt(ctx, sessionID, false)
}

// DeleteSessionAt deletes a session. The provider refuses (ProviderConflict) while it holds events
// it has not delivered, unless discard is true: the caller's explicit, audited choice to erase them.
func (c *TefwayClient) DeleteSessionAt(ctx context.Context, sessionID string, discard bool) error {
	if !sessionIDPattern.MatchString(sessionID) {
		return &ProviderError{Kind: ProviderRejected, Msg: "invalid session id"}
	}
	var q url.Values
	if discard {
		q = url.Values{"discard_unresolved": {"true"}}
	}
	_, err := c.do(ctx, http.MethodDelete, "/admin/users/"+sessionID+"/full", q, authAdmin, c.admin, nil, tefwayCallTimeout)
	if IsProviderKind(err, ProviderNotFound) {
		return nil
	}
	return err
}

// UnresolvedEvents asks how many undelivered events and unfinished media a session still holds,
// with a read-only GET (a probe must never be a request a provider could take as a deletion).
// A session the provider does not know holds none. It needs a provider that has the route
// (Tefway WhatsApp 0.1.0-lab.4 or later); an older one answers a bare 404, which is an error here.
func (c *TefwayClient) UnresolvedEvents(ctx context.Context, sessionID string) (int, error) {
	if !sessionIDPattern.MatchString(sessionID) {
		return 0, &ProviderError{Kind: ProviderRejected, Msg: "invalid session id"}
	}
	env, err := c.do(ctx, http.MethodGet, "/admin/users/"+sessionID+"/unresolved", nil, authAdmin, c.admin, nil, tefwayCallTimeout)
	// Only the provider's own "user not found" proves the session is gone. A bare 404 is a provider
	// without the route (older than lab.4, whose deletion would not refuse): fail closed.
	var pe *ProviderError
	if errors.As(err, &pe) && pe.Kind == ProviderNotFound && strings.Contains(pe.Msg, "user not found") {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var out struct {
		Events int `json:"unresolved_events"`
		Media  int `json:"unresolved_media"`
	}
	if err := decodeData(env, &out); err != nil {
		return 0, &ProviderError{Kind: ProviderUnknown, Msg: "unreadable provider answer"}
	}
	return out.Events + out.Media, nil
}

// SendText sends one text with the client's message id, which the provider keeps as the
// WhatsApp message id and echoes in every receipt. It never retries.
func (c *TefwayClient) SendText(ctx context.Context, token, phone, body, clientID string) (string, error) {
	env, err := c.do(ctx, http.MethodPost, "/chat/send/text", nil, authSession, token,
		map[string]any{"Phone": phone, "Body": body, "Id": clientID}, tefwaySendTimeout)
	if err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := decodeData(env, &out); err != nil || out.ID == "" {
		// The provider answered 2xx: the message was accepted, its id is the one we sent.
		return clientID, nil
	}
	return out.ID, nil
}

// HistoryMessage is one message of the provider's per-chat history.
type HistoryMessage struct {
	ID          int       `json:"id"`
	ChatJID     string    `json:"chat_jid"`
	SenderJID   string    `json:"sender_jid"`
	MessageID   string    `json:"message_id"`
	Timestamp   time.Time `json:"timestamp"`
	MessageType string    `json:"message_type"`
	TextContent string    `json:"text_content"`
}

// HistoryPage is one page of a chat's history, newest first; Next is the cursor of the page
// after it (0 when there is none).
type HistoryPage struct {
	Messages []HistoryMessage
	HasMore  bool
	Next     int
}

// ListMessages reads one page of a chat's history. The provider caps a page at 100 and keeps
// only its configured retention; a cursor it no longer has answers ProviderNotFound.
func (c *TefwayClient) ListMessages(ctx context.Context, token, chatJID string, before, limit int) (HistoryPage, error) {
	q := url.Values{"chat_jid": {chatJID}, "limit": {strconv.Itoa(limit)}}
	if before > 0 {
		q.Set("before", strconv.Itoa(before))
	}
	env, err := c.do(ctx, http.MethodGet, "/chat/messages", q, authSession, token, nil, tefwayCallTimeout)
	if err != nil {
		return HistoryPage{}, err
	}
	var out struct {
		Messages   []HistoryMessage `json:"messages"`
		HasMore    bool             `json:"has_more"`
		NextBefore int              `json:"next_before"`
	}
	if err := decodeData(env, &out); err != nil {
		return HistoryPage{}, err
	}
	return HistoryPage{Messages: out.Messages, HasMore: out.HasMore, Next: out.NextBefore}, nil
}

// Chat is one conversation of the session's history.
type Chat struct {
	ChatJID string `json:"chat_jid"`
}

// ListChats reads one page of the session's conversations.
func (c *TefwayClient) ListChats(ctx context.Context, token string, offset, limit int) (chats []Chat, more bool, next int, err error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
	env, err := c.do(ctx, http.MethodGet, "/chat/conversations", q, authSession, token, nil, tefwayCallTimeout)
	if err != nil {
		return nil, false, 0, err
	}
	var out struct {
		Chats      []Chat `json:"chats"`
		HasMore    bool   `json:"has_more"`
		NextOffset int    `json:"next_offset"`
	}
	if err := decodeData(env, &out); err != nil {
		return nil, false, 0, err
	}
	return out.Chats, out.HasMore, out.NextOffset, nil
}
