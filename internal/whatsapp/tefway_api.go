package whatsapp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/useopendesk/opendesk/internal/audit"
	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/displayname"
	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/events"
	"github.com/useopendesk/opendesk/internal/httpx"
	"github.com/useopendesk/opendesk/internal/ids"
	"github.com/useopendesk/opendesk/internal/jobs"
)

// The Tefway WhatsApp settings API: connect a QR-paired session and run its lifecycle. Every
// route is for a workspace admin signed in as a person (a QR hands the workspace's customer
// conversations to a paired phone). The provider's own API and credentials never reach the
// browser: the browser talks to these routes, these routes talk to the provider.

// ProvidersView says which providers this instance offers.
type ProvidersView struct {
	Meta   bool `json:"meta"`
	Tefway bool `json:"tefway"`
	// Tefway says the provider is configured on this instance; TefwayInstances are the free
	// instances this workspace may assign a new session to.
	TefwayInstances []string `json:"tefway_instances"`
}

// SessionView is a Tefway session as the settings screen shows it. ProviderReachable false
// means the provider did not answer: State is then the last one known, not a new one.
type SessionView struct {
	State             string     `json:"state"`
	Reason            string     `json:"reason,omitempty"`
	StateAt           *time.Time `json:"state_at,omitempty"`
	ProviderReachable bool       `json:"provider_reachable"`
	QRAvailable       bool       `json:"qr_available"`
}

// QRView is the pairing QR. It is shown once and never stored or logged.
type QRView struct {
	QR string `json:"qr"`
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// providerHTTP maps a provider failure to a safe, typed answer for the settings screen.
func providerHTTP(err error) error {
	var pe *ProviderError
	if !errors.As(err, &pe) {
		return httpx.Wrap(err)
	}
	switch pe.Kind {
	case ProviderUnavailable:
		return httpx.E(http.StatusServiceUnavailable, "whatsapp_provider_unavailable", "The WhatsApp provider is not reachable. Try again in a moment.")
	case ProviderConflict:
		return httpx.E(http.StatusConflict, "whatsapp_session_state", "The session is not in a state that allows this.")
	case ProviderNotFound:
		return httpx.E(http.StatusNotFound, "whatsapp_session_missing", "The provider has no such session.")
	case ProviderUnauthorized:
		// The instance credential is the operator's: say so without naming it.
		return httpx.E(http.StatusBadGateway, "whatsapp_provider_refused", "The WhatsApp provider refused this instance's credentials. Tell your administrator.")
	case ProviderRejected:
		return httpx.E(http.StatusUnprocessableEntity, "whatsapp_provider_rejected", "The WhatsApp provider refused this request.")
	}
	return httpx.E(http.StatusBadGateway, "whatsapp_provider_error", "The WhatsApp provider did not answer as expected. Check the session before trying again.")
}

// tefwayFor loads a Tefway connection of the workspace and the provider client. Another
// workspace's connection, or a Meta one, is a 404/501 before the provider is called.
func (s *Service) tefwayFor(ctx context.Context, wid uuid.UUID, rawID string) (connection, TefwayCredentials, *TefwayClient, error) {
	c, err := s.loadWorkspaceConnection(ctx, wid, rawID)
	if err != nil {
		return c, TefwayCredentials{}, nil, err
	}
	if c.provider() != ProviderTefway {
		return c, TefwayCredentials{}, nil, unsupportedHTTP("session", c.provider())
	}
	cl := s.tefwayClientFor(c.instance())
	if cl == nil {
		return c, TefwayCredentials{}, nil, httpx.E(http.StatusServiceUnavailable, "whatsapp_provider_off", "The Tefway WhatsApp provider is not configured on this instance.")
	}
	creds, err := s.openTefwayCredentials(c)
	if err != nil {
		return c, creds, nil, httpx.Wrap(err)
	}
	return c, creds, cl, nil
}

// refreshSession reads the provider's state, stores it and returns it. An unreachable
// provider returns the stored state with reachable false: unavailability is not a state.
func (s *Service) refreshSession(ctx context.Context, c connection, creds TefwayCredentials, cl *TefwayClient) (SessionView, error) {
	info, err := cl.Status(ctx, creds.SessionToken)
	if err != nil {
		if IsProviderKind(err, ProviderUnavailable) || IsProviderKind(err, ProviderUnknown) {
			return SessionView{State: c.SessionState, Reason: c.SessionStateReason, StateAt: c.SessionStateAt}, nil
		}
		return SessionView{}, err
	}
	state, reason := mapSessionStatus(info.Connected, info.LoggedIn, info.JID, info.QRWaiting)
	if err := s.setSessionStateAt(ctx, s.d.DB.Pool, c, state, reason, c.LifecycleEpoch); err != nil {
		return SessionView{}, err
	}
	if phone, kind := normalizeJID(info.JID); kind == identityPhone && phone != c.DisplayPhone {
		_, _ = s.d.DB.Pool.Exec(ctx, `UPDATE whatsapp_connections SET display_phone = $3 WHERE workspace_id = $1 AND id = $2`, c.WorkspaceID, c.ID, "+"+phone)
	}
	cur, err := loadConnection(ctx, s.d.DB.Pool, c.WorkspaceID, c.ID)
	if err != nil {
		return SessionView{}, err
	}
	return SessionView{State: cur.SessionState, Reason: cur.SessionStateReason, StateAt: cur.SessionStateAt,
		ProviderReachable: true, QRAvailable: info.QRWaiting && cur.SessionState == StateAwaitingQR}, nil
}

func (s *Service) registerTefwayAPI(api huma.API) {
	tags := []string{"WhatsApp"}

	huma.Register(api, huma.Operation{OperationID: "list-whatsapp-providers", Method: http.MethodGet,
		Path: "/v1/whatsapp/providers", Tags: tags, Summary: "The WhatsApp providers this instance offers"},
		func(ctx context.Context, _ *struct{}) (*struct{ Body ProvidersView }, error) {
			p, err := requireAdminUser(ctx)
			if err != nil {
				return nil, err
			}
			free, err := s.instancesFor(ctx, p.WorkspaceID)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			if free == nil {
				free = []string{}
			}
			return &struct{ Body ProvidersView }{ProvidersView{Meta: true, Tefway: s.tefwayConfigured(), TefwayInstances: free}}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "create-whatsapp-tefway-connection", Method: http.MethodPost,
		Path: "/v1/whatsapp/tefway/connections", Tags: tags, Summary: "Add a QR-paired WhatsApp connection",
		Description:   "Creates the provider session and its connection. The session stays stopped until it is started and its QR scanned.",
		DefaultStatus: http.StatusCreated},
		func(ctx context.Context, in *struct {
			Body struct {
				Name     string `json:"name,omitempty" maxLength:"80" doc:"The connection's name in settings"`
				BrandID  string `json:"brand_id,omitempty" doc:"The brand its tickets belong to; the default brand when empty"`
				Instance string `json:"instance,omitempty" maxLength:"32" doc:"The provider instance the operator approved for this number; the default, else the first free one, when empty"`
			}
		}) (*struct{ Body ConnectionView }, error) {
			p, err := requireAdminUser(ctx)
			if err != nil {
				return nil, err
			}
			if !s.tefwayConfigured() {
				return nil, httpx.E(http.StatusServiceUnavailable, "whatsapp_provider_off", "The Tefway WhatsApp provider is not configured on this instance.")
			}
			instance, err := s.chooseInstance(ctx, p.WorkspaceID, in.Body.Instance)
			if err != nil {
				return nil, err
			}
			cl := s.tefwayClientFor(instance)
			var brandID *uuid.UUID
			if raw := strings.TrimSpace(in.Body.BrandID); raw != "" {
				id, err := uuid.Parse(raw)
				if err != nil {
					return nil, httpx.Validation("brand_id is not a valid id.")
				}
				if err := s.requireWorkspaceBrand(ctx, p.WorkspaceID, id); err != nil {
					return nil, err
				}
				brandID = &id
			}
			name := strings.TrimSpace(in.Body.Name)
			if name == "" {
				name = "WhatsApp (QR)"
			} else if name, err = displayname.Validate("Name", name, displayname.Workspace, false); err != nil {
				return nil, httpx.Wrap(err)
			}
			token, err := randomHex(24)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			secret, err := randomHex(32)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			connID := ids.New()
			hook := strings.TrimRight(s.d.Cfg.APIURL, "/") + "/v1/whatsapp/tefway/hooks/" + connID.String()
			sessionID, err := cl.CreateSession(ctx, "od-"+connID.String()[:8], token, hook, secret)
			if err != nil {
				return nil, providerHTTP(err)
			}
			sealed, err := s.d.Box.SealJSON(TefwayCredentials{SessionToken: token, WebhookSecret: secret})
			if err != nil {
				_ = cl.DeleteSession(context.WithoutCancel(ctx), sessionID)
				return nil, httpx.Wrap(err)
			}
			now := time.Now().UTC()
			c := connection{ID: connID, WorkspaceID: p.WorkspaceID, Name: name, Provider: ProviderTefway,
				SessionID: sessionID, ProviderInstance: instance, PhoneNumberID: tefwayPhoneRef(sessionID), Status: "connected", SessionState: StateStopped,
				CreatedBy: &p.UserID, CreatedAt: now, UpdatedAt: now, credentialsEnc: sealed}
			err = s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
				brand, err := domain.ResolveBrand(ctx, tx, p.WorkspaceID, brandID, nil, nil)
				if err != nil {
					return err
				}
				c.BrandID = brand
				if err := insertConnection(ctx, tx, c); err != nil {
					return err
				}
				if _, err := events.Publish(ctx, tx, events.Event{WorkspaceID: p.WorkspaceID, Type: "whatsapp_connection.created", Admins: true,
					Data: map[string]any{"whatsapp_connection": s.view(c, false)}}); err != nil {
					return err
				}
				return audit.Log(ctx, tx, p, p.WorkspaceID, "whatsapp.connected", whatsappConnectionType, &c.ID, map[string]any{"provider": ProviderTefway})
			})
			if db.IsUniqueViolation(err, "whatsapp_connections_instance_uq") {
				// Another connection took the instance meanwhile; the session just made is ours to remove.
				_ = cl.DeleteSession(context.WithoutCancel(ctx), sessionID)
				return nil, httpx.Conflict("This WhatsApp provider instance is already in use.")
			}
			if db.IsUniqueViolation(err, "whatsapp_connections_session_uq") {
				// Another connection already holds this session: it is not ours to delete.
				return nil, httpx.Conflict("This WhatsApp provider session is already connected.")
			}
			if err != nil {
				// The session exists at the provider but no connection refers to it: remove it.
				_ = cl.DeleteSession(context.WithoutCancel(ctx), sessionID)
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body ConnectionView }{s.view(c, false)}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "assign-whatsapp-instance", Method: http.MethodPost,
		Path: "/v1/whatsapp/connections/{id}/instance", Tags: tags, Summary: "Give a parked QR session its provider instance",
		Description: "Assigns one of the free instances the operator configured to a session that has none. The instance must hold the session. Leave instance empty to take the first free one."},
		func(ctx context.Context, in *struct {
			ID   string `path:"id"`
			Body struct {
				Instance string `json:"instance,omitempty" maxLength:"64" doc:"An instance id from the providers list; empty takes the first free one"`
			}
		}) (*struct{ Body ConnectionView }, error) {
			p, err := requireAdminUser(ctx)
			if err != nil {
				return nil, err
			}
			v, err := s.assignInstance(ctx, p, in.ID, in.Body.Instance)
			if err != nil {
				return nil, err
			}
			return &struct{ Body ConnectionView }{v}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "get-whatsapp-session", Method: http.MethodGet,
		Path: "/v1/whatsapp/connections/{id}/session", Tags: tags, Summary: "A QR-paired connection's session state",
		Description: "Reads the provider's state and stores it. An unreachable provider answers the last known state with provider_reachable false."},
		func(ctx context.Context, in *struct {
			ID string `path:"id"`
		}) (*struct {
			CacheControl string `header:"Cache-Control"`
			Body         SessionView
		}, error) {
			p, err := requireAdminUser(ctx)
			if err != nil {
				return nil, err
			}
			c, creds, cl, err := s.tefwayFor(ctx, p.WorkspaceID, in.ID)
			if err != nil {
				return nil, err
			}
			v, err := s.refreshSession(ctx, c, creds, cl)
			if err != nil {
				return nil, providerHTTP(err)
			}
			return &struct {
				CacheControl string `header:"Cache-Control"`
				Body         SessionView
			}{"no-store", v}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "start-whatsapp-session", Method: http.MethodPost,
		Path: "/v1/whatsapp/connections/{id}/session/start", Tags: tags, Summary: "Start a QR-paired session",
		Description: "Connects the session: a paired one resumes, a new one waits for its QR. Starting a started session is a no-op."},
		func(ctx context.Context, in *struct {
			ID string `path:"id"`
		}) (*struct{ Body SessionView }, error) {
			p, err := requireAdminUser(ctx)
			if err != nil {
				return nil, err
			}
			c, creds, cl, err := s.tefwayFor(ctx, p.WorkspaceID, in.ID)
			if err != nil {
				return nil, err
			}
			hook := strings.TrimRight(s.d.Cfg.APIURL, "/") + "/v1/whatsapp/tefway/hooks/" + c.ID.String()
			var v SessionView
			err = s.withLease(ctx, c, "start", func(epoch int64) error {
				if err := cl.Configure(ctx, creds.SessionToken, hook, creds.WebhookSecret); err != nil {
					return providerHTTP(err)
				}
				if err := cl.Start(ctx, creds.SessionToken); err != nil {
					return providerHTTP(err)
				}
				_ = s.setSessionStateAt(ctx, s.d.DB.Pool, c, StateStarting, "", epoch)
				c.LifecycleEpoch = epoch
				var rerr error
				if v, rerr = s.refreshSession(ctx, c, creds, cl); rerr != nil {
					return providerHTTP(rerr)
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			return &struct{ Body SessionView }{v}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "get-whatsapp-session-qr", Method: http.MethodGet,
		Path: "/v1/whatsapp/connections/{id}/session/qr", Tags: tags, Summary: "The pairing QR of a session waiting for a scan",
		Description: "Admins only, only while the session awaits a scan, never cached. The QR is read from the provider on each call and is never stored or logged."},
		func(ctx context.Context, in *struct {
			ID string `path:"id"`
		}) (*struct {
			CacheControl string `header:"Cache-Control"`
			Pragma       string `header:"Pragma"`
			Body         QRView
		}, error) {
			p, err := requireAdminUser(ctx)
			if err != nil {
				return nil, err
			}
			c, creds, cl, err := s.tefwayFor(ctx, p.WorkspaceID, in.ID)
			if err != nil {
				return nil, err
			}
			_ = c
			qr, err := cl.QR(ctx, creds.SessionToken)
			if err != nil {
				if IsProviderKind(err, ProviderConflict) {
					return nil, httpx.E(http.StatusConflict, "whatsapp_qr_unavailable", "No QR code is waiting. Start the session and try again.")
				}
				return nil, providerHTTP(err)
			}
			return &struct {
				CacheControl string `header:"Cache-Control"`
				Pragma       string `header:"Pragma"`
				Body         QRView
			}{"no-store", "no-cache", QRView{QR: qr}}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "stop-whatsapp-session", Method: http.MethodPost,
		Path: "/v1/whatsapp/connections/{id}/session/stop", Tags: tags, Summary: "Stop a session, keeping its pairing",
		Description: "Disconnects the session. Stopping a stopped session is a no-op. Accepted events and the conversation history are kept."},
		func(ctx context.Context, in *struct {
			ID string `path:"id"`
		}) (*struct{ Body SessionView }, error) {
			p, err := requireAdminUser(ctx)
			if err != nil {
				return nil, err
			}
			c, creds, cl, err := s.tefwayFor(ctx, p.WorkspaceID, in.ID)
			if err != nil {
				return nil, err
			}
			err = s.withLease(ctx, c, "stop", func(epoch int64) error {
				if err := cl.Disconnect(ctx, creds.SessionToken); err != nil {
					return providerHTTP(err)
				}
				return s.setSessionStateAt(ctx, s.d.DB.Pool, c, StateStopped, "stopped_by_admin", epoch)
			})
			if err != nil {
				return nil, err
			}
			cur, err := loadConnection(ctx, s.d.DB.Pool, c.WorkspaceID, c.ID)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body SessionView }{SessionView{State: cur.SessionState, Reason: cur.SessionStateReason, StateAt: cur.SessionStateAt, ProviderReachable: true}}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "logout-whatsapp-session", Method: http.MethodPost,
		Path: "/v1/whatsapp/connections/{id}/session/logout", Tags: tags, Summary: "Log a session out of WhatsApp",
		Description: "Ends the pairing: the next start needs a new QR. It needs confirm=true. Tickets, messages and accepted events are kept."},
		func(ctx context.Context, in *struct {
			ID   string `path:"id"`
			Body struct {
				Confirm bool `json:"confirm" doc:"Must be true: logging out ends the pairing"`
			}
		}) (*struct{ Body SessionView }, error) {
			p, err := requireAdminUser(ctx)
			if err != nil {
				return nil, err
			}
			if !in.Body.Confirm {
				return nil, httpx.Validation("Logging out ends the pairing; send confirm=true.")
			}
			c, creds, cl, err := s.tefwayFor(ctx, p.WorkspaceID, in.ID)
			if err != nil {
				return nil, err
			}
			err = s.withLease(ctx, c, "logout", func(epoch int64) error {
				if err := cl.Logout(ctx, creds.SessionToken); err != nil {
					return providerHTTP(err)
				}
				return httpx.Wrap(s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
					if err := s.setSessionStateAt(ctx, tx, c, StateStopped, "logged_out_by_admin", epoch); err != nil {
						return err
					}
					return audit.Log(ctx, tx, p, p.WorkspaceID, "whatsapp.session_logout", whatsappConnectionType, &c.ID, map[string]any{"provider": ProviderTefway})
				}))
			})
			if err != nil {
				return nil, err
			}
			now := time.Now().UTC()
			return &struct{ Body SessionView }{SessionView{State: StateStopped, Reason: "logged_out_by_admin", StateAt: &now, ProviderReachable: true}}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "reconcile-whatsapp-session", Method: http.MethodPost,
		Path: "/v1/whatsapp/connections/{id}/reconcile", Tags: tags, Summary: "Read the provider's history for messages its webhooks missed",
		Description:   "Queues a history reconciliation. It applies only customer messages OpenDesk does not have, by their provider ids; delivery receipts are not in the provider's history.",
		DefaultStatus: http.StatusAccepted},
		func(ctx context.Context, in *struct {
			ID string `path:"id"`
		}) (*struct{}, error) {
			p, err := requireAdminUser(ctx)
			if err != nil {
				return nil, err
			}
			c, _, _, err := s.tefwayFor(ctx, p.WorkspaceID, in.ID)
			if err != nil {
				return nil, err
			}
			err = s.d.DB.Tx(ctx, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `UPDATE whatsapp_connections SET reconcile_status = 'running' WHERE workspace_id = $1 AND id = $2`, c.WorkspaceID, c.ID); err != nil {
					return err
				}
				_, err := s.d.Jobs.InsertTx(ctx, tx, jobs.WhatsAppReconcileArgs{WorkspaceID: c.WorkspaceID, ConnectionID: c.ID}, &river.InsertOpts{MaxAttempts: 3})
				return err
			})
			if db.IsNotFound(err) {
				return nil, httpx.NotFound("WhatsApp connection")
			}
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{}{}, nil
		})
}
