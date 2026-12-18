//go:build opencl

package gpu

import (
	"testing"
	"time"

	"quantum-bitcoin/core"
)

// recordingBackend gerçek arka ucu sarar; kurulan tabloları ve "buldum" denen isabetleri kaydeder.
type recordingBackend struct {
	AutolykosBackend
	builds []AutolykosTable
	found  []foundHit
}

func (r *recordingBackend) SetTable(t AutolykosTable) error {
	if err := r.AutolykosBackend.SetTable(t); err != nil {
		return err
	}
	if n := len(r.builds); n == 0 || r.builds[n-1].H != t.H {
		r.builds = append(r.builds, t)
	}
	return nil
}

func (r *recordingBackend) Scan(msg [core.AutolykosMsgSize]byte, target [32]byte, start, count uint64) (uint64, [32]byte, bool, error) {
	nonce, hit, found, err := r.AutolykosBackend.Scan(msg, target, start, count)
	if found && err == nil {
		r.found = append(r.found, foundHit{msg, nonce, hit})
	}
	return nonce, hit, found, err
}

// Gerçek çekirdekle (CI'da pocl) kazılan regtest blokları geçerlidir ve çekirdeğin isabeti uzlaşmanın
// isabetiyle (Block.PowHit) aynıdır. Dokuz blok üç dönemi geçer: tablo aygıtta her dönem sınırında
// yeniden kurulur ve arka uç hiç devre dışı kalmaz, yani her blok GPU'nun nonce'uyla kazılır.
func TestMinerOpenCLMatchesConsensus(t *testing.T) {
	p := core.RegtestParams
	inner := openAutolykosTest(t)
	rec := &recordingBackend{AutolykosBackend: inner}
	mb, err := NewMiner(p, rec, 1)
	if err != nil {
		t.Fatal(err)
	}
	bc := newMinerChain(t)
	bc.SetMineBackend(mb)
	for h := int64(1); h <= 9; h++ {
		b, err := bc.AddBlock(nil, minerAddress)
		if err != nil {
			t.Fatalf("yükseklik %d: %v", h, err)
		}
		if len(rec.found) == 0 {
			t.Fatalf("yükseklik %d: arka uç bulgu bildirmedi", h)
		}
		last := rec.found[len(rec.found)-1]
		hit, err := b.PowHit(p, b.Index)
		if err != nil {
			t.Fatal(err)
		}
		if b.Index != h || last.nonce != b.Nonce || last.hit != hit || !meetsBits(t, hit, b.Bits) {
			t.Fatalf("yükseklik %d (blok %d): çekirdek nonce %d isabet %x, blok nonce %d isabet %x", h, b.Index, last.nonce,
				last.hit, b.Nonce, hit)
		}
	}
	if !bc.MineBackendActive() {
		t.Fatal("arka uç devre dışı kaldı: bir blok işlemciyle kazıldı")
	}
	checkBuilds(t, p, rec.builds, 1, 4, 8)
}

// Open ilk tabloyu kurar: otomatik tur boyu (batch 0) açılışta ölçülür, böylece kazım, ölçüm ve
// genesis kazımı ilk turdan önce sıfır tur boyu görmez. Ölçüm kipi düğümdeki gibi 0 yüksekliğinin
// tablosuyla açılır (ölçüm sıfır başlıkla tarar, tablo yeniden kurulmaz).
func TestOpenBuildsTable(t *testing.T) {
	requireDevices(t)
	be, err := Open(core.RegtestParams, testDevice(t), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	if r := be.RoundSize(); r < MinBatch || r > MaxBatch {
		t.Fatalf("tur boyu %d", r)
	}
	rate, err := core.MeasureBackendHashrate(be, 50*time.Millisecond)
	if err != nil || !(rate > 0) {
		t.Fatalf("ölçüm: %v %v", rate, err)
	}
}
