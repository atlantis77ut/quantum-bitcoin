package wallet

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"quantum-bitcoin/core"
)

// payment k'nin regtest'te to hesabına amount ödeyen, verilen nonce'u ve son kullanma yüksekliğini
// taşıyan imzalı işlemidir.
func payment(t *testing.T, k *Key, to string, amount int64, nonce uint64, expiry int64) core.Transaction {
	t.Helper()
	tx := core.Transaction{Receiver: to, Amount: amount, Fee: core.MempoolMinFee, ExpiryHeight: expiry, Nonce: nonce}
	if err := k.SignTx(&tx, core.RegtestParams); err != nil {
		t.Fatal(err)
	}
	return tx
}

// writeRecord tx'in bekleyen işlem kaydını id istek kimliğiyle yazar (Send'in imzadan sonra yaptığı).
func writeRecord(t *testing.T, path, id string, tx core.Transaction) {
	t.Helper()
	if err := SavePending(path, core.RegtestParams, id, &tx, testNow); err != nil {
		t.Fatal(err)
	}
}

// reportOf path'teki kaydın, sınamanın söylediği sonucu taşıyan raporudur (düğüme sorulmadan kurulan
// ResolvePending yanıtı).
func reportOf(t *testing.T, path string, h Header, state PendingState, height, tip int64) *PendingReport {
	t.Helper()
	pend, err := LoadPending(path, h, core.RegtestParams)
	if err != nil || pend == nil {
		t.Fatalf("kayıt okunamadı: %v", err)
	}
	return &PendingReport{State: state, Pending: pend, TipHeight: tip, Height: height}
}

// settle tx'in kaydını yazar ve verilen sonuçla kapatır: sonuç geçmişe yazılır, kayıt silinir.
func settle(t *testing.T, path string, h Header, id string, tx core.Transaction, state PendingState, height, tip int64) {
	t.Helper()
	writeRecord(t, path, id, tx)
	if err := closePending(t, path, h, core.RegtestParams, reportOf(t, path, h, state, height, tip)); err != nil {
		t.Fatal(err)
	}
	if exists(t, path) {
		t.Fatal("kapatılan kayıt yerinde duruyor")
	}
}

// txids kayıtların işlem kimlikleridir, sırasıyla.
func txids(recs []Record) []string {
	out := make([]string, len(recs))
	for i := range recs {
		out[i] = recs[i].TxID
	}
	return out
}

// leftovers dizinde yarıda kalmış bir yazımdan kalan geçici dosya olup olmadığını söyler.
func leftovers(t *testing.T, dir string) bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			return true
		}
	}
	return false
}

func TestHistoryEmpty(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	path := HistoryPath(filepath.Join(t.TempDir(), "cuzdan.json"))
	if !strings.HasSuffix(path, "cuzdan.json.history.json") {
		t.Fatal(path)
	}

	// Dosya yoksa geçmiş boştur ve sayaç 1'dir; okumak dosya oluşturmaz.
	hist, err := LoadHistory(path, h, p)
	if err != nil {
		t.Fatal(err)
	}
	if hist.Exists() || hist.NextNonce() != 1 || hist.Len() != 0 || hist.Last() != nil || hist.Snapshot() != nil || hist.Path() != path {
		t.Fatalf("boş geçmiş: var %v, sayaç %d, %d kayıt", hist.Exists(), hist.NextNonce(), hist.Len())
	}
	if n, err := hist.SigningNonce(); err != nil || n != 1 {
		t.Fatalf("boş geçmişin imza nonce'u %d, %v", n, err)
	}
	if err := hist.CheckRoom(0); err != nil {
		t.Fatal(err)
	}
	if _, ok := hist.Record(strings.Repeat("0", 64)); ok || len(hist.Request("x")) != 0 {
		t.Fatal("boş geçmişte kayıt bulundu")
	}
	if exists(t, path) {
		t.Fatal("geçmişi okumak dosya oluşturdu")
	}

	// Cüzdanın ağı ile parametreler aynı olmalı.
	if _, err := LoadHistory(path, h, core.TestnetParams); !errors.Is(err, ErrNetworkMismatch) {
		t.Fatalf("başka ağın parametreleri: %v", err)
	}
	if _, err := LoadHistory(path, h, nil); !errors.Is(err, ErrNetworkMismatch) {
		t.Fatalf("parametresiz: %v", err)
	}

	// Hedefi olmayan sembolik bağ "dosya yok" sayılmaz: yerine dosya yazılamaz, kayıt hiç kapatılamazdı.
	if err := os.Symlink(filepath.Join(filepath.Dir(path), "yok"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHistory(path, h, p); !errors.Is(err, ErrBadHistory) {
		t.Fatalf("hedefsiz sembolik bağ: %v", err)
	}
}

// Kapatılan her kaydın sonucu geçmişe yazılır; sayaç onaylanan ödemeyle ilerler, süresi dolanla
// ilerlemez.
func TestHistoryClose(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	path := newPendingPath(t)
	to, other := testKey(t, "regtest").AccountID(), testKey(t, "regtest").AccountID()

	// Onaylanan ödeme.
	first := payment(t, k, to, 3*core.Coin, 1, 500)
	settle(t, path, h, "fatura-1", first, PendingConfirmed, 12, 14)
	if err := CheckPrivate(historyFor(path)); err != nil {
		t.Fatal(err)
	}
	hist := loadHistory(t, path, h, p)
	want := Record{TxID: first.ID(), RequestID: "fatura-1", Receiver: to, Amount: 3 * core.Coin, Fee: core.MempoolMinFee, Nonce: 1,
		ExpiryHeight: 500, Signed: stamp(testNow), Outcome: OutcomeConfirmed, Height: 12, TipHeight: 14, Closed: stamp(testNow), Source: SourceClose}
	if rec, ok := hist.Record(first.ID()); !ok || rec != want || hist.NextNonce() != 2 || hist.Len() != 1 || !hist.Exists() {
		t.Fatalf("onaylanan ödemenin kaydı %+v (var: %v), sayaç %d", rec, ok, hist.NextNonce())
	}
	last := hist.Last()
	if last == nil || last.Record != want || last.Pending.TxID != first.ID() || last.Pending.RequestID != "fatura-1" ||
		!last.Pending.Created.Equal(testNow) || !reflect.DeepEqual(last.Pending.Tx, first) {
		t.Fatalf("son kapatılan kayıt %+v", last)
	}
	// Dosya belgelenen alanları taşır ve okunan içerik diskteki içeriktir.
	raw, err := os.ReadFile(historyFor(path))
	if err != nil {
		t.Fatal(err)
	}
	var f historyFile
	if err := json.Unmarshal(raw, &f); err != nil || f.Format != "qbtc-wallet-history" || f.Version != 1 || f.Network != "regtest" ||
		f.Genesis != p.GenesisHash || f.Account != k.AccountID() || f.NextNonce != 2 || len(f.Records) != 1 || len(f.Recent) != 1 {
		t.Fatalf("geçmiş dosyası: %+v (%v)", f, err)
	}
	if !bytes.Equal(raw, hist.Snapshot()) {
		t.Fatal("okunan içerik diskteki içerik değil")
	}

	// Süresi dolan ödeme yapılmamıştır ve nonce'u harcanmamıştır: sayaç yerinde kalır.
	second := payment(t, k, to, core.Coin, 2, 600)
	settle(t, path, h, "fatura-2", second, PendingExpired, 0, 607)
	hist = loadHistory(t, path, h, p)
	if rec, _ := hist.Record(second.ID()); rec.Outcome != OutcomeExpired || rec.Height != 0 || rec.TipHeight != 607 || hist.NextNonce() != 2 {
		t.Fatalf("süresi dolan ödemenin kaydı %+v, sayaç %d", rec, hist.NextNonce())
	}
	// Aynı isteğin aynı nonce'la yeni denemesi onaylanır.
	third := payment(t, k, to, core.Coin, 2, 900)
	settle(t, path, h, "fatura-2", third, PendingConfirmed, 650, 651)
	hist = loadHistory(t, path, h, p)
	if hist.NextNonce() != 3 || hist.Len() != 3 {
		t.Fatalf("sayaç %d, %d kayıt", hist.NextNonce(), hist.Len())
	}
	// Bir isteğin denemeleri eskiden yeniye okunur; kimlik yalnızca tam eşleşmeyle bulunur.
	attempts := hist.Request("fatura-2")
	if len(attempts) != 2 || attempts[0].TxID != second.ID() || attempts[1].TxID != third.ID() || attempts[1].Outcome != OutcomeConfirmed {
		t.Fatalf("isteğin denemeleri %+v", attempts)
	}
	if len(hist.Request("fatura")) != 0 || len(hist.Request("FATURA-2")) != 0 {
		t.Fatal("istek kimliği tam eşleşme olmadan bulundu")
	}
	// Kimlik başka bir alıcıya ya da tutara taşınamaz.
	if hist.RequestMismatch("fatura-2", to, core.Coin) != nil || hist.RequestMismatch("bilinmeyen", other, 1) != nil {
		t.Fatal("aynı ödeme çelişki sayıldı")
	}
	if hist.RequestMismatch("fatura-2", to, 2*core.Coin) == nil || hist.RequestMismatch("fatura-2", other, core.Coin) == nil {
		t.Fatal("başka tutar ya da alıcı çelişki sayılmadı")
	}
	// Aynı alıcıya aynı tutardaki kayıtlar yeniden eskiye okunur.
	if got := hist.like(to, core.Coin); len(got) != 2 || got[0].TxID != third.ID() || got[1].TxID != second.ID() {
		t.Fatalf("benzer ödemeler %+v", got)
	}

	// İmzalı işlemler yalnızca son recentKeep kayıt için saklanır; kayıtların kendisi atılmaz.
	for n := uint64(3); n < 3+recentKeep; n++ {
		settle(t, path, h, "", payment(t, k, other, core.Coin, n, 900), PendingConfirmed, 700+int64(n), 800)
	}
	hist = loadHistory(t, path, h, p)
	if hist.Len() != 3+recentKeep || len(hist.f.Recent) != recentKeep || hist.NextNonce() != 3+recentKeep {
		t.Fatalf("%d kayıt, %d imzalı işlem, sayaç %d", hist.Len(), len(hist.f.Recent), hist.NextNonce())
	}
	for _, r := range hist.f.Recent {
		if r.TxID == first.ID() || r.TxID == third.ID() {
			t.Fatal("eski bir kaydın imzalı işlemi hâlâ saklanıyor")
		}
	}
	if rec, ok := hist.Record(first.ID()); !ok || rec != want {
		t.Fatalf("eski kayıt değişmiş ya da atılmış: %+v", rec)
	}
	if n, err := hist.SigningNonce(); err != nil || n != 3+recentKeep {
		t.Fatalf("imza nonce'u %d, %v", n, err)
	}
	if leftovers(t, filepath.Dir(path)) {
		t.Fatal("geride geçici dosya kaldı")
	}
}

// Sayaç yalnızca tam üstünde duran kaydın kapanışıyla, bir oynar (History.closeOwn).
func TestHistoryCounter(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	to := testKey(t, "regtest").AccountID()

	// Geçmişi olmayan dosyada duran eski bir kayıt (nonce 5) onaylandı diye kapanır, ama sayaç
	// ilerlemez: aradaki nonce'ları harcayan ödemeleri bu dosya bilmiyor. Cüzdan uzlaştırılmadan
	// imzalamaz.
	path := newPendingPath(t)
	old := payment(t, k, to, core.Coin, 5, 500)
	settle(t, path, h, "", old, PendingConfirmed, 40, 41)
	hist := loadHistory(t, path, h, p)
	if _, err := hist.SigningNonce(); hist.NextNonce() != 1 || !errors.Is(err, ErrUnreconciled) {
		t.Fatalf("sayacın üstünde onaylanan kayıt: sayaç %d, %v", hist.NextNonce(), err)
	}
	// Süresi dolan eski kayıt da sayacı oynatmaz; onda imzaya engel yoktur (fark düğümde görülür).
	path = newPendingPath(t)
	settle(t, path, h, "", old, PendingExpired, 0, 600)
	hist = loadHistory(t, path, h, p)
	if n, err := hist.SigningNonce(); err != nil || n != 1 {
		t.Fatalf("sayacın üstünde süresi dolan kayıt: %d, %v", n, err)
	}

	// Onaylanıp kapatılan işlem zincirden düşer (kayıt yeniden açılır) ve süresi dolar: nonce'u
	// harcanmamıştır, sayaç ona geri döner. Aynı işlemin iki kaydı olur; geçerli olan yenisidir.
	path = newPendingPath(t)
	a := payment(t, k, to, core.Coin, 1, 500)
	state := func() (uint64, int, Record) {
		t.Helper()
		hist := loadHistory(t, path, h, p)
		rec, _ := hist.Record(a.ID())
		return hist.NextNonce(), hist.Len(), rec
	}
	settle(t, path, h, "a", a, PendingConfirmed, 10, 10)
	if n, count, rec := state(); n != 2 || count != 1 || rec.Outcome != OutcomeConfirmed {
		t.Fatalf("onay: sayaç %d, %d kayıt, %+v", n, count, rec)
	}
	settle(t, path, h, "a", a, PendingExpired, 0, 507)
	if n, count, rec := state(); n != 1 || count != 2 || rec.Outcome != OutcomeExpired || rec.Height != 0 {
		t.Fatalf("onaydan sonra süre dolumu: sayaç %d, %d kayıt, %+v", n, count, rec)
	}
	if got := loadHistory(t, path, h, p).Request("a"); len(got) != 1 || got[0].Outcome != OutcomeExpired {
		t.Fatalf("isteğin denemeleri %+v", got)
	}
	// Aynı işlem sonradan zincire girerse (yeniden açılıp onaylandı diye kapanır) sayaç yeniden ilerler.
	settle(t, path, h, "a", a, PendingConfirmed, 12, 520)
	if n, count, rec := state(); n != 2 || count != 3 || rec.Outcome != OutcomeConfirmed || rec.Height != 12 {
		t.Fatalf("süre dolumundan sonra onay: sayaç %d, %d kayıt, %+v", n, count, rec)
	}
	// Onaylı işlem başka bir bloğa taşınmışsa (reorg) yeni yükseklik yazılır, sayaç ikinci kez oynamaz.
	settle(t, path, h, "a", a, PendingConfirmed, 13, 521)
	if n, count, rec := state(); n != 2 || count != 4 || rec.Height != 13 {
		t.Fatalf("yeri değişen onay: sayaç %d, %d kayıt, %+v", n, count, rec)
	}
	// Aynı sonuç ikinci kez yazılmaz.
	settle(t, path, h, "a", a, PendingConfirmed, 13, 530)
	if n, count, rec := state(); n != 2 || count != 4 || rec.TipHeight != 521 {
		t.Fatalf("yinelenen sonuç: sayaç %d, %d kayıt, %+v", n, count, rec)
	}
	// Sayaç kaydın bir üstünde değilse (ardından başka bir ödeme onaylanmış) süre dolumu onu geri almaz.
	b := payment(t, k, to, core.Coin, 2, 500)
	settle(t, path, h, "", b, PendingConfirmed, 14, 531)
	settle(t, path, h, "a", a, PendingExpired, 0, 540)
	if n, count, rec := state(); n != 3 || count != 6 || rec.Outcome != OutcomeExpired {
		t.Fatalf("sonraki ödemeden sonra süre dolumu: sayaç %d, %d kayıt, %+v", n, count, rec)
	}
}

// İçe aktarılarak tanınmış bir işlemin kendi kaydı sonradan kapatılırsa kayıt imza zamanını ve istek
// kimliğini kazanır; sayaç ikinci kez oynamaz. Başka hiçbir alan sonradan değişemez.
func TestHistoryFollows(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	path := newPendingPath(t)
	to := testKey(t, "regtest").AccountID()
	tx := payment(t, k, to, core.Coin, 1, 500)

	hist := loadHistory(t, path, h, p)
	imported := Record{TxID: tx.ID(), Receiver: to, Amount: core.Coin, Fee: core.MempoolMinFee, Nonce: 1, ExpiryHeight: 500,
		Outcome: OutcomeConfirmed, Height: 9, TipHeight: 20, Closed: stamp(testNow), Source: SourceImport}
	if err := hist.update(func(w *History) bool {
		w.add(imported)
		w.f.NextNonce = 2
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if hist.Last() != nil || len(hist.Request("fatura-9")) != 0 {
		t.Fatal("içe aktarılan işlem cüzdanın kendi kaydı sayıldı")
	}
	settle(t, path, h, "fatura-9", tx, PendingConfirmed, 9, 21)
	hist = loadHistory(t, path, h, p)
	rec, _ := hist.Record(tx.ID())
	if rec.RequestID != "fatura-9" || rec.Signed != stamp(testNow) || rec.Source != SourceClose || hist.NextNonce() != 2 || hist.Len() != 2 {
		t.Fatalf("kendi kaydı kapatılan içe aktarılmış işlem: %+v, sayaç %d, %d kayıt", rec, hist.NextNonce(), hist.Len())
	}
	if last := hist.Last(); last == nil || last.Pending.TxID != tx.ID() || len(hist.Request("fatura-9")) != 1 {
		t.Fatal("kapatılan kayıt geçmişte bulunamadı")
	}

	// Yazılacak geçmiş okuyucunun denetiminden geçer: aynı işlemin kaydı başka bir tutarla, alıcıyla
	// ya da istek kimliğiyle yeniden yazılamaz; dosya ve bellekteki geçmiş olduğu gibi kalır.
	before, err := os.ReadFile(historyFor(path))
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(r *Record){
		"tutar":         func(r *Record) { r.Amount++ },
		"alıcı":         func(r *Record) { r.Receiver = testKey(t, "regtest").AccountID() },
		"ücret":         func(r *Record) { r.Fee++ },
		"nonce":         func(r *Record) { r.Nonce++ },
		"son kullanma":  func(r *Record) { r.ExpiryHeight++ },
		"istek kimliği": func(r *Record) { r.RequestID = "fatura-10" },
		"imza zamanı":   func(r *Record) { r.Signed = "2026-01-01T00:00:00Z" },
		"bozuk sonuç":   func(r *Record) { r.Outcome = "paid" },
	} {
		err := hist.update(func(w *History) bool {
			r, _ := w.Record(tx.ID())
			change(&r)
			w.add(r)
			return true
		})
		if !errors.Is(err, ErrBadHistory) || !strings.Contains(err.Error(), "hiçbir şey yazılmadı") || hist.Len() != 2 {
			t.Errorf("%s: %v (%d kayıt)", name, err, hist.Len())
		}
		if got, err := os.ReadFile(historyFor(path)); err != nil || !bytes.Equal(got, before) {
			t.Fatalf("%s: geçmiş dosyası değişti (%v)", name, err)
		}
	}
}

// Gözden geçirme işareti (History.Review) bir alıcıya bir tutarda yapılmış kimliksiz ödemeleri kapsar:
// o ana kadar öğrenilenleri, sonradan öğrenileni değil. Başka alıcıya ya da tutara taşmaz, kayıt
// eklemez; yazılamazsa dosya da bellekteki geçmiş de olduğu gibi kalır.
func TestHistoryReview(t *testing.T) {
	origRename := renameFile
	t.Cleanup(func() { renameFile = origRename })
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	path := newPendingPath(t)
	file := historyFor(path)
	to, other := testKey(t, "regtest").AccountID(), testKey(t, "regtest").AccountID()
	// check diskteki geçmişin receiver'a amount tutarındaki kimliksiz ödemelerini denetler: gözden
	// geçirilmemişler (fresh) ve işaretin kapsadıkları (seen), yeniden eskiye.
	check := func(when, receiver string, amount int64, fresh, seen []string) {
		t.Helper()
		f, s := loadHistory(t, path, h, p).Unidentified(receiver, amount)
		if !slices.Equal(txids(f), fresh) || !slices.Equal(txids(s), seen) {
			t.Fatalf("%s: gözden geçirilmemiş %v, gözden geçirilmiş %v; beklenen %v ve %v", when, txids(f), txids(s), fresh, seen)
		}
	}
	read := func() []byte {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	marks := func() []reviewMark {
		t.Helper()
		return loadHistory(t, path, h, p).f.Reviewed
	}

	// Boş geçmişte gözden geçirilecek ödeme yoktur; Review dosya oluşturmaz.
	if err := loadHistory(t, path, h, p).Review(to, core.Coin, testNow); err != nil || exists(t, file) {
		t.Fatalf("boş geçmişte işaret: %v", err)
	}

	// Kayıtlar: 0 kimliksiz ödeme; 1 aynı alıcıya aynı tutarda kimlikli ödeme; 2 başka alıcıya, 3 başka
	// tutarda kimliksiz ödemeler; 4 süresi dolmuş kimliksiz deneme.
	plain := payment(t, k, to, core.Coin, 1, 900)
	settle(t, path, h, "", plain, PendingConfirmed, 10, 11)
	settle(t, path, h, "fatura-1", payment(t, k, to, core.Coin, 2, 900), PendingConfirmed, 12, 13)
	elsewhere, larger := payment(t, k, other, core.Coin, 3, 900), payment(t, k, to, 2*core.Coin, 4, 900)
	settle(t, path, h, "", elsewhere, PendingConfirmed, 14, 15)
	settle(t, path, h, "", larger, PendingConfirmed, 16, 17)
	settle(t, path, h, "", payment(t, k, to, core.Coin, 5, 20), PendingExpired, 0, 27)
	check("işaretsiz geçmiş", to, core.Coin, []string{plain.ID()}, nil)
	// İşaret konmamış geçmiş dosyası reviewed alanını taşımaz (işaretsiz dosyanın biçimi değişmedi).
	if bytes.Contains(read(), []byte("reviewed")) {
		t.Fatal("işaretsiz geçmiş dosyasında reviewed alanı var")
	}

	hist := loadHistory(t, path, h, p)
	if err := hist.Review(to, core.Coin, testNow); err != nil {
		t.Fatal(err)
	}
	// Bellekteki geçmiş de diskteki de yeni durumu taşır; kayıt eklenmemiştir.
	if f, s := hist.Unidentified(to, core.Coin); len(f) != 0 || !slices.Equal(txids(s), []string{plain.ID()}) || hist.Len() != 5 {
		t.Fatalf("işaretten sonra bellekteki geçmiş: %v, %v (%d kayıt)", txids(f), txids(s), hist.Len())
	}
	check("işaretten sonra", to, core.Coin, nil, []string{plain.ID()})
	if want := []reviewMark{{Receiver: to, Amount: core.Coin, Records: 5, Marked: stamp(testNow)}}; !slices.Equal(marks(), want) {
		t.Fatalf("dosyadaki işaretler %+v", marks())
	}
	// İşaret başka alıcıya ya da başka tutara taşmaz.
	check("başka alıcı", other, core.Coin, []string{elsewhere.ID()}, nil)
	check("başka tutar", to, 2*core.Coin, []string{larger.ID()}, nil)
	// Gözden geçirilecek ödeme kalmadıysa Review dosyaya dokunmaz (işaretin zamanı da değişmez).
	marked := read()
	if err := hist.Review(to, core.Coin, testNow.Add(time.Hour)); err != nil || !bytes.Equal(read(), marked) {
		t.Fatalf("yinelenen işaret dosyayı değiştirdi: %v", err)
	}
	if err := hist.Review(to, 3*core.Coin, testNow); err != nil || !bytes.Equal(read(), marked) {
		t.Fatalf("ödemesi olmayan tutarın işareti dosyayı değiştirdi: %v", err)
	}

	// İşaretten sonra öğrenilen ödemeler kapsanmaz: cüzdanın kapattığı kendi ödemesi (süresi dolan
	// denemenin nonce'uyla) ve içe aktarılan ödeme.
	later, imported := payment(t, k, to, core.Coin, 5, 900), payment(t, k, to, core.Coin, 6, 900)
	settle(t, path, h, "", later, PendingConfirmed, 30, 31)
	hist = loadHistory(t, path, h, p)
	if err := hist.update(func(w *History) bool {
		w.add(Record{TxID: imported.ID(), Receiver: to, Amount: core.Coin, Fee: core.MempoolMinFee, Nonce: 6, ExpiryHeight: 900,
			Outcome: OutcomeConfirmed, Height: 32, TipHeight: 40, Closed: stamp(testNow), Source: SourceImport})
		w.f.NextNonce = 7
		return true
	}); err != nil {
		t.Fatal(err)
	}
	check("sonradan öğrenilen ödemeler", to, core.Coin, []string{imported.ID(), later.ID()}, []string{plain.ID()})

	// İşaret yazılamazsa (yeni içerik yerine konamıyor) dosya da bellekteki geçmiş de olduğu gibi kalır:
	// yazılamayan işaret ödemeleri gözden geçirilmiş göstermez.
	failed := errors.New("disk hatası")
	before := read()
	renameFile = func(string, string) error { return failed }
	if err := hist.Review(to, core.Coin, testNow); !errors.Is(err, failed) {
		t.Fatalf("yazılamayan işaret: %v", err)
	}
	if f, s := hist.Unidentified(to, core.Coin); len(f) != 2 || len(s) != 1 || !bytes.Equal(read(), before) || leftovers(t, filepath.Dir(path)) {
		t.Fatalf("yazılamayan işaretten sonra: gözden geçirilmemiş %v, gözden geçirilmiş %v", txids(f), txids(s))
	}
	renameFile = origRename

	// Yeni işaret öncekinin yerini alır: alıcı ve tutar başına tek işaret, o ana kadarki kayıtları kapsar.
	if err := hist.Review(to, core.Coin, testNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if want := []reviewMark{{Receiver: to, Amount: core.Coin, Records: 7, Marked: stamp(testNow.Add(time.Hour))}}; !slices.Equal(marks(), want) {
		t.Fatalf("yenilenen işaret %+v", marks())
	}
	check("ikinci işaret", to, core.Coin, nil, []string{imported.ID(), later.ID(), plain.ID()})
	// Başka bir alıcının işareti ayrı durur.
	if err := hist.Review(other, core.Coin, testNow); err != nil || len(marks()) != 2 {
		t.Fatalf("ikinci alıcının işareti: %v (%d işaret)", err, len(marks()))
	}
	check("ikinci alıcı", other, core.Coin, nil, []string{elsewhere.ID()})
	check("ilk alıcı", to, core.Coin, nil, []string{imported.ID(), later.ID(), plain.ID()})

	// Yalnızca bloğu değişen ödeme aynı ödemedir: yeni kaydı dosyanın sonuna yazılır, ödeme gözden
	// geçirilmiş kalır.
	settle(t, path, h, "", plain, PendingConfirmed, 9, 41)
	check("bloğu değişen ödeme", to, core.Coin, nil, []string{imported.ID(), later.ID(), plain.ID()})
	// "Yapılmadı" yazılan ödeme hiçbir öbekte yer almaz; yeniden "onaylandı" yazılırsa yeniden
	// öğrenilmiştir ve işaret onu kapsamaz.
	settle(t, path, h, "", later, PendingExpired, 0, 901)
	check("zincirden düşen ödeme", to, core.Coin, nil, []string{imported.ID(), plain.ID()})
	settle(t, path, h, "", later, PendingConfirmed, 30, 902)
	check("yeniden onaylanan ödeme", to, core.Coin, []string{later.ID()}, []string{imported.ID(), plain.ID()})
	// İçe aktarılmış ödemenin kendi kaydı sonradan istek kimliğiyle kapatılırsa ödeme kimliklidir: hiçbir
	// öbekte yer almaz. İşaret geçerli kalır (geçmiş okunur).
	settle(t, path, h, "fatura-7", imported, PendingConfirmed, 32, 903)
	check("kimlik kazanan ödeme", to, core.Coin, []string{later.ID()}, []string{plain.ID()})

	// Okunduktan sonra değişen dosyaya işaret yazılmaz.
	stale := loadHistory(t, path, h, p)
	newest := payment(t, k, to, core.Coin, 7, 900)
	settle(t, path, h, "", newest, PendingConfirmed, 50, 904)
	if err := stale.Review(to, core.Coin, testNow); !errors.Is(err, ErrHistoryChanged) {
		t.Fatalf("bayat okumayla işaret: %v", err)
	}
	check("bayat okumayla işaretten sonra", to, core.Coin, []string{newest.ID(), later.ID()}, []string{plain.ID()})

	// Denemeleri sonuçsuz kalmış istek kimlikleri (UnpaidRequests) geçmişteki sırayla döner; bir denemesi
	// onaylanmış kimlik ve başka alıcının ya da tutarın kimlikleri sayılmaz.
	settle(t, path, h, "fatura-x", payment(t, k, to, core.Coin, 8, 20), PendingExpired, 0, 905)
	settle(t, path, h, "fatura-a", payment(t, k, to, core.Coin, 8, 21), PendingExpired, 0, 906)
	settle(t, path, h, "fatura-y", payment(t, k, to, core.Coin, 8, 22), PendingExpired, 0, 907)
	settle(t, path, h, "fatura-x", payment(t, k, to, core.Coin, 8, 23), PendingExpired, 0, 908)
	settle(t, path, h, "fatura-y", payment(t, k, to, core.Coin, 8, 900), PendingConfirmed, 60, 909)
	settle(t, path, h, "fatura-o", payment(t, k, other, core.Coin, 9, 24), PendingExpired, 0, 910)
	settle(t, path, h, "fatura-b", payment(t, k, to, 2*core.Coin, 9, 25), PendingExpired, 0, 911)
	// Onaylanıp zincirden düşen deneme: etkin kaydı "süresi doldu" yazar, istek sonuçsuzdur.
	dropped := payment(t, k, to, core.Coin, 9, 950)
	settle(t, path, h, "fatura-z", dropped, PendingConfirmed, 70, 912)
	settle(t, path, h, "fatura-z", dropped, PendingExpired, 0, 957)
	hist = loadHistory(t, path, h, p)
	for _, c := range []struct {
		receiver string
		amount   int64
		want     []string
	}{
		{to, core.Coin, []string{"fatura-x", "fatura-a", "fatura-z"}},
		{other, core.Coin, []string{"fatura-o"}},
		{to, 2 * core.Coin, []string{"fatura-b"}},
		{to, 3 * core.Coin, nil},
	} {
		if got := hist.UnpaidRequests(c.receiver, c.amount); !slices.Equal(got, c.want) {
			t.Errorf("sonuçsuz kalmış istek kimlikleri %v, beklenen %v", got, c.want)
		}
	}
	// Kimlikli denemeler kimliksiz ödemelerin durumunu değiştirmez.
	check("kimlikli denemelerden sonra", to, core.Coin, []string{newest.ID(), later.ID()}, []string{plain.ID()})
	if leftovers(t, filepath.Dir(path)) {
		t.Fatal("geride geçici dosya kaldı")
	}
}

// Doğrulanamayan geçmiş okunmaz ve kendiliğinden silinmez ya da değiştirilmez: cüzdan hangi
// ödemeleri yaptığını bilemez.
func TestHistoryRejects(t *testing.T) {
	k, other := testKey(t, "regtest"), testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	path := newPendingPath(t)
	to := testKey(t, "regtest").AccountID()
	first, second := payment(t, k, to, 3*core.Coin, 1, 500), payment(t, k, to, core.Coin, 2, 600)
	settle(t, path, h, "fatura-1", first, PendingConfirmed, 12, 14)
	settle(t, path, h, "", second, PendingExpired, 0, 607)
	hist := loadHistory(t, path, h, p)
	if err := hist.update(func(w *History) bool {
		w.add(Record{TxID: strings.Repeat("ab", 32), Receiver: to, Amount: core.Coin, Fee: core.MempoolMinFee, Nonce: 2, ExpiryHeight: 700,
			Outcome: OutcomeConfirmed, Height: 610, TipHeight: 640, Closed: stamp(testNow), Source: SourceImport})
		w.f.NextNonce = 3
		return true
	}); err != nil {
		t.Fatal(err)
	}
	// Kayıtlar: 0 onaylanan (istek kimlikli), 1 süresi dolan, 2 içe aktarılan. İmzalı işlemler: 0 ve 1.
	data, err := os.ReadFile(historyFor(path))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "gecmis.json")
	load := func(content []byte, h Header, p *core.Params) (*History, error) {
		t.Helper()
		if err := os.WriteFile(file, content, 0o600); err != nil {
			t.Fatal(err)
		}
		hist, err := LoadHistory(file, h, p)
		if (err == nil) == (hist == nil) {
			t.Fatalf("geçmiş %v, hata %v: tam biri dönmeli", hist != nil, err)
		}
		if got, rerr := os.ReadFile(file); rerr != nil || !bytes.Equal(got, content) {
			t.Fatalf("geçmiş okunurken değişti ya da silindi: %v", rerr)
		}
		return hist, err
	}

	set := func(name string, value any) func(m map[string]any) {
		return func(m map[string]any) { m[name] = value }
	}
	rec := func(i int, name string, value any) func(m map[string]any) {
		return func(m map[string]any) { m["records"].([]any)[i].(map[string]any)[name] = value }
	}
	recent := func(i int, name string, value any) func(m map[string]any) {
		return func(m map[string]any) { m["recent"].([]any)[i].(map[string]any)[name] = value }
	}
	recentTx := func(i int, name string, value any) func(m map[string]any) {
		return func(m map[string]any) {
			m["recent"].([]any)[i].(map[string]any)["transaction"].(map[string]any)[name] = value
		}
	}
	// again i. kaydın bir kopyasını, değişiklikler uygulanmış olarak geçmişin sonuna ekler (aynı
	// işlemin yeni kaydı).
	again := func(i int, changes map[string]any) func(m map[string]any) {
		return func(m map[string]any) {
			rs := m["records"].([]any)
			c := maps.Clone(rs[i].(map[string]any))
			maps.Copy(c, changes)
			m["records"] = append(rs, c)
		}
	}
	asMap := func(v any) map[string]any {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	// mark bir gözden geçirme işaretidir; reviewed geçmişin işaretlerini verilenlerle değiştirir.
	mark := func(receiver string, amount int64, records int) map[string]any {
		return map[string]any{"receiver": receiver, "amount": amount, "records": records, "marked": stamp(testNow)}
	}
	reviewed := func(marks ...any) func(m map[string]any) { return set("reviewed", marks) }
	// with işaretin bir alanını değiştirir (value nil ise alanı siler).
	with := func(m map[string]any, name string, value any) map[string]any {
		if value == nil {
			delete(m, name)
		} else {
			m[name] = value
		}
		return m
	}
	// another içe aktarılan kaydın başka tutardaki bir kopyasını geçmişin sonuna (3. kayıt) ekler.
	another := again(2, map[string]any{"txid": strings.Repeat("ef", 32), "amount": 2 * core.Coin, "nonce": 3})

	// Yeniden yazılmış ama değişmemiş geçmiş okunur: aşağıdaki retler değişiklikten gelir.
	if got, err := load(edit(t, data, func(m map[string]any) {}), h, p); err != nil || got.Len() != 3 || got.NextNonce() != 3 {
		t.Fatal(err)
	}
	// Aynı işlemin sonucu değişen yeni kaydı ve içe aktarılmış işlemin, imza zamanı ile istek kimliği
	// kazanan kendi kaydı geçerlidir.
	got, err := load(edit(t, data, again(0, map[string]any{"height": 13})), h, p)
	if err != nil || got.Len() != 4 {
		t.Fatalf("yeri değişen onayın kaydı: %v", err)
	}
	if r, _ := got.Record(first.ID()); r.Height != 13 {
		t.Fatalf("geçerli kayıt en yenisi değil: %+v", r)
	}
	if _, err := load(edit(t, data, again(2, map[string]any{"signed": stamp(testNow), "request_id": "x", "source": "close"})), h, p); err != nil {
		t.Fatalf("içe aktarılmış işlemin kendi kaydı: %v", err)
	}
	// Kesinleşme sınırı: altındaki her nonce'un (burada 1 ve 2) onaylı kaydı varsa okunur. İlk kayıt
	// "süresi doldu" yazsaydı geçmiş, sınır 1 iken yine okunurdu (aşağıdaki retler sınırdan gelir).
	expireFirst := func(m map[string]any) {
		rec(0, "outcome", OutcomeExpired)(m)
		rec(0, "height", 0)(m)
		rec(0, "tip_height", 507)(m)
	}
	if got, err := load(edit(t, data, set("settled_nonce", 3)), h, p); err != nil || got.Settled() != 3 {
		t.Fatalf("kesinleşme sınırı 3: %v", err)
	}
	if got, err := load(edit(t, data, expireFirst), h, p); err != nil || got.Settled() != 1 {
		t.Fatalf("ilk kaydı süresi dolmuş geçmiş: %v", err)
	}
	// Sayacın üstünde onaylı kaydı olan geçmiş okunur (cüzdan o durumda imzalamaz: SigningNonce); sınır
	// yine de sayacı geçemez.
	ahead := again(0, map[string]any{"txid": strings.Repeat("cd", 32), "nonce": 3})
	if got, err := load(edit(t, data, ahead), h, p); err != nil || got.Len() != 4 {
		t.Fatalf("sayacın üstünde onaylı kaydı olan geçmiş: %v", err)
	}
	// Gözden geçirme işareti: kapsadığı kayıtların içinde o alıcıya o tutarda, istek kimliği taşımayan,
	// onaylanmış bir ödeme varsa okunur. O ödeme burada içe aktarılan kayıttır (2): ilk üç kaydı kapsayan
	// işaret geçerlidir ve ödeme gözden geçirilmiş sayılır.
	got, err = load(edit(t, data, reviewed(mark(to, core.Coin, 3))), h, p)
	if err != nil {
		t.Fatalf("işaretli geçmiş: %v", err)
	}
	if fresh, seen := got.Unidentified(to, core.Coin); len(fresh) != 0 || !slices.Equal(txids(seen), []string{strings.Repeat("ab", 32)}) {
		t.Fatalf("işaretli geçmişin kimliksiz ödemeleri: yeni %v, gözden geçirilmiş %v", txids(fresh), txids(seen))
	}
	// Ayrı alıcı ya da tutarların işaretleri yan yana durur; boş işaret listesi işaretsiz geçmiştir.
	if _, err := load(edit(t, data, func(m map[string]any) {
		another(m)
		reviewed(mark(to, core.Coin, 3), mark(to, 2*core.Coin, 4))(m)
	}), h, p); err != nil {
		t.Fatalf("iki işaretli geçmiş: %v", err)
	}
	if got, err := load(edit(t, data, set("reviewed", []any{})), h, p); err != nil || len(got.f.Reviewed) != 0 {
		t.Fatalf("boş işaret listesi: %v", err)
	}

	flipped := bytes.Clone(first.Signature)
	flipped[len(flipped)-1] ^= 1
	foreign := payment(t, other, to, core.Coin, 1, 500)
	cases := map[string][]byte{
		"boş dosya":       nil,
		"JSON değil":      []byte("geçmiş"),
		"ikinci nesne":    append(bytes.Clone(data), "{}"...),
		"çok büyük":       append(bytes.Clone(data), bytes.Repeat([]byte(" "), maxHistoryBytes)...),
		"bilinmeyen alan": edit(t, data, set("note", "x")),
		"başka biçim":     edit(t, data, set("format", "qbtc-wallet-pending")),
		"başka sürüm":     edit(t, data, set("version", 2)),
		"başka ağ":        edit(t, data, set("network", "testnet")),
		"başka zincir":    edit(t, data, set("genesis", strings.Repeat("0", 64))),
		"başka hesap":     edit(t, data, set("account", other.AccountID())),
		"sayaç sıfır":     edit(t, data, set("next_nonce", 0)),

		"kesinleşme sınırı yok":             edit(t, data, func(m map[string]any) { delete(m, "settled_nonce") }),
		"kesinleşme sınırı sıfır":           edit(t, data, set("settled_nonce", 0)),
		"kesinleşme sınırı sayacın üstünde": edit(t, data, set("settled_nonce", 4)),
		"kesinleşme sınırının altında onaysız nonce": edit(t, data, func(m map[string]any) {
			expireFirst(m)
			set("settled_nonce", 2)(m)
		}),
		"kesinleşme sınırı sayacın üstünde, altı onaylı": edit(t, data, func(m map[string]any) {
			ahead(m)
			set("settled_nonce", 4)(m)
		}),

		"kayıt: bozuk kimlik":               edit(t, data, rec(0, "txid", "ab")),
		"kayıt: bozuk istek kimliği":        edit(t, data, rec(0, "request_id", "iki sözcük")),
		"kayıt: alıcı cüzdanın kendisi":     edit(t, data, rec(0, "receiver", k.AccountID())),
		"kayıt: alıcı adres metni":          edit(t, data, rec(0, "receiver", AddressText("regtest", to))),
		"kayıt: sıfır tutar":                edit(t, data, rec(0, "amount", 0)),
		"kayıt: negatif ücret":              edit(t, data, rec(0, "fee", -1)),
		"kayıt: nonce sıfır":                edit(t, data, rec(0, "nonce", 0)),
		"kayıt: son kullanma sıfır":         edit(t, data, rec(0, "expiry_height", 0)),
		"kayıt: negatif uç":                 edit(t, data, rec(0, "tip_height", -1)),
		"kayıt: bozuk imza zamanı":          edit(t, data, rec(0, "signed", "dün")),
		"kayıt: bozuk kapanış zamanı":       edit(t, data, rec(0, "closed", "dün")),
		"kayıt: bilinmeyen sonuç":           edit(t, data, rec(0, "outcome", "paid")),
		"kayıt: onaylı, yüksekliksiz":       edit(t, data, rec(0, "height", 0)),
		"kayıt: onaylı, süresinden sonra":   edit(t, data, rec(0, "height", 501)),
		"kayıt: onaylı, çakışmalı":          edit(t, data, rec(0, "conflict_with", second.ID())),
		"kayıt: süresi dolmuş, yükseklikli": edit(t, data, rec(1, "height", 5)),
		"kayıt: çakışmış, çakışansız":       edit(t, data, rec(1, "outcome", OutcomeConflicted)),
		"kayıt: kendisiyle çakışmış": edit(t, data, func(m map[string]any) {
			rec(1, "outcome", OutcomeConflicted)(m)
			rec(1, "conflict_with", second.ID())(m)
		}),
		"kayıt: bilinmeyen kaynak":                edit(t, data, rec(0, "source", "manual")),
		"kayıt: bilinmeyen alan":                  edit(t, data, rec(0, "note", "x")),
		"kayıt: içe aktarılan, istek kimlikli":    edit(t, data, rec(2, "request_id", "x")),
		"kayıt: içe aktarılan, imza zamanlı":      edit(t, data, rec(2, "signed", stamp(testNow))),
		"kayıt: içe aktarılan, süresi dolmuş":     edit(t, data, func(m map[string]any) { rec(2, "outcome", OutcomeExpired)(m); rec(2, "height", 0)(m) }),
		"aynı işlemin kaydı: başka ücret":         edit(t, data, again(2, map[string]any{"fee": 2})),
		"aynı işlemin kaydı: başka tutar":         edit(t, data, again(2, map[string]any{"amount": 2})),
		"aynı işlemin kaydı: başka istek kimliği": edit(t, data, again(0, map[string]any{"request_id": "baska"})),
		"aynı işlemin kaydı: başka imza zamanı":   edit(t, data, again(0, map[string]any{"signed": "2026-01-01T00:00:00Z"})),

		"recent: fazla işlem": edit(t, data, func(m map[string]any) {
			rs := m["recent"].([]any)
			for len(rs) <= recentKeep {
				rs = append(rs, rs[0])
			}
			m["recent"] = rs
		}),
		"recent: aynı işlem iki kez": edit(t, data, func(m map[string]any) {
			rs := m["recent"].([]any)
			m["recent"] = []any{rs[0], rs[0]}
		}),
		"recent: kaydı yok":                    edit(t, data, func(m map[string]any) { m["records"] = m["records"].([]any)[1:] }),
		"recent: bozuk zaman":                  edit(t, data, recent(0, "created", "dün")),
		"recent: başka kimlik":                 edit(t, data, recent(0, "txid", second.ID())),
		"recent: kayıttan başka istek kimliği": edit(t, data, recent(0, "request_id", "baska")),
		"recent: kayıttan başka imza zamanı":   edit(t, data, recent(0, "created", "2026-01-01T00:00:00Z")),
		"recent: bilinmeyen alan":              edit(t, data, recent(0, "note", "x")),
		"recent: bozuk imza":                   edit(t, data, recentTx(0, "signature", base64.StdEncoding.EncodeToString(flipped))),
		"recent: değişmiş tutar":               edit(t, data, recentTx(0, "amount", 1)),
		"recent: değişmiş alıcı":               edit(t, data, recentTx(0, "receiver", other.AccountID())),
		"recent: değişmiş nonce":               edit(t, data, recentTx(0, "nonce", 7)),
		"recent: başka cüzdanın imzaladığı işlem": edit(t, data, func(m map[string]any) {
			m["recent"].([]any)[0] = map[string]any{"txid": foreign.ID(), "created": stamp(testNow), "transaction": asMap(foreign)}
		}),

		// İşaret hiçbir ödemeyi kapsamıyorsa ya da kayıtların ötesini gösteriyorsa reddedilir: ilk iki kayıt
		// yalnızca kimlikli ödemeyi ve süresi dolmuş kimliksiz denemeyi taşır.
		"işaret: kimliksiz ödemeyi kapsamıyor": edit(t, data, reviewed(mark(to, core.Coin, 2))),
		"işaret: kayıt sayısından büyük":       edit(t, data, reviewed(mark(to, core.Coin, 4))),
		"işaret: sıfır kayıt":                  edit(t, data, reviewed(mark(to, core.Coin, 0))),
		"işaret: negatif kayıt":                edit(t, data, reviewed(mark(to, core.Coin, -1))),
		"işaret: kayıt sayısı yok":             edit(t, data, reviewed(with(mark(to, core.Coin, 3), "records", nil))),
		"işaret: o tutardaki ödeme kimlikli":   edit(t, data, reviewed(mark(to, 3*core.Coin, 3))),
		"işaret: o alıcıya ödeme yok":          edit(t, data, reviewed(mark(other.AccountID(), core.Coin, 3))),
		"işaret: alıcı adres metni":            edit(t, data, reviewed(mark(AddressText("regtest", to), core.Coin, 3))),
		"işaret: aynı alıcı ve tutar iki kez":  edit(t, data, reviewed(mark(to, core.Coin, 3), mark(to, core.Coin, 3))),
		"işaret: bozuk zaman":                  edit(t, data, reviewed(with(mark(to, core.Coin, 3), "marked", "dün"))),
		"işaret: zaman yok":                    edit(t, data, reviewed(with(mark(to, core.Coin, 3), "marked", nil))),
		"işaret: bilinmeyen alan":              edit(t, data, reviewed(with(mark(to, core.Coin, 3), "note", "x"))),
		"işaret: liste değil":                  edit(t, data, set("reviewed", "x")),
		"işaret: ikinci işaret kendi ödemesini kapsamıyor": edit(t, data, func(m map[string]any) {
			another(m)
			reviewed(mark(to, core.Coin, 3), mark(to, 2*core.Coin, 3))(m)
		}),
	}
	for name, bad := range cases {
		if _, err := load(bad, h, p); !errors.Is(err, ErrBadHistory) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := LoadHistory(filepath.Dir(file), h, p); !errors.Is(err, ErrBadHistory) {
		t.Errorf("dizin: %v", err)
	}
	// Sıfırlanmış test ağının eski zincirinden kalan geçmiş: hata dosyanın yolunu ve ne yapılacağını
	// söyler; dosyayı silmeyi önermez.
	if _, err := load(cases["başka zincir"], h, p); err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "taşıyın") ||
		strings.Contains(err.Error(), "silin") {
		t.Errorf("başka zincirin geçmişi: %v", err)
	}
	// Geçmiş başka cüzdanın ya da başka ağın başlığıyla okunmaz.
	if _, err := load(data, testHeader(other), p); !errors.Is(err, ErrBadHistory) {
		t.Errorf("başka cüzdan: %v", err)
	}
	if _, err := load(data, headerOn(t, "testnet", k), core.TestnetParams); !errors.Is(err, ErrBadHistory) {
		t.Errorf("başka ağın cüzdanı: %v", err)
	}
}

// Geçmiş, okunduktan sonra başka bir programın değiştirdiği dosyanın üstüne yazılmaz.
func TestHistoryChanged(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	path := newPendingPath(t)
	file := historyFor(path)
	advance := func(w *History) bool {
		w.f.NextNonce++
		return true
	}

	// Dosya yokken okunan geçmiş, bu arada oluşmuş bir dosyanın üstüne yazılmaz.
	hist := loadHistory(t, path, h, p)
	foreign := []byte("başka bir programın yazdığı")
	if err := os.WriteFile(file, foreign, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := hist.update(advance); !errors.Is(err, ErrHistoryChanged) || hist.NextNonce() != 1 {
		t.Fatalf("bu arada oluşan dosya: %v, sayaç %d", err, hist.NextNonce())
	}
	if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, foreign) {
		t.Fatalf("başka programın dosyası değişti: %v", err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	// Değişiklik yoksa dosya oluşturulmaz.
	if err := hist.update(func(*History) bool { return false }); err != nil || exists(t, file) {
		t.Fatalf("değişikliksiz güncelleme: %v", err)
	}
	if err := hist.update(advance); err != nil || hist.NextNonce() != 2 || !hist.Exists() {
		t.Fatalf("ilk yazım: %v", err)
	}

	// Okunduktan sonra değişen dosyanın üstüne yazılmaz.
	stale := loadHistory(t, path, h, p)
	if err := loadHistory(t, path, h, p).update(advance); err != nil {
		t.Fatal(err)
	}
	if err := stale.update(advance); !errors.Is(err, ErrHistoryChanged) || stale.NextNonce() != 2 {
		t.Fatalf("bayat okumayla yazım: %v, sayaç %d", err, stale.NextNonce())
	}
	if got := loadHistory(t, path, h, p).NextNonce(); got != 3 {
		t.Fatalf("diskteki sayaç %d", got)
	}
	// Okunduktan sonra silinen dosya yeniden yazılmaz.
	stale = loadHistory(t, path, h, p)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := stale.update(advance); !errors.Is(err, ErrHistoryChanged) || exists(t, file) {
		t.Fatalf("silinen dosya: %v", err)
	}
	if leftovers(t, filepath.Dir(path)) {
		t.Fatal("geride geçici dosya kaldı")
	}
}

// Kayıt kapatılırken önce geçmiş yazılır, sonra kayıt silinir. Geçmiş yazılamazsa kayıt yerinde
// kalır; iki adım arasında kesilen kapatma yinelenince sonuç ikinci kez yazılmaz ve sayaç ikinci kez
// oynamaz.
func TestClosePendingInterrupted(t *testing.T) {
	origRename, origRemove, origSync, origLink := renameFile, removeFile, syncParent, linkFile
	t.Cleanup(func() { renameFile, removeFile, syncParent, linkFile = origRename, origRemove, origSync, origLink })
	failed := errors.New("disk hatası")
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	path := newPendingPath(t)
	file := historyFor(path)
	to := testKey(t, "regtest").AccountID()
	a, b := payment(t, k, to, core.Coin, 1, 500), payment(t, k, to, core.Coin, 2, 500)
	state := func() (uint64, int) {
		t.Helper()
		hist := loadHistory(t, path, h, p)
		return hist.NextNonce(), hist.Len()
	}
	closeA := func() error {
		t.Helper()
		return closePending(t, path, h, p, reportOf(t, path, h, PendingConfirmed, 5, 6))
	}

	// Geçmiş dosyası oluşturulamıyor: sonuç saklanamadı, kayıt yerinde kalır.
	writeRecord(t, path, "", a)
	linkFile = func(string, string) error { return failed }
	if err := closeA(); !errors.Is(err, failed) || !exists(t, path) || exists(t, file) {
		t.Fatalf("oluşturulamayan geçmiş: %v", err)
	}
	// Geçmiş oluşturuldu ama dizin diske indirilemedi: dosya geri alınır, kayıt yerinde kalır.
	linkFile, syncParent = origLink, func(string) error { return failed }
	if err := closeA(); !errors.Is(err, failed) || !exists(t, path) || exists(t, file) {
		t.Fatalf("diske indirilemeyen yeni geçmiş: %v", err)
	}
	// Geçmiş yazıldı, kayıt silinemedi: hata döner. Yinelenen kapatma aynı sonucu ikinci kez yazmaz.
	syncParent, removeFile = origSync, func(string) error { return failed }
	for range 2 {
		if err := closeA(); !errors.Is(err, failed) || !exists(t, path) {
			t.Fatalf("silinemeyen kayıt: %v", err)
		}
		if n, count := state(); n != 2 || count != 1 {
			t.Fatalf("silinemeyen kayıttan sonra sayaç %d, %d kayıt", n, count)
		}
	}
	removeFile = origRemove
	if err := closeA(); err != nil || exists(t, path) {
		t.Fatalf("yinelenen kapatma: %v", err)
	}
	if n, count := state(); n != 2 || count != 1 {
		t.Fatalf("yinelenen kapatmadan sonra sayaç %d, %d kayıt", n, count)
	}

	// Var olan geçmiş yeniden yazılırken yeni içerik yerine konamadı: eski içerik durur, kayıt durur.
	writeRecord(t, path, "", b)
	closeB := func() error {
		t.Helper()
		return closePending(t, path, h, p, reportOf(t, path, h, PendingConfirmed, 7, 8))
	}
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	renameFile = func(string, string) error { return failed }
	if err := closeB(); !errors.Is(err, failed) || !exists(t, path) {
		t.Fatalf("yerine konamayan geçmiş: %v", err)
	}
	if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, before) || leftovers(t, filepath.Dir(path)) {
		t.Fatalf("yerine konamayan geçmişten sonra dosya değişti ya da geçici dosya kaldı (%v)", err)
	}
	// Yeni içerik yerine kondu ama dizin diske indirilemedi: hata döner, kayıt durur. Yinelenen kapatma
	// içeriği yeniden yazmaz, dizini yeniden diske indirir; o da başarısızsa kayıt yine durur.
	renameFile, syncParent = origRename, func(string) error { return failed }
	for range 2 {
		if err := closeB(); !errors.Is(err, failed) || !exists(t, path) {
			t.Fatalf("diske indirilemeyen geçmiş: %v", err)
		}
		if n, count := state(); n != 3 || count != 2 {
			t.Fatalf("diske indirilemeyen geçmişten sonra sayaç %d, %d kayıt", n, count)
		}
	}
	syncParent = origSync
	if err := closeB(); err != nil || exists(t, path) {
		t.Fatalf("yinelenen kapatma: %v", err)
	}
	if n, count := state(); n != 3 || count != 2 {
		t.Fatalf("son durumda sayaç %d, %d kayıt", n, count)
	}

	// Bayatlamış raporla, yerinde başka bir işlemin kaydı varken hiçbir şey yazılmaz.
	writeRecord(t, path, "", a)
	stale := reportOf(t, path, h, PendingExpired, 0, 600)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	writeRecord(t, path, "", payment(t, k, to, core.Coin, 3, 500))
	if err := closePending(t, path, h, p, stale); !errors.Is(err, ErrPendingChanged) || !exists(t, path) {
		t.Fatalf("değişen kayıt: %v", err)
	}
	if n, count := state(); n != 3 || count != 2 {
		t.Fatalf("değişen kayıttan sonra sayaç %d, %d kayıt", n, count)
	}
	// Sonucu belli olmayan işlemin kaydı kapatılmaz.
	if err := closePending(t, path, h, p, reportOf(t, path, h, PendingOpen, 0, 10)); err == nil || !exists(t, path) {
		t.Fatalf("açık işlemin kaydı kapatıldı: %v", err)
	}
}

// Geçmiş HistoryLimit kayda vardığında send yeni işlem imzalamaz (CheckRoom); kayıt kapatma sınıra
// takılmaz ve o boyuttaki dosya okunabilir kalır.
func TestHistoryFull(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	path := newPendingPath(t)
	to := testKey(t, "regtest").AccountID()
	hist := loadHistory(t, path, h, p)
	if err := hist.update(func(w *History) bool {
		for n := 1; n < HistoryLimit; n++ {
			w.add(Record{TxID: fmt.Sprintf("%064x", n), Receiver: to, Amount: 1, Fee: core.MempoolMinFee, Nonce: uint64(n), ExpiryHeight: int64(n) + 100,
				Outcome: OutcomeConfirmed, Height: int64(n), TipHeight: int64(n), Closed: stamp(testNow), Source: SourceImport})
		}
		w.f.NextNonce = HistoryLimit
		return true
	}); err != nil {
		t.Fatal(err)
	}
	hist = loadHistory(t, path, h, p)
	if err := hist.CheckRoom(0); err != nil || hist.Len() != HistoryLimit-1 {
		t.Fatalf("sınırın bir altında: %v (%d kayıt)", err, hist.Len())
	}
	// Önce bir kayıt daha yazılacaksa (kapatılacak açık kayıt) yeni işleme yer kalmaz.
	if err := hist.CheckRoom(1); !errors.Is(err, ErrHistoryFull) || !strings.Contains(err.Error(), "(kapatılacak kayıtla birlikte)") {
		t.Fatalf("sınırın bir altında, kapatılacak kayıtla: %v", err)
	}
	settle(t, path, h, "", payment(t, k, to, core.Coin, HistoryLimit, 20000), PendingConfirmed, 10001, 10002)
	hist = loadHistory(t, path, h, p)
	if err := hist.CheckRoom(0); !errors.Is(err, ErrHistoryFull) || strings.Contains(err.Error(), "kapatılacak") || hist.Len() != HistoryLimit ||
		hist.NextNonce() != HistoryLimit+1 {
		t.Fatalf("sınırda: %v (%d kayıt, sayaç %d)", err, hist.Len(), hist.NextNonce())
	}
	// Sınırın üstünde de kayıt kapatılır: açık bir işlemin sonucu geçmiş doldu diye yitirilmez.
	settle(t, path, h, "", payment(t, k, to, core.Coin, HistoryLimit+1, 20000), PendingConfirmed, 10003, 10004)
	hist = loadHistory(t, path, h, p)
	if err := hist.CheckRoom(0); !errors.Is(err, ErrHistoryFull) || hist.Len() != HistoryLimit+1 || hist.NextNonce() != HistoryLimit+2 {
		t.Fatalf("sınırın üstünde: %v (%d kayıt, sayaç %d)", err, hist.Len(), hist.NextNonce())
	}
	// Dolu geçmişte de gözden geçirme işareti konur: işaret kayıt eklemez, send'in sınırına takılmaz.
	if fresh, _ := hist.Unidentified(to, 1); len(fresh) != HistoryLimit-1 {
		t.Fatalf("gözden geçirilmemiş %d ödeme", len(fresh))
	}
	if err := hist.Review(to, 1, testNow); err != nil || hist.Len() != HistoryLimit+1 {
		t.Fatalf("dolu geçmişte işaret: %v (%d kayıt)", err, hist.Len())
	}
	if fresh, seen := loadHistory(t, path, h, p).Unidentified(to, 1); len(fresh) != 0 || len(seen) != HistoryLimit-1 {
		t.Fatalf("işaretten sonra: gözden geçirilmemiş %d, gözden geçirilmiş %d ödeme", len(fresh), len(seen))
	}
	if fi, err := os.Stat(historyFor(path)); err != nil || fi.Size() > maxHistoryBytes/4 {
		t.Fatalf("sınırdaki geçmiş dosyası okuma sınırına yakın: %v", err)
	}
}
