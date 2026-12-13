package svcreq

import "testing"

func TestCNPJ(t *testing.T) {
	for in, want := range map[string]bool{
		"11.222.333/0001-81": true, "11222333000181": true, "11222333000182": false, "00000000000000": false,
		"12ABC34501DE35": true, "12ABC34501DE36": false, "12abc34501de35": true, "123": false,
	} {
		if got := ValidCNPJ(NormalizeCNPJ(in)); got != want {
			t.Errorf("%q: got %v want %v", in, got, want)
		}
	}
}

func TestCPF(t *testing.T) {
	for in, want := range map[string]bool{"52998224725": true, "52998224724": false, "11111111111": false, "5299822472": false} {
		if got := ValidCPF(in); got != want {
			t.Errorf("%q: got %v want %v", in, got, want)
		}
	}
	if MaskCPF("52998224725") != "•••.•••.•••-25" {
		t.Error("mask")
	}
}
