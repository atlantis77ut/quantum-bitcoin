package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/util"
)

// Zincir seçimi (kullanıcı kararı, 2026-11-08): uzlaşmada saf "en çok birikmiş iş" kuralı
// geçerlidir, reorg derinliğine sınır yoktur. Eşit işte ilk görülen kalır; yalnızca kesin
// olarak daha fazla iş taşıyan zincire geçilir. Params.ReorgAlarmDepth'ten derin bir reorg
// zinciri değiştirir ama yüksek sesle alarm verir (DeepReorgAlarm); alarm diske yazılır ve
// yalnızca operatör temizler (bkz. reorgalarm.go).
//
// Disk düzeni: blok gövdeleri ham 64 hex özet anahtarındadır; diğer anahtarların hepsi '_'
// içeren öneklerle başlar ve özetlerle çakışmaz.
const (
	prefixIndex  = "idx_"  // idx_<özet>  → indexEntry (JSON)
	prefixHeight = "h_"    // h_<16 hex yükseklik> → ana zincirdeki blok özeti
	prefixUndo   = "undo_" // undo_<özet> → bloğun dokunduğu anahtarların önceki değerleri

	// Yan zincir depolama politikası (uzlaşma kuralı değil, DoS sınırı). Ucun bu kadar
	// gerisinden çatallanan ve uçtan fazla iş taşımayan, tek tek gelen yan bloklar saklanmaz;
	// daha derin reorg'lar başlık öncelikli senkronizasyonla gelir (bkz. sync.go). Disk ve G/Ç
	// bütçesidir (kullanıcı kararı 2026-11-11): alarm derinliğinden ve blok süresinden
	// bağımsız bir blok sayısıdır.
	MaxSideForkDepth = 200

	// MaxBlocksPerHeight bir yükseklikte saklanan en fazla blok sayısıdır (ana blok dahil);
	// uçtan fazla iş taşıyan aday bu sınıra takılmaz.
	MaxBlocksPerHeight = 4
)

const (
	statusStored  uint8 = 1 // gövde doğrulandı, durumca henüz bağlanmadı
	statusValid   uint8 = 2 // en az bir kez ana zincire bağlandı
	statusInvalid uint8 = 3 // durum kuralı ihlali ya da geçersiz bir ataya sahip
)

var (
	ErrKnownBlock     = errors.New("blok zaten biliniyor")
	ErrSideChainLimit = errors.New("yan zincir depolama sınırı aşıldı")
)

// indexEntry blok indeksindeki bir bloğun başlık özetidir. Bits ve Timestamp, ileride
// LWMA'nın ebeveyn zincirinden hedef hesaplayabilmesi için saklanır.
type indexEntry struct {
	Hash      string `json:"hash"`
	Prev      string `json:"prev"`
	Height    int64  `json:"height"`
	Bits      uint32 `json:"bits"`
	Timestamp int64  `json:"timestamp"`
	Work      string `json:"work"` // genesis dahil birikmiş iş, hex
	Status    uint8  `json:"status"`

	// Başlığın geri kalanı: eşlere başlık sunarken disk okumadan yeniden kurulur.
	Version    uint32 `json:"version"`
	MerkleRoot string `json:"merkle_root"`
	Nonce      uint64 `json:"nonce"`

	// AnchorTime bu bloğun zincirindeki 1. bloğun zamanıdır (ASERT çapası, bkz. asert.go):
	// zorluk her blokta ata yürümeden hesaplanır. Genesis'te 0.
	AnchorTime int64 `json:"anchor_time"`

	// Coinbase alıcısı ve tutarı (ödül + ücretler): olgunlaşınca gövde okunmadan
	// alacaklandırılır. Yalnızca gövdesi doğrulanıp saklanan bloklar için anlamlıdır.
	CbTo    string `json:"cb_to,omitempty"`
	CbValue int64  `json:"cb_value,omitempty"`

	work *big.Int
}

// blockWork bir bloğun iş katkısıdır: 2^256 / (hedef + 1).
func blockWork(bits uint32) (*big.Int, error) {
	t, err := TargetFromBits(bits)
	if err != nil {
		return nil, err
	}
	num := new(big.Int).Lsh(big.NewInt(1), 256)
	return num.Div(num, new(big.Int).Add(t, big.NewInt(1))), nil
}

// newIndexEntry bloğun indeks kaydını kurar; parent nil ise blok genesis'tir.
func newIndexEntry(b *Block, parent *indexEntry) (*indexEntry, error) {
	w, err := blockWork(b.Bits)
	if err != nil {
		return nil, err
	}
	parentWork, parentAnchor := new(big.Int), int64(0)
	if parent != nil {
		parentWork, parentAnchor = parent.work, parent.AnchorTime
	}
	total := new(big.Int).Add(parentWork, w)
	e := &indexEntry{Hash: b.Hash, Prev: b.PrevHash, Height: b.Index, Bits: b.Bits,
		Timestamp: b.Timestamp, Work: total.Text(16), Status: statusStored, work: total,
		Version: b.Version, MerkleRoot: b.MerkleRoot, Nonce: b.Nonce}
	if parent != nil {
		e.AnchorTime = childAnchorTime(b.Index, b.Timestamp, parentAnchor)
	}
	if len(b.Transactions) > 0 {
		e.CbTo, e.CbValue = b.Transactions[0].Receiver, b.Transactions[0].Amount
	}
	return e, nil
}

// creditMaturedLocked, height yüksekliğindeki blok bağlanırken olgunlaşan coinbase'i
// (height − CoinbaseMaturity yüksekliğindeki atanın ödülü + ücretleri) view'e alacaklandırır.
// Ata parentHash'ten indeks üzerinden yürünerek bulunur; bc.main kullanılmaz, çünkü reorg
// sırasında ana zincir tablosu henüz eski dalı gösterir. Genesis hiçbir şey alacaklandırmaz.
func (bc *Blockchain) creditMaturedLocked(v *stateView, height int64, parentHash string) error {
	m := height - bc.params.CoinbaseMaturity
	if m < 1 {
		return nil
	}
	e, ok := bc.index[parentHash]
	for ok && e.Height > m {
		e, ok = bc.index[e.Prev]
	}
	if !ok || e.Height != m || e.CbTo == "" {
		return fmt.Errorf("%w: olgunlaşan coinbase atası yok (yükseklik %d)", ErrCorruptState, m)
	}
	if e.CbValue == 0 {
		return nil
	}
	return v.credit(e.CbTo, e.CbValue)
}

func heightKey(h int64) string { return prefixHeight + fmt.Sprintf("%016x", h) }

func (bc *Blockchain) putEntry(batch *leveldb.Batch, e *indexEntry) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	batch.Put([]byte(prefixIndex+e.Hash), data)
	return nil
}

// addToIndex bellekteki indeks yapılarını günceller (diske yazım çağıranın batch'indedir).
func (bc *Blockchain) addToIndex(e *indexEntry) {
	bc.index[e.Hash] = e
	bc.children[e.Prev] = append(bc.children[e.Prev], e.Hash)
	if e.Status != statusInvalid {
		bc.perHeight[e.Height]++ // geçersiz bloklar yükseklik yuvası tüketmez
	}
}

// loadIndex blok indeksini ve ana zincir yükseklik tablosunu diskten belleğe okur.
func (bc *Blockchain) loadIndex() error {
	it := bc.db.NewIterator(util.BytesPrefix([]byte(prefixIndex)), nil)
	for it.Next() {
		var e indexEntry
		if err := json.Unmarshal(it.Value(), &e); err != nil {
			it.Release()
			return fmt.Errorf("%w: indeks kaydı: %v", ErrCorruptState, err)
		}
		w, ok := new(big.Int).SetString(e.Work, 16)
		if !ok {
			it.Release()
			return fmt.Errorf("%w: indeks işi %q", ErrCorruptState, e.Work)
		}
		e.work = w
		bc.addToIndex(&e)
	}
	it.Release()
	if err := it.Error(); err != nil {
		return localIOErr("indeks kayıtları taranamadı", err)
	}
	it = bc.db.NewIterator(util.BytesPrefix([]byte(prefixHeight)), nil)
	for it.Next() {
		h, err := strconv.ParseInt(string(it.Key()[len(prefixHeight):]), 16, 64)
		if err != nil {
			it.Release()
			return fmt.Errorf("%w: yükseklik anahtarı", ErrCorruptState)
		}
		bc.main[h] = string(it.Value())
	}
	it.Release()
	if err := it.Error(); err != nil {
		return localIOErr("yükseklik kayıtları taranamadı", err)
	}
	return nil
}

func (bc *Blockchain) isMain(e *indexEntry) bool { return bc.main[e.Height] == e.Hash }

// forkPoint e'nin ana zincirle ortak son atasını döndürür.
func (bc *Blockchain) forkPoint(e *indexEntry) (*indexEntry, error) {
	for !bc.isMain(e) {
		p, ok := bc.index[e.Prev]
		if !ok {
			return nil, fmt.Errorf("%w: indekste ata eksik (%s)", ErrCorruptState, e.Prev)
		}
		e = p
	}
	return e, nil
}

// precheckLocked bloğun ebeveynine göre yapılan ucuz denetimlerdir; yalnızca bellekteki indekse
// bakar ve PoW'dan ÖNCE çalışır. Sıra (docs/MAINNET-ONCESI.md madde 7): bilinen blok → ebeveyn
// (bilinmiyor, geçersiz) → beklenen bits → yükseklik = ebeveyn + 1 → yan zincir depolama sınırları →
// medyan zaman. Dönen ebeveyn PoW'un yüksekliğini verir (ebeveyn + 1).
//
// Durum değiştirmez: buradaki hiçbir ret ret önbelleğine yazılmaz. Çağıran bu aşamada yalnızca
// kimliği doğrulamıştır (checkedHeader), PoW'u değil; ret önbelleğe yazılsaydı iş harcamadan üretilen
// bloklar önbelleği doldurup gerçek kayıtları dışarı iterdi. Retlerin hepsi indeksten yeniden
// üretilir; aynı blok yeniden gönderilirse bedeli birkaç tablo aramasıdır.
// Okuma ya da yazma kilidi altında çağrılır.
func (bc *Blockchain) precheckLocked(b *Block) (*indexEntry, error) {
	if _, ok := bc.index[b.Hash]; ok {
		return nil, ErrKnownBlock
	}
	parent, ok := bc.index[b.PrevHash]
	if !ok {
		return nil, ErrBadPrevHash
	}
	if parent.Status == statusInvalid {
		return nil, ErrKnownInvalid
	}
	// Zorluk yalnızca ebeveyne bağlıdır.
	if want := bc.params.nextBits(parent.Height, parent.Timestamp, parent.AnchorTime); b.Bits != want {
		return nil, ErrBadDifficulty
	}
	if b.Index != parent.Height+1 {
		return nil, ErrBadIndex
	}
	// Yan zincir sınırı yalnızca bellekteki indekse bakar: sınıra takılan blok önbelleğe
	// alınmadığından tekrar tekrar gönderilebilir, bu yolun ucuz kalması gerekir. Başlıkları
	// doğrulanmış, ucun işini aşan bir zincirin blokları (syncAllow) sınıra takılmaz.
	if _, allowed := bc.syncAllow[b.Hash]; !allowed && parent.Hash != bc.tip.Hash {
		e, err := newIndexEntry(b, parent)
		if err != nil {
			return nil, err
		}
		if e.work.Cmp(bc.tip.work) <= 0 {
			fork, err := bc.forkPoint(parent)
			if err != nil {
				return nil, err
			}
			if bc.tip.Height-fork.Height > MaxSideForkDepth || bc.perHeight[b.Index] >= MaxBlocksPerHeight {
				return nil, ErrSideChainLimit
			}
		}
	}
	mtp, err := bc.mtpLocked(parent.Hash, nil) // indeksten: disk okuması yok
	if err != nil {
		return nil, err
	}
	if b.Timestamp <= mtp {
		return nil, ErrTimestampOld
	}
	return parent, nil
}

// Blok saklama ve zincire geçiş yolundaki eşzamanlı yazmalar (writeSync).
const (
	opStoreBlock  = "blok diske yazılamadı"
	opMarkInvalid = "indeks yazılamadı"
	opChainUpdate = "zincir güncellenemedi"
)

// writeSync batch'i eşzamanlı yazar; hata yerel disk hatasıdır (ErrLocalIO, behind.go): eşin
// kusuru değildir, blok geçersiz işaretlenmez. Testler writeFault ile yazma hatası verir.
func (bc *Blockchain) writeSync(batch *leveldb.Batch, op string) error {
	var err error
	if bc.writeFault != nil {
		err = bc.writeFault(op)
	}
	if err == nil {
		err = bc.db.Write(batch, &opt.WriteOptions{Sync: true})
	}
	if err != nil {
		return localIOErr(op, err)
	}
	return nil
}

// storeAndActivateLocked gövdesi doğrulanmış bloğu indekse ve diske yazar; ucun işini
// geçiyorsa en çok iş taşıyan zincire geçer. Yazma kilidi altında çağrılır.
func (bc *Blockchain) storeAndActivateLocked(b *Block) error {
	parent, err := bc.precheckLocked(b)
	if err != nil {
		return err
	}
	e, err := newIndexEntry(b, parent)
	if err != nil {
		return err
	}
	data, err := json.Marshal(b)
	if err != nil {
		return fmt.Errorf("blok serileştirilemedi: %w", err)
	}
	batch := new(leveldb.Batch)
	batch.Put([]byte(b.Hash), data)
	if err := bc.putEntry(batch, e); err != nil {
		return err
	}
	if err := bc.writeSync(batch, opStoreBlock); err != nil {
		return err
	}
	bc.addToIndex(e)
	delete(bc.syncAllow, b.Hash)
	if e.work.Cmp(bc.tip.work) <= 0 {
		bc.log.Info("yan blok saklandı (uçtan fazla iş taşımıyor)", "index", b.Index, "hash", b.Hash)
		return nil
	}
	return bc.activateLocked(e)
}

// ErrRetryDeferred düğüm bildiği daha çok işli zincire geçemezken (behind.go) bilinen bir bloğun
// yeniden gönderiminin geçişi yeniden denemediğini söyler: son başarısız denemeden bu yana
// retryDefer (TargetSpacing) geçmedi. Yerel durumdur, eşin kusuru değildir (IsLocalDataErr).
var ErrRetryDeferred = errors.New("düğüm geride: bilinen bloğun geçiş denemesi ertelendi")

// retryKnownLocked, indekste saklı ve uçtan fazla iş taşıyan bir blok (ör. geçiş geçici bir
// hatayla — disk, saat geri gitmesi — yarım kaldıysa) yeniden gönderildiğinde zincire geçişi
// yeniden dener. Gövde saklanmadan önce doğrulandığından imza doğrulaması yapılmaz.
//
// Düğüm gerideyken her deneme geçilemeyen dalın gövdelerini yazma kilidi altında yeniden okuyup
// özetler; yeniden gönderim bedavadır. Bu yüzden son başarısız denemeden sonra retryDefer
// saniye içinde gelen yeniden gönderim denemez (ErrRetryDeferred). Saat geri gittiyse
// (geçen süre negatif) ertelenmez. Yeni blok saklanınca geçiş her zaman denenir (yeni iş ister).
func (bc *Blockchain) retryKnownLocked(hash string) error {
	e, ok := bc.index[hash]
	if !ok || e.Status == statusInvalid || e.work.Cmp(bc.tip.work) <= 0 {
		return ErrKnownBlock
	}
	if bc.behind != "" && bc.retryDefer > 0 {
		if d := bc.now() - bc.behindTriedAt; d >= 0 && d < bc.retryDefer {
			return ErrRetryDeferred
		}
	}
	return bc.activateLocked(e)
}

// RetryBehind düğüm gerideyken kayıttaki hedefe geçişi kendiliğinden yeniden dener; ağ katmanı
// her senkronizasyon turunda çağırır. Kayıt yoksa ya da hedef artık uçtan ağır veya geçerli
// değilse bir şey yapmaz (nil). Kayıttaki hedef son retryDefer saniye içinde denendiyse (yeni
// blok, yeniden gönderim ya da bu yol) denemez: ErrRetryDeferred. Bekleme yalnızca o hedefin
// denemesine bakar: başka bir başarısız dalın yeniden gönderimi kendiliğinden denemeyi
// erteletemez. Böylece onarımdan (disk, eksik veri) sonra geçiş yeniden gönderim, yeni blok
// ya da yeniden başlatma beklemeden, retryDefer dolduktan sonraki ilk senkronizasyon turunun
// başında olur (yavaş eşler bir turu dakikalarca uzatabilir).
// Maliyet kayıt dururken aralık başına en çok bir tam denemedir.
func (bc *Blockchain) RetryBehind() error {
	bc.mu.Lock()
	defer bc.mu.Unlock()
	e, ok := bc.index[bc.behind]
	if bc.behind == "" || !ok || e.Status == statusInvalid || e.work.Cmp(bc.tip.work) <= 0 {
		return nil
	}
	if bc.behindTriedFor == e.Hash {
		if d := bc.now() - bc.behindTriedAt; d >= 0 && d < bc.retryDefer {
			return ErrRetryDeferred
		}
	}
	return bc.activateLocked(e)
}

// markInvalidLocked bloğu ve indeksteki tüm torunlarını geçersiz işaretler.
func (bc *Blockchain) markInvalidLocked(batch *leveldb.Batch, e *indexEntry) error {
	stack := []*indexEntry{e}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur.Status != statusInvalid {
			bc.perHeight[cur.Height]--
		}
		cur.Status = statusInvalid
		bc.rejected.add(cur.Hash)
		if err := bc.putEntry(batch, cur); err != nil {
			return err
		}
		for _, h := range bc.children[cur.Hash] {
			if c, ok := bc.index[h]; ok && c.Status != statusInvalid {
				stack = append(stack, c)
			}
		}
	}
	return nil
}

// activateLocked ana zinciri target'a taşır: çatal noktasına kadar geri sarar, yeni dalı
// bağlar ve bütün durum değişikliğini (bakiyeler, nonce'lar, undo kayıtları, yükseklik
// tablosu, uç) tek bir atomik batch ile yazar. Yeni daldaki bir blok durum kuralını ihlal
// ederse o blok ve torunları geçersiz işaretlenir; geçerli önek uçtan fazla iş taşıyorsa
// zincir öneke geçer, taşımıyorsa uç değişmez. Yalnızca bağlanacak blokların gövdesi okunur
// (ebeveyn ve medyan zaman indeksten, geri sarılan blokların indeks anahtarları indeks geri alma
// kaydından gelir). Bağlanacak bir bloğun gövdesi ya da geri sarılacak bir bloğun undo veya
// indeks geri alma kaydı diskte yoksa hata eskisi gibi döner (geçiş yok, geçersiz işaret yok) ve
// kalıcı eksik veri alarmı verilir (dataalarm.go). Bağlanacak gövde diskten okununca başlığına
// yeniden bağlanır (connectBody): bozuksa eksik gövde gibi davranılır (geçiş yok, geçersiz işaret
// yok, alarm). Gövdesi doğrulanmış blokta yükseklik, önceki özet ya da medyan zaman hatası yerel
// indeks bozulmasıdır: geçiş olmaz, blok geçersiz işaretlenmez (aşağıda). Deneme uçtan ağır ve
// geçersiz olmayan bir hedefe ulaşamadan dönerse geride kalma kaydı güncellenir (behind.go).
func (bc *Blockchain) activateLocked(target *indexEntry) (err error) {
	defer func() {
		var md *missingDataError
		if errors.As(err, &md) {
			bc.dataAlarmLocked(md, target)
		}
		bc.noteBehindLocked(target, err)
		if err != nil && bc.behind != "" {
			// yeniden gönderimin seyreltilmesi (retryKnownLocked) ve kendiliğinden yeniden deneme (RetryBehind)
			bc.behindTriedAt = bc.now()
			bc.behindTriedFor = target.Hash
		}
	}()
	fork, err := bc.forkPoint(target)
	if err != nil {
		return err
	}
	var branch []*indexEntry
	for e := target; e.Hash != fork.Hash; e = bc.index[e.Prev] {
		branch = append(branch, e)
	}
	for i, j := 0, len(branch)-1; i < j; i, j = i+1, j-1 {
		branch[i], branch[j] = branch[j], branch[i]
	}
	if err := bc.probeAlarmBodyLocked(branch); err != nil {
		return err
	}

	ov := newOverlay(bc)
	var disconnected []*indexEntry
	for e := bc.tip; e.Hash != fork.Hash; e = bc.index[e.Prev] {
		undo, err := bc.loadUndo(e.Hash)
		if err != nil {
			return err
		}
		for _, u := range undo {
			ov.set(u.Key, u.Prev)
		}
		disconnected = append(disconnected, e)
	}

	batch := new(leveldb.Batch)
	invalid := new(leveldb.Batch) // geçersizlik işaretleri, geçiş olsa da olmasa da yazılır
	newTip := fork
	var connected []*indexEntry
	var txPuts []txIndexPut // bağlanan blokların işlem indeksi kayıtları (txindex.go)
	var failErr error
	for _, e := range branch {
		b, err := bc.connectBody(e.Hash)
		if err != nil {
			return err
		}
		prev, ok := bc.index[e.Prev] // ebeveyn indeksten: gövdesi okunmaz (budama hazırlığı)
		if !ok {
			return fmt.Errorf("%w: ebeveyn indekste yok (%s)", ErrCorruptState, e.Prev)
		}
		v := &stateView{bc: bc, base: ov, balances: map[string]int64{}, nonces: map[string]uint64{}}
		if err := bc.checkStateful(b, prev, v); err != nil {
			// Yükseklik, önceki özet ve medyan zaman saklamadan önce aynı indeks verisiyle
			// denetlendi (precheckLocked) ve gövde yukarıda özetine bağlandı: bu üç hata burada
			// ancak yerel indeks bozulmasından doğabilir. Dürüst blok torunlarıyla birlikte
			// kalıcı geçersiz işaretlenmez; geçiş olmaz, alarm verilmez (kullanıcı kararı
			// 2026-11-17).
			if errors.Is(err, ErrBadIndex) || errors.Is(err, ErrBadPrevHash) || errors.Is(err, ErrTimestampOld) {
				if bc.indexWarn != e.Hash { // yeniden gönderimle log satırı harcatılamasın
					bc.indexWarn = e.Hash
					bc.log.Error("blok indeksi gövdeyle tutmuyor (yerel bozulma); zincire geçilmedi, blok geçersiz işaretlenmedi",
						"index", e.Height, "hash", e.Hash, "neden", err)
				}
				return fmt.Errorf("%w: %s bloğunun indeks kaydı gövdesiyle tutmuyor: %v", ErrCorruptState, e.Hash, err)
			}
			failErr = err
			if isPermanentStatefulErr(err) {
				if err := bc.markInvalidLocked(invalid, e); err != nil {
					return err
				}
				bc.log.Warn("blok durum kontrolünden geçmedi, geçersiz işaretlendi", "index", e.Height, "hash", e.Hash, "neden", err)
			}
			break
		}
		undo, err := v.commitTo(ov)
		if err != nil {
			return err
		}
		data, err := json.Marshal(undo)
		if err != nil {
			return err
		}
		batch.Put([]byte(prefixUndo+e.Hash), data)
		puts, err := blockTxPuts(b)
		if err != nil {
			return err
		}
		iundo, err := indexUndoData(puts)
		if err != nil {
			return err
		}
		batch.Put([]byte(prefixIndexUndo+e.Hash), iundo)
		txPuts = append(txPuts, puts...)
		connected = append(connected, e)
		newTip = e
	}

	if invalid.Len() > 0 {
		if err := bc.writeSync(invalid, opMarkInvalid); err != nil {
			return err
		}
	}
	if failErr != nil && newTip.work.Cmp(bc.tip.work) <= 0 {
		return failErr // geçiş yok: uç ve durum değişmez
	}

	ov.writeTo(batch)
	for _, e := range disconnected {
		batch.Delete([]byte(prefixUndo + e.Hash))
		batch.Delete([]byte(prefixIndexUndo + e.Hash))
	}
	for h := newTip.Height + 1; h <= bc.tip.Height; h++ {
		batch.Delete([]byte(heightKey(h)))
	}
	// İşlem indeksi: önce geri sarılanlar silinir, sonra bağlananlar yazılır (iki dalda da
	// bulunan işlemde yeni dal kazanır; txindex.go). Geri sarılan blokların anahtarları gövde
	// okunmadan indeks geri alma kayıtlarından gelir; kayıtlar birer birer okunur (derin reorg'da
	// bellek büyümesin).
	for _, e := range disconnected {
		keys, err := bc.loadIndexUndo(e.Hash)
		if err != nil {
			return err
		}
		for _, k := range keys {
			batch.Delete([]byte(k))
		}
	}
	for _, p := range txPuts {
		batch.Put(p.key, p.value)
	}
	for _, e := range connected {
		batch.Put([]byte(heightKey(e.Height)), []byte(e.Hash))
		if e.Status != statusValid {
			cp := *e
			cp.Status = statusValid
			if err := bc.putEntry(batch, &cp); err != nil {
				return err
			}
		}
	}
	batch.Put([]byte(keyLastHash), []byte(newTip.Hash))
	alarm, err := bc.reorgAlarmLocked(batch, int64(len(disconnected)), fork, newTip)
	if err != nil {
		return err
	}
	if err := bc.writeSync(batch, opChainUpdate); err != nil {
		return err
	}

	// Disk yazıldı; bellekteki görünümü eşitle.
	for h := newTip.Height + 1; h <= bc.tip.Height; h++ {
		delete(bc.main, h)
	}
	for _, e := range connected {
		bc.main[e.Height] = e.Hash
		e.Status = statusValid
	}
	oldTip := bc.tip
	bc.tip = newTip
	bc.lastHash = newTip.Hash

	if n := len(disconnected); n > 0 {
		bc.log.Warn("reorg: daha çok iş taşıyan zincire geçildi", "geri_sarilan", n,
			"baglanan", len(connected), "eski_uc", oldTip.Hash, "yeni_uc", newTip.Hash, "catal", fork.Height)
		if alarm != nil {
			bc.deepReorg = alarm
			bc.log.Error("DERİN REORG ALARMI: onayları durdurun ve operatöre danışın",
				"derinlik", n, "esik", bc.params.ReorgAlarmDepth, "catal", fork.Height, "olay", alarm.Count)
		}
	}
	for _, e := range connected {
		bc.log.Info("blok zincire eklendi", "index", e.Height, "hash", e.Hash)
	}
	return failErr
}

// connectBody zincire bağlanacak bloğun gövdesini diskten okur ve başlığına yeniden bağlar
// (verifyLoadedBlock: özet alanı, başlığın yeniden hesaplanan özeti, işlem sayısı, işlem
// kimliklerinden Merkle kökü; kimlik imzayı da kapsar). Her gövde yazılmadan önce bellekte tam
// doğrulandığından tutmazlık yerel bozulmadır (bellek hatası, yazılım hatası, elle kurcalama;
// diskteki bit bozulmasını çoğunlukla LevelDB'nin blok sağlaması okuma hatası olarak yakalar, o
// hata burada sınıflandırılmaz). Doğrulanmayan gövde eskiden checkStateful'a girerdi: yanlış
// bakiye yazılabilir ya da dürüst blok kalıcı geçersiz işaretlenebilirdi. Çözülemeyen ya da
// başlığıyla tutmayan gövde dataCorruptBody türünde eksik veri hatasıdır (ErrCorruptState'i de
// sarar): çağıran geçmez, geçersiz işaretlemez, kalıcı alarm verir (dataalarm.go). Bedeli zincir
// yazma kilidi altında dolu blok başına ~1,4 MB SHA256'dır.
func (bc *Blockchain) connectBody(hash string) (*Block, error) {
	bc.bodyLoads.Add(1)
	b, err := bc.getBlock(hash)
	if err == nil {
		_, err = verifyLoadedBlock(hash, b)
	}
	if err == nil {
		return b, nil
	}
	if errors.Is(err, ErrCorruptState) { // eksik gövde (leveldb.ErrNotFound) ve okuma hataları değil
		return nil, &missingDataError{hash: hash, kind: dataCorruptBody, cause: err}
	}
	return nil, err
}

// probeAlarmBodyLocked, eksik veri alarmı bu daldaki bir bloğun gövdesinin eksik ya da bozuk
// olduğunu söylüyorsa geçişten önce yalnızca o gövdeyi yoklar; hâlâ okunamıyorsa connectBody'nin
// hatasını döndürür ve geçiş denemesi geri sarılacak blokların kayıtlarını ve dalın önekini
// yeniden okumadan biter. Alarm o bloğun bütün atalarının bir denemede geçildiğini gösterir;
// eksik gövdede tam deneme de geçiş yapmaz, geçersiz işaretlemez. Sonuç şu istisnalar dışında
// aynıdır: alarmdan sonra ortaya çıkan bir sorun (atada FTL'e takılan zaman damgası — saat geri
// gittiyse tam deneme o atanın öncesindeki ağır öneke geçerdi —, yeni eksik undo ya da ata
// gövdesi, indeks tutmazlığı, G/Ç hatası) alarmdaki gövde onarılana kadar görülmez; deneme eksik
// veri hatasıyla biter, alarm kaydı eski bloğu gösterir. Eş bunu tetikleyemez: alarm yalnızca
// yerel veri hatasından kurulur. Gövde düzeldiyse tam deneme yapılır (o gövde bir kez fazla
// okunur). Alarm kaydı böylece son başarısız gövdenin ipucudur; -clear-data-alarm ile silinirse
// sonraki deneme eskisi gibi tamdır.
func (bc *Blockchain) probeAlarmBodyLocked(branch []*indexEntry) error {
	a := bc.dataAlarm
	if a == nil || (a.Kind != dataBody && a.Kind != dataCorruptBody) {
		return nil
	}
	for _, e := range branch {
		if e.Hash == a.Hash {
			_, err := bc.connectBody(e.Hash)
			return err
		}
	}
	return nil
}

// TipHash ana zincirin ucundaki bloğun özetidir.
func (bc *Blockchain) TipHash() string {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return bc.lastHash
}

// DeepReorgAlarm, düğüm Params.ReorgAlarmDepth'ten derin bir reorg yaşadıysa ve alarm
// operatörce temizlenmediyse true döner (yeniden başlatma alarmı silmez). Borsa
// entegrasyonları bu durumda onay bildirmeyi durdurmalıdır.
func (bc *Blockchain) DeepReorgAlarm() bool {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return bc.deepReorg != nil
}

// recoverBestLocked açılışta, indekste uçtan fazla iş taşıyan geçerli bir blok varsa
// (ör. blok saklandıktan sonra zincire geçmeden çökme) zinciri ona taşır.
func (bc *Blockchain) recoverBestLocked() error {
	var cands []*indexEntry
	for _, e := range bc.index {
		if e.Status != statusInvalid && e.work.Cmp(bc.tip.work) > 0 {
			cands = append(cands, e)
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].work.Cmp(cands[j].work) > 0 })
	for _, e := range cands {
		if e.Status == statusInvalid || e.work.Cmp(bc.tip.work) <= 0 {
			continue
		}
		if err := bc.activateLocked(e); err != nil {
			bc.log.Warn("açılışta zincire geçilemedi", "hash", e.Hash, "neden", err)
		}
	}
	return nil
}

// undoItem bir anahtarın bloktan önceki değeridir; Prev nil ise anahtar yoktu.
type undoItem struct {
	Key  string  `json:"k"`
	Prev *string `json:"p"`
}

func (bc *Blockchain) loadUndo(hash string) ([]undoItem, error) {
	data, err := bc.db.Get([]byte(prefixUndo+hash), nil)
	if errors.Is(err, leveldb.ErrNotFound) {
		return nil, &missingDataError{hash: hash, kind: dataUndo, cause: ErrCorruptState}
	}
	if err != nil {
		return nil, localIOErr("undo kaydı okunamadı ("+hash+")", err)
	}
	var undo []undoItem
	if err := json.Unmarshal(data, &undo); err != nil {
		return nil, fmt.Errorf("%w: undo kaydı (%s): %v", ErrCorruptState, hash, err)
	}
	return undo, nil
}

// kvReader durum anahtarlarını okur; ok=false anahtarın olmadığı anlamına gelir.
type kvReader interface {
	getRaw(key string) (val string, ok bool, err error)
}

func (bc *Blockchain) getRaw(key string) (string, bool, error) {
	data, err := bc.db.Get([]byte(key), nil)
	if errors.Is(err, leveldb.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, localIOErr("durum okunamadı ("+key+")", err)
	}
	return string(data), true, nil
}

// overlay diske yazılmamış anahtar değişikliklerini tutar; nil değer silinmiş anahtardır.
type overlay struct {
	base kvReader
	kv   map[string]*string
}

func newOverlay(base kvReader) *overlay { return &overlay{base: base, kv: map[string]*string{}} }

func (o *overlay) getRaw(key string) (string, bool, error) {
	if v, ok := o.kv[key]; ok {
		if v == nil {
			return "", false, nil
		}
		return *v, true, nil
	}
	return o.base.getRaw(key)
}

func (o *overlay) set(key string, v *string) { o.kv[key] = v }

func (o *overlay) writeTo(batch *leveldb.Batch) {
	keys := make([]string, 0, len(o.kv))
	for k := range o.kv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v := o.kv[k]; v == nil {
			batch.Delete([]byte(k))
		} else {
			batch.Put([]byte(k), []byte(*v))
		}
	}
}
