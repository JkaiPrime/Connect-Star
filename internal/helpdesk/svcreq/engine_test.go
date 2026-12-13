package svcreq

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type bundle struct {
	Items []SvcCatalogItem `json:"items"`
	Links []SvcCatalogLink `json:"links"`
}

func load(t *testing.T) (*Catalog, map[string]SvcFormSchema) {
	t.Helper()
	raw, err := os.ReadFile("../../../deploy/tefway/tef-reference-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	var b bundle
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile("../../../deploy/tefway/service-definitions.json")
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Definitions []struct {
			Slug          string        `json:"slug"`
			SvcFormSchema SvcFormSchema `json:"schema"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	m := map[string]SvcFormSchema{}
	for _, x := range d.Definitions {
		if err := x.SvcFormSchema.Check(); err != nil {
			t.Fatalf("%s: %v", x.Slug, err)
		}
		m[x.Slug] = x.SvcFormSchema
	}
	return NewCatalog(b.Items, b.Links), m
}

func codes(errs []FieldIssue) string {
	var s []string
	for _, e := range errs {
		s = append(s, e.Path+":"+e.Code)
	}
	return strings.Join(s, ",")
}

func novo(product string, extra map[string]any) map[string]any {
	in := map[string]any{"request_type": "novo", "product": product, "cnpj": "11.222.333/0001-81", "razao_social": "Loja Ltda", "pdvs": 3.0,
		"responsavel_nome": "Maria Souza", "responsavel_cpf": "529.982.247-25", "responsavel_email": "maria@example.com", "responsavel_telefone": "(11) 91234-5678"}
	for k, v := range extra {
		in[k] = v
	}
	return in
}

func TestCatalogShape(t *testing.T) {
	cat, _ := load(t)
	if n := len(cat.Items("product")); n != 4 {
		t.Fatalf("products: %d", n)
	}
	if len(cat.Items("brand")) != 132 || len(cat.Items("authorizer")) != 104 || len(cat.Items("module")) != 191 {
		t.Fatal("catalog counts changed")
	}
}

func TestCredenciamentoSiTef(t *testing.T) {
	cat, s := load(t)
	in := novo("SITEF", map[string]any{"acquirers": []any{
		map[string]any{"authorizer": "STONE", "estabelecimento": "123456789", "numero_logico": strings.Repeat("a", 32)},
		map[string]any{"authorizer": "CIELO", "estabelecimento": "1234567890", "numero_logico": "212345678"},
		map[string]any{"authorizer": "ADIQ", "numero_logico": "000123"}}, "pdvs_adicionais": 9.0, "acquirers_text": "ignorado"})
	res, errs := Validate(s["credenciamento"], cat, in)
	if len(errs) > 0 {
		t.Fatal(codes(errs))
	}
	if _, ok := res.Clean["pdvs_adicionais"]; ok {
		t.Error("hidden field kept")
	}
	if _, ok := res.Clean["acquirers_text"]; ok {
		t.Error("hidden field kept")
	}
	if res.Sensitive["responsavel_cpf"] != "52998224725" {
		t.Error("cpf not sealed")
	}
	if b, _ := json.Marshal([]any{res.Clean, res.SvcRequestDisplay}); strings.Contains(string(b), "52998224725") || strings.Contains(string(b), "529.982") {
		t.Error("cpf in clear")
	}
	if !strings.Contains(Summary("x", res.SvcRequestDisplay), "•••.•••.•••-25") || strings.Contains(Summary("x", res.SvcRequestDisplay), "529") {
		t.Error("summary masking")
	}
	if res.Clean["cnpj"] != "11222333000181" {
		t.Error("cnpj not normalized")
	}
}

func TestCredenciamentoRejects(t *testing.T) {
	cat, s := load(t)
	for name, c := range map[string]struct {
		in   map[string]any
		want string
	}{
		"missing":    {map[string]any{"request_type": "novo", "product": "SITEF"}, "cnpj:required"},
		"badcnpj":    {novo("SITEF", map[string]any{"cnpj": "11222333000182", "acquirers": []any{map[string]any{"authorizer": "ADIQ", "numero_logico": "000123"}}}), "cnpj:invalid_cnpj"},
		"badcpf":     {novo("SITEF", map[string]any{"responsavel_cpf": "111.111.111-11", "acquirers": []any{map[string]any{"authorizer": "ADIQ", "numero_logico": "000123"}}}), "responsavel_cpf:invalid_cpf"},
		"zeropdv":    {novo("SITEF", map[string]any{"pdvs": 0.0, "acquirers": []any{map[string]any{"authorizer": "ADIQ", "numero_logico": "000123"}}}), "pdvs:out_of_range"},
		"fracpdv":    {novo("SITEF", map[string]any{"pdvs": 2.5, "acquirers": []any{map[string]any{"authorizer": "ADIQ", "numero_logico": "000123"}}}), "pdvs:required"},
		"dup":        {novo("SITEF", map[string]any{"acquirers": []any{map[string]any{"authorizer": "ADIQ", "numero_logico": "000123"}, map[string]any{"authorizer": "ADIQ", "numero_logico": "000123"}}}), "acquirers.1.authorizer:duplicate"},
		"noacq":      {novo("SITEF", nil), "acquirers:required"},
		"stonebad":   {novo("SITEF", map[string]any{"acquirers": []any{map[string]any{"authorizer": "STONE", "estabelecimento": "12", "numero_logico": "x"}}}), "acquirers.0.estabelecimento:invalid,acquirers.0.numero_logico:invalid"},
		"stonemiss":  {novo("SITEF", map[string]any{"acquirers": []any{map[string]any{"authorizer": "STONE"}}}), "acquirers.0.estabelecimento:required,acquirers.0.numero_logico:required"},
		"removeacq":  {novo("SITEF", map[string]any{"acquirers": []any{map[string]any{"authorizer": "NONE"}}}), "acquirers.0.authorizer:not_allowed"},
		"unknownacq": {novo("SITEF", map[string]any{"acquirers": []any{map[string]any{"authorizer": "NOPE"}}}), "acquirers.0.authorizer:unknown_option"},
		"badproduct": {novo("SITEFX", nil), "product:unknown_option"},
		"dtefneeds":  {novo("DTEF", nil), "acquirers_text:required"},
		"badtype":    {map[string]any{"request_type": "reducao", "product": "SITEF", "cnpj": "11222333000181"}, "request_type:unknown_option"},
	} {
		_, errs := Validate(s["credenciamento"], cat, c.in)
		got := codes(errs)
		if !strings.Contains(got, strings.Split(c.want, ",")[0]) || (len(strings.Split(c.want, ",")) > 1 && !strings.Contains(got, strings.Split(c.want, ",")[1])) {
			t.Errorf("%s: got %q want %q", name, got, c.want)
		}
		if strings.Contains(got, "1122") || strings.Contains(got, "111.111") {
			t.Errorf("%s: value echoed", name)
		}
	}
}

func TestOtherProductsAreNotFabricated(t *testing.T) {
	cat, s := load(t)
	for _, p := range []string{"DTEF", "PAYGO", "POS_PIN"} {
		in := novo(p, map[string]any{"acquirers_text": "Cielo e Rede", "acquirers": []any{map[string]any{"authorizer": "ADIQ", "numero_logico": "000123"}}})
		res, errs := Validate(s["credenciamento"], cat, in)
		if len(errs) != 0 {
			t.Fatalf("%s: %s", p, codes(errs))
		}
		if _, ok := res.Clean["acquirers"]; ok {
			t.Errorf("%s: SiTef acquirers accepted for another product", p)
		}
	}
	// Even if a form listed authorizers for these products, nothing is allowed without data.
	if cat.Allowed(SvcCatalogRef{ProductField: "product", LinkKind: "brand_authorizer"}, mustItem(t, cat, "authorizer", "ADIQ"), "DTEF", "") {
		t.Error("SiTef compatibility applied to D-TEF")
	}
}

func mustItem(t *testing.T, c *Catalog, k, code string) SvcCatalogItem {
	it, ok := c.SvcCatalogItem(k, code)
	if !ok {
		t.Fatal(k, code)
	}
	return it
}

func TestAmpliacao(t *testing.T) {
	cat, s := load(t)
	for _, p := range []string{"SITEF", "DTEF", "PAYGO", "POS_PIN"} {
		in := map[string]any{"request_type": "ampliacao", "product": p, "cnpj": "11222333000181", "pdvs_adicionais": 4.0,
			"responsavel_nome": "Maria", "responsavel_email": "m@example.com", "responsavel_telefone": "11912345678", "pdvs": 5.0, "responsavel_cpf": "529.982.247-25"}
		res, errs := Validate(s["credenciamento"], cat, in)
		if len(errs) != 0 {
			t.Fatalf("%s: %s", p, codes(errs))
		}
		if _, ok := res.Clean["pdvs"]; ok || len(res.Sensitive) != 0 {
			t.Error("novo-only fields kept")
		}
	}
	_, errs := Validate(s["credenciamento"], cat, map[string]any{"request_type": "ampliacao", "product": "SITEF", "cnpj": "11222333000181", "pdvs_adicionais": -1.0,
		"responsavel_nome": "M", "responsavel_email": "m@example.com", "responsavel_telefone": "11912345678"})
	if !strings.Contains(codes(errs), "pdvs_adicionais:out_of_range") {
		t.Error(codes(errs))
	}
}

func TestRoteamento(t *testing.T) {
	cat, s := load(t)
	// A brand with an extra authorizer, and one without.
	var extraBrand, extraAuth string
	for _, l := range cat.linksList() {
		extraBrand, extraAuth = l.From, l.To
		break
	}
	ok := map[string]any{"product": "SITEF", "cnpj": "11222333000181", "routes": []any{
		map[string]any{"brand": extraBrand, "authorizer": extraAuth},
		map[string]any{"brand": "VISA_CREDITO", "authorizer": "NONE"},
		map[string]any{"brand": "ELO_CREDITO", "authorizer": "CIELO"}}}
	if _, errs := Validate(s["roteamento-bandeiras"], cat, ok); len(errs) != 0 {
		t.Fatal(codes(errs))
	}
	// A (brand, extra authorizer) pair with no link.
	var nb, na string
	for _, b := range cat.Items("brand") {
		for _, a := range cat.Items("authorizer") {
			if len(attrList(a, "global_products")) == 0 && a.Attrs["meaning"] == nil && !cat.Allowed(SvcCatalogRef{ProductField: "product", LinkKind: "brand_authorizer"}, a, "SITEF", b.Code) {
				nb, na = b.Code, a.Code
			}
		}
	}
	bad := map[string]any{"product": "SITEF", "cnpj": "11222333000181", "routes": []any{map[string]any{"brand": nb, "authorizer": na}}}
	if _, errs := Validate(s["roteamento-bandeiras"], cat, bad); !strings.Contains(codes(errs), "authorizer:not_allowed") {
		t.Errorf("incompatible pair accepted: %q", codes(errs))
	}
}

func TestNumeroLogicoAndBoleto(t *testing.T) {
	cat, s := load(t)
	nl := s["numero-logico"]
	// SiTef is the service's own product: the form has no product field and the server supplies it.
	if nl.Product != "SITEF" || s["roteamento-bandeiras"].Product != "SITEF" {
		t.Fatal("the configuration services are SiTef only")
	}
	for _, f := range nl.Fields {
		if f.Key == "product" {
			t.Fatal("a product selector in the logical number form")
		}
	}
	base := func(auth string, ids map[string]any) map[string]any {
		in := map[string]any{"cnpj": "11222333000181", "authorizer": auth}
		for k, v := range ids {
			in[k] = v
		}
		return in
	}
	// One identifier where the reference asks one: any non-blank string, leading zeros kept.
	res, errs := Validate(nl, cat, base("ADIQ", map[string]any{"numero_logico": "000123"}))
	if len(errs) != 0 || res.Clean["numero_logico"] != "000123" || res.Clean["product"] != "SITEF" {
		t.Fatalf("one identifier: %q %v", codes(errs), res.Clean)
	}
	if _, errs := Validate(nl, cat, base("ADIQ", nil)); codes(errs) != "numero_logico:required" {
		t.Errorf("missing logical: %q", codes(errs))
	}
	// A second identifier is not asked, and a value sent for it is dropped, not stored.
	res, errs = Validate(nl, cat, base("ADIQ", map[string]any{"numero_logico": "0042", "estabelecimento": "999", "terminal_logico": "7"}))
	if len(errs) != 0 || res.Clean["estabelecimento"] != nil || res.Clean["terminal_logico"] != nil {
		t.Fatalf("irrelevant values kept: %q %v", codes(errs), res.Clean)
	}
	// Two identifiers where the reference asks two: PicPay Adquirência (CardSE module M118), each with its own label.
	res, errs = Validate(nl, cat, base("PICPAY_ADQUIRENCIA", map[string]any{"estabelecimento": "00123456", "terminal_logico": "00098765"}))
	if len(errs) != 0 || res.Clean["estabelecimento"] != "00123456" || res.Clean["terminal_logico"] != "00098765" || res.Clean["numero_logico"] != nil {
		t.Fatalf("two identifiers: %q %v", codes(errs), res.Clean)
	}
	labels := map[string]string{}
	for _, r := range res.SvcRequestDisplay.Rows {
		labels[r.Key] = r.Label
	}
	if labels["estabelecimento"] != "Estabelecimento" || labels["terminal_logico"] != "Terminal Lógico" {
		t.Errorf("labels: %v", labels)
	}
	if _, errs := Validate(nl, cat, base("PICPAY_ADQUIRENCIA", map[string]any{"terminal_logico": "1"})); codes(errs) != "estabelecimento:required" {
		t.Errorf("second identifier is required: %q", codes(errs))
	}
	// Formats the AutoConfigSiTEF validator defines for Stone, and only for the authorizers it names.
	stone := map[string]any{"estabelecimento": "000000123", "numero_logico": strings.Repeat("Z", 32)}
	if res, errs := Validate(nl, cat, base("STONE", stone)); len(errs) != 0 || res.Clean["estabelecimento"] != "000000123" {
		t.Fatal(codes(errs))
	}
	if _, errs := Validate(nl, cat, base("STONE", map[string]any{"estabelecimento": "12", "numero_logico": "x"})); !strings.Contains(codes(errs), "estabelecimento:invalid") || !strings.Contains(codes(errs), "numero_logico:invalid") {
		t.Errorf("stone formats: %q", codes(errs))
	}
	// A product other than SiTef is refused, however it arrives; the same value as the service's own is accepted.
	if _, errs := Validate(nl, cat, func() map[string]any {
		in := base("ADIQ", map[string]any{"numero_logico": "1"})
		in["product"] = "DTEF"
		return in
	}()); codes(errs) != "product:unsupported" {
		t.Errorf("manipulated product: %q", codes(errs))
	}
	if _, errs := Validate(nl, cat, func() map[string]any {
		in := base("ADIQ", map[string]any{"numero_logico": "1"})
		in["product"] = "SITEF"
		return in
	}()); len(errs) != 0 {
		t.Errorf("own product: %q", codes(errs))
	}
	if _, errs := Validate(s["segunda-via-boleto"], cat, map[string]any{"cnpj": "11222333000181", "referencia": "2026-13"}); !strings.Contains(codes(errs), "referencia:invalid_month") {
		t.Error(codes(errs))
	}
	if _, errs := Validate(s["segunda-via-boleto"], cat, map[string]any{"cnpj": "11222333000181", "referencia": "2026-11"}); len(errs) != 0 {
		t.Error(codes(errs))
	}
}

func TestMultibrandOnlyForSiTefNewCredentialing(t *testing.T) {
	cat, s := load(t)
	// A compatible pair, found from the catalog and not assumed.
	var brand, auth, other string
	for _, b := range cat.Items("brand") {
		for _, a := range cat.Items("authorizer") {
			ref := SvcCatalogRef{ProductField: "product", LinkKind: "brand_authorizer", WithField: "brand"}
			if a.Attrs["meaning"] == nil && cat.Allowed(ref, a, "SITEF", b.Code) {
				if brand == "" {
					brand, auth = b.Code, a.Code
				}
			} else if brand == b.Code && other == "" && a.Attrs["meaning"] == nil {
				other = a.Code
			}
		}
	}
	mb := []any{map[string]any{"brand": brand, "authorizer": auth}}
	acq := []any{map[string]any{"authorizer": "ADIQ", "numero_logico": "000123"}}
	res, errs := Validate(s["credenciamento"], cat, novo("SITEF", map[string]any{"acquirers": acq, "multibandeiras": mb}))
	if len(errs) != 0 || res.Clean["multibandeiras"] == nil {
		t.Fatalf("sitef multibrand: %q", codes(errs))
	}
	if len(res.SvcRequestDisplay.Tables) != 2 {
		t.Errorf("the agent sees the acquirers and the multibrand routing: %d tables", len(res.SvcRequestDisplay.Tables))
	}
	// Unconfigured is a valid state.
	if _, errs := Validate(s["credenciamento"], cat, novo("SITEF", map[string]any{"acquirers": acq})); len(errs) != 0 {
		t.Errorf("multibrand left unconfigured: %q", codes(errs))
	}
	if other != "" {
		bad := []any{map[string]any{"brand": brand, "authorizer": other}}
		if _, errs := Validate(s["credenciamento"], cat, novo("SITEF", map[string]any{"acquirers": acq, "multibandeiras": bad})); !strings.Contains(codes(errs), "multibandeiras.0.authorizer:not_allowed") {
			t.Errorf("incompatible pair accepted: %q", codes(errs))
		}
	}
	dup := []any{mb[0], mb[0]}
	if _, errs := Validate(s["credenciamento"], cat, novo("SITEF", map[string]any{"acquirers": acq, "multibandeiras": dup})); !strings.Contains(codes(errs), "multibandeiras.1.brand:duplicate") {
		t.Errorf("duplicate brand: %q", codes(errs))
	}
	// Other products inherit nothing: the section is not part of their form, and a submitted one is dropped.
	res, errs = Validate(s["credenciamento"], cat, novo("DTEF", map[string]any{"acquirers_text": "preciso de D-TEF", "multibandeiras": mb}))
	if len(errs) != 0 || res.Clean["multibandeiras"] != nil {
		t.Errorf("dtef: %q %v", codes(errs), res.Clean)
	}
	// Ampliação de PDVs has no multibrand section either.
	exp := map[string]any{"request_type": "ampliacao", "product": "SITEF", "cnpj": "11222333000181", "pdvs_adicionais": 2.0,
		"responsavel_nome": "Maria Souza", "responsavel_email": "maria@example.com", "responsavel_telefone": "(11) 91234-5678", "multibandeiras": mb}
	res, errs = Validate(s["credenciamento"], cat, exp)
	if len(errs) != 0 || res.Clean["multibandeiras"] != nil {
		t.Errorf("ampliação: %q %v", codes(errs), res.Clean)
	}
	// Every brand can be routed in one request.
	var all []any
	for _, b := range cat.Items("brand") {
		for _, a := range cat.Items("authorizer") {
			if a.Attrs["meaning"] == nil && cat.Allowed(SvcCatalogRef{ProductField: "product", LinkKind: "brand_authorizer", WithField: "brand"}, a, "SITEF", b.Code) {
				all = append(all, map[string]any{"brand": b.Code, "authorizer": a.Code})
				break
			}
		}
	}
	if _, errs := Validate(s["credenciamento"], cat, novo("SITEF", map[string]any{"acquirers": acq, "multibandeiras": all})); len(errs) != 0 || len(all) < 100 {
		t.Errorf("all brands: %q (%d rows)", codes(errs), len(all))
	}
}

func TestSchemaCheck(t *testing.T) {
	for name, s := range map[string]SvcFormSchema{
		"empty":   {},
		"dupkey":  {Fields: []SvcFormField{{Key: "a", Label: "A", Type: TText}, {Key: "a", Label: "B", Type: TText}}},
		"pattern": {Fields: []SvcFormField{{Key: "a", Label: "A", Type: TText, Pattern: "abc"}}},
		"nested":  {Fields: []SvcFormField{{Key: "g", Label: "G", Type: TGroup, Fields: []SvcFormField{{Key: "h", Label: "H", Type: TGroup, Fields: []SvcFormField{{Key: "x", Label: "X", Type: TText}}}}}}},
		"type":    {Fields: []SvcFormField{{Key: "a", Label: "A", Type: "magic"}}},
	} {
		if s.Check() == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestCPFIsAlwaysSealed(t *testing.T) {
	s := SvcFormSchema{Fields: []SvcFormField{
		{Key: "cpf", Label: "CPF", Type: TCPF},
		{Key: "pessoas", Label: "Pessoas", Type: TGroup, Fields: []SvcFormField{{Key: "doc", Label: "CPF", Type: TCPF}}},
	}}
	res, errs := Validate(s, NewCatalog(nil, nil), map[string]any{"cpf": "52998224725", "pessoas": []any{map[string]any{"doc": "52998224725"}}})
	if len(errs) > 0 {
		t.Fatal(codes(errs))
	}
	if b, _ := json.Marshal([]any{res.Clean, res.SvcRequestDisplay}); strings.Contains(string(b), "52998224725") || strings.Contains(Summary("x", res.SvcRequestDisplay), "52998224725") {
		t.Fatalf("cpf in clear: %s", b)
	}
	if len(res.Sensitive) != 2 {
		t.Fatalf("sealed: %v", res.Sensitive)
	}
}

func TestBadCatalogPatternFailsClosed(t *testing.T) {
	if _, err := compile("(a"); err == nil {
		t.Fatal("unanchored/invalid accepted")
	}
	if _, err := compile("abc"); err == nil {
		t.Fatal("unanchored accepted")
	}
	cat := NewCatalog([]SvcCatalogItem{{Kind: "a", Code: "X", Label: "X", Attrs: map[string]any{"identifiers": map[string]any{"id": "([", "global_products": nil}}}}, nil)
	s := SvcFormSchema{Fields: []SvcFormField{{Key: "a", Label: "A", Type: TCatalog, Catalog: &SvcCatalogRef{Kind: "a"}}, {Key: "id", Label: "I", Type: TIdentifier, IdentifierOf: "a"}}}
	if _, errs := Validate(s, cat, map[string]any{"a": "X", "id": "1"}); len(errs) == 0 {
		t.Fatal("a broken catalog pattern accepted a value")
	}
}
