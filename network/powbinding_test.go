package network

import (
	"fmt"
	"testing"

	"quantum-bitcoin/core"
)

// PoW bağlaması A2a'nın ağ katmanı testleri (docs/MAINNET-ONCESI.md madde 7): PoW'un girdi retlerinin
// sınıflandırılması ve "PoW'dan önce dönen ret senkronizasyon tetiklemez" kuralı (itilen blok ve uç
// beklemesi).

// grind b'nin nonce'unu, özeti kendi hedefini karşılayana (pow) ya da karşılamayana kadar artırır.
func grind(b *core.Block, pow bool) {
	for b.Nonce = 0; ; b.Nonce++ {
		b.Hash = b.CalculateHash()
		if core.MeetsTarget(b.Hash, b.Bits) == pow {
			return
		}
	}
}

// headerOf bloğun gövdesiz başlığıdır (eşin uç yanıtında gönderdiği biçim).
func headerOf(b *core.Block) core.BlockHeader {
	return core.BlockHeader{Version: b.Version, Index: b.Index, Timestamp: b.Timestamp, PrevHash: b.PrevHash,
		MerkleRoot: b.MerkleRoot, Bits: b.Bits, Nonce: b.Nonce, Hash: b.Hash}
}

// aheadTip üç blok ilerideki bir zincirin uç bloğudur: yeni açılmış düğüm için ebeveyni bilinmez.
// Dönen blok önbellekten gelebilir; testler kopyasını değiştirir.
func aheadTip(t *testing.T) *core.Block {
	t.Helper()
	src := newChain(t)
	mineN(t, src, 3)
	tip, err := src.GetLatestBlock()
	if err != nil {
		t.Fatal(err)
	}
	return tip
}

// PoW'un girdi retleri (core/pow.go: yükseklik tohum alanının dışında, başlıktaki yükseklik PoW'un
// yüksekliği değil) hiçbir zincir durumunda geçerli olmaz: blok yolunda gönderen geri çevrilir, başlık
// yolunda zincir kalıcı reddedilmiş sayılır. Sarılmış hata da tanınır.
func TestPowInputErrorsClassified(t *testing.T) {
	for _, e := range []error{core.ErrPowHeight, core.ErrPowHeightMismatch} {
		for _, err := range []error{e, fmt.Errorf("blok 7: %w", e)} {
			if !neverHonestBlock(err) {
				t.Errorf("neverHonestBlock(%v) = false", err)
			}
			if !headerRejected(err) {
				t.Errorf("headerRejected(%v) = false", err)
			}
		}
	}
	// Parametre hatası yereldir, eşin kusuru değildir: hiçbir sınıfa girmez.
	if neverHonestBlock(core.ErrBadParams) || headerRejected(core.ErrBadParams) {
		t.Error("yerel parametre hatası eşin ihlali sayıldı")
	}
}

// İş harcamadan üretilen ebeveyni bilinmeyen blok senkronizasyon tetiklemez: "ebeveyni bilinmiyor"
// yanıtı ilan edilen yükseklikte PoW ve başlığa bağlı gövde ister. Döngüler çalışmaz: tetik syncCh'de
// görülür.
func TestOrphanWithoutPoWDoesNotTriggerSync(t *testing.T) {
	tip := aheadTip(t)
	bc := newChain(t)
	ps := NewP2PServer("127.0.0.1:0", bc)
	genesis := bc.TipHash()

	body := append([]core.Transaction(nil), tip.Transactions...)
	body[0].Amount++

	for _, c := range []struct {
		name string
		mut  func(b *core.Block)
	}{
		{"iş ispatı yok", func(b *core.Block) { grind(b, false) }},
		{"negatif yükseklik", func(b *core.Block) { b.Index = -1; grind(b, true) }},
		{"negatif yükseklik, iş ispatı yok", func(b *core.Block) { b.Index = -1; grind(b, false) }},
		{"gövde başlığa bağlı değil", func(b *core.Block) { b.Transactions = body }},
	} {
		orphan := *tip
		c.mut(&orphan)
		ps.handleBlock("r", pid(c.name), &orphan)
		if len(ps.syncCh) != 0 {
			t.Fatalf("%s: senkronizasyon tetiklendi", c.name)
		}
		if !ps.prot.isDiscouraged(pid(c.name)) {
			t.Fatalf("%s: gönderen geri çevrilmedi", c.name)
		}
	}
	if bc.TipHash() != genesis {
		t.Fatal("ebeveyni bilinmeyen bloklar ucu değiştirdi")
	}

	honest := *tip
	ps.handleBlock("r", pid("dürüst"), &honest)
	if len(ps.syncCh) != 1 {
		t.Fatal("iş ispatı taşıyan ebeveyni bilinmeyen blok senkronizasyonu tetiklemedi")
	}
	if ps.prot.isDiscouraged(pid("dürüst")) {
		t.Fatal("dürüst eş geri çevrildi")
	}
}

// Uç beklemesinde de tetik iş ister: yapılandırılmış eşin ebeveyni bilinmeyen uç başlığı kimliğini ve
// ilan ettiği yükseklikte PoW'unu taşımıyorsa senkronizasyon tetiklenmez. Sonuç her durumda nötrdür (eş
// yeniden yoklanır). Döngüler çalışmaz: tetik syncCh'de görülür.
func TestTipPollOrphanNeedsPoW(t *testing.T) {
	tip := aheadTip(t)
	ps := NewP2PServer("127.0.0.1:0", newChain(t))
	const peer = "127.0.0.1:9"
	ps.AddPeer(peer) // yalnızca yapılandırılmış eşin başlığı tetikler (backup.go)

	for _, c := range []struct {
		name string
		mut  func(b *core.Block)
	}{
		{"iş ispatı yok", func(b *core.Block) { grind(b, false) }},
		{"özet başlığa uymuyor", func(b *core.Block) { b.Nonce++ }},
		{"negatif yükseklik", func(b *core.Block) { b.Index = -1; grind(b, true) }},
		{"negatif yükseklik, iş ispatı yok", func(b *core.Block) { b.Index = -1; grind(b, false) }},
	} {
		orphan := *tip
		c.mut(&orphan)
		if out := ps.adoptTip(peer, headerOf(&orphan)); out != tipNeutral || len(ps.syncCh) != 0 {
			t.Fatalf("%s: sonuç %d, tetik %d", c.name, out, len(ps.syncCh))
		}
	}
	if out := ps.adoptTip(peer, headerOf(tip)); out != tipNeutral || len(ps.syncCh) != 1 {
		t.Fatalf("iş ispatı taşıyan başlık: sonuç %d, tetik %d", out, len(ps.syncCh))
	}
}
