package wallet

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"quantum-bitcoin/core"
)

// Cüzdan yalnızca kendi sayacıyla imzalar: düğümün bildirdiği sıradaki nonce sayaca eşit değilse
// özet kurulmaz (zincirin gerisinde kalmış düğümün eski nonce'u, başka bir kopyanın ödemeleri).
func TestPrepareNonce(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	s := newStubNode()
	c := serve(t, s)
	req := SendRequest{Receiver: testKey(t, "regtest").AccountID(), Amount: core.Coin, Fee: FeeAuto, ID: "fatura-1"}

	s.set(func(s *stubNode) { s.nonce = 4 })
	for _, counter := range []uint64{1, 3, 5, 1 << 40} {
		if q, err := Prepare(c, h, p, req, counter, testNow); !errors.Is(err, ErrNonceMismatch) || q != nil {
			t.Errorf("sayaç %d, düğüm 4: %v", counter, err)
		}
	}
	q, err := Prepare(c, h, p, req, 4, testNow)
	if err != nil || q.Tx.Nonce != 4 || q.RequestID != "fatura-1" {
		t.Fatalf("sayaç düğümü tutarken: %v", err)
	}
	// Havuzda bu adresten işlem bekliyorsa önce o söylenir: sıradaki nonce havuzdakileri de sayar.
	s.set(func(s *stubNode) { s.poolOut = core.Coin })
	if _, err := Prepare(c, h, p, req, 1, testNow); !errors.Is(err, ErrPoolBusy) {
		t.Fatalf("havuz doluyken: %v", err)
	}
	// Yazımı bozuk istek kimliği düğüme sorulmadan reddedilir.
	req.ID = "iki sözcük"
	if _, err := Prepare(downClient(t), h, p, req, 4, testNow); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("bozuk istek kimliği: %v", err)
	}
}

// İmzadan hemen önce düğüme yeniden sorulur: özet gösterildikten sonra durum, özetteki işlem
// geçmeyecek biçimde değiştiyse hiçbir şey imzalanmaz, kayıt yazılmaz ve düğüme işlem gitmez.
func TestSendRecheck(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	req := SendRequest{Receiver: testKey(t, "regtest").AccountID(), Amount: core.Coin, Fee: FeeAuto, Lifetime: MinTxLifetime(), ID: "fatura-1"}
	// quoted iki ödemesi onaylanmış bir cüzdanın (sayaç 3) düğümünü, o düğümde hazırlanmış özeti, kayıt
	// yolunu ve cüzdanın onaylandığını bildiği iki ödemenin kimliklerini verir. Düğümün sıradaki
	// nonce'u 3'tür ve iki ödeme de zincirindedir.
	quoted := func() (*stubNode, *Client, *Quote, string, []string) {
		t.Helper()
		s := newStubNode()
		c := serve(t, s)
		path := newPendingPath(t)
		var paid []string
		for n := uint64(1); n <= 2; n++ {
			tx := payment(t, k, req.Receiver, 2*core.Coin, n, 500)
			settle(t, path, h, "", tx, PendingConfirmed, int64(n), 2)
			s.set(func(s *stubNode) { s.mined[tx.ID()] = int64(n) })
			paid = append(paid, tx.ID())
		}
		s.set(func(s *stubNode) { s.tip, s.nonce = 2, 3 })
		q, err := prepareSynced(c, h, p, req, testNow)
		if err != nil {
			t.Fatal(err)
		}
		return s, c, q, path, paid
	}

	for name, tc := range map[string]struct {
		change func(s *stubNode, paid []string)
		want   error
	}{
		"başka bir kopya ödeme yaptı": {func(s *stubNode, _ []string) { s.nonce = 4 }, ErrNonceMismatch},
		"düğüm geriye düştü":          {func(s *stubNode, _ []string) { s.nonce = 2 }, ErrNonceMismatch},
		"havuza işlem girdi":          {func(s *stubNode, _ []string) { s.poolOut = 1 }, ErrPoolBusy},
		"süre kısaldı":                {func(s *stubNode, _ []string) { s.tip += lifetimeSlack + 1 }, ErrQuoteStale},
		"en az ücret arttı":           {func(s *stubNode, _ []string) { s.minFee = 2 * core.MempoolMinFee }, ErrQuoteStale},
		"bakiye azaldı":               {func(s *stubNode, _ []string) { s.spendable = core.Coin }, ErrInsufficient},
		// Nonce sayısı tutuyor, ama cüzdanın onaylandığını bildiği bir ödeme artık zincirde değil: sığ
		// bir reorg yerine bu dosyanın bilmediği bir işlem (cüzdanın başka bir kopyasının ödemesi) koymuş.
		"son ödemenin yerini başka işlem aldı":    {func(s *stubNode, paid []string) { delete(s.mined, paid[1]) }, ErrHistoryStale},
		"önceki ödemenin yerini başka işlem aldı": {func(s *stubNode, paid []string) { delete(s.mined, paid[0]) }, ErrHistoryStale},
		// Ödemeyi süresinden sonraki bir blokta gösteren düğümün yanıtı kabul edilmez.
		"ödeme süresinden sonraki blokta": {func(s *stubNode, paid []string) { s.mined[paid[1]] = 501 }, ErrNodeResponse},
	} {
		s, c, q, path, paid := quoted()
		s.set(func(s *stubNode) { tc.change(s, paid) })
		if res, err := Send(c, k, p, q, ownHistory(t, path, k), path, testNow); !errors.Is(err, tc.want) || res != nil {
			t.Errorf("%s: %v", name, err)
		}
		if exists(t, path) || s.sent() != 0 {
			t.Errorf("%s: kayıt yazıldı (%v) ya da düğüme %d işlem gitti", name, exists(t, path), s.sent())
		}
	}

	// Düğüm ödemelerin yerini söyleyemiyorsa ya da düğüme ulaşılamıyorsa da imzalanmaz.
	s, c, q, path, _ := quoted()
	s.set(func(s *stubNode) { s.txStatus = http.StatusBadGateway })
	if _, err := Send(c, k, p, q, ownHistory(t, path, k), path, testNow); err == nil || exists(t, path) || s.sent() != 0 {
		t.Fatalf("işlem sorgusunu yanıtlayamayan düğümle imza: %v", err)
	}
	s.set(func(s *stubNode) { s.txStatus = 0 })
	if _, err := Send(downClient(t), k, p, q, ownHistory(t, path, k), path, testNow); err == nil || exists(t, path) {
		t.Fatalf("ulaşılamayan düğümle imza: %v", err)
	}
	// Özet cüzdanın sayacıyla hazırlanmış olmalıdır: başka bir geçmişle (sayacı başka) ya da geçmişinde
	// sayacın üstünde onaylı kayıt duran bir dosyayla imzalanmaz. Düğüme sorulmadan reddedilir.
	if _, err := Send(downClient(t), k, p, q, ownHistory(t, newPendingPath(t), k), path, testNow); !errors.Is(err, ErrQuoteStale) || exists(t, path) {
		t.Fatalf("başka sayaçlı geçmişle imza: %v", err)
	}
	ahead := newPendingPath(t)
	settle(t, ahead, h, "", payment(t, k, req.Receiver, 2*core.Coin, 5, 500), PendingConfirmed, 4, 4)
	if _, err := Send(downClient(t), k, p, q, ownHistory(t, ahead, k), path, testNow); !errors.Is(err, ErrUnreconciled) || exists(t, path) {
		t.Fatalf("uzlaştırılmamış geçmişle imza: %v", err)
	}
	// Kayıt varken düğüme sorulmadan reddedilir.
	writeRecord(t, path, "", payment(t, k, req.Receiver, core.Coin, 3, 500))
	if _, err := Send(downClient(t), k, p, q, ownHistory(t, path, k), path, testNow); !errors.Is(err, ErrPendingExists) {
		t.Fatalf("kayıt varken: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// Durum değişmediyse özetteki işlem imzalanır; kayıt isteğin kimliğini taşır.
	res, err := Send(c, k, p, q, ownHistory(t, path, k), path, testNow)
	if err != nil || res.SubmitErr != nil || res.Tx.Nonce != 3 {
		t.Fatalf("değişmeyen durumda gönderim: %v", err)
	}
	if pend, err := LoadPending(path, h, p); err != nil || pend == nil || pend.TxID != res.TxID || pend.RequestID != "fatura-1" {
		t.Fatalf("gönderimin kaydı: %v", err)
	}
}

// Kapatılmış son kayıt düğümün söylediğiyle çelişirse kayıt aynı işlemle yeniden açılır: onaylandı
// denen işlem zincirden düşmüş ya da süresi doldu denen işlem sonradan onaylanmış olabilir.
func TestWatchLast(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	s := newStubNode()
	c := serve(t, s)
	path := newPendingPath(t)
	watch := func() (*Closed, error) {
		t.Helper()
		return WatchLast(c, loadHistory(t, path, h, p), path, h, p)
	}

	// Kapatılmış kayıt yoksa düğüme sorulmaz.
	if last, err := WatchLast(downClient(t), loadHistory(t, path, h, p), path, h, p); last != nil || err != nil {
		t.Fatalf("boş geçmiş: %v, %v", last != nil, err)
	}

	tx := payment(t, k, testKey(t, "regtest").AccountID(), core.Coin, 1, 500)
	settle(t, path, h, "fatura-1", tx, PendingConfirmed, 10, 12)

	// Düğüm işlemi zincirde gösteriyor: kayıt açılmaz.
	s.set(func(s *stubNode) { s.tip, s.nonce, s.mined[tx.ID()] = 12, 2, 10 })
	if last, err := watch(); last != nil || err != nil || exists(t, path) {
		t.Fatalf("zincirdeki işlem: %v, %v", last != nil, err)
	}
	// Düğüm yanıt veremiyorsa hiçbir şey açılmaz.
	s.set(func(s *stubNode) { s.txStatus = http.StatusInternalServerError })
	if last, err := watch(); last != nil || err == nil || exists(t, path) {
		t.Fatalf("yanıt veremeyen düğüm: %v, %v", last != nil, err)
	}
	s.set(func(s *stubNode) { s.txStatus = 0 })
	if last, err := WatchLast(downClient(t), loadHistory(t, path, h, p), path, h, p); last != nil || err == nil || exists(t, path) {
		t.Fatalf("ulaşılamayan düğüm: %v, %v", last != nil, err)
	}

	// Düğüm işlemi göstermiyor ve ucu işlemin bloğunun altında: düğüm zincirin gerisinde, kayıt açılmaz.
	s.set(func(s *stubNode) {
		delete(s.mined, tx.ID())
		s.tip, s.nonce = 9, 1
	})
	if last, err := watch(); last != nil || !errors.Is(err, ErrNodeBehind) || exists(t, path) {
		t.Fatalf("gerideki düğüm: %v, %v", last != nil, err)
	}
	// Uç işlemin bloğuna varmış, işlem yine yok, ama düğüm nonce'unu harcanmış sayıyor ve havuzunda bu
	// adresten işlem yok: nonce'u zincirde başka bir işlem tutuyor. Kayıt açılmaz (işlem artık
	// gönderilemez); farkı CheckRecent görür ve cüzdan imzalamaz.
	s.set(func(s *stubNode) { s.tip, s.nonce = 10, 2 })
	if last, err := watch(); last != nil || err != nil || exists(t, path) {
		t.Fatalf("nonce'u zincirde tutulan işlem: %v, %v", last != nil, err)
	}
	if err := CheckRecent(c, loadHistory(t, path, h, p)); !errors.Is(err, ErrHistoryStale) || !strings.Contains(err.Error(), tx.ID()) {
		t.Fatalf("nonce'u zincirde tutulan işlem görülmedi: %v", err)
	}
	// Havuzda bu adresten işlem bekliyor, ama düğümün sıradaki nonce'u kaydın nonce'unun bir
	// fazlasından da ötede: nonce'u zincirde bilinmeyen bir işlem tutuyor olabilir (cüzdanın başka bir
	// kopyasının ödemesi; ardından gönderdiği havuzda). Kayıt yine açılmaz: süresi dolana kadar cüzdanı
	// kilitlerdi.
	s.set(func(s *stubNode) { s.poolOut, s.nonce = core.Coin, 3 })
	if last, err := watch(); last != nil || err != nil || exists(t, path) {
		t.Fatalf("nonce'u zincirde tutulan işlem, havuz doluyken: %v, %v", last != nil, err)
	}
	// Sıradaki nonce kaydın nonce'unun tam bir fazlasıysa o nonce'u havuzdaki işlem tutuyordur; işlemin
	// kendisi havuza dönmüş olabilir: kayıt açılır ve işlem izlenir.
	s.set(func(s *stubNode) { s.nonce = 2 })
	if last, err := watch(); err != nil || last == nil || last.Record.TxID != tx.ID() || !exists(t, path) {
		t.Fatalf("havuza dönmüş olabilecek işlem: %+v, %v", last, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// Düğüm nonce'u boşta gösteriyor: işlem zincirden düşmüş ve havuza dönmemiş. Kayıt aynı işlemle
	// yeniden açılır.
	s.set(func(s *stubNode) { s.poolOut, s.nonce = 0, 1 })
	last, err := watch()
	if err != nil || last == nil || last.Record.TxID != tx.ID() || last.Record.Outcome != OutcomeConfirmed {
		t.Fatalf("zincirden düşen işlem: %+v, %v", last, err)
	}
	pend, err := LoadPending(path, h, p)
	if err != nil || pend == nil || pend.TxID != tx.ID() || pend.RequestID != "fatura-1" || !pend.Created.Equal(testNow) || !reflect.DeepEqual(pend.Tx, tx) {
		t.Fatalf("yeniden açılan kayıt: %+v, %v", pend, err)
	}
	// Yeniden açmak geçmişi değiştirmez: yeni sonuç kayıt yeniden kapatılırken yazılır.
	hist := loadHistory(t, path, h, p)
	if rec, _ := hist.Record(tx.ID()); rec.Outcome != OutcomeConfirmed || hist.NextNonce() != 2 || hist.Len() != 1 {
		t.Fatalf("yeniden açmak geçmişi değiştirdi: %+v, sayaç %d", rec, hist.NextNonce())
	}
	// Kayıt dururken var olan kayda dokunulmaz.
	if _, err := watch(); !errors.Is(err, ErrPendingExists) {
		t.Fatalf("kayıt dururken: %v", err)
	}

	// Açılan kayıt açık işlemdir: aynı işlem düğüme yeniden gönderilir.
	r, err := ResolvePending(c, path, hist, h, p, true)
	if err != nil || r.State != PendingOpen || !r.Resubmitted || r.SubmitErr != nil || s.sent() != 1 {
		t.Fatalf("yeniden açılan kaydın durumu: %+v, %v", r, err)
	}
	// Süresi dolunca kapanır: nonce'u harcanmamıştır, sayaç ona geri döner.
	s.set(func(s *stubNode) { s.tip = 500 + ExpiryDepth + 1 })
	r, err = ResolvePending(c, path, hist, h, p, true)
	if err != nil || r.State != PendingExpired {
		t.Fatalf("süre dolumu: %+v, %v", r, err)
	}
	if err := closePending(t, path, h, p, r); err != nil {
		t.Fatal(err)
	}
	hist = loadHistory(t, path, h, p)
	if rec, _ := hist.Record(tx.ID()); rec.Outcome != OutcomeExpired || hist.NextNonce() != 1 || hist.Len() != 2 {
		t.Fatalf("zincirden düşüp süresi dolan işlem: %+v, sayaç %d", rec, hist.NextNonce())
	}

	// "Süresi doldu" yazan işlem düğümde de yoksa kayıt açılmaz.
	if last, err := watch(); last != nil || err != nil || exists(t, path) {
		t.Fatalf("süresi dolmuş, zincirde olmayan işlem: %v, %v", last != nil, err)
	}
	// Sonradan zincirde görülürse kayıt yeniden açılır ve onaylandı diye kapanır: sayaç ilerler.
	s.set(func(s *stubNode) { s.mined[tx.ID()], s.nonce = 498, 2 })
	last, err = watch()
	if err != nil || last == nil || last.Record.Outcome != OutcomeExpired || !exists(t, path) {
		t.Fatalf("sonradan onaylanan işlem: %+v, %v", last, err)
	}
	r, err = ResolvePending(c, path, loadHistory(t, path, h, p), h, p, true)
	if err != nil || r.State != PendingConfirmed || r.Height != 498 {
		t.Fatalf("sonradan onaylanan işlemin durumu: %+v, %v", r, err)
	}
	if err := closePending(t, path, h, p, r); err != nil {
		t.Fatal(err)
	}
	hist = loadHistory(t, path, h, p)
	if rec, _ := hist.Record(tx.ID()); rec.Outcome != OutcomeConfirmed || rec.Height != 498 || hist.NextNonce() != 2 || hist.Len() != 3 {
		t.Fatalf("sonradan onaylanan işlemin kaydı: %+v, sayaç %d", rec, hist.NextNonce())
	}
	if last, err := watch(); last != nil || err != nil || exists(t, path) {
		t.Fatalf("düğümle uyumlu kayıt: %v, %v", last != nil, err)
	}

	// Son kapatılan kayıt "yapılmadı" yazıyor ve düğümle uyumlu; ondan önceki onaylı ödeme ise zincirden
	// düşmüş ve nonce'u boşta: imzalı işlemi saklanan o kayıt yeniden açılır (son kayıt değil).
	next := payment(t, k, testKey(t, "regtest").AccountID(), core.Coin, 2, 900)
	settle(t, path, h, "", next, PendingExpired, 0, 907)
	s.set(func(s *stubNode) {
		delete(s.mined, tx.ID())
		s.tip, s.nonce = 907, 1
	})
	if hist := loadHistory(t, path, h, p); hist.Last().Record.TxID != next.ID() {
		t.Fatal("süresi dolan ödeme son kayıt değil")
	}
	last, err = watch()
	if err != nil || last == nil || last.Record.TxID != tx.ID() || last.Record.Outcome != OutcomeConfirmed {
		t.Fatalf("zincirden düşen önceki ödeme: %+v, %v", last, err)
	}
	// Süresi çoktan dolmuştur ve nonce'u boştadır: kayıt "süresi doldu" diye kapanır, sayaç ona döner.
	r, err = ResolvePending(c, path, loadHistory(t, path, h, p), h, p, true)
	if err != nil || r.State != PendingExpired || r.Pending.TxID != tx.ID() || r.Resubmitted {
		t.Fatalf("yeniden açılan önceki ödemenin durumu: %+v, %v", r, err)
	}
	if err := closePending(t, path, h, p, r); err != nil {
		t.Fatal(err)
	}
	if hist := loadHistory(t, path, h, p); hist.NextNonce() != 1 || hist.Settled() != 1 {
		t.Fatalf("sayaç %d, kesinleşme sınırı %d", hist.NextNonce(), hist.Settled())
	}
}

// Düğümün zincirinden düşmüş görünen, cüzdanın onaylandı bildiği işlemler düğüme nonce sırasıyla
// yeniden gönderilir; yapılmadığı yazılan ödemenin işlemi gönderilmez.
func TestResubmit(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	s := newStubNode()
	c := serve(t, s)
	path := newPendingPath(t)
	to := testKey(t, "regtest").AccountID()

	// Geçmiş: 1–3 onaylı; 4'ün ilk denemesi süresi dolmuş, ikincisi onaylı; 5 onaylı.
	txs := map[uint64]core.Transaction{}
	for n := uint64(1); n <= 3; n++ {
		txs[n] = payment(t, k, to, core.Coin, n, 500)
		settle(t, path, h, "", txs[n], PendingConfirmed, int64(n), 10)
	}
	expired := payment(t, k, to, core.Coin, 4, 500)
	settle(t, path, h, "", expired, PendingExpired, 0, 510)
	txs[4] = payment(t, k, to, core.Coin, 4, 900)
	settle(t, path, h, "", txs[4], PendingConfirmed, 520, 521)
	txs[5] = payment(t, k, to, core.Coin, 5, 900)
	settle(t, path, h, "", txs[5], PendingConfirmed, 522, 523)
	hist := loadHistory(t, path, h, p)

	// resubmit düğümün sıradaki nonce'u next, ucu tip iken upTo'ya kadar yeniden gönderir; gönderilen
	// işlemlerin nonce'larını döndürür ve düğüme gerçekten aynı işlemlerin gittiğini denetler.
	resubmit := func(next uint64, tip int64, upTo uint64) []Resubmission {
		t.Helper()
		before := s.sent()
		out := Resubmit(c, hist, p, Policy{NextNonce: next, TipHeight: tip}, upTo)
		var got []core.Transaction
		s.set(func(s *stubNode) { got = s.submitted[before:] })
		if len(got) != len(out) {
			t.Fatalf("%d yeniden gönderim bildirildi, düğüme %d işlem gitti", len(out), len(got))
		}
		for i, r := range out {
			if want := txs[r.Nonce]; r.TxID != want.ID() || got[i].ID() != want.ID() || r.Nonce != next+uint64(i) {
				t.Fatalf("%d. yeniden gönderim: nonce %d, işlem %s", i+1, r.Nonce, r.TxID)
			}
		}
		return out
	}

	if out := resubmit(2, 100, 6); len(out) != 4 || out[3].Err != nil {
		t.Fatalf("2–5: %d işlem gönderildi", len(out))
	}
	if out := resubmit(3, 100, 5); len(out) != 2 {
		t.Fatalf("3–4: %d işlem gönderildi", len(out))
	}
	// Düğüm geride değilse bir şey gönderilmez.
	if out := resubmit(6, 100, 6); len(out) != 0 {
		t.Fatalf("düğüm sayaçtayken %d işlem gönderildi", len(out))
	}
	if out := resubmit(9, 100, 6); len(out) != 0 {
		t.Fatalf("düğüm ilerideyken %d işlem gönderildi", len(out))
	}
	// Son kullanma yüksekliğine havuzun kabul marjından az kalmış işlem gönderilmez; ondan sonrakiler de
	// (o olmadan kabul edilmezler).
	if out := resubmit(2, 500-core.MempoolExpiryMargin, 6); len(out) != 4 {
		t.Fatalf("marjın sınırında %d işlem gönderildi", len(out))
	}
	if out := resubmit(2, 500-core.MempoolExpiryMargin+1, 6); len(out) != 0 {
		t.Fatalf("marjın içinde %d işlem gönderildi", len(out))
	}
	if out := resubmit(4, 500-core.MempoolExpiryMargin+1, 6); len(out) != 2 {
		t.Fatalf("süresi uzun işlemlerden %d tanesi gönderildi", len(out))
	}
	// İmzalı işlemi saklanmayan nonce'tan başlayan aralık gönderilemez.
	if out := resubmit(6, 100, 9); len(out) != 0 {
		t.Fatalf("bilinmeyen nonce'lardan %d işlem gönderildi", len(out))
	}
	// Düğüm reddederse dizi orada kesilir.
	s.set(func(s *stubNode) { s.submit = http.StatusServiceUnavailable })
	if out := resubmit(2, 100, 6); len(out) != 1 || !status(http.StatusServiceUnavailable)(out[0].Err) {
		t.Fatalf("reddedilen yeniden gönderim: %+v", out)
	}
	s.set(func(s *stubNode) { s.submit = 0 })

	// Açık kaydın önündeki işlemler: ResolvePending önce onları, sonra açık işlemi gönderir.
	open := payment(t, k, to, core.Coin, 6, 900)
	writeRecord(t, path, "", open)
	s.set(func(s *stubNode) { s.tip, s.nonce = 100, 2 })
	before := s.sent()
	r, err := ResolvePending(c, path, hist, h, p, true)
	if err != nil || r.State != PendingOpen || len(r.Earlier) != 4 || !r.Resubmitted || s.sent() != before+5 {
		t.Fatalf("açık kaydın önündeki işlemler: %+v, %v", r, err)
	}
	var sent []core.Transaction
	s.set(func(s *stubNode) { sent = s.submitted[before:] })
	if r.Earlier[0].Nonce != 2 || r.Earlier[3].Nonce != 5 || sent[0].ID() != r.Earlier[0].TxID || sent[3].ID() != r.Earlier[3].TxID ||
		sent[4].ID() != open.ID() {
		t.Fatal("işlemler nonce sırasıyla gönderilmedi")
	}
	// Yalnızca bakılırsa ya da geçmiş verilmezse öndekiler gönderilmez.
	if r, err := ResolvePending(c, path, hist, h, p, false); err != nil || len(r.Earlier) != 0 || r.Resubmitted || s.sent() != before+5 {
		t.Fatalf("bakış: %+v, %v", r, err)
	}
	if r, err := ResolvePending(c, path, nil, h, p, true); err != nil || len(r.Earlier) != 0 || s.sent() != before+6 {
		t.Fatalf("geçmişsiz: %+v, %v", r, err)
	}

	// Aynı nonce'ta iki onaylı kayıt varsa (zincirde yerini başka işlem almış, süresi dolmadığı için
	// bekletilen kayıt) hangisinin zincirde olduğu bilinmez: dizi orada kesilir.
	if err := hist.update(func(w *History) bool {
		w.add(Record{TxID: fmt.Sprintf("%064x", 7), Receiver: to, Amount: core.Coin, Fee: core.MempoolMinFee, Nonce: 3, ExpiryHeight: 500,
			Outcome: OutcomeConfirmed, Height: 3, TipHeight: 600, Closed: stamp(testNow), Source: SourceImport})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if out := resubmit(2, 100, 6); len(out) != 1 {
		t.Fatalf("iki onaylı kaydı olan nonce'un ötesine geçildi: %d işlem", len(out))
	}

	// Yapılmadığı yazılan işlem, nonce'unu sonradan başka bir işlem harcamış olsa da gönderilmez
	// (cüzdanın başka bir kopyasının ödemesi: uzlaştırmayla aktarılır, imzalı işlemi bu dosyada
	// saklanmaz). O nonce için saklanan tek imzalı işlem yapılmadı denen ödemeninkidir; onu geride
	// kalmış bir düğüme göndermek o ödemeyi yapardı.
	pend, err := LoadPending(path, h, p)
	if err != nil || pend == nil || pend.TxID != open.ID() {
		t.Fatalf("açık kayıt okunamadı: %v", err)
	}
	if err := hist.update(func(w *History) bool {
		w.closeOwn(pend, OutcomeExpired, 0, 910, testNow)
		w.add(Record{TxID: fmt.Sprintf("%064x", 8), Receiver: to, Amount: core.Coin, Fee: core.MempoolMinFee, Nonce: 6, ExpiryHeight: 950,
			Outcome: OutcomeConfirmed, Height: 905, TipHeight: 911, Closed: stamp(testNow), Source: SourceImport})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if rec, ok := hist.Record(open.ID()); !ok || rec.Outcome != OutcomeExpired {
		t.Fatalf("süresi dolan işlemin kaydı: %+v", rec)
	}
	if out := resubmit(6, 100, 7); len(out) != 0 {
		t.Fatalf("yapılmadığı yazılan işlem yeniden gönderildi: %+v", out)
	}
}

// Bir istek kimliğinin sonucu düğüme sorulur: kayıtta ne yazarsa yazsın zincirdeki deneme ödemedir;
// onaylı yazıp zincirde görünmeyen deneme "ödenmedi" sayılmaz.
func TestResolveRequest(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	s := newStubNode()
	c := serve(t, s)
	path := newPendingPath(t)
	to, other := testKey(t, "regtest").AccountID(), testKey(t, "regtest").AccountID()
	resolve := func(id string) (*RequestReport, error) {
		t.Helper()
		return ResolveRequest(c, loadHistory(t, path, h, p), id)
	}

	// Bu kimlikle kapatılmış kayıt yoksa düğüme sorulmaz.
	if rep, err := ResolveRequest(downClient(t), loadHistory(t, path, h, p), "fatura-1"); err != nil || rep.State != RequestNone || len(rep.Attempts) != 0 {
		t.Fatalf("bilinmeyen kimlik: %+v, %v", rep, err)
	}

	// Tek deneme, süresi dolmuş ve zincirde değil: ödenmedi.
	first := payment(t, k, to, core.Coin, 1, 500)
	settle(t, path, h, "fatura-1", first, PendingExpired, 0, 507)
	if rep, err := resolve("fatura-1"); err != nil || rep.State != RequestUnpaid || len(rep.Attempts) != 1 {
		t.Fatalf("süresi dolan deneme: %+v, %v", rep, err)
	}
	if rep, err := resolve("fatura-2"); err != nil || rep.State != RequestNone {
		t.Fatalf("başka kimlik: %+v, %v", rep, err)
	}
	// Düğüm yanıt veremiyorsa sonuç bilinmez.
	s.set(func(s *stubNode) { s.txStatus = http.StatusBadGateway })
	if rep, err := resolve("fatura-1"); err == nil || rep != nil {
		t.Fatalf("yanıt veremeyen düğüm: %+v, %v", rep, err)
	}
	s.set(func(s *stubNode) { s.txStatus = 0 })
	// "Süresi doldu" yazan deneme zincirde: ödeme yapılmıştır.
	s.set(func(s *stubNode) { s.tip, s.mined[first.ID()] = 510, 499 })
	rep, err := resolve("fatura-1")
	if err != nil || rep.State != RequestPaid || rep.Paid.TxID != first.ID() || rep.Paid.Outcome != OutcomeExpired || rep.Height != 499 || rep.Confirmations != 12 {
		t.Fatalf("sonradan onaylanan deneme: %+v, %v", rep, err)
	}
	s.set(func(s *stubNode) { delete(s.mined, first.ID()) })

	// İkinci deneme onaylı ve zincirde.
	second := payment(t, k, to, core.Coin, 1, 900)
	settle(t, path, h, "fatura-1", second, PendingConfirmed, 520, 521)
	s.set(func(s *stubNode) { s.tip, s.mined[second.ID()] = 521, 520 })
	rep, err = resolve("fatura-1")
	if err != nil || rep.State != RequestPaid || rep.Paid.TxID != second.ID() || len(rep.Attempts) != 2 || rep.Height != 520 {
		t.Fatalf("onaylanan deneme: %+v, %v", rep, err)
	}
	// Geçmişte onaylı yazan denemeyi düğüm göstermiyor: düğüm geride olabilir ya da işlem zincirden
	// düşmüştür. "Ödenmedi" denmez.
	s.set(func(s *stubNode) { delete(s.mined, second.ID()) })
	if rep, err := resolve("fatura-1"); !errors.Is(err, ErrRequestUnsure) || rep != nil {
		t.Fatalf("onaylı yazıp zincirde olmayan deneme: %+v, %v", rep, err)
	}

	// Çakışan deneme (nonce'unu başka bir işlem harcamış). Harcayan işlem aynı alıcıya aynı tutarı
	// ödüyorsa ödemeyi büyük olasılıkla cüzdanın başka bir kopyası yapmıştır: "ödenmedi" denmez.
	mine := payment(t, k, to, core.Coin, 1, 500)
	conflicted := func(with core.Transaction) *History {
		t.Helper()
		path := newPendingPath(t)
		writeRecord(t, path, "fatura-3", mine)
		pend, err := LoadPending(path, h, p)
		if err != nil {
			t.Fatal(err)
		}
		hist := loadHistory(t, path, h, p)
		if err := hist.update(func(w *History) bool {
			w.add(Record{TxID: with.ID(), Receiver: with.Receiver, Amount: with.Amount, Fee: with.Fee, Nonce: 1, ExpiryHeight: with.ExpiryHeight,
				Outcome: OutcomeConfirmed, Height: 50, TipHeight: 520, Closed: stamp(testNow), Source: SourceImport})
			w.note(pend, OutcomeConflicted, 0, with.ID(), 520, SourceReconcile, testNow)
			w.f.NextNonce = 2
			return true
		}); err != nil {
			t.Fatal(err)
		}
		return hist
	}
	same := payment(t, k, to, core.Coin, 1, 600)
	rep, err = ResolveRequest(c, conflicted(same), "fatura-3")
	if err != nil || rep.State != RequestPaidElsewhere || rep.Paid.TxID != same.ID() {
		t.Fatalf("aynı ödemeyle çakışan deneme: %+v, %v", rep, err)
	}
	// Harcayan başka bir ödemeyse (başka alıcı ya da tutar) istek ödenmemiştir.
	for name, with := range map[string]core.Transaction{
		"başka alıcı": payment(t, k, other, core.Coin, 1, 600),
		"başka tutar": payment(t, k, to, 2*core.Coin, 1, 600),
	} {
		if rep, err := ResolveRequest(c, conflicted(with), "fatura-3"); err != nil || rep.State != RequestUnpaid {
			t.Errorf("%s: %+v, %v", name, rep, err)
		}
	}

	// Süresi dolan denemenin nonce'unu sonradan kimliksiz aynı ödeme harcadıysa da (aynı ödeme kimlik
	// verilmeden gönderilmiş) "ödenmedi" denmez. Kimlik taşıyan başka bir istek, başka bir ödeme ve
	// başka bir nonce'taki aynı ödeme isteği ödenmiş saydırmaz.
	lapsed := func(later ...core.Transaction) (*History, string) {
		t.Helper()
		path := newPendingPath(t)
		settle(t, path, h, "fatura-4", mine, PendingExpired, 0, 507)
		for i, tx := range later {
			settle(t, path, h, "", tx, PendingConfirmed, 550+int64(i), 560)
		}
		return loadHistory(t, path, h, p), path
	}
	hist, _ := lapsed(same)
	rep, err = ResolveRequest(c, hist, "fatura-4")
	if err != nil || rep.State != RequestPaidElsewhere || rep.Paid.TxID != same.ID() || rep.Paid.RequestID != "" {
		t.Fatalf("süresi dolan denemenin nonce'unu harcayan kimliksiz aynı ödeme: %+v, %v", rep, err)
	}
	unpaid := map[string]*History{}
	unpaid["başka alıcı"], _ = lapsed(payment(t, k, other, core.Coin, 1, 600))
	unpaid["başka tutar"], _ = lapsed(payment(t, k, to, 2*core.Coin, 1, 600))
	unpaid["başka nonce"], _ = lapsed(payment(t, k, other, core.Coin, 1, 600), payment(t, k, to, core.Coin, 2, 600))
	_, tagged := lapsed()
	settle(t, tagged, h, "fatura-5", same, PendingConfirmed, 550, 560)
	unpaid["başka kimlik"] = loadHistory(t, tagged, h, p)
	for name, hist := range unpaid {
		if rep, err := ResolveRequest(c, hist, "fatura-4"); err != nil || rep.State != RequestUnpaid || len(rep.Attempts) != 1 {
			t.Errorf("süresi dolan deneme, %s: %+v, %v", name, rep, err)
		}
	}
}

// Aynı alıcıya aynı tutarda daha önce yapılmış ödeme bulunur: geçmişte onaylı yazan ya da "yapılmadı"
// yazdığı hâlde düğümün zincirde gösterdiği en yeni kayıt.
func TestFindDuplicate(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	s := newStubNode()
	c := serve(t, s)
	path := newPendingPath(t)
	to, other := testKey(t, "regtest").AccountID(), testKey(t, "regtest").AccountID()
	find := func(c *Client, receiver string, amount int64) (*Duplicate, error) {
		t.Helper()
		return FindDuplicate(c, loadHistory(t, path, h, p), receiver, amount)
	}
	reads := func() int {
		n := 0
		s.set(func(s *stubNode) { n = s.txReads })
		return n
	}

	// Boş geçmiş: düğüme sorulmaz.
	if d, err := find(downClient(t), to, core.Coin); d != nil || err != nil {
		t.Fatalf("boş geçmiş: %+v, %v", d, err)
	}
	// Süresi dolmuş, zincirde olmayan ödeme yineleme değildir; düğüme sorulur.
	first := payment(t, k, to, core.Coin, 1, 500)
	settle(t, path, h, "", first, PendingExpired, 0, 507)
	if d, err := find(c, to, core.Coin); d != nil || err != nil || reads() != 1 {
		t.Fatalf("süresi dolan ödeme: %+v, %v (%d sorgu)", d, err, reads())
	}
	// Düğüm yanıt veremiyorsa "yineleme yok" denmez.
	s.set(func(s *stubNode) { s.txStatus = http.StatusInternalServerError })
	if d, err := find(c, to, core.Coin); d != nil || err == nil {
		t.Fatalf("yanıt veremeyen düğüm: %+v, %v", d, err)
	}
	s.set(func(s *stubNode) { s.txStatus = 0 })
	// "Süresi doldu" yazan ödeme zincirdeyse yinelemedir.
	s.set(func(s *stubNode) { s.tip, s.mined[first.ID()] = 510, 499 })
	if d, err := find(c, to, core.Coin); err != nil || d == nil || !d.Late || d.Height != 499 || d.Record.TxID != first.ID() {
		t.Fatalf("sonradan onaylanan ödeme: %+v, %v", d, err)
	}
	s.set(func(s *stubNode) { delete(s.mined, first.ID()) })

	// Onaylanmış ödeme: düğüme sorulmaz.
	second := payment(t, k, to, core.Coin, 1, 900)
	settle(t, path, h, "fatura-2", second, PendingConfirmed, 520, 521)
	if d, err := find(downClient(t), to, core.Coin); err != nil || d == nil || d.Late || d.Record.TxID != second.ID() || d.Record.RequestID != "fatura-2" {
		t.Fatalf("onaylanan ödeme: %+v, %v", d, err)
	}
	// Başka alıcı ya da başka tutar yineleme değildir.
	if d, err := find(downClient(t), other, core.Coin); d != nil || err != nil {
		t.Fatalf("başka alıcı: %+v, %v", d, err)
	}
	if d, err := find(downClient(t), to, core.Coin+1); d != nil || err != nil {
		t.Fatalf("başka tutar: %+v, %v", d, err)
	}
	// Daha yeni, zincirde olmayan "yapılmadı" kaydı atlanır; ondan eski onaylı ödeme bulunur.
	third := payment(t, k, to, core.Coin, 2, 900)
	settle(t, path, h, "", third, PendingExpired, 0, 907)
	if d, err := find(c, to, core.Coin); err != nil || d == nil || d.Late || d.Record.TxID != second.ID() {
		t.Fatalf("eski onaylı ödeme: %+v, %v", d, err)
	}
	// İçe aktarılmış (cüzdanın başka bir kopyasının yaptığı) ödeme de yinelemedir.
	hist := loadHistory(t, path, h, p)
	if err := hist.update(func(w *History) bool {
		w.add(Record{TxID: fmt.Sprintf("%064x", 7), Receiver: other, Amount: 5 * core.Coin, Fee: core.MempoolMinFee, Nonce: 2, ExpiryHeight: 900,
			Outcome: OutcomeConfirmed, Height: 530, TipHeight: 600, Closed: stamp(testNow), Source: SourceImport})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if d, err := find(downClient(t), other, 5*core.Coin); err != nil || d == nil || d.Record.Source != SourceImport {
		t.Fatalf("içe aktarılan ödeme: %+v, %v", d, err)
	}

	// "Yapılmadı" yazan kayıtlardan yalnızca en yeni lateChecks tanesi düğüme sorulur.
	path = newPendingPath(t)
	for n := range lateChecks + 2 {
		settle(t, path, h, "", payment(t, k, to, 7*core.Coin, 1, int64(500+n)), PendingExpired, 0, 600)
	}
	before := reads()
	if d, err := find(c, to, 7*core.Coin); d != nil || err != nil || reads() != before+lateChecks {
		t.Fatalf("çok sayıda sonuçsuz deneme: %+v, %v (%d sorgu)", d, err, reads()-before)
	}

	// "En yeni", bu dosyanın en son öğrendiği ödemedir; nonce sırası değildir. İstek kimlikli ödeme
	// (nonce 6) kapatıldıktan sonra, zincirin son blokları değişince cüzdanın başka bir kopyasının
	// kimliksiz ödemesi (nonce 5) içe aktarılıyor: yineleme denetimi onu görmeli. Büyük nonce'lu kimlikli
	// ödeme onu örterse aynı ödeme, başka bir kimlikle sorulmadan yeniden imzalanırdı.
	path = newPendingPath(t)
	tagged := payment(t, k, to, 9*core.Coin, 6, 900)
	settle(t, path, h, "fatura-9", tagged, PendingConfirmed, 530, 600)
	hist = loadHistory(t, path, h, p)
	if err := hist.update(func(w *History) bool {
		w.add(Record{TxID: fmt.Sprintf("%064x", 9), Receiver: to, Amount: 9 * core.Coin, Fee: core.MempoolMinFee, Nonce: 5, ExpiryHeight: 900,
			Outcome: OutcomeConfirmed, Height: 529, TipHeight: 600, Closed: stamp(testNow), Source: SourceImport})
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if d, err := find(downClient(t), to, 9*core.Coin); err != nil || d == nil || d.Record.Nonce != 5 || d.Record.RequestID != "" {
		t.Fatalf("sonradan içe aktarılan ödeme görülmedi: %+v, %v", d, err)
	}
	// Sonucu değişmeyen bir ödemenin yeni kaydı (bloğu değişmiş: yeniden açılıp kapatılmış) onu
	// "yeniden öğrenilmiş" yapmaz: dosyanın sonuna yazılan kimlikli ödeme, içe aktarılanı örtmez.
	settle(t, path, h, "fatura-9", tagged, PendingConfirmed, 531, 601)
	if rec, _ := loadHistory(t, path, h, p).Record(tagged.ID()); rec.Height != 531 {
		t.Fatalf("yeri değişen ödemenin kaydı %+v", rec)
	}
	if d, err := find(downClient(t), to, 9*core.Coin); err != nil || d == nil || d.Record.Nonce != 5 || d.Record.RequestID != "" {
		t.Fatalf("bloğu değişen eski ödeme, sonradan öğrenileni örttü: %+v, %v", d, err)
	}

	// "Yapılmadı" diye kapatılıp sonradan onaylandığı öğrenilen ödeme, arada imzalanmış ödemelerden
	// yenidir: kimliksiz ilk deneme süresi doldu diye kapanmış, aynı nonce'la kimlikli ikinci deneme
	// onaylanmış, sonra zincirin son blokları değişmiş ve zincire ilk deneme girmiş.
	path = newPendingPath(t)
	late := payment(t, k, to, 9*core.Coin, 1, 500)
	settle(t, path, h, "", late, PendingExpired, 0, 507)
	settle(t, path, h, "fatura-b", payment(t, k, to, 9*core.Coin, 1, 900), PendingConfirmed, 520, 521)
	if d, err := find(downClient(t), to, 9*core.Coin); err != nil || d == nil || d.Record.RequestID != "fatura-b" {
		t.Fatalf("onaylanan ikinci deneme: %+v, %v", d, err)
	}
	settle(t, path, h, "", late, PendingConfirmed, 499, 522)
	if d, err := find(downClient(t), to, 9*core.Coin); err != nil || d == nil || d.Record.TxID != late.ID() || d.Record.RequestID != "" || d.Late {
		t.Fatalf("sonradan onaylandığı öğrenilen ödeme görülmedi: %+v, %v", d, err)
	}
	// Yeniden "yapılmadı" yazılırsa (zincirden düşmüş ve süresi dolmuş) en yeni ödeme yine ikinci denemedir.
	settle(t, path, h, "", late, PendingExpired, 0, 530)
	if d, err := find(c, to, 9*core.Coin); err != nil || d == nil || d.Record.RequestID != "fatura-b" {
		t.Fatalf("yeniden süresi dolan ödeme: %+v, %v", d, err)
	}
}

// FindDuplicate yapılmış son ödemeyle birlikte, o alıcıya o tutarda yapılmış ve gözden geçirilmemiş
// kimliksiz ödemelerin hepsini bildirir (Duplicate.Unreviewed): araya kimlikli ödemeler girmiş olsa
// da. İşaretle boşalır, sonradan öğrenilen ödemeyle yeniden dolar; düğüme sorulmadan okunur.
func TestFindDuplicateUnreviewed(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	s := newStubNode()
	c := serve(t, s)
	path := newPendingPath(t)
	to := testKey(t, "regtest").AccountID()
	find := func(c *Client) *Duplicate {
		t.Helper()
		d, err := FindDuplicate(c, loadHistory(t, path, h, p), to, core.Coin)
		if err != nil || d == nil {
			t.Fatalf("yapılmış ödeme bulunamadı: %+v, %v", d, err)
		}
		return d
	}
	review := func() {
		t.Helper()
		if err := loadHistory(t, path, h, p).Review(to, core.Coin, testNow); err != nil {
			t.Fatal(err)
		}
	}
	reads := func() int {
		n := 0
		s.set(func(s *stubNode) { n = s.txReads })
		return n
	}

	// Kimliksiz ödemenin ardından aynı alıcıya aynı tutarda kimlikli bir ödeme yapılmış (kimliksiz ödeme
	// bilerek yinelenmiş). Yapılmış son ödeme kimliklidir; kimliksiz olan yine de bildirilir: sonraki
	// kimlikli istek onun ödemesi olabilir.
	plain, tagged := payment(t, k, to, core.Coin, 1, 900), payment(t, k, to, core.Coin, 2, 900)
	settle(t, path, h, "", plain, PendingConfirmed, 10, 11)
	settle(t, path, h, "fatura-2", tagged, PendingConfirmed, 12, 13)
	if d := find(downClient(t)); d.Record.TxID != tagged.ID() || d.Late || !slices.Equal(txids(d.Unreviewed), []string{plain.ID()}) {
		t.Fatalf("kimlikli ödemenin ardındaki kimliksiz ödeme: son ödeme %s, gözden geçirilmemiş %v", d.Record.TxID, txids(d.Unreviewed))
	}
	// İşaretlenince bildirilmez; yapılmış son ödeme değişmez.
	review()
	if d := find(downClient(t)); d.Record.TxID != tagged.ID() || len(d.Unreviewed) != 0 {
		t.Fatalf("işaretten sonra: son ödeme %s, gözden geçirilmemiş %v", d.Record.TxID, txids(d.Unreviewed))
	}
	// Sonradan öğrenilen kimliksiz ödemeler bildirilir (yeniden eskiye); işaretlenmiş olan bildirilmez.
	second, third := payment(t, k, to, core.Coin, 3, 900), payment(t, k, to, core.Coin, 4, 900)
	settle(t, path, h, "", second, PendingConfirmed, 14, 15)
	settle(t, path, h, "fatura-4", payment(t, k, to, core.Coin, 5, 900), PendingConfirmed, 16, 17)
	settle(t, path, h, "", third, PendingConfirmed, 18, 19)
	if d := find(downClient(t)); d.Record.TxID != third.ID() || !slices.Equal(txids(d.Unreviewed), []string{third.ID(), second.ID()}) {
		t.Fatalf("sonradan öğrenilen ödemeler: son ödeme %s, gözden geçirilmemiş %v", d.Record.TxID, txids(d.Unreviewed))
	}

	// "Yapılmadı" yazan ama düğümün zincirde gösterdiği ödeme (sonradan onaylanmış) yapılmış son ödemedir.
	// Geçmişte "onaylandı" yazmadığı için gözden geçirilmemişler arasında sayılmaz; işaret de onu kapsamaz
	// (çağıran, kimliksizse ayrıca sorar). Öteki ödemeler bildirilmeye devam eder.
	late := payment(t, k, to, core.Coin, 6, 500)
	settle(t, path, h, "", late, PendingExpired, 0, 507)
	s.set(func(s *stubNode) { s.tip, s.mined[late.ID()] = 510, 499 })
	if d := find(c); !d.Late || d.Height != 499 || d.Record.TxID != late.ID() || !slices.Equal(txids(d.Unreviewed), []string{third.ID(), second.ID()}) {
		t.Fatalf("sonradan onaylanan ödeme: %+v", d)
	}
	review()
	if d := find(c); !d.Late || d.Record.TxID != late.ID() || len(d.Unreviewed) != 0 {
		t.Fatalf("işaretten sonra sonradan onaylanan ödeme: %+v", d)
	}
	// Düğüm yanıt veremiyorsa sonuç dönmez.
	if d, err := FindDuplicate(downClient(t), loadHistory(t, path, h, p), to, core.Coin); d != nil || err == nil {
		t.Fatalf("yanıt veremeyen düğüm: %+v, %v", d, err)
	}

	// Gözden geçirilmemiş ödemeler yalnızca geçmişten okunur: düğüme yine en çok lateChecks kayıt sorulur
	// ve gözden geçirilmemiş bir ödeme varken sonuç boş dönmez.
	path = newPendingPath(t)
	oldest := payment(t, k, to, core.Coin, 1, 900)
	settle(t, path, h, "", oldest, PendingConfirmed, 10, 11)
	for n := range lateChecks + 2 {
		settle(t, path, h, "", payment(t, k, to, core.Coin, 2, int64(20+n)), PendingExpired, 0, 600)
	}
	before := reads()
	if d := find(c); d.Late || d.Record.TxID != oldest.ID() || !slices.Equal(txids(d.Unreviewed), []string{oldest.ID()}) || reads() != before+lateChecks {
		t.Fatalf("çok sayıda sonuçsuz denemenin ardındaki ödeme: %+v (%d sorgu)", d, reads()-before)
	}
}

// Kesinleşme sınırı (settled_nonce) yalnızca gözlemle ilerler: altındaki nonce'ların onaylı kayıtları
// düğümün zincirinde, baştan kesintisiz olarak ExpiryDepth'ten fazla onayla görülmüştür ve imzadan
// önce bir daha sorulmaz. Sonucu ya da bloğu değişen kaydın nonce'una iner.
func TestSettledNonce(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	s := newStubNode()
	c := serve(t, s)
	path := newPendingPath(t)
	to := testKey(t, "regtest").AccountID()
	hist := func() *History {
		t.Helper()
		return loadHistory(t, path, h, p)
	}
	// asked imzadan önceki denetimin (CheckRecent) düğüme sorduğu işlem sayısıdır; denetim geçmelidir.
	asked := func() int {
		t.Helper()
		var before, after int
		s.set(func(s *stubNode) { before = s.txReads })
		if err := CheckRecent(c, hist()); err != nil {
			t.Fatal(err)
		}
		s.set(func(s *stubNode) { after = s.txReads })
		return after - before
	}
	// closeAt nonce'u taşıyan yeni bir ödemeyi, height yüksekliğinde onaylanmış olarak, düğümün ucu tip
	// iken kapatır. Komut satırının yaptığı gibi: kesinleşme sınırı kapatmadan önce gözlenir.
	closeAt := func(nonce uint64, height, tip int64) core.Transaction {
		t.Helper()
		tx := payment(t, k, to, core.Coin, nonce, 500)
		s.set(func(s *stubNode) { s.tip, s.nonce, s.mined[tx.ID()] = tip, nonce+1, height })
		writeRecord(t, path, "", tx)
		rep := reportOf(t, path, h, PendingConfirmed, height, tip)
		rep.Confirmations = tip - height + 1
		cur := hist()
		if err := ClosePending(path, cur, h, p, rep, Observe(c, cur), testNow); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	want := func(when string, settled, counter uint64) {
		t.Helper()
		if got := hist(); got.Settled() != settled || got.NextNonce() != counter {
			t.Fatalf("%s: kesinleşme sınırı %d, sayaç %d; %d ve %d bekleniyordu", when, got.Settled(), got.NextNonce(), settled, counter)
		}
	}

	// Dört ödeme 1–4. bloklarda onaylanır; her biri kapatılırken az onaylıdır: sınır ilerlemez ve
	// imzadan önce dördü de sorulur.
	var txs []core.Transaction
	for n := uint64(1); n <= 4; n++ {
		txs = append(txs, closeAt(n, int64(n), int64(n)))
	}
	want("az onaylı kapanışlar", 1, 5)
	if n := asked(); n != 4 {
		t.Fatalf("sınır 1 iken %d işlem soruldu", n)
	}

	// Uç 8: 1. ve 2. blokların onayı ExpiryDepth'i geçer (8 ve 7), 3. bloğunki geçmez (6). Gözlem geçmişe
	// yazılmadan sınır değişmez; düğüme ulaşılamazsa gözlem şimdiki sınırdır.
	s.set(func(s *stubNode) { s.tip = 2 + ExpiryDepth })
	if got := Observe(c, hist()); got != 3 {
		t.Fatalf("gözlenen sınır %d, 3 bekleniyordu", got)
	}
	if got := Observe(downClient(t), hist()); got != 1 {
		t.Fatalf("ulaşılamayan düğümle gözlenen sınır %d", got)
	}
	want("yalnızca gözlem", 1, 5)
	// Zincirde olmayan kayıt gözlemi keser: üstündeki nonce'lar ne kadar derinde olursa olsun kesinleşmez.
	s.set(func(s *stubNode) { s.tip = 100; delete(s.mined, txs[1].ID()) })
	if got := Observe(c, hist()); got != 2 {
		t.Fatalf("2. nonce zincirde değilken gözlenen sınır %d", got)
	}
	s.set(func(s *stubNode) { s.mined[txs[1].ID()] = 2 })

	// Kayıt kapatılırken gözlem aynı yazımda geçmişe işlenir; kapatılan işlemin kendisi az onaylıdır.
	closeAt(5, 5, 2+ExpiryDepth)
	want("gözlemle kapanış", 3, 6)
	if n := asked(); n != 3 {
		t.Fatalf("sınır 3 iken %d işlem soruldu", n)
	}
	// Kapatılan işlemin kendisi de ExpiryDepth'ten fazla onaylıysa ve altındakilerin hepsi kesinleşmişse
	// sınır onu da geçer; onay sayısı tam ExpiryDepth ise geçmez.
	closeAt(6, 6, 5+ExpiryDepth)
	want("tam ExpiryDepth onaylı kapanış", 6, 7)
	seventh := closeAt(7, 7, 7+ExpiryDepth)
	want("derin kapanış", 8, 8)
	if n := asked(); n != 0 {
		t.Fatalf("her nonce kesinleşmişken %d işlem soruldu", n)
	}
	// Altında kesinleşmemiş nonce varken (gözlem yok: düğüme ulaşılamadı) kapatılan işlemin kendi
	// derinliği sınırı ilerletmez.
	closeAt(8, 14, 14)
	want("az onaylı kapanış", 8, 9)
	ninth := payment(t, k, to, core.Coin, 9, 500)
	writeRecord(t, path, "", ninth)
	deep := reportOf(t, path, h, PendingConfirmed, 15, 15+ExpiryDepth)
	deep.Confirmations = ExpiryDepth + 1
	if err := ClosePending(path, hist(), h, p, deep, 0, testNow); err != nil {
		t.Fatal(err)
	}
	want("gözlemsiz derin kapanış", 8, 10)

	// Yarıda kalmış bir kapatmanın yinelenmesi (aynı sonuç, aynı blok) sınırı indirmez.
	writeRecord(t, path, "", seventh)
	if err := closePending(t, path, h, p, reportOf(t, path, h, PendingConfirmed, 7, 7+ExpiryDepth)); err != nil {
		t.Fatal(err)
	}
	want("yinelenen kapanış", 8, 10)
	// Bloğu değişen kaydın (yeniden açılıp başka bir yükseklikte onaylanan işlem) nonce'u kesinleşmiş
	// sayılmaz: sınır ona iner. Komut satırının yaptığı gibi kapatılır: kapatmadan önceki gözlem eski
	// sınırdan başlamış, bu nonce'u sormamıştır ve sınırı eski yerine çıkarmaz.
	writeRecord(t, path, "", txs[1])
	s.set(func(s *stubNode) { s.tip, s.mined[txs[1].ID()] = 21, 21 })
	moved := reportOf(t, path, h, PendingConfirmed, 21, 21)
	moved.Confirmations = 1
	reopened := hist()
	seen := Observe(c, reopened)
	if seen != 9 {
		t.Fatalf("kapatmadan önceki gözlem %d, 9 bekleniyordu (sınırın üstünde olmalı)", seen)
	}
	if err := ClosePending(path, reopened, h, p, moved, seen, testNow); err != nil {
		t.Fatal(err)
	}
	want("bloğu değişen kayıt", 2, 10)
	// Sınır o nonce'tayken yeniden gözlenir: işlemi ve üstündekiler derindeyse yeniden ilerler, zincirde
	// olmayan kayıtta (9. nonce) durur.
	s.set(func(s *stubNode) { s.tip = 21 + ExpiryDepth })
	if got := Observe(c, hist()); got != 9 {
		t.Fatalf("yeniden gözlenen sınır %d, 9 bekleniyordu", got)
	}
	// Onaylandığı yazan işlemin süresi dolmuş çıkarsa o nonce'un onaylı kaydı kalmaz: sınır, gözlem ne
	// derse desin onun üstüne çıkmaz ve imzadan önceki denetim eksiği söyler.
	writeRecord(t, path, "", txs[1])
	if err := closePending(t, path, h, p, reportOf(t, path, h, PendingExpired, 0, 507)); err != nil {
		t.Fatal(err)
	}
	want("süresi dolan kayıt", 2, 10)
	cur := hist()
	if err := cur.update(func(w *History) bool { return w.settle(100) }); err != nil || cur.Settled() != 2 {
		t.Fatalf("onaylı kaydı olmayan nonce'un üstünden atlandı: sınır %d, %v", cur.Settled(), err)
	}
	if err := CheckRecent(c, hist()); !errors.Is(err, ErrHistoryStale) || !strings.Contains(err.Error(), "sayacın (10) altındaki 2 nonce'unun geçmişte onaylanmış kaydı yok") {
		t.Fatalf("onaylı kaydı olmayan nonce: %v", err)
	}
}
