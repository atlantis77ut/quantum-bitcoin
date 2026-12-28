package main

import (
	"flag"
	"io"
	"strings"
	"testing"
)

// Bayraksız düğüm API'yi yalnızca bu bilgisayara açar; açıkça yazılan adres değişmeden geçer.
func TestAPIFlag(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		want  string
		local bool
	}{
		{nil, "127.0.0.1:9001", true},
		{[]string{"-api", ":9001"}, ":9001", false},
		{[]string{"-api", "0.0.0.0:9001"}, "0.0.0.0:9001", false},
		{[]string{"-api", "[::]:9001"}, "[::]:9001", false},
		{[]string{"-api", "192.0.2.7:9001"}, "192.0.2.7:9001", false},
		{[]string{"-api", "dugum.example:9001"}, "dugum.example:9001", false},
		{[]string{"-api", "localhost:9001"}, "localhost:9001", true},
		{[]string{"-api", "127.0.0.2:9001"}, "127.0.0.2:9001", true},
		{[]string{"-api", "[::1]:9001"}, "[::1]:9001", true},
	} {
		fs := flag.NewFlagSet("qbtc", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		addr := apiFlag(fs)
		if err := fs.Parse(tc.args); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if *addr != tc.want || isLocalListen(*addr) != tc.local {
			t.Fatalf("%v: adres %q, yerel %v", tc.args, *addr, isLocalListen(*addr))
		}
	}
}

// -network yardım metni mainnet'in durumunu izler: lansman commit'i yalnızca veri getirdiğinden
// metin kaynakta sabit olamaz.
func TestNetworkHelp(t *testing.T) {
	before, after := networkHelp(false), networkHelp(true)
	if !strings.Contains(before, "lansmanda") || strings.Contains(before, "mainnet, ") {
		t.Fatalf("lansman öncesi metin: %q", before)
	}
	if !strings.Contains(after, "mainnet, testnet, regtest") || strings.Contains(after, "lansmanda") {
		t.Fatalf("lansman sonrası metin: %q", after)
	}
}
