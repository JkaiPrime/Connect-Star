package svcreq

import (
	"fmt"
	"regexp"
	"slices"
)

// Field types. group holds repeated rows of Fields; catalog is one code of a reference catalog.
const (
	TText       = "text"
	TLongText   = "long_text"
	TInteger    = "integer"
	TSelect     = "select"
	TCNPJ       = "cnpj"
	TCPF        = "cpf"
	TEmail      = "email"
	TPhone      = "phone"
	TMonth      = "month"
	TCatalog    = "catalog"
	TIdentifier = "identifier"
	TGroup      = "group"
)

// Schema is one immutable version of a form.
type SvcFormSchema struct {
	Notice string         `json:"notice,omitempty" maxLength:"1000"`
	Fields []SvcFormField `json:"fields" minItems:"1" maxItems:"40"`
	// Product pins the TEF product of a form that serves one: the server supplies it from this trusted
	// definition, the customer chooses nothing, and a submitted product that differs is refused.
	Product string `json:"product,omitempty" pattern:"^[A-Z0-9_]{1,20}$"`
}

// Field is one question. Keys are stable identifiers: submitted values and history use them.
type SvcFormField struct {
	Key       string           `json:"key" pattern:"^[a-z][a-z0-9_]{0,39}$"`
	Label     string           `json:"label" minLength:"1" maxLength:"120"`
	Type      string           `json:"type" enum:"text,long_text,integer,select,cnpj,cpf,email,phone,month,catalog,identifier,group"`
	Help      string           `json:"help,omitempty" maxLength:"300"`
	Required  bool             `json:"required,omitempty"`
	Sensitive bool             `json:"sensitive,omitempty" doc:"Stored sealed and shown masked to employees"`
	Options   []SvcFieldOption `json:"options,omitempty" maxItems:"100"`
	// Catalog ties a catalog field to a reference catalog kind. ProductField (a sibling or top-level
	// select field) narrows authorizers to that product; WithField (a sibling in the same row)
	// narrows them to the brand picked there; AllowRemove admits the catalog's "remove" value.
	Catalog    *SvcCatalogRef `json:"catalog,omitempty"`
	VisibleIf  []SvcFieldCond `json:"visible_if,omitempty" maxItems:"4" doc:"All conditions must hold"`
	RequiredIf *SvcFieldCond  `json:"required_if,omitempty"`
	Min        *int           `json:"min,omitempty"`
	Max        *int           `json:"max,omitempty"`
	MaxLength  int            `json:"max_length,omitempty" maximum:"5000"`
	Pattern    string         `json:"pattern,omitempty" maxLength:"200" doc:"Anchored regular expression"`
	Fields     []SvcFormField `json:"fields,omitempty" maxItems:"12"`
	MinRows    int            `json:"min_rows,omitempty"`
	MaxRows    int            `json:"max_rows,omitempty" maximum:"200"`
	UniqueBy   string         `json:"unique_by,omitempty" doc:"A child key whose value may appear once across rows"`
	// View asks the portal to draw a group as a routing matrix (brands down, one authorizer each) instead of rows.
	View         string `json:"view,omitempty" enum:"routing"`
	IdentifierOf string `json:"identifier_of,omitempty" doc:"identifier fields: the sibling catalog field whose item carries the rule"`
}

type SvcFieldOption struct {
	Value string `json:"value" pattern:"^[A-Za-z0-9_.-]{1,40}$"`
	Label string `json:"label" minLength:"1" maxLength:"120"`
}

type SvcCatalogRef struct {
	Kind         string `json:"kind" pattern:"^[a-z][a-z0-9_]{0,29}$"`
	ProductField string `json:"product_field,omitempty"`
	WithField    string `json:"with_field,omitempty"`
	LinkKind     string `json:"link_kind,omitempty" doc:"The catalog link kind between the WithField item and this one"`
	AllowRemove  bool   `json:"allow_remove,omitempty"`
}

// Cond makes a field depend on a scalar field: it shows (or is required) when that field's
// value is one of In. Field names a sibling, or a top-level field with a "/" prefix.
type SvcFieldCond struct {
	SvcFormField string   `json:"field"`
	In           []string `json:"in" minItems:"1"`
}

var keyRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// Check validates a schema an administrator saves. refs reports whether a catalog kind exists.
func (s SvcFormSchema) Check() error {
	if len(s.Fields) == 0 {
		return fmt.Errorf("the form needs at least one field")
	}
	return checkFields(s.Fields, nil, 0)
}

func checkFields(fs []SvcFormField, parent []SvcFormField, depth int) error {
	seen := map[string]bool{}
	for _, f := range fs {
		if !keyRE.MatchString(f.Key) || f.Label == "" {
			return fmt.Errorf("field %q: key and label are required", f.Key)
		}
		if seen[f.Key] {
			return fmt.Errorf("field %q: duplicate key", f.Key)
		}
		seen[f.Key] = true
		switch f.Type {
		case TText, TLongText, TInteger, TCNPJ, TCPF, TEmail, TPhone, TMonth:
		case TSelect:
			if len(f.Options) == 0 && f.Catalog == nil {
				return fmt.Errorf("field %q: a select needs options or a catalog", f.Key)
			}
		case TCatalog:
			if f.Catalog == nil || f.Catalog.Kind == "" {
				return fmt.Errorf("field %q: a catalog field names its kind", f.Key)
			}
		case TIdentifier:
			if f.IdentifierOf == "" {
				return fmt.Errorf("field %q: an identifier names its catalog field", f.Key)
			}
		case TGroup:
			if depth > 0 || len(f.Fields) == 0 {
				return fmt.Errorf("field %q: a group holds fields and cannot nest", f.Key)
			}
			if err := checkFields(f.Fields, fs, depth+1); err != nil {
				return err
			}
			if f.UniqueBy != "" && !slices.ContainsFunc(f.Fields, func(c SvcFormField) bool { return c.Key == f.UniqueBy }) {
				return fmt.Errorf("field %q: unique_by names no child", f.Key)
			}
		default:
			return fmt.Errorf("field %q: unknown type", f.Key)
		}
		if f.Pattern != "" {
			if f.Pattern[0] != '^' || f.Pattern[len(f.Pattern)-1] != '$' {
				return fmt.Errorf("field %q: a pattern is anchored with ^ and $", f.Key)
			}
			if _, err := regexp.Compile(f.Pattern); err != nil {
				return fmt.Errorf("field %q: invalid pattern", f.Key)
			}
		}
		conds := append([]SvcFieldCond{}, f.VisibleIf...)
		if f.RequiredIf != nil {
			conds = append(conds, *f.RequiredIf)
		}
		for _, c := range conds {
			if c.SvcFormField == "" || len(c.In) == 0 {
				return fmt.Errorf("field %q: a condition names a field and values", f.Key)
			}
		}
		if f.Sensitive && f.Type == TGroup {
			return fmt.Errorf("field %q: sensitivity is set on the fields inside a group", f.Key)
		}
	}
	return nil
}
