package wallet

import (
	"errors"
	"testing"

	"quantum-bitcoin/core"
)

// tipHeight düğümün zincirinin uç yüksekliğidir.
func (n *testNode) tipHeight() int64 {
	n.t.Helper()
	b, err := n.bc.GetLatestBlock()
	if err != nil {
		n.t.Fatal(err)
	}
	return b.Index
}

// follow src düğümünün ana zincirindeki blokları from yüksekliğinden uca kadar n düğümüne verir
// (ağdan gelen blok gibi, tam doğrulamayla).
func (n *testNode) follow(src *testNode, from int64) {
	n.t.Helper()
	for height, tip := from, src.tipHeight(); height <= tip; height++ {
		b, _, err := src.bc.MainBlockByHeight(height)
		if err != nil {
			n.t.Fatal(err)
		}
		if err := n.bc.AcceptBlock(b); err != nil {
			n.t.Fatalf("%d. blok kabul edilmedi: %v", height, err)
		}
	}
}

// cycle bir cüzdan dosyasının (kayıt yolu path) tam ödeme döngüsüdür: kendi sayacıyla özet, imza,
// gönderim, onay ve kaydın kapatılması. İmzalanan işlemi döndürür.
func (n *testNode) cycle(k *Key, path, id, to string, amount int64, miner string) core.Transaction {
	n.t.Helper()
	h, p := testHeader(k), core.RegtestParams
	hist := loadHistory(n.t, path, h, p)
	nonce, err := hist.SigningNonce()
	if err != nil {
		n.t.Fatal(err)
	}
	q, err := Prepare(n.client(), h, p, SendRequest{Receiver: to, Amount: amount, Fee: FeeAuto, ID: id}, nonce, testNow)
	if err != nil {
		n.t.Fatal(err)
	}
	res, err := Send(n.client(), k, p, q, hist, path, testNow)
	if err != nil || res.SubmitErr != nil {
		n.t.Fatalf("gönderim: %v", err)
	}
	n.mine(1, miner)
	r, err := ResolvePending(n.client(), path, hist, h, p, true)
	if err != nil || r.State != PendingConfirmed {
		n.t.Fatalf("onay: %+v, %v", r, err)
	}
	if err := closePending(n.t, path, h, p, r); err != nil {
		n.t.Fatal(err)
	}
	return res.Tx
}

// Aynı cüzdanın iki kopyası (aynı anahtar, ayrı kayıt ve geçmiş dosyaları) gerçek düğümle: geçmişi
// geride kalan kopya imzalamaz, ötekinin ödemelerini uzlaştırmayla öğrenir ve ondan sonra imzalar.
func TestReconcileNode(t *testing.T) {
	n := newTestNode(t)
	k, to, miner := testKey(t, "regtest"), testKey(t, "regtest").AccountID(), testKey(t, "regtest").AccountID()
	h, p := testHeader(k), core.RegtestParams
	n.fund(k.AccountID())
	tip := n.tipHeight()
	first, second := newPendingPath(t), newPendingPath(t)
	req := SendRequest{Receiver: to, Amount: 9 * core.Coin, Fee: FeeAuto}

	var paid []core.Transaction
	for i := range 3 {
		paid = append(paid, n.cycle(k, first, "", to, int64(i+1)*core.Coin, miner))
	}
	// İkinci kopyanın geçmişi yok: sayacı 1, düğümün sıradaki nonce'u 4.
	hist := loadHistory(t, second, h, p)
	if _, err := Prepare(n.client(), h, p, req, hist.NextNonce(), testNow); !errors.Is(err, ErrNonceMismatch) {
		t.Fatalf("geçmişi olmayan kopyayla özet: %v", err)
	}
	pl, err := Reconcile(n.client(), hist, second, h, p, "", testNow)
	if err != nil || len(pl.Imports) != 3 || pl.NodeNonce != 4 || pl.NewCounter != 4 || !pl.Agrees() {
		t.Fatalf("ikinci kopyanın planı %+v, %v", pl, err)
	}
	for i, tx := range paid {
		want := Record{TxID: tx.ID(), Receiver: to, Amount: int64(i+1) * core.Coin, Fee: tx.Fee, Nonce: uint64(i + 1), ExpiryHeight: tx.ExpiryHeight,
			Outcome: OutcomeConfirmed, Height: tip + int64(i+1), TipHeight: tip + 3, Closed: stamp(testNow), Source: SourceImport}
		if pl.Imports[i] != want {
			t.Fatalf("%d. içe aktarılacak işlem %+v", i+1, pl.Imports[i])
		}
	}
	if err := ApplyReconcile(hist, second, h, p, pl, testNow); err != nil {
		t.Fatal(err)
	}
	// İçe aktarılan ödeme yineleme denetiminde görülür; ikinci kopya artık kendi sayacıyla imzalar.
	hist = loadHistory(t, second, h, p)
	if d, err := FindDuplicate(n.client(), hist, to, 2*core.Coin); err != nil || d == nil || d.Record.TxID != paid[1].ID() {
		t.Fatalf("içe aktarılan ödeme yineleme sayılmadı: %+v, %v", d, err)
	}
	fourth := n.cycle(k, second, "", to, 9*core.Coin, miner)
	if fourth.Nonce != 4 {
		t.Fatalf("ikinci kopyanın işlemi nonce %d ile imzalandı", fourth.Nonce)
	}

	// Şimdi ilk kopya geride: sayacı 4, düğümün sıradaki nonce'u 5.
	hist = loadHistory(t, first, h, p)
	if _, err := Prepare(n.client(), h, p, req, hist.NextNonce(), testNow); !errors.Is(err, ErrNonceMismatch) {
		t.Fatalf("geride kalan kopyayla özet: %v", err)
	}
	pl, err = Reconcile(n.client(), hist, first, h, p, "", testNow)
	if err != nil || len(pl.Imports) != 1 || pl.Imports[0].TxID != fourth.ID() || pl.Counter != 4 || pl.NewCounter != 5 || !pl.Agrees() {
		t.Fatalf("ilk kopyanın planı %+v, %v", pl, err)
	}
	if err := ApplyReconcile(hist, first, h, p, pl, testNow); err != nil {
		t.Fatal(err)
	}
	// İki kopya da düğümle uyumlu ve aynı dört ödemeyi biliyor; ödemeler birer kez yapıldı.
	for _, path := range []string{first, second} {
		hist := loadHistory(t, path, h, p)
		pl, err := Reconcile(n.client(), hist, path, h, p, "", testNow)
		if err != nil || !pl.Empty() || !pl.Agrees() || hist.NextNonce() != 5 || hist.Len() != 4 {
			t.Fatalf("uzlaşmış kopyanın planı %+v, %v (%d kayıt)", pl, err, hist.Len())
		}
		for _, tx := range append(paid, fourth) {
			if rec, ok := hist.Record(tx.ID()); !ok || rec.Outcome != OutcomeConfirmed {
				t.Fatalf("%s işleminin kaydı %+v", tx.ID(), rec)
			}
		}
	}
	if got := n.balance(to); got != 15*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
}

// Onaylanıp kaydı kapatılmış son ödemenin bloğu sığ bir reorg ile zincirden düşerse cüzdan aynı
// ödeme için yeni işlem imzalamaz: kapatılmış kayıt aynı işlemle yeniden açılır, aynı işlem yeniden
// zincire girer ve ödeme bir kez yapılır.
func TestReorgReopens(t *testing.T) {
	n, rival := newTestNode(t), newTestNode(t)
	k, to := testKey(t, "regtest"), testKey(t, "regtest").AccountID()
	miner, other := testKey(t, "regtest").AccountID(), testKey(t, "regtest").AccountID()
	h, p := testHeader(k), core.RegtestParams
	n.fund(k.AccountID())
	base := n.tipHeight()
	rival.follow(n, 1)
	path := newPendingPath(t)

	tx := n.cycle(k, path, "fatura-1", to, 7*core.Coin, miner)
	hist := loadHistory(t, path, h, p)
	if rec, _ := hist.Record(tx.ID()); rec.Outcome != OutcomeConfirmed || rec.Height != base+1 || hist.NextNonce() != 2 {
		t.Fatalf("ödemenin kaydı %+v", rec)
	}
	if last, err := WatchLast(n.client(), hist, path, h, p); last != nil || err != nil {
		t.Fatalf("reorg'dan önce kayıt yeniden açıldı: %v", err)
	}

	// Rakip zincir işlemi taşımayan iki blokla uzar ve düğüm ona geçer: ödemenin bloğu zincirden düşer.
	rival.mine(2, other)
	n.follow(rival, base+1)
	if n.tipHeight() != base+2 || n.balance(to) != 0 {
		t.Fatalf("reorg olmadı: uç %d, alıcının bakiyesi %d", n.tipHeight(), n.balance(to))
	}
	// İsteğin sonucu belirsizdir: "ödenmedi" denmez.
	if _, err := ResolveRequest(n.client(), hist, "fatura-1"); !errors.Is(err, ErrRequestUnsure) {
		t.Fatalf("zincirden düşen ödemenin isteği: %v", err)
	}
	// Aynı ödeme yeniden istenirse yineleme sayılır (geçmişte onaylı yazıyor).
	if d, err := FindDuplicate(n.client(), hist, to, 7*core.Coin); err != nil || d == nil || d.Record.TxID != tx.ID() {
		t.Fatalf("zincirden düşen ödeme yineleme sayılmadı: %+v, %v", d, err)
	}
	// Cüzdan kapatılmış son kaydını izler: kayıt aynı işlemle yeniden açılır.
	last, err := WatchLast(n.client(), hist, path, h, p)
	if err != nil || last == nil || last.Record.TxID != tx.ID() {
		t.Fatalf("zincirden düşen ödemenin kaydı yeniden açılmadı: %v", err)
	}
	pend, err := LoadPending(path, h, p)
	if err != nil || pend == nil || pend.TxID != tx.ID() || pend.RequestID != "fatura-1" {
		t.Fatalf("yeniden açılan kayıt %+v, %v", pend, err)
	}
	// Kayıt açıkken yeni işlem imzalanmaz; aynı işlem düğüme yeniden verilir.
	q, err := Prepare(n.client(), h, p, SendRequest{Receiver: to, Amount: 7 * core.Coin, Fee: FeeAuto}, 1, testNow)
	if err == nil {
		_, err = Send(n.client(), k, p, q, ownHistory(t, path, k), path, testNow)
	}
	if !errors.Is(err, ErrPoolBusy) && !errors.Is(err, ErrPendingExists) {
		t.Fatalf("kayıt açıkken ikinci işlem: %v", err)
	}
	r, err := ResolvePending(n.client(), path, hist, h, p, true)
	if err != nil || r.State != PendingOpen || n.pooled() != 1 {
		t.Fatalf("yeniden açılan kaydın durumu %+v, %v (havuzda %d işlem)", r, err, n.pooled())
	}
	// Aynı işlem yeniden zincire girer; kayıt yeni yüksekliğiyle kapanır, sayaç yerinde kalır.
	n.mine(1, miner)
	r, err = ResolvePending(n.client(), path, hist, h, p, true)
	if err != nil || r.State != PendingConfirmed || r.Height != base+3 {
		t.Fatalf("yeniden onay: %+v, %v", r, err)
	}
	if err := closePending(t, path, h, p, r); err != nil {
		t.Fatal(err)
	}
	hist = loadHistory(t, path, h, p)
	if rec, _ := hist.Record(tx.ID()); rec.Outcome != OutcomeConfirmed || rec.Height != base+3 || hist.NextNonce() != 2 || hist.Len() != 2 {
		t.Fatalf("yeniden onaylanan ödemenin kaydı %+v, sayaç %d, %d kayıt", rec, hist.NextNonce(), hist.Len())
	}
	if got := n.balance(to); got != 7*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
	if pl, err := Reconcile(n.client(), hist, path, h, p, "", testNow); err != nil || !pl.Empty() || !pl.Agrees() {
		t.Fatalf("reorg'dan sonra plan %+v, %v", pl, err)
	}
}
