package wallet

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"time"

	"quantum-bitcoin/core"
	"quantum-bitcoin/crypto"
)

// Geçmiş dosyası cüzdan dosyasının yanındaki ikinci kayıt dosyasıdır (HistoryPath). Bekleyen işlem
// kaydı "sonucu henüz kapatılmamış tek işlem"dir ve kapanınca silinir; geçmiş, kapanan her kaydı
// sonucuyla birlikte saklar. Cüzdan ondan üç şey öğrenir.
//
// Sayaç (next_nonce): cüzdan yalnızca kendi saydığı nonce ile imzalar ve düğümün bildirdiği sıradaki
// nonce buna eşit değilse imzalamaz (Prepare). Sayaç, altındaki her nonce'u hangi işlemin
// harcadığını cüzdanın bildiği en küçük nonce'tur; kendiliğinden yalnızca tam üstünde duran kayıt
// kapanırken bir oynar (closeOwn), başka her fark düğümden içe aktarmayla ve kullanıcının onayıyla
// giderilir (reconcile.go). Böylece zincirin gerisinde kalmış bir düğümün bildirdiği eski nonce'la
// ya da cüzdanın başka bir kopyasının bu dosyanın bilmediği ödemelerinin üstüne kendiliğinden imza
// atılmaz.
//
// Yinelenen ödeme: kayıt kapandıktan sonra da ödemenin yapılıp yapılmadığı sorulabilir (Request,
// ResolveRequest) ve aynı alıcıya aynı tutarda onaylanmış bir ödeme varken aynısı istenirse cüzdan
// bunu görür (FindDuplicate).
//
// Gözden geçirme işaretleri (reviewed): istek kimliği taşımayan bir ödeme, aynı alıcıya aynı tutardaki
// kimlikli isteklerden birinin ödemesi olabilir (elle ya da cüzdanın başka bir kopyasından yapılmış)
// ve cüzdan hangisi olduğunu bilemez; öyle bir ödeme varken o alıcıya o tutardaki kimlikli istek
// sorulmadan imzalanmaz. Kullanıcı o ödemelere bakıp işaretlerse (Review) o alıcı ve tutar için bir
// işaret yazılır: işaret, o ana kadar öğrenilmiş kimliksiz ödemeleri kapsar, sonradan öğrenileni
// kapsamaz (Unidentified).
//
// Kapatılmış kayıtların izlenmesi: bir onay kesinlik değildir. Son kapatılan kayıtların imzalı
// işlemleri (recent) saklanır; kapatılmış bir kayıt düğümün söylediğiyle çelişirse (onaylandı denen
// işlem reorg ile zincirden düşmüş ve nonce'u boşta kalmış ya da yapılmadı denen son işlem sonradan
// onaylanmış) kayıt o işlemle yeniden açılır (WatchLast); işlem, önündeki düşmüş işlemlerle
// birlikte, kayıt izlenirken düğüme yeniden gönderilir (ResolvePending, Resubmit).
//
// Kesinleşme sınırı (settled_nonce): altındaki her nonce'un bilinen onaylı kaydı düğümün zincirinde
// ExpiryDepth'ten fazla onayla görülmüştür ve yeniden sorulmaz. Sınır ile sayaç arasındaki
// nonce'ların kayıtları her imzadan önce düğüme sorulur (CheckRecent): sığ bir reorg, kapatılmış
// bir işlemin yerine cüzdanın başka bir kopyasının işlemini koymuş olabilir; o zaman nonce sayısı
// tutar, içerik tutmaz ve bu dosya o ödemeyi bilmeden aynısını imzalayabilirdi. Sınır yalnızca
// gözlemle ilerler (kayıt kapatılırken ve uzlaştırmada); kaydın yüksekliğinden hesaplanmaz.
//
// Kayıtlar yalnızca eklenir, hiçbiri değiştirilmez ya da sessizce atılmaz: bir işlemin sonucu
// değişirse aynı işlem kimliğiyle yeni bir kayıt eklenir ve o işlem için en yeni kayıt geçerlidir
// (etkin kayıt). Gözden geçirme işaretleri kayıt değildir: bir alıcı ve tutarın işareti yenisiyle
// değiştirilir. İşaret kayıtların sırasına dayanır; kayıtların yalnızca eklenmesi onun da dayanağıdır.
// Geçmiş gizli veri taşımaz, ama alıcıları, tutarları ve istek kimliklerini açık taşır; parolayla
// doğrulanmaz ve cüzdan dosyasının yoluna bağlıdır (kopyayla taşınmaz).
const (
	historyFormat   = "qbtc-wallet-history"
	historyVersion  = 1
	historySuffix   = ".history.json"
	maxHistoryBytes = 32 << 20

	// HistoryLimit geçmişteki kayıt sayısının üst sınırıdır: dolunca send yeni işlem imzalamaz.
	// Okuma, kayıt kapatma ve uzlaştırma bu sınıra takılmaz (onların sınırı maxHistoryBytes'tır).
	HistoryLimit = 10000
	// HistoryWarn bu sayıdan sonra send'in sınıra yaklaşıldığını söylediği kayıt sayısıdır.
	HistoryWarn = 9000
	// recentKeep imzalı işlemi saklanan son kapatılmış kayıt sayısıdır.
	recentKeep = 8
)

// Bir kaydın sonucu.
const (
	// OutcomeConfirmed: işlem düğümün ana zincirindeydi (ödeme yapıldı).
	OutcomeConfirmed = "confirmed"
	// OutcomeExpired: işlem zincire girmedi ve süresi doldu (ödeme yapılmadı).
	OutcomeExpired = "expired"
	// OutcomeConflicted: işlemin nonce'unu zincirde başka bir işlem harcadı ve işlemin süresi doldu
	// (ödeme bu işlemle yapılmadı; Record.ConflictWith harcayan işlemdir).
	OutcomeConflicted = "conflicted"
)

// Bir kaydın kaynağı.
const (
	// SourceClose: cüzdanın kendi işlem kaydı pending -close ile kapatıldı.
	SourceClose = "close"
	// SourceImport: bu dosyanın bilmediği, zincirde bu hesaptan onaylanmış bir işlem
	// pending -reconcile ile düğümden içe aktarıldı.
	SourceImport = "import"
	// SourceReconcile: kaydın sonucu pending -reconcile ile yazıldı.
	SourceReconcile = "reconcile"
)

var (
	ErrBadHistory     = errors.New("geçmiş dosyası geçersiz")
	ErrHistoryChanged = errors.New("geçmiş dosyası bu sırada değişti (dosyaya başka bir program dokunmuş); hiçbir şey yazılmadı, komutu yeniden verin")
	ErrHistoryFull    = errors.New("geçmiş dosyası dolu")
	ErrBadRequestID   = errors.New("istek kimliği geçersiz")
	// ErrUnreconciled geçmişte sayacın altında olmayan, onaylanmış bir işlem varken döner: aradaki
	// nonce'ları harcayan işlemleri bu dosya bilmiyordur.
	ErrUnreconciled = errors.New("geçmişte sayacın üstünde onaylanmış bir işlem var")
)

// requestIDForm istek kimliğinin yazımıdır: 1–64 karakter, harf ya da rakamla başlar.
var requestIDForm = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$`)

// CheckRequestID istek kimliğinin yazımını denetler: 1–64 karakter; İngilizce harf, rakam ve
// "_.:-"; ilk karakter harf ya da rakam. Büyük ve küçük harf ayrıdır.
func CheckRequestID(id string) error {
	if !requestIDForm.MatchString(id) {
		return fmt.Errorf("%w: 1–64 karakter olmalı, harf ya da rakamla başlamalı ve yalnızca İngilizce harf, rakam ve _ . : - içermeli", ErrBadRequestID)
	}
	return nil
}

// Record geçmişteki bir kayıttır: bir işlem ve kaydın yazıldığı andaki sonucu. Alıcı zincirdeki
// biçimiyle (hesap kimliği) durur; komutlar adres olarak gösterir.
type Record struct {
	TxID         string `json:"txid"`
	RequestID    string `json:"request_id,omitempty"`
	Receiver     string `json:"receiver"`
	Amount       int64  `json:"amount"`
	Fee          int64  `json:"fee"`
	Nonce        uint64 `json:"nonce"`
	ExpiryHeight int64  `json:"expiry_height"`
	Signed       string `json:"signed,omitempty"`        // imza zamanı; içe aktarılan işlemde boş
	Outcome      string `json:"outcome"`                 // Outcome* sabitleri
	Height       int64  `json:"height,omitempty"`        // OutcomeConfirmed: işlemin bloğunun yüksekliği
	ConflictWith string `json:"conflict_with,omitempty"` // OutcomeConflicted: nonce'u harcayan işlem
	TipHeight    int64  `json:"tip_height"`              // sonuç yazılırken düğümün ucu
	Closed       string `json:"closed"`                  // kaydın yazıldığı zaman
	Source       string `json:"source"`                  // Source* sabitleri
}

// recentTx imzalı işlemi saklanan kapatılmış bir kayıttır (bekleyen işlem kaydının içeriği).
type recentTx struct {
	TxID        string           `json:"txid"`
	RequestID   string           `json:"request_id,omitempty"`
	Created     string           `json:"created"`
	Transaction core.Transaction `json:"transaction"`
}

// reviewMark bir alıcıya bir tutarda yapılmış kimliksiz ödemelerin gözden geçirildiğini söyler
// (History.Review). Records işaretin konduğu andaki kayıt sayısıdır: işaret, "yapıldı" durumunu ilk
// Records kayıt içinde öğrendiği ödemeleri kapsar, sonradan öğrenileni kapsamaz (History.Unidentified).
type reviewMark struct {
	Receiver string `json:"receiver"`
	Amount   int64  `json:"amount"`
	Records  int    `json:"records"`
	Marked   string `json:"marked"` // işaretin konduğu zaman
}

type historyFile struct {
	Format       string       `json:"format"`
	Version      int          `json:"version"`
	Network      string       `json:"network"`
	Genesis      string       `json:"genesis"`
	Account      string       `json:"account"`
	NextNonce    uint64       `json:"next_nonce"`
	SettledNonce uint64       `json:"settled_nonce"`
	Records      []Record     `json:"records"`
	Recent       []recentTx   `json:"recent"`
	Reviewed     []reviewMark `json:"reviewed,omitempty"` // işaret yoksa alan yazılmaz
}

// History cüzdanın geçmişidir (dosya belgesi yukarıda). LoadHistory ile okunur; değişiklikler
// yalnızca bu paketin kapatma, uzlaştırma ve gözden geçirme (Review) işlevleriyle yapılır ve her
// biri dosyayı atomik olarak yeniden yazar.
type History struct {
	path string
	h    Header
	p    *core.Params
	raw  []byte // dosyanın okunan içeriği; nil: dosya yok
	f    historyFile
	eff  map[string]int // işlem kimliği → etkin (en yeni) kaydının sırası
}

// Closed kapatılmış bir kayıt ve cüzdanın o işlem için sakladığı imzalı işlemdir.
type Closed struct {
	Record  Record
	Pending Pending
}

// HistoryPath cüzdan dosyasına ait geçmiş dosyasının yoludur.
func HistoryPath(walletPath string) string {
	return walletPath + historySuffix
}

// LoadHistory geçmişi okur ve doğrular. Dosya yoksa boş bir geçmiş döner (sayaç 1): hiç ödeme
// yapmamış ya da geçmişi olmayan (kopya, restore, bu sürümden önce kullanılmış) cüzdan dosyası.
// Öyle bir dosyanın hesabından zincirde işlem varsa düğümün sıradaki nonce'u sayacı tutmaz ve
// cüzdan uzlaştırılana kadar imzalamaz. Doğrulanamayan geçmiş ErrBadHistory'dir: cüzdan hangi
// ödemeleri yaptığını bilemez; imzalamaz, kayıt kapatmaz ve dosyayı kendiliğinden silmez.
func LoadHistory(path string, h Header, p *core.Params) (*History, error) {
	if p == nil || p.Name != h.Network {
		return nil, ErrNetworkMismatch
	}
	hs := &History{path: path, h: h, p: p}
	data, err := readRegular(path, maxHistoryBytes)
	if errors.Is(err, os.ErrNotExist) {
		// Hedefi olmayan bir sembolik bağ "dosya yok" gibi okunur ama yerine dosya yazılamaz: boş geçmiş
		// sayılırsa kayıt hiç kapatılamazdı.
		if _, lerr := os.Lstat(path); !errors.Is(lerr, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s okunamıyor (hedefi olmayan bir sembolik bağ olabilir)", ErrBadHistory, path)
		}
		hs.f = historyFile{Format: historyFormat, Version: historyVersion, Network: h.Network, Genesis: p.GenesisHash, Account: h.AccountID,
			NextNonce: 1, SettledNonce: 1}
		hs.eff = map[string]int{}
		return hs, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %s okunamadı: %v", ErrBadHistory, path, err)
	}
	if hs.f, hs.eff, err = parseHistory(data, h, p); err != nil {
		return nil, fmt.Errorf("%w (%s)", err, path)
	}
	hs.raw = data
	return hs, nil
}

// parseHistory geçmiş dosyasının içeriğini çözer ve doğrular.
func parseHistory(data []byte, h Header, p *core.Params) (historyFile, map[string]int, error) {
	bad := func(format string, a ...any) (historyFile, map[string]int, error) {
		return historyFile{}, nil, fmt.Errorf("%w: %s", ErrBadHistory, fmt.Sprintf(format, a...))
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f historyFile
	if err := dec.Decode(&f); err != nil {
		return bad("JSON çözülemedi: %v", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return bad("dosyada tek bir JSON nesnesi olmalı")
	}
	if f.Format != historyFormat || f.Version != historyVersion {
		return bad("biçim %q sürüm %d", f.Format, f.Version)
	}
	if f.Network != h.Network {
		return bad("geçmiş %q ağı için, cüzdan %q ağında", f.Network, h.Network)
	}
	if f.Genesis != p.GenesisHash {
		return bad("geçmiş başka bir zincire ait (genesis %q; %s ağının bugünkü genesis'i %s). Test ağı sıfırlandıysa eski zincirin "+
			"geçmişi bu zincirde geçmez: dosyayı başka bir ada taşıyın", f.Genesis, p.Name, p.GenesisHash)
	}
	if f.Account != h.AccountID {
		return bad("geçmiş bu cüzdanın hesabına ait değil")
	}
	if f.NextNonce < 1 {
		return bad("next_nonce alanı 1'den küçük")
	}
	if f.SettledNonce < 1 || f.SettledNonce > f.NextNonce {
		return bad("settled_nonce alanı 1 ile next_nonce arasında olmalı")
	}
	eff := make(map[string]int, len(f.Records))
	for i := range f.Records {
		r := &f.Records[i]
		if err := r.check(h.AccountID); err != nil {
			return bad("%d. kayıt: %v", i+1, err)
		}
		if j, ok := eff[r.TxID]; ok && !r.follows(&f.Records[j]) {
			return bad("%d. kayıt aynı işlemin (%s) önceki kaydıyla uyuşmuyor", i+1, r.TxID)
		}
		eff[r.TxID] = i
	}
	// Kesinleşme sınırının altındaki her nonce'un onaylı bir kaydı olmalıdır: sınır, kaydı olmayan
	// bir nonce'un üstünden atlatılırsa o nonce'u harcayan işlem bir daha sorulmazdı.
	confirmed := make(map[uint64]bool, len(eff))
	for _, i := range eff {
		if r := &f.Records[i]; r.Outcome == OutcomeConfirmed {
			confirmed[r.Nonce] = true
		}
	}
	for n := uint64(1); n < f.SettledNonce; n++ {
		if !confirmed[n] {
			return bad("settled_nonce %d, ama %d nonce'unun onaylanmış kaydı yok", f.SettledNonce, n)
		}
	}
	if len(f.Recent) > recentKeep {
		return bad("recent alanında %d işlem var, en çok %d olabilir", len(f.Recent), recentKeep)
	}
	seen := make(map[string]bool, len(f.Recent))
	for i := range f.Recent {
		t := &f.Recent[i]
		tx := &t.Transaction
		if _, err := time.Parse(time.RFC3339, t.Created); err != nil {
			return bad("recent %d: created alanı okunamadı", i+1)
		}
		if err := tx.VerifyStateless(p); err != nil {
			return bad("recent %d: işlem doğrulanamadı: %v", i+1, err)
		}
		if tx.Sender != h.AccountID {
			return bad("recent %d: işlem bu cüzdanın adresinden değil", i+1)
		}
		if t.TxID != tx.ID() || seen[t.TxID] {
			return bad("recent %d: txid alanı işlemin kimliği değil ya da işlem iki kez yazılmış", i+1)
		}
		seen[t.TxID] = true
		j, ok := eff[t.TxID]
		if !ok {
			return bad("recent %d: işlemin (%s) kaydı yok", i+1, t.TxID)
		}
		if r := &f.Records[j]; r.RequestID != t.RequestID || r.Signed != t.Created || r.Receiver != tx.Receiver || r.Amount != tx.Amount ||
			r.Fee != tx.Fee || r.Nonce != tx.Nonce || r.ExpiryHeight != tx.ExpiryHeight {
			return bad("recent %d: işlem (%s) kaydıyla uyuşmuyor", i+1, t.TxID)
		}
	}
	// Gözden geçirme işaretleri: bir alıcı ve tutar için en çok bir işaret. İşaret, kapsadığı kayıtların
	// (ilk Records kayıt) içinde o alıcıya o tutarda, istek kimliği taşımayan, "onaylandı" yazan bir
	// kayıt bulunmasını ister: Review başka türlüsünü yazmaz ve kayıtlar yalnızca eklendiği için bu
	// sonradan bozulmaz. Hiçbir ödemeyi kapsamayan ya da kayıt sayısını aşan işaret reddedilir.
	if len(f.Reviewed) > 0 {
		type class struct {
			receiver string
			amount   int64
		}
		first := map[class]int{}
		for i := range f.Records {
			r := &f.Records[i]
			if r.Outcome != OutcomeConfirmed || r.RequestID != "" {
				continue
			}
			k := class{r.Receiver, r.Amount}
			if _, ok := first[k]; !ok {
				first[k] = i
			}
		}
		marked := map[class]bool{}
		for i := range f.Reviewed {
			m := &f.Reviewed[i]
			k := class{m.Receiver, m.Amount}
			if _, err := time.Parse(time.RFC3339, m.Marked); err != nil {
				return bad("reviewed %d: marked alanı okunamadı", i+1)
			}
			if marked[k] {
				return bad("reviewed %d: aynı alıcı ve tutar iki kez işaretlenmiş", i+1)
			}
			marked[k] = true
			if j, ok := first[k]; !ok || m.Records <= j || m.Records > len(f.Records) {
				return bad("reviewed %d: işaret, kayıtların içinde o alıcıya o tutarda yapılmış kimliksiz bir ödemeyi kapsamıyor "+
					"(records %d, geçmişte %d kayıt)", i+1, m.Records, len(f.Records))
			}
		}
	}
	return f, eff, nil
}

// check kaydın alanlarını denetler; account cüzdanın hesap kimliğidir.
func (r *Record) check(account string) error {
	if !core.IsHashHex(r.TxID) {
		return errors.New("txid alanı bir işlem kimliği değil")
	}
	if r.RequestID != "" && CheckRequestID(r.RequestID) != nil {
		return errors.New("request_id alanı geçersiz")
	}
	if !crypto.IsValidAccountID(r.Receiver) || r.Receiver == account {
		return errors.New("receiver alanı başka bir hesabın kimliği olmalı")
	}
	if r.Amount <= 0 || r.Fee < 0 || r.Nonce < 1 || r.ExpiryHeight < 1 || r.TipHeight < 0 {
		return errors.New("tutar, ücret, nonce ya da yükseklik alanı geçersiz")
	}
	if r.Signed != "" {
		if _, err := time.Parse(time.RFC3339, r.Signed); err != nil {
			return errors.New("signed alanı okunamadı")
		}
	}
	if _, err := time.Parse(time.RFC3339, r.Closed); err != nil {
		return errors.New("closed alanı okunamadı")
	}
	switch r.Outcome {
	case OutcomeConfirmed:
		// İşlem son kullanma yüksekliğinden sonraki bir blokta onaylanamaz.
		if r.Height < 1 || r.Height > r.ExpiryHeight || r.ConflictWith != "" {
			return errors.New("onaylanmış kayıtta height 1 ile expiry_height arasında olmalı, conflict_with boş olmalı")
		}
	case OutcomeExpired:
		if r.Height != 0 || r.ConflictWith != "" {
			return errors.New("süresi dolmuş kayıtta height ve conflict_with boş olmalı")
		}
	case OutcomeConflicted:
		if r.Height != 0 || !core.IsHashHex(r.ConflictWith) || r.ConflictWith == r.TxID {
			return errors.New("çakışmış kayıtta height boş, conflict_with başka bir işlemin kimliği olmalı")
		}
	default:
		return fmt.Errorf("outcome alanı %q", r.Outcome)
	}
	switch r.Source {
	case SourceClose, SourceReconcile:
	case SourceImport:
		if r.Outcome != OutcomeConfirmed || r.RequestID != "" || r.Signed != "" {
			return errors.New("içe aktarılan kayıt onaylanmış olmalı; istek kimliği ve imza zamanı taşımaz")
		}
	default:
		return fmt.Errorf("source alanı %q", r.Source)
	}
	return nil
}

// follows kaydın, aynı işlemin önceki kaydının (prev) ardından gelebileceğini söyler: sonuç dışındaki
// alanlar aynı olmalıdır. Tek ayrıcalık: içe aktarılarak tanınmış bir işlemin kaydı imza zamanı ve
// istek kimliği taşımaz; cüzdan aynı işlemin kendi kaydını sonradan kapatırsa (işlemi bu anahtarla
// başka bir kopya imzalamış, kayıt dosyası buraya taşınmış) yeni kayıt ikisini de taşıyabilir. Bir
// kez yazılan imza zamanı ve istek kimliği sonraki kayıtlarda değişmez.
func (r *Record) follows(prev *Record) bool {
	if r.TxID != prev.TxID || r.Receiver != prev.Receiver || r.Amount != prev.Amount || r.Fee != prev.Fee || r.Nonce != prev.Nonce ||
		r.ExpiryHeight != prev.ExpiryHeight {
		return false
	}
	return (prev.Signed == "" && prev.RequestID == "") || (r.Signed == prev.Signed && r.RequestID == prev.RequestID)
}

// revised kaydın uzlaştırmada yazılan yeni sonucudur: işlem aynı, sonuç yeni.
func (r Record) revised(outcome string, height int64, conflict string, tip int64, now time.Time) Record {
	r.Outcome, r.Height, r.ConflictWith, r.TipHeight, r.Closed, r.Source = outcome, height, conflict, tip, stamp(now), SourceReconcile
	return r
}

// Path geçmiş dosyasının yoludur.
func (hs *History) Path() string { return hs.path }

// Exists geçmiş dosyasının diskte olduğunu söyler.
func (hs *History) Exists() bool { return hs.raw != nil }

// NextNonce cüzdanın sayacıdır: imzalayacağı sıradaki işlemin nonce'u.
func (hs *History) NextNonce() uint64 { return hs.f.NextNonce }

// Settled kesinleşme sınırıdır: altındaki her nonce'un bilinen onaylı kaydı düğümün zincirinde
// ExpiryDepth'ten fazla onayla görülmüştür. Sayaçtan büyük olmaz.
func (hs *History) Settled() uint64 { return hs.f.SettledNonce }

// Len geçmişteki kayıt sayısıdır (aynı işlemin birden çok kaydı ayrı sayılır).
func (hs *History) Len() int { return len(hs.f.Records) }

// Snapshot geçmiş dosyasının okunduğu andaki içeriğidir (dosya yoksa nil): iki okuma arasında
// dosyanın değişip değişmediği bununla karşılaştırılır.
func (hs *History) Snapshot() []byte { return hs.raw }

// CheckRoom geçmişte yeni bir işlem için yer olduğunu denetler; yoksa ErrHistoryFull döner. closing,
// o işlemden önce geçmişe yazılacak kayıtların sayısıdır (kapatılacak açık kayıt; yoksa 0).
func (hs *History) CheckRoom(closing int) error {
	n := len(hs.f.Records)
	if n+closing < HistoryLimit {
		return nil
	}
	note := ""
	if n < HistoryLimit {
		note = " (kapatılacak kayıtla birlikte)"
	}
	return fmt.Errorf("%w%s: %d kayıt var, sınır %d. Cüzdan kayıt atmaz ve bu sürümde geçmişi bölen bir komut yoktur", ErrHistoryFull,
		note, n, HistoryLimit)
}

// SigningNonce cüzdanın imzalayacağı nonce'u (sayaç) verir. Geçmişte sayacın altında olmayan bir
// nonce'la onaylanmış bir işlem varsa ErrUnreconciled döner: o işlemle sayaç arasındaki nonce'ları
// harcayan ödemeleri bu dosya bilmiyordur (ör. geçmişi olmayan dosyada kapatılmış eski bir kayıt)
// ve düğüm sayaçla aynı nonce'u bildirse bile zincirin gerisinde kalmış olmalıdır.
func (hs *History) SigningNonce() (uint64, error) {
	if r := hs.ahead(hs.f.NextNonce); r != nil {
		return 0, fmt.Errorf("%w: cüzdanın sayacı %d, %s işlemi nonce %d ile onaylanmış", ErrUnreconciled, hs.f.NextNonce, r.TxID, r.Nonce)
	}
	return hs.f.NextNonce, nil
}

// ahead nonce'u from'dan küçük olmayan, etkin sonucu "onaylandı" olan kayıtlardan en büyük
// nonce'lusunu döndürür; yoksa nil.
func (hs *History) ahead(from uint64) *Record {
	var out *Record
	for _, i := range hs.eff {
		if r := &hs.f.Records[i]; r.Outcome == OutcomeConfirmed && r.Nonce >= from && (out == nil || r.Nonce > out.Nonce) {
			out = r
		}
	}
	return out
}

// Record txid kimlikli işlemin etkin (en yeni) kaydını döndürür.
func (hs *History) Record(txid string) (Record, bool) {
	if r := hs.effective(txid); r != nil {
		return *r, true
	}
	return Record{}, false
}

func (hs *History) effective(txid string) *Record {
	if i, ok := hs.eff[txid]; ok {
		return &hs.f.Records[i]
	}
	return nil
}

// byNonce etkin kayıtları nonce'larına göre verir (kayıt sırasıyla).
func (hs *History) byNonce() map[uint64][]*Record {
	out := map[uint64][]*Record{}
	for i := range hs.f.Records {
		if r := &hs.f.Records[i]; hs.eff[r.TxID] == i {
			out[r.Nonce] = append(out[r.Nonce], r)
		}
	}
	return out
}

// Last cüzdanın kapattığı son kendi kaydıdır (içe aktarılanlar sayılmaz); yoksa nil.
func (hs *History) Last() *Closed {
	if len(hs.f.Recent) == 0 {
		return nil
	}
	return hs.closed(&hs.f.Recent[len(hs.f.Recent)-1])
}

func (hs *History) closed(t *recentTx) *Closed {
	// Zaman ve kayıt yüklenirken doğrulanmıştır (parseHistory).
	created, _ := time.Parse(time.RFC3339, t.Created)
	return &Closed{Record: *hs.effective(t.TxID), Pending: Pending{TxID: t.TxID, RequestID: t.RequestID, Created: created, Tx: t.Transaction}}
}

// Request id istek kimliğini taşıyan işlemlerin etkin kayıtlarını eskiden yeniye döndürür: o
// isteğin denemeleri.
func (hs *History) Request(id string) []Record {
	var out []Record
	for i := range hs.f.Records {
		if r := &hs.f.Records[i]; r.RequestID == id && hs.eff[r.TxID] == i {
			out = append(out, *r)
		}
	}
	return out
}

// RequestMismatch id istek kimliği daha önce başka bir alıcı ya da tutarla kullanıldıysa o kaydı
// döndürür. Aynı kimlik aynı ödeme demektir: kimliği başka bir ödemeye taşıyan istek imzalanmaz.
func (hs *History) RequestMismatch(id, receiver string, amount int64) *Record {
	for _, r := range hs.Request(id) {
		if r.Receiver != receiver || r.Amount != amount {
			return &r
		}
	}
	return nil
}

// like aynı alıcıya aynı tutardaki etkin kayıtları yeniden eskiye döndürür (her sonuçtan; içe
// aktarılanlar dahil). "Yeni", bu dosyanın işlemin şimdiki durumunu (ödeme yapıldı / yapılmadı)
// öğrendiği sıradır: işlemin, o durumu kesintisiz taşıyan son kayıtlarının ilkinin yeri. Yineleme
// denetiminde -repeat-of ve kimliksiz istek yalnızca en yeni ödemeye bakar (FindDuplicate): ondan
// eskiler, o ödeme imzalanırken ya da öğrenilirken zaten biliniyordu. Gözden geçirme işareti de bu
// sıraya dayanır (Unidentified). Bu yüzden sıra, neyin neden sonra öğrenildiğini vermelidir.
//
// Nonce sırası bunu vermez: sonradan içe aktarılan kimliksiz bir ödeme (cüzdanın başka bir kopyası
// yapmış), ondan önce imzalanmış daha büyük nonce'lu kimlikli bir ödemenin arkasında kalır ve hiç
// sorulmazdı. İşlemin en yeni kaydının yeri de vermez: uzlaştırma ve yeniden kapatma, sonucu
// değişmeyen eski bir ödemenin yeni yüksekliğini dosyanın sonuna yazar ve o ödeme, aynı anda içe
// aktarılan ödemenin önüne geçerdi. İşlemin ilk kaydının yeri de yetmez: "yapılmadı" diye kapatılıp
// sonradan onaylandığı öğrenilen ödeme, arada imzalanmış ödemelerin arkasında kalırdı.
func (hs *History) like(receiver string, amount int64) []*Record {
	out, _ := hs.learned(receiver, amount)
	return out
}

// learned like'ın kayıtlarını ve, işlem kimliğine göre, her işlemin şimdiki durumunu öğrendiği
// kaydın sırasını (since) verir.
func (hs *History) learned(receiver string, amount int64) ([]*Record, map[string]int) {
	// since: işlemin şimdiki durumunu taşıyan kesintisiz son kayıtlarının ilki; made: o durum (ödeme
	// yapıldı, yani onaylandı).
	since, made := map[string]int{}, map[string]bool{}
	var out []*Record
	for i := range hs.f.Records {
		r := &hs.f.Records[i]
		if r.Receiver != receiver || r.Amount != amount {
			continue
		}
		now := r.Outcome == OutcomeConfirmed
		if _, ok := since[r.TxID]; !ok || made[r.TxID] != now {
			since[r.TxID], made[r.TxID] = i, now
		}
		if hs.eff[r.TxID] == i {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b *Record) int { return cmp.Compare(since[b.TxID], since[a.TxID]) })
	return out, since
}

// Unidentified receiver'a amount tutarında yapılmış (etkin kaydı "onaylandı" yazan) ve istek kimliği
// taşımayan ödemeleri, yeniden eskiye (like sırası), iki öbekte döndürür: gözden geçirilmemişler
// (fresh) ve o alıcı ile tutarın işaretinin kapsadıkları (reviewed).
//
// İşaret, ödemenin "yapıldı" durumunu öğrendiği kaydın sırasına bakar (learned): işaret konduktan
// sonra kapatılan, içe aktarılan ya da onaylandığı sonradan öğrenilen ödeme kapsanmaz; "yapılmadı"
// yazılıp yeniden "onaylandı" yazılan ödeme de yeniden öğrenilmiş sayılır. Yalnızca bloğu değişen
// ödeme aynı ödemedir ve kapsanmış kalır. Kapsanan her ödeme, işaret konurken kullanıcıya gösterilen
// ödemelerden biridir: o an "onaylandı" yazıyordu ve kimliksizdi (bir kayda yazılan istek kimliği
// sonradan silinemez, Record.follows).
//
// Düğüme sorulmaz: geçmişte "yapılmadı" yazan ödeme, zincire sonradan girmiş olsa da burada yoktur
// (onu FindDuplicate'in sorgusu ve imzadan önceki sayaç denetimleri görür).
func (hs *History) Unidentified(receiver string, amount int64) (fresh, reviewed []Record) {
	covered := 0
	for i := range hs.f.Reviewed {
		if m := &hs.f.Reviewed[i]; m.Receiver == receiver && m.Amount == amount {
			covered = m.Records
		}
	}
	recs, since := hs.learned(receiver, amount)
	for _, r := range recs {
		switch {
		case r.Outcome != OutcomeConfirmed || r.RequestID != "":
		case since[r.TxID] < covered:
			reviewed = append(reviewed, *r)
		default:
			fresh = append(fresh, *r)
		}
	}
	return fresh, reviewed
}

// Review receiver'a amount tutarında yapılmış kimliksiz ödemeleri gözden geçirildi diye işaretler:
// işaret geçmişin şimdiki kayıtlarını kapsar ve o alıcı ile tutarın önceki işaretinin yerini alır.
// Gözden geçirilmemiş ödeme yoksa hiçbir şey yazılmaz. Kullanıcıya gösterilen ödemelerin bu geçmişin
// ödemeleri olduğunu çağıran sağlar: geçmişi, gösterdiği içerikle karşılaştırarak yeniden okur.
// Kayıt eklemez; dolu geçmişte de çalışır.
func (hs *History) Review(receiver string, amount int64, now time.Time) error {
	if fresh, _ := hs.Unidentified(receiver, amount); len(fresh) == 0 {
		return nil
	}
	return hs.update(func(w *History) bool {
		m := reviewMark{Receiver: receiver, Amount: amount, Records: len(w.f.Records), Marked: stamp(now)}
		for i := range w.f.Reviewed {
			if o := &w.f.Reviewed[i]; o.Receiver == receiver && o.Amount == amount {
				*o = m
				return true
			}
		}
		w.f.Reviewed = append(w.f.Reviewed, m)
		return true
	})
}

// UnpaidRequests receiver'a amount tutarında denemesi olan ve hiçbir denemesi geçmişte "onaylandı"
// yazmayan istek kimliklerini, geçmişteki sıralarıyla döndürür. Düğüme sorulmaz.
func (hs *History) UnpaidRequests(receiver string, amount int64) []string {
	var ids []string
	paid := map[string]bool{}
	for i := range hs.f.Records {
		r := &hs.f.Records[i]
		if r.RequestID == "" || r.Receiver != receiver || r.Amount != amount || hs.eff[r.TxID] != i {
			continue
		}
		if _, ok := paid[r.RequestID]; !ok {
			ids = append(ids, r.RequestID)
		}
		paid[r.RequestID] = paid[r.RequestID] || r.Outcome == OutcomeConfirmed
	}
	return slices.DeleteFunc(ids, func(id string) bool { return paid[id] })
}

// keptConfirmed imzalı işlemi saklanan, etkin sonucu "onaylandı" olan kayıtlardan en büyük
// nonce'lusunu döndürür; yoksa nil.
func (hs *History) keptConfirmed() *Closed {
	var out *recentTx
	for i := range hs.f.Recent {
		t := &hs.f.Recent[i]
		if hs.effective(t.TxID).Outcome == OutcomeConfirmed && (out == nil || t.Transaction.Nonce >= out.Transaction.Nonce) {
			out = t
		}
	}
	if out == nil {
		return nil
	}
	return hs.closed(out)
}

// hasConfirmed kayıtlardan birinin sonucunun "onaylandı" olduğunu söyler.
func hasConfirmed(recs []*Record) bool {
	return slices.ContainsFunc(recs, func(r *Record) bool { return r.Outcome == OutcomeConfirmed })
}

// settle kesinleşme sınırını n'ye ilerletir; bir şey değiştiyse true döner. Sınır geri alınmaz,
// sayacı geçmez ve onaylı kaydı olmayan bir nonce'un üstünden atlamaz (n, kayıtlar değişmeden önce
// yapılmış bir gözlemden geliyor olabilir).
func (hs *History) settle(n uint64) bool {
	n = min(n, hs.f.NextNonce)
	if n <= hs.f.SettledNonce {
		return false
	}
	at, old := hs.byNonce(), hs.f.SettledNonce
	for hs.f.SettledNonce < n && hasConfirmed(at[hs.f.SettledNonce]) {
		hs.f.SettledNonce++
	}
	return hs.f.SettledNonce != old
}

// kept düğümün zincirinden düşmüş olabilecek, cüzdanın onaylandı bildiği işlemleri döndürür:
// nonce'u from'dan başlayıp to'ya (hariç) kadar kesintisiz giden, etkin sonucu "onaylandı" olan
// ve imzalı işlemi saklanan kayıtlar, nonce sırasıyla. Yapılmadığı yazılan (süresi dolmuş,
// çakışmış) bir ödemenin işlemi döndürülmez: onu yeniden göndermek, yapılmadı denen ödemeyi
// yapardı. Aynı nonce'u taşıyan iki onaylı kayıt varsa (zincirde yerini başka işlem almış, süresi
// dolmamış kayıt) dizi orada kesilir.
func (hs *History) kept(from, to uint64) []core.Transaction {
	byNonce := map[uint64]*core.Transaction{}
	for i := range hs.f.Recent {
		t := &hs.f.Recent[i]
		if hs.effective(t.TxID).Outcome == OutcomeConfirmed {
			byNonce[t.Transaction.Nonce] = &t.Transaction
		}
	}
	confirmed := map[uint64]int{}
	for _, i := range hs.eff {
		if r := &hs.f.Records[i]; r.Outcome == OutcomeConfirmed {
			confirmed[r.Nonce]++
		}
	}
	var out []core.Transaction
	for n := from; n < to; n++ {
		tx, ok := byNonce[n]
		if !ok || confirmed[n] != 1 {
			break
		}
		out = append(out, *tx)
	}
	return out
}

func (hs *History) clone() *History {
	w := *hs
	w.f.Records = append([]Record(nil), hs.f.Records...)
	w.f.Recent = append([]recentTx(nil), hs.f.Recent...)
	w.f.Reviewed = append([]reviewMark(nil), hs.f.Reviewed...)
	w.eff = maps.Clone(hs.eff)
	return &w
}

// update değişikliği geçmişin bir kopyasına uygular ve kopyayı diske yazar; yazım başarılıysa hs
// yeni içeriği taşır, değilse olduğu gibi kalır. change bir şey değiştirmediyse (false) içerik
// yeniden yazılmaz, ama dosyanın dizin girdisi yine diske indirilir: aynı değişikliği yazan önceki
// bir komut, dosyayı yerine koyup dizini diske indiremeden hata vermiş olabilir; çağıran ancak
// bundan sonra bekleyen işlem kaydını siler.
func (hs *History) update(change func(w *History) bool) error {
	w := hs.clone()
	if !change(w) {
		if hs.raw == nil {
			return nil
		}
		if err := syncParent(hs.path); err != nil {
			return fmt.Errorf("geçmiş dosyası diske indirilemedi: %w", err)
		}
		return nil
	}
	if err := w.save(); err != nil {
		return err
	}
	*hs = *w
	return nil
}

// add kaydı geçmişin sonuna ekler; o işlemin etkin kaydı olur.
func (hs *History) add(r Record) {
	hs.f.Records = append(hs.f.Records, r)
	hs.eff[r.TxID] = len(hs.f.Records) - 1
}

// note cüzdanın kendi işleminin (pend) sonucunu geçmişe yazar ve imzalı işlemi recent'in sonuna
// koyar; bir şey değiştiyse true döner. Aynı sonuç zaten yazılmışsa (yarıda kalmış bir kapatma
// yineleniyor) kayıt eklenmez. İşlem geçmişe içe aktarılarak girmişse (imza zamanı ve istek kimliği
// yok) sonuç aynı olsa da kayıt eklenir: cüzdanın kendi kaydı ikisini de taşır (Record.follows).
// Sayaca dokunmaz.
func (hs *History) note(pend *Pending, outcome string, height int64, conflict string, tip int64, source string, now time.Time) bool {
	prev := hs.effective(pend.TxID)
	changed := prev == nil || prev.Outcome != outcome || prev.Height != height || prev.ConflictWith != conflict ||
		prev.Signed != stamp(pend.Created) || prev.RequestID != pend.RequestID
	if changed {
		hs.add(Record{TxID: pend.TxID, RequestID: pend.RequestID, Receiver: pend.Tx.Receiver, Amount: pend.Tx.Amount, Fee: pend.Tx.Fee,
			Nonce: pend.Tx.Nonce, ExpiryHeight: pend.Tx.ExpiryHeight, Signed: stamp(pend.Created), Outcome: outcome, Height: height,
			ConflictWith: conflict, TipHeight: tip, Closed: stamp(now), Source: source})
	}
	return hs.keep(pend) || changed
}

// closeOwn bekleyen işlem kaydı kapatılırken (ClosePending) sonucu geçmişe yazar ve sayacı
// günceller; bir şey değiştiyse true döner. Sayaç yalnızca şu iki durumda, bir oynar; başka her
// durumda yerinde kalır ve fark Prepare'de görülür:
//
// "Onaylandı" ve işlemin nonce'u tam sayaçtaysa sayaç bir artar (o nonce harcandı). Kaydın nonce'u
// sayaçta değilse (geçmişi olmayan dosyada duran eski bir kayıt: aradaki nonce'ları bu dosya
// bilmiyor) sayaç ilerlemez: bilinmeyen ödemelerin üstünden atlanmaz.
//
// "Süresi doldu", işlem daha önce "onaylandı" diye yazılmışsa ve sayaç tam bir üstündeyse sayaç o
// nonce'a geri döner (onaylanmış görünen işlem zincirden düşmüş ve süresi dolmuş: nonce'u
// harcanmamış). Hiç onaylanmamış işlemin süre dolumunda sayaç zaten o nonce'tadır.
//
// Kural yinelenebilir: aynı sonuç ikinci kez yazılırken (yarıda kalmış kapatma) sayaç oynamaz.
//
// Sonucu ya da bloğu değişen işlemin nonce'u kesinleşmiş sayılmaz: kesinleşme sınırı o nonce'un
// üstündeyse ona iner (sınır yeniden, gözlemle ilerler).
func (hs *History) closeOwn(pend *Pending, outcome string, height, tip int64, now time.Time) bool {
	prev := hs.effective(pend.TxID)
	wasConfirmed := prev != nil && prev.Outcome == OutcomeConfirmed
	nonce := pend.Tx.Nonce
	switch {
	case nonce == math.MaxUint64:
	case outcome == OutcomeConfirmed && !wasConfirmed && nonce == hs.f.NextNonce:
		hs.f.NextNonce = nonce + 1
	case outcome == OutcomeExpired && wasConfirmed && hs.f.NextNonce == nonce+1:
		hs.f.NextNonce = nonce
	}
	if prev == nil || prev.Outcome != outcome || prev.Height != height {
		hs.f.SettledNonce = min(hs.f.SettledNonce, nonce)
	}
	return hs.note(pend, outcome, height, "", tip, SourceClose, now)
}

// keep işlemi recent'in sonuna (en yeni) koyar ve recent'i recentKeep işleme kırpar; bir şey
// değiştiyse true döner.
func (hs *History) keep(pend *Pending) bool {
	if n := len(hs.f.Recent); n > 0 && hs.f.Recent[n-1].TxID == pend.TxID {
		return false
	}
	out := make([]recentTx, 0, len(hs.f.Recent)+1)
	for _, t := range hs.f.Recent {
		if t.TxID != pend.TxID {
			out = append(out, t)
		}
	}
	out = append(out, recentTx{TxID: pend.TxID, RequestID: pend.RequestID, Created: stamp(pend.Created), Transaction: pend.Tx})
	if len(out) > recentKeep {
		out = out[len(out)-recentKeep:]
	}
	hs.f.Recent = out
	return true
}

// stamp zamanı dosyalardaki yazımıyla verir.
func stamp(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// save geçmişi diske yazar. Dosya ilk kez yazılıyorsa WriteNew ile (yalnızca yoksa) oluşturulur;
// varsa yeni içerik aynı dizinde geçici bir dosyaya yazılıp diske indirilir ve adını değiştirerek
// eskisinin yerine konur: asıl adda ya eski içerik ya yeni içerik vardır, yarım dosya olmaz ve
// dosyaya hiçbir zaman yerinde yazılmaz. Yazmadan önce diskteki içerik okunanla karşılaştırılır;
// farklıysa (dosyaya bu arada başka bir program dokunmuş) hiçbir şey yazılmaz. Yazılacak içerik önce
// okuyucunun denetiminden geçer: cüzdan kendi okuyamayacağı bir geçmiş yazmaz.
func (hs *History) save() error {
	f := hs.f
	if f.Records == nil {
		f.Records = []Record{}
	}
	if f.Recent == nil {
		f.Recent = []recentTx{}
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > maxHistoryBytes {
		return fmt.Errorf("%w: dosya %d bayttan büyük olamaz", ErrHistoryFull, maxHistoryBytes)
	}
	if _, _, err := parseHistory(data, hs.h, hs.p); err != nil {
		return fmt.Errorf("yazılacak geçmiş kendi denetiminden geçmedi, hiçbir şey yazılmadı: %w", err)
	}
	cur, err := readRegular(hs.path, maxHistoryBytes)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if hs.raw != nil {
			return ErrHistoryChanged
		}
		if err := WriteNew(hs.path, data); err != nil {
			if errors.Is(err, os.ErrExist) {
				return ErrHistoryChanged
			}
			return fmt.Errorf("geçmiş dosyası yazılamadı: %w", err)
		}
	case err != nil:
		return fmt.Errorf("geçmiş dosyası yeniden okunamadı, hiçbir şey yazılmadı: %w", err)
	case hs.raw == nil || !bytes.Equal(cur, hs.raw):
		return ErrHistoryChanged
	default:
		if err := replaceFile(hs.path, data); err != nil {
			return fmt.Errorf("geçmiş dosyası yazılamadı: %w", err)
		}
	}
	hs.raw = data
	return nil
}

// replaceFile var olan dosyanın içeriğini atomik olarak değiştirir: yeni içerik aynı dizinde
// geçici bir dosyaya (path + ".tmp-" + rastgele ek) yazılıp diske indirilir ve adını değiştirerek
// eskisinin yerine konur; ardından dizin girdisi diske indirilir. Dizin diske indirilemezse yeni
// içerik yerindedir ama kalıcılığı bilinmez: hata döner, çağıran işi bitmiş saymaz (yinelenen komut
// dizini yeniden diske indirir, History.update).
func replaceFile(path string, data []byte) error {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp-%x", path, suffix)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := renameFile(tmp, path); err != nil {
		return err
	}
	if err := syncParent(path); err != nil {
		return fmt.Errorf("%s yeni içeriğiyle yerine kondu ama diske indirilemedi: %w", path, err)
	}
	return nil
}

// replaceFile'ın sınamalarda araya girilen dosya sistemi çağrısı.
var renameFile = os.Rename
