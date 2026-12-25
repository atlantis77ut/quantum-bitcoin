package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunExitCodes(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "anahtar")
	if err := os.WriteFile(token, []byte(strings.Repeat("a", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer refusing.Close()
	otherNet := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"network":"testnet"}`)) }))
	defer otherNet.Close()
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	regtest := []string{"-network", "regtest", "-token-file", token, "-db", filepath.Join(dir, "db"), "-listen", "127.0.0.1:0"}
	for _, tc := range []struct {
		args []string
		want int
		text string
	}{
		{[]string{"-h"}, exitOK, "-token-file"},
		{[]string{"-yok"}, exitUsage, "-yok"},
		{[]string{"fazla"}, exitUsage, "beklenmeyen argüman"},
		{[]string{"-network", "mainnet"}, exitUsage, "henüz başlamadı"},
		{[]string{"-network", "regtest"}, exitUsage, "-token-file"},
		{[]string{"-network", "regtest", "-token-file", filepath.Join(dir, "yok")}, exitUsage, "erişim anahtarı"},
		{append(regtest, "-tls-cert", "x"), exitUsage, "birlikte"},
		{append(regtest, "-node", "http://dugum.example:1"), exitUsage, "https"},
		{append(regtest, "-node", refusing.URL), exitError, "erişim anahtarını kabul etmedi"},
		{append(regtest, "-node", otherNet.URL), exitError, "havuzun ağında değil"},
		{append(regtest, "-node", down.URL, "-status", ":0"), exitUsage, "yerel bir adres"},
	} {
		var out bytes.Buffer
		if got := run(context.Background(), tc.args, &out); got != tc.want || !strings.Contains(out.String(), tc.text) {
			t.Errorf("%v: çıkış %d, beklenen %d; çıktı %s", tc.args, got, tc.want, out.String())
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	var out bytes.Buffer
	if got := run(ctx, append(regtest, "-node", down.URL, "-status", "127.0.0.1:0"), &out); got != exitOK {
		t.Errorf("düğüm kapalıyken açılıp durdurulan havuz: çıkış %d, çıktı %s", got, out.String())
	}
}
