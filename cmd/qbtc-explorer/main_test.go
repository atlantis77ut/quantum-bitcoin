package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"quantum-bitcoin/core"
	"quantum-bitcoin/network"
)

func newNode(t *testing.T) string {
	t.Helper()
	bc, err := core.NewBlockchain(t.TempDir(), core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bc.Close() })
	srv := httptest.NewServer(network.NewAPIServer(":0", bc).Handler())
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestRunExitCodes(t *testing.T) {
	node := newNode(t)
	for _, tc := range []struct {
		args []string
		want int
		text string
	}{
		{[]string{"-h"}, exitOK, "-listen"},
		{[]string{"-yok"}, exitUsage, "-yok"},
		{[]string{"fazla"}, exitUsage, "beklenmeyen argüman"},
		{[]string{"-network", "baska"}, exitUsage, "bilinmeyen ağ"},
		{[]string{"-network", "mainnet"}, exitUsage, "henüz başlamadı"},
		{[]string{"-node", "http://dugum.example"}, exitUsage, "https"},
		{[]string{"-network", "testnet", "-node", node}, exitError, "gezginin ağında değil"},
		{[]string{"-network", "regtest", "-node", node, "-listen", "127.0.0.1:999999"}, exitError, "dinlenemedi"},
	} {
		var out bytes.Buffer
		if got := run(context.Background(), tc.args, &out); got != tc.want || !strings.Contains(out.String(), tc.text) {
			t.Errorf("%v: çıkış %d, beklenen %d; çıktı %s", tc.args, got, tc.want, out.String())
		}
	}
}

// TestRunServes gezginin sayfa sunduğunu ve durdurulunca 0 ile çıktığını, düğüm kapalıyken de
// açıldığını sınar.
func TestRunServes(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	for _, tc := range []struct {
		node   string
		status int
	}{{newNode(t), 200}, {down.URL, 502}} {
		ctx, cancel := context.WithCancel(context.Background())
		r, w := io.Pipe()
		code := make(chan int, 1)
		go func() {
			code <- run(ctx, []string{"-network", "regtest", "-node", tc.node, "-listen", "127.0.0.1:0"}, w)
			w.Close()
		}()
		addr := make(chan string, 1)
		go func() {
			sc := bufio.NewScanner(r)
			for sc.Scan() {
				var line struct {
					Addr string `json:"addr"`
				}
				if json.Unmarshal(sc.Bytes(), &line) == nil && line.Addr != "" {
					addr <- line.Addr
				}
			}
		}()
		select {
		case a := <-addr:
			resp, err := http.Get("http://" + a + "/")
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.status {
				t.Errorf("durum %d, beklenen %d", resp.StatusCode, tc.status)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("gezgin açılmadı")
		}
		cancel()
		if got := <-code; got != exitOK {
			t.Errorf("çıkış kodu %d", got)
		}
	}
}
