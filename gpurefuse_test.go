package main

import (
	"slices"
	"strings"
	"testing"
)

// PoW geçişinin ara durumu (docs/MAINNET-ONCESI.md madde 7, A2b): GPU'ya bağlı her kip açık bir
// hatayla reddedilir, GPU istemeyen çalıştırma etkilenmez. Ret, istenen bayrakları ve CI'daki uçtan
// uca adımın aradığı sabit parçayı taşır.
func TestGPUPowRefusal(t *testing.T) {
	if msg := gpuPowRefusal(false, false, false); msg != "" {
		t.Errorf("GPU'ya bağlı kip istenmediği halde ret döndü: %q", msg)
	}
	all := []string{"-mine-gpu", "-mine-genesis", "-launch-preflight"}
	check := func(msg string, flags ...string) {
		t.Helper()
		if !strings.Contains(msg, gpuPowFragment) || !strings.Contains(msg, "madde 7") {
			t.Errorf("%v: ret sabit parçayı ya da doküman göndermesini taşımıyor: %q", flags, msg)
		}
		for _, f := range all {
			if got, want := strings.Contains(msg, f), slices.Contains(flags, f); got != want {
				t.Errorf("%v: rette %s geçiyor mu: %v, beklenen %v (%q)", flags, f, got, want, msg)
			}
		}
	}
	check(gpuPowRefusal(true, false, false), "-mine-gpu")
	check(gpuPowRefusal(false, true, false), "-mine-genesis")
	check(gpuPowRefusal(false, false, true), "-launch-preflight")
	check(gpuPowRefusal(true, true, false), "-mine-gpu", "-mine-genesis")
	check(gpuPowRefusal(true, false, true), "-mine-gpu", "-launch-preflight")
	check(gpuPowRefusal(true, true, true), all...)
	// Sabit parça yalnızca ASCII'dir: JSON günlüğünde kaçışsız geçer ve CI'da düz metin olarak aranır.
	for _, r := range gpuPowFragment {
		if r > 0x7e || r < 0x20 {
			t.Fatalf("sabit parçada ASCII olmayan karakter: %q", gpuPowFragment)
		}
	}
}
