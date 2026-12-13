package svcreq

import (
	"fmt"
	"maps"
	"math"
	"net/mail"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// FieldErr names a field by path (acquirers.0.authorizer) and a stable code. The value that failed
// is never echoed.
type FieldIssue struct{ Path, Code string }

// Row, Table and Display are the labelled snapshot of a submission that employees read.
type SvcDisplayRow struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Value  string `json:"value"`
	Masked bool   `json:"masked,omitempty"`
}
type SvcDisplayTable struct {
	Key     string     `json:"key"`
	Label   string     `json:"label"`
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
}
type SvcRequestDisplay struct {
	Rows   []SvcDisplayRow   `json:"rows"`
	Tables []SvcDisplayTable `json:"tables"`
}

// Result is a validated submission. Clean holds what is stored in the clear; Sensitive holds
// the values stored sealed, by path.
type ValidationResult struct {
	Clean             map[string]any
	Sensitive         map[string]string
	SvcRequestDisplay SvcRequestDisplay
}

// Validate checks values against the schema and the catalog. Hidden fields are dropped; a visible
// required field must be present; catalog choices must be allowed for the chosen product.
func Validate(s SvcFormSchema, cat *Catalog, in map[string]any) (ValidationResult, []FieldIssue) {
	v := &validator{cat: cat, res: ValidationResult{Clean: map[string]any{}, Sensitive: map[string]string{}}}
	if s.Product != "" {
		// The product comes from the definition, never from the browser; anything else is refused.
		if got, ok := in["product"]; ok && str(got) != s.Product {
			return ValidationResult{}, []FieldIssue{{"product", "unsupported"}}
		}
		in = maps.Clone(in)
		in["product"] = s.Product
		label := s.Product
		if it, ok := cat.SvcCatalogItem("product", s.Product); ok {
			label = it.Label
		}
		v.res.Clean["product"] = s.Product
		v.res.SvcRequestDisplay.Rows = append(v.res.SvcRequestDisplay.Rows, SvcDisplayRow{Key: "product", Label: "Produto", Value: label})
	}
	v.fields(s.Fields, in, in, "", v.res.Clean)
	if len(v.errs) > 0 {
		return ValidationResult{}, v.errs
	}
	return v.res, nil
}

type validator struct {
	cat  *Catalog
	res  ValidationResult
	errs []FieldIssue
}

func (v *validator) fail(path, code string) { v.errs = append(v.errs, FieldIssue{path, code}) }

func str(x any) string {
	switch t := x.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return strconv.FormatInt(int64(t), 10)
		}
	case bool:
		return strconv.FormatBool(t)
	}
	return ""
}

// cond reads the referenced scalar: "/key" is top-level, any other name a sibling.
func cond(c *SvcFieldCond, top, row map[string]any) bool {
	src := row
	name := c.SvcFormField
	if strings.HasPrefix(name, "/") {
		src, name = top, name[1:]
	}
	return slices.Contains(c.In, str(src[name]))
}

func all(cs []SvcFieldCond, top, row map[string]any) bool {
	for i := range cs {
		if !cond(&cs[i], top, row) {
			return false
		}
	}
	return true
}

func (v *validator) fields(fs []SvcFormField, top, row map[string]any, prefix string, out map[string]any) {
	for _, f := range fs {
		path := prefix + f.Key
		if !all(f.VisibleIf, top, row) {
			continue
		}
		if f.Type == TIdentifier {
			v.identifier(f, fs, row, path, out)
			continue
		}
		required := f.Required || (f.RequiredIf != nil && cond(f.RequiredIf, top, row))
		raw, present := row[f.Key]
		if f.Type == TGroup {
			v.group(f, top, raw, required, path, out)
			continue
		}
		val := str(raw)
		if !present || val == "" {
			if required {
				v.fail(path, "required")
			}
			continue
		}
		clean, label, ok := v.scalar(f, val, raw, top, row, path)
		if !ok {
			continue
		}
		if sensitive(f) {
			v.res.Sensitive[path] = clean
			continue
		}
		out[f.Key] = clean
		if prefix == "" {
			v.res.SvcRequestDisplay.Rows = append(v.res.SvcRequestDisplay.Rows, SvcDisplayRow{Key: f.Key, Label: f.Label, Value: label})
		}
	}
	if prefix == "" {
		v.maskedRows(fs, row)
	}
}

// maskedRows adds the masked display row for each sensitive top-level field that was filled.
func (v *validator) maskedRows(fs []SvcFormField, row map[string]any) {
	for _, f := range fs {
		if _, ok := v.res.Sensitive[f.Key]; ok && sensitive(f) && all(f.VisibleIf, row, row) {
			m := "••••"
			if f.Type == TCPF {
				m = MaskCPF(v.res.Sensitive[f.Key])
			}
			v.res.SvcRequestDisplay.Rows = append(v.res.SvcRequestDisplay.Rows, SvcDisplayRow{Key: f.Key, Label: f.Label, Value: m, Masked: true})
		}
	}
}

func (v *validator) scalar(f SvcFormField, val string, raw any, top, row map[string]any, path string) (clean, label string, ok bool) {
	maxLen := f.MaxLength
	switch f.Type {
	case TText:
		if maxLen == 0 {
			maxLen = 200
		}
	case TLongText:
		if maxLen == 0 {
			maxLen = 2000
		}
	}
	bad := func(code string) (string, string, bool) { v.fail(path, code); return "", "", false }
	if utf8.RuneCountInString(val) > max(maxLen, 200) && f.Type != TLongText {
		return bad("too_long")
	}
	if f.Type == TLongText && utf8.RuneCountInString(val) > max(maxLen, 1) {
		return bad("too_long")
	}
	if re, err := compile(f.Pattern); f.Pattern != "" && (err != nil || !re.MatchString(val)) {
		return bad("invalid")
	}
	switch f.Type {
	case TText, TLongText:
		return val, val, true
	case TInteger:
		n, err := strconv.Atoi(val)
		if err != nil || (f.Min != nil && n < *f.Min) || (f.Max != nil && n > *f.Max) || n > 1_000_000_000 {
			return bad("out_of_range")
		}
		if f.Min == nil && n < 0 {
			return bad("out_of_range")
		}
		return strconv.Itoa(n), strconv.Itoa(n), true
	case TCNPJ:
		n := NormalizeCNPJ(val)
		if !ValidCNPJ(n) {
			return bad("invalid_cnpj")
		}
		return n, FormatCNPJ(n), true
	case TCPF:
		n := NormalizeDigits(val)
		if !ValidCPF(n) {
			return bad("invalid_cpf")
		}
		return n, MaskCPF(n), true
	case TEmail:
		a, err := mail.ParseAddress(val)
		if err != nil || a.Address != val || len(val) > 254 || !strings.Contains(val[strings.LastIndex(val, "@"):], ".") {
			return bad("invalid_email")
		}
		return strings.ToLower(val), strings.ToLower(val), true
	case TPhone:
		d := NormalizeDigits(val)
		if !ValidPhone(d) {
			return bad("invalid_phone")
		}
		return d, d, true
	case TMonth:
		if !monthRE.MatchString(val) {
			return bad("invalid_month")
		}
		return val, val, true
	case TSelect:
		if f.Catalog != nil {
			return v.catalogValue(f, val, top, row, path)
		}
		for _, o := range f.Options {
			if o.Value == val {
				return val, o.Label, true
			}
		}
		return bad("unknown_option")
	case TCatalog:
		return v.catalogValue(f, val, top, row, path)
	}
	return bad("invalid")
}

var monthRE = regexp.MustCompile(`^20[0-9]{2}-(0[1-9]|1[0-2])$`)

var (
	reMu    sync.Mutex
	reCache = map[string]*regexp.Regexp{}
)

// sensitive: a CPF is always stored sealed and shown masked, whatever the form says.
func sensitive(f SvcFormField) bool { return f.Sensitive || f.Type == TCPF }

// compile caches anchored patterns; one that does not compile, is not anchored or is long is refused, not a panic.
func compile(p string) (*regexp.Regexp, error) {
	reMu.Lock()
	defer reMu.Unlock()
	if r, ok := reCache[p]; ok {
		return r, nil
	}
	if len(p) == 0 || len(p) > 200 || p[0] != '^' || p[len(p)-1] != '$' {
		return nil, fmt.Errorf("pattern must be anchored, at most 200 characters")
	}
	r, err := regexp.Compile(p)
	if err != nil {
		return nil, err
	}
	if len(reCache) >= 512 {
		reCache = map[string]*regexp.Regexp{}
	}
	reCache[p] = r
	return r, nil
}

func (v *validator) catalogValue(f SvcFormField, val string, top, row map[string]any, path string) (string, string, bool) {
	it, ok := v.cat.SvcCatalogItem(f.Catalog.Kind, val)
	if !ok {
		v.fail(path, "unknown_option")
		return "", "", false
	}
	product := ""
	if pf := f.Catalog.ProductField; pf != "" {
		product = str(top[pf])
		if row != nil && row[pf] != nil {
			product = str(row[pf])
		}
	}
	with := ""
	if f.Catalog.WithField != "" {
		with = str(row[f.Catalog.WithField])
	}
	if (f.Catalog.WithField != "" && with == "") || !v.cat.Allowed(*f.Catalog, it, product, with) {
		v.fail(path, "not_allowed")
		return "", "", false
	}
	return it.Code, it.Label, true
}

// identifier reads an identifier field only when the chosen catalog item lists its key under "identifiers":
// the item's metadata, not the form, says which identifiers an authorizer needs. An empty pattern means
// any non-blank string; values stay strings, so leading zeros survive.
func (v *validator) identifier(f SvcFormField, siblings []SvcFormField, row map[string]any, path string, out map[string]any) {
	var ref *SvcFormField
	for i := range siblings {
		if siblings[i].Key == f.IdentifierOf {
			ref = &siblings[i]
		}
	}
	if ref == nil || ref.Catalog == nil {
		return
	}
	it, ok := v.cat.SvcCatalogItem(ref.Catalog.Kind, str(row[ref.Key]))
	if !ok {
		return
	}
	rules, _ := it.Attrs["identifiers"].(map[string]any)
	pat, applies := rules[f.Key].(string)
	if !applies {
		return
	}
	val := strings.TrimSpace(str(row[f.Key]))
	if val == "" {
		v.fail(path, "required")
		return
	}
	if len(val) > 80 {
		v.fail(path, "invalid")
		return
	}
	if pat != "" {
		if re, err := compile(pat); err != nil || !re.MatchString(val) {
			v.fail(path, "invalid")
			return
		}
	}
	out[f.Key] = val
	if !strings.Contains(path, ".") {
		label := f.Label
		if labels, _ := it.Attrs["identifier_labels"].(map[string]any); labels != nil {
			if l, ok := labels[f.Key].(string); ok && l != "" {
				label = l
			}
		}
		v.res.SvcRequestDisplay.Rows = append(v.res.SvcRequestDisplay.Rows, SvcDisplayRow{Key: f.Key, Label: label, Value: val})
	}
}

func (v *validator) group(f SvcFormField, top map[string]any, raw any, required bool, path string, out map[string]any) {
	rows, _ := raw.([]any)
	if len(rows) == 0 {
		if required || f.MinRows > 0 {
			v.fail(path, "required")
		}
		return
	}
	if (f.MaxRows > 0 && len(rows) > f.MaxRows) || len(rows) > 200 || (f.MinRows > 0 && len(rows) < f.MinRows) {
		v.fail(path, "out_of_range")
		return
	}
	var clean []map[string]any
	seen := map[string]bool{}
	tab := SvcDisplayTable{Key: f.Key, Label: f.Label}
	for _, c := range f.Fields {
		tab.Columns = append(tab.Columns, c.Label)
	}
	for i, r := range rows {
		m, ok := r.(map[string]any)
		if !ok {
			v.fail(fmt.Sprintf("%s.%d", path, i), "invalid")
			continue
		}
		cm := map[string]any{}
		v.fields(f.Fields, top, m, fmt.Sprintf("%s.%d.", path, i), cm)
		if f.UniqueBy != "" {
			k := str(cm[f.UniqueBy])
			if k != "" && seen[k] {
				v.fail(fmt.Sprintf("%s.%d.%s", path, i, f.UniqueBy), "duplicate")
			}
			seen[k] = true
		}
		clean = append(clean, cm)
		cells := make([]string, len(f.Fields))
		for j, c := range f.Fields {
			cells[j] = v.cell(c, cm, fmt.Sprintf("%s.%d.%s", path, i, c.Key))
		}
		tab.Rows = append(tab.Rows, cells)
	}
	out[f.Key] = clean
	v.res.SvcRequestDisplay.Tables = append(v.res.SvcRequestDisplay.Tables, tab)
}

// cell is the label of one value in a group row: catalog and select choices show their label.
func (v *validator) cell(c SvcFormField, row map[string]any, path string) string {
	if raw, sealed := v.res.Sensitive[path]; sealed {
		if c.Type == TCPF {
			return MaskCPF(raw)
		}
		return "••••"
	}
	val := str(row[c.Key])
	switch {
	case val == "":
		return "—"
	case c.Type == TCatalog || (c.Type == TSelect && c.Catalog != nil):
		if it, ok := v.cat.SvcCatalogItem(c.Catalog.Kind, val); ok {
			return it.Label
		}
	case c.Type == TSelect:
		for _, o := range c.Options {
			if o.Value == val {
				return o.Label
			}
		}
	case c.Type == TCNPJ:
		return FormatCNPJ(val)
	}
	return val
}

// Summary is the plain-text body of a request's first message: labelled values only, sensitive
// ones masked, nothing the customer did not choose to show.
func Summary(name string, d SvcRequestDisplay) string {
	var b strings.Builder
	b.WriteString(name + "\n")
	for _, r := range d.Rows {
		fmt.Fprintf(&b, "\n%s: %s", r.Label, r.Value)
	}
	for _, t := range d.Tables {
		fmt.Fprintf(&b, "\n\n%s (%d)", t.Label, len(t.Rows))
		for _, r := range t.Rows {
			b.WriteString("\n- " + strings.Join(r, " · "))
		}
	}
	return b.String()
}
