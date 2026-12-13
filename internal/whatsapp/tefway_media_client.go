package whatsapp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Media over the provider's API: an incoming attachment is pulled by the receiver (the provider
// never pushes bytes), an outgoing one is streamed to the provider as a data URL. A URL is never
// sent: the provider would fetch an address this side chose.

// tefwayMediaPullTimeout bounds one attachment pull; tefwayMediaSendTimeout one media send. Both
// are variables so a test can prove a timeout ends in an unconfirmed outcome.
var (
	tefwayMediaPullTimeout = 3 * time.Minute
	tefwayMediaSendTimeout = 2 * time.Minute
)

// Media states the provider reports.
const (
	mediaStored  = "stored"
	mediaPending = "pending"
	mediaFailed  = "failed"
)

// MediaFetch is the provider's answer for one attachment: the file when it is stored (Body,
// closed by the caller), otherwise its state and, when failed, the reason code.
type MediaFetch struct {
	State, Reason, Kind, Mime, SHA256 string
	Size                              int64
	Body                              io.ReadCloser
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelBody) Close() error { defer b.cancel(); return b.ReadCloser.Close() }

// FetchMedia asks for one attachment of the session. An id of another session is not found.
func (c *TefwayClient) FetchMedia(ctx context.Context, token, id string) (*MediaFetch, error) {
	u := *c.base
	u.Path = "/chat/media/" + url.PathEscape(id)
	ctx, cancel := context.WithTimeout(ctx, tefwayMediaPullTimeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		cancel()
		return nil, &ProviderError{Kind: ProviderRejected, Msg: "request could not be built"}
	}
	req.Header.Set("token", token)
	res, err := c.hc.Do(req)
	if err != nil {
		cancel()
		return nil, transportErr(err)
	}
	if res.StatusCode == http.StatusOK && res.ContentLength >= 0 {
		return &MediaFetch{State: mediaStored, Kind: res.Header.Get("X-Media-Kind"), Mime: res.Header.Get("X-Media-Mime"),
			SHA256: strings.ToLower(res.Header.Get("X-Media-SHA256")), Size: res.ContentLength,
			Body: cancelBody{res.Body, cancel}}, nil
	}
	defer cancel()
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var env envelope
	_ = json.Unmarshal(raw, &env)
	switch {
	case res.StatusCode == http.StatusAccepted:
		return &MediaFetch{State: mediaPending}, nil
	case res.StatusCode == http.StatusConflict && env.Data != nil:
		var d struct{ Reason string }
		_ = json.Unmarshal(env.Data, &d)
		return &MediaFetch{State: mediaFailed, Reason: truncate(d.Reason, 40)}, nil
	case res.StatusCode == http.StatusOK:
		return nil, &ProviderError{Kind: ProviderUnknown, Status: res.StatusCode, Msg: "answer has no length"}
	}
	return nil, statusErr(res.StatusCode, env.Error)
}

// RetryMedia asks the provider to try a failed attachment again. It says whether one was requeued.
func (c *TefwayClient) RetryMedia(ctx context.Context, token, id string) (bool, error) {
	env, err := c.do(ctx, http.MethodPost, "/chat/media/"+url.PathEscape(id)+"/retry", nil, authSession, token, nil, tefwayCallTimeout)
	if err != nil {
		return false, err
	}
	var out struct {
		Requeued int `json:"requeued"`
	}
	if err := decodeData(env, &out); err != nil {
		return false, err
	}
	return out.Requeued > 0, nil
}

// AckMedia tells the provider this side persisted the attachment, so the provider may release it
// (provider lab.5; an older provider answers 404, which callers treat as nothing to acknowledge).
func (c *TefwayClient) AckMedia(ctx context.Context, token, id string) error {
	_, err := c.do(ctx, http.MethodPost, "/chat/media/"+url.PathEscape(id)+"/ack", nil, authSession, token, nil, tefwayCallTimeout)
	return err
}

// mediaEndpoint is the provider route and payload field of a media kind.
func mediaEndpoint(kind string) (path, field string, ok bool) {
	switch kind {
	case "image":
		return "/chat/send/image", "Image", true
	case "video":
		return "/chat/send/video", "Video", true
	case "audio":
		return "/chat/send/audio", "Audio", true
	case "document":
		return "/chat/send/document", "Document", true
	}
	return "", "", false
}

// SendMedia streams one file to the provider as a data URL with the client's message id, which
// the provider keeps as the WhatsApp message id. It never retries; a failure after the request
// was written is unknown (the caller never sends it again on its own).
func (c *TefwayClient) SendMedia(ctx context.Context, token, phone, kind, contentType, fileName, caption, clientID string, content io.Reader) (string, error) {
	path, field, ok := mediaEndpoint(kind)
	if !ok {
		return "", &ProviderError{Kind: ProviderRejected, Msg: "unsupported media kind"}
	}
	str := func(v string) string { b, _ := json.Marshal(v); return string(b) }
	pr, pw := io.Pipe()
	go func() {
		bw := bufio.NewWriterSize(pw, 64<<10)
		_, err := bw.WriteString(`{"Phone":` + str(phone) + `,"Id":` + str(clientID) + `,"Caption":` + str(caption))
		if kind == "document" {
			_, err = bw.WriteString(`,"FileName":` + str(fileName))
		}
		if err == nil {
			_, err = bw.WriteString(`,"` + field + `":"data:` + strings.Trim(str(contentType), `"`) + `;base64,`)
		}
		if err == nil {
			enc := base64.NewEncoder(base64.StdEncoding, bw)
			if _, err = io.Copy(enc, content); err == nil {
				err = enc.Close()
			}
		}
		if err == nil {
			_, err = bw.WriteString(`"}`)
		}
		if err == nil {
			err = bw.Flush()
		}
		pw.CloseWithError(err)
	}()
	env, err := c.do(ctx, http.MethodPost, path, nil, authSession, token, io.Reader(pr), tefwayMediaSendTimeout)
	pr.CloseWithError(context.Canceled) // stops the writer when the call ended early
	if err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := decodeData(env, &out); err != nil || out.ID == "" {
		return clientID, nil // a 2xx is an accepted send: its id is the one we sent
	}
	return out.ID, nil
}

// GroupName reads a group's subject, best effort: "" when the provider does not answer. It only
// labels a conversation; no identity is ever taken from it.
func (c *TefwayClient) GroupName(ctx context.Context, token, groupJID string) string {
	env, err := c.do(ctx, http.MethodGet, "/group/info", url.Values{"groupJID": {groupJID}}, authSession, token, nil, tefwayCallTimeout)
	if err != nil {
		return ""
	}
	var out struct {
		Name string `json:"Name"`
	}
	if decodeData(env, &out) != nil {
		return ""
	}
	return truncate(strings.TrimSpace(out.Name), 200)
}
