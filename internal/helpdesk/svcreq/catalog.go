package svcreq

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/useopendesk/opendesk/internal/db"
)

// Item is one entry of a reference catalog; Attrs are the catalog's own data.
type SvcCatalogItem struct {
	Kind  string         `json:"kind"`
	Code  string         `json:"code"`
	Label string         `json:"label"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// Link relates two items (for example a brand and an authorizer that can serve it).
type SvcCatalogLink struct {
	Kind    string `json:"kind"`
	From    string `json:"from"`
	To      string `json:"to"`
	Product string `json:"product,omitempty"`
	Source  string `json:"source,omitempty"`
}

// Catalog is one loaded version of a reference catalog.
type Catalog struct {
	ID      uuid.UUID
	Key     string
	Version int
	items   map[string]map[string]SvcCatalogItem
	order   map[string][]string
	links   map[string]struct{}
	linksTo map[string]struct{}
}

// NewCatalog indexes items and links.
func NewCatalog(items []SvcCatalogItem, links []SvcCatalogLink) *Catalog {
	c := &Catalog{items: map[string]map[string]SvcCatalogItem{}, order: map[string][]string{}, links: map[string]struct{}{}, linksTo: map[string]struct{}{}}
	for _, it := range items {
		if c.items[it.Kind] == nil {
			c.items[it.Kind] = map[string]SvcCatalogItem{}
		}
		c.items[it.Kind][it.Code] = it
		c.order[it.Kind] = append(c.order[it.Kind], it.Code)
	}
	for _, l := range links {
		c.links[l.Kind+"\x00"+l.From+"\x00"+l.To+"\x00"+l.Product] = struct{}{}
		c.linksTo[l.Kind+"\x00"+l.To+"\x00"+l.Product] = struct{}{}
	}
	return c
}

func (c *Catalog) SvcCatalogItem(kind, code string) (SvcCatalogItem, bool) {
	if c == nil {
		return SvcCatalogItem{}, false
	}
	it, ok := c.items[kind][code]
	return it, ok
}

// Items lists a kind in catalog order.
func (c *Catalog) Items(kind string) []SvcCatalogItem {
	if c == nil {
		return nil
	}
	out := make([]SvcCatalogItem, 0, len(c.order[kind]))
	for _, code := range c.order[kind] {
		out = append(out, c.items[kind][code])
	}
	return out
}

func attrList(it SvcCatalogItem, key string) []string {
	raw, _ := it.Attrs[key].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// Allowed says whether item may be chosen in a catalog field. Without a product everything but
// the "remove" value is open. With one, an item is open when it is marked available for that
// product ("global_products"), or a link ties it to the sibling item (with) for that product.
// A product with no data allows nothing: compatibility is never assumed.
func (c *Catalog) Allowed(ref SvcCatalogRef, it SvcCatalogItem, product, with string) bool {
	if it.Attrs["meaning"] == "remove" {
		return ref.AllowRemove && product != "" && slices.Contains(attrList(it, "remove_products"), product)
	}
	if ref.ProductField == "" {
		return true
	}
	if product == "" {
		return false
	}
	if slices.Contains(attrList(it, "global_products"), product) {
		return true
	}
	if ref.LinkKind == "" {
		return false
	}
	if with != "" {
		_, ok := c.links[ref.LinkKind+"\x00"+with+"\x00"+it.Code+"\x00"+product]
		return ok
	}
	_, ok := c.linksTo[ref.LinkKind+"\x00"+it.Code+"\x00"+product]
	return ok
}

// LoadCatalog loads the latest version of key in a workspace, or the given id.
func LoadCatalog(ctx context.Context, q db.Querier, wid uuid.UUID, id *uuid.UUID, key string) (*Catalog, error) {
	c := &Catalog{}
	var err error
	if id != nil {
		err = q.QueryRow(ctx, `SELECT id, key, version FROM service_catalogs WHERE workspace_id = $1 AND id = $2`, wid, *id).Scan(&c.ID, &c.Key, &c.Version)
	} else {
		err = q.QueryRow(ctx, `SELECT id, key, version FROM service_catalogs WHERE workspace_id = $1 AND key = $2 ORDER BY version DESC LIMIT 1`, wid, key).Scan(&c.ID, &c.Key, &c.Version)
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `SELECT kind, code, label, attrs FROM service_catalog_items WHERE catalog_id = $1 ORDER BY kind, position, code`, c.ID)
	if err != nil {
		return nil, err
	}
	var items []SvcCatalogItem
	for rows.Next() {
		var it SvcCatalogItem
		var raw []byte
		if err := rows.Scan(&it.Kind, &it.Code, &it.Label, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal(raw, &it.Attrs)
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	lr, err := q.Query(ctx, `SELECT kind, from_code, to_code, product, source FROM service_catalog_links WHERE catalog_id = $1`, c.ID)
	if err != nil {
		return nil, err
	}
	defer lr.Close()
	var links []SvcCatalogLink
	for lr.Next() {
		var l SvcCatalogLink
		if err := lr.Scan(&l.Kind, &l.From, &l.To, &l.Product, &l.Source); err != nil {
			return nil, err
		}
		links = append(links, l)
	}
	if err := lr.Err(); err != nil {
		return nil, err
	}
	n := NewCatalog(items, links)
	n.ID, n.Key, n.Version = c.ID, c.Key, c.Version
	return n, nil
}

// linksList is for tests.
func (c *Catalog) linksList() []SvcCatalogLink {
	var out []SvcCatalogLink
	for k := range c.links {
		p := strings.Split(k, "\x00")
		out = append(out, SvcCatalogLink{Kind: p[0], From: p[1], To: p[2], Product: p[3]})
	}
	slices.SortFunc(out, func(a, b SvcCatalogLink) int { return strings.Compare(a.From+a.To, b.From+b.To) })
	return out
}
