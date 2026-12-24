package wallet

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"quantum-bitcoin/core"
)

// reconciler bir cüzdan dosyası ile sahte düğüm arasındaki uzlaştırma sınamalarının ortak kurulumudur.
type reconciler struct {
	t    *testing.T
	k    *Key
	h    Header
	p    *core.Params
	s    *stubNode
	c    *Client
	path string
}

func newReconciler(t *testing.T) *reconciler {
	t.Helper()
	k := testKey(t, "regtest")
	s := newStubNode()
	return &reconciler{t: t, k: k, h: testHeader(k), p: core.RegtestParams, s: s, c: serve(t, s), path: newPendingPath(t)}
}

// hist cüzdanın diskteki geçmişidir.
func (r *reconciler) hist() *History {
	r.t.Helper()
	return loadHistory(r.t, r.path, r.h, r.p)
}

// raw geçmiş dosyasının içeriğidir (dosya yoksa nil).
func (r *reconciler) raw() []byte {
	r.t.Helper()
	data, err := os.ReadFile(historyFor(r.path))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.t.Fatal(err)
	}
	return data
}

// plan uzlaştırma planını hesaplar (id boş değilse o istek kimliği için).
func (r *reconciler) plan(id string) (*ReconcilePlan, error) {
	r.t.Helper()
	return Reconcile(r.c, r.hist(), r.path, r.h, r.p, id, testNow)
}

// apply planı hesaplar ve uygular (kullanıcının "evet" dediği durum); planı döndürür.
func (r *reconciler) apply(id string) *ReconcilePlan {
	r.t.Helper()
	pl, err := r.plan(id)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := ApplyReconcile(r.hist(), r.path, r.h, r.p, pl, testNow); err != nil {
		r.t.Fatal(err)
	}
	return pl
}

func (r *reconciler) pay(to string, amount int64, nonce uint64, expiry int64) core.Transaction {
	r.t.Helper()
	return payment(r.t, r.k, to, amount, nonce, expiry)
}

func (r *reconciler) settle(id string, tx core.Transaction, state PendingState, height, tip int64) {
	r.t.Helper()
	settle(r.t, r.path, r.h, id, tx, state, height, tip)
}

// record işlemin geçmişteki geçerli kaydıdır.
func (r *reconciler) record(tx core.Transaction) Record {
	r.t.Helper()
	rec, ok := r.hist().Record(tx.ID())
	if !ok {
		r.t.Fatalf("%s işleminin kaydı yok", tx.ID())
	}
	return rec
}

// Geçmişi olmayan cüzdan dosyası (kopya, restore) bu adresten zincire girmiş ödemeleri düğümden
// okuyup doğrulayarak öğrenir; o zamana kadar imzalamaz.
func TestReconcileImport(t *testing.T) {
	r := newReconciler(t)
	to, other := testKey(t, "regtest").AccountID(), testKey(t, "regtest").AccountID()
	txs := []core.Transaction{r.pay(to, core.Coin, 1, 500), r.pay(other, 2*core.Coin, 2, 500), r.pay(to, core.Coin, 3, 500)}
	heights := []int64{5, 5, 9}
	// İkisi aynı blokta üç giden işlem; aralarında gelen ödemeler. Sayfalar ikişer kayıtlık.
	r.s.set(func(s *stubNode) {
		s.addIn(3)
		s.addOut(txs[0], 5)
		s.addIn(5)
		s.addOut(txs[1], 5)
		s.addIn(7)
		s.addIn(8)
		s.addOut(txs[2], 9)
		s.addIn(11)
		s.pageSize = 2
	})
	counts := func() (pages, reads int) {
		r.s.set(func(s *stubNode) { pages, reads = s.pages, s.txReads })
		return
	}
	req := SendRequest{Receiver: to, Amount: core.Coin, Fee: FeeAuto}
	if _, err := Prepare(r.c, r.h, r.p, req, r.hist().NextNonce(), testNow); !errors.Is(err, ErrNonceMismatch) {
		t.Fatalf("geçmişi olmayan dosyayla özet: %v", err)
	}

	pl, err := r.plan("")
	if err != nil {
		t.Fatal(err)
	}
	if pl.Counter != 1 || pl.NodeNonce != 4 || pl.NewCounter != 4 || pl.TipHeight != 11 || len(pl.Imports) != 3 || len(pl.Changes) != 0 ||
		pl.Close != nil || len(pl.Waiting) != 0 || len(pl.Behind) != 0 || pl.Gap || pl.Remaining != 0 || pl.Stopped != nil || pl.Empty() ||
		!pl.Agrees() || pl.PendingTxID() != "" {
		t.Fatalf("plan %+v", pl)
	}
	for i := range txs {
		want := Record{TxID: txs[i].ID(), Receiver: txs[i].Receiver, Amount: txs[i].Amount, Fee: txs[i].Fee, Nonce: uint64(i + 1), ExpiryHeight: 500,
			Outcome: OutcomeConfirmed, Height: heights[i], TipHeight: 11, Closed: stamp(testNow), Source: SourceImport}
		if pl.Imports[i] != want {
			t.Fatalf("%d. içe aktarılacak işlem %+v", i+1, pl.Imports[i])
		}
	}
	// Plan hesaplamak hiçbir şeyi değiştirmez; adres geçmişi sayfa sayfa okunmuştur.
	if pages, _ := counts(); r.raw() != nil || pages < 4 {
		t.Fatalf("plan hesaplanırken geçmiş yazıldı ya da sayfalar okunmadı (%d sayfa)", pages)
	}

	if err := ApplyReconcile(r.hist(), r.path, r.h, r.p, pl, testNow); err != nil {
		t.Fatal(err)
	}
	hist := r.hist()
	if n, err := hist.SigningNonce(); err != nil || n != 4 || hist.Len() != 3 || hist.Last() != nil {
		t.Fatalf("uzlaştırmadan sonra: imza nonce'u %d (%v), %d kayıt", n, err, hist.Len())
	}
	for i := range txs {
		if rec := r.record(txs[i]); rec != pl.Imports[i] {
			t.Fatalf("%d. içe aktarılan kayıt %+v", i+1, rec)
		}
	}
	// Aynı plan ikinci kez uygulanmaz: geçmiş, plan hesaplandığındaki geçmiş değil.
	if err := ApplyReconcile(r.hist(), r.path, r.h, r.p, pl, testNow); !errors.Is(err, ErrHistoryChanged) || r.hist().Len() != 3 {
		t.Fatalf("bayat plan: %v", err)
	}
	// Artık imzalanabilir; içe aktarılan ödeme yinelenen ödeme denetiminde görülür.
	if q, err := Prepare(r.c, r.h, r.p, req, 4, testNow); err != nil || q.Tx.Nonce != 4 {
		t.Fatalf("uzlaştırmadan sonra özet: %v", err)
	}
	if d, err := FindDuplicate(downClient(t), hist, to, core.Coin); err != nil || d == nil || d.Record.TxID != txs[2].ID() || d.Record.Source != SourceImport {
		t.Fatalf("içe aktarılan ödeme yineleme sayılmadı: %+v, %v", d, err)
	}
	// İlk iki ödeme ExpiryDepth'ten fazla onay taşıyor (uç 11, blok 5): kesinleşmişlerdir. Üçüncüsü
	// (blok 9) kesinleşmemiştir.
	if hist.Settled() != 3 || pl.Settled != 3 {
		t.Fatalf("uzlaştırmadan sonra kesinleşme sınırı %d (plan %d)", hist.Settled(), pl.Settled)
	}
	// Düğümle uyumlu cüzdanda uzlaştırma bir şey değiştirmez. Kesinleşmemiş ödeme zincirle yeniden
	// karşılaştırılır: adres geçmişinin tek sayfası ve en yeni bloğun yerinde olduğunu soran tek sorgu;
	// bilinen işlemin kendisi okunmaz.
	pages, reads := counts()
	pl, err = r.plan("")
	if err != nil || !pl.Empty() || !pl.Agrees() || pl.Counter != 4 || pl.Settled != 3 {
		t.Fatalf("uyumlu cüzdanın planı %+v, %v", pl, err)
	}
	if p2, r2 := counts(); p2 != pages+1 || r2 != reads+1 {
		t.Fatalf("uyumlu cüzdan için düğümden %d sayfa, %d işlem okundu", p2-pages, r2-reads)
	}
	// Üçüncü ödeme de ExpiryDepth'ten fazla onay alınca sınır sayaca varır. Plan boştur, ama uygulanır
	// (sınır yalnızca düğümden gözlenenin kaydıdır); ondan sonra uyumlu cüzdan için düğümün zinciri
	// okunmaz.
	r.s.set(func(s *stubNode) { s.tip = 9 + ExpiryDepth - 1 })
	if pl, err := r.plan(""); err != nil || !pl.Empty() || pl.Settled != 3 {
		t.Fatalf("ExpiryDepth onaylı ödeme kesinleşti: plan %+v, %v", pl, err)
	}
	r.s.set(func(s *stubNode) { s.tip++ })
	if pl := r.apply(""); !pl.Empty() || !pl.Agrees() || pl.Settled != 4 || r.hist().Settled() != 4 || r.hist().Len() != 3 || r.hist().NextNonce() != 4 {
		t.Fatalf("kesinleşen son ödemenin planı %+v (sınır %d)", pl, r.hist().Settled())
	}
	pages, reads = counts()
	if pl, err := r.plan(""); err != nil || !pl.Empty() || !pl.Agrees() || pl.Settled != 4 {
		t.Fatalf("kesinleşmiş cüzdanın planı %+v, %v", pl, err)
	}
	if p2, r2 := counts(); p2 != pages || r2 != reads {
		t.Fatalf("kesinleşmiş cüzdan için düğümden %d sayfa, %d işlem okundu", p2-pages, r2-reads)
	}
}

// Uzlaştırma körlemesine kabul değildir: düğümün gösterdiği her işlemin imzası, göndereni ve nonce'u
// doğrulanır; tutarsız yanıt veren düğümle hiçbir şey yazılmaz.
func TestReconcileHostile(t *testing.T) {
	to := testKey(t, "regtest").AccountID()
	// chain cüzdanın başka bir kopyasının üç ödemesini (5, 6 ve 7. bloklarda) taşıyan düğümü ve geçmişi
	// olmayan cüzdanı kurar.
	chain := func() (*reconciler, []core.Transaction) {
		t.Helper()
		r := newReconciler(t)
		txs := []core.Transaction{r.pay(to, core.Coin, 1, 500), r.pay(to, 2*core.Coin, 2, 500), r.pay(to, 3*core.Coin, 3, 500)}
		r.s.set(func(s *stubNode) {
			for i := range txs {
				s.addOut(txs[i], int64(5+i))
			}
			s.tip = 20
		})
		return r, txs
	}
	// refused uzlaştırmanın want hatasıyla reddedildiğini ve geçmişin değişmediğini denetler.
	refused := func(name string, r *reconciler, want error) {
		t.Helper()
		before := r.raw()
		if pl, err := r.plan(""); !errors.Is(err, want) || pl != nil {
			t.Errorf("%s: plan %v, hata %v", name, pl != nil, err)
		}
		if !bytes.Equal(r.raw(), before) {
			t.Errorf("%s: geçmiş değişti", name)
		}
	}

	// Düğüm bir işlemi adres geçmişinde göstermiyor (sıradaki nonce onu sayıyor).
	r, txs := chain()
	r.s.set(func(s *stubNode) { s.history = append(s.history[:1:1], s.history[2:]...) })
	refused("gizlenen işlem", r, ErrNodeResponse)

	// Düğümün sıradaki nonce'u adres geçmişindeki işlemlerden az: en eski işlem sayılmaz, kalanların
	// sırası kendi nonce'larını tutmaz.
	r, _ = chain()
	r.s.set(func(s *stubNode) { s.nonce = 3 })
	refused("fazladan işlem", r, ErrNodeResponse)
	// Hiç giden işlem olmadığını söyleyen düğümün adres geçmişinde giden işlem var.
	r, txs = chain()
	r.settle("", txs[0], PendingConfirmed, 5, 20)
	r.s.set(func(s *stubNode) { s.nonce = 1 })
	refused("sıradaki nonce'u 1 bildiren düğüm", r, ErrNodeResponse)

	// İşlemlerin sırası değiştirilmiş.
	r = newReconciler(t)
	txs = []core.Transaction{r.pay(to, core.Coin, 1, 500), r.pay(to, 2*core.Coin, 2, 500)}
	r.s.set(func(s *stubNode) {
		s.addOut(txs[1], 5)
		s.addOut(txs[0], 6)
	})
	refused("sırası değişmiş işlemler", r, ErrNodeResponse)

	// Başka bir anahtarın imzaladığı (geçerli imzalı) işlem bu hesabın ödemesi diye gösteriliyor.
	r = newReconciler(t)
	own, foreign := r.pay(to, core.Coin, 1, 500), payment(t, testKey(t, "regtest"), to, core.Coin, 2, 500)
	r.s.set(func(s *stubNode) {
		s.addOut(own, 5)
		s.addOut(foreign, 6)
	})
	refused("başka anahtarın işlemi", r, ErrNodeResponse)

	// Düğüm sorulan kimlik için başka bir işlem döndürüyor: o işlem içe aktarılmaz. Ondan önceki
	// doğrulanan işlemler aktarılır, sayaç oraya kadar ilerler; kalan okunamadıkça uzlaştırma hata verir.
	r, txs = chain()
	r.s.set(func(s *stubNode) { s.txs[txs[1].ID()] = txs[2] })
	pl, err := r.plan("")
	if err != nil || len(pl.Imports) != 1 || pl.Imports[0].TxID != txs[0].ID() || pl.Remaining != 2 || !errors.Is(pl.Stopped, ErrNodeResponse) ||
		pl.NewCounter != 2 || pl.Agrees() {
		t.Fatalf("başka işlem döndüren düğüm: plan %+v, %v", pl, err)
	}
	if err := ApplyReconcile(r.hist(), r.path, r.h, r.p, pl, testNow); err != nil || r.hist().NextNonce() != 2 {
		t.Fatalf("kısmi plan: %v", err)
	}
	refused("okunamayan işlemde duran uzlaştırma", r, ErrNodeResponse)

	// İmzası bozuk işlem (kendi kimliğiyle gösterilse de) içe aktarılmaz.
	r, txs = chain()
	bad := txs[1]
	bad.Signature = bytes.Clone(bad.Signature)
	bad.Signature[len(bad.Signature)-1] ^= 1
	r.s.set(func(s *stubNode) {
		s.history[1].TxID = bad.ID()
		s.mined[bad.ID()], s.txs[bad.ID()] = 6, bad
	})
	pl, err = r.plan("")
	if err != nil || len(pl.Imports) != 1 || !errors.Is(pl.Stopped, ErrNodeResponse) || pl.NewCounter != 2 {
		t.Fatalf("imzası bozuk işlem: plan %+v, %v", pl, err)
	}

	// Düğüm bir işlemi son kullanma yüksekliğinden sonraki bir blokta gösteriyor (uzlaşma kuralı buna
	// izin vermez): işlem içe aktarılmaz, bilinen bir kaydın sonucu da o yükseklikle düzeltilmez.
	r = newReconciler(t)
	overdue := r.pay(to, core.Coin, 1, 30)
	r.s.set(func(s *stubNode) { s.addOut(overdue, 31) })
	refused("süresinden sonraki blokta gösterilen işlem", r, ErrNodeResponse)
	r = newReconciler(t)
	overdue = r.pay(to, core.Coin, 1, 30)
	r.settle("", overdue, PendingExpired, 0, 40)
	r.s.set(func(s *stubNode) { s.addOut(overdue, 31) })
	refused("bilinen kaydı süresinden sonraki blokta gösteren düğüm", r, ErrNodeResponse)
	// Son kullanma yüksekliğindeki blok ise geçerlidir.
	r = newReconciler(t)
	overdue = r.pay(to, core.Coin, 1, 30)
	r.s.set(func(s *stubNode) { s.addOut(overdue, 30) })
	if pl, err := r.plan(""); err != nil || len(pl.Imports) != 1 || pl.Imports[0].Height != 30 {
		t.Fatalf("son kullanma yüksekliğinde onaylanan işlem: plan %+v, %v", pl, err)
	}

	// Adres geçmişi ile işlem sorgusu aynı işlem için başka blok söylüyor ya da listelenen işlem
	// sorulunca zincirde yok: düğümün zinciri değişiyor olmalı; düzelmezse hiçbir şey yazılmaz.
	r, txs = chain()
	r.s.set(func(s *stubNode) { s.mined[txs[1].ID()] = 8 })
	refused("blok bilgisi tutmayan düğüm", r, ErrChainMoved)
	r, txs = chain()
	r.s.set(func(s *stubNode) { delete(s.mined, txs[1].ID()) })
	refused("listelediği işlemi zincirde göstermeyen düğüm", r, ErrChainMoved)
	// Okumanın sonunda en yeni giden işlemin bloğu yeniden sorulur.
	r, txs = chain()
	r.settle("", txs[2], PendingConfirmed, 7, 20)
	r.s.set(func(s *stubNode) { s.mined[txs[2].ID()] = 9 })
	refused("en yeni işlemin bloğu değişen düğüm", r, ErrChainMoved)

	// Sayfalar arasında uç sürekli değişiyor.
	r, _ = chain()
	r.s.set(func(s *stubNode) {
		s.pageSize = 1
		s.onRequest = func(s *stubNode, path string) {
			if path == "/history" {
				s.tip++
			}
		}
	})
	refused("okurken değişen zincir", r, ErrChainMoved)
	// Uç bir kez değişirse okuma yinelenir ve tutarlı ikinci okuma kullanılır.
	r, _ = chain()
	r.s.set(func(s *stubNode) {
		s.pageSize = 1
		s.tipHashes = []string{stubBlockHash(98), stubBlockHash(99)}
	})
	if pl, err := r.plan(""); err != nil || len(pl.Imports) != 3 || !pl.Agrees() {
		t.Fatalf("bir kez değişen uç: plan %+v, %v", pl, err)
	}
	// Düğüm imleci dikkate almıyor: her sayfa isteğine en yeni sayfayı (yalnızca gelen bir ödeme)
	// veriyor. Tarama dönüp durmaz: istenen imleçten eski olmayan sayfa reddedilir.
	r, _ = chain()
	r.s.set(func(s *stubNode) {
		s.addIn(21)
		s.pageSize, s.stuck = 1, true
	})
	refused("imleci dikkate almayan düğüm", r, ErrNodeResponse)
	var asked int
	r.s.set(func(s *stubNode) { asked = s.pages })
	if asked != 2 {
		t.Fatalf("imleci dikkate almayan düğümden %d sayfa istendi", asked)
	}
	// Okuma sırasında bu adresten yeni bir işlem zincire girerse okuma yinelenir.
	r, _ = chain()
	late, added := r.pay(to, core.Coin, 4, 500), false
	r.s.set(func(s *stubNode) {
		s.onRequest = func(s *stubNode, path string) {
			if path == "/history" && !added {
				added = true
				s.addOut(late, 21)
			}
		}
	})
	if pl, err := r.plan(""); err != nil || len(pl.Imports) != 4 || pl.NodeNonce != 5 || pl.Imports[3].TxID != late.ID() || !pl.Agrees() {
		t.Fatalf("okurken zincire giren işlem: plan %+v, %v", pl, err)
	}

	// Havuzda bu adresten işlem beklerken zincirdeki işlemler sayılamaz.
	r, _ = chain()
	r.s.set(func(s *stubNode) { s.poolOut = core.Coin })
	refused("havuzda bekleyen işlem", r, ErrPoolBusy)
	// Ulaşılamayan düğüm.
	r, _ = chain()
	if pl, err := Reconcile(downClient(t), r.hist(), r.path, r.h, r.p, "", testNow); err == nil || pl != nil {
		t.Fatalf("ulaşılamayan düğüm: %v", err)
	}
}

// Nonce'u başka bir işlemce harcanmış açık kayıt (ErrNonceMoved) kendiliğinden kapanmaz; uzlaştırma
// harcayan işlemi düğümden okuyup doğrular ve kaydı "çakıştı" sonucuyla kapatır.
func TestReconcileMoved(t *testing.T) {
	origRemove := removeFile
	t.Cleanup(func() { removeFile = origRemove })
	r := newReconciler(t)
	to := testKey(t, "regtest").AccountID()
	mine := r.pay(to, core.Coin, 1, 120)
	writeRecord(t, r.path, "fatura-1", mine)
	// Cüzdanın başka bir kopyası aynı nonce'la aynı ödemeyi yapmış ve o onaylanmış.
	theirs := r.pay(to, core.Coin, 1, 300)
	r.s.set(func(s *stubNode) {
		s.addOut(theirs, 50)
		s.tip = 120 + ExpiryDepth
	})

	// Kaydın süresi dolmadan uzlaştırma yapılmaz: işlem hâlâ açık.
	if pl, err := r.plan(""); !errors.Is(err, ErrReconcileOpen) || pl != nil {
		t.Fatalf("süresi dolmamış kayıt: %v", err)
	}
	r.s.set(func(s *stubNode) { s.tip++ })
	if _, err := ResolvePending(r.c, r.path, r.hist(), r.h, r.p, true); !errors.Is(err, ErrNonceMoved) {
		t.Fatalf("nonce'u harcanmış kayıt: %v", err)
	}
	pl, err := r.plan("")
	if err != nil {
		t.Fatal(err)
	}
	if len(pl.Imports) != 1 || pl.Imports[0].TxID != theirs.ID() || pl.Close == nil || pl.Close.TxID != mine.ID() || pl.CloseWith != theirs.ID() ||
		pl.NewCounter != 2 || pl.PendingTxID() != mine.ID() || !pl.Agrees() || pl.Empty() {
		t.Fatalf("plan %+v", pl)
	}
	if r.raw() != nil || !exists(t, r.path) {
		t.Fatal("plan hesaplanırken kayıtlar değişti")
	}

	// Geçmiş yazıldıktan sonra kayıt silinemezse uzlaştırma yinelenir: aynı sonuç ikinci kez yazılmaz,
	// kayıt silinir.
	failed := errors.New("disk hatası")
	removeFile = func(string) error { return failed }
	if err := ApplyReconcile(r.hist(), r.path, r.h, r.p, pl, testNow); !errors.Is(err, failed) || !exists(t, r.path) {
		t.Fatalf("silinemeyen kayıt: %v", err)
	}
	removeFile = origRemove
	written := r.raw()
	pl, err = r.plan("")
	if err != nil || len(pl.Imports) != 0 || pl.Close == nil || pl.Empty() || pl.NewCounter != 2 {
		t.Fatalf("yinelenen plan %+v, %v", pl, err)
	}
	if err := ApplyReconcile(r.hist(), r.path, r.h, r.p, pl, testNow); err != nil || exists(t, r.path) || !bytes.Equal(r.raw(), written) {
		t.Fatalf("yinelenen uzlaştırma: %v", err)
	}

	hist := r.hist()
	rec := r.record(mine)
	if rec.Outcome != OutcomeConflicted || rec.ConflictWith != theirs.ID() || rec.RequestID != "fatura-1" || rec.Source != SourceReconcile ||
		rec.Height != 0 || hist.NextNonce() != 2 || hist.Len() != 2 {
		t.Fatalf("çakışan kayıt %+v, sayaç %d, %d kayıt", rec, hist.NextNonce(), hist.Len())
	}
	if other := r.record(theirs); other.Outcome != OutcomeConfirmed || other.Height != 50 || other.Source != SourceImport {
		t.Fatalf("nonce'u harcayan işlemin kaydı %+v", other)
	}
	// Kapatılan kayıt cüzdanın son kaydıdır ve düğümle uyumludur (zincirde değil): yeniden açılmaz.
	if last := hist.Last(); last == nil || last.Record.TxID != mine.ID() {
		t.Fatal("çakışan kayıt son kayıt değil")
	}
	if reopened, err := WatchLast(r.c, hist, r.path, r.h, r.p); reopened != nil || err != nil {
		t.Fatalf("çakışan kayıt yeniden açıldı: %v", err)
	}
	// İsteğin sonucu: nonce'u aynı alıcıya aynı tutarı ödeyen işlem harcadı; "ödenmedi" denmez.
	if rep, err := ResolveRequest(r.c, hist, "fatura-1"); err != nil || rep.State != RequestPaidElsewhere || rep.Paid.TxID != theirs.ID() {
		t.Fatalf("çakışan isteğin sonucu %+v, %v", rep, err)
	}
	// Aynı ödeme yeniden istenirse yinelenen ödeme olarak görülür.
	if d, err := FindDuplicate(r.c, hist, to, core.Coin); err != nil || d == nil || d.Record.TxID != theirs.ID() {
		t.Fatalf("yinelenen ödeme: %+v, %v", d, err)
	}

	// Açık ya da onaylanmış kayıt uzlaştırmayla kapatılmaz.
	next := r.pay(to, core.Coin, 2, 900)
	writeRecord(t, r.path, "", next)
	if pl, err := r.plan(""); !errors.Is(err, ErrReconcileOpen) || pl != nil {
		t.Fatalf("açık kayıt: %v", err)
	}
	r.s.set(func(s *stubNode) { s.addOut(next, 130) })
	if pl, err := r.plan(""); !errors.Is(err, ErrReconcileOpen) || pl != nil {
		t.Fatalf("onaylanmış kayıt: %v", err)
	}
}

// Düğüm cüzdanın sayacının gerisindeyse (cüzdanın onaylandığını bildiği işlemler düğümün zincirinde
// yok) sayaç, o işlemler hâlâ zincire girebilecekken geri alınmaz: düğüm zincirin gerisinde olabilir.
func TestReconcileBehind(t *testing.T) {
	r := newReconciler(t)
	to := testKey(t, "regtest").AccountID()
	a, b := r.pay(to, core.Coin, 1, 500), r.pay(to, 2*core.Coin, 2, 500)
	r.settle("", a, PendingConfirmed, 10, 10)
	r.settle("", b, PendingConfirmed, 11, 11)
	r.s.set(func(s *stubNode) {
		s.addOut(a, 10)
		s.tip = 300
	})
	pl, err := r.plan("")
	if err != nil || !pl.Empty() || pl.Agrees() || len(pl.Behind) != 1 || pl.Behind[0].TxID != b.ID() || pl.NewCounter != 3 || pl.NodeNonce != 2 ||
		pl.Settled != 2 {
		t.Fatalf("gerideki düğümün planı %+v, %v", pl, err)
	}
	// Uygulansa da kayıtlar ve sayaç değişmez; yalnızca düğümün zincirinde ExpiryDepth'ten fazla onayla
	// görülen ilk ödemenin kesinleştiği yazılır. Düğümün göstermediği ödemenin nonce'u kesinleşmez.
	if err := ApplyReconcile(r.hist(), r.path, r.h, r.p, pl, testNow); err != nil {
		t.Fatalf("boş planın uygulanması: %v", err)
	}
	if hist := r.hist(); hist.Len() != 2 || hist.NextNonce() != 3 || hist.Settled() != 2 || r.record(b).Outcome != OutcomeConfirmed {
		t.Fatalf("boş plandan sonra %d kayıt, sayaç %d, kesinleşme sınırı %d", hist.Len(), hist.NextNonce(), hist.Settled())
	}
	// Aynı plan yeniden uygulanırsa dosya yeniden yazılmaz.
	written := r.raw()
	if err := ApplyReconcile(r.hist(), r.path, r.h, r.p, pl, testNow); err != nil || !bytes.Equal(r.raw(), written) {
		t.Fatalf("boş planın ikinci kez uygulanması: %v", err)
	}
	if _, err := Prepare(r.c, r.h, r.p, SendRequest{Receiver: to, Amount: core.Coin, Fee: FeeAuto}, r.hist().NextNonce(), testNow); !errors.Is(err, ErrNonceMismatch) {
		t.Fatalf("gerideki düğümle özet: %v", err)
	}

	// İşlem artık zincire giremeyecekken (uç son kullanma yüksekliğini ExpiryDepth'ten fazla geçmiş)
	// kayıt "süresi doldu" olur ve sayaç düğümün sıradaki nonce'una geri alınır.
	r.s.set(func(s *stubNode) { s.tip = 500 + ExpiryDepth })
	if pl, err := r.plan(""); err != nil || !pl.Empty() || len(pl.Behind) != 1 {
		t.Fatalf("süre dolumunun eşiğinde plan %+v, %v", pl, err)
	}
	r.s.set(func(s *stubNode) { s.tip++ })
	pl = r.apply("")
	if len(pl.Changes) != 1 || pl.Changes[0].Old.TxID != b.ID() || pl.Changes[0].New.Outcome != OutcomeExpired || pl.NewCounter != 2 || !pl.Agrees() {
		t.Fatalf("süresi dolan kaydın planı %+v", pl)
	}
	if rec := r.record(b); rec.Outcome != OutcomeExpired || rec.Source != SourceReconcile || r.hist().NextNonce() != 2 || r.record(a).Outcome != OutcomeConfirmed {
		t.Fatalf("geri alınan kayıt %+v, sayaç %d", rec, r.hist().NextNonce())
	}
	if pl, err := r.plan(""); err != nil || !pl.Empty() || !pl.Agrees() {
		t.Fatalf("geri almadan sonra plan %+v, %v", pl, err)
	}

	// Sayaç geri alınacaksa, düğümün zincirinin ötesindeki hâlâ geçerli her kayıt buna engeldir:
	// "yapılmadı" yazan işlem de araya girip onaylanabilir.
	r = newReconciler(t)
	a = r.pay(to, core.Coin, 1, 500)
	r.settle("", a, PendingConfirmed, 10, 10)
	open := r.pay(to, core.Coin, 2, 900)
	r.settle("", open, PendingExpired, 0, 907)
	r.s.set(func(s *stubNode) { s.tip = 600 })
	pl, err = r.plan("")
	if err != nil || !pl.Empty() || pl.Agrees() || len(pl.Behind) != 1 || pl.Behind[0].TxID != open.ID() || len(pl.Changes) != 0 {
		t.Fatalf("geçerli kayıt varken geri alma planı %+v, %v", pl, err)
	}
	// O kayıt da geçersizleşince ikisi birden çözülür: onaylı yazan "süresi doldu" olur, sayaç 1'e döner.
	r.s.set(func(s *stubNode) { s.tip = 900 + ExpiryDepth + 1 })
	pl = r.apply("")
	if len(pl.Changes) != 1 || pl.Changes[0].Old.TxID != a.ID() || pl.NewCounter != 1 || !pl.Agrees() || r.hist().NextNonce() != 1 {
		t.Fatalf("geri alma planı %+v", pl)
	}

	// Sayaç geçmişin açıklamadığı kadar ilerideyse (elle değiştirilmiş dosya) geri alınmaz.
	r = newReconciler(t)
	a = r.pay(to, core.Coin, 1, 500)
	r.settle("", a, PendingConfirmed, 10, 10)
	hist := r.hist()
	if err := hist.update(func(w *History) bool {
		w.f.NextNonce = 5
		return true
	}); err != nil {
		t.Fatal(err)
	}
	r.s.set(func(s *stubNode) {
		s.addOut(a, 10)
		s.tip = 2000
	})
	if pl, err := r.plan(""); err != nil || !pl.Gap || !pl.Empty() || pl.Agrees() || pl.NewCounter != 5 {
		t.Fatalf("açıklanamayan sayaç: plan %+v, %v", pl, err)
	}

	// Geçmişte "süresi doldu" yazan işlem zincirdeyse sonucu "onaylandı" olur ve sayaç ilerler.
	r = newReconciler(t)
	a = r.pay(to, core.Coin, 1, 500)
	r.settle("fatura-7", a, PendingExpired, 0, 507)
	r.s.set(func(s *stubNode) {
		s.addOut(a, 499)
		s.tip = 600
	})
	pl = r.apply("")
	if len(pl.Changes) != 1 || pl.Changes[0].New.Outcome != OutcomeConfirmed || pl.Changes[0].New.Height != 499 || pl.NewCounter != 2 || !pl.Agrees() {
		t.Fatalf("sonradan onaylanan işlemin planı %+v", pl)
	}
	if rec := r.record(a); rec.Outcome != OutcomeConfirmed || rec.RequestID != "fatura-7" || rec.Signed == "" || r.hist().NextNonce() != 2 {
		t.Fatalf("sonradan onaylanan işlemin kaydı %+v", rec)
	}
}

// Geçmişte onaylı yazan bir işlemin nonce'unu zincirde başka bir işlem tutuyorsa kayıt, işlem artık
// zincire giremeyecek olana kadar "onaylandı" kalır: sığ bir çatal geri dönerse işlem yeniden zincire
// girer; "yapılmadı" denip aynı ödeme yeniden imzalanmış olsaydı iki ödeme olurdu.
func TestReconcileDisplaced(t *testing.T) {
	r := newReconciler(t)
	to, other := testKey(t, "regtest").AccountID(), testKey(t, "regtest").AccountID()
	a, b, c := r.pay(to, core.Coin, 1, 500), r.pay(other, 2*core.Coin, 2, 500), r.pay(to, 3*core.Coin, 3, 800)
	r.settle("", a, PendingConfirmed, 10, 10)
	r.settle("fatura-b", b, PendingConfirmed, 20, 20)
	r.settle("", c, PendingConfirmed, 21, 21)
	// Düğümün zincirinde b'nin yerinde başka bir işlem (x) var, c yok.
	x := r.pay(to, 4*core.Coin, 2, 600)
	r.s.set(func(s *stubNode) {
		s.addOut(a, 10)
		s.addOut(x, 20)
		s.tip = 100
	})
	pl := r.apply("")
	if len(pl.Imports) != 1 || pl.Imports[0].TxID != x.ID() || len(pl.Changes) != 0 || len(pl.Waiting) != 1 || pl.Waiting[0].Record.TxID != b.ID() ||
		pl.Waiting[0].By != x.ID() || len(pl.Behind) != 1 || pl.Behind[0].TxID != c.ID() || pl.NewCounter != 4 || pl.Agrees() {
		t.Fatalf("süresi dolmamış, yeri değişmiş kaydın planı %+v", pl)
	}
	// b "onaylandı" kalır: isteğin sonucu belirsizdir, aynı ödeme yineleme sayılır ve cüzdan imzalamaz.
	hist := r.hist()
	if rec := r.record(b); rec.Outcome != OutcomeConfirmed || hist.NextNonce() != 4 {
		t.Fatalf("bekletilen kayıt %+v, sayaç %d", rec, hist.NextNonce())
	}
	if _, err := ResolveRequest(r.c, hist, "fatura-b"); !errors.Is(err, ErrRequestUnsure) {
		t.Fatalf("bekletilen isteğin sonucu: %v", err)
	}
	if d, err := FindDuplicate(r.c, hist, other, 2*core.Coin); err != nil || d == nil || d.Record.TxID != b.ID() {
		t.Fatalf("bekletilen ödeme yineleme sayılmadı: %+v, %v", d, err)
	}
	req := SendRequest{Receiver: other, Amount: 2 * core.Coin, Fee: FeeAuto}
	if _, err := Prepare(r.c, r.h, r.p, req, hist.NextNonce(), testNow); !errors.Is(err, ErrNonceMismatch) {
		t.Fatalf("bekletilen kayıt varken özet: %v", err)
	}

	// b'nin süresi dolunca "çakıştı" olur; c hâlâ geçerli olduğundan sayaç geri alınmaz.
	r.s.set(func(s *stubNode) { s.tip = 500 + ExpiryDepth + 1 })
	pl = r.apply("")
	if len(pl.Imports) != 0 || len(pl.Changes) != 1 || pl.Changes[0].New.Outcome != OutcomeConflicted || pl.Changes[0].New.ConflictWith != x.ID() ||
		len(pl.Waiting) != 0 || len(pl.Behind) != 1 || pl.NewCounter != 4 || pl.Agrees() {
		t.Fatalf("süresi dolan, yeri değişmiş kaydın planı %+v", pl)
	}
	if rec := r.record(b); rec.Outcome != OutcomeConflicted || rec.ConflictWith != x.ID() || rec.RequestID != "fatura-b" {
		t.Fatalf("çakışan kayıt %+v", rec)
	}
	// b'nin isteği ödenmedi: nonce'unu harcayan işlem başka bir ödeme.
	if rep, err := ResolveRequest(r.c, r.hist(), "fatura-b"); err != nil || rep.State != RequestUnpaid {
		t.Fatalf("çakışan isteğin sonucu %+v, %v", rep, err)
	}
	// c'nin de süresi dolunca "süresi doldu" olur ve sayaç düğümün sıradaki nonce'una iner.
	r.s.set(func(s *stubNode) { s.tip = 800 + ExpiryDepth + 1 })
	pl = r.apply("")
	if len(pl.Changes) != 1 || pl.Changes[0].Old.TxID != c.ID() || pl.Changes[0].New.Outcome != OutcomeExpired || pl.NewCounter != 3 || !pl.Agrees() {
		t.Fatalf("son plan %+v", pl)
	}
	hist = r.hist()
	if n, err := hist.SigningNonce(); err != nil || n != 3 || r.record(a).Outcome != OutcomeConfirmed || r.record(x).Outcome != OutcomeConfirmed {
		t.Fatalf("son durumda imza nonce'u %d, %v", n, err)
	}
	if _, err := Prepare(r.c, r.h, r.p, req, 3, testNow); err != nil {
		t.Fatalf("uzlaşmış cüzdanla özet: %v", err)
	}

	// Son kapatılan ödemenin (a) yerine sığ bir reorg başka bir işlem (y: cüzdanın başka bir kopyasının
	// ödemesi) koymuş: nonce sayısı tutuyor, içerik tutmuyor.
	r = newReconciler(t)
	a = r.pay(to, core.Coin, 1, 500)
	r.settle("fatura-a", a, PendingConfirmed, 10, 10)
	y := r.pay(to, 4*core.Coin, 1, 600)
	r.s.set(func(s *stubNode) {
		s.addOut(y, 10)
		s.tip = 12
	})
	watch := func() (*Closed, error) {
		t.Helper()
		return WatchLast(r.c, r.hist(), r.path, r.h, r.p)
	}
	// Kayıt yeniden açılmaz: a'nın nonce'unu zincirde başka bir işlem tutuyor, a artık gönderilemez ve
	// açık bir kayıt cüzdanı a'nın süresi dolana kadar kilitlerdi.
	if reopened, err := watch(); reopened != nil || err != nil || exists(t, r.path) {
		t.Fatalf("nonce'u zincirde tutulan son kayıt yeniden açıldı: %v, %v", reopened != nil, err)
	}
	// Cüzdan yine de imzalamaz: sayaç düğümün nonce'unu tutuyor, ama geçmiş zinciri açıklamıyor.
	if n, err := r.hist().SigningNonce(); err != nil || n != 2 {
		t.Fatalf("imza nonce'u %d, %v", n, err)
	}
	if err := CheckRecent(r.c, r.hist()); !errors.Is(err, ErrHistoryStale) {
		t.Fatalf("yeri değişen son kayıt görülmedi: %v", err)
	}
	if err := InStep(r.c, r.hist(), r.h.Address); !errors.Is(err, ErrHistoryStale) {
		t.Fatalf("yeri değişen son kayıtla cüzdan düğümle uyumlu sayıldı: %v", err)
	}
	// Uzlaştırma, sayaç düğümle aynıyken de tarar: y içe aktarılır, a süresi dolana kadar bekletilir.
	pl = r.apply("")
	if len(pl.Imports) != 1 || pl.Imports[0].TxID != y.ID() || len(pl.Changes) != 0 || len(pl.Waiting) != 1 || pl.Waiting[0].Record.TxID != a.ID() ||
		pl.Waiting[0].By != y.ID() || pl.Counter != 2 || pl.NewCounter != 2 || !pl.Agrees() || pl.Empty() || pl.Settled != 1 {
		t.Fatalf("yeri değişen son kaydın planı %+v", pl)
	}
	// Artık geçmiş zinciri açıklar: cüzdan imzalayabilir ve y yineleme denetimine girer. a "onaylandı"
	// kalır; isteğinin sonucu belirsizdir.
	if err := InStep(r.c, r.hist(), r.h.Address); err != nil {
		t.Fatalf("uzlaştırmadan sonra: %v", err)
	}
	if d, err := FindDuplicate(r.c, r.hist(), to, 4*core.Coin); err != nil || d == nil || d.Record.TxID != y.ID() {
		t.Fatalf("içe aktarılan ödeme yineleme sayılmadı: %+v, %v", d, err)
	}
	if _, err := ResolveRequest(r.c, r.hist(), "fatura-a"); !errors.Is(err, ErrRequestUnsure) || r.record(a).Outcome != OutcomeConfirmed {
		t.Fatalf("bekletilen isteğin sonucu: %v", err)
	}
	// Nonce'u tutan işlem bilinirken kayıt, havuzda bu adresten işlem beklese de yeniden açılmaz.
	r.s.set(func(s *stubNode) { s.poolOut = core.Coin })
	if reopened, err := watch(); reopened != nil || err != nil || exists(t, r.path) {
		t.Fatalf("nonce'unu bilinen işlemin tuttuğu kayıt yeniden açıldı: %v, %v", reopened != nil, err)
	}
	r.s.set(func(s *stubNode) { s.poolOut = 0 })

	// Sığ çatal geri döner: a yeniden zincirde (başka bir blokta), y zincirden düşmüş. Geçmiş zinciri
	// yine açıklar (a biliniyor); uzlaştırma a'nın yeni bloğunu yazar ve bu kez y'yi bekletir.
	r.s.set(func(s *stubNode) {
		s.history, s.nonce = nil, 1
		delete(s.mined, y.ID())
		delete(s.txs, y.ID())
		s.addOut(a, 12)
		s.tip = 13
	})
	if reopened, err := watch(); reopened != nil || err != nil {
		t.Fatalf("zincire dönen kayıt yeniden açıldı: %v, %v", reopened != nil, err)
	}
	if err := InStep(r.c, r.hist(), r.h.Address); err != nil {
		t.Fatalf("çatal geri döndükten sonra: %v", err)
	}
	pl = r.apply("")
	if len(pl.Imports) != 0 || len(pl.Changes) != 1 || pl.Changes[0].Old.TxID != a.ID() || pl.Changes[0].New.Outcome != OutcomeConfirmed ||
		pl.Changes[0].New.Height != 12 || len(pl.Waiting) != 1 || pl.Waiting[0].Record.TxID != y.ID() || pl.Waiting[0].By != a.ID() || pl.Settled != 1 {
		t.Fatalf("zincire dönen kaydın planı %+v", pl)
	}
	if rep, err := ResolveRequest(r.c, r.hist(), "fatura-a"); err != nil || rep.State != RequestPaid || rep.Height != 12 {
		t.Fatalf("zincire dönen isteğin sonucu %+v, %v", rep, err)
	}
	// y artık zincire giremeyecekken "çakıştı" olur; a kesinleşir.
	r.s.set(func(s *stubNode) { s.tip = 600 + ExpiryDepth + 1 })
	pl = r.apply("")
	if len(pl.Changes) != 1 || pl.Changes[0].Old.TxID != y.ID() || pl.Changes[0].New.Outcome != OutcomeConflicted ||
		pl.Changes[0].New.ConflictWith != a.ID() || len(pl.Waiting) != 0 || !pl.Agrees() || pl.Settled != 2 {
		t.Fatalf("süresi dolan içe aktarılmış işlemin planı %+v", pl)
	}
	hist = r.hist()
	if rec := r.record(a); rec.Outcome != OutcomeConfirmed || rec.Height != 12 || hist.NextNonce() != 2 || hist.Settled() != 2 || hist.Len() != 4 {
		t.Fatalf("son durumda kayıt %+v, sayaç %d, kesinleşme sınırı %d, %d kayıt", rec, hist.NextNonce(), hist.Settled(), hist.Len())
	}
	if d, err := FindDuplicate(r.c, hist, to, 4*core.Coin); d != nil || err != nil {
		t.Fatalf("yapılmadığı yazılan içe aktarılmış ödeme yineleme sayıldı: %+v, %v", d, err)
	}
}

// Kesinleşmiş (yeniden sorulmayan) eski bir isteğin işlemi zincirde yerini başka bir işleme
// bırakmışsa (ExpiryDepth'ten derin bir reorg) istek kimliğiyle yapılan uzlaştırma o kaydın nonce'unu
// da tarar.
func TestReconcileRequest(t *testing.T) {
	r := newReconciler(t)
	to := testKey(t, "regtest").AccountID()
	a, b, c := r.pay(to, core.Coin, 1, 500), r.pay(to, 2*core.Coin, 2, 900), r.pay(to, 3*core.Coin, 3, 900)
	r.settle("fatura-a", a, PendingConfirmed, 10, 10)
	r.settle("", b, PendingConfirmed, 11, 11)
	r.settle("", c, PendingConfirmed, 12, 12)
	r.s.set(func(s *stubNode) {
		s.addOut(a, 10)
		s.addOut(b, 11)
		s.addOut(c, 12)
		s.tip = 600
	})
	// Üç ödeme de zincirde ExpiryDepth'ten fazla onayla görülür: kesinleşme sınırı sayaca varır.
	if pl := r.apply(""); !pl.Empty() || !pl.Agrees() || pl.Settled != 4 || r.hist().Settled() != 4 {
		t.Fatalf("kesinleşen ödemelerin planı %+v", pl)
	}
	// Derin bir reorg a'nın yerine başka bir işlem (x) koyuyor.
	x := r.pay(to, core.Coin, 1, 600)
	r.s.set(func(s *stubNode) {
		s.history, s.nonce = nil, 1
		delete(s.mined, a.ID())
		delete(s.txs, a.ID())
		s.addOut(x, 10)
		s.addOut(b, 11)
		s.addOut(c, 12)
	})
	if _, err := ResolveRequest(r.c, r.hist(), "fatura-a"); !errors.Is(err, ErrRequestUnsure) {
		t.Fatalf("zincirde olmayan onaylı isteğin sonucu: %v", err)
	}
	// Kimliksiz uzlaştırma kesinleşmiş kayıtları yeniden doğrulamaz: düğümün zincirini okumaz.
	var pages int
	r.s.set(func(s *stubNode) { pages = s.pages })
	if pl, err := r.plan(""); err != nil || !pl.Empty() || !pl.Agrees() || pl.Settled != 4 {
		t.Fatalf("kimliksiz plan %+v, %v", pl, err)
	}
	r.s.set(func(s *stubNode) { pages = s.pages - pages })
	if pages != 0 {
		t.Fatalf("kesinleşmiş kayıtlar için adres geçmişinden %d sayfa okundu", pages)
	}
	// Bilinmeyen kimlik taranacak bir şey eklemez.
	if pl, err := r.plan("bilinmeyen"); err != nil || !pl.Empty() {
		t.Fatalf("bilinmeyen kimliğin planı %+v, %v", pl, err)
	}
	pl := r.apply("fatura-a")
	if len(pl.Imports) != 1 || pl.Imports[0].TxID != x.ID() || len(pl.Changes) != 1 || pl.Changes[0].Old.TxID != a.ID() ||
		pl.Changes[0].New.Outcome != OutcomeConflicted || pl.Changes[0].New.ConflictWith != x.ID() || pl.NewCounter != 4 || !pl.Agrees() {
		t.Fatalf("istek kimliğiyle plan %+v", pl)
	}
	// Nonce'u aynı alıcıya aynı tutarı ödeyen işlem harcamış.
	if rep, err := ResolveRequest(r.c, r.hist(), "fatura-a"); err != nil || rep.State != RequestPaidElsewhere || rep.Paid.TxID != x.ID() {
		t.Fatalf("uzlaştırmadan sonra isteğin sonucu %+v, %v", rep, err)
	}
	if rec := r.record(b); rec.Outcome != OutcomeConfirmed || rec.Height != 11 || r.hist().Len() != 5 || r.hist().Settled() != 4 {
		t.Fatalf("değişmemesi gereken kayıt %+v (%d kayıt, kesinleşme sınırı %d)", rec, r.hist().Len(), r.hist().Settled())
	}
}

// Uzlaştırma kesinleşme sınırını okuduğu zincire göre yazar. Sınır, planın dokunduğu en küçük nonce'a
// iner (bloğu değişen ya da yerine başka işlem aktarılan nonce kesinleşmiş sayılmaz) ve oradan
// yalnızca ExpiryDepth'ten fazla onay taşıyan işlemler boyunca yeniden ilerler.
func TestReconcileSettled(t *testing.T) {
	r := newReconciler(t)
	to := testKey(t, "regtest").AccountID()
	a, b := r.pay(to, core.Coin, 1, 500), r.pay(to, 2*core.Coin, 2, 500)
	r.settle("fatura-a", a, PendingConfirmed, 10, 10)
	r.settle("", b, PendingConfirmed, 11, 11)
	// chain düğümün zincirini baştan kurar: bu hesaptan giden işlemler, verilen yüksekliklerde.
	chain := func(tip int64, txs []core.Transaction, heights ...int64) {
		r.s.set(func(s *stubNode) {
			s.history, s.nonce = nil, 1
			clear(s.mined)
			for i, tx := range txs {
				s.addOut(tx, heights[i])
			}
			s.tip = tip
		})
	}
	settled := func(when string, pl *ReconcilePlan, want uint64) {
		t.Helper()
		if got := r.hist().Settled(); pl.Settled != want || got != want {
			t.Fatalf("%s: planın sınırı %d, geçmişin sınırı %d; %d bekleniyordu (%+v)", when, pl.Settled, got, want, pl)
		}
	}

	// İkisi de ExpiryDepth'ten fazla onaylı ve değiştirilecek bir şey yok: sınır sayaca varır.
	chain(11+ExpiryDepth, []core.Transaction{a, b}, 10, 11)
	pl := r.apply("")
	if !pl.Empty() || !pl.Agrees() {
		t.Fatalf("uyumlu geçmişin planı %+v", pl)
	}
	settled("derin kayıtlar", pl, 3)

	// Derin bir reorg iki işlemi de başka bloklara taşımış ve düğüm onları az onayla gösteriyor. İstek
	// kimliğiyle uzlaştırma o nonce'ları yeniden okur: bloğu değişen kayıt kesinleşmiş sayılmaz.
	chain(52, []core.Transaction{a, b}, 50, 51)
	pl = r.apply("fatura-a")
	if len(pl.Imports) != 0 || len(pl.Changes) != 2 || pl.Changes[0].New.Height != 50 || pl.Changes[1].New.Height != 51 || !pl.Agrees() {
		t.Fatalf("bloğu değişen kayıtların planı %+v", pl)
	}
	settled("bloğu değişen kayıtlar", pl, 1)

	// Zincir uzadıkça sınır yeniden ilerler; onayı tam ExpiryDepth olan işlemde durur.
	chain(50+ExpiryDepth, []core.Transaction{a, b}, 50, 51)
	pl = r.apply("")
	if !pl.Empty() || !pl.Agrees() {
		t.Fatalf("derinleşen kayıtların planı %+v", pl)
	}
	settled("derinleşen kayıtlar", pl, 2)

	// Derin bir reorg a'nın yerine cüzdanın başka bir kopyasının ödemesini (y) koymuş; y az onaylı.
	// Yerine başka işlem aktarılan nonce kesinleşmiş sayılmaz.
	y := r.pay(to, 4*core.Coin, 1, 600)
	chain(72, []core.Transaction{y, b}, 70, 71)
	pl = r.apply("fatura-a")
	if len(pl.Imports) != 1 || pl.Imports[0].TxID != y.ID() || len(pl.Waiting) != 1 || pl.Waiting[0].Record.TxID != a.ID() ||
		len(pl.Changes) != 1 || pl.Changes[0].Old.TxID != b.ID() || !pl.Agrees() {
		t.Fatalf("yerine başka işlem aktarılan kaydın planı %+v", pl)
	}
	settled("yerine başka işlem aktarılan kayıt", pl, 1)
	// Geçmiş zinciri açıklar (1. nonce'u tutan işlem artık biliniyor) ve iki nonce da imzadan önce sorulur.
	if err := CheckRecent(r.c, r.hist()); err != nil {
		t.Fatalf("uzlaştırmadan sonra: %v", err)
	}

	// Zincir uzar: y ve b kesinleşir, sınır sayaca varır. Yeri alınan a, süresi dolmadığı için bekletilir.
	chain(71+ExpiryDepth, []core.Transaction{y, b}, 70, 71)
	pl = r.apply("")
	if !pl.Empty() || len(pl.Waiting) != 1 || pl.Waiting[0].Record.TxID != a.ID() {
		t.Fatalf("bekletilen kaydın planı %+v", pl)
	}
	settled("kesinleşen yeni işlemler", pl, 3)
	// a'nın süresi dolunca kaydı "çakıştı" olur. 1. nonce sınırın altındadır, ama iki onaylı kaydı
	// olduğu için yeniden okunur; okunmasaydı bekletilen kayıt hiç kapanmazdı.
	chain(500+ExpiryDepth+1, []core.Transaction{y, b}, 70, 71)
	pl = r.apply("")
	if len(pl.Imports) != 0 || len(pl.Changes) != 1 || pl.Changes[0].Old.TxID != a.ID() || pl.Changes[0].New.Outcome != OutcomeConflicted ||
		pl.Changes[0].New.ConflictWith != y.ID() || len(pl.Waiting) != 0 || !pl.Agrees() {
		t.Fatalf("süresi dolan bekletilen kaydın planı %+v", pl)
	}
	settled("süresi dolan bekletilen kayıt", pl, 3)
	if pl, err := r.plan(""); err != nil || !pl.Empty() || !pl.Agrees() {
		t.Fatalf("çakıştı yazıldıktan sonra plan %+v, %v", pl, err)
	}
}

// Yarıda kalan uzlaştırma (düğümün gösterdiği işlem okunamıyor) kesinleşme sınırını okunamayan
// işlemin nonce'undan öteye taşımaz: o nonce'u harcayan işlem geçmişe girmemiştir, üstündeki kayıtlar
// ne kadar derinde olursa olsun imzadan önce sorulmaya devam eder.
func TestReconcileStoppedSettled(t *testing.T) {
	r := newReconciler(t)
	to := testKey(t, "regtest").AccountID()
	a, b, c := r.pay(to, core.Coin, 1, 500), r.pay(to, 2*core.Coin, 2, 500), r.pay(to, 3*core.Coin, 3, 500)
	r.settle("", a, PendingConfirmed, 10, 10)
	r.settle("", b, PendingConfirmed, 11, 11)
	r.settle("", c, PendingConfirmed, 14, 14)
	// Zincirde a başka bir blokta (12), b'nin yerinde cüzdanın bilmediği x var; düğüm x sorulunca başka
	// bir işlem gösteriyor. Hepsi ExpiryDepth'ten fazla onaylı.
	x := r.pay(to, 4*core.Coin, 2, 500)
	r.s.set(func(s *stubNode) {
		s.addOut(a, 12)
		s.addOut(x, 13)
		s.addOut(c, 14)
		s.tip = 14 + ExpiryDepth + 10
		s.txs[x.ID()] = c
	})
	pl := r.apply("")
	if len(pl.Imports) != 0 || len(pl.Changes) != 1 || pl.Changes[0].Old.TxID != a.ID() || pl.Changes[0].New.Height != 12 || pl.Remaining != 1 ||
		!errors.Is(pl.Stopped, ErrNodeResponse) || pl.NewCounter != 4 || pl.Settled != 2 {
		t.Fatalf("okunamayan işlemde duran plan %+v", pl)
	}
	hist := r.hist()
	if hist.Settled() != 2 || hist.NextNonce() != 4 {
		t.Fatalf("kesinleşme sınırı %d, sayaç %d; 2 ve 4 bekleniyordu", hist.Settled(), hist.NextNonce())
	}
	if err := CheckRecent(r.c, hist); !errors.Is(err, ErrHistoryStale) {
		t.Fatalf("yeri alınan 2. nonce imzadan önce görülmedi: %v", err)
	}
}

// Aynı uzlaştırmada hem "yapılmadı" yazan kimlikli bir ödemenin onaylandığı öğrenilir hem de aynı
// alıcıya aynı tutarda kimliksiz bir ödeme içe aktarılırsa en yeni ödeme içe aktarılandır: kimlikli
// ödeme onu yineleme denetiminden gizlemez.
func TestReconcileLearnedTogether(t *testing.T) {
	r := newReconciler(t)
	to := testKey(t, "regtest").AccountID()
	a, b := r.pay(to, core.Coin, 1, 40), r.pay(to, core.Coin, 2, 500)
	r.settle("fatura-a", a, PendingExpired, 0, 40+ExpiryDepth+1)
	r.s.set(func(s *stubNode) {
		s.addOut(a, 30)
		s.addOut(b, 31)
		s.tip = 60
	})
	pl := r.apply("")
	if len(pl.Imports) != 1 || pl.Imports[0].TxID != b.ID() || len(pl.Changes) != 1 || pl.Changes[0].Old.TxID != a.ID() ||
		pl.Changes[0].New.Outcome != OutcomeConfirmed || pl.NewCounter != 3 || !pl.Agrees() {
		t.Fatalf("plan %+v", pl)
	}
	d, err := FindDuplicate(r.c, r.hist(), to, core.Coin)
	if err != nil || d == nil || d.Record.TxID != b.ID() || d.Record.RequestID != "" {
		t.Fatalf("en yeni ödeme içe aktarılan değil: %+v, %v", d, err)
	}
}

// Bir uzlaştırmada sınırlı sayıda işlem okunur; kalanı için komut yeniden verilir.
func TestReconcileBatch(t *testing.T) {
	r := newReconciler(t)
	to := testKey(t, "regtest").AccountID()
	total := reconcileBatch + 10
	r.s.set(func(s *stubNode) {
		for n := 1; n <= total; n++ {
			s.addOut(r.pay(to, int64(n), uint64(n), 5000), int64(n))
		}
	})
	pl := r.apply("")
	if len(pl.Imports) != reconcileBatch || pl.Remaining != 10 || pl.Stopped != nil || pl.NewCounter != reconcileBatch+1 || pl.Agrees() {
		t.Fatalf("ilk plan: %d içe aktarım, %d kalan, sayaç %d", len(pl.Imports), pl.Remaining, pl.NewCounter)
	}
	if n, err := r.hist().SigningNonce(); err != nil || n != reconcileBatch+1 {
		t.Fatalf("ilk uzlaştırmadan sonra imza nonce'u %d, %v", n, err)
	}
	pl = r.apply("")
	if len(pl.Imports) != 10 || pl.Remaining != 0 || !pl.Agrees() || pl.Imports[0].Nonce != reconcileBatch+1 {
		t.Fatalf("ikinci plan: %d içe aktarım, %d kalan", len(pl.Imports), pl.Remaining)
	}
	if hist := r.hist(); hist.Len() != total || hist.NextNonce() != uint64(total)+1 {
		t.Fatalf("son durumda %d kayıt, sayaç %d", hist.Len(), hist.NextNonce())
	}
}

// planReconcile'ın düğümün tutarsız yanıtlarına karşı son denetimleri (gatherChain'in okuduğu
// durumdan bağımsız).
func TestPlanReconcileChecks(t *testing.T) {
	r := newReconciler(t)
	to := testKey(t, "regtest").AccountID()
	a := r.pay(to, core.Coin, 1, 500)
	r.settle("", a, PendingConfirmed, 10, 10)
	hist := r.hist()
	before := r.raw()

	// Bilinen işlem adres geçmişinde başka bir sırada.
	v := &chainView{Tip: 20, Next: 3, Outs: []chainOut{{Nonce: 2, TxID: a.ID(), Height: 10}}}
	if _, err := planReconcile(hist, v, nil, testNow); !errors.Is(err, ErrNodeResponse) {
		t.Fatalf("başka sıradaki bilinen işlem: %v", err)
	}
	// Bilinen işlem başka bir blokta: yeni yüksekliği yazılır.
	v = &chainView{Tip: 20, Next: 2, Outs: []chainOut{{Nonce: 1, TxID: a.ID(), Height: 11}}}
	pl, err := planReconcile(hist, v, nil, testNow)
	if err != nil || len(pl.Changes) != 1 || pl.Changes[0].New.Height != 11 || pl.Changes[0].New.Outcome != OutcomeConfirmed ||
		pl.Changes[0].New.Source != SourceReconcile || pl.NewCounter != 2 {
		t.Fatalf("yeri değişen bilinen işlem: %+v, %v", pl, err)
	}
	// Açık kaydın işlemi zincirde yok denmişken adres geçmişinde sayılıyor.
	open := r.pay(to, core.Coin, 2, 30)
	moved := &Pending{TxID: open.ID(), Created: testNow, Tx: open}
	v = &chainView{Tip: 40, Next: 3, Outs: []chainOut{{Nonce: 2, TxID: open.ID(), Height: 12}}}
	if _, err := planReconcile(hist, v, moved, testNow); !errors.Is(err, ErrNodeResponse) {
		t.Fatalf("adres geçmişinde sayılan açık işlem: %v", err)
	}
	// Açık kaydın süresi, okuma boyunca görülen en küçük uca göre dolmamış.
	v = &chainView{Tip: 30 + ExpiryDepth, Next: 3}
	if _, err := planReconcile(hist, v, moved, testNow); !errors.Is(err, ErrChainMoved) {
		t.Fatalf("süresi dolmamış açık kayıt: %v", err)
	}
	if !bytes.Equal(r.raw(), before) {
		t.Fatal("plan hesaplamak geçmişi değiştirdi")
	}
}
