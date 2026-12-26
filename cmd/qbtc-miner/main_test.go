package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRunExitCodes(t *testing.T) {
	const addr = "rkuant1q8a44azmeca3la206wap9qcr0cj8xmg0u5y6ygdw4076a3q8ed6sg6xj3gf" // address/testdata/vectors.json
	for _, tc := range []struct {
		args []string
		want int
		text string
	}{
		{[]string{"-h"}, exitOK, "-pool"},
		{[]string{"-yok"}, exitUsage, "-yok"},
		{[]string{"fazla"}, exitUsage, "beklenmeyen argüman"},
		{[]string{"-network", "mainnet"}, exitUsage, "henüz başlamadı"},
		{[]string{"-network", "regtest"}, exitUsage, "ödül adresi"},
		{[]string{"-network", "testnet", "-address", addr}, exitUsage, "ödül adresi"},
		{[]string{"-network", "regtest", "-address", addr, "-threads", "-1"}, exitUsage, "iş parçacığı"},
		{[]string{"-network", "regtest", "-address", addr, "-pool", "tcp://havuz.example:3333"}, exitUsage, "tls://"},
	} {
		var out bytes.Buffer
		if got := run(context.Background(), tc.args, &out); got != tc.want || !strings.Contains(out.String(), tc.text) {
			t.Errorf("%v: çıkış %d, beklenen %d; çıktı %s", tc.args, got, tc.want, out.String())
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if got := run(ctx, []string{"-network", "regtest", "-address", addr, "-threads", "1"}, &out); got != exitOK {
		t.Errorf("durdurulan kazıcı: çıkış %d, çıktı %s", got, out.String())
	}
}
