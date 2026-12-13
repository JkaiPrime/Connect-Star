package customerportal

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/helpdesk/svcreq"
	"github.com/useopendesk/opendesk/internal/httpx"
)

type serviceCard struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
}
type serviceForm struct {
	serviceCard
	Version int                  `json:"version"`
	Form    svcreq.SvcFormSchema `json:"schema"`
}
type serviceOption struct {
	Code             string            `json:"code"`
	Label            string            `json:"label"`
	Identifiers      map[string]string `json:"identifiers,omitempty" doc:"The identifiers this choice needs, by key, each with the format rule the catalog defines (empty: any text)"`
	IdentifierLabels map[string]string `json:"identifier_labels,omitempty" doc:"Business labels of those identifiers where they differ from the form's"`
}

// offered loads a definition a customer may start, or a 404: inactive, hidden and missing ones answer alike.
func (s *service) offered(ctx context.Context, p *auth.Principal, slug string) (svcreq.SvcServiceDefinition, error) {
	def, err := svcreq.DefinitionBySlug(ctx, s.d.DB.Pool, p.WorkspaceID, slug)
	if db.IsNotFound(err) || (err == nil && !def.Offered()) {
		return def, httpx.NotFound("Request type")
	}
	return def, httpx.Wrap(err)
}

// findField locates a catalog field by its path: key, or group.key.
// SvcCompatibility lists, per brand, the authorizer codes it may be routed to.
type SvcCompatibility struct {
	Brands map[string][]string `json:"brands"`
}

func findField(fs []svcreq.SvcFormField, path string) *svcreq.SvcFormField {
	head, rest, nested := strings.Cut(path, ".")
	for i := range fs {
		if fs[i].Key != head {
			continue
		}
		if !nested {
			return &fs[i]
		}
		return findField(fs[i].Fields, rest)
	}
	return nil
}

func (s *service) registerServices(api huma.API) {
	const prefix = "/v1/customer/portal/services"
	huma.Register(api, s.operation("customer-portal-list-services", http.MethodGet, prefix, "The request types you can start", false),
		func(ctx context.Context, in *struct{}) (*struct{ Body httpx.Page[serviceCard] }, error) {
			p, err := auth.RequireCustomer(ctx)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			defs, err := svcreq.ListDefinitions(ctx, s.d.DB.Pool, p.WorkspaceID, true, false)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			out := make([]serviceCard, len(defs))
			for i, d := range defs {
				out[i] = serviceCard{d.Slug, d.Name, d.Description}
			}
			return &struct{ Body httpx.Page[serviceCard] }{httpx.Page[serviceCard]{Data: out}}, nil
		})

	huma.Register(api, s.operation("customer-portal-get-service", http.MethodGet, prefix+"/{slug}", "A request type and its form", false),
		func(ctx context.Context, in *struct {
			Slug string `path:"slug" maxLength:"60"`
		}) (*struct{ Body serviceForm }, error) {
			p, err := auth.RequireCustomer(ctx)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			def, err := s.offered(ctx, p, in.Slug)
			if err != nil {
				return nil, err
			}
			return &struct{ Body serviceForm }{serviceForm{serviceCard{def.Slug, def.Name, def.Description}, def.Version, *def.Form}}, nil
		})

	huma.Register(api, s.operation("customer-portal-service-options", http.MethodGet, prefix+"/{slug}/options", "The choices a catalog field allows right now", false),
		func(ctx context.Context, in *struct {
			Slug         string `path:"slug" maxLength:"60"`
			SvcFormField string `query:"field" minLength:"1" maxLength:"80" doc:"Field path: key, or group.key"`
			Product      string `query:"product" maxLength:"40"`
			With         string `query:"with" maxLength:"80" doc:"The value of the field this one depends on, in the same row"`
		}) (*struct{ Body httpx.Page[serviceOption] }, error) {
			p, err := auth.RequireCustomer(ctx)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			def, err := s.offered(ctx, p, in.Slug)
			if err != nil {
				return nil, err
			}
			f := findField(def.Form.Fields, in.SvcFormField)
			if f == nil || f.Catalog == nil {
				return nil, httpx.NotFound("Field")
			}
			if def.Form.Product != "" {
				in.Product = def.Form.Product // the definition's product, whatever the browser asks
			}
			cat, err := svcreq.CatalogFor(ctx, s.d.DB.Pool, p.WorkspaceID, def)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			out := []serviceOption{}
			for _, it := range cat.Items(f.Catalog.Kind) {
				if !cat.Allowed(*f.Catalog, it, in.Product, in.With) {
					continue
				}
				o := serviceOption{Code: it.Code, Label: it.Label}
				if ids, ok := it.Attrs["identifiers"].(map[string]any); ok {
					o.Identifiers = map[string]string{}
					for k, v := range ids {
						if pat, ok := v.(string); ok {
							o.Identifiers[k] = pat
						}
					}
				}
				if ls, ok := it.Attrs["identifier_labels"].(map[string]any); ok {
					o.IdentifierLabels = map[string]string{}
					for k, v := range ls {
						if l, ok := v.(string); ok {
							o.IdentifierLabels[k] = l
						}
					}
				}
				out = append(out, o)
			}
			return &struct{ Body httpx.Page[serviceOption] }{httpx.Page[serviceOption]{Data: out}}, nil
		})

	huma.Register(api, s.operation("customer-portal-service-compatibility", http.MethodGet, prefix+"/{slug}/compatibility", "Which authorizers each brand allows, for a routing field", false),
		func(ctx context.Context, in *struct {
			Slug         string `path:"slug" maxLength:"60"`
			SvcFormField string `query:"field" minLength:"1" maxLength:"80" doc:"Path of the authorizer field of a routing group"`
			Product      string `query:"product" maxLength:"40"`
		}) (*struct{ Body SvcCompatibility }, error) {
			p, err := auth.RequireCustomer(ctx)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			def, err := s.offered(ctx, p, in.Slug)
			if err != nil {
				return nil, err
			}
			f := findField(def.Form.Fields, in.SvcFormField)
			if f == nil || f.Catalog == nil || f.Catalog.WithField == "" {
				return nil, httpx.NotFound("Field")
			}
			if def.Form.Product != "" {
				in.Product = def.Form.Product
			}
			// The brand kind is the one of the sibling the authorizer depends on.
			parent := findField(def.Form.Fields, strings.TrimSuffix(in.SvcFormField, "."+f.Key))
			var brand *svcreq.SvcFormField
			if parent != nil {
				for i := range parent.Fields {
					if parent.Fields[i].Key == f.Catalog.WithField {
						brand = &parent.Fields[i]
					}
				}
			}
			if brand == nil || brand.Catalog == nil {
				return nil, httpx.NotFound("Field")
			}
			cat, err := svcreq.CatalogFor(ctx, s.d.DB.Pool, p.WorkspaceID, def)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			out := SvcCompatibility{Brands: map[string][]string{}}
			for _, b := range cat.Items(brand.Catalog.Kind) {
				codes := []string{}
				for _, a := range cat.Items(f.Catalog.Kind) {
					if cat.Allowed(*f.Catalog, a, in.Product, b.Code) {
						codes = append(codes, a.Code)
					}
				}
				out.Brands[b.Code] = codes
			}
			return &struct{ Body SvcCompatibility }{out}, nil
		})

	create := s.operation("customer-portal-create-service-request", http.MethodPost, "/v1/customer/portal/service-requests", "Send a structured request", false)
	create.DefaultStatus = http.StatusCreated
	huma.Register(api, create, func(ctx context.Context, in *struct {
		Body struct {
			Slug           string         `json:"workspace_slug" minLength:"1" maxLength:"40"`
			Service        string         `json:"service" minLength:"1" maxLength:"60" doc:"The request type's slug"`
			Version        int            `json:"version" minimum:"1" doc:"The form version the customer filled; a newer form answers 409"`
			IdempotencyKey string         `json:"idempotency_key" minLength:"8" maxLength:"80" doc:"One per form opened: a retry or refresh with it returns the same ticket"`
			Values         map[string]any `json:"values"`
			AttachmentIDs  []string       `json:"attachment_ids,omitempty" maxItems:"20"`
		}
	}) (*struct{ Body customerTicket }, error) {
		p, err := auth.RequireCustomer(ctx)
		if err != nil {
			return nil, httpx.Wrap(err)
		}
		b := in.Body
		hc, err := helpCenter(ctx, s.d, b.Slug)
		if err != nil {
			return nil, err
		}
		if hc.WorkspaceID != p.WorkspaceID {
			return nil, httpx.NotFound("Help center")
		}
		def, err := s.offered(ctx, p, b.Service)
		if err != nil {
			return nil, err
		}
		key := b.IdempotencyKey
		replay := func(ctx context.Context, tx db.Querier) (*customerTicket, error) {
			var t customerTicket
			err := tx.QueryRow(ctx, `SELECT t.id, t.number, t.subject, t.status, t.created_at, t.updated_at FROM service_requests r
				JOIN tickets t ON t.workspace_id = r.workspace_id AND t.id = r.ticket_id
				WHERE r.workspace_id = $1 AND r.contact_id = $2 AND r.idempotency_key = $3 AND t.deleted_at IS NULL`, p.WorkspaceID, p.ContactID, key).
				Scan(&t.ID, &t.Number, &t.Subject, &t.Status, &t.CreatedAt, &t.UpdatedAt)
			if db.IsNotFound(err) {
				return nil, nil
			}
			return &t, err
		}
		// A retry or a refresh is answered before the limits: it is the same request.
		if prev, err := replay(ctx, s.d.DB.Pool); err != nil {
			return nil, httpx.Wrap(err)
		} else if prev != nil {
			return &struct{ Body customerTicket }{*prev}, nil
		}
		if def.Version != b.Version {
			return nil, httpx.Conflict("This form was updated. Reload it and send again.")
		}
		cat, err := svcreq.CatalogFor(ctx, s.d.DB.Pool, p.WorkspaceID, def)
		if err != nil {
			return nil, httpx.Wrap(err)
		}
		res, errs := svcreq.Validate(*def.Form, cat, b.Values)
		if len(errs) > 0 {
			return nil, svcreq.FieldErrors(errs)
		}
		subject := def.Name
		for _, f := range def.Form.Fields {
			if f.Type == svcreq.TCNPJ {
				if c, _ := res.Clean[f.Key].(string); c != "" {
					subject += " · " + svcreq.FormatCNPJ(c)
				}
				break
			}
		}
		submitted, _ := json.Marshal(res.Clean)
		display, _ := json.Marshal(res.SvcRequestDisplay)
		var sealed []byte
		if len(res.Sensitive) > 0 {
			if sealed, err = s.d.Box.SealJSON(res.Sensitive); err != nil {
				return nil, httpx.Wrap(err)
			}
		}
		out, err := s.openTicket(ctx, p, hc, portalRequest{Subject: subject, Text: svcreq.Summary(def.Name, res.SvcRequestDisplay), AttachmentIDs: b.AttachmentIDs,
			TeamID: def.TeamID, Replay: replay,
			Extra: func(ctx context.Context, tx pgx.Tx, t domain.Ticket) error {
				_, err := tx.Exec(ctx, `INSERT INTO service_requests (workspace_id, ticket_id, definition_id, definition_name, version, contact_id, idempotency_key, submitted, display, sensitive_enc)
					VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, p.WorkspaceID, t.ID, def.ID, def.Name, def.Version, p.ContactID, key, submitted, display, sealed)
				return err
			}})
		if err != nil {
			return nil, err
		}
		return &struct{ Body customerTicket }{out}, nil
	})
}
