package wallet

import (
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"quantum-bitcoin/apitx"
	"quantum-bitcoin/core"
)

// testNow sınamaların saatidir: regtest genesis'inden otuz gün sonrası. Sınama zincirleri kısa
// olduğundan saat sınırına (ErrTipAhead) yalnızca onu deneyen sınamalar yaklaşır.
var testNow = time.Unix(core.RegtestParams.GenesisTimestamp+30*24*60*60, 0)

// newPendingPath sınamaya özel bir cüzdan dosyasının bekleyen işlem kaydı yoludur.
func newPendingPath(t *testing.T) string {
	t.Helper()
	return PendingPath(filepath.Join(t.TempDir(), "cuzdan.json"))
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// status hatanın düğümün want durum kodlu reddi olduğunu söyleyen denetimi döndürür.
func status(want int) func(error) bool {
	return func(err error) bool {
		var ne *NodeError
		return errors.As(err, &ne) && ne.Status == want
	}
}

// prepareSynced Prepare'i, cüzdanın sayacı düğümün bildirdiği sıradaki nonce'a eşitken çağırır
// (düğümle uzlaşmış cüzdan). Sayacın düğümü tutmadığı durumları TestPrepareNonce dener.
func prepareSynced(c *Client, h Header, p *core.Params, req SendRequest, now time.Time) (*Quote, error) {
	pol, err := c.Policy(h.Address)
	if err != nil {
		return nil, err
	}
	return Prepare(c, h, p, req, pol.NextNonce, now)
}

// historyFor bekleyen işlem kaydının (newPendingPath) cüzdanına ait geçmiş dosyasının yoludur.
func historyFor(pendingPath string) string {
	return HistoryPath(strings.TrimSuffix(pendingPath, pendingSuffix))
}

// loadHistory cüzdanın diskteki geçmişini okur.
func loadHistory(t *testing.T, pendingPath string, h Header, p *core.Params) *History {
	t.Helper()
	hist, err := LoadHistory(historyFor(pendingPath), h, p)
	if err != nil {
		t.Fatal(err)
	}
	return hist
}

// ownHistory k anahtarlı regtest cüzdanının diskteki geçmişidir (Send'e verilen).
func ownHistory(t *testing.T, pendingPath string, k *Key) *History {
	t.Helper()
	return loadHistory(t, pendingPath, testHeader(k), core.RegtestParams)
}

// closePending kaydı, cüzdanın geçmişini diskten okuyarak kapatır (komut satırının yaptığı gibi).
func closePending(t *testing.T, path string, h Header, p *core.Params, r *PendingReport) error {
	t.Helper()
	return ClosePending(path, loadHistory(t, path, h, p), h, p, r, 0, testNow)
}

// dropTx h'yi sunan, ama işlem gönderimini (POST /tx) yanıt vermeden bağlantıyı kapatarak kesen
// düğüme bağlı istemcidir: işlem imzalanıp kaydedildikten sonra düğüme ulaşılamaması.
func dropTx(t *testing.T, h http.Handler) *Client {
	t.Helper()
	return serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tx" {
			h.ServeHTTP(w, r)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}))
}

func TestSendPolicy(t *testing.T) {
	// En kısa süre havuzun kabul marjından uzundur: özet gösterilip parola yazılırken gelen
	// bloklar işlemi marjın altına düşürmez.
	if MinTxLifetime() != 120 || MinTxLifetime() <= core.MempoolExpiryMargin {
		t.Fatalf("en kısa işlem süresi %d blok", MinTxLifetime())
	}
	limit := 100 * core.MempoolMinFee
	for fee, want := range map[int64]bool{0: false, core.MempoolMinFee: false, limit: false, limit + 1: true, math.MaxInt64: true} {
		if UnusualFee(fee) != want {
			t.Errorf("UnusualFee(%d) = %v", fee, !want)
		}
	}
	for _, name := range []string{"testnet", "regtest"} {
		if p, err := ParamsFor(name); err != nil || p.Name != name {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := ParamsFor("mainnet"); !errors.Is(err, ErrMainnetClosed) {
		t.Errorf("mainnet: %v", err)
	}
	if _, err := ParamsFor("signet"); !errors.Is(err, ErrUnknownNetwork) {
		t.Errorf("bilinmeyen ağ: %v", err)
	}
}

func TestPrepare(t *testing.T) {
	n := newTestNode(t)
	k, to := testKey(t, "regtest"), testKey(t, "regtest").AccountID()
	h, p := testHeader(k), core.RegtestParams
	n.fund(k.AccountID())
	tip := 1 + p.CoinbaseMaturity
	funds := 50 * core.Coin
	// Her çağrı düğümün API'sini yeni bir sunucuda açar: düğümün istek sınırına takılmaz.
	prepare := func(req SendRequest, now time.Time) (*Quote, error) {
		return prepareSynced(n.client(), h, p, req, now)
	}

	q, err := prepare(SendRequest{Receiver: to, Amount: 7 * core.Coin, Fee: FeeAuto}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	want := Quote{
		Tx:        core.Transaction{Receiver: to, Amount: 7 * core.Coin, Fee: core.MempoolMinFee, ExpiryHeight: tip + p.DefaultTxLifetime(), Nonce: 1},
		TipHeight: tip,
		Spendable: funds,
		Remaining: funds - 7*core.Coin - core.MempoolMinFee,
	}
	if !reflect.DeepEqual(*q, want) {
		t.Fatalf("özet %+v, beklenen %+v", *q, want)
	}

	// Açıkça verilen ücret ve süre.
	q, err = prepare(SendRequest{Receiver: to, Amount: 1, Fee: 5000, Lifetime: MinTxLifetime()}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if q.Tx.Fee != 5000 || q.Tx.ExpiryHeight != tip+MinTxLifetime() || q.Remaining != funds-5001 {
		t.Fatalf("açık ücret ve süre: %+v, kalan %d", q.Tx, q.Remaining)
	}
	// Bakiyenin tamamı gönderilebilir; bir birim fazlası gönderilemez.
	q, err = prepare(SendRequest{Receiver: to, Amount: funds - core.MempoolMinFee, Fee: FeeAuto}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if q.Remaining != 0 {
		t.Fatalf("bakiyenin tamamı gönderilince kalan %d", q.Remaining)
	}

	for name, tc := range map[string]struct {
		req  SendRequest
		want error
	}{
		"boş alıcı":             {SendRequest{Amount: 1, Fee: FeeAuto}, ErrBadRequest},
		"geçersiz alıcı":        {SendRequest{Receiver: "QBTC00", Amount: 1, Fee: FeeAuto}, ErrBadRequest},
		"büyük harfli alıcı":    {SendRequest{Receiver: strings.ToUpper(to), Amount: 1, Fee: FeeAuto}, ErrBadRequest},
		"kendi adresi":          {SendRequest{Receiver: k.AccountID(), Amount: 1, Fee: FeeAuto}, ErrBadRequest},
		"sıfır tutar":           {SendRequest{Receiver: to, Fee: FeeAuto}, ErrBadRequest},
		"negatif tutar":         {SendRequest{Receiver: to, Amount: -1, Fee: FeeAuto}, ErrBadRequest},
		"negatif ücret":         {SendRequest{Receiver: to, Amount: 1, Fee: -2}, ErrBadRequest},
		"sıfır ücret":           {SendRequest{Receiver: to, Amount: 1}, ErrBadRequest},
		"düşük ücret":           {SendRequest{Receiver: to, Amount: 1, Fee: core.MempoolMinFee - 1}, ErrBadRequest},
		"kısa süre":             {SendRequest{Receiver: to, Amount: 1, Fee: FeeAuto, Lifetime: MinTxLifetime() - 1}, ErrBadRequest},
		"uzun süre":             {SendRequest{Receiver: to, Amount: 1, Fee: FeeAuto, Lifetime: p.MaxTxLifetime() + 1}, ErrBadRequest},
		"negatif süre":          {SendRequest{Receiver: to, Amount: 1, Fee: FeeAuto, Lifetime: -1}, ErrBadRequest},
		"toplam taşması":        {SendRequest{Receiver: to, Amount: math.MaxInt64, Fee: FeeAuto}, ErrBadRequest},
		"açık ücretle taşma":    {SendRequest{Receiver: to, Amount: math.MaxInt64 - 4999, Fee: 5000}, ErrBadRequest},
		"taşmanın bir altı":     {SendRequest{Receiver: to, Amount: math.MaxInt64 - 5000, Fee: 5000}, ErrInsufficient},
		"yetersiz bakiye":       {SendRequest{Receiver: to, Amount: funds, Fee: FeeAuto}, ErrInsufficient},
		"bir taban birim eksik": {SendRequest{Receiver: to, Amount: funds - core.MempoolMinFee + 1, Fee: FeeAuto}, ErrInsufficient},
		"ücret bakiyeyi aşıyor": {SendRequest{Receiver: to, Amount: 1, Fee: funds}, ErrInsufficient},
		"bakiyeden büyük ücret": {SendRequest{Receiver: to, Amount: funds, Fee: funds}, ErrInsufficient},
	} {
		if q, err := prepare(tc.req, testNow); !errors.Is(err, tc.want) || q != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := prepareSynced(n.client(), h, core.TestnetParams, SendRequest{Receiver: to, Amount: 1, Fee: FeeAuto}, testNow); !errors.Is(err, ErrNetworkMismatch) {
		t.Errorf("başka ağın parametreleri: %v", err)
	}
	if _, err := prepareSynced(n.client(), h, nil, SendRequest{Receiver: to, Amount: 1, Fee: FeeAuto}, testNow); !errors.Is(err, ErrNetworkMismatch) {
		t.Errorf("parametresiz: %v", err)
	}
	if _, err := prepareSynced(downClient(t), h, p, SendRequest{Receiver: to, Amount: 1, Fee: FeeAuto}, testNow); err == nil {
		t.Error("ulaşılamayan düğümle özet kuruldu")
	}

	// Saat sınırı son kullanma yüksekliğinedir: en uzun süreli işlem, saatten kestirilen yükseklik
	// düğümün ucuna vardığında kabul edilir, bir saniye öncesinde edilmez; bir blok kısa süreli
	// işlem o anda da geçer.
	edge := time.Unix(p.GenesisTimestamp+tip*p.TargetSpacing, 0)
	long := SendRequest{Receiver: to, Amount: 1, Fee: FeeAuto, Lifetime: p.MaxTxLifetime()}
	if q, err := prepare(long, edge); err != nil || q.Tx.ExpiryHeight != tip+p.MaxTxLifetime() {
		t.Errorf("saat sınırında: %v", err)
	}
	if _, err := prepare(long, edge.Add(-time.Second)); !errors.Is(err, ErrTipAhead) {
		t.Errorf("saat sınırının bir saniye gerisinde: %v", err)
	}
	shorter := long
	shorter.Lifetime--
	if _, err := prepare(shorter, edge.Add(-time.Second)); err != nil {
		t.Errorf("bir blok kısa süreyle: %v", err)
	}
	if _, err := prepare(long, time.Unix(0, 0)); !errors.Is(err, ErrTipAhead) {
		t.Errorf("genesis'ten önceki saat: %v", err)
	}
}

// Düğümün sözüne bağlı denetimler: gerçek düğümün yalnızca saldırı altında ya da arızada
// söyleyeceği şeyleri sahte düğüm söyler.
func TestPrepareNodeClaims(t *testing.T) {
	k, to := testKey(t, "regtest"), testKey(t, "regtest").AccountID()
	h, p := testHeader(k), core.RegtestParams
	s := newStubNode()
	c := serve(t, s)
	req := SendRequest{Receiver: to, Amount: core.Coin, Fee: FeeAuto}

	q, err := prepareSynced(c, h, p, req, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if q.Tx.Nonce != 1 || q.Tx.Fee != core.MempoolMinFee || q.Tx.ExpiryHeight != p.DefaultTxLifetime() || q.Spendable != 10*core.Coin {
		t.Fatalf("özet %+v", *q)
	}

	// Düğümün bildirdiği nonce ve bakiye özete girer.
	s.set(func(s *stubNode) { s.nonce, s.spendable = 7, core.Coin+core.MempoolMinFee })
	if q, err := prepareSynced(c, h, p, req, testNow); err != nil || q.Tx.Nonce != 7 || q.Remaining != 0 {
		t.Errorf("nonce 7 ve tam yeten bakiye: %v", err)
	}
	s.set(func(s *stubNode) { s.spendable-- })
	if _, err := prepareSynced(c, h, p, req, testNow); !errors.Is(err, ErrInsufficient) {
		t.Errorf("bir taban birim eksik bakiye: %v", err)
	}
	s.set(func(s *stubNode) { s.nonce, s.spendable = 1, 10*core.Coin })

	// Düğümün havuzunda bu adresten giden işlem bekliyorsa (bu cüzdan dosyasında kaydı olmayan bir
	// işlem) özet kurulmaz: üstüne imzalanan işlem ikinci bir ödeme olurdu.
	s.set(func(s *stubNode) { s.poolOut = core.Coin + core.MempoolMinFee })
	if _, err := prepareSynced(c, h, p, req, testNow); !errors.Is(err, ErrPoolBusy) || !strings.Contains(err.Error(), "(1.00001000 KUANTBTC)") {
		t.Errorf("havuzda bekleyen giden işlem: %v", err)
	}
	s.set(func(s *stubNode) { s.poolOut = 0 })

	// Düğümün istediği en az ücret olağan dışıysa cüzdan onu kendiliğinden ödemez; kullanıcı
	// açıkça verirse öder.
	limit := unusualFeeFactor * core.MempoolMinFee
	s.set(func(s *stubNode) { s.minFee = limit })
	if q, err := prepareSynced(c, h, p, req, testNow); err != nil || q.Tx.Fee != limit {
		t.Errorf("sınırdaki en az ücret: %v", err)
	}
	s.set(func(s *stubNode) { s.minFee = limit + 1 })
	if _, err := prepareSynced(c, h, p, req, testNow); !errors.Is(err, ErrFeeQuote) {
		t.Errorf("sınırın üstündeki en az ücret: %v", err)
	}
	explicit := req
	explicit.Fee = limit + 1
	if q, err := prepareSynced(c, h, p, explicit, testNow); err != nil || q.Tx.Fee != limit+1 {
		t.Errorf("açıkça verilen yüksek ücret: %v", err)
	}
	// Düğüm yerleşik en az ücretin altını bildirse de cüzdan onun altında imzalamaz: öyle bir işlemi
	// öteki düğümler almaz ve cüzdan süre dolana kadar kilitli kalırdı.
	s.set(func(s *stubNode) { s.minFee = 0 })
	if q, err := prepareSynced(c, h, p, req, testNow); err != nil || q.Tx.Fee != core.MempoolMinFee {
		t.Errorf("sıfır en az ücret bildiren düğüm: %v", err)
	}
	explicit.Fee = core.MempoolMinFee - 1
	if _, err := prepareSynced(c, h, p, explicit, testNow); !errors.Is(err, ErrBadRequest) {
		t.Errorf("yerleşik en az ücretin altında açık ücret: %v", err)
	}
	s.set(func(s *stubNode) { s.minFee = core.MempoolMinFee })

	// Düğümün kabul aralığı istenen süreden darsa işlem imzalanmaz.
	s.set(func(s *stubNode) { s.minExpiry = p.DefaultTxLifetime() + 1 })
	if _, err := prepareSynced(c, h, p, req, testNow); !errors.Is(err, ErrBadRequest) {
		t.Errorf("düğümün marjından kısa süre: %v", err)
	}
	wide := req
	wide.Lifetime = p.DefaultTxLifetime() + 1
	if _, err := prepareSynced(c, h, p, wide, testNow); err != nil {
		t.Errorf("düğümün marjı kadar süre: %v", err)
	}
	s.set(func(s *stubNode) { s.minExpiry = core.MempoolExpiryMargin })

	// Saate göre olanaksız bir uç bildiren düğüme işlem imzalanmaz: öyle bir işlem düğümün elinde
	// uzun süre geçerli kalırdı.
	ahead := (testNow.Unix()-p.GenesisTimestamp)/p.TargetSpacing + p.MaxTxLifetime() - p.DefaultTxLifetime()
	s.set(func(s *stubNode) { s.tip = ahead })
	if q, err := prepareSynced(c, h, p, req, testNow); err != nil || q.Tx.ExpiryHeight != ahead+p.DefaultTxLifetime() {
		t.Errorf("saat sınırındaki uç: %v", err)
	}
	s.set(func(s *stubNode) { s.tip = ahead + 1 })
	if _, err := prepareSynced(c, h, p, req, testNow); !errors.Is(err, ErrTipAhead) {
		t.Errorf("saat sınırını aşan uç: %v", err)
	}
	s.set(func(s *stubNode) { s.tip = math.MaxInt64 - p.MaxTxLifetime() })
	if _, err := prepareSynced(c, h, p, req, testNow); !errors.Is(err, ErrTipAhead) {
		t.Errorf("en büyük uç: %v", err)
	}
	s.set(func(s *stubNode) { s.tip = 0 })

	// Tutarsız yanıt veren düğümle özet kurulmaz.
	for name, change := range map[string]func(s *stubNode){
		"başka adres":         func(s *stubNode) { s.address = to },
		"sıfır nonce":         func(s *stubNode) { s.nonce = 0 },
		"negatif ücret":       func(s *stubNode) { s.minFee = -1 },
		"harcanabilir yok":    func(s *stubNode) { s.spendable = -1 },
		"uçtan geride marj":   func(s *stubNode) { s.minExpiry = -1 },
		"en uzundan dar ufuk": func(s *stubNode) { s.minExpiry = p.MaxTxLifetime() + 1 },
	} {
		fresh := newStubNode()
		change(fresh)
		if _, err := prepareSynced(serve(t, fresh), h, p, req, testNow); !errors.Is(err, ErrNodeResponse) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSend(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	s := newStubNode()
	path := newPendingPath(t)
	// Kayıt, işlem düğüme gitmeden önce diske yazılmış olmalıdır: düğüm işlemi aldığı anda
	// dosyaya bakılır.
	var recorded atomic.Bool
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tx" {
			_, err := os.Stat(path)
			recorded.Store(err == nil)
		}
		s.ServeHTTP(w, r)
	}))
	q, err := prepareSynced(c, h, p, SendRequest{Receiver: testKey(t, "regtest").AccountID(), Amount: core.Coin, Fee: FeeAuto}, testNow)
	if err != nil {
		t.Fatal(err)
	}

	// Hata dönen Send hiçbir şey göndermez ve kayıt yazmaz.
	if _, err := Send(c, k, core.TestnetParams, q, ownHistory(t, path, k), path, testNow); !errors.Is(err, ErrNetworkMismatch) {
		t.Errorf("başka ağın parametreleri: %v", err)
	}
	bad := *q
	bad.Tx.Amount = 0
	if _, err := Send(c, k, p, &bad, ownHistory(t, path, k), path, testNow); !errors.Is(err, ErrSignCheck) {
		t.Errorf("geçersiz işlem: %v", err)
	}
	if _, err := Send(c, k, p, q, ownHistory(t, path, k), filepath.Join(filepath.Dir(path), "yok", "kayit.json"), testNow); err == nil {
		t.Error("kaydı yazılamayan işlem gönderildi")
	}
	if s.sent() != 0 || exists(t, path) {
		t.Fatalf("hata dönen gönderimlerden sonra düğüme %d işlem gitti, kayıt var: %v", s.sent(), exists(t, path))
	}

	res, err := Send(c, k, p, q, ownHistory(t, path, k), path, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if res.SubmitErr != nil || s.sent() != 1 {
		t.Fatalf("gönderim: %v, düğüme giden işlem sayısı %d", res.SubmitErr, s.sent())
	}
	if !recorded.Load() {
		t.Fatal("işlem düğüme vardığında kaydı diskte değildi")
	}
	// İmzalanan işlem özetteki işlemdir: cüzdanın adresinden, bu ağ için geçerli imzalı. Özetin
	// kendisi değişmez.
	want := q.Tx
	want.Sender, want.PublicKey, want.Signature = k.AccountID(), res.Tx.PublicKey, res.Tx.Signature
	if !reflect.DeepEqual(res.Tx, want) || res.TxID != res.Tx.ID() || res.Tx.VerifyStateless(p) != nil {
		t.Fatal("imzalanan işlem özetteki işlem değil ya da imzası geçersiz")
	}
	if q.Tx.Sender != "" || q.Tx.PublicKey != nil || q.Tx.Signature != nil {
		t.Fatal("Send özeti değiştirdi")
	}
	// Düğüme giden de kayda yazılan da o işlemdir.
	var got core.Transaction
	s.set(func(s *stubNode) { got = s.submitted[0] })
	if got.ID() != res.TxID {
		t.Fatal("düğüme giden işlem imzalanan işlem değil")
	}
	// Düğüme giden gövde işlemin API görünümüdür: gönderen ve alıcı hesap kimliği değil, cüzdanın
	// ağının adres metnidir. Kayıttaki işlem zincirdeki biçimiyle (hesap kimlikleri) durur.
	var view apitx.Tx
	s.set(func(s *stubNode) { view = s.views[0] })
	if view.Sender != string(k.Address()) || view.Receiver != AddressText("regtest", q.Tx.Receiver) ||
		view.Sender == k.AccountID() || view.Receiver == q.Tx.Receiver {
		t.Fatalf("düğüme giden gövdede gönderen %q, alıcı %q", view.Sender, view.Receiver)
	}
	pend, err := LoadPending(path, h, p)
	if err != nil {
		t.Fatal(err)
	}
	if pend.TxID != res.TxID || !pend.Created.Equal(testNow) {
		t.Fatalf("kayıt: kimlik %s, zaman %s", pend.TxID, pend.Created)
	}
	if err := CheckPrivate(path); err != nil {
		t.Fatal(err)
	}

	// Kayıt dururken ikinci imza atılmaz ve düğüme ikinci işlem gitmez.
	if _, err := Send(c, k, p, q, ownHistory(t, path, k), path, testNow); !errors.Is(err, ErrPendingExists) {
		t.Fatalf("ikinci gönderim: %v", err)
	}
	if s.sent() != 1 {
		t.Fatalf("düğüme %d işlem gitti", s.sent())
	}
}

// Düğüm işlemi kabul etmese ya da yanıtı okunamasa da işlem imzalanmış ve kaydı yazılmıştır: ağa
// ulaşmış olabilir. Cüzdan onu "olmadı" sayıp ikincisini imzalamaz.
func TestSendSubmitErrors(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	s := newStubNode()
	c := serve(t, s)
	q, err := prepareSynced(c, h, p, SendRequest{Receiver: testKey(t, "regtest").AccountID(), Amount: core.Coin, Fee: FeeAuto}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	check := func(name string, c *Client, sent int, match func(error) bool) {
		t.Helper()
		path := newPendingPath(t)
		res, err := Send(c, k, p, q, ownHistory(t, path, k), path, testNow)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.SubmitErr == nil || !match(res.SubmitErr) {
			t.Fatalf("%s: gönderim hatası %v", name, res.SubmitErr)
		}
		if pend, err := LoadPending(path, h, p); err != nil || pend == nil || pend.TxID != res.TxID {
			t.Fatalf("%s: kayıt yazılmamış: %v", name, err)
		}
		if _, err := Send(c, k, p, q, ownHistory(t, path, k), path, testNow); !errors.Is(err, ErrPendingExists) {
			t.Fatalf("%s: ikinci gönderim: %v", name, err)
		}
		if s.sent() != sent {
			t.Fatalf("%s: düğüme %d işlem gitti, beklenen %d", name, s.sent(), sent)
		}
	}
	s.set(func(s *stubNode) { s.submit = http.StatusServiceUnavailable })
	check("düğüm işlem almıyor", c, 1, status(http.StatusServiceUnavailable))
	s.set(func(s *stubNode) { s.submit = http.StatusBadRequest })
	check("düğüm reddetti", c, 2, status(http.StatusBadRequest))
	s.set(func(s *stubNode) { s.submit, s.submitID = 0, strings.Repeat("0", 64) })
	check("düğüm başka kimlik döndürdü", c, 3, func(err error) bool { return errors.Is(err, ErrNodeResponse) })
	check("düğüme ulaşılamadı", dropTx(t, s), 3, func(err error) bool {
		var ne *NodeError
		return !errors.As(err, &ne) && !errors.Is(err, ErrNodeResponse)
	})
}

// Bekleyen işlemin durumu, düğümün ucunun her sınır değerinde.
func TestResolvePending(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	s := newStubNode()
	c := serve(t, s)
	path := newPendingPath(t)
	req := SendRequest{Receiver: testKey(t, "regtest").AccountID(), Amount: core.Coin, Fee: FeeAuto, Lifetime: MinTxLifetime()}

	// Kayıt yoksa çözülecek bir şey de yoktur; düğüme sorulmaz.
	if r, err := ResolvePending(downClient(t), path, nil, h, p, true); r != nil || err != nil {
		t.Fatalf("kayıt yokken: rapor %v, hata %v", r != nil, err)
	}

	send := func() *SendResult {
		t.Helper()
		q, err := prepareSynced(c, h, p, req, testNow)
		if err != nil {
			t.Fatal(err)
		}
		res, err := Send(c, k, p, q, ownHistory(t, path, k), path, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if res.SubmitErr != nil {
			t.Fatal(res.SubmitErr)
		}
		return res
	}
	res := send()
	expiry := res.Tx.ExpiryHeight
	// at düğümün ucunu tip yapar ve kaydı çözer.
	at := func(tip int64, act bool) *PendingReport {
		t.Helper()
		s.set(func(s *stubNode) { s.tip = tip })
		r, err := ResolvePending(c, path, nil, h, p, act)
		if err != nil {
			t.Fatalf("uç %d: %v", tip, err)
		}
		if r == nil || r.TipHeight != tip || r.Pending.TxID != res.TxID {
			t.Fatalf("uç %d: rapor bekleyen işlemi göstermiyor", tip)
		}
		return r
	}

	// Son kullanma yüksekliğinden önce işlem açıktır. Yalnızca bakılırsa düğüme bir şey gitmez;
	// act ile aynı işlem yeniden gönderilir.
	if r := at(expiry-1, false); r.State != PendingOpen || r.Resubmitted || s.sent() != 1 {
		t.Fatalf("bakış: durum %d, yeniden gönderim %v, düğüme giden %d", r.State, r.Resubmitted, s.sent())
	}
	// Açık işlemin kaydı kapatılmaz.
	if err := closePending(t, path, h, p, at(expiry-1, false)); err == nil || !exists(t, path) {
		t.Fatalf("açık işlemin kaydı kapatıldı: %v", err)
	}
	if r := at(expiry-1, true); r.State != PendingOpen || !r.Resubmitted || r.SubmitErr != nil || s.sent() != 2 {
		t.Fatalf("yeniden gönderim: durum %d, %v (%v), düğüme giden %d", r.State, r.Resubmitted, r.SubmitErr, s.sent())
	}
	var again core.Transaction
	s.set(func(s *stubNode) { again = s.submitted[1] })
	if again.ID() != res.TxID {
		t.Fatal("yeniden gönderilen işlem ilk işlem değil")
	}
	// Düğüm yeniden gönderimi reddederse ret raporlanır, kayıt durur.
	s.set(func(s *stubNode) { s.submit = http.StatusServiceUnavailable })
	if r := at(expiry-1, true); r.State != PendingOpen || !r.Resubmitted || !status(http.StatusServiceUnavailable)(r.SubmitErr) || !exists(t, path) {
		t.Fatalf("reddedilen yeniden gönderim: durum %d, %v (%v)", r.State, r.Resubmitted, r.SubmitErr)
	}
	s.set(func(s *stubNode) { s.submit = 0 })

	// Uç son kullanma yüksekliğine vardığında işlem sıradaki bloğa giremez ve yeniden
	// gönderilmez; ama uç onu ExpiryDepth bloktan fazla geçene kadar süresi dolmuş sayılmaz.
	for _, tip := range []int64{expiry, expiry + 1, expiry + ExpiryDepth} {
		if r := at(tip, true); r.State != PendingOpen || r.Resubmitted || s.sent() != 3 || !exists(t, path) {
			t.Fatalf("uç %d: durum %d, yeniden gönderim %v, düğüme giden %d", tip, r.State, r.Resubmitted, s.sent())
		}
	}
	// Sonraki blokta süresi dolmuştur.
	if r := at(expiry+ExpiryDepth+1, false); r.State != PendingExpired || !exists(t, path) {
		t.Fatalf("süre dolumuna bakış: durum %d", r.State)
	}
	// Süresi dolan işlem zincirde görünmüyor ama düğümün sıradaki nonce'u onu geçmişse "ödeme
	// yapılmadı" denmez (işlem sorgusunu araya giren bir sunucu yanıtlıyor ya da aynı nonce'la başka
	// bir işlem gönderilmiş olabilir): hata döner, kayıt durur.
	s.set(func(s *stubNode) { s.nonce = res.Tx.Nonce + 1 })
	for _, act := range []bool{false, true} {
		if r, err := ResolvePending(c, path, nil, h, p, act); !errors.Is(err, ErrNonceMoved) || r != nil || !exists(t, path) {
			t.Fatalf("ilerlemiş nonce (act %v): rapor %v, hata %v", act, r != nil, err)
		}
	}
	s.set(func(s *stubNode) { s.nonce = res.Tx.Nonce })
	// Düğüm işlemin yerini söyleyemiyorsa (arıza, araya giren sunucunun sayfası) sonuç bilinmez:
	// hata döner, kayıt durur.
	for _, code := range []int{http.StatusInternalServerError, http.StatusNotFound, http.StatusBadGateway} {
		s.set(func(s *stubNode) { s.txStatus = code })
		if r, err := ResolvePending(c, path, nil, h, p, true); err == nil || r != nil || !exists(t, path) {
			t.Fatalf("/transaction %d: rapor %v, hata %v", code, r != nil, err)
		}
	}
	s.set(func(s *stubNode) { s.txStatus = 0 })
	if r, err := ResolvePending(downClient(t), path, nil, h, p, true); err == nil || r != nil || !exists(t, path) {
		t.Fatalf("ulaşılamayan düğüm: rapor %v, hata %v", r != nil, err)
	}
	// Ana zincirde bulunan işlem, uç ne kadar ilerlemiş olursa olsun onaylanmıştır.
	s.set(func(s *stubNode) { s.mined[res.TxID] = expiry })
	if r := at(expiry+ExpiryDepth+1, false); r.State != PendingConfirmed || r.Height != expiry || r.Confirmations != ExpiryDepth+2 || !exists(t, path) {
		t.Fatalf("son anda onaylanmış işlem: durum %d, yükseklik %d, onay %d", r.State, r.Height, r.Confirmations)
	}
	// Son kullanma yüksekliğinden sonraki bir blokta ise olamaz: öyle diyen yanıt "onaylandı" sayılmaz
	// (olmayan yükseklik geçmişe yazılırdı), hata döner ve kayıt durur.
	s.set(func(s *stubNode) { s.mined[res.TxID] = expiry + 1 })
	for _, act := range []bool{false, true} {
		if r, err := ResolvePending(c, path, nil, h, p, act); !errors.Is(err, ErrNodeResponse) || r != nil || !exists(t, path) {
			t.Fatalf("süresinden sonraki blokta gösterilen işlem (act %v): rapor %v, hata %v", act, r != nil, err)
		}
	}
	s.set(func(s *stubNode) { delete(s.mined, res.TxID) })
	// Süresi dolan işlem yeniden gönderilmez. ResolvePending kaydı silmez: sonucu bildiren çağıran
	// kapatır (ClosePending) ve cüzdan yeniden imzalayabilir.
	r := at(expiry+ExpiryDepth+1, true)
	if r.State != PendingExpired || r.Resubmitted || !exists(t, path) || s.sent() != 3 {
		t.Fatalf("süre dolumu: durum %d, yeniden gönderim %v", r.State, r.Resubmitted)
	}
	if err := closePending(t, path, h, p, r); err != nil || exists(t, path) {
		t.Fatalf("süresi dolan işlemin kaydı kapatılamadı: %v", err)
	}
	if r, err := ResolvePending(c, path, nil, h, p, true); r != nil || err != nil {
		t.Fatalf("kayıt kapandıktan sonra: rapor %v, hata %v", r != nil, err)
	}

	// Onaylanan işlemin kaydı da aynı yolla kapatılır.
	s.set(func(s *stubNode) { s.tip = 0 })
	res = send()
	s.set(func(s *stubNode) { s.mined[res.TxID], s.nonce = 3, res.Tx.Nonce+1 })
	r = at(3, true)
	if r.State != PendingConfirmed || r.Height != 3 || r.Confirmations != 1 || r.Resubmitted || !exists(t, path) {
		t.Fatalf("onay: durum %d, yükseklik %d, onay %d", r.State, r.Height, r.Confirmations)
	}
	if err := closePending(t, path, h, p, r); err != nil || exists(t, path) {
		t.Fatalf("onaylanan işlemin kaydı kapatılamadı: %v", err)
	}

	// Okunamayan kayıt hatadır ve düğüme sorulmadan döner; kayıt silinmez.
	send()
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r, err := ResolvePending(downClient(t), path, nil, h, p, true); !errors.Is(err, ErrBadPending) || r != nil || !exists(t, path) {
		t.Fatalf("bozuk kayıt: rapor %v, hata %v", r != nil, err)
	}
}

// Sonucu bildiren süreç kaydı kapatana kadar aynı cüzdan dosyasıyla çalışan başka süreçler kaydı
// kapatıp yeni bir işlem imzalamış olabilir. Bayatlamış raporla yeni kayıt silinmez: kilit, sonucu
// belli olmayan bir işlem varken kalkardı.
func TestClosePendingRace(t *testing.T) {
	k := testKey(t, "regtest")
	h, p := testHeader(k), core.RegtestParams
	s := newStubNode()
	c := serve(t, s)
	path := newPendingPath(t)
	first, second := signedTx(t, k, 1), signedTx(t, k, 2)
	if err := SavePending(path, p, "", &first, testNow); err != nil {
		t.Fatal(err)
	}
	s.set(func(s *stubNode) { s.tip, s.mined[first.ID()] = 10, 10 })
	r, err := ResolvePending(c, path, nil, h, p, true)
	if err != nil || r == nil || r.State != PendingConfirmed || !exists(t, path) {
		t.Fatalf("onaylanmış işlem: rapor %v, hata %v", r != nil, err)
	}

	// Kaydın yerini ikinci işlemin kaydı almış: kapatılmaz.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := SavePending(path, p, "", &second, testNow); err != nil {
		t.Fatal(err)
	}
	if err := closePending(t, path, h, p, r); !errors.Is(err, ErrPendingChanged) {
		t.Fatalf("değişen kayıt: %v", err)
	}
	if pend, err := LoadPending(path, h, p); err != nil || pend == nil || pend.TxID != second.ID() {
		t.Fatalf("yeni işlemin kaydı yerinde değil: %v", err)
	}

	// Kayıt bu arada başka bir süreçte kapandıysa silinecek bir şey kalmamıştır; hata değildir.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := closePending(t, path, h, p, r); err != nil || exists(t, path) {
		t.Fatalf("kapanmış kayıt: %v", err)
	}
}

// Gerçek düğümle uçtan uca: gönderim, açık işlem, onay.
func TestSendCycle(t *testing.T) {
	n := newTestNode(t)
	k, to, miner := testKey(t, "regtest"), testKey(t, "regtest").AccountID(), testKey(t, "regtest").AccountID()
	h, p := testHeader(k), core.RegtestParams
	n.fund(k.AccountID())
	tip, funds, amount := 1+p.CoinbaseMaturity, 50*core.Coin, 7*core.Coin
	path := newPendingPath(t)
	req := SendRequest{Receiver: to, Amount: amount, Fee: FeeAuto}

	q, err := prepareSynced(n.client(), h, p, req, testNow)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Send(n.client(), k, p, q, ownHistory(t, path, k), path, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if res.SubmitErr != nil || n.pooled() != 1 {
		t.Fatalf("gönderim: %v, havuzda %d işlem", res.SubmitErr, n.pooled())
	}

	// Açık: düğüm işlemi havuzunda tutuyor. Yeniden gönderim "zaten havuzda" yanıtı alır, ikinci
	// işlem doğmaz.
	r, err := ResolvePending(n.client(), path, nil, h, p, true)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != PendingOpen || r.TipHeight != tip || !r.Resubmitted || !status(http.StatusConflict)(r.SubmitErr) || n.pooled() != 1 {
		t.Fatalf("açık işlem: durum %d, yeniden gönderim %v (%v), havuzda %d işlem", r.State, r.Resubmitted, r.SubmitErr, n.pooled())
	}
	// Düğümün havuzunda bu adresten işlem beklerken yeni özet kurulmaz; elde kalmış bir özetle de
	// ikinci işlem imzalanmaz: kayıt açık.
	if _, err := prepareSynced(n.client(), h, p, req, testNow); !errors.Is(err, ErrPoolBusy) {
		t.Fatalf("havuzda işlem varken ikinci özet: %v", err)
	}
	if _, err := Send(n.client(), k, p, q, ownHistory(t, path, k), path, testNow); !errors.Is(err, ErrPendingExists) {
		t.Fatalf("ikinci gönderim: %v", err)
	}
	if n.pooled() != 1 {
		t.Fatalf("havuzda %d işlem", n.pooled())
	}

	// Onay: ResolvePending kaydı silmez; sonucu bildiren çağıran kapatır.
	n.mine(1, miner)
	r, err = ResolvePending(n.client(), path, nil, h, p, false)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != PendingConfirmed || r.Height != tip+1 || r.Confirmations != 1 || !exists(t, path) {
		t.Fatalf("onaya bakış: durum %d, yükseklik %d, onay %d", r.State, r.Height, r.Confirmations)
	}
	n.mine(2, miner)
	r, err = ResolvePending(n.client(), path, nil, h, p, true)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != PendingConfirmed || r.Height != tip+1 || r.Confirmations != 3 || r.TipHeight != tip+3 || !exists(t, path) {
		t.Fatalf("onay: durum %d, yükseklik %d, onay %d", r.State, r.Height, r.Confirmations)
	}
	if err := closePending(t, path, h, p, r); err != nil || exists(t, path) {
		t.Fatalf("onaylanan işlemin kaydı kapatılamadı: %v", err)
	}
	if got := n.balance(to); got != amount {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
	if got := n.balance(k.AccountID()); got != funds-amount-core.MempoolMinFee {
		t.Fatalf("gönderenin bakiyesi %d", got)
	}
	if r, err := ResolvePending(n.client(), path, nil, h, p, true); r != nil || err != nil {
		t.Fatalf("kayıt kapandıktan sonra: rapor %v, hata %v", r != nil, err)
	}
	// Havuz boşaldı ve kapatılan kaydın sonucu geçmişe yazıldı: cüzdanın sayacı bir ilerledi, düğümün
	// sıradaki nonce'unu tutuyor ve cüzdan yeni işlem hazırlayabilir.
	hist := loadHistory(t, path, h, p)
	rec, ok := hist.Record(res.TxID)
	if !ok || rec.Outcome != OutcomeConfirmed || rec.Height != tip+1 || rec.Nonce != 1 || rec.Receiver != to || rec.Amount != amount ||
		rec.Source != SourceClose || hist.NextNonce() != 2 || hist.Len() != 1 {
		t.Fatalf("kapatılan kaydın geçmişi: %+v, sayaç %d", rec, hist.NextNonce())
	}
	if q, err := Prepare(n.client(), h, p, req, hist.NextNonce(), testNow); err != nil || q.Tx.Nonce != 2 {
		t.Fatalf("onaydan sonraki özet: %v", err)
	}
	// Sayacı düğümün gerisinde kalan cüzdan (ör. geçmişi olmayan kopya) imzalamaz.
	if _, err := Prepare(n.client(), h, p, req, 1, testNow); !errors.Is(err, ErrNonceMismatch) {
		t.Fatalf("geride kalmış sayaçla özet: %v", err)
	}
}

// Gönderimin yanıtı alınamazsa işlem "olmadı" sayılmaz: kayıt durur, yeni işlem imzalanmaz, aynı
// işlem yeniden gönderilir ve ödeme bir kez yapılır.
func TestSendLostReply(t *testing.T) {
	n := newTestNode(t)
	k, to, miner := testKey(t, "regtest"), testKey(t, "regtest").AccountID(), testKey(t, "regtest").AccountID()
	h, p := testHeader(k), core.RegtestParams
	n.fund(k.AccountID())
	path := newPendingPath(t)

	q, err := prepareSynced(n.client(), h, p, SendRequest{Receiver: to, Amount: core.Coin, Fee: FeeAuto}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	// Ulaşılamayan düğümle hiçbir şey imzalanmaz: imzadan önce düğüme yeniden sorulur.
	if _, err := Send(downClient(t), k, p, q, ownHistory(t, path, k), path, testNow); err == nil || exists(t, path) {
		t.Fatalf("ulaşılamayan düğümle imza: %v, kayıt var: %v", err, exists(t, path))
	}
	// İmzadan sonra, gönderim sırasında kesilen bağlantı.
	res, err := Send(dropTx(t, n.handler()), k, p, q, ownHistory(t, path, k), path, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if res.SubmitErr == nil || n.pooled() != 0 {
		t.Fatalf("ulaşılamayan düğüme gönderim: %v, havuzda %d işlem", res.SubmitErr, n.pooled())
	}
	if _, err := Send(n.client(), k, p, q, ownHistory(t, path, k), path, testNow); !errors.Is(err, ErrPendingExists) || n.pooled() != 0 {
		t.Fatalf("ikinci gönderim: %v, havuzda %d işlem", err, n.pooled())
	}

	r, err := ResolvePending(n.client(), path, nil, h, p, true)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != PendingOpen || !r.Resubmitted || r.SubmitErr != nil || n.pooled() != 1 {
		t.Fatalf("yeniden gönderim: durum %d, %v (%v), havuzda %d işlem", r.State, r.Resubmitted, r.SubmitErr, n.pooled())
	}
	// Cüzdanın kayıtsız bir kopyası (ör. yedek kodundan başka bir dosyaya geri getirilen cüzdan)
	// aynı ödemeyi yeniden imzalayamaz: düğümün havuzunda bu adresten bekleyen işlem var.
	if _, err := prepareSynced(n.client(), h, p, SendRequest{Receiver: to, Amount: core.Coin, Fee: FeeAuto}, testNow); !errors.Is(err, ErrPoolBusy) {
		t.Fatalf("havuzda işlem varken kayıtsız kopyadan özet: %v", err)
	}
	n.mine(1, miner)
	r, err = ResolvePending(n.client(), path, nil, h, p, true)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != PendingConfirmed || r.Pending.TxID != res.TxID {
		t.Fatalf("onay: durum %d", r.State)
	}
	if got := n.balance(to); got != core.Coin {
		t.Fatalf("alıcının bakiyesi %d: ödeme bir kez yapılmalıydı", got)
	}
}

// Onaylanmayan işlem, düğümün gerçek havuzu ve zinciriyle: uç son kullanma yüksekliğini
// ExpiryDepth bloktan fazla geçene kadar cüzdan kilitlidir, sonra kayıt kapatılır ve aynı nonce
// ile yeni işlem imzalanır.
func TestSendExpiry(t *testing.T) {
	n := newTestNode(t)
	k, to, miner := testKey(t, "regtest"), testKey(t, "regtest").AccountID(), testKey(t, "regtest").AccountID()
	h, p := testHeader(k), core.RegtestParams
	n.fund(k.AccountID())
	tip := 1 + p.CoinbaseMaturity
	path := newPendingPath(t)
	send := func() *SendResult {
		t.Helper()
		q, err := prepareSynced(n.client(), h, p, SendRequest{Receiver: to, Amount: core.Coin, Fee: FeeAuto, Lifetime: MinTxLifetime()}, testNow)
		if err != nil {
			t.Fatal(err)
		}
		res, err := Send(n.client(), k, p, q, ownHistory(t, path, k), path, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if res.SubmitErr != nil {
			t.Fatal(res.SubmitErr)
		}
		return res
	}
	// idle havuzdaki işlemi almayan madencilerin kazdığı blokları ekler.
	idle := func(count int64) {
		t.Helper()
		for i := int64(0); i < count; i++ {
			if _, err := n.bc.AddBlock(nil, miner); err != nil {
				t.Fatal(err)
			}
		}
	}
	resolve := func(act bool) *PendingReport {
		t.Helper()
		r, err := ResolvePending(n.client(), path, nil, h, p, act)
		if err != nil {
			t.Fatal(err)
		}
		if r == nil {
			t.Fatal("bekleyen işlem kaydı yok")
		}
		return r
	}

	first := send()
	expiry := first.Tx.ExpiryHeight
	if expiry != tip+MinTxLifetime() {
		t.Fatalf("son kullanma yüksekliği %d", expiry)
	}
	// Uç son kullanma yüksekliğinin bir altında: işlem sıradaki bloğa girebilir, düğüm onu hâlâ
	// havuzunda tutar.
	idle(expiry - 1 - tip)
	if r := resolve(true); r.State != PendingOpen || r.TipHeight != expiry-1 || !r.Resubmitted || !status(http.StatusConflict)(r.SubmitErr) || n.pooled() != 1 {
		t.Fatalf("son blokta: durum %d, uç %d, yeniden gönderim %v (%v), havuzda %d işlem", r.State, r.TipHeight, r.Resubmitted, r.SubmitErr, n.pooled())
	}
	// Uç son kullanma yüksekliğinde: düğüm işlemi havuzundan düşürür, cüzdan yeniden göndermez.
	idle(1)
	if r := resolve(true); r.State != PendingOpen || r.Resubmitted || n.pooled() != 0 {
		t.Fatalf("son kullanma yüksekliğinde: durum %d, yeniden gönderim %v, havuzda %d işlem", r.State, r.Resubmitted, n.pooled())
	}
	idle(ExpiryDepth)
	if r := resolve(true); r.State != PendingOpen || r.TipHeight != expiry+ExpiryDepth || !exists(t, path) {
		t.Fatalf("pay dolmadan: durum %d, uç %d", r.State, r.TipHeight)
	}
	idle(1)
	r := resolve(true)
	if r.State != PendingExpired || r.Resubmitted || !exists(t, path) {
		t.Fatalf("süre dolumu: durum %d, yeniden gönderim %v", r.State, r.Resubmitted)
	}
	if err := closePending(t, path, h, p, r); err != nil || exists(t, path) {
		t.Fatalf("süresi dolan işlemin kaydı kapatılamadı: %v", err)
	}
	if got := n.balance(to); got != 0 {
		t.Fatalf("süresi dolan işlemden sonra alıcının bakiyesi %d", got)
	}

	// Ödeme yapılmadı: aynı nonce ile yeniden imzalanır ve bu kez onaylanır.
	second := send()
	if second.Tx.Nonce != first.Tx.Nonce || second.TxID == first.TxID {
		t.Fatalf("yeni işlem: nonce %d (ilki %d)", second.Tx.Nonce, first.Tx.Nonce)
	}
	n.mine(1, miner)
	if r := resolve(true); r.State != PendingConfirmed || r.Pending.TxID != second.TxID {
		t.Fatalf("yeni işlemin onayı: durum %d", r.State)
	}
	if got := n.balance(to); got != core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
}
