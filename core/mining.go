package core

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"

	"quantum-bitcoin/crypto"
)

// Kazım zincir kilidi tutulmadan yapılır (CLAUDE.md madde 4): şablon okuma kilidiyle kurulur,
// nonce araması kilitsizdir, bulunan blok ağdan gelen bloklarla aynı doğrulama yolundan geçerek
// yazma kilidiyle eklenir. Böylece uzun bir kazım sırasında eşlerden gelen bloklar, API
// sorguları ve senkronizasyon beklemez.

var (
	// ErrStaleTemplate kazım sürerken zincirin ucu değişti: şablon artık ucun üzerine kurulu
	// değil, yeni şablonla yeniden kazılmalı.
	ErrStaleTemplate = errors.New("kazım şablonu eskidi: zincirin ucu değişti")
	// ErrMiningStopped kazım dışarıdan durduruldu.
	ErrMiningStopped = errors.New("kazım durduruldu")
	// ErrMinerTimeAhead ucun üstüne kazılacak bloğun taşıyabileceği en erken damga (medyan + 1) yerel
	// saatin FTL'den fazla ilerisinde: düğüm o bloğu kendisi reddederdi. Kazılmaz; saat ilerleyince
	// ya da uç değişince yeniden denenir. Düğüm politikasıdır, geçerlilik kuralını değiştirmez.
	ErrMinerTimeAhead = errors.New("kazım bekliyor: yeni bloğun en erken damgası yerel saatin çok ilerisinde")
)

// mineChunk zaman damgası tazelenmeden, durdurma ve uç değişimi denetlenmeden önce her
// iş parçacığının denediği nonce sayısıdır. Bir deneme tablosuz bir Autolykos v2 isabetidir
// (~0,3 ms): tur parçacık başına ~0,1 sn sürer (testler küçültür). Düğüm politikasıdır, uzlaşma
// kuralı değildir.
const mineChunk = 1 << 8

// Template ucun üzerine kurulmuş, kazılmaya hazır bir bloktur.
type Template struct {
	Block  *Block
	parent string // şablonun kurulduğu uç
	mtp    int64  // ebeveynin medyan zamanı: zaman damgası bunun üzerinde kalmalı
}

// NewTemplate işlemleri ucun durumuna göre doğrular, geçersizleri ayıklar, madenci ödülünü
// ekler ve kazılacak bloğu kurar. Okuma kilidiyle çalışır. Düğümün kendi reddedeceği bir damga
// gerekiyorsa ErrMinerTimeAhead döner; bu, işlemler doğrulanmadan önce bakılır: bekleyen kazıcı her
// denemede imzaları yeniden doğrulatmaz.
func (bc *Blockchain) NewTemplate(transactions []Transaction, minerAddress string) (*Template, error) {
	if !crypto.IsValidAccountID(minerAddress) {
		return nil, fmt.Errorf("%w: madencinin hesap kimliği", ErrBadReceiver)
	}
	bc.mu.RLock()
	defer bc.mu.RUnlock()

	tip := bc.tip
	height := tip.Height + 1
	subsidy := BlockSubsidy(height, bc.params)
	mtp, err := bc.mtpLocked(tip.Hash, nil)
	if err != nil {
		return nil, err
	}
	timestamp, err := bc.minerTime(mtp, true)
	if err != nil {
		return nil, err
	}

	view := newStateView(bc)
	// Doğrulayıcıyla aynı sıra: olgunlaşan coinbase işlemlerden önce.
	if err := bc.creditMaturedLocked(view, height, tip.Hash); err != nil {
		return nil, err
	}
	var accepted []Transaction
	fees := int64(0)
	for i := range transactions {
		if len(accepted) == MaxTxPerBlock {
			bc.log.Warn("blok dolu, kalan işlemler bekletiliyor", "kalan", len(transactions)-i)
			break
		}
		tx := transactions[i]
		// Süresi dolmuş işlem atlanır: bloğa girerse kendi bloğumuz doğrulamada düşerdi.
		if err := tx.CheckExpiry(height); err != nil {
			bc.log.Warn("işlem reddedildi", "tx", tx.String(), "neden", err)
			continue
		}
		if err := tx.VerifyStateless(bc.params); err != nil {
			bc.log.Warn("işlem reddedildi", "tx", tx.String(), "neden", err)
			continue
		}
		// Ücret toplamı (ödül dahil) taşacaksa işlemi bloğa alma; aksi halde coinbase geçersiz olur.
		if subsidy+fees > math.MaxInt64-tx.Fee {
			bc.log.Warn("işlem reddedildi", "tx", tx.String(), "neden", "ücret toplamı taşar")
			continue
		}
		if err := view.apply(&tx); err != nil {
			bc.log.Warn("işlem reddedildi", "tx", tx.String(), "neden", err)
			continue
		}
		fees += tx.Fee
		accepted = append(accepted, tx)
	}

	coinbase := Transaction{
		Sender:     CoinbaseSender,
		Receiver:   minerAddress,
		Amount:     subsidy + fees,
		Nonce:      uint64(height), // yükseklik: her coinbase'in kimliği benzersiz olur
		IsCoinbase: true,
		Commitment: make([]byte, CoinbaseCommitmentSize),
	}
	b := &Block{
		Version:      BlockVersion,
		Index:        height,
		Timestamp:    timestamp,
		Transactions: append([]Transaction{coinbase}, accepted...),
		PrevHash:     tip.Hash,
		// Hedef yalnızca ebeveyne bağlıdır: zaman damgası tazelense de değişmez (asert.go).
		Bits: bc.params.nextBits(tip.Height, tip.Timestamp, tip.AnchorTime),
	}
	b.MerkleRoot = b.ComputeMerkleRoot()
	return &Template{Block: b, parent: tip.Hash, mtp: mtp}, nil
}

// minerTime kazılan bloğun zaman damgasıdır: yerel saat, ama ebeveynin medyan zamanının
// üzerinde. O damga yerel saati FTL'den fazla aşıyorsa kendi bloğumuz da ErrTimestampFuture ile
// düşerdi: ErrMinerTimeAhead döner, kazılmaz. Yalnızca belirgin geri kalma uyarılır; hedefi sabit
// ağda (regtest) sürekli kazım medyanı saatin önüne geçirir, orada geri kalma uyarılmaz.
func (bc *Blockchain) minerTime(mtp int64, warn bool) (int64, error) {
	now := bc.now()
	if now > mtp {
		return now, nil
	}
	ts := mtp + 1
	if over := ts - now - MaxFutureDrift; over > 0 {
		return 0, fmt.Errorf("%w: medyan %d, yerel %d, kalan %d sn", ErrMinerTimeAhead, mtp, now, over)
	}
	if warn && !bc.params.NoRetarget && mtp-now >= bc.params.TargetSpacing {
		bc.log.Warn("yerel saat son blokların medyanının gerisinde; saatinizi NTP ile doğrulayın",
			"medyan", mtp, "yerel", now)
	}
	return ts, nil
}

// Mine şablonu zincir kilidi tutmadan, mineWorkerCount iş parçacığıyla kazar. Tarama tablosuzdur
// ve isabeti uzlaşmanın çekirdeğinden alır (minerworkers.go); bulunan blok zincire SubmitBlock ile,
// ağdan gelen blokla aynı denetimden (checkPoW dahil) geçerek eklenir. Her turda
// parçacıklar ardışık mineChunk'lık nonce dilimlerini tarar; turlar arasında koordinatör
// parçacık durdurmayı, uç değişimini ve kazım duraklamasını (ErrMiningPaused, behind.go)
// denetler ve zaman damgasını yerel saate tazeler: uzun
// kazımda blok eskimiş damgayla (eşlerin medyanına göre geride) üretilmez. Saat kazım sürerken
// geri alınıp en erken damga (medyan + 1) FTL'yi aşarsa tur başlamadan ErrMinerTimeAhead döner.
// Bir turdaki tüm parçacıklar aynı damgayla kazar ve tur bitmeden dönülmez. stop nil olabilir.
func (bc *Blockchain) Mine(t *Template, stop <-chan struct{}) (*Block, error) {
	b := *t.Block // şablon değişmez; tekrar kazılabilir
	target, err := TargetFromBits(b.Bits)
	if err != nil {
		return nil, err
	}
	hdr, ok := b.headerBytes()
	if !ok {
		return nil, ErrBadHash
	}
	tgt := targetBytes(target)
	chunk := bc.mineChunk
	if chunk <= 0 {
		chunk = mineChunk
	}
	workers := bc.mineWorkerCount()
	round := uint64(chunk) * uint64(workers)
	for nonce, first := uint64(0), true; ; first = false {
		if bc.mineHook != nil {
			bc.mineHook()
		}
		if stop != nil {
			select {
			case <-stop:
				return nil, ErrMiningStopped
			default:
			}
		}
		switch stale, paused := bc.mineState(t.parent); {
		case stale:
			return nil, ErrStaleTemplate
		case paused:
			return nil, ErrMiningPaused // şablon yarıda bırakılır: bayat ucun üstüne kazılmaz
		}
		ts, err := bc.minerTime(t.mtp, false)
		if err != nil {
			return nil, err
		}
		if !first && ts != b.Timestamp {
			b.Timestamp = ts
			binary.BigEndian.PutUint64(hdr[20:28], uint64(ts))
		}
		if box := bc.mineBackend.Load(); box != nil {
			be := box.b
			var n uint64
			var found bool
			var err error
			count := be.RoundSize()
			if count == 0 {
				err = errZeroRound
			} else {
				n, found, err = be.Scan(hdr, tgt, nonce, count)
			}
			if err == nil && !found {
				var more bool
				if nonce, more = nextRound(nonce, count); !more { // 2^64 nonce tükendi
					return nil, ErrStaleTemplate
				}
				continue
			}
			if err == nil {
				// Arka ucun sonucuna güvenilmez: nonce tek PoW giriş noktasından (checkPoW) geçmelidir.
				id, cerr := checkNonce(bc.params, hdr, b.Index, n)
				if cerr == nil {
					b.Nonce = n
					b.Hash = hex.EncodeToString(id[:])
					return &b, nil
				}
				err = fmt.Errorf("bulunan nonce %d CPU doğrulamasından geçmedi: %w", n, cerr)
			}
			// Tarama sürerken durdurma istendiyse hata arıza sayılmaz: düğüm kapanırken arka uç, kazım
			// döngüsü dönmeden kapatılabilir ve süren tarama "kapatıldı" hatası alır. Arka uç devre dışı
			// bırakılmaz, hata günlüğe yazılmaz; kazım durur.
			if stopped(stop) {
				return nil, ErrMiningStopped
			}
			// Hatalı arka uç bir daha kullanılmaz; bu tur CPU ile taranır.
			bc.mineBackend.CompareAndSwap(box, nil)
			bc.log.Error("kazım arka ucu devre dışı bırakıldı; CPU ile devam ediliyor", "arka_uc", be.Name(), "err", err)
		}
		n, found, err := mineRound(bc.params, hdr, b.Index, nonce, uint64(chunk), workers, &tgt)
		if err != nil {
			// Girdi hatası (parametreler, tohum alanının dışındaki yükseklik): nonce'a bağlı değildir,
			// yeniden denemek sonucu değiştirmez. Çağıran (kazım döngüsü) hatayı görür.
			return nil, err
		}
		if found {
			// Blok kimliği isabet değildir: bulunan nonce'la başlığın SHA256d özetidir.
			binary.BigEndian.PutUint64(hdr[:headerNonceSize], n)
			id := hashHeader(hdr[:])
			b.Nonce = n
			b.Hash = hex.EncodeToString(id[:])
			return &b, nil
		}
		var more bool
		if nonce, more = nextRound(nonce, round); !more { // 2^64 nonce tükendi
			return nil, ErrStaleTemplate
		}
	}
}

// stopped durdurma kanalının kapandığını söyler; nil kanal hiç kapanmaz.
func stopped(stop <-chan struct{}) bool {
	select {
	case <-stop:
		return true
	default:
		return false
	}
}

// mineState kazım turları arasındaki denetimdir: şablonun kurulduğu uç değişti mi, kazım
// duraklatıldı mı (behind.go). Tek okuma kilidiyle.
func (bc *Blockchain) mineState(parent string) (stale, paused bool) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return bc.lastHash != parent, bc.miningPausedLocked()
}

// checkMined kazılan bloğu zincir yazma kilidi alınmadan doğrular. Sıra ağdan gelen blokla aynıdır
// (docs/MAINNET-ONCESI.md madde 7): biçim → sürüm → kimlik → beklenen bits → yükseklik → medyan
// zaman (precheckLocked) → FTL → PoW (tek giriş noktası; yükseklik doğrulanmış ebeveyn + 1) →
// Merkle ve gövde. Ebeveyn uç değilse blok bayattır (ErrStaleTemplate): kazılan blok yalnızca ucun
// üstüne eklenir, ebeveyni bilinmeyen ya da geride kalmış blok için PoW ve imzalar denetlenmez. Ret
// önbelleğine yazmaz.
func (bc *Blockchain) checkMined(b *Block) error {
	hdr, err := b.checkedHeader()
	if err != nil {
		return err
	}
	bc.mu.RLock()
	stale := bc.lastHash != b.PrevHash
	var parent *indexEntry
	var perr error
	if !stale {
		parent, perr = bc.precheckLocked(b)
	}
	bc.mu.RUnlock()
	if stale {
		return ErrStaleTemplate
	}
	if perr != nil {
		return perr
	}
	if bc.tooFarAhead(b) {
		return ErrTimestampFuture
	}
	if err := checkPoW(bc.params, &hdr, parent.Height+1); err != nil {
		return err
	}
	if err := checkBodyBinding(b); err != nil {
		return err
	}
	return bc.checkBody(b)
}

// tooFarAhead bloğun damgasının yerel saatin FTL'den fazla ilerisinde olduğunu söyler.
func (bc *Blockchain) tooFarAhead(b *Block) bool { return b.Timestamp-bc.now() > MaxFutureDrift }

// SubmitBlock kazılan bloğu ağdan gelen bloklarla aynı doğrulamadan geçirip zincire ekler.
// Blok ucun yeni hali olmazsa (uç bu arada değiştiyse) ErrStaleTemplate döner.
//
// FTL'yi aşan blok (kazım ile teslim arasında saat geri alındı) saklanmadan reddedilir: saklansaydı
// zincire geçiş düşer, düğüm kendi bloğunun gerisinde sayılır (behind.go) ve aynı bloğu yeniden
// kazınca ErrKnownBlock alırdı. Gövde doğrulaması ve kilit beklemesi zaman aldığından saat yazma
// kilidi altında yeniden denetlenir.
func (bc *Blockchain) SubmitBlock(b *Block) error {
	if err := bc.checkMined(b); err != nil {
		if errors.Is(err, ErrStaleTemplate) {
			return err
		}
		return fmt.Errorf("üretilen blok doğrulanamadı: %w", err)
	}
	bc.mu.Lock()
	defer bc.mu.Unlock()
	if bc.lastHash != b.PrevHash {
		return ErrStaleTemplate
	}
	if bc.tooFarAhead(b) {
		return fmt.Errorf("üretilen blok doğrulanamadı: %w", ErrTimestampFuture)
	}
	if err := bc.storeAndActivateLocked(b); err != nil {
		return fmt.Errorf("üretilen blok doğrulanamadı: %w", err)
	}
	if bc.lastHash != b.Hash {
		return fmt.Errorf("üretilen blok zincire eklenmedi")
	}
	return nil
}
