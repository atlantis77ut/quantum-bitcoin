package core

import (
	"errors"
	"reflect"
	"testing"
)

// Uçtan uca: genesis'ten başlayıp tablo tohumunun iki dönem sınırını (E - 1, E, E + 1 ve 2E - 1, 2E,
// 2E + 1) geçen zincir. Blokları üretim kazıcısı kazar (AddBlock: şablon, tablosuz tarama, SubmitBlock);
// her blok test yardımcısının ayrı yazılmış tohum hesabıyla da (minedOK: testHit) kendi yüksekliğinin
// tohumuyla iş ispatı taşır. Aynı bloklar ikinci bir düğüme tek tek (AcceptBlock), yeni düğümlere başlık
// öncelikli senkronizasyonla aktarılır ve yeniden açılan veri dizininde korunur. Ön-senkronizasyon
// burada yinelenmez: presync_test.go'daki zincirler 20-30 bloktur ve aynı sınırları defalarca geçer.
//
// Her yükseklikte aynı bloğun komşu dönemlerin tohumuyla kazılmış hâli (o dönemin tablosuyla hedefi
// karşılar, kendi döneminin tablosuyla karşılamaz) ErrInsufficientPoW ile reddedilir: ret önbelleğine
// girmez (ikinci gönderim de aynı hatayı alır), gövdesi denetlenmez, uç ve durum değişmez. Ardından
// doğru kazılmış blok kabul edilir: reddin tek nedeni tohumdur.
func TestChainAcrossPowEpochs(t *testing.T) {
	dir := t.TempDir()
	src := openTestChain(t, dir)
	dst := peerChain(t, src)
	p := src.params
	e := p.PowEpochBlocks
	if e < 2 || e > 16 {
		t.Fatalf("dönem %d blok; test iki sınırı kısa bir zincirle geçecek biçimde yazıldı", e)
	}
	miner := newKey(t).AccountID
	last := 2*e + 1
	for h := int64(1); h <= last; h++ {
		b, err := src.AddBlock(nil, miner)
		if err != nil {
			t.Fatalf("yükseklik %d: %v", h, err)
		}
		if b.Index != h || !minedOK(t, p, b) {
			t.Fatalf("yükseklik %d: kazılan blok (%d, %s) kendi yüksekliğinin tohumuyla iş ispatı taşımıyor", h, b.Index, b.Hash)
		}
		// Üretim taraması ile test yardımcısı aynı nonce'u bulur: ikisi de 0'dan başlar ve isabeti
		// hedefi karşılayan ilk nonce'ta durur. Tek parçacıklı MineBlock bunu doğrudan gösterir.
		twin := *b
		twin.Nonce = 0
		if err := twin.MineBlock(p, b.Bits); err != nil {
			t.Fatalf("yükseklik %d: %v", h, err)
		}
		helper := *b
		regrind(&helper)
		if twin.Nonce != helper.Nonce || twin.Hash != helper.Hash || !minedOK(t, p, &twin) {
			t.Fatalf("yükseklik %d: MineBlock nonce %d, test yardımcısı %d", h, twin.Nonce, helper.Nonce)
		}

		wrongSeeds := []int64{h + e}
		if h >= e {
			wrongSeeds = append(wrongSeeds, h-e)
		}
		for _, seedHeight := range wrongSeeds {
			bad := *b
			grindWrongSeed(p, &bad, seedHeight)
			before, checks, tip := chainDump(t, dst), dst.bodyChecks.Load(), dst.TipHash()
			for attempt := 1; attempt <= 2; attempt++ {
				if err := dst.AcceptBlock(&bad); !errors.Is(err, ErrInsufficientPoW) {
					t.Fatalf("yükseklik %d, %d yüksekliğinin tohumuyla kazılmış blok (gönderim %d): %v, beklenen ErrInsufficientPoW",
						h, seedHeight, attempt, err)
				}
			}
			if dst.rejected.has(bad.Hash) || dst.bodyChecks.Load() != checks || dst.TipHash() != tip ||
				!reflect.DeepEqual(chainDump(t, dst), before) {
				t.Fatalf("yükseklik %d, %d yüksekliğinin tohumuyla kazılmış blok durum değiştirdi (önbellekte: %v)", h, seedHeight,
					dst.rejected.has(bad.Hash))
			}
			// Aynı blok kazılan bloğun eklenme yolundan da geçmez.
			if err := dst.SubmitBlock(&bad); !errors.Is(err, ErrInsufficientPoW) || dst.TipHash() != tip {
				t.Fatalf("yükseklik %d, %d yüksekliğinin tohumuyla kazılmış blok SubmitBlock'tan: %v", h, seedHeight, err)
			}
		}
		if err := dst.AcceptBlock(b); err != nil {
			t.Fatalf("yükseklik %d: doğru kazılmış blok reddedildi: %v", h, err)
		}
		if dst.TipHash() != b.Hash {
			t.Fatalf("yükseklik %d: uç ilerlemedi", h)
		}
	}
	assertSameState(t, dst, src)

	// Başlık öncelikli senkronizasyon aynı zinciri dönem sınırlarından geçirir. Yanıt boyu dönem
	// sınırını bir yanıtın içine, iki yanıtın arasına ve tek yanıtın ortasına düşürecek biçimde değişir.
	for _, batch := range []int{int(e) - 1, int(e), int(e) + 1, int(last)} {
		fresh := peerChain(t, src)
		if err := syncFrom(t, fresh, src, batch); err != nil {
			t.Fatalf("yanıt boyu %d: %v", batch, err)
		}
		if fresh.TipHash() != src.TipHash() {
			t.Fatalf("yanıt boyu %d: senkronizasyon uca ulaşmadı", batch)
		}
		assertSameState(t, fresh, src)
	}

	// Yeniden açılış: genesis ve uç aynı kurallarla yeniden yüklenir, zincir sınırın ötesinde uzar.
	tip, now := src.TipHash(), src.now
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := NewBlockchain(dir, testParams)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { again.Close() })
	again.now = now
	if again.TipHash() != tip {
		t.Fatalf("yeniden açılan zincirin ucu %s, beklenen %s", again.TipHash(), tip)
	}
	next, err := again.AddBlock(nil, miner)
	if err != nil || next.Index != last+1 || !minedOK(t, p, next) {
		t.Fatalf("yeniden açılan zincir uzamadı: %+v %v", next, err)
	}
}

// BenchmarkPowWindow bir senkronizasyon oturumunun en büyük penceresindeki (MaxSyncHeaders) başlıkların
// iş ispatını tek PoW giriş noktasından denetler ve pencere ile başlık başına süreyi yazar. Başlık
// doğrulamasının baskın maliyeti budur: kimlik, hedef ve zaman denetimleri onun yanında
// mikrosaniyelerdir. Başlıklar birbirinden farklıdır ve hedefi karşılamaz; isabet her çağrıda baştan
// hesaplanır, kabul ile ret aynı işi yapar. Ağ testnet'tir: tablo boyu mainnet'inkiyle aynıdır (2^26)
// ve süre tablo boyundan bağımsızdır.
//
//	go test -run '^$' -bench PowWindow -benchtime 1x ./core
//
// Sonuç docs/MAINNET-ONCESI.md madde 7'de eş başına senkronizasyon bütçesiyle yorumlanır.
func BenchmarkPowWindow(b *testing.B) {
	p := TestnetParams
	hdrs := make([][HeaderSize]byte, MaxSyncHeaders)
	for i := range hdrs {
		blk := powTestBlock(int64(i + 1))
		blk.Bits = p.Bits
		blk.Nonce = uint64(i) * 0x9e3779b97f4a7c15
		hdr, ok := blk.headerBytes()
		if !ok {
			b.Fatal("başlık kodlanamadı")
		}
		hdrs[i] = hdr
	}
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		for i := range hdrs {
			if err := checkPoW(p, &hdrs[i], int64(i+1)); err != nil && !errors.Is(err, ErrInsufficientPoW) {
				b.Fatalf("başlık %d: %v", i, err)
			}
		}
	}
	b.StopTimer()
	perWindow := b.Elapsed().Seconds() / float64(b.N)
	b.ReportMetric(perWindow, "s/window")
	b.ReportMetric(perWindow/MaxSyncHeaders*1e6, "us/header")
}
