package network

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"quantum-bitcoin/address"
	"quantum-bitcoin/apitx"
	"quantum-bitcoin/core"
	"quantum-bitcoin/crypto"
)

// addrOf hesap kimliğini sınama ağının (regtest) adres metniyle yazar.
func addrOf(t *testing.T, id string) string {
	t.Helper()
	text, err := address.Encode(core.RegtestParams.Name, id)
	if err != nil {
		t.Fatalf("%q adrese çevrilemedi: %v", id, err)
	}
	return string(text)
}

// apiBody işlemi POST /tx'in beklediği görünümle (adres metni) JSON'a yazar.
func apiBody(t *testing.T, tx core.Transaction) []byte {
	t.Helper()
	view, err := apitx.FromCore(core.RegtestParams.Name, &tx)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// accountIDInJSON bir JSON yanıtında dizge değeri olarak yazılmış hesap kimliğini arar.
var accountIDInJSON = regexp.MustCompile(`"01[0-9a-f]{64}"`)

// addressAPIFixture bir gönderimi içeren bloğu olan zincir ve havuzu açık API'dir. Oran sınırı
// sunucu başınadır: get her isteği taze bir sunucuya gönderir, istek sayısı sınıra takılmaz.
type addressAPIFixture struct {
	bc      *core.Blockchain
	ps      *P2PServer
	from    *crypto.KeyPair
	tx      core.Transaction // from → to, zincirde
	blk     *core.Block
	pending core.Transaction // from → to, havuzda
}

func newAddressAPIFixture(t *testing.T) *addressAPIFixture {
	t.Helper()
	bc := newChain(t)
	from := fundKey(t, bc)
	ps := NewP2PServer(":0", bc)
	tx := policyTx(t, ps.Mempool, from, 7)
	if _, err := ps.Mempool.Add(tx); err != nil {
		t.Fatal(err)
	}
	txs, err := ps.Mempool.Select(core.MaxTxPerBlock)
	if err != nil || len(txs) != 1 {
		t.Fatalf("havuz seçimi: %d %v", len(txs), err)
	}
	blk, err := bc.AddBlock(txs, minerAddr(t))
	if err != nil {
		t.Fatal(err)
	}
	pending := policyTx(t, ps.Mempool, from, 9)
	return &addressAPIFixture{bc: bc, ps: ps, from: from, tx: tx, blk: blk, pending: pending}
}

// handler zinciri ve havuzu sunan taze bir API sunucusudur (kendi oran sınırıyla).
func (f *addressAPIFixture) handler() http.Handler {
	api := NewAPIServer(":0", f.bc)
	api.Mempool = f.ps.Mempool
	return api.Handler()
}

func (f *addressAPIFixture) get(t *testing.T, url string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	f.handler().ServeHTTP(rec, httptest.NewRequest("GET", url, nil))
	return rec.Code, rec.Body.String()
}

// address parametresi yalnızca düğümün ağının adres metnini kabul eder. Hesap kimliği (zincirdeki
// ad), eski biçim, başka ağın adresi ve yazımı bozuk adres 400 ile, nedeniyle reddedilir; büyük
// harfli yazım kabul edilir ve yanıtta adres kanonik (küçük harf) yazılır.
func TestAddressParamAcceptsOnlyThisNetworksAddress(t *testing.T) {
	f := newAddressAPIFixture(t)
	id := f.from.AccountID
	good := addrOf(t, id)
	testnet, err := address.Encode("testnet", id)
	if err != nil {
		t.Fatal(err)
	}
	mainnet, err := address.Encode("mainnet", id)
	if err != nil {
		t.Fatal(err)
	}
	last := good[len(good)-1]
	typo := good[:len(good)-1] + "q"
	if last == 'q' {
		typo = good[:len(good)-1] + "p"
	}
	bad := []struct {
		name, value, reason string
	}{
		{"hesap kimliği", id, "geçersiz adres"},
		{"eski biçim", "QBTC" + strings.Repeat("0", 40), "geçersiz adres"},
		{"testnet adresi", string(testnet), "başka bir ağa ait"},
		{"mainnet adresi", string(mainnet), "başka bir ağa ait"},
		{"bozuk sağlama", typo, "geçersiz adres"},
		{"karışık harf", strings.ToUpper(good[:10]) + good[10:], "geçersiz adres"},
		{"sonunda boşluk", good + "%20", "geçersiz adres"},
		{"başında boşluk", "%20" + good, "geçersiz adres"},
		{"sonunda yeni satır", good + "%0A", "geçersiz adres"},
		{"bir karakter eksik", good[:len(good)-1], "geçersiz adres"},
		{"bir karakter fazla", good + "q", "geçersiz adres"},
		{"önek yok", good[strings.IndexByte(good, '1')+1:], "geçersiz adres"},
		{"boş", "", "geçersiz veya eksik"},
		{"coinbase sabiti", core.CoinbaseSender, "geçersiz adres"},
	}
	for _, path := range []string{"/balance", "/history", "/txpolicy"} {
		for _, c := range bad {
			code, body := f.get(t, path+"?address="+c.value)
			if code != http.StatusBadRequest || !strings.Contains(body, c.reason) {
				t.Errorf("%s %s: %d %s, beklenen 400 ve %q", path, c.name, code, strings.TrimSpace(body), c.reason)
			}
			// Ret girdiyi geri yazmaz (neden address paketinin kendi metnidir).
			// Yanıtta aranan, düğümün gördüğü (kaçışı çözülmüş) metnin kendisidir.
			sent, err := url.QueryUnescape(c.value)
			if err != nil {
				t.Fatal(err)
			}
			if sent = strings.TrimSpace(sent); sent != "" && strings.Contains(body, sent) {
				t.Errorf("%s %s: ret girdiyi geri yazıyor: %s", path, c.name, body)
			}
		}
		if code, _ := f.get(t, path); code != http.StatusBadRequest {
			t.Errorf("%s parametresiz: %d", path, code)
		}
		for name, value := range map[string]string{"küçük harf": good, "büyük harf": strings.ToUpper(good)} {
			code, body := f.get(t, path+"?address="+value)
			var got struct {
				Address string `json:"address"`
			}
			if code != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil || got.Address != good {
				t.Errorf("%s %s: %d, address %q, beklenen %q", path, name, code, got.Address, good)
			}
		}
	}
}

// Büyük harfli adresle sorulan bakiye, küçük harfli adresle sorulanla aynı hesabındır.
func TestAddressParamCaseIsSameAccount(t *testing.T) {
	f := newAddressAPIFixture(t)
	good := addrOf(t, f.from.AccountID)
	_, lower := f.get(t, "/balance?address="+good)
	_, upper := f.get(t, "/balance?address="+strings.ToUpper(good))
	want, err := f.bc.GetBalance(f.from.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Balance int64 `json:"balance"`
	}
	if lower != upper || json.Unmarshal([]byte(lower), &got) != nil || got.Balance != want || want == 0 {
		t.Fatalf("bakiye %d, beklenen %d; yanıtlar aynı mı: %v", got.Balance, want, lower == upper)
	}
}

// POST /tx işlemi adres metniyle alır. Hesap kimliği taşıyan gövde (zincirdeki biçim), başka ağın
// adresi ve bozuk adres havuza varmadan 400 ile reddedilir; büyük harfli adresler aynı işlemdir.
func TestSubmitTxTakesAddresses(t *testing.T) {
	f := newAddressAPIFixture(t)
	tx := f.pending
	post := func(body []byte) (int, string) {
		rec := postTx(f.handler(), body)
		return rec.Code, rec.Body.String()
	}
	edit := func(change func(v *apitx.Tx)) []byte {
		view, err := apitx.FromCore(core.RegtestParams.Name, &tx)
		if err != nil {
			t.Fatal(err)
		}
		change(&view)
		body, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	foreign := func(network, id string) string {
		text, err := address.Encode(network, id)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	raw, err := json.Marshal(tx) // zincirdeki biçim: gönderen ve alıcı hesap kimliği
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		body   []byte
		reason string
	}{
		{"hesap kimlikli gövde", raw, "gönderen çevrilemedi"},
		{"alıcı hesap kimliği", edit(func(v *apitx.Tx) { v.Receiver = tx.Receiver }), "alıcı çevrilemedi"},
		{"gönderen hesap kimliği", edit(func(v *apitx.Tx) { v.Sender = tx.Sender }), "gönderen çevrilemedi"},
		{"alıcı testnet adresi", edit(func(v *apitx.Tx) { v.Receiver = foreign("testnet", tx.Receiver) }), "başka bir ağa ait"},
		{"gönderen mainnet adresi", edit(func(v *apitx.Tx) { v.Sender = foreign("mainnet", tx.Sender) }), "başka bir ağa ait"},
		{"alıcı eski biçim", edit(func(v *apitx.Tx) { v.Receiver = "QBTC" + strings.Repeat("0", 40) }), "alıcı çevrilemedi"},
		{"alıcı boş", edit(func(v *apitx.Tx) { v.Receiver = "" }), "alıcı çevrilemedi"},
		{"alıcı kesik", edit(func(v *apitx.Tx) { v.Receiver = v.Receiver[:len(v.Receiver)-1] }), "alıcı çevrilemedi"},
	} {
		code, body := post(c.body)
		if code != http.StatusBadRequest || !strings.Contains(body, c.reason) {
			t.Errorf("%s: %d %s, beklenen 400 ve %q", c.name, code, strings.TrimSpace(body), c.reason)
		}
		// Ret gövdedeki gönderen ve alıcıyı geri yazmaz.
		var sent struct{ Sender, Receiver string }
		if err := json.Unmarshal(c.body, &sent); err != nil {
			t.Fatal(err)
		}
		for _, v := range []string{sent.Sender, sent.Receiver} {
			if v != "" && strings.Contains(body, v) {
				t.Errorf("%s: ret girdiyi geri yazıyor: %s", c.name, body)
			}
		}
	}
	// Coinbase sabiti yalnızca coinbase işaretiyle çevrilmeden geçer; öyle bir işlemi de havuz almaz.
	// İşaretsiz gövdede sabit bir adres değildir.
	if code, body := post(edit(func(v *apitx.Tx) { v.Sender = core.CoinbaseSender })); code != http.StatusBadRequest || !strings.Contains(body, "gönderen çevrilemedi") {
		t.Errorf("coinbase sabiti gönderen: %d %s", code, body)
	}
	if code, body := post(edit(func(v *apitx.Tx) { v.Sender, v.IsCoinbase = core.CoinbaseSender, true })); code != http.StatusBadRequest ||
		!strings.Contains(body, core.ErrUnexpectedCoinbase.Error()) {
		t.Errorf("coinbase görünümü: %d %s", code, body)
	}
	if code, body := post(edit(func(v *apitx.Tx) { v.Commitment = []byte{1} })); code != http.StatusBadRequest ||
		!strings.Contains(body, core.ErrUnexpectedCommit.Error()) {
		t.Errorf("taahhütlü işlem: %d %s", code, body)
	}
	if n := mempoolLen(t, f.ps.Mempool); n != 0 {
		t.Fatalf("reddedilen gövdeler havuza girdi: %d işlem", n)
	}
	// Alıcısı başka bir hesabın geçerli adresiyle değiştirilen işlem çevrilir ama imzası tutmaz:
	// imza adres metnini değil hesap kimliğini taşıyan gövdenin üzerindedir.
	other := addrOf(t, minerAddr(t))
	if code, body := post(edit(func(v *apitx.Tx) { v.Receiver = other })); code != http.StatusBadRequest || !strings.Contains(body, core.ErrBadSignature.Error()) {
		t.Fatalf("alıcısı değiştirilen işlem: %d %s", code, body)
	}
	// Büyük harfli adresler aynı hesaplardır: işlem aynı kimlikle kabul edilir.
	code, body := post(edit(func(v *apitx.Tx) { v.Sender, v.Receiver = strings.ToUpper(v.Sender), strings.ToUpper(v.Receiver) }))
	var res struct {
		TxID string `json:"txid"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &res) != nil || res.TxID != tx.ID() {
		t.Fatalf("büyük harfli adresli işlem: %d %s, beklenen kimlik %s", code, body, tx.ID())
	}
	if code, _ := post(apiBody(t, tx)); code != http.StatusConflict {
		t.Fatalf("aynı işlem küçük harfli adresle yeniden: %d, beklenen 409", code)
	}
	// Havuza giren, zincirdeki biçimiyle (hesap kimlikleri) aynı işlemdir.
	pool, err := f.ps.Mempool.Select(core.MaxTxPerBlock)
	if err != nil || len(pool) != 1 || pool[0].ID() != tx.ID() || pool[0].Sender != tx.Sender || pool[0].Receiver != tx.Receiver {
		t.Fatalf("havuzdaki işlem beklenen değil: %d %v", len(pool), err)
	}
}

// API yanıtlarında hesaplar adres metniyle görünür: hiçbir yanıt bir hesap kimliğini dizge olarak
// taşımaz. Tek istisna /merkleproof'un body alanıdır; orada kanonik gövdenin içinde, hex içinde
// hex olarak durur.
func TestAPIResponsesShowAddressesNotAccountIDs(t *testing.T) {
	f := newAddressAPIFixture(t)
	if _, err := f.ps.Mempool.Add(f.pending); err != nil { // bekleyen tutarlar da görünsün
		t.Fatal(err)
	}
	from, to := addrOf(t, f.from.AccountID), addrOf(t, f.tx.Receiver)
	miner := addrOf(t, f.blk.Transactions[0].Receiver)
	urls := []string{
		"/balance?address=" + from,
		"/balance?address=" + to,
		"/balance?address=" + miner,
		"/history?address=" + from,
		"/history?address=" + to,
		"/history?address=" + miner,
		"/txpolicy?address=" + from,
		"/latestblock",
		"/block?hash=" + f.blk.Hash,
		fmt.Sprintf("/block?height=%d", f.blk.Index),
		"/block?hash=" + f.blk.Hash + "&txid=" + f.tx.ID(),
		"/block?height=0",
		"/transaction?id=" + f.tx.ID(),
		"/transaction?id=" + f.blk.Transactions[0].ID(),
		"/header",
		"/headers?from=0",
		"/confirmations?hash=" + f.blk.Hash,
		"/mininginfo",
		"/merkleproof?id=" + f.tx.ID(),
	}
	bodies := map[string]string{}
	for _, url := range urls {
		code, body := f.get(t, url)
		if code != http.StatusOK {
			t.Fatalf("%s = %d %s", url, code, body)
		}
		if m := accountIDInJSON.FindString(body); m != "" {
			t.Errorf("%s yanıtında hesap kimliği var: %s", url, m)
		}
		for _, id := range []string{f.from.AccountID, f.tx.Receiver, f.blk.Transactions[0].Receiver} {
			if strings.Contains(body, id) {
				t.Errorf("%s yanıtında hesap kimliği %s geçiyor", url, id)
			}
		}
		bodies[url] = body
	}
	// Sınamanın kendisi: desen gerçek bir kimliği yakalar.
	if raw, err := json.Marshal(f.tx); err != nil || !accountIDInJSON.Match(raw) {
		t.Fatalf("desen zincirdeki işlemin kimliklerini yakalamıyor (%v)", err)
	}

	// Adresler doğru yerlerde ve doğru hesaplarındır.
	var page struct {
		Transactions []struct {
			TxID string `json:"txid"`
			apitx.Tx
		} `json:"transactions"`
	}
	if err := json.Unmarshal([]byte(bodies["/block?hash="+f.blk.Hash]), &page); err != nil || len(page.Transactions) != 2 {
		t.Fatalf("blok sayfası: %d işlem, %v", len(page.Transactions), err)
	}
	cb, pay := page.Transactions[0], page.Transactions[1]
	if !cb.IsCoinbase || cb.Sender != core.CoinbaseSender || cb.Receiver != miner {
		t.Errorf("coinbase görünümü: gönderen %q alıcı %q, beklenen %q ve %q", cb.Sender, cb.Receiver, core.CoinbaseSender, miner)
	}
	if pay.Sender != from || pay.Receiver != to {
		t.Errorf("ödeme görünümü: %q → %q, beklenen %q → %q", pay.Sender, pay.Receiver, from, to)
	}
	// Görünüm geri çevrilince zincirdeki işlemin kendisidir (kimlik ve imza tutar).
	for i, v := range page.Transactions {
		back, err := v.Tx.ToCore(core.RegtestParams.Name)
		if err != nil || back.ID() != v.TxID || back.ID() != f.blk.Transactions[i].ID() {
			t.Errorf("işlem %d görünümden geri çevrilemedi ya da kimliği tutmuyor: %v", i, err)
		}
	}
	var single struct {
		Transaction apitx.Tx `json:"transaction"`
	}
	if err := json.Unmarshal([]byte(bodies["/transaction?id="+f.tx.ID()]), &single); err != nil ||
		single.Transaction.Sender != from || single.Transaction.Receiver != to {
		t.Errorf("/transaction: %q → %q (%v)", single.Transaction.Sender, single.Transaction.Receiver, err)
	}
	var hist historyResp
	if err := json.Unmarshal([]byte(bodies["/history?address="+from]), &hist); err != nil || hist.Address != from || len(hist.Transactions) != 2 {
		t.Fatalf("/history gönderen: %+v (%v)", hist, err)
	}
	if out, in := hist.Transactions[0], hist.Transactions[1]; out.Direction != "out" || out.Counterparty != to ||
		!in.Coinbase || in.Counterparty != core.CoinbaseSender {
		t.Errorf("/history gönderen kayıtları: %+v", hist.Transactions)
	}
	hist = historyResp{}
	if err := json.Unmarshal([]byte(bodies["/history?address="+to]), &hist); err != nil || len(hist.Transactions) != 1 ||
		hist.Transactions[0].Counterparty != from || hist.Transactions[0].Coinbase {
		t.Errorf("/history alıcı: %+v (%v)", hist, err)
	}

	// /merkleproof gövdesi çevrilmez: içindeki gönderen ve alıcı hesap kimliğidir ve istemci
	// kimliği o baytlardan hesaplar.
	var proof struct {
		Body        string `json:"body"`
		WitnessHash string `json:"witness_hash"`
	}
	if err := json.Unmarshal([]byte(bodies["/merkleproof?id="+f.tx.ID()]), &proof); err != nil {
		t.Fatal(err)
	}
	body, err := hex.DecodeString(proof.Body)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := core.DecodeTxBody(body)
	if err != nil || decoded.Sender != f.from.AccountID || decoded.Receiver != f.tx.Receiver {
		t.Fatalf("kanıt gövdesi: %+v (%v)", decoded, err)
	}
	var wit [32]byte
	if n, err := hex.Decode(wit[:], []byte(proof.WitnessHash)); err != nil || n != 32 {
		t.Fatalf("tanık özeti: %v", err)
	}
	if id := core.TxIDFromParts(body, wit); hex.EncodeToString(id[:]) != f.tx.ID() {
		t.Fatalf("gövdeden hesaplanan kimlik %x, beklenen %s", id, f.tx.ID())
	}
	if text, err := address.Encode(core.RegtestParams.Name, decoded.Receiver); err != nil || string(text) != to {
		t.Fatalf("gövdedeki alıcının adresi %q, beklenen %q (%v)", text, to, err)
	}
}
