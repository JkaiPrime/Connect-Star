package svcreq

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/db"
)

// Definition is a request type with the schema of its current version.
type SvcServiceDefinition struct {
	ID              uuid.UUID      `json:"id"`
	Slug            string         `json:"slug"`
	Name            string         `json:"name"`
	Description     string         `json:"description"`
	TeamID          *uuid.UUID     `json:"team_id"`
	Active          bool           `json:"active"`
	CustomerVisible bool           `json:"customer_visible"`
	Position        int            `json:"position"`
	Version         int            `json:"version"`
	CatalogID       *uuid.UUID     `json:"catalog_id,omitempty"`
	Form            *SvcFormSchema `json:"schema,omitempty"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

const defSelect = `SELECT d.id, d.slug, d.name, d.description, d.team_id, d.active, d.customer_visible, d.position, d.current_version,
	v.catalog_id, v.schema, d.updated_at
	FROM service_definitions d LEFT JOIN service_definition_versions v ON v.definition_id = d.id AND v.version = d.current_version`

func scanDef(row pgx.Row) (SvcServiceDefinition, error) {
	var d SvcServiceDefinition
	var raw []byte
	if err := row.Scan(&d.ID, &d.Slug, &d.Name, &d.Description, &d.TeamID, &d.Active, &d.CustomerVisible, &d.Position, &d.Version, &d.CatalogID, &raw, &d.UpdatedAt); err != nil {
		return d, err
	}
	if raw != nil {
		d.Form = &SvcFormSchema{}
		if err := json.Unmarshal(raw, d.Form); err != nil {
			return d, err
		}
	}
	return d, nil
}

// DefinitionByID loads a definition of the workspace with its current schema.
func DefinitionByID(ctx context.Context, q db.Querier, wid, id uuid.UUID) (SvcServiceDefinition, error) {
	return scanDef(q.QueryRow(ctx, defSelect+` WHERE d.workspace_id = $1 AND d.id = $2`, wid, id))
}

// DefinitionBySlug loads a definition by its stable slug.
func DefinitionBySlug(ctx context.Context, q db.Querier, wid uuid.UUID, slug string) (SvcServiceDefinition, error) {
	return scanDef(q.QueryRow(ctx, defSelect+` WHERE d.workspace_id = $1 AND d.slug = $2`, wid, slug))
}

// Offered is a definition a customer may start: active, visible, with a published version.
func (d SvcServiceDefinition) Offered() bool {
	return d.Active && d.CustomerVisible && d.Form != nil && d.Version > 0
}

// ListDefinitions returns the workspace's definitions, with schemas only when withSchema.
func ListDefinitions(ctx context.Context, q db.Querier, wid uuid.UUID, offeredOnly, withSchema bool) ([]SvcServiceDefinition, error) {
	where := ""
	if offeredOnly {
		where = ` AND d.active AND d.customer_visible AND d.current_version > 0`
	}
	rows, err := q.Query(ctx, defSelect+` WHERE d.workspace_id = $1`+where+` ORDER BY d.position, d.name`, wid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SvcServiceDefinition{}
	for rows.Next() {
		d, err := scanDef(rows)
		if err != nil {
			return nil, err
		}
		if !withSchema {
			d.Form = nil
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// SaveVersion adds the next immutable version of a definition's form and makes it current.
func SaveVersion(ctx context.Context, tx pgx.Tx, wid, id uuid.UUID, s SvcFormSchema, catalogID *uuid.UUID, summary string, by *uuid.UUID) (int, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return 0, err
	}
	var v int
	if err := tx.QueryRow(ctx, `UPDATE service_definitions SET current_version = current_version + 1, updated_at = now()
		WHERE workspace_id = $1 AND id = $2 RETURNING current_version`, wid, id).Scan(&v); err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO service_definition_versions (workspace_id, definition_id, version, schema, catalog_id, summary, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, wid, id, v, raw, catalogID, summary, by)
	return v, err
}

// CatalogFor loads the catalog a definition's current version was published against.
func CatalogFor(ctx context.Context, q db.Querier, wid uuid.UUID, d SvcServiceDefinition) (*Catalog, error) {
	if d.CatalogID == nil {
		return NewCatalog(nil, nil), nil
	}
	return LoadCatalog(ctx, q, wid, d.CatalogID, "")
}
