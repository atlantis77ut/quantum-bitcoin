package network

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"testing"

	"quantum-bitcoin/core"
)

// PoW bağlamasının ağ katmanı testleri (docs/MAINNET-ONCESI.md madde 7, A2a ve A2b): PoW'un girdi
// retlerinin sınıflandırılması ve "PoW'dan önce dönen ret senkronizasyon tetiklemez" kuralı (itilen blok
// ve uç beklemesi). İş ispatı Autolykos v2 isabetidir: "iş taşıyan" blok ilan ettiği yüksekliğin
// döneminin tohumuyla kazılmıştır.

// seedHit b'nin başlığının regtest'te, seedHeight yüksekliğinin döneminin tohumuyla hesaplanan Autolykos
// v2 isabetidir. Başlık kodlaması, PoW girdisi (msg) ve tohum burada core'dan ayrı kurulur (core'da dışa
// açık değillerdir): 96 baytlık büyük-endian başlık, msg = SHA256(field("QBTC-POW-MSG-v1") ‖
// başlık[8:96]), tohum = dönem numarasının 4 baytlık kodlaması. Autolykos fonksiyonu ve M core'unkidir.
// Geçerli yükseklikte uzlaşmanın isabetiyle (Block.PowHit) aynı olduğunu TestGrindMatchesConsensus
// sabitler. Aralık denetimi bilerek yoktur: testler uzlaşmanın PoW'dan önce reddettiği başlıkları
// (negatif yükseklik) ve başka dönemin tohumuyla kazılmış blokları da kurabilmelidir.
func seedHit(b *core.Block, seedHeight int64) [32]byte {
	p := core.RegtestParams
	prev, errPrev := hex.DecodeString(b.PrevHash)
	root, errRoot := hex.DecodeString(b.MerkleRoot)
	if errPrev != nil || errRoot != nil || len(prev) != 32 || len(root) != 32 {
		panic("seedHit: özet alanları çözülemiyor")
	}
	var hdr [core.HeaderSize]byte
	binary.BigEndian.PutUint64(hdr[0:8], b.Nonce)
	binary.BigEndian.PutUint32(hdr[8:12], b.Version)
	binary.BigEndian.PutUint64(hdr[12:20], uint64(b.Index))
	binary.BigEndian.PutUint64(hdr[20:28], uint64(b.Timestamp))
	binary.BigEndian.PutUint32(hdr[28:32], b.Bits)
	copy(hdr[32:64], prev)
	copy(hdr[64:96], root)

	const tag = "QBTC-POW-MSG-v1"
	msg := sha256.New()
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(tag)))
	msg.Write(size[:])
	msg.Write([]byte(tag))
	msg.Write(hdr[8:])
	seed := make([]byte, 4)
	binary.BigEndian.PutUint32(seed, uint32(seedHeight/p.PowEpochBlocks))
	hit, err := core.AutolykosV2Hit(msg.Sum(nil), hdr[:8], seed, p.PowTableSize, core.PowM())
	if err != nil {
		panic(err)
	}
	return hit
}

// meetsBits isabetin b.Bits hedefini karşılayıp karşılamadığını söyler (kural: isabet <= hedef).
func meetsBits(hit [32]byte, b *core.Block) bool {
	target, err := core.TargetFromBits(b.Bits)
	if err != nil {
		panic(err)
	}
	return new(big.Int).SetBytes(hit[:]).Cmp(target) <= 0
}

// grind b'nin nonce'unu 0'dan başlayarak arar: kendi yüksekliğinin tohumuyla hesaplanan isabetin hedefi
// karşılaması pow olan ilk nonce'u yazar ve kimliği yeniden hesaplar. pow true ise blok ilan ettiği
// yükseklik için iş taşır, false ise taşımaz.
func grind(b *core.Block, pow bool) {
	for b.Nonce = 0; ; b.Nonce++ {
		if meetsBits(seedHit(b, b.Index), b) == pow {
			b.Hash = b.CalculateHash()
			return
		}
	}
}

// grindOtherEpoch b'yi seedHeight yüksekliğinin tohumuyla kazar ve bulunan nonce'un b'nin kendi
// yüksekliğinin tohumuyla hedefi karşılamadığını da şart koşar: başka dönemin tablosuyla kazılmış, kendi
// yüksekliğinde iş taşımayan blok.
func grindOtherEpoch(b *core.Block, seedHeight int64) {
	if e := core.RegtestParams.PowEpochBlocks; seedHeight/e == b.Index/e {
		panic("grindOtherEpoch: iki yükseklik aynı dönemde")
	}
	for b.Nonce = 0; ; b.Nonce++ {
		if meetsBits(seedHit(b, seedHeight), b) && !meetsBits(seedHit(b, b.Index), b) {
			b.Hash = b.CalculateHash()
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
// Yüksekliği 3'tür, yani ilk dönemin son bloğudur (regtest'te E = 4). Dönen blok önbellekten gelebilir;
// testler kopyasını değiştirir.
func aheadTip(t *testing.T) *core.Block {
	t.Helper()
	src := newChain(t)
	mineN(t, src, 3)
	tip, err := src.GetLatestBlock()
	if err != nil {
		t.Fatal(err)
	}
	if e := core.RegtestParams.PowEpochBlocks; tip.Index != e-1 {
		t.Fatalf("uç %d yüksekliğinde; ilk dönemin son bloğu (%d) olmalı", tip.Index, e-1)
	}
	return tip
}

// Ağ testlerinin yardımcılarının çapası: kurdukları isabet uzlaşmanınkidir. Düğümün kazdığı bloğun
// isabeti (Block.PowHit) yardımcının ayrı kurduğu isabetle aynıdır ve hedefi karşılar; yardımcının
// kazdığı blok uzlaşmadan iş ispatıyla geçer ("ebeveyni bilinmiyor"), iş ispatsız bıraktığı ve başka
// dönemin tohumuyla kazdığı blok ErrInsufficientPoW alır.
func TestGrindMatchesConsensus(t *testing.T) {
	tip := aheadTip(t)
	hit, err := tip.PowHit(core.RegtestParams, tip.Index)
	if err != nil || hit != seedHit(tip, tip.Index) || !meetsBits(hit, tip) {
		t.Fatalf("düğümün kazdığı blok: PowHit %x (%v), yardımcının isabeti %x", hit, err, seedHit(tip, tip.Index))
	}
	if next := seedHit(tip, tip.Index+1); next == hit {
		t.Fatal("sonraki dönemin tohumu aynı isabeti verdi")
	}
	// İlk dönemin tohumu sıfır baytlardır; tohumun kodlaması (dönem bölmesi, bayt sırası) sonraki
	// dönemlerde de uzlaşmanınkidir: dönem 1, 2 ve 258'de (alt bayt taşar) yardımcının isabeti
	// Block.PowHit ile aynıdır. Örnek başlıklar kazılmamıştır; karşılaştırılan isabetin kendisidir.
	e := core.RegtestParams.PowEpochBlocks
	for _, h := range []int64{e, 2 * e, 258 * e} {
		b := *tip
		b.Index = h
		hit, err := b.PowHit(core.RegtestParams, h)
		if err != nil || hit != seedHit(&b, h) {
			t.Fatalf("yükseklik %d: PowHit %x (%v), yardımcının isabeti %x", h, hit, err, seedHit(&b, h))
		}
	}

	bc := newChain(t)
	for _, c := range []struct {
		name string
		mut  func(b *core.Block)
		want error
	}{
		{"kendi döneminin tohumuyla", func(b *core.Block) { grind(b, true) }, core.ErrBadPrevHash},
		{"iş ispatı yok", func(b *core.Block) { grind(b, false) }, core.ErrInsufficientPoW},
		{"sonraki dönemin tohumuyla", func(b *core.Block) { grindOtherEpoch(b, e) }, core.ErrInsufficientPoW},
		{"sonraki dönemde, kendi tohumuyla", func(b *core.Block) { b.Index = e; grind(b, true) }, core.ErrBadPrevHash},
		{"sonraki dönemde, ilk dönemin tohumuyla", func(b *core.Block) { b.Index = e; grindOtherEpoch(b, e-1) }, core.ErrInsufficientPoW},
	} {
		b := *tip
		b.Timestamp++ // düğümün kazdığı bloktan başka bir başlık: nonce baştan aranır
		c.mut(&b)
		if err := bc.AcceptBlock(&b); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, beklenen %v", c.name, err, c.want)
		}
	}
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
		{"sonraki dönemin tohumuyla kazılmış", func(b *core.Block) { grindOtherEpoch(b, b.Index+1) }},
		{"sonraki dönemde, ilk dönemin tohumuyla kazılmış", func(b *core.Block) { b.Index++; grindOtherEpoch(b, b.Index-1) }},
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
		{"sonraki dönemin tohumuyla kazılmış", func(b *core.Block) { grindOtherEpoch(b, b.Index+1) }},
		{"sonraki dönemde, ilk dönemin tohumuyla kazılmış", func(b *core.Block) { b.Index++; grindOtherEpoch(b, b.Index-1) }},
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

// PoW'dan önce dönen, iş harcamadan üretilebilen retler göndereni cezalandırmaz (kullanıcı kararı
// 2026-12-23, peers.go), senkronizasyon tetiklemez ve Debug'ın üstünde satır yazmaz: aynı blok
// tekrarlanarak günlük doldurulamaz. PoW'u tutmayan blok karşı örnektir: uyarı yazar ve geri çevirir.
func TestCheapRejectsUnpenalizedAndQuiet(t *testing.T) {
	orphan := aheadTip(t)
	// Zincir ve ağ katmanı günlüklerini kurulurken varsayılandan alır: ikisi de buf'a yazar.
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil))) // varsayılan düzey Info
	defer slog.SetDefault(old)
	bc := newChain(t)
	tpl, err := bc.NewTemplate(nil, minerAddr(t))
	if err != nil {
		t.Fatal(err)
	}
	ps := NewP2PServer("127.0.0.1:0", bc)
	buf.Reset() // açılış satırları

	for _, c := range []struct {
		name string
		base *core.Block
		mut  func(b *core.Block)
		want error
	}{
		{"desteklenmeyen sürüm", tpl.Block, func(b *core.Block) { b.Version++ }, core.ErrBadVersion},
		{"ebeveyni bilinmeyen, geçersiz hedef kodlaması", orphan, func(b *core.Block) { b.Bits = 0 }, core.ErrBadBits},
		{"yanlış yükseklik", tpl.Block, func(b *core.Block) { b.Index++ }, core.ErrBadIndex},
		{"eski zaman damgası", tpl.Block, func(b *core.Block) { b.Timestamp = 0 }, core.ErrTimestampOld},
	} {
		b := *c.base
		c.mut(&b)
		b.Hash = b.CalculateHash()
		if err := bc.AcceptBlock(&b); !errors.Is(err, c.want) {
			t.Fatalf("%s: %v, beklenen %v", c.name, err, c.want)
		}
		for i := 0; i < 3; i++ {
			ps.handleBlock("r", pid(c.name), &b)
		}
		if ps.prot.isDiscouraged(pid(c.name)) {
			t.Errorf("%s: gönderen geri çevrildi", c.name)
		}
		if len(ps.syncCh) != 0 {
			t.Errorf("%s: senkronizasyon tetiklendi", c.name)
		}
		if buf.Len() != 0 {
			t.Errorf("%s: Debug'ın üstünde günlük satırı: %s", c.name, buf.String())
			buf.Reset()
		}
	}

	bad := *tpl.Block
	grind(&bad, false)
	ps.handleBlock("r", pid("iş ispatı yok"), &bad)
	if !ps.prot.isDiscouraged(pid("iş ispatı yok")) || !bytes.Contains(buf.Bytes(), []byte(`level=WARN msg="eşten gelen blok reddedildi"`)) {
		t.Fatalf("PoW'u tutmayan blok geri çevrilmedi ya da uyarı yazmadı: %q", buf.String())
	}
}
