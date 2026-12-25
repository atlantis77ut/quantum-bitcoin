package wallet

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"quantum-bitcoin/address"
	"quantum-bitcoin/apitx"
	"quantum-bitcoin/core"
	"quantum-bitcoin/network"
)

// testNode sınamaların düğümüdür: regtest zinciri ve işlem havuzu, düğümün gerçek HTTP API'siyle
// sunulur.
type testNode struct {
	t  *testing.T
	bc *core.Blockchain
	mp *core.Mempool
}

func newTestNode(t *testing.T) *testNode {
	t.Helper()
	bc, err := core.NewBlockchain(t.TempDir(), core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bc.Close() })
	return &testNode{t: t, bc: bc, mp: core.NewMempool(bc)}
}

// client düğümün API'sini yeni bir HTTP sunucusunda açar ve ona bağlı istemciyi döndürür. Her
// sunucunun kendi istek sınırlayıcısı vardır; sınamalar düğümün istek sınırına takılmaz.
func (n *testNode) client() *Client {
	n.t.Helper()
	return serve(n.t, n.handler())
}

// handler düğümün API'sini yeni bir sunucu nesnesiyle (kendi istek sınırlayıcısıyla) döndürür.
func (n *testNode) handler() http.Handler {
	api := network.NewAPIServer(":0", n.bc)
	api.Mempool = n.mp
	return api.Handler()
}

// mine havuzdaki işlemleri alarak count blok kazar; ödüller miner hesabına gider. Düğümün içi
// (zincir, havuz) hesap kimliğiyle çalışır: mine, fund ve balance kimlik alır; adres metni yalnızca
// cüzdan ile düğümün API'si arasında geçer.
func (n *testNode) mine(count int, miner string) {
	n.t.Helper()
	for i := 0; i < count; i++ {
		txs, err := n.mp.Select(core.MaxTxPerBlock)
		if err != nil {
			n.t.Fatal(err)
		}
		if _, err := n.bc.AddBlock(txs, miner); err != nil {
			n.t.Fatal(err)
		}
	}
}

// fund id hesabına harcanabilir bir kazım ödülü (regtest'te 50 KUANTBTC) kazandırır.
func (n *testNode) fund(id string) {
	n.t.Helper()
	n.mine(1, id)
	n.mine(int(core.RegtestParams.CoinbaseMaturity), testKey(n.t, "regtest").AccountID())
}

// pooled havuzda bekleyen işlem sayısıdır.
func (n *testNode) pooled() int {
	n.t.Helper()
	count, err := n.mp.Len()
	if err != nil {
		n.t.Fatal(err)
	}
	return count
}

// balance id hesabının onaylı bakiyesidir.
func (n *testNode) balance(id string) int64 {
	n.t.Helper()
	bal, err := n.bc.GetBalance(id)
	if err != nil {
		n.t.Fatal(err)
	}
	return bal
}

// serve h'yi sunan bir sınama sunucusu açar ve ona bağlı istemciyi döndürür.
func serve(t *testing.T, h http.Handler) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := NewClient(srv.URL, false)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// downClient kimsenin dinlemediği bir adrese bağlı istemcidir: her isteği bağlantı hatasıyla biter.
func downClient(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c, err := NewClient(url, false)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func testHeader(k *Key) Header {
	return Header{Network: k.Network(), Address: k.Address(), AccountID: k.AccountID()}
}

// headerOn k'nin hesabını network ağının cüzdanı gibi gösteren başlıktır: aynı hesap kimliği, o
// ağın önekiyle yazılmış adres (başka ağın cüzdanı durumlarını kurmak için).
func headerOn(t *testing.T, network string, k *Key) Header {
	t.Helper()
	text, err := address.Encode(network, k.AccountID())
	if err != nil {
		t.Fatal(err)
	}
	return Header{Network: network, Address: text, AccountID: k.AccountID()}
}

// stubNode yanıtlarını sınamanın belirlediği sahte düğümdür: gerçek düğümün yalnızca saldırı
// altında ya da arızada söyleyeceği şeyleri (ileri bir uç, yüksek ücret, tutarsız yanıt)
// söyletmek ve sınır yüksekliklerini tek tek denemek için.
type stubNode struct {
	mu sync.Mutex

	tip       int64
	nonce     uint64
	minFee    int64
	minExpiry int64              // uçtan kaç blok sonrası kabul edilir (düğümün marjı)
	spendable int64              // negatifse spendable alanı gönderilmez
	poolOut   int64              // /balance'ın bildirdiği, havuzda bekleyen giden tutar
	address   string             // doluysa yanıtlardaki adres (tutarsız yanıt için)
	mined     map[string]int64   // ana zincirdeki işlemler: kimlik → yükseklik
	txStatus  int                // 0 değilse /transaction bu durumu düz metinle döndürür
	submit    int                // 0 değilse POST /tx bu durumla reddedilir
	submitID  string             // doluysa POST /tx bu kimliği döndürür
	submitted []core.Transaction // gönderilen işlemler, zincirdeki biçimiyle (hesap kimlikleri)
	views     []apitx.Tx         // aynı işlemler, cüzdanın gönderdiği biçimiyle (adres metni)

	// Uzlaştırma sınamaları için: adres geçmişi ve zincirdeki işlemlerin kendisi.
	txs       map[string]core.Transaction // /transaction'ın gösterdiği işlemler: kimlik → işlem
	history   []HistoryEntry              // /history'nin kayıtları, yeniden eskiye
	pageSize  int                         // /history sayfa boyu; 0 ise düğümün en büyük sayfası
	stuck     bool                        // /history imleci dikkate almaz: her istekte en yeni sayfayı verir
	tipHashes []string                    // doluysa /history istekleri sırayla bu uç özetlerini bildirir (sonuncusu yinelenir)
	pages     int                         // yanıtlanan /history isteği sayısı
	txReads   int                         // yanıtlanan /transaction isteği sayısı
	onRequest func(s *stubNode, path string)
}

func newStubNode() *stubNode {
	return &stubNode{nonce: 1, minFee: core.MempoolMinFee, minExpiry: core.MempoolExpiryMargin, spendable: 10 * core.Coin,
		mined: map[string]int64{}, txs: map[string]core.Transaction{}}
}

// stubBlockHash sahte düğümün height yüksekliğindeki bloğunun özetidir.
func stubBlockHash(height int64) string {
	return fmt.Sprintf("%064x", height+1)
}

// addOut işlemi sahte düğümün zincirine, height yüksekliğindeki bloğa koyar: /transaction onu
// gösterir, adres geçmişinde hesabın en yeni giden işlemi olur ve sıradaki nonce bir artar. set
// içinden çağrılır; işlemler nonce sırasıyla ve azalmayan yükseklikle eklenir.
func (s *stubNode) addOut(tx core.Transaction, height int64) {
	index := 1
	if len(s.history) > 0 && s.history[0].Height == height {
		index = s.history[0].Index + 1
	}
	s.mined[tx.ID()], s.txs[tx.ID()] = height, tx
	s.history = append([]HistoryEntry{{TxID: tx.ID(), BlockHash: stubBlockHash(height), Height: height, Index: index, Direction: "out"}}, s.history...)
	s.nonce++
	s.tip = max(s.tip, height)
}

// addIn adres geçmişine, height yüksekliğindeki bloğa gelen bir ödeme koyar (giden işlem değildir;
// nonce'u değiştirmez).
func (s *stubNode) addIn(height int64) {
	index := 1
	if len(s.history) > 0 && s.history[0].Height == height {
		index = s.history[0].Index + 1
	}
	id := fmt.Sprintf("%064x", len(s.history)+1<<32)
	s.history = append([]HistoryEntry{{TxID: id, BlockHash: stubBlockHash(height), Height: height, Index: index, Direction: "in"}}, s.history...)
	s.tip = max(s.tip, height)
}

// set durumu sınamadan değiştirir.
func (s *stubNode) set(change func(s *stubNode)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

// sent düğüme gönderilen işlem sayısıdır.
func (s *stubNode) sent() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.submitted)
}

func (s *stubNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	address := r.URL.Query().Get("address")
	if s.address != "" {
		address = s.address
	}
	if s.onRequest != nil {
		s.onRequest(s, r.URL.Path)
	}
	switch r.URL.Path {
	case "/history":
		entries, start := s.history, 0
		if before := r.URL.Query().Get("before"); before != "" && !s.stuck {
			height, pos, err := core.ParseAddrCursor(before)
			if err != nil {
				reply(http.StatusBadRequest, map[string]string{"error": "geçersiz imleç"})
				return
			}
			for start < len(entries) && (entries[start].Height > height || (entries[start].Height == height && entries[start].Index >= pos)) {
				start++
			}
		}
		size := s.pageSize
		if size == 0 {
			size = core.AddrHistoryMaxLimit
		}
		end := min(start+size, len(entries))
		tipHash := stubBlockHash(s.tip)
		if len(s.tipHashes) > 0 {
			tipHash = s.tipHashes[min(s.pages, len(s.tipHashes)-1)]
		}
		s.pages++
		body := map[string]any{"address": address, "tip_height": s.tip, "tip_hash": tipHash, "transactions": entries[start:end]}
		if end < len(entries) {
			body["next"] = core.FormatAddrCursor(entries[end-1].Height, entries[end-1].Index)
		}
		reply(http.StatusOK, body)
	case "/headers":
		reply(http.StatusOK, map[string]any{"headers": []map[string]any{{"index": 0, "hash": core.RegtestParams.GenesisHash}}})
	case "/txpolicy":
		reply(http.StatusOK, map[string]any{"address": address, "tip_height": s.tip, "next_nonce": s.nonce, "min_fee": s.minFee,
			"min_expiry_height": s.tip + s.minExpiry, "max_expiry_height": s.tip + core.RegtestParams.MaxTxLifetime()})
	case "/balance":
		body := map[string]any{"address": address, "tip_height": s.tip, "balance": max(s.spendable, 0), "immature": 0,
			"pending_outgoing": s.poolOut, "pending_incoming": 0}
		if s.spendable >= 0 {
			body["spendable"] = s.spendable
		}
		reply(http.StatusOK, body)
	case "/transaction":
		s.txReads++
		id := r.URL.Query().Get("id")
		height, ok := s.mined[id]
		switch {
		case s.txStatus != 0:
			http.Error(w, "<html>ara sunucu</html>", s.txStatus)
		case ok:
			body := map[string]any{"txid": id, "block_hash": stubBlockHash(height), "height": height, "confirmations": s.tip - height + 1}
			if tx, ok := s.txs[id]; ok {
				view, err := apitx.FromCore(core.RegtestParams.Name, &tx)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				body["transaction"] = view
			}
			reply(http.StatusOK, body)
		default:
			reply(http.StatusNotFound, map[string]string{"error": "işlem ana zincirde değil"})
		}
	case "/tx":
		// Gerçek düğüm gibi: gövde işlemin API görünümüdür (gönderen ve alıcı adres metni),
		// bilinmeyen alan kabul edilmez ve adresler regtest'in adresi olmalıdır.
		var view apitx.Tx
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&view); err != nil {
			reply(http.StatusBadRequest, map[string]string{"error": "geçersiz işlem gövdesi"})
			return
		}
		tx, err := view.ToCore(core.RegtestParams.Name)
		if err != nil {
			reply(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.submitted = append(s.submitted, tx)
		s.views = append(s.views, view)
		switch {
		case s.submit != 0:
			reply(s.submit, map[string]string{"error": "sahte düğüm işlemi almadı"})
		case s.submitID != "":
			reply(http.StatusOK, map[string]string{"txid": s.submitID})
		default:
			reply(http.StatusOK, map[string]string{"txid": tx.ID()})
		}
	default:
		http.NotFound(w, r)
	}
}
