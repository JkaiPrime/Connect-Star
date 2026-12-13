package svcreq

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/useopendesk/opendesk/internal/audit"
	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/deps"
	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/helpdesk/hd"
	"github.com/useopendesk/opendesk/internal/httpx"
)

var tags = []string{"Service requests"}

const maxCatalogRows = 5000

// CatalogBundle is what an administrator imports: a reference catalog of items and the links between them.
type SvcCatalogBundle struct {
	Key        string           `json:"key" pattern:"^[a-z0-9][a-z0-9_-]{0,39}$"`
	Label      string           `json:"label" minLength:"1" maxLength:"120"`
	Provenance map[string]any   `json:"provenance,omitempty"`
	Items      []SvcCatalogItem `json:"items" minItems:"1" maxItems:"5000"`
	Links      []SvcCatalogLink `json:"links,omitempty" maxItems:"5000"`
}

// DefinitionBundle is one request type as an import carries it; the department is named, not an id.
type SvcDefinitionBundle struct {
	Slug            string        `json:"slug" pattern:"^[a-z0-9][a-z0-9-]{0,59}$"`
	Name            string        `json:"name" minLength:"1" maxLength:"120"`
	Description     string        `json:"description,omitempty" maxLength:"500"`
	Team            string        `json:"team,omitempty" maxLength:"120" doc:"A department's name in this workspace"`
	Position        int           `json:"position,omitempty"`
	Active          *bool         `json:"active,omitempty"`
	CustomerVisible *bool         `json:"customer_visible,omitempty"`
	Catalog         string        `json:"catalog,omitempty" doc:"Key of the catalog the form is published against"`
	SvcFormSchema   SvcFormSchema `json:"schema"`
}

type catalogRow struct {
	Key        string         `json:"key"`
	Version    int            `json:"version"`
	Label      string         `json:"label"`
	Provenance map[string]any `json:"provenance"`
	Counts     map[string]int `json:"counts"`
	CreatedAt  time.Time      `json:"created_at"`
}

// Request is the stored submission an employee reads: labelled values, sensitive ones masked.
type SvcStoredRequest struct {
	DefinitionID      uuid.UUID         `json:"definition_id"`
	DefinitionName    string            `json:"definition_name"`
	Version           int               `json:"version"`
	SvcRequestDisplay SvcRequestDisplay `json:"display"`
	HasSensitive      bool              `json:"has_sensitive"`
	CanReveal         bool              `json:"can_reveal" doc:"The caller may reveal the sealed values: the reveal permission and a ticket they may change"`
	CreatedAt         time.Time         `json:"created_at"`
}

func requireAdmin(ctx context.Context, write bool) (*auth.Principal, error) {
	scope := auth.ScopeSettingsRead
	if write {
		scope = auth.ScopeSettingsWrite
	}
	p, err := auth.RequireWorkspace(ctx, auth.RoleAdmin, scope)
	return p, httpx.Wrap(err)
}

func fieldErrors(errs []FieldIssue) *httpx.Error {
	e := httpx.Validation("Some fields need attention.")
	for _, f := range errs {
		e.Errors = append(e.Errors, &huma.ErrorDetail{Message: f.Code, Location: f.Path})
	}
	return e
}

// FieldErrors is the 422 answer for a failed validation: paths and codes, never values.
func FieldErrors(errs []FieldIssue) error { return fieldErrors(errs) }

var kindRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,29}$`)

func (b SvcCatalogBundle) check() error {
	seen := map[string]bool{}
	for _, it := range b.Items {
		if !kindRE.MatchString(it.Kind) || it.Code == "" || len(it.Code) > 80 || it.Label == "" || len(it.Label) > 200 || seen[it.Kind+"/"+it.Code] {
			return fmt.Errorf("item %s/%s: invalid or duplicate", it.Kind, it.Code)
		}
		seen[it.Kind+"/"+it.Code] = true
	}
	for _, it := range b.Items {
		if ids, ok := it.Attrs["identifiers"].(map[string]any); ok {
			for k, v := range ids {
				pat, isStr := v.(string)
				if !isStr {
					return fmt.Errorf("item %s: identifier %q is a pattern, or empty for any text", it.Code, k)
				}
				// An empty pattern says the identifier is required and free text; anything else must be anchored.
				if _, err := compile(pat); pat != "" && err != nil {
					return fmt.Errorf("item %s: identifier %q needs an anchored pattern of at most 200 characters that compiles", it.Code, k)
				}
			}
		}
	}
	for _, l := range b.Links {
		if !kindRE.MatchString(l.Kind) || l.From == "" || l.To == "" || len(l.From) > 80 || len(l.To) > 80 || len(l.Product) > 40 || len(l.Source) > 40 {
			return fmt.Errorf("link %s: invalid", l.Kind)
		}
	}
	return nil
}

func importCatalog(ctx context.Context, tx pgx.Tx, p *auth.Principal, b SvcCatalogBundle) (int, error) {
	if err := lockImports(ctx, tx, p.WorkspaceID); err != nil {
		return 0, err
	}
	prov, _ := json.Marshal(b.Provenance)
	raw, _ := json.Marshal(b)
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	// The same content again is the same version: a retried or repeated import is idempotent.
	var v int
	var latest *string
	err := tx.QueryRow(ctx, `SELECT version, content_hash FROM service_catalogs WHERE workspace_id = $1 AND key = $2 ORDER BY version DESC LIMIT 1`, p.WorkspaceID, b.Key).Scan(&v, &latest)
	if err != nil && !db.IsNotFound(err) {
		return 0, err
	}
	if latest != nil && *latest == hash {
		return v, nil
	}
	v++
	var id uuid.UUID
	if err := tx.QueryRow(ctx, `INSERT INTO service_catalogs (workspace_id, key, version, label, provenance, created_by, content_hash) VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id`,
		p.WorkspaceID, b.Key, v, b.Label, prov, p.ActorUserID(), hash).Scan(&id); err != nil {
		return 0, err
	}
	rows := make([][]any, len(b.Items))
	for i, it := range b.Items {
		a, _ := json.Marshal(it.Attrs)
		if it.Attrs == nil {
			a = []byte("{}")
		}
		rows[i] = []any{id, it.Kind, it.Code, it.Label, a, i}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"service_catalog_items"}, []string{"catalog_id", "kind", "code", "label", "attrs", "position"}, pgx.CopyFromRows(rows)); err != nil {
		return 0, err
	}
	lr := make([][]any, 0, len(b.Links))
	seen := map[[4]string]bool{}
	for _, l := range b.Links {
		k := [4]string{l.Kind, l.From, l.To, l.Product}
		if seen[k] {
			continue
		}
		seen[k] = true
		lr = append(lr, []any{id, l.Kind, l.From, l.To, l.Product, l.Source})
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"service_catalog_links"}, []string{"catalog_id", "kind", "from_code", "to_code", "product", "source"}, pgx.CopyFromRows(lr)); err != nil {
		return 0, err
	}
	return v, audit.Log(ctx, tx, p, p.WorkspaceID, "service_catalog.imported", "service_catalog", &id, map[string]any{"key": b.Key, "version": v, "items": len(b.Items), "links": len(lr)})
}

// lockImports serializes the imports of one workspace: versions are numbered and rows upserted one import
// at a time, so two administrators importing together both succeed in turn.
func lockImports(ctx context.Context, tx pgx.Tx, wid uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('svcreq-import:' || $1::text, 0))`, wid)
	return err
}

// conflict turns the database's refusal of a competing write into a 409 the caller can retry.
func conflict(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && (pg.Code == "23505" || pg.Code == "40001" || pg.Code == "40P01") {
		return httpx.Conflict("Another import changed this at the same time. Try again.")
	}
	return err
}

// referenceErrors checks that every catalog kind a schema names exists in the catalog.
func referenceErrors(s SvcFormSchema, cat *Catalog) error {
	if s.Product != "" {
		if _, ok := cat.SvcCatalogItem("product", s.Product); !ok {
			return fmt.Errorf("the product %q is not in the catalog", s.Product)
		}
	}
	var walk func(fs []SvcFormField) error
	walk = func(fs []SvcFormField) error {
		for _, f := range fs {
			if f.Catalog != nil && len(cat.Items(f.Catalog.Kind)) == 0 {
				return fmt.Errorf("field %q: the catalog has no %q items", f.Key, f.Catalog.Kind)
			}
			if err := walk(f.Fields); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(s.Fields)
}

func teamID(ctx context.Context, q db.Querier, wid uuid.UUID, name string) (*uuid.UUID, error) {
	var id uuid.UUID
	err := q.QueryRow(ctx, `SELECT id FROM teams WHERE workspace_id = $1 AND name = $2`, wid, name).Scan(&id)
	if db.IsNotFound(err) {
		return nil, httpx.Validation(fmt.Sprintf("Department %q does not exist in this workspace.", name))
	}
	return &id, err
}

func sameSchema(a, b *SvcFormSchema) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// upsertDefinition creates or updates a definition by slug; the form gets a new version only when it
// or the catalog it is published against changed.
func upsertDefinition(ctx context.Context, tx pgx.Tx, p *auth.Principal, b SvcDefinitionBundle) (SvcServiceDefinition, error) {
	if err := b.SvcFormSchema.Check(); err != nil {
		return SvcServiceDefinition{}, httpx.Validation(err.Error())
	}
	var cat *Catalog
	var catID *uuid.UUID
	if b.Catalog != "" {
		c, err := LoadCatalog(ctx, tx, p.WorkspaceID, nil, b.Catalog)
		if db.IsNotFound(err) {
			return SvcServiceDefinition{}, httpx.Validation("That catalog is not imported.")
		}
		if err != nil {
			return SvcServiceDefinition{}, err
		}
		cat, catID = c, &c.ID
	}
	if err := referenceErrors(b.SvcFormSchema, cat); err != nil {
		return SvcServiceDefinition{}, httpx.Validation(err.Error())
	}
	var team *uuid.UUID
	if b.Team != "" {
		t, err := teamID(ctx, tx, p.WorkspaceID, b.Team)
		if err != nil {
			return SvcServiceDefinition{}, err
		}
		team = t
	}
	// What the bundle states about availability and department is the starting configuration of a new type. A type
	// that exists keeps what an administrator set (active, customer-visible, department); an import refreshes its
	// text, order and form, and fills a department only where none is set.
	var id uuid.UUID
	err := tx.QueryRow(ctx, `INSERT INTO service_definitions (workspace_id, slug, name, description, team_id, active, customer_visible, position)
		VALUES ($1,$2,$3,$4,$5,COALESCE($6::boolean, true),COALESCE($7::boolean, true),$8)
		ON CONFLICT (workspace_id, slug) DO UPDATE SET name = $3, description = $4, team_id = COALESCE(service_definitions.team_id, $5), position = $8, updated_at = now()
		RETURNING id`, p.WorkspaceID, b.Slug, b.Name, b.Description, team, b.Active, b.CustomerVisible, b.Position).Scan(&id)
	if err != nil {
		return SvcServiceDefinition{}, err
	}
	cur, err := DefinitionByID(ctx, tx, p.WorkspaceID, id)
	if err != nil {
		return SvcServiceDefinition{}, err
	}
	if cur.Version == 0 || !sameSchema(cur.Form, &b.SvcFormSchema) || fmt.Sprint(cur.CatalogID) != fmt.Sprint(catID) {
		if _, err := SaveVersion(ctx, tx, p.WorkspaceID, id, b.SvcFormSchema, catID, "", p.ActorUserID()); err != nil {
			return SvcServiceDefinition{}, err
		}
	}
	if err := audit.Log(ctx, tx, p, p.WorkspaceID, "service_definition.saved", "service_definition", &id, map[string]any{"slug": b.Slug}); err != nil {
		return SvcServiceDefinition{}, err
	}
	return DefinitionByID(ctx, tx, p.WorkspaceID, id)
}

type defPatch struct {
	Name            *string        `json:"name,omitempty" minLength:"1" maxLength:"120"`
	Description     *string        `json:"description,omitempty" maxLength:"500"`
	TeamID          *string        `json:"team_id,omitempty" doc:"A department id of this workspace; empty clears it"`
	Active          *bool          `json:"active,omitempty"`
	CustomerVisible *bool          `json:"customer_visible,omitempty"`
	Position        *int           `json:"position,omitempty"`
	SvcFormSchema   *SvcFormSchema `json:"schema,omitempty" doc:"A changed form is saved as a new version"`
	Summary         string         `json:"summary,omitempty" maxLength:"300"`
}

// Register adds the administration of the service catalog and the employees' view of a request.
func Register(d *deps.Deps, api huma.API) {
	registerGrants(api, d)
	huma.Register(api, huma.Operation{OperationID: "import-service-catalog", Method: http.MethodPost, Path: "/v1/service-catalogs/import", DefaultStatus: 201,
		Summary: "Import a reference catalog", Description: "Every import is a new version; forms keep the version they were published against.", Tags: tags},
		func(ctx context.Context, in *struct{ Body SvcCatalogBundle }) (*struct{ Body catalogRow }, error) {
			p, err := requireAdmin(ctx, true)
			if err != nil {
				return nil, err
			}
			if err := in.Body.check(); err != nil {
				return nil, httpx.Validation(err.Error())
			}
			var v int
			if err := d.DB.Tx(ctx, func(tx pgx.Tx) (err error) { v, err = importCatalog(ctx, tx, p, in.Body); return }); err != nil {
				return nil, httpx.Wrap(conflict(err))
			}
			rows, err := listCatalogs(ctx, d, p.WorkspaceID, in.Body.Key, v)
			if err != nil || len(rows) == 0 {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body catalogRow }{rows[0]}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "list-service-catalogs", Method: http.MethodGet, Path: "/v1/service-catalogs",
		Summary: "List reference catalogs", Tags: tags},
		func(ctx context.Context, in *struct{}) (*struct{ Body httpx.Page[catalogRow] }, error) {
			p, err := requireAdmin(ctx, false)
			if err != nil {
				return nil, err
			}
			rows, err := listCatalogs(ctx, d, p.WorkspaceID, "", 0)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body httpx.Page[catalogRow] }{httpx.Page[catalogRow]{Data: rows}}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "import-service-definitions", Method: http.MethodPost, Path: "/v1/service-definitions/import",
		Summary: "Import request types", Description: "Creates or updates by slug. A form that changed becomes a new version.", Tags: tags},
		func(ctx context.Context, in *struct {
			Body struct {
				Definitions []SvcDefinitionBundle `json:"definitions" minItems:"1" maxItems:"50"`
			}
		}) (*struct {
			Body httpx.Page[SvcServiceDefinition]
		}, error) {
			p, err := requireAdmin(ctx, true)
			if err != nil {
				return nil, err
			}
			var out []SvcServiceDefinition
			if err := d.DB.Tx(ctx, func(tx pgx.Tx) error {
				if err := lockImports(ctx, tx, p.WorkspaceID); err != nil {
					return err
				}
				for _, b := range in.Body.Definitions {
					def, err := upsertDefinition(ctx, tx, p, b)
					if err != nil {
						return err
					}
					def.Form = nil
					out = append(out, def)
				}
				return nil
			}); err != nil {
				return nil, httpx.Wrap(conflict(err))
			}
			return &struct {
				Body httpx.Page[SvcServiceDefinition]
			}{httpx.Page[SvcServiceDefinition]{Data: out}}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "list-service-definitions", Method: http.MethodGet, Path: "/v1/service-definitions",
		Summary: "List request types", Tags: tags},
		func(ctx context.Context, in *struct{}) (*struct {
			Body httpx.Page[SvcServiceDefinition]
		}, error) {
			p, err := requireAdmin(ctx, false)
			if err != nil {
				return nil, err
			}
			out, err := ListDefinitions(ctx, d.DB.Pool, p.WorkspaceID, false, false)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct {
				Body httpx.Page[SvcServiceDefinition]
			}{httpx.Page[SvcServiceDefinition]{Data: out}}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "get-service-definition", Method: http.MethodGet, Path: "/v1/service-definitions/{id}",
		Summary: "Get a request type with its current form", Tags: tags},
		func(ctx context.Context, in *struct {
			ID string `path:"id"`
		}) (*struct{ Body SvcServiceDefinition }, error) {
			p, err := requireAdmin(ctx, false)
			if err != nil {
				return nil, err
			}
			id, err := hd.ParseID(in.ID, "Request type")
			if err != nil {
				return nil, err
			}
			def, err := DefinitionByID(ctx, d.DB.Pool, p.WorkspaceID, id)
			if db.IsNotFound(err) {
				return nil, httpx.NotFound("Request type")
			}
			return &struct{ Body SvcServiceDefinition }{def}, httpx.Wrap(err)
		})

	huma.Register(api, huma.Operation{OperationID: "update-service-definition", Method: http.MethodPatch, Path: "/v1/service-definitions/{id}",
		Summary: "Change a request type", Description: "Name, department, availability and, as a new version, the form.", Tags: tags},
		func(ctx context.Context, in *struct {
			ID   string `path:"id"`
			Body defPatch
		}) (*struct{ Body SvcServiceDefinition }, error) {
			p, err := requireAdmin(ctx, true)
			if err != nil {
				return nil, err
			}
			id, err := hd.ParseID(in.ID, "Request type")
			if err != nil {
				return nil, err
			}
			var out SvcServiceDefinition
			err = d.DB.Tx(ctx, func(tx pgx.Tx) error {
				cur, err := scanDef(tx.QueryRow(ctx, defSelect+` WHERE d.workspace_id = $1 AND d.id = $2 FOR UPDATE OF d`, p.WorkspaceID, id))
				if db.IsNotFound(err) {
					return httpx.NotFound("Request type")
				}
				if err != nil {
					return err
				}
				b := in.Body
				if b.Name != nil {
					if cur.Name = strings.Join(strings.Fields(*b.Name), " "); cur.Name == "" {
						return httpx.Validation("A name is required.")
					}
				}
				if b.Description != nil {
					cur.Description = *b.Description
				}
				if b.TeamID != nil {
					cur.TeamID = nil
					if *b.TeamID != "" {
						tid, err := hd.ParseID(*b.TeamID, "Department")
						if err != nil {
							return err
						}
						var ok bool
						if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM teams WHERE workspace_id = $1 AND id = $2)`, p.WorkspaceID, tid).Scan(&ok); err != nil {
							return err
						}
						if !ok {
							return httpx.NotFound("Department")
						}
						cur.TeamID = &tid
					}
				}
				if b.Active != nil {
					cur.Active = *b.Active
				}
				if b.CustomerVisible != nil {
					cur.CustomerVisible = *b.CustomerVisible
				}
				if b.Position != nil {
					cur.Position = *b.Position
				}
				if _, err := tx.Exec(ctx, `UPDATE service_definitions SET name=$3, description=$4, team_id=$5, active=$6, customer_visible=$7, position=$8, updated_at=now()
					WHERE workspace_id=$1 AND id=$2`, p.WorkspaceID, id, cur.Name, cur.Description, cur.TeamID, cur.Active, cur.CustomerVisible, cur.Position); err != nil {
					return err
				}
				if b.SvcFormSchema != nil {
					if err := b.SvcFormSchema.Check(); err != nil {
						return httpx.Validation(err.Error())
					}
					cat := NewCatalog(nil, nil)
					if cur.CatalogID != nil {
						if cat, err = LoadCatalog(ctx, tx, p.WorkspaceID, cur.CatalogID, ""); err != nil {
							return err
						}
					}
					if err := referenceErrors(*b.SvcFormSchema, cat); err != nil {
						return httpx.Validation(err.Error())
					}
					if !sameSchema(cur.Form, b.SvcFormSchema) {
						if _, err := SaveVersion(ctx, tx, p.WorkspaceID, id, *b.SvcFormSchema, cur.CatalogID, b.Summary, p.ActorUserID()); err != nil {
							return err
						}
					}
				}
				if err := audit.Log(ctx, tx, p, p.WorkspaceID, "service_definition.updated", "service_definition", &id, map[string]any{"slug": cur.Slug, "schema_changed": b.SvcFormSchema != nil}); err != nil {
					return err
				}
				out, err = DefinitionByID(ctx, tx, p.WorkspaceID, id)
				return err
			})
			return &struct{ Body SvcServiceDefinition }{out}, httpx.Wrap(err)
		})

	huma.Register(api, huma.Operation{OperationID: "get-ticket-service-request", Method: http.MethodGet, Path: "/v1/tickets/{id}/service-request",
		Summary: "The structured request behind a ticket", Description: "Labelled values as submitted; sensitive ones are masked.", Tags: tags},
		func(ctx context.Context, in *struct {
			ID string `path:"id"`
		}) (*struct{ Body *SvcStoredRequest }, error) {
			p, err := auth.RequireWorkspace(ctx, auth.RoleViewer, auth.ScopeTicketsRead)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			id, err := hd.ParseID(in.ID, "Ticket")
			if err != nil {
				return nil, err
			}
			if _, err := domain.LoadReadableTicket(ctx, d.DB.Pool, p, id); err != nil {
				return nil, httpx.Wrap(err)
			}
			var r SvcStoredRequest
			if p.Kind == auth.KindUser && !p.Assistant && !p.ViaAssistant && p.GrantID == uuid.Nil && p.Role != auth.RoleViewer {
				if _, verr := domain.LoadVisibleTicket(ctx, d.DB.Pool, p, id); verr == nil {
					if r.CanReveal, err = canReveal(ctx, d.DB.Pool, p); err != nil {
						return nil, httpx.Wrap(err)
					}
				}
			}
			var raw []byte
			var sealed []byte
			err = d.DB.Pool.QueryRow(ctx, `SELECT definition_id, definition_name, version, display, sensitive_enc IS NOT NULL, created_at
				FROM service_requests WHERE workspace_id = $1 AND ticket_id = $2`, p.WorkspaceID, id).Scan(&r.DefinitionID, &r.DefinitionName, &r.Version, &raw, &r.HasSensitive, &r.CreatedAt)
			_ = sealed
			if db.IsNotFound(err) {
				return &struct{ Body *SvcStoredRequest }{nil}, nil
			}
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			_ = json.Unmarshal(raw, &r.SvcRequestDisplay)
			// A request without groups is an empty list on the wire, never null.
			if r.SvcRequestDisplay.Rows == nil {
				r.SvcRequestDisplay.Rows = []SvcDisplayRow{}
			}
			if r.SvcRequestDisplay.Tables == nil {
				r.SvcRequestDisplay.Tables = []SvcDisplayTable{}
			}
			return &struct{ Body *SvcStoredRequest }{&r}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "reveal-ticket-service-request", Method: http.MethodPost, Path: "/v1/tickets/{id}/service-request/reveal",
		Summary: "Reveal a request's sensitive values", Description: "Only for someone who may change the ticket, never a read-only view; every reveal is audit-logged.", Tags: tags},
		func(ctx context.Context, in *struct {
			ID string `path:"id"`
		}) (*struct {
			Body struct {
				Values map[string]string `json:"values"`
			}
		}, error) {
			p, err := auth.RequireWorkspace(ctx, auth.RoleAgent, auth.ScopeTicketsWrite)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			// Personal data goes to a person, not to an API key, an AI client or the assistant.
			if p.Kind != auth.KindUser || p.Assistant || p.ViaAssistant || p.GrantID != uuid.Nil {
				return nil, httpx.Forbidden()
			}
			id, err := hd.ParseID(in.ID, "Ticket")
			if err != nil {
				return nil, err
			}
			out := &struct {
				Body struct {
					Values map[string]string `json:"values"`
				}
			}{}
			out.Body.Values = map[string]string{}
			err = d.DB.Tx(ctx, func(tx pgx.Tx) error {
				// LoadVisibleTicket: the visibility of a write, which a global reader does not have.
				if _, err := domain.LoadVisibleTicket(ctx, tx, p, id); err != nil {
					return err
				}
				if ok, err := canReveal(ctx, tx, p); err != nil {
					return err
				} else if !ok {
					return httpx.Forbidden()
				}
				var sealed []byte
				if err := tx.QueryRow(ctx, `SELECT sensitive_enc FROM service_requests WHERE workspace_id = $1 AND ticket_id = $2`, p.WorkspaceID, id).Scan(&sealed); err != nil {
					if db.IsNotFound(err) {
						return httpx.NotFound("Request")
					}
					return err
				}
				if sealed == nil {
					return nil
				}
				// Counted in Postgres, so the bound holds across every instance of the API.
				if !d.Limiter.Shared(ctx, "svcreq:reveal:"+p.WorkspaceID.String()+":"+p.UserID.String(), revealsPerHour, time.Hour) {
					return httpx.E(http.StatusTooManyRequests, "rate_limited", "Too many reveals. Try again later.")
				}
				if err := d.Box.OpenJSON(sealed, &out.Body.Values); err != nil {
					return err
				}
				keys := make([]string, 0, len(out.Body.Values))
				for k := range out.Body.Values {
					keys = append(keys, k)
				}
				return audit.Log(ctx, tx, p, p.WorkspaceID, "service_request.sensitive_revealed", "ticket", &id, map[string]any{"fields": keys})
			})
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return out, nil
		})
}

func listCatalogs(ctx context.Context, d *deps.Deps, wid uuid.UUID, key string, version int) ([]catalogRow, error) {
	rows, err := d.DB.Pool.Query(ctx, `SELECT c.key, c.version, c.label, c.provenance, c.created_at,
		COALESCE((SELECT jsonb_object_agg(kind, n) FROM (SELECT kind, count(*) AS n FROM service_catalog_items WHERE catalog_id = c.id GROUP BY kind) k), '{}')
		FROM service_catalogs c WHERE c.workspace_id = $1 AND ($2 = '' OR c.key = $2) AND ($3 = 0 OR c.version = $3) ORDER BY c.key, c.version DESC`, wid, key, version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []catalogRow{}
	for rows.Next() {
		var r catalogRow
		var prov, counts []byte
		if err := rows.Scan(&r.Key, &r.Version, &r.Label, &prov, &r.CreatedAt, &counts); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(prov, &r.Provenance)
		_ = json.Unmarshal(counts, &r.Counts)
		out = append(out, r)
	}
	return out, rows.Err()
}
