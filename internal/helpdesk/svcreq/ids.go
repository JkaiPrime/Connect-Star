// Package svcreq is the service catalog: versioned request forms, reference catalogs and the
// validation of what a customer submits (contracts/service-requests.md). It knows no business:
// a workspace's request types and catalogs are data.
package svcreq

import (
	"regexp"
	"strings"
)

// NormalizeCNPJ strips punctuation and upper-cases. It accepts the numeric CNPJ and the
// alphanumeric one (12 letters or digits plus two check digits).
func NormalizeCNPJ(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if (r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ValidCNPJ checks length, shape and both check digits of a normalized CNPJ. A letter's value
// is its ASCII code minus 48, so a numeric CNPJ is the same algorithm.
func ValidCNPJ(n string) bool {
	if len(n) != 14 || !cnpjShape.MatchString(n) {
		return false
	}
	if strings.Count(n, string(n[0])) == 14 { // 00000000000000 and the like
		return false
	}
	return cnpjDigit(n[:12]) == int(n[12]-'0') && cnpjDigit(n[:13]) == int(n[13]-'0')
}

var cnpjShape = regexp.MustCompile(`^[0-9A-Z]{12}[0-9]{2}$`)

func cnpjDigit(s string) int {
	sum, w := 0, 2
	for i := len(s) - 1; i >= 0; i-- {
		sum += (int(s[i]) - 48) * w
		if w++; w > 9 {
			w = 2
		}
	}
	if r := sum % 11; r >= 2 {
		return 11 - r
	}
	return 0
}

// FormatCNPJ is the usual 00.000.000/0000-00 form of a valid normalized CNPJ.
func FormatCNPJ(n string) string {
	return n[0:2] + "." + n[2:5] + "." + n[5:8] + "/" + n[8:12] + "-" + n[12:]
}

// NormalizeDigits keeps only digits.
func NormalizeDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ValidCPF checks the length and both check digits of an 11-digit string.
func ValidCPF(n string) bool {
	if len(n) != 11 || NormalizeDigits(n) != n || strings.Count(n, string(n[0])) == 11 {
		return false
	}
	return cpfDigit(n[:9]) == int(n[9]-'0') && cpfDigit(n[:10]) == int(n[10]-'0')
}

func cpfDigit(s string) int {
	sum := 0
	for i := 0; i < len(s); i++ {
		sum += int(s[i]-'0') * (len(s) + 1 - i)
	}
	if r := (sum * 10) % 11; r < 10 {
		return r
	}
	return 0
}

// MaskCPF shows only the check digits: •••.•••.•••-NN.
func MaskCPF(n string) string {
	if len(n) != 11 {
		return "•••"
	}
	return "•••.•••.•••-" + n[9:]
}

// ValidPhone accepts a Brazilian number with or without the country code: 10 or 11 digits,
// or 12 or 13 with a leading 55.
func ValidPhone(digits string) bool {
	switch len(digits) {
	case 10, 11:
		return true
	case 12, 13:
		return strings.HasPrefix(digits, "55")
	}
	return false
}
