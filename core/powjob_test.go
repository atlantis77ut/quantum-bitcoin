package core

import (
	"encoding/binary"
	"errors"
	"testing"
)

// PowJob'un girdileri (msg, başlıktaki yüksekliğin tohumu) zincirin M'si ve tablo boyuyla isabetin
// çekirdeğiyle (powHitHeader) aynı isabeti verir: dönem sınırının iki yanında ve dönem içinde. Hatalı
// yükseklik alanı ve eksik başlık isabetle aynı retleri alır.
func TestPowJob(t *testing.T) {
	p := RegtestParams
	for _, height := range []int64{0, 1, p.PowEpochBlocks - 1, p.PowEpochBlocks, 3*p.PowEpochBlocks + 1} {
		var hdr [HeaderSize]byte
		for i := range hdr {
			hdr[i] = byte(7*i + 3)
		}
		binary.BigEndian.PutUint64(hdr[headerHeightStart:headerHeightEnd], uint64(height))
		msg, seed, err := PowJob(p, &hdr)
		if err != nil {
			t.Fatalf("yükseklik %d: %v", height, err)
		}
		want, err := p.PowSeed(height)
		if err != nil || string(seed) != string(want) {
			t.Fatalf("yükseklik %d: tohum %x, beklenen %x (%v)", height, seed, want, err)
		}
		hit, err := AutolykosV2Hit(msg[:], hdr[:headerNonceSize], seed, p.PowTableSize, PowM())
		if err != nil {
			t.Fatal(err)
		}
		ref, err := powHitHeader(p, &hdr, height)
		if err != nil || hit != ref {
			t.Fatalf("yükseklik %d: isabet %x, çekirdek %x (%v)", height, hit, ref, err)
		}
	}
	var neg [HeaderSize]byte
	binary.BigEndian.PutUint64(neg[headerHeightStart:headerHeightEnd], 1<<63)
	if _, seed, err := PowJob(p, &neg); !errors.Is(err, ErrPowHeight) || seed != nil {
		t.Fatalf("negatif yükseklik: %x %v", seed, err)
	}
	if _, seed, err := PowJob(p, nil); !errors.Is(err, ErrBadHash) || seed != nil {
		t.Fatalf("başlık yok: %x %v", seed, err)
	}
	if _, seed, err := PowJob(&Params{}, &neg); !errors.Is(err, ErrBadParams) || seed != nil {
		t.Fatalf("dönem tanımsız: %x %v", seed, err)
	}
}
