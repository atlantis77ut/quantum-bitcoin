package network

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"quantum-bitcoin/address"
	"quantum-bitcoin/apitx"
	"quantum-bitcoin/core"
)

// Adresler: API'nin gösterdiği ve kabul ettiği her hesap, düğümün ağının adres metnidir (address
// paketi: Bech32m, ağ öneki, yazım denetimi). address parametreleri ve POST /tx'in sender ile
// receiver alanları adres olarak çözülür; yanıtlardaki address, sender, receiver ve counterparty
// alanları adres olarak yazılır. Zincirdeki ad olan hesap kimliği (crypto/account.go) API'de
// yalnızca GET /merkleproof'un body alanında, kanonik gövdenin içinde görünür: hafif istemci o
// baytları özetler, çevrilmiş bir gövde kimliği tutturamazdı. Başka ağın adresi ve hesap
// kimliğinin kendisi girdide reddedilir (400); büyük harfle yazılmış adres kabul edilir ve
// yanıtta küçük harfle yazılır.

// HTTP sunucu sınırları.
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	writeTimeout      = 10 * time.Second
	idleTimeout       = 60 * time.Second
	maxHeaderBytes    = 8 << 10

	// İstemci IP'si başına oran sınırı: saniyede rateLimitPerSec istek, en fazla rateLimitBurst ani.
	rateLimitPerSec = 10
	rateLimitBurst  = 20

	// maxTxBodyBytes POST /tx gövde sınırıdır: ML-DSA-65 işlemi JSON'da ~7,5 KiB.
	maxTxBodyBytes = 16 << 10

	// /headers sayfa boyutu: varsayılan ve en çok (500 başlık ~165 KB; oran sınırı istek
	// sayar, bayt saymaz, yanıt boyutunu bu sınır belirler).
	defaultHeadersCount = 100
	maxHeadersCount     = 500

	// /block işlem sayfası: varsayılan ve en çok (ML-DSA-65 işlemi JSON'da ~7,5 KiB;
	// 200 işlem ~1,5 MiB).
	defaultBlockTxLimit = 50
	maxBlockTxLimit     = 200
)

type APIServer struct {
	Blockchain *core.Blockchain
	ListenAddr string
	TLSCert    string // Boş değilse HTTPS ile dinler
	TLSKey     string
	Mempool    *core.Mempool // nil ise işlem kabulü kapalıdır (503)

	// OnTxAccepted havuza yeni kabul edilen işlem için çağrılır (eşlere yayın); nil olabilir.
	OnTxAccepted func(core.Transaction)

	server  *http.Server
	limiter *ipRateLimiter
	log     *slog.Logger

	// missSlots ve tipSlots önbellekte olmayan eski blok ve uç gövdesi okumalarının eşzamanlılık
	// sınırlarıdır (readgate.go).
	missSlots chan struct{}
	tipSlots  chan struct{}
}

func NewAPIServer(listenAddr string, bc *core.Blockchain) *APIServer {
	api := &APIServer{
		Blockchain: bc,
		ListenAddr: listenAddr,
		limiter:    newIPRateLimiter(rateLimitPerSec, rateLimitBurst),
		log:        slog.Default().With("component", "api"),
		missSlots:  make(chan struct{}, blockMissSlots),
		tipSlots:   make(chan struct{}, tipMissSlots),
	}
	api.server = &http.Server{
		Addr:              listenAddr,
		Handler:           api.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
	return api
}

// Handler kendi ServeMux'ı ile rotaları döndürür (http.DefaultServeMux kullanılmaz).
func (api *APIServer) Handler() http.Handler {
	mux := http.NewServeMux()
	// Bakiye sorgulama (borsalar kullanıcı bakiyelerini bununla doğrular): onaylı bakiye,
	// olgunlaşmamış coinbase'ler ve (havuz açıksa) bekleyen giden/gelen ve harcanabilir tutar.
	// Kullanım: GET /balance?address=<adres>
	mux.HandleFunc("/balance", getOnly(api.handleGetBalance))
	// Uçtaki blok, /block ile aynı biçimde ve sayfalı (başlık, tx_count, işlemlerin bir sayfası).
	// Zinciri izlemek için /header ve /headers daha ucuzdur.
	// Kullanım: GET /latestblock[?offset=<0..>][&limit=<1..200, varsayılan 50>] | [?txid=<64 hex>]
	mux.HandleFunc("/latestblock", getOnly(api.handleGetLatestBlock))
	// Ana zincirdeki bir bloğun başlığı; hash verilmezse uç. Ana zincirde olmayan özet 404.
	// Kullanım: GET /header[?hash=<64 hex blok özeti>]
	mux.HandleFunc("/header", getOnly(api.handleHeader))
	// Ana zincir başlıkları, yükseklik sırasıyla sayfalı.
	// Kullanım: GET /headers?from=<yükseklik>[&count=<1..500, varsayılan 100>]
	mux.HandleFunc("/headers", getOnly(api.handleHeaders))
	// Ana zincirdeki bir bloğun başlığı ve işlemleri, sayfalı; txid verilirse yalnızca o işlem.
	// Kullanım: GET /block?hash=<64 hex> | ?height=<yükseklik>
	//           [&offset=<0..>][&limit=<1..200, varsayılan 50>] | [&txid=<64 hex>]
	mux.HandleFunc("/block", getOnly(api.handleBlock))
	// Ana zincirdeki bir işlem, blok özeti, yüksekliği, blok içi sırası ve onay sayısıyla. Yatırım
	// onayı için block_hash ile /confirmations kullanılmalıdır (iş ve zaman eşikleri, reorg
	// alarmı). Havuzdaki (onaylanmamış) işlemler burada görünmez.
	// Kullanım: GET /transaction?id=<64 hex işlem kimliği>
	mux.HandleFunc("/transaction", getOnly(api.handleTransaction))
	// Ana zincirdeki bir işlemin bloğun Merkle köküne dahil olduğunu gösteren kanıt (Bitcoin
	// makalesi §8, basitleştirilmiş ödeme doğrulaması). İstemci kökü ve onay derinliğini bu yanıttan
	// değil, kendisinin doğruladığı başlık zincirinden (/headers, iş, zorluk ve prev_hash bağı)
	// almalıdır; biçim: core/merkle.go.
	// Kullanım: GET /merkleproof?id=<64 hex işlem kimliği>
	mux.HandleFunc("/merkleproof", getOnly(api.handleMerkleProof))
	// Bir adresin ana zincirdeki işlemleri, yeniden eskiye sayfalı (gelen/giden, tutar, ücret,
	// karşı taraf, onay). Sonraki sayfa için yanıttaki next before'a verilir. Havuzdakiler görünmez.
	// Kullanım: GET /history?address=<adres>[&limit=<1..200, varsayılan 50>][&before=<yükseklik:sıra>]
	mux.HandleFunc("/history", getOnly(api.handleHistory))
	// Onay sayısı (borsalar yatırımları bununla onaylar). deep_reorg_alarm ya da
	// missing_data_alarm true ise onaylara güvenilmemeli ve operatöre danışılmalıdır.
	// Kullanım: GET /confirmations?hash=<64 hex blok özeti>
	mux.HandleFunc("/confirmations", getOnly(api.handleConfirmations))
	// Kazım izleme özeti: son N bloğun işi, MTP'ye dayalı süresi, tahmini hashrate, zorluk ve bu
	// düğümün sakladığı yan blok sayısı (yaklaşık), reorg alarmı (core/mininginfo.go).
	// Kullanım: GET /mininginfo[?blocks=<1..10080, varsayılan 120>]
	mux.HandleFunc("/mininginfo", getOnly(api.handleMiningInfo))
	// İmzalı işlem gönderimi (mempool politikası: core/mempool.go).
	// Kullanım: POST /tx, gövde işlemin API görünümü (apitx.Tx: core.Transaction'ın alanları,
	// sender ve receiver adres metni); yanıt {"txid": ...}
	mux.HandleFunc("/tx", postOnly(api.handleSubmitTx))
	// Cüzdanın işlemi imzalamak için gereken değerler: sıradaki nonce, en düşük ücret ve
	// son kullanma yüksekliği aralığı (varsayılan 1 gün).
	// Kullanım: GET /txpolicy?address=<adres>
	mux.HandleFunc("/txpolicy", getOnly(api.handleTxPolicy))
	return api.withRateLimit(mux)
}

// getOnly yalnızca GET/HEAD isteklerine izin verir. "GET /yol" kalıpları yerine elle
// kontrol: davranış go.mod'daki go sürümüne / GODEBUG httpmuxgo121 ayarına bağlı kalmaz.
func getOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "yalnızca GET"})
			return
		}
		h(w, r)
	}
}

// postOnly yalnızca POST isteklerine izin verir.
func postOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "yalnızca POST"})
			return
		}
		h(w, r)
	}
}

// Start API sunucusunu başlatır; Shutdown çağrılana kadar bloklar.
func (api *APIServer) Start() error {
	api.log.Info("HTTP sunucusu başlatılıyor", "addr", api.ListenAddr, "tls", api.TLSCert != "")
	var err error
	if api.TLSCert != "" {
		err = api.server.ListenAndServeTLS(api.TLSCert, api.TLSKey)
	} else {
		err = api.server.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (api *APIServer) Shutdown(ctx context.Context) error {
	return api.server.Shutdown(ctx)
}

// network düğümün ağının adıdır: adres metinleri bu ağın önekiyle yazılır ve çözülür.
func (api *APIServer) network() string {
	name, _ := api.Blockchain.Network()
	return name
}

// addressParam address sorgu parametresini düğümün ağının adresi olarak çözer; hesap kimliğini
// (zincirdeki ad) ve adresin kanonik yazımını (küçük harf; yanıtta bu yazılır) döndürür.
// Parametre yoksa, adres değilse ya da başka bir ağın adresiyse 400 yanıtını nedeniyle birlikte
// yazar ve ok false döner. Neden address paketinin kendi metnidir, girdiyi içermez.
func (api *APIServer) addressParam(w http.ResponseWriter, r *http.Request) (id string, text address.Address, ok bool) {
	raw := r.URL.Query().Get("address")
	if raw == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz veya eksik address parametresi"})
		return "", "", false
	}
	id, err := address.Decode(api.network(), raw)
	if err == nil {
		text, err = address.Encode(api.network(), id)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz veya eksik address parametresi: " + err.Error()})
		return "", "", false
	}
	return id, text, true
}

func (api *APIServer) handleGetBalance(w http.ResponseWriter, r *http.Request) {
	id, addr, ok := api.addressParam(w, r)
	if !ok {
		return
	}

	// Havuz varsa bekleyen tutarlar da aynı anlık görüntüden gelir.
	var (
		info core.BalanceInfo
		pool *core.PoolBalance
		err  error
	)
	if api.Mempool != nil {
		var pb core.PoolBalance
		if pb, err = api.Mempool.Balance(id); err == nil {
			info, pool = pb.BalanceInfo, &pb
		}
	} else {
		info, err = api.Blockchain.Balance(id)
	}
	if err != nil {
		api.log.Error("bakiye okunamadı", "address", addr, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "iç hata"})
		return
	}
	immature := make([]map[string]interface{}, 0, len(info.ImmatureCoinbases))
	for _, c := range info.ImmatureCoinbases {
		immature = append(immature, map[string]interface{}{
			"height":            c.Height,
			"block_hash":        c.BlockHash,
			"amount":            c.Amount,
			"amount_qbtc":       core.FormatAmount(c.Amount),
			"matures_at":        c.MaturesAt,
			"spendable_in_pool": c.MaturesAt == info.TipHeight+1,
		})
	}
	// Tutarlar taban birim cinsindendir (1 KUANTBTC = 10^decimals); *_qbtc gösterim içindir (alan adları ad değişikliğinden öncekidir, API uyumu için değişmez).
	// balance onaylı ve harcanabilir bakiyedir; immature henüz olgunlaşmamış coinbase'lerdir
	// (her biri matures_at yüksekliğindeki blokla balance'a geçer).
	resp := map[string]interface{}{
		"address":            addr,
		"balance":            info.Balance,
		"balance_qbtc":       core.FormatAmount(info.Balance),
		"decimals":           core.AmountDecimals,
		"tip_height":         info.TipHeight,
		"tip_hash":           info.TipHash,
		"immature":           info.Immature,
		"immature_qbtc":      core.FormatAmount(info.Immature),
		"immature_coinbases": immature,
	}
	// spendable havuzun yeni işlemi kabul ederken kullandığı bakiyedir: balance + uç+1'de
	// olgunlaşan coinbase (spendable_in_pool) − pending_outgoing. pending_incoming onaylanana
	// kadar harcanamaz.
	if pool != nil {
		resp["pending_outgoing"] = pool.PendingOutgoing
		resp["pending_outgoing_qbtc"] = core.FormatAmount(pool.PendingOutgoing)
		resp["pending_incoming"] = pool.PendingIncoming
		resp["pending_incoming_qbtc"] = core.FormatAmount(pool.PendingIncoming)
		resp["spendable"] = pool.Spendable
		resp["spendable_qbtc"] = core.FormatAmount(pool.Spendable)
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleGetLatestBlock uçtaki bloğu /block biçiminde, sayfalı döndürür (hash/height verilmez).
// Eskiden tam blok dönüyordu (en fazla ~7 MiB). Sayfalar arasında uç değişebilir: istemci ilk
// sayfadan sonra /block?hash=<header.hash> ile devam etmeli ya da her sayfada header.hash'i
// denetlemelidir.
func (api *APIServer) handleGetLatestBlock(w http.ResponseWriter, r *http.Request) {
	api.serveBlock(w, r, true)
}

// handleHeader ana zincirdeki bir başlığı (hash yoksa ucu) döndürür.
func (api *APIServer) handleHeader(w http.ResponseWriter, r *http.Request) {
	hash := r.URL.Query().Get("hash")
	if hash == "" {
		writeJSON(w, http.StatusOK, api.Blockchain.TipHeader())
		return
	}
	if !core.IsHashHex(hash) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz hash parametresi"})
		return
	}
	h, ok := api.Blockchain.HeaderByHash(hash)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "blok ana zincirde değil"})
		return
	}
	writeJSON(w, http.StatusOK, h)
}

// handleHeaders from yüksekliğinden başlayan ana zincir başlıklarını döndürür. Sayfa ve uç
// aynı anlık görüntüden gelir; sayfalar arasında reorg olabilir: istemci her sayfanın ilk
// başlığının prev_hash'ini önceki sayfanın son hash'iyle karşılaştırmalı, tutmazsa geri
// sarıp yeniden istemelidir. from uçtan büyükse liste boştur.
func (api *APIServer) handleHeaders(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, err := strconv.ParseInt(q.Get("from"), 10, 64)
	if err != nil || from < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz veya eksik from parametresi"})
		return
	}
	count := defaultHeadersCount
	if s := q.Get("count"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxHeadersCount {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "count 1 ile 500 arasında olmalı"})
			return
		}
		count = n
	}
	hdrs, tipHeight, tipHash := api.Blockchain.HeadersRange(from, count)
	if hdrs == nil {
		hdrs = []core.BlockHeader{} // JSON'da null değil []
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"tip_height": tipHeight,
		"tip_hash":   tipHash,
		"headers":    hdrs,
	})
}

// blockTx bir bloktaki işlemin kimliği ve blok içi sırasıyla birlikte gösterimidir. İşlem API
// görünümüyle yazılır: gönderen ve alıcı adres metnidir (apitx).
type blockTx struct {
	TxID  string `json:"txid"`
	Index int    `json:"index"`
	apitx.Tx
}

// txView zincirden okunan işlemi API görünümüne çevirir. Zincirdeki işlemin göndereni ve alıcısı
// uzlaşma gereği hesap kimliğidir; çevrilemeyen işlem bozuk veridir: 500 yazılır ve ok false döner.
func (api *APIServer) txView(w http.ResponseWriter, tx *core.Transaction, blockHash string, pos int) (view apitx.Tx, ok bool) {
	view, err := apitx.FromCore(api.network(), tx)
	if err != nil {
		api.log.Error("işlem adrese çevrilemedi", "block", blockHash, "index", pos, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "iç hata"})
		return apitx.Tx{}, false
	}
	return view, true
}

// handleBlock ana zincirdeki bir bloğun başlığını ve işlemlerinin bir sayfasını döndürür.
// Blok hash ya da height ile (ikisi birden değil) seçilir. confirmations blokla aynı anlık
// görüntüdendir; sayfalar arasında reorg olabilir: istemci her sayfada header.hash'in
// değişmediğini denetlemeli (height ile sorguda özellikle) ve yatırım onayı için
// /confirmations kullanmalıdır. offset işlem sayısından büyükse liste boştur. txid verilirse
// yalnızca o işlem döner (blokta yoksa 404). Gövde son blokların önbelleğinden ya da diskten
// okunur (core/blockcache.go).
func (api *APIServer) handleBlock(w http.ResponseWriter, r *http.Request) {
	api.serveBlock(w, r, false)
}

// serveBlock /block ve /latestblock'un ortak gövdesidir. latest true ise uçtaki blok seçilir ve
// hash/height verilemez (onay sayısı 1).
func (api *APIServer) serveBlock(w http.ResponseWriter, r *http.Request, latest bool) {
	q := r.URL.Query()
	hash, heightStr := q.Get("hash"), q.Get("height")
	if latest && (hash != "" || heightStr != "") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "hash ve height verilemez; belirli blok için /block kullanın"})
		return
	}
	if !latest && (hash == "") == (heightStr == "") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "hash ya da height parametrelerinden tam biri verilmeli"})
		return
	}
	offset, limit := 0, defaultBlockTxLimit
	if s := q.Get("offset"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz offset parametresi"})
			return
		}
		offset = n
	}
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxBlockTxLimit {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit 1 ile 200 arasında olmalı"})
			return
		}
		limit = n
	}
	txid := q.Get("txid")
	if txid != "" && !core.IsHashHex(txid) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz txid parametresi"})
		return
	}
	if txid != "" && (q.Get("offset") != "" || q.Get("limit") != "") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "txid, offset/limit ile birlikte verilemez"})
		return
	}

	var b *core.Block
	var confirmations int64
	var err error
	reads := api.Blockchain.Reads(api.readGate(r))
	if latest {
		b, err = reads.LatestBlock()
		confirmations = 1
	} else if hash != "" {
		if !core.IsHashHex(hash) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz hash parametresi"})
			return
		}
		b, confirmations, err = reads.MainBlockByHash(hash)
	} else {
		height, perr := strconv.ParseInt(heightStr, 10, 64)
		if perr != nil || height < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz height parametresi"})
			return
		}
		b, confirmations, err = reads.MainBlockByHeight(height)
	}
	if errors.Is(err, core.ErrUnknownBlock) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "blok ana zincirde değil"})
		return
	}
	if writeReadGateError(w, err) {
		return
	}
	if err != nil {
		api.log.Error("blok okunamadı", "hash", hash, "height", heightStr, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "iç hata"})
		return
	}

	// Kimlikler önbellekteki blokta bir kez hesaplanır (core.Blockchain.BlockTxIDs).
	ids := api.Blockchain.BlockTxIDs(b)
	txs := []blockTx{} // JSON'da null değil []
	if txid != "" {
		var want [32]byte
		if _, err := hex.Decode(want[:], []byte(txid)); err != nil { // IsHashHex yukarıda denetledi
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz txid parametresi"})
			return
		}
		for i := range ids {
			if ids[i] == want {
				view, ok := api.txView(w, &b.Transactions[i], b.Hash, i)
				if !ok {
					return
				}
				txs = append(txs, blockTx{TxID: txid, Index: i, Tx: view})
				break
			}
		}
		if len(txs) == 0 {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "işlem bu blokta değil"})
			return
		}
		offset = txs[0].Index
	} else {
		for i := offset; i < len(b.Transactions) && len(txs) < limit; i++ {
			view, ok := api.txView(w, &b.Transactions[i], b.Hash, i)
			if !ok {
				return
			}
			txs = append(txs, blockTx{TxID: hex.EncodeToString(ids[i][:]), Index: i, Tx: view})
		}
	}
	header := core.BlockHeader{Version: b.Version, Index: b.Index, Timestamp: b.Timestamp, PrevHash: b.PrevHash,
		MerkleRoot: b.MerkleRoot, Bits: b.Bits, Nonce: b.Nonce, Hash: b.Hash}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"header":        header,
		"confirmations": confirmations,
		"tx_count":      len(b.Transactions),
		"offset":        offset,
		"transactions":  txs,
	})
}

// handleTransaction ana zincirdeki bir işlemi işlem indeksinden döndürür (core/txindex.go).
func (api *APIServer) handleTransaction(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if !core.IsHashHex(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz veya eksik id parametresi"})
		return
	}
	b, pos, confirmations, err := api.Blockchain.Reads(api.readGate(r)).TxByID(id)
	if errors.Is(err, core.ErrUnknownTx) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "işlem ana zincirde değil"})
		return
	}
	if writeReadGateError(w, err) {
		return
	}
	if err != nil {
		api.log.Error("işlem okunamadı", "txid", id, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "iç hata"})
		return
	}
	view, ok := api.txView(w, &b.Transactions[pos], b.Hash, pos)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"txid":          id,
		"block_hash":    b.Hash,
		"height":        b.Index,
		"index":         pos,
		"confirmations": confirmations,
		"transaction":   view,
	})
}

// handleMerkleProof ana zincirdeki bir işlemin Merkle kanıtını işlem indeksinden döndürür. Kanıt
// dahil olmayı kanıtlar; index ve tx_count başlıkla bağlanmaz. merkle_root, block_hash, height ve
// confirmations da bu düğümün iddiasıdır: istemci kökü ve derinliği kendi doğruladığı başlık
// zincirinden almalıdır. body (kanonik gövde, hex) ve witness_hash hafif istemci içindir: istemci
// kimliği bunlardan kendisi hesaplar (core.TxIDFromParts), kanıtı o kimlikle doğrular ve içeriği
// gövdeden okur (core.DecodeTxBody); yanıttaki txid'ye güvenmez. Gövde çevrilmez: içindeki
// gönderen ve alıcı adres değil hesap kimliğidir (istemci address.Encode ile adrese çevirir).
func (api *APIServer) handleMerkleProof(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if !core.IsHashHex(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz veya eksik id parametresi"})
		return
	}
	b, pos, confirmations, err := api.Blockchain.Reads(api.readGate(r)).TxByID(id)
	if errors.Is(err, core.ErrUnknownTx) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "işlem ana zincirde değil"})
		return
	}
	if writeReadGateError(w, err) {
		return
	}
	if err != nil {
		api.log.Error("işlem okunamadı", "txid", id, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "iç hata"})
		return
	}
	proof, err := core.MerkleProofFromIDs(api.Blockchain.BlockTxIDs(b), pos)
	if err != nil {
		api.log.Error("merkle kanıtı üretilemedi", "txid", id, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "iç hata"})
		return
	}
	hexProof := make([]string, len(proof))
	for i := range proof {
		hexProof[i] = hex.EncodeToString(proof[i][:])
	}
	tx := &b.Transactions[pos]
	wit := tx.WitnessHash()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"txid":          id,
		"block_hash":    b.Hash,
		"height":        b.Index,
		"index":         pos,
		"tx_count":      len(b.Transactions),
		"merkle_root":   b.MerkleRoot,
		"proof":         hexProof,
		"confirmations": confirmations,
		"body":          hex.EncodeToString(tx.BodyBytes()),
		"witness_hash":  hex.EncodeToString(wit[:]),
	})
}

// addrTxJSON adres geçmişindeki bir kaydın gösterimidir. counterparty karşı tarafın adresidir;
// coinbase girişinde bir hesap değil core.CoinbaseSender sabitidir.
type addrTxJSON struct {
	TxID          string `json:"txid"`
	BlockHash     string `json:"block_hash"`
	Height        int64  `json:"height"`
	Index         int    `json:"index"`
	Confirmations int64  `json:"confirmations"`
	Direction     string `json:"direction"`
	Amount        int64  `json:"amount"`
	AmountQBTC    string `json:"amount_qbtc"`
	Fee           int64  `json:"fee"`
	Counterparty  string `json:"counterparty"`
	Coinbase      bool   `json:"coinbase"`
}

// handleHistory bir adresin ana zincirdeki işlemlerini yeniden eskiye sayfalı döndürür
// (core/addrindex.go). Sayfa tek anlık görüntüdür; sayfalar arasında reorg olabilir: istemci
// tip_hash değiştiyse baştan başlamalıdır. Coinbase girişleri olgunlaşana kadar harcanamaz
// (/balance). Yatırım onayı için /confirmations kullanılmalıdır.
func (api *APIServer) handleHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id, addr, ok := api.addressParam(w, r)
	if !ok {
		return
	}
	limit := core.AddrHistoryDefaultLimit
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > core.AddrHistoryMaxLimit {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit 1 ile 200 arasında olmalı"})
			return
		}
		limit = n
	}
	before := q.Get("before")
	if before != "" {
		if _, _, err := core.ParseAddrCursor(before); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz before parametresi (yükseklik:sıra)"})
			return
		}
	}
	h, err := api.Blockchain.AddressHistory(id, before, limit)
	if err != nil {
		api.log.Error("adres geçmişi okunamadı", "address", addr, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "iç hata"})
		return
	}
	txs := make([]addrTxJSON, 0, len(h.Txs))
	for _, t := range h.Txs {
		// Coinbase'in karşı tarafı bir hesap değildir (core.CoinbaseSender); sabit yalnızca coinbase
		// kaydında olduğu gibi geçer. Başka her karşı taraf indekse uzlaşmadan geçmiş bir hesap
		// kimliği olarak yazılmıştır; adrese çevrilemiyorsa indeks bozuktur.
		counterparty := t.Counterparty
		if !t.Coinbase || counterparty != core.CoinbaseSender {
			text, err := address.Encode(api.network(), counterparty)
			if err != nil {
				api.log.Error("adres geçmişindeki karşı taraf adrese çevrilemedi", "address", addr, "txid", t.TxID, "err", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "iç hata"})
				return
			}
			counterparty = string(text)
		}
		txs = append(txs, addrTxJSON{TxID: t.TxID, BlockHash: t.BlockHash, Height: t.Height, Index: t.Index,
			Confirmations: t.Confirmations, Direction: t.Direction, Amount: t.Amount,
			AmountQBTC: core.FormatAmount(t.Amount), Fee: t.Fee, Counterparty: counterparty, Coinbase: t.Coinbase})
	}
	resp := map[string]interface{}{
		"address":      addr,
		"tip_height":   h.TipHeight,
		"tip_hash":     h.TipHash,
		"transactions": txs,
	}
	if h.Next != "" {
		resp["next"] = h.Next
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleMiningInfo kazım izleme özetini döndürür. hashrate ve mean_block_seconds yalnızca
// pencere en az 11 blok ve MTP süresi pozitifse verilir; son blokların çoğunu kazan biri damgalarla
// tahmini iki yöne de oynatabilir. stale_blocks bu düğümün o an sakladığı ana zincir dışı
// bloklardır (yaklaşık; senkronizasyonda geçici fazla sayım), ağın yetim oranı değildir.
func (api *APIServer) handleMiningInfo(w http.ResponseWriter, r *http.Request) {
	blocks := int64(core.MiningInfoDefaultBlocks)
	if s := r.URL.Query().Get("blocks"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 1 || n > core.MiningInfoMaxBlocks {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "blocks 1 ile 10080 arasında olmalı"})
			return
		}
		blocks = n
	}
	m, err := api.Blockchain.MiningInfo(blocks)
	if err != nil {
		api.log.Error("kazım özeti okunamadı", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "iç hata"})
		return
	}
	resp := map[string]interface{}{
		"tip_height":           m.TipHeight,
		"tip_hash":             m.TipHash,
		"tip_bits":             fmt.Sprintf("%08x", m.TipBits),
		"next_bits":            fmt.Sprintf("%08x", m.NextBits),
		"difficulty":           m.Difficulty,
		"window_blocks":        m.WindowBlocks,
		"work":                 m.Work.String(), // ondalık; JSON sayısı 2^53'ü aşabilir
		"work_in_start_blocks": api.Blockchain.WorkInBlocks(m.Work),
		"elapsed_seconds":      m.ElapsedSeconds,
		"stale_blocks":         m.StaleBlocks,
		"target_spacing":       m.TargetSpacing,
		"deep_reorg_alarm":     m.DeepReorg,
		"missing_data_alarm":   m.MissingData,
		"below_min_chain_work": m.BelowMinWork,
		"behind_blocks":        m.BehindBlocks,
		"mining_paused":        m.MiningPaused,
	}
	resp["mining_pause_disabled"] = m.MiningPauseDisabled // -mine-while-behind
	if m.WindowBlocks > 0 {
		resp["stale_rate"] = float64(m.StaleBlocks) / float64(m.WindowBlocks)
	}
	if m.HasRate {
		resp["hashrate"] = m.Hashrate
		resp["mean_block_seconds"] = m.MeanBlockSeconds
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleConfirmations blok sayısının yanında iş ve zamana dayalı onay bilgisini döndürür
// (bkz. core/confirm.go): entegrasyonlar confirmations, elapsed_seconds ve work eşiklerinin
// üçünü birlikte kullanmalı; deep_reorg_alarm, missing_data_alarm ya da below_min_chain_work
// true ise ya da behind_blocks sıfırdan büyükse (düğüm bildiği daha çok işli zincire
// geçemiyor, core/behind.go) hiçbir onaya güvenilmez. attacker_success, payı 0,10–0,40 olan
// saldırganın attacker_success_depth blok geriden yetişme olasılığıdır (Nakamoto modeli,
// core/attack.go). difficulty_at_floor true ise blok ya da uç zorluk tabanındadır: alarm değildir,
// ama blok sayısı ve süre sağlıklı görünse de work eşiği esas alınmalıdır.
func (api *APIServer) handleConfirmations(w http.ResponseWriter, r *http.Request) {
	hash := r.URL.Query().Get("hash")
	if !core.IsHashHex(hash) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz veya eksik hash parametresi"})
		return
	}
	c, err := api.Blockchain.ConfirmationOf(hash)
	if err != nil {
		api.log.Error("onay bilgisi okunamadı", "hash", hash, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "iç hata"})
		return
	}
	resp := map[string]interface{}{
		"hash":                 hash,
		"confirmations":        c.Blocks,
		"elapsed_seconds":      c.ElapsedSeconds,
		"work":                 c.Work.String(), // ondalık; JSON sayısı 2^53'ü aşabilir
		"work_in_start_blocks": api.Blockchain.WorkInBlocks(c.Work),
		"difficulty_at_floor":  c.AtFloor,
		"deep_reorg_alarm":     c.DeepReorg,
		"missing_data_alarm":   c.MissingData,
		"below_min_chain_work": c.BelowMinWork,
		"behind_blocks":        c.BehindBlocks,
	}
	// Saldırganın yetişme olasılığı (core/attack.go): blok ana zincirde değilse, alarm varsa
	// ya da düğüm gerideyse verilmez (onaylara güvenilmez).
	if c.Blocks > 0 && !c.DeepReorg && !c.MissingData && !c.BelowMinWork && c.BehindBlocks == 0 {
		z := core.AttackDepth(c, api.Blockchain.TargetSpacing())
		probs := make(map[string]float64, len(attackShares))
		for _, q := range attackShares {
			probs[q.key] = core.AttackerSuccess(q.share, z)
		}
		resp["attacker_success_depth"] = z
		resp["attacker_success"] = probs
	}
	writeJSON(w, http.StatusOK, resp)
}

// attackShares /confirmations'ın yetişme olasılığını verdiği saldırgan hashrate paylarıdır.
var attackShares = []struct {
	key   string
	share float64
}{{"0.10", 0.10}, {"0.20", 0.20}, {"0.30", 0.30}, {"0.40", 0.40}}

// handleSubmitTx imzalı bir işlemi havuza alır. Düğüm senkronize değilken (en az zincir
// işinin altında) durum eski olduğundan işlem kabul edilmez. Gövde işlemin API görünümüdür:
// sender ve receiver bu ağın adresi olmalıdır; düğüm onları hesap kimliğine çevirir ve imzayı o
// kimlikleri taşıyan gövdeye karşı doğrular (cüzdan da o gövdeyi imzalamıştır). Adres olmayan
// (hesap kimliği dahil), yazımı bozuk ya da başka ağa ait gönderen ve alıcı 400 ile reddedilir.
func (api *APIServer) handleSubmitTx(w http.ResponseWriter, r *http.Request) {
	if api.Mempool == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "işlem kabulü kapalı"})
		return
	}
	if api.Blockchain.BelowMinChainWork() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "düğüm senkronize değil"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxTxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var view apitx.Tx
	if err := dec.Decode(&view); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "geçersiz işlem gövdesi"})
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "gövdede tek işlem olmalı"})
		return
	}
	tx, err := view.ToCore(api.network())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	id, err := api.Mempool.Add(tx)
	if err != nil {
		status := txRejectStatus(err)
		if status == http.StatusInternalServerError {
			api.log.Error("işlem havuza alınamadı", "err", err)
			writeJSON(w, status, map[string]string{"error": "iç hata"})
			return
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	if api.OnTxAccepted != nil {
		api.OnTxAccepted(tx)
	}
	writeJSON(w, http.StatusOK, map[string]string{"txid": id})
}

// txRejectStatus havuz retlerini HTTP durumuna eşler: geçersiz işlem 400, sıra çakışması ya da
// yineleme 409, dolu havuz 503; bilinmeyen hata (ör. okuma hatası) 500 olur ve ayrıntısı
// istemciye gönderilmez.
func txRejectStatus(err error) int {
	for _, e := range []error{core.ErrTxKnown, core.ErrBadNonce, core.ErrNonceGap, core.ErrReplaceFee, core.ErrReplaceLimit, core.ErrSenderLimit} {
		if errors.Is(err, e) {
			return http.StatusConflict
		}
	}
	for _, e := range []error{core.ErrUnexpectedCoinbase, core.ErrUnexpectedCommit, core.ErrNonPositiveAmount, core.ErrNegativeFee,
		core.ErrBadExpiry, core.ErrBadReceiver, core.ErrBadSender, core.ErrSelfTransfer, core.ErrBadSignature,
		core.ErrFeeTooLow, core.ErrExpiryTooSoon, core.ErrExpiryTooFar, core.ErrTxExpired,
		core.ErrInsufficientBal, core.ErrOverflow} {
		if errors.Is(err, e) {
			return http.StatusBadRequest
		}
	}
	if errors.Is(err, core.ErrMempoolFull) {
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// handleTxPolicy bir adresin sıradaki nonce'unu (havuzdaki bekleyenler dahil) ve işlem
// politikasını döndürür.
func (api *APIServer) handleTxPolicy(w http.ResponseWriter, r *http.Request) {
	if api.Mempool == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "işlem kabulü kapalı"})
		return
	}
	id, addr, ok := api.addressParam(w, r)
	if !ok {
		return
	}
	p, err := api.Mempool.Policy(id)
	if err != nil {
		api.log.Error("işlem politikası okunamadı", "address", addr, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "iç hata"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"address":               addr,
		"tip_height":            p.TipHeight,
		"next_nonce":            p.NextNonce,
		"min_fee":               p.MinFee,
		"min_expiry_height":     p.MinExpiryHeight,
		"default_expiry_height": p.DefaultExpiryHeight,
		"max_expiry_height":     p.MaxExpiryHeight,
	})
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // İstemci bağlantıyı kopardıysa yapılacak bir şey yok
}

func (api *APIServer) withRateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			ip = r.RemoteAddr
		}
		if !api.limiter.allowHost(ip) {
			w.Header().Set("Retry-After", "1")
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "çok fazla istek"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// clientKey IPv4'te tam adresi, IPv6'da /64 önekini döndürür; bir saldırgan kendi /64
// bloğundaki milyarlarca adresle sınırları aşamasın.
func clientKey(host string) string {
	ip := net.ParseIP(host)
	if ip == nil {
		return host
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// prefix48 IPv6 adresinin /48 önekidir (bir son kullanıcı ya da kurumun tipik tahsisi);
// IPv4 ve çözülemeyen adreslerde boştur.
func prefix48(host string) string {
	ip := net.ParseIP(host)
	if ip == nil || ip.To4() != nil {
		return ""
	}
	return ip.Mask(net.CIDRMask(48, 128)).String() + "/48"
}

const (
	// maxBuckets oran sınırlayıcının tutacağı en fazla istemci kaydıdır (bellek tavanı).
	maxBuckets = 100_000

	// maxKeysPerPrefix bir IPv6 /48 önekinin alabileceği en fazla ayrı /64 kaydıdır. Fazlası
	// önekin ortak kovasını paylaşır: tek bir /48 (65.536 adet /64) tabloyu dolduramaz.
	maxKeysPerPrefix = 16

	// overflowFactor tablo doluyken yeni istemcilerin paylaştığı taşma kovasının, tek bir
	// istemcinin hızına oranıdır.
	overflowFactor = 10
)

// ipRateLimiter IP başına basit bir token bucket'tır (harici bağımlılık yok). Tablo
// dolduğunda yeni istemciler reddedilmez, ortak bir taşma kovasını paylaşır: tabloyu
// dolduran saldırgan mevcut istemcileri etkilemez, yeni istemcileri yalnızca yavaşlatır.
type ipRateLimiter struct {
	mu        sync.Mutex
	rate      float64
	burst     float64
	maxKeys   int
	perPrefix int
	buckets   map[string]*bucket
	prefixes  map[string]int // /48 öneki başına ayrı /64 kaydı sayısı
	overflow  bucket
	now       func() time.Time
	lastGC    time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
	prefix string // kaydı sayan /48 öneki (yoksa boş)
}

func newIPRateLimiter(perSec, burst int) *ipRateLimiter {
	return &ipRateLimiter{
		rate:      float64(perSec),
		burst:     float64(burst),
		maxKeys:   maxBuckets,
		perPrefix: maxKeysPerPrefix,
		buckets:   map[string]*bucket{},
		prefixes:  map[string]int{},
		now:       time.Now,
	}
}

// allowHost istemci adresine göre bir isteğe izin verir.
func (l *ipRateLimiter) allowHost(host string) bool {
	return l.allowCost(clientKey(host), prefix48(host), 1)
}

// allowCostHost istemcinin kovasından cost jeton harcar; yetmezse hiç harcamadan reddeder
// (ucuz istekleri sürer).
func (l *ipRateLimiter) allowCostHost(host string, cost float64) bool {
	return l.allowCost(clientKey(host), prefix48(host), cost)
}

func (l *ipRateLimiter) allowCost(key, prefix string, cost float64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()

	// Bellek şişmesini önlemek için boşta kalan kovaları ara ara temizle.
	if now.Sub(l.lastGC) > time.Minute {
		for k, b := range l.buckets {
			if now.Sub(b.last) > 5*time.Minute {
				l.remove(k, b)
			}
		}
		l.lastGC = now
	}

	b, ok := l.buckets[key]
	if !ok && prefix != "" && l.prefixes[prefix] >= l.perPrefix {
		key = prefix // önekin kota dışı /64'leri önekin ortak kovasını paylaşır
		b, ok = l.buckets[key]
		prefix = ""
	}
	if !ok {
		if len(l.buckets) >= l.maxKeys {
			return l.take(&l.overflow, now, overflowFactor, cost)
		}
		b = &bucket{tokens: l.burst, last: now, prefix: prefix}
		l.buckets[key] = b
		if prefix != "" {
			l.prefixes[prefix]++
		}
	}
	return l.take(b, now, 1, cost)
}

func (l *ipRateLimiter) remove(key string, b *bucket) {
	delete(l.buckets, key)
	if b.prefix == "" {
		return
	}
	if l.prefixes[b.prefix] <= 1 {
		delete(l.prefixes, b.prefix)
	} else {
		l.prefixes[b.prefix]--
	}
}

// take kovayı factor katı hızla doldurup cost jeton harcar; yetmezse harcamaz.
func (l *ipRateLimiter) take(b *bucket, now time.Time, factor, cost float64) bool {
	burst := l.burst * factor
	if b.last.IsZero() {
		b.tokens = burst
	} else {
		b.tokens += now.Sub(b.last).Seconds() * l.rate * factor
	}
	if b.tokens > burst {
		b.tokens = burst
	}
	b.last = now
	if b.tokens < cost {
		return false
	}
	b.tokens -= cost
	return true
}
