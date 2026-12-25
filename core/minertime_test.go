package core

import (
	"errors"
	"testing"

	"github.com/syndtr/goleveldb/leveldb"
)

const minerClock int64 = 1_900_000_000

// medianAtLimit saati minerClock'a sabitler ve medyan zamanı tam FTL kadar ileri iter: sıradaki
// bloğun en erken damgası (medyan + 1) yerel saatin FTL'den bir saniye fazla ilerisindedir.
func medianAtLimit(t *testing.T, bc *Blockchain) *int64 {
	t.Helper()
	clock := fixedClock(bc, minerClock)
	for i := 0; i < MedianTimeSpan; i++ {
		if tipMTP(t, bc) == minerClock+MaxFutureDrift {
			return clock
		}
		mustAccept(t, bc, futureBlock(t, bc, MaxFutureDrift))
	}
	t.Fatalf("medyan sınıra ulaşmadı: %d", tipMTP(t, bc))
	return nil
}

func tipMTP(t *testing.T, bc *Blockchain) int64 {
	t.Helper()
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	mtp, err := bc.mtpLocked(bc.tip.Hash, nil)
	if err != nil {
		t.Fatal(err)
	}
	return mtp
}

// notStored reddedilen bloğun hiçbir iz bırakmadığını doğrular: indeks, disk ve ret önbelleği.
func notStored(t *testing.T, bc *Blockchain, b *Block) {
	t.Helper()
	if _, ok := bc.index[b.Hash]; ok || bc.rejected.has(b.Hash) {
		t.Fatal("reddedilen blok indekse ya da ret önbelleğine yazıldı")
	}
	if _, err := bc.db.Get([]byte(b.Hash), nil); !errors.Is(err, leveldb.ErrNotFound) {
		t.Fatalf("reddedilen blok diskte: %v", err)
	}
}

// En erken damga FTL'yi aşınca kazım başlamaz, işlemler doğrulanmaz ve düğüm geride sayılmaz; saat
// bir saniye ilerleyince aynı uçta kazım sürer ve blok medyan + 1 damgasıyla kabul edilir.
func TestMinerWaitsUntilClockCatchesUp(t *testing.T) {
	bc := newTestChain(t)
	clock := medianAtLimit(t, bc)
	miner, tip := newKey(t).AccountID, tipHash(t, bc)
	rounds := 0
	bc.mineHook = func() { rounds++ }
	for i := 0; i < 3; i++ {
		if _, err := bc.AddBlock(nil, miner); !errors.Is(err, ErrMinerTimeAhead) {
			t.Fatalf("deneme %d: %v, beklenen ErrMinerTimeAhead", i, err)
		}
	}
	if rounds != 0 || tipHash(t, bc) != tip || bc.behind != "" || bc.BehindBlocks() != 0 {
		t.Fatalf("beklerken kazıldı ya da geride sayıldı: tur %d, kayıt %q", rounds, bc.behind)
	}
	*clock++
	b, err := bc.AddBlock(nil, miner)
	if err != nil {
		t.Fatalf("saat yetişince: %v", err)
	}
	if b.Timestamp != minerClock+MaxFutureDrift+1 || tipHash(t, bc) != b.Hash || rounds == 0 {
		t.Fatalf("damga %d, tur %d", b.Timestamp, rounds)
	}
}

// Uç, medyanı daha düşük ve daha çok işli bir dala geçince saat ilerlemeden kazım sürer.
func TestMinerResumesWhenTipChanges(t *testing.T) {
	bc := newTestChain(t)
	clock := fixedClock(bc, minerClock-100)
	parent := genesisOf(t, bc)
	var side []*Block
	for i := 0; i < MedianTimeSpan+1; i++ {
		*clock++
		parent = blockOn(t, bc, parent, newKey(t).AccountID)
		side = append(side, parent)
	}
	medianAtLimit(t, bc)
	miner := newKey(t).AccountID
	if _, err := bc.NewTemplate(nil, miner); !errors.Is(err, ErrMinerTimeAhead) {
		t.Fatalf("sınırda: %v, beklenen ErrMinerTimeAhead", err)
	}
	mustAccept(t, bc, side...)
	if tipHash(t, bc) != parent.Hash {
		t.Fatal("daha çok işli dala geçilmedi")
	}
	b, err := bc.AddBlock(nil, miner)
	if err != nil || b.Timestamp != minerClock {
		t.Fatalf("uç değişince: %v", err)
	}
}

// Şablon kurulduktan sonra saat geri alınırsa işlemci yolu da arka uç (GPU) yolu da tarama
// yapmadan döner.
func TestMineStopsWhenClockStepsBack(t *testing.T) {
	for _, backend := range []bool{false, true} {
		bc := newTestChain(t)
		clock := medianAtLimit(t, bc)
		*clock++
		tmpl, err := bc.NewTemplate(nil, newKey(t).AccountID)
		if err != nil {
			t.Fatal(err)
		}
		fb := &fakeBackend{scan: cpuScan(bc.params)}
		if backend {
			bc.SetMineBackend(fb)
		}
		bc.mineHook = func() { *clock = minerClock }
		if b, err := bc.Mine(tmpl, nil); !errors.Is(err, ErrMinerTimeAhead) || b != nil {
			t.Fatalf("arka uç %v: %v, beklenen ErrMinerTimeAhead", backend, err)
		}
		if fb.calls != 0 {
			t.Fatalf("saat geri alındıktan sonra %d tarama yapıldı", fb.calls)
		}
	}
}

// FTL'yi aşan blok kazıcının yolundan da ağdan da saklanmadan reddedilir ve geride kalma kaydı
// oluşturmaz; saat yetişince aynı blok kabul edilir.
func TestSubmitFutureBlockNotStored(t *testing.T) {
	bc := newTestChain(t)
	clock := fixedClock(bc, minerClock)
	tip := tipHash(t, bc)
	b := futureBlock(t, bc, MaxFutureDrift+1)
	for name, submit := range map[string]func(*Block) error{"kazıcı": bc.SubmitBlock, "ağ": bc.AcceptBlock} {
		if err := submit(b); !errors.Is(err, ErrTimestampFuture) {
			t.Fatalf("%s: %v, beklenen ErrTimestampFuture", name, err)
		}
		notStored(t, bc, b)
		if tipHash(t, bc) != tip || bc.behind != "" || bc.BehindBlocks() != 0 {
			t.Fatalf("%s: uç değişti ya da düğüm geride sayıldı (%q)", name, bc.behind)
		}
	}
	*clock++
	if err := bc.SubmitBlock(b); err != nil || tipHash(t, bc) != b.Hash {
		t.Fatalf("saat yetişince: %v", err)
	}
}

// Saat gövde doğrulanırken geri alınırsa blok yazma kilidi altındaki ikinci denetimde düşer.
func TestSubmitRechecksClockUnderLock(t *testing.T) {
	bc := newTestChain(t)
	fixedClock(bc, minerClock)
	b := futureBlock(t, bc, MaxFutureDrift)
	calls := 0
	bc.now = func() int64 {
		if calls++; calls == 1 {
			return minerClock
		}
		return minerClock - 1
	}
	if err := bc.SubmitBlock(b); !errors.Is(err, ErrTimestampFuture) {
		t.Fatalf("%v, beklenen ErrTimestampFuture", err)
	}
	if calls != 2 {
		t.Fatalf("saat %d kez okundu, beklenen 2", calls)
	}
	notStored(t, bc, b)
	if bc.behind != "" {
		t.Fatalf("düğüm kendi bloğunun gerisinde sayıldı: %s", bc.behind)
	}
}

// Başka bir dal için tutulan geride kalma kaydı, ileri damgalı bir bloğun reddiyle değişmez.
func TestFutureBlockKeepsBehindRecord(t *testing.T) {
	bc := newTestChain(t)
	side, m1, _ := corruptSide(t, bc, 2)
	acceptStuck(t, bc, side[1])
	b := futureBlock(t, bc, 2*MaxFutureDrift)
	for name, submit := range map[string]func(*Block) error{"kazıcı": bc.SubmitBlock, "ağ": bc.AcceptBlock} {
		if err := submit(b); !errors.Is(err, ErrTimestampFuture) {
			t.Fatalf("%s: %v, beklenen ErrTimestampFuture", name, err)
		}
		if bc.behind != side[1].Hash || bc.BehindBlocks() != 1 || tipHash(t, bc) != m1.Hash {
			t.Fatalf("%s: kayıt %q, açık %d", name, bc.behind, bc.BehindBlocks())
		}
	}
}
