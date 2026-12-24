package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"

	"quantum-bitcoin/crypto"
)

const (
	keyLastHash   = "lh"
	keySchema     = "schema"
	keyGenesis    = "genesis"
	prefixBalance = "bal_"
	prefixNonce   = "nonce_"

	// schemaVersion disk biçimi veya uzlaşma kodlaması uyumsuz değiştiğinde artırılır.
	// 2: taban birim (10^8), işlem ücreti, sabit başlık + Merkle kökü + compact hedef.
	// 3: ağ parametreleri, deterministik genesis, ağa bağlı imza alanı.
	// 4: blok indeksi (birikmiş iş), ana zincir yükseklik tablosu, blok başına undo kayıtları.
	// 5: ertelenmiş coinbase ödemesi (olgunluk), indekste coinbase alıcısı ve tutarı.
	// 6: indekste tam başlık (sürüm, Merkle kökü, nonce): başlıklar diskten okunmadan sunulur.
	// 7: işlem son kullanma yüksekliği (zaman damgası yerine), imza alanı v4, yeni genesis.
	// 8: ASERT zorluk ayarlaması; indekste çapa zamanı.
	// 9: ana zincir işlem indeksi (tx_<kimlik> → blok özeti ve sıra; txindex.go).
	// 10: ana zincir adres geçmişi indeksi (atx_<adres>_<yükseklik>_<sıra>; addrindex.go).
	// 11: MaxTxPerBlock 1000'den 250'ye indi; saklı bloklar açılışta yeniden denetlenmediğinden
	//     daha çok işlemli eski bloklar içeren dizin sessizce eski dalda kalırdı.
	// 12: işlem kimliği v3 (gövde ve tanık ayrı özetlenir), imza alanı v5, coinbase taahhüt
	//     yuvası, yeniden kazılmış regtest/testnet genesis'i.
	// 13: blok başına indeks geri alma kaydı (iundo_<özet>; txindex.go): eski dizinlerin ana
	//     zincir bloklarında kayıt olmadığından geri sarılamazlardı.
	// 14: iş ispatı Autolykos v2 (isabet blok kimliğinden ayrı; pow.go), yeniden kazılmış
	//     regtest/testnet genesis'i: SHA256d ile kazılmış eski zincirlerin blokları geçersizdir.
	// 15: hesap kimliği (crypto/account.go: tür baytı ve 256 bitlik etiketli özet, 66 hex) eski
	//     "QBTC" + 40 hex adresin yerini aldı; defter anahtarları (bal_, nonce_, atx_) ve işlem
	//     gövdeleri bu kimliği taşır. Yeniden kazılmış regtest/testnet genesis'i (alıcı değişti),
	//     testnet yeni damga ve mesajla sıfırlandı.
	schemaVersion = "15"
)

var (
	// ErrSchemaMismatch veri dizini bu sürümle uyumsuz bir biçimde yazılmış.
	ErrSchemaMismatch = errors.New("veri dizini şema sürümü uyumsuz; dizini silip zinciri yeniden başlatın")

	// ErrGenesisMismatch veri dizini başka bir ağın (başka bir genesis'in) zincirini içeriyor.
	ErrGenesisMismatch = errors.New("veri dizini başka bir ağa ait (genesis uyuşmuyor)")

	// ErrBadGenesis kodda üretilen genesis, ağ parametrelerindeki sabitle tutarsız.
	ErrBadGenesis = errors.New("genesis bloğu ağ parametreleriyle tutarsız")
)

var (
	ErrBadIndex        = errors.New("blok indeksi beklenen değil")
	ErrBadPrevHash     = errors.New("önceki blok özeti eşleşmiyor")
	ErrBadHash         = errors.New("blok özeti içerikle eşleşmiyor")
	ErrBadDifficulty   = errors.New("blok zorluğu beklenen hedefle (ASERT) eşleşmiyor")
	ErrOrphanTooEasy   = errors.New("ebeveyni bilinmeyen blok ucun hedefinden çok kolay")
	ErrInsufficientPoW = errors.New("iş ispatı (PoW) hedefi karşılanmıyor")
	ErrBadCoinbase     = errors.New("geçersiz coinbase işlemi")
	ErrTooManyTx       = errors.New("blokta çok fazla işlem var")
	ErrTimestampOld    = errors.New("blok zamanı son blokların medyanından eski")
	ErrTimestampFuture = errors.New("blok zamanı çok ileride")
	ErrBadNonce        = errors.New("işlem sırası (nonce) beklenen değil")
	ErrInsufficientBal = errors.New("yetersiz bakiye")
	ErrOverflow        = errors.New("bakiye taşması")
	ErrCorruptState    = errors.New("defter kaydı bozuk")
	ErrKnownInvalid    = errors.New("blok daha önce geçersiz bulundu")
)

// Blockchain LevelDB üzerinde tutulan zincir ve hesap durumudur.
// Tüm okuma/yazmalar mu ile korunur; P2P ve HTTP eşzamanlı erişebilir.
type Blockchain struct {
	mu       sync.RWMutex
	db       *leveldb.DB
	params   *Params
	bits     uint32 // başlangıç (çapa) hedefi; blok başına hedef ASERT ile hesaplanır
	lastHash string
	log      *slog.Logger
	now      func() int64 // testlerde saat sabitlemek için
	rejected rejectCache
	inflight inflightSet // tam doğrulaması süren bloklar (inflight.go); kendi kilidi vardır
	// blockCache yalnızca API'nin gövde okumaları içindir (bkz. blockcache.go); kendi kilidi vardır.
	blockCache *blockCache
	// closeMu kilitsiz adres geçmişi taraması (addrindex.go) sürerken Close'u bekletir: açık
	// yineleyiciyle LevelDB kapatılmamalıdır. Kilit sırası: önce closeMu, sonra mu.
	closeMu sync.RWMutex
	// beforeBlockLoad (yalnızca testler) önbellek kaçırmasında kilitsiz disk okumasından önce
	// çağrılır; zincir oluşturulurken atanır, sonra değişmez.
	beforeBlockLoad func()
	// afterHistorySnapshot (yalnızca testler) AddressHistory anlık görüntüyü alıp zincir kilidini
	// bıraktıktan sonra, taramadan önce çağrılır; zincir oluşturulurken atanır.
	afterHistorySnapshot func()

	// Blok indeksi (bkz. chain.go). Hepsi mu ile korunur.
	index     map[string]*indexEntry // özet → indeks kaydı (ana ve yan bloklar)
	children  map[string][]string    // ebeveyn özeti → çocuk özetleri
	perHeight map[int64]int          // yükseklik → saklanan blok sayısı
	main      map[int64]string       // ana zincir: yükseklik → özet
	tip       *indexEntry
	deepReorg *DeepReorgRecord    // nil değilse kalıcı derin reorg alarmı (bkz. reorgalarm.go)
	dataAlarm *MissingDataRecord  // nil değilse kalıcı eksik veri alarmı (bkz. dataalarm.go)
	syncAllow map[string]struct{} // yan zincir sınırı uygulanmayacak bloklar (bkz. sync.go)
	// indexWarn indeks kaydının gövdesiyle tutmadığı en son loglanan bloktur (activateLocked):
	// aynı blok yeniden denenince log satırı yinelenmez.
	indexWarn string
	// behind geçilemeyen en ağır hedefin özetidir; boşsa düğüm bildiği en çok işli zincirdedir
	// (bkz. behind.go). Yalnızca bellekte tutulur.
	behind string
	// writeFault testler içindir: nil değilse writeSync diske yazmak yerine onun hatasını döndürür.
	writeFault func(op string) error
	// retryDefer düğüm gerideyken başarısız geçişten sonra bilinen bir bloğun yeniden gönderiminin
	// geçişi yeniden denemediği süredir (sn; NewBlockchain'de TargetSpacing, test yardımcıları 0).
	retryDefer int64
	// behindTriedAt düğüm gerideyken son başarısız geçiş denemesinin zamanıdır (bc.now; chain.go).
	behindTriedAt int64
	// behindTriedFor o denemenin hedefidir: kendiliğinden yeniden deneme (RetryBehind) yalnızca
	// kayıttaki hedef bu süre içinde denendiyse bekler.
	behindTriedFor string

	mineChunk   int          // kazımda parçacık başına denetimler arası nonce sayısı; 0 ise mineChunk (testler küçültür)
	mineHook    func()       // testler için: her nonce turundan önce, koordinatör parçacığında çağrılır
	mineWorkers atomic.Int64 // kazım iş parçacığı sayısı; 0 ise DefaultMineWorkers (bkz. minerworkers.go)
	bodyChecks  atomic.Int64 // checkBody çağrı sayısı; testler imza doğrulamasının tekrarlanmadığını ölçer
	bodyLoads   atomic.Int64 // connectBody çağrı sayısı; testler geçiş denemesinin okuduğu gövdeleri sayar

	// mineBackend nonce aramasını CPU yerine yapan arka uçtur (ör. GPU); nil ise CPU
	// (bkz. minerworkers.go). Hata ya da doğrulanamayan sonuçta kalıcı olarak nil'e döner.
	mineBackend atomic.Pointer[backendBox]
	// mineWhileBehind operatörün kazım duraklamasını kapattığını söyler (behind.go,
	// -mine-while-behind); varsayılan false.
	mineWhileBehind atomic.Bool
}

// NewBlockchain verilen ağ için veritabanını açar; zincir boşsa ağın sabit genesis bloğunu
// yazar. Genesis'i tanımsız ağ (lansman öncesi mainnet) başlatılamaz; başka bir ağın ya da
// eski şemanın veri dizini reddedilir.
func NewBlockchain(dbPath string, p *Params) (*Blockchain, error) {
	if p == nil {
		return nil, ErrNoGenesis
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	genesis, err := NewGenesisBlock(p)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.Name, err)
	}
	if _, err := TargetFromBits(p.Bits); err != nil {
		return nil, fmt.Errorf("%s başlangıç hedefi: %w", p.Name, err)
	}
	bc := &Blockchain{
		params: p,
		bits:   p.Bits,
		log:    slog.Default().With("component", "blockchain", "network", p.Name),
		now:    func() int64 { return time.Now().Unix() },

		index:     map[string]*indexEntry{},
		children:  map[string][]string{},
		perHeight: map[int64]int{},
		main:      map[int64]string{},
		syncAllow: map[string]struct{}{},

		blockCache: newBlockCache(blockCacheMaxEntries, blockCacheMaxBytes),

		retryDefer: p.TargetSpacing, // takılıyken yeniden gönderim seyreltilir (chain.go)
	}
	// Kodda üretilen genesis, sabitlenmiş özete eşit, kendi hedefine kazılmış ve biçimce
	// geçerli olmalı; aksi halde kodlama sessizce değişmiş demektir (ağ bölünmesi).
	if genesis.Hash != p.GenesisHash || checkGenesis(p, genesis) != nil ||
		!crypto.IsValidAccountID(genesis.Transactions[0].Receiver) {
		return nil, fmt.Errorf("%w: %s (üretilen %s)", ErrBadGenesis, p.Name, genesis.Hash)
	}

	db, err := leveldb.OpenFile(dbPath, nil)
	if err != nil {
		return nil, fmt.Errorf("veritabanı açılamadı: %w", err)
	}
	bc.db = db

	data, found, err := readMeta(db.Get, p)
	switch {
	case err != nil:
		db.Close()
		return nil, err
	case !found:
		// "lh" yoksa dizin tamamen boş olmalı: yarım ya da yabancı bir dizinde kalan
		// bakiye/nonce kayıtları yeni zincirin durumuna karışmasın.
		empty, err := dbEmpty(db)
		if err != nil {
			db.Close()
			return nil, err
		}
		if !empty {
			db.Close()
			return nil, fmt.Errorf("%w: son blok kaydı yok ama dizin boş değil", ErrSchemaMismatch)
		}
		bc.log.Info("zincir boş, genesis bloğu yazılıyor", "genesis", genesis.Hash)
		if err := bc.writeGenesis(genesis); err != nil {
			db.Close()
			return nil, fmt.Errorf("genesis yazılamadı: %w", err)
		}
	default:
		if err := bc.loadIndex(); err != nil {
			db.Close()
			return nil, fmt.Errorf("blok indeksi okunamadı: %w", err)
		}
		tip, ok := bc.index[string(data)]
		if !ok || !bc.isMain(tip) {
			db.Close()
			return nil, fmt.Errorf("%w: uç indekste ya da ana zincirde yok", ErrCorruptState)
		}
		bc.tip = tip
		bc.lastHash = tip.Hash
		if err := bc.loadReorgAlarm(); err != nil {
			db.Close()
			return nil, err
		}
		if err := bc.loadDataAlarm(); err != nil {
			db.Close()
			return nil, err
		}
		if err := bc.recoverBestLocked(); err != nil {
			db.Close()
			return nil, err
		}
		bc.log.Info("mevcut zincir diskten yüklendi", "last_hash", bc.lastHash, "yukseklik", bc.tip.Height,
			"indeks", len(bc.index))
	}
	if tip, err := bc.getBlock(bc.lastHash); err == nil && tip.Timestamp > bc.now()+MaxFutureDrift {
		// Yerel saat zincir ucunun gerisinde: yeni bloklar gelecek tarihli görünecek.
		bc.log.Warn("yerel saat zincir ucunun gerisinde; saatinizi NTP ile doğrulayın",
			"uc_zamani", tip.Timestamp, "yerel", bc.now())
	}
	return bc, nil
}

// Network zincirin ağ adı ve genesis özetidir (ağ kimliği; network/addr.go). Parametreler
// paylaşılan global değerlerdir, bu yüzden işaretçi değil kopya dizgeler döner.
func (bc *Blockchain) Network() (name, genesisHash string) {
	return bc.params.Name, bc.params.GenesisHash
}

// Bits zincirin sabit compact hedefidir.
func (bc *Blockchain) Bits() uint32 {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return bc.params.nextBits(bc.tip.Height, bc.tip.Timestamp, bc.tip.AnchorTime)
}

// BitsAfter ebeveyni parentHash olan bloğun hedefidir (ebeveyn indekste olmalıdır).
func (bc *Blockchain) BitsAfter(parentHash string) (uint32, error) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return bc.expectedBitsLocked(parentHash, nil)
}

// GetBalance bir hesabın onaylanmış bakiyesini döndürür. address hesap kimliğidir; adres metni ya
// da başka bir dizge ErrBadAccountID ile reddedilir (hiç işlem görmemiş hesap gibi 0 dönmez).
func (bc *Blockchain) GetBalance(address string) (int64, error) {
	if !crypto.IsValidAccountID(address) {
		return 0, ErrBadAccountID
	}
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return bc.readInt(prefixBalance + address)
}

// GetNonce bir hesabın son onaylanmış işlem sırasını döndürür; sonraki işlem bunun +1'i olmalı.
// address hesap kimliğidir (bkz. GetBalance).
func (bc *Blockchain) GetNonce(address string) (uint64, error) {
	if !crypto.IsValidAccountID(address) {
		return 0, ErrBadAccountID
	}
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	v, err := bc.readInt(prefixNonce + address)
	return uint64(v), err
}

// GetLatestBlock zincirin ucundaki bloğu döndürür (önbellekten olabilir; salt okunur).
func (bc *Blockchain) GetLatestBlock() (*Block, error) {
	return bc.Reads(nil).LatestBlock()
}

// AddBlock işlemlerden bir blok şablonu kurar, onu zincir kilidi tutulmadan kazar ve
// zincire ekler (NewTemplate → Mine → SubmitBlock). Kazım sırasında uç değişirse
// ErrStaleTemplate döner; çağıran yeni şablonla yeniden dener.
func (bc *Blockchain) AddBlock(transactions []Transaction, minerAddress string) (*Block, error) {
	t, err := bc.NewTemplate(transactions, minerAddress)
	if err != nil {
		return nil, err
	}
	b, err := bc.Mine(t, nil)
	if err != nil {
		return nil, err
	}
	if err := bc.SubmitBlock(b); err != nil {
		return nil, err
	}
	return b, nil
}

// AcceptBlock ağdan gelen bir bloğu tam doğrulamadan geçirip zincire ekler. Denetim sırası her
// yolda aynıdır (docs/MAINNET-ONCESI.md madde 7): biçim → sürüm → kimlik → beklenen bits →
// yükseklik = ebeveyn + 1 → zaman (medyan, FTL) → PoW → Merkle ve gövde. Pahalı denetimler (PoW,
// imzalar) yazma kilidi alınmadan yapılır.
//
// PoW'dan önce dönen hiçbir ret durum değiştirmez: ret önbelleğine yazmaz, ebeveyni bilinmeyen blok
// yanıtını (ErrBadPrevHash; ağ katmanında senkronizasyon tetikler) vermez. Ret önbelleğine yalnızca
// kimliği ve PoW'u doğrulanmış, gövdesi başlığına bağlı ve kalıcı olarak geçersiz bloklar yazılır ki
// aynı blok tekrar tekrar gönderilerek CPU ve kilit tüketilemesin.
func (bc *Blockchain) AcceptBlock(b *Block) error {
	for {
		busy, err := bc.acceptBlock(b)
		if busy == nil {
			return err
		}
		<-busy
	}
}

// acceptBlock AcceptBlock'un tek denemesidir. busy nil değilse aynı blok başka bir çağrıda
// tam doğrulamadadır; err anlamsızdır ve busy kapanınca yeniden denenir.
func (bc *Blockchain) acceptBlock(b *Block) (busy <-chan struct{}, err error) {
	// Biçim, sürüm, kimlik. Buradan sonra b.Hash bloğun gerçek kimliğidir: dürüst bir bloğun özetini
	// ilan eden başka bir başlık burada düşer, o özet adına aşağıdaki hiçbir karar verilemez.
	hdr, err := b.checkedHeader()
	if err != nil {
		bc.log.Debug("blok reddedildi", "index", b.Index, "hash", b.Hash, "neden", err)
		return nil, err
	}
	if bc.rejected.has(b.Hash) {
		return nil, ErrKnownInvalid
	}
	// Ebeveyne göre ucuz denetimler (bilinen blok, bilinmeyen ya da geçersiz ebeveyn, beklenen bits,
	// yükseklik, yan zincir sınırları, medyan zaman) okuma kilidiyle, PoW'dan ve imza doğrulamasından
	// önce yapılır: zincirdeki bir blok ya da yanlış ebeveynli blok yeniden gönderilerek PoW ya da
	// ~250 ML-DSA doğrulaması yaptırılamasın. Hiçbiri durum değiştirmez, hiçbiri önbelleğe alınmaz
	// (precheckLocked). Ebeveyni bilinmeyen blokta beklenen bits hesaplanamaz; yerine zorluk kapısı
	// uygulanır (orphanGateLocked). Eksik atalar başlık öncelikli senkronizasyonla eşlerden çekilir.
	bc.mu.RLock()
	parent, perr := bc.precheckLocked(b)
	retry := false
	if e, ok := bc.index[b.Hash]; ok && errors.Is(perr, ErrKnownBlock) {
		retry = e.Status != statusInvalid && e.work.Cmp(bc.tip.work) > 0
	}
	orphan := errors.Is(perr, ErrBadPrevHash)
	if orphan {
		perr = bc.orphanGateLocked(b.Bits)
	}
	bc.mu.RUnlock()
	if retry {
		// Kimliği doğrulanmış ve indekste saklı blok saklanmadan önce tam doğrulanmıştır: PoW ve
		// gövde yeniden denetlenmez. Yeniden denemenin sıklığını retryKnownLocked sınırlar.
		bc.mu.Lock()
		defer bc.mu.Unlock()
		return nil, bc.retryKnownLocked(b.Hash)
	}
	if perr != nil {
		// PoW'dan önceki retler iş harcamadan üretilebilir: log taşkını olmasın diye Debug.
		if !errors.Is(perr, ErrKnownBlock) {
			bc.log.Debug("blok reddedildi", "index", b.Index, "hash", b.Hash, "neden", perr)
		}
		return nil, perr
	}
	if orphan {
		return nil, bc.checkOrphan(b, &hdr)
	}
	// FTL yalnızca yerel saate bağlıdır; PoW'dan ve imza doğrulamasından önce bakılır ve önbelleğe
	// alınmaz: gelecek tarihli blok tekrar gönderilerek PoW ya da ML-DSA doğrulaması yaptırılamaz,
	// saat yetişince aynı blok bir sonraki senkronizasyon turunda eşten yeniden çekilir.
	if ahead := b.Timestamp - bc.now(); ahead > MaxFutureDrift {
		bc.log.Debug("blok reddedildi: zaman çok ileride (saatinizi NTP ile doğrulayın)",
			"index", b.Index, "hash", b.Hash, "ileri_sn", ahead, "ftl_sn", MaxFutureDrift)
		return nil, ErrTimestampFuture
	}
	// PoW: tek giriş noktası; yükseklik doğrulanmış ebeveyn + 1'dir, başlıktan okunmaz. Buradan
	// sonraki retler iş ister.
	if err := checkPoW(bc.params, &hdr, parent.Height+1); err != nil {
		bc.log.Warn("blok reddedildi", "index", b.Index, "hash", b.Hash, "neden", err)
		return nil, err
	}
	// Gövdenin başlığa bağlılığı. Bu hata önbelleğe alınmaz: özet yalnızca başlığı kapsar ve gövde
	// ancak Merkle kökü doğrulandıktan sonra özete bağlıdır. Aksi halde saldırgan dürüst bir başlığa
	// çöp gövde ekleyerek o özeti her yerde "geçersiz" diye zehirleyebilirdi.
	if err := checkBodyBinding(b); err != nil {
		bc.log.Warn("blok reddedildi", "index", b.Index, "hash", b.Hash, "neden", err)
		return nil, err
	}
	// Aynı blok başka bir yoldan aynı anda doğrulanıyorsa imzalar ikinci kez doğrulanmaz
	// (inflight.go): o bitince AcceptBlock baştan denenir. release, aşağıdaki bc.mu.Unlock'tan
	// sonra çalışır (defer sırası); kayıt kilidi bc.mu tutulurken alınmaz.
	release, busy := bc.inflight.claim(b.Hash)
	if busy != nil {
		return busy, nil
	}
	defer release()
	// Yukarıdaki ön denetimler kayıttan önceydi: blok bu arada başka bir çağrıda doğrulanıp
	// saklanmış ya da gövdesi reddedilmiş olabilir (o çağrı kaydı saklamadan ya da önbelleğe
	// almadan sonra bırakır). Öyleyse imzalar yeniden doğrulanmaz.
	if bc.rejected.has(b.Hash) {
		return nil, ErrKnownInvalid
	}
	bc.mu.RLock()
	_, perr = bc.precheckLocked(b)
	bc.mu.RUnlock()
	if errors.Is(perr, ErrKnownBlock) {
		return retryNow, nil
	}
	if err := bc.checkBody(b); err != nil {
		// Ret önbelleğine yazılan tek yer (geçersiz işaretleme dışında): kimlik ve PoW doğrulandı,
		// gövde Merkle köküyle özete bağlı; hata içeriğe özgü ve kalıcı.
		bc.rejected.add(b.Hash)
		bc.log.Warn("blok reddedildi", "index", b.Index, "hash", b.Hash, "neden", err)
		return nil, err
	}

	bc.mu.Lock()
	defer bc.mu.Unlock()
	if err := bc.storeAndActivateLocked(b); err != nil {
		if !errors.Is(err, ErrKnownBlock) {
			bc.log.Warn("blok reddedildi", "index", b.Index, "hash", b.Hash, "neden", err)
		}
		return nil, err
	}
	return nil, nil
}

// orphanEasyShift: ebeveyni bilinmeyen blok ucun bir sonraki hedefinden en fazla 2^orphanEasyShift
// kat kolay hedef ilan edebilir.
const orphanEasyShift = 2

// orphanGateLocked ebeveyni bilinmeyen bloğun zorluk kapısıdır; PoW'dan önce yalnızca indekse bakar.
// Ebeveyn bilinmediğinden beklenen hedef hesaplanamaz; blok ağ tabanından kolay olmayan ve ucun bir
// sonraki hedefinden en fazla 4 kat kolay bir hedef ilan etmelidir: aksi halde neredeyse bedava
// kazılan sahte "yetim" bloklar her biri bir senkronizasyon turu tetiklerdi. Dürüst ama çok farklı
// hedefli bir dal (ör. uzun duraklamadan sonra) periyodik senkronizasyonla gelir. Okuma kilidi
// altında çağrılır.
func (bc *Blockchain) orphanGateLocked(bits uint32) error {
	claimed, err := TargetFromBits(bits)
	if err != nil {
		return ErrBadBits
	}
	if claimed.Cmp(bc.params.powLimitTarget()) > 0 {
		return ErrOrphanTooEasy // ağ tabanından kolay hedef hiçbir zincirde geçerli olamaz
	}
	tip, err := TargetFromBits(bc.params.nextBits(bc.tip.Height, bc.tip.Timestamp, bc.tip.AnchorTime))
	if err != nil {
		return err
	}
	if claimed.Cmp(tip.Lsh(tip, orphanEasyShift)) > 0 {
		return ErrOrphanTooEasy
	}
	return nil
}

// checkOrphan ebeveyni bilinmeyen, zorluk kapısından (orphanGateLocked) geçmiş bloğun kalan
// denetimidir ve her zaman hata döner. Blok "ebeveyni bilinmiyor" yanıtını (ErrBadPrevHash; ağ
// katmanında senkronizasyon tetikler) ancak ilan ettiği yükseklikte PoW'unu taşıyorsa ve gövdesi
// başlığına bağlıysa alır: iş harcamadan üretilen blok senkronizasyon tetikleyemez. Blok saklanmaz,
// hiçbir şey önbelleğe alınmaz; ebeveyni öğrenilince durumlu yoldan, doğrulanmış ebeveyn + 1 ile
// baştan denetlenir. Kilit gerektirmez.
func (bc *Blockchain) checkOrphan(b *Block, hdr *[HeaderSize]byte) error {
	if err := checkPoWDeclaredHeight(bc.params, hdr); err != nil {
		bc.log.Warn("blok reddedildi", "index", b.Index, "hash", b.Hash, "neden", err)
		return err
	}
	if err := checkBodyBinding(b); err != nil {
		bc.log.Warn("blok reddedildi", "index", b.Index, "hash", b.Hash, "neden", err)
		return err
	}
	bc.log.Debug("blok ebeveyni bilinmiyor", "index", b.Index, "hash", b.Hash)
	return ErrBadPrevHash
}

// checkBodyBinding gövdenin başlığa bağlılığını doğrular: işlem sayısı sınırı ve Merkle kökü.
// Kimliği doğrulanmış blokta kök özete bağlıdır; bu denetimden geçen gövde de özete bağlıdır
// (yapraklar imzayı da kapsayan işlem kimlikleridir). PoW'dan sonra çağrılır (madde 7: PoW → Merkle
// ve gövde): iş harcamayan blok Merkle kökü hesaplatamaz. Buradaki hatalar önbelleğe alınmamalıdır:
// hata gövdeye aittir, özete değil; aynı başlığın doğru gövdesi geçerli olabilir.
func checkBodyBinding(b *Block) error {
	if len(b.Transactions) == 0 {
		return ErrBadCoinbase
	}
	if len(b.Transactions)-1 > MaxTxPerBlock {
		return ErrTooManyTx // Merkle hesaplamadan önce: büyük gövdeyle CPU tüketilemesin
	}
	if b.MerkleRoot != b.ComputeMerkleRoot() {
		return ErrBadMerkleRoot
	}
	return nil
}

// checkGenesis genesis bloğunun kendi içinde tutarlı olduğunu denetler: biçim, sürüm, kimlik
// (checkedHeader), PoW (tek giriş noktası; yükseklik 0, hedef bloğun kendi bits alanı) ve gövdenin
// başlığa bağlılığı. Genesis'in ebeveyni yoktur: beklenen bits ile zaman ağ parametrelerinden gelir
// (genesisCandidate) ve özetin sabitlenmiş değere eşitliğini çağıran denetler (NewBlockchain,
// applyLaunch).
func checkGenesis(p *Params, g *Block) error {
	hdr, err := g.checkedHeader()
	if err != nil {
		return err
	}
	if err := checkPoW(p, &hdr, 0); err != nil {
		return err
	}
	return checkBodyBinding(g)
}

// checkBody coinbase biçimini, işlem imzalarını ve ödül + ücret toplamını doğrular. Kimliği ve
// PoW'u doğrulanmış, gövdesi başlığına bağlanmış (checkBodyBinding) blokta çağrılır: gövde özete
// bağlıdır, buradaki hatalar içeriğe özgü ve kalıcıdır.
func (bc *Blockchain) checkBody(b *Block) error {
	bc.bodyChecks.Add(1)
	// Ödül yüksekliğe bağlıdır; ağdan gelen yükseklik ödülden önce sınırlanır. Ebeveynle
	// tutarlılığı (Index == prev+1) checkStateful denetler.
	if b.Index < 1 {
		return ErrBadIndex
	}
	cb := &b.Transactions[0]
	if !cb.IsCoinbase || cb.Sender != CoinbaseSender || cb.Fee != 0 ||
		!crypto.IsValidAccountID(cb.Receiver) || cb.Nonce != uint64(b.Index) ||
		len(cb.PublicKey) != 0 || len(cb.Signature) != 0 || cb.ExpiryHeight != 0 ||
		len(cb.Commitment) != CoinbaseCommitmentSize { // içerik denetlenmez (transaction.go)
		return ErrBadCoinbase
	}
	// İki geçiş: önce bütün ucuz kontroller (biçim, son kullanma), sonra bütün ML-DSA
	// doğrulamaları. Tek geçişte 249 geçerli imzanın ardına konan tek bir süresi dolmuş
	// işlem, blok reddedilmeden önce 249 imza doğrulaması yaptırırdı.
	for i := 1; i < len(b.Transactions); i++ {
		tx := &b.Transactions[i]
		if err := tx.checkFormat(); err != nil {
			return fmt.Errorf("işlem %d: %w", i, err)
		}
		if err := tx.CheckExpiry(b.Index); err != nil {
			return fmt.Errorf("işlem %d: %w", i, err)
		}
	}
	for i := 1; i < len(b.Transactions); i++ {
		if err := b.Transactions[i].verifySignature(bc.params); err != nil {
			return fmt.Errorf("işlem %d: %w", i, err)
		}
	}
	// Ücretler yalnızca VerifyStateless'tan geçtikten (Fee >= 0) sonra toplanır.
	want, err := coinbaseValue(BlockSubsidy(b.Index, bc.params), b.Transactions[1:])
	if err != nil {
		return err
	}
	if cb.Amount != want {
		return fmt.Errorf("%w: tutar %d, beklenen %d (ödül + ücretler)", ErrBadCoinbase, cb.Amount, want)
	}
	return nil
}

// coinbaseValue blok ödülü (BlockSubsidy) ile işlem ücretlerinin toplamını taşma
// kontrolüyle hesaplar. Ücretler negatifse ErrNegativeFee döner.
func coinbaseValue(subsidy int64, txs []Transaction) (int64, error) {
	total := subsidy
	for i := range txs {
		if txs[i].Fee < 0 {
			return 0, ErrNegativeFee
		}
		if total > math.MaxInt64-txs[i].Fee {
			return 0, fmt.Errorf("%w: ücret toplamı", ErrOverflow)
		}
		total += txs[i].Fee
	}
	return total, nil
}

// checkStateful bloğu zincir ucuna göre kontrol eder ve işlemleri view üzerinde uygular
// (diske yazmadan). Saklanmadan önce tam doğrulanmış (kimlik, PoW, gövde) bloklar için çağrılır.
// Ebeveyn ve medyan zaman indeksten gelir: atanın gövdesi okunmaz (budama hazırlığı).
func (bc *Blockchain) checkStateful(b *Block, prev *indexEntry, view *stateView) error {
	if b.Index != prev.Height+1 {
		return ErrBadIndex
	}
	if b.PrevHash != prev.Hash {
		return ErrBadPrevHash
	}
	mtp, err := bc.mtpLocked(prev.Hash, nil)
	if err != nil {
		return err
	}
	if b.Timestamp <= mtp {
		return ErrTimestampOld
	}
	if b.Timestamp > bc.now()+MaxFutureDrift {
		return ErrTimestampFuture
	}
	// Bu bloğun coinbase'i hemen alacaklandırılmaz (olgunluk); CoinbaseMaturity blok önceki
	// atanın coinbase'i işlemlerden önce alacaklandırılır, böylece aynı blokta harcanabilir.
	if err := bc.creditMaturedLocked(view, b.Index, prev.Hash); err != nil {
		return err
	}
	for i := 1; i < len(b.Transactions); i++ {
		if err := view.apply(&b.Transactions[i]); err != nil {
			return fmt.Errorf("işlem %d: %w", i, err)
		}
	}
	return nil
}

// isPermanentStatefulErr, aynı ebeveyn üzerinde sonucu zamanla değişmeyecek kural
// ihlallerini ayırır. ErrTimestampFuture önbelleğe alınmaz: saati biraz geride olan
// düğümler bloğu kalıcı reddedip ağı bölerdi. Disk/okuma hataları ve ErrCorruptState
// geçicidir; dürüst bir bloğu kalıcı olarak dışlamamalıdır.
func isPermanentStatefulErr(err error) bool {
	for _, perm := range []error{ErrTimestampOld, ErrBadNonce, ErrInsufficientBal, ErrOverflow, ErrNonPositiveAmount, ErrNegativeFee} {
		if errors.Is(err, perm) {
			return true
		}
	}
	return false
}

// rejectCache kalıcı olarak geçersiz blok özetlerini sınırlı boyutta tutar.
type rejectCache struct {
	mu    sync.Mutex
	set   map[string]struct{}
	order []string
}

const rejectCacheSize = 4096

func (c *rejectCache) has(h string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.set[h]
	return ok
}

func (c *rejectCache) add(h string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.set == nil {
		c.set = map[string]struct{}{}
	}
	if _, ok := c.set[h]; ok {
		return
	}
	if len(c.order) >= rejectCacheSize {
		delete(c.set, c.order[0])
		c.order = c.order[1:]
	}
	c.set[h] = struct{}{}
	c.order = append(c.order, h)
}

// writeGenesis boş veritabanına genesis bloğunu, indeks kaydını, yükseklik tablosunu, şemayı
// ve ağ kimliğini tek bir atomik batch ile yazar. Genesis'in tek işlemi sıfır değerli
// coinbase'dir: bakiye yazılmaz (premine yok).
func (bc *Blockchain) writeGenesis(g *Block) error {
	e, err := newIndexEntry(g, nil)
	if err != nil {
		return err
	}
	e.Status = statusValid
	e.CbTo, e.CbValue = "", 0 // genesis hiçbir şey alacaklandırmaz (premine yok)
	data, err := json.Marshal(g)
	if err != nil {
		return fmt.Errorf("blok serileştirilemedi: %w", err)
	}
	batch := new(leveldb.Batch)
	batch.Put([]byte(g.Hash), data)
	if err := bc.putEntry(batch, e); err != nil {
		return err
	}
	batch.Put([]byte(heightKey(0)), []byte(g.Hash))
	if err := putBlockTxs(batch, g); err != nil {
		return err
	}
	batch.Put([]byte(keyLastHash), []byte(g.Hash))
	batch.Put([]byte(keySchema), []byte(schemaVersion))
	batch.Put([]byte(keyGenesis), []byte(g.Hash))
	if err := bc.db.Write(batch, &opt.WriteOptions{Sync: true}); err != nil {
		return localIOErr("genesis diske yazılamadı", err)
	}
	bc.addToIndex(e)
	bc.main[0] = g.Hash
	bc.tip = e
	bc.lastHash = g.Hash
	return nil
}

// readMeta açılışta son blok, şema sürümü ve genesis kayıtlarını get ile okur. "lh" yoksa
// (yeni dizin) found false'tur. Okuma hatası ErrLocalIO'dur; eksik ya da tutmayan şema
// ErrSchemaMismatch, eksik ya da tutmayan genesis ErrGenesisMismatch'tir. Okuma hatası
// eskiden genesis tutmazlığı diye raporlanırdı: operatör sağlam dizini başka ağın dizini sanıp
// silebilirdi.
func readMeta(get func([]byte, *opt.ReadOptions) ([]byte, error), p *Params) (last []byte, found bool, err error) {
	last, err = get([]byte(keyLastHash), nil)
	if errors.Is(err, leveldb.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, localIOErr("son blok kaydı okunamadı", err)
	}
	schema, err := get([]byte(keySchema), nil)
	if err != nil && !errors.Is(err, leveldb.ErrNotFound) {
		return nil, false, localIOErr("şema sürümü okunamadı", err)
	}
	if err != nil || string(schema) != schemaVersion {
		return nil, false, fmt.Errorf("%w (diskte %q, beklenen %q)", ErrSchemaMismatch, schema, schemaVersion)
	}
	stored, err := get([]byte(keyGenesis), nil)
	if err != nil && !errors.Is(err, leveldb.ErrNotFound) {
		return nil, false, localIOErr("genesis kaydı okunamadı", err)
	}
	if err != nil || string(stored) != p.GenesisHash {
		return nil, false, fmt.Errorf("%w: diskte %q, %s genesis'i %s", ErrGenesisMismatch, stored, p.Name, p.GenesisHash)
	}
	return last, true, nil
}

// dbEmpty veritabanında hiç anahtar olmadığını söyler. Tarama hatası ErrLocalIO'dur: eskiden
// okunamayan dizin boş sayılır ve üstüne genesis yazılırdı.
func dbEmpty(db *leveldb.DB) (bool, error) {
	it := db.NewIterator(nil, nil)
	nonEmpty := it.First()
	err := it.Error()
	it.Release()
	if err != nil {
		return false, localIOErr("veritabanı taranamadı", err)
	}
	return !nonEmpty, nil
}

func (bc *Blockchain) getBlock(hash string) (*Block, error) {
	data, err := bc.db.Get([]byte(hash), nil)
	if errors.Is(err, leveldb.ErrNotFound) {
		return nil, &missingDataError{hash: hash, kind: dataBody, cause: err}
	}
	if err != nil {
		return nil, localIOErr("blok okunamadı ("+hash+")", err)
	}
	var block Block
	if err := json.Unmarshal(data, &block); err != nil {
		return nil, fmt.Errorf("%w: blok %s: %v", ErrCorruptState, hash, err)
	}
	return &block, nil
}

func (bc *Blockchain) readInt(key string) (int64, error) {
	data, err := bc.db.Get([]byte(key), nil)
	if errors.Is(err, leveldb.ErrNotFound) {
		return 0, nil // Hiç işlem görmemiş adres
	}
	if err != nil {
		return 0, localIOErr("durum okunamadı ("+key+")", err)
	}
	v, err := strconv.ParseInt(string(data), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %s", ErrCorruptState, key)
	}
	return v, nil
}

func (bc *Blockchain) Close() error {
	bc.closeMu.Lock()
	defer bc.closeMu.Unlock()
	bc.mu.Lock()
	defer bc.mu.Unlock()
	return bc.db.Close()
}

// stateView henüz yazılmamış durum değişikliklerini bellekte tutar; okumalar base'den
// (disk ya da reorg sırasında bir overlay) yapılır. Aynı bloktaki işlemler kümülatif kontrol
// edilir (çift harcama koruması).
type stateView struct {
	bc       *Blockchain
	base     kvReader
	balances map[string]int64
	nonces   map[string]uint64
}

func newStateView(bc *Blockchain) *stateView {
	return &stateView{bc: bc, base: bc, balances: map[string]int64{}, nonces: map[string]uint64{}}
}

func (v *stateView) readInt(key string) (int64, error) {
	s, ok, err := v.base.getRaw(key)
	if err != nil || !ok {
		return 0, err // hiç işlem görmemiş adres
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %s", ErrCorruptState, key)
	}
	return n, nil
}

func (v *stateView) balance(addr string) (int64, error) {
	if b, ok := v.balances[addr]; ok {
		return b, nil
	}
	return v.readInt(prefixBalance + addr)
}

func (v *stateView) nonce(addr string) (uint64, error) {
	if n, ok := v.nonces[addr]; ok {
		return n, nil
	}
	n, err := v.readInt(prefixNonce + addr)
	return uint64(n), err
}

// commitTo view'deki değişiklikleri overlay'e uygular ve geri alma kaydını döndürür: her
// anahtarın overlay'deki önceki değeri (yoksa nil; geri almada anahtar silinir, 0 yazılmaz).
func (v *stateView) commitTo(o *overlay) ([]undoItem, error) {
	vals := map[string]string{}
	for addr, bal := range v.balances {
		vals[prefixBalance+addr] = strconv.FormatInt(bal, 10)
	}
	for addr, n := range v.nonces {
		vals[prefixNonce+addr] = strconv.FormatUint(n, 10)
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	undo := make([]undoItem, 0, len(keys))
	for _, k := range keys {
		prev, ok, err := o.getRaw(k)
		if err != nil {
			return nil, err
		}
		item := undoItem{Key: k}
		if ok {
			p := prev
			item.Prev = &p
		}
		undo = append(undo, item)
		nv := vals[k]
		o.set(k, &nv)
	}
	return undo, nil
}

func (v *stateView) credit(addr string, amount int64) error {
	bal, err := v.balance(addr)
	if err != nil {
		return err
	}
	if amount < 0 || bal > math.MaxInt64-amount {
		return ErrOverflow
	}
	v.balances[addr] = bal + amount
	return nil
}

// apply imzası doğrulanmış bir transferi uygular: sıra, bakiye ve taşma kontrolü.
// Hata durumunda view değişmez.
func (v *stateView) apply(tx *Transaction) error {
	n, err := v.nonce(tx.Sender)
	if err != nil {
		return err
	}
	if tx.Nonce != n+1 {
		return fmt.Errorf("%w: beklenen %d, gelen %d", ErrBadNonce, n+1, tx.Nonce)
	}
	sb, err := v.balance(tx.Sender)
	if err != nil {
		return err
	}
	if tx.Amount <= 0 {
		return ErrNonPositiveAmount
	}
	if tx.Fee < 0 {
		return ErrNegativeFee
	}
	if tx.Amount > math.MaxInt64-tx.Fee {
		return fmt.Errorf("%w: tutar + ücret", ErrOverflow)
	}
	debit := tx.Amount + tx.Fee
	if sb < debit {
		return fmt.Errorf("%w: mevcut %d, istenen %d (tutar + ücret)", ErrInsufficientBal, sb, debit)
	}
	rb, err := v.balance(tx.Receiver)
	if err != nil {
		return err
	}
	if rb > math.MaxInt64-tx.Amount {
		return ErrOverflow
	}
	v.balances[tx.Sender] = sb - debit
	v.balances[tx.Receiver] = rb + tx.Amount
	v.nonces[tx.Sender] = n + 1
	return nil
}
