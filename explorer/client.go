package explorer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"quantum-bitcoin/address"
	"quantum-bitcoin/apitx"
	"quantum-bitcoin/core"
)

const (
	// DefaultNode gezginin varsayılan düğümüdür: bu bilgisayardaki düğümün API'si.
	DefaultNode = "http://127.0.0.1:9001"

	nodeTimeout   = 8 * time.Second
	maxNodeConns  = 8
	maxLoggedText = 200

	// Yanıtın en büyük boyu. İşlem taşıyan tek sayfa /block'tur; ötekilerin gerçek boyu 15 KiB'ı geçmez.
	// Sınır, boş kayıtlarla dolu bir yanıtın çözülünce tutacağı belleği de sınırlar.
	maxNodeResponse  = 64 << 10
	maxBlockResponse = 512 << 10

	// blockTxPage bir blok sayfasındaki işlem sayısıdır: işlem JSON'da ~7,5 KiB, sayfa ~190 KiB.
	blockTxPage = 25
	// historyPage bir hesap sayfasındaki kayıt sayısıdır.
	historyPage = 25
	// maxTimestamp gösterilebilen en büyük zaman damgasıdır (9999-12-31 23:59:59 UTC).
	maxTimestamp = 253402300799
)

var (
	ErrBadNodeURL   = errors.New("düğüm adresi geçersiz")
	ErrInsecureNode = errors.New("şifresiz (http) bağlantı yalnızca bu bilgisayardaki düğüme açılır")
	// ErrWrongChain düğümün genesis'i gezginin ağınınki değilse döner.
	ErrWrongChain = errors.New("düğüm gezginin ağında değil")

	// errNotFound düğümün "ana zincirde değil" yanıtıdır (404 ve düğümün JSON hata gövdesi).
	errNotFound = errors.New("ana zincirde değil")
	// errBusy düğüm isteği sınırları yüzünden geri çevirdiğinde (429, 503) ya da gezginin kendi
	// istek bütçesinde sıra gelmediğinde döner.
	errBusy = errors.New("düğüme şu an istek yapılamıyor")
	// errBudget gezginin kendi bütçesinin reddidir: düğüme istek gitmemiştir.
	errBudget = fmt.Errorf("%w: gezginin istek bütçesi dolu", errBusy)
	// errResponse düğümün yanıtı beklenen biçimde ya da kendi içinde tutarlı değilse döner.
	errResponse = errors.New("düğümün yanıtı beklenen biçimde değil")
)

// client düğümün HTTP API'sini okur. Yanıtın biçimi ve iç tutarlılığı denetlenir: sorulan şeyin
// yanıtı mı, özetler içerikten yeniden hesaplanınca tutuyor mu, adresler bu ağın mı. Bu, bozuk ya da
// yanlış yanıtı sayfaya koymamak içindir; düğüme güveni kaldırmaz (docs/GEZGIN.md, "Düğüme güven").
type client struct {
	base   string
	hc     *http.Client
	params *core.Params
}

// newClient düğüm adresini denetler ve istemciyi kurar. Kurallar cüzdanınkiyle aynıdır
// (wallet.NewClient): yalnızca şema ve sunucu, şifresiz http yalnızca bu bilgisayara (allowInsecure
// verilmedikçe), yönlendirme izlenmez, ortamdaki vekil sunucu kullanılmaz.
func newClient(nodeURL string, allowInsecure bool, p *core.Params) (*client, error) {
	u, err := url.Parse(nodeURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadNodeURL, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: yalnızca şema ve sunucu yazılır (örnek: %s ya da https://sunucu:9001)", ErrBadNodeURL, DefaultNode)
	}
	if u.Scheme == "http" && !isLoopback(u.Hostname()) && !allowInsecure {
		return nil, fmt.Errorf("%w: %q için https kullanın ya da riski bilerek -allow-insecure-http verin", ErrInsecureNode, u.Host)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.MaxConnsPerHost = maxNodeConns
	return &client{
		base: u.Scheme + "://" + u.Host,
		hc: &http.Client{
			Transport: tr,
			Timeout:   nodeTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		params: p,
	}, nil
}

// isLoopback sunucu adının bu bilgisayarı gösterdiğini söyler.
func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// get isteği gönderir ve 200 yanıtının gövdesini out'a çözer. required, yanıtta bulunması gereken ve
// eksikliği sıfır değerden ayırt edilemeyen alanlardır: düğümün göndermediği bakiye "0" diye
// gösterilmemelidir. Hata düğümün metnini taşıyabilir (temizlenmiş ve kısaltılmış): günlüğe yazılır,
// ziyaretçiye gösterilmez.
func (c *client) get(ctx context.Context, path string, query url.Values, out any, required ...string) error {
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // url.Error sorulan adresi ya da kimliği taşıyan bağlantıyı içerir
		}
		return nodeIOError("düğüme ulaşılamadı", err)
	}
	defer resp.Body.Close()
	limit := maxNodeResponse
	if path == "/block" {
		limit = maxBlockResponse
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nodeIOError("düğümün yanıtı okunamadı", err)
	}
	if len(data) > limit {
		return fmt.Errorf("%w: yanıt %d bayttan büyük", errResponse, limit)
	}
	if resp.StatusCode != http.StatusOK {
		msg, structured := nodeMessage(data)
		switch {
		case resp.StatusCode == http.StatusNotFound && structured:
			return errNotFound
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable:
			return fmt.Errorf("%w: düğüm %d döndürdü: %s", errBusy, resp.StatusCode, msg)
		}
		return fmt.Errorf("düğüm %d döndürdü: %s", resp.StatusCode, msg)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%w: %s", errResponse, cleanText(err.Error()))
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return badResponse("yanıt bir JSON nesnesi değil")
	}
	for _, name := range required {
		if v, ok := fields[name]; !ok || string(v) == "null" {
			return badResponse("eksik alan: " + name)
		}
	}
	return nil
}

// nodeIOError bağlantı hatasını günlüğe yazılabilir kılar: net/http'nin hatası düğümün gönderdiği bozuk
// başlığı tam boyuyla taşıyabilir.
func nodeIOError(what string, err error) error {
	return fmt.Errorf("%s: %s", what, cleanText(err.Error()))
}

// nodeMessage hata yanıtının gövdesinden düğümün metnini çıkarır ({"error": "..."}) ve gövdenin o
// biçimde olup olmadığını söyler: araya giren bir sunucunun 404 sayfası "ana zincirde değil" sayılmaz.
func nodeMessage(data []byte) (string, bool) {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &e) == nil && e.Error != "" {
		return cleanText(e.Error), true
	}
	return cleanText(string(data)), false
}

// cleanText düğümden gelen metni günlüğe yazılabilir kılar: yazdırılamayan karakterler atılır, metin
// maxLoggedText karaktere kısaltılır.
func cleanText(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			continue
		}
		if n == maxLoggedText {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

func badResponse(what string) error {
	return fmt.Errorf("%w: %s", errResponse, what)
}

// checkHeader başlığın alanlarını ve özetinin alanlarından yeniden hesaplanan özet olduğunu denetler.
func checkHeader(h *core.BlockHeader) error {
	if h.Index < 0 || h.Timestamp < 0 || h.Timestamp > maxTimestamp || !core.IsHashHex(h.Hash) ||
		!core.IsHashHex(h.PrevHash) || !core.IsHashHex(h.MerkleRoot) {
		return badResponse("başlık alanları")
	}
	b := core.Block{Version: h.Version, Index: h.Index, Timestamp: h.Timestamp, PrevHash: h.PrevHash,
		MerkleRoot: h.MerkleRoot, Bits: h.Bits, Nonce: h.Nonce}
	if b.CalculateHash() != h.Hash {
		return badResponse("başlığın özeti içeriğiyle tutmuyor")
	}
	return nil
}

// checkChain düğümün genesis'inin gezginin ağınınki olduğunu denetler.
func (c *client) checkChain(ctx context.Context) error {
	var r struct {
		Headers []core.BlockHeader `json:"headers"`
	}
	if err := c.get(ctx, "/headers", url.Values{"from": {"0"}, "count": {"1"}}, &r); err != nil {
		return err
	}
	if len(r.Headers) != 1 || r.Headers[0].Index != 0 || !core.IsHashHex(r.Headers[0].Hash) {
		return badResponse("genesis başlığı okunamadı")
	}
	if r.Headers[0].Hash != c.params.GenesisHash {
		return fmt.Errorf("%w: düğümün genesis'i %s, %s ağınınki %s", ErrWrongChain, r.Headers[0].Hash, c.params.Name, c.params.GenesisHash)
	}
	return nil
}

// miningInfo düğümün ağ durumu özetidir (GET /mininginfo). Hashrate ve MeanBlockSeconds pencere
// kısayken gelmez.
type miningInfo struct {
	TipHeight        int64    `json:"tip_height"`
	TipHash          string   `json:"tip_hash"`
	TipBits          string   `json:"tip_bits"`
	NextBits         string   `json:"next_bits"`
	Difficulty       float64  `json:"difficulty"`
	WindowBlocks     int64    `json:"window_blocks"`
	ElapsedSeconds   int64    `json:"elapsed_seconds"`
	StaleBlocks      int64    `json:"stale_blocks"`
	TargetSpacing    int64    `json:"target_spacing"`
	DeepReorg        *bool    `json:"deep_reorg_alarm"`
	MissingData      *bool    `json:"missing_data_alarm"`
	BelowMinWork     *bool    `json:"below_min_chain_work"`
	BehindBlocks     *int64   `json:"behind_blocks"`
	Hashrate         *float64 `json:"hashrate"`
	MeanBlockSeconds *float64 `json:"mean_block_seconds"`
}

func (c *client) miningInfo(ctx context.Context) (*miningInfo, error) {
	var m miningInfo
	if err := c.get(ctx, "/mininginfo", nil, &m, "tip_height", "difficulty", "window_blocks", "elapsed_seconds", "stale_blocks"); err != nil {
		return nil, err
	}
	if m.TipHeight < 0 || !core.IsHashHex(m.TipHash) || !isBits(m.TipBits) || !isBits(m.NextBits) || m.Difficulty < 0 ||
		m.WindowBlocks < 0 || m.StaleBlocks < 0 || m.TargetSpacing < 1 || (m.Hashrate != nil && *m.Hashrate < 0) ||
		(m.MeanBlockSeconds != nil && *m.MeanBlockSeconds < 0) {
		return nil, badResponse("ağ durumu alanları")
	}
	// Alarm alanı eksikse "alarm yok" denemez: onay sayılarına güvenilip güvenilmeyeceği bilinmiyordur.
	if m.DeepReorg == nil || m.MissingData == nil || m.BelowMinWork == nil || m.BehindBlocks == nil || *m.BehindBlocks < 0 {
		return nil, badResponse("alarm alanları")
	}
	return &m, nil
}

// isBits s'nin 8 haneli onaltılık bir hedef (bits) olduğunu söyler.
func isBits(s string) bool {
	_, err := strconv.ParseUint(s, 16, 32)
	return err == nil && len(s) == 8
}

// headerPage ardışık ana zincir başlıklarıdır, yükseklik sırasıyla (GET /headers).
type headerPage struct {
	TipHeight int64              `json:"tip_height"`
	Headers   []core.BlockHeader `json:"headers"`
}

func (c *client) headers(ctx context.Context, from int64, count int) (*headerPage, error) {
	var pg headerPage
	q := url.Values{"from": {strconv.FormatInt(from, 10)}, "count": {strconv.Itoa(count)}}
	if err := c.get(ctx, "/headers", q, &pg, "tip_height", "headers"); err != nil {
		return nil, err
	}
	if pg.TipHeight < 0 || int64(len(pg.Headers)) != min(int64(count), max(0, pg.TipHeight-from+1)) {
		return nil, badResponse("başlık sayfası")
	}
	for i := range pg.Headers {
		h := &pg.Headers[i]
		if err := checkHeader(h); err != nil {
			return nil, err
		}
		if h.Index != from+int64(i) || (i > 0 && h.PrevHash != pg.Headers[i-1].Hash) {
			return nil, badResponse("başlık sırası")
		}
	}
	return &pg, nil
}

// header ana zincirdeki bir başlığı özetiyle okur (GET /header); blok gövdesi okunmaz.
func (c *client) header(ctx context.Context, hash string) (*core.BlockHeader, error) {
	var h core.BlockHeader
	if err := c.get(ctx, "/header", url.Values{"hash": {hash}}, &h); err != nil {
		return nil, err
	}
	if err := checkHeader(&h); err != nil {
		return nil, err
	}
	if h.Hash != hash {
		return nil, badResponse("sorulmayan blok")
	}
	return &h, nil
}

// txInfo bir işlemin sayfada gösterilen alanlarıdır. Açık anahtar ve imzanın yalnızca boyu tutulur:
// önbellek küçük kalsın.
type txInfo struct {
	ID             string
	Index          int
	Coinbase       bool
	Sender         string // coinbase'de boş
	Receiver       string
	Amount         int64
	Fee            int64
	ExpiryHeight   int64
	Nonce          uint64
	PublicKeyBytes int
	SignatureBytes int
}

// newTxInfo düğümün gönderdiği işlemi denetler ve gösterim biçimine çevirir: gönderen ve alıcı bu
// ağın adresi olmalı, işlemin içeriğinden hesaplanan kimlik düğümün söylediği kimlik olmalıdır. İmza
// doğrulanmaz.
func newTxInfo(network, id string, index int, view *apitx.Tx) (txInfo, error) {
	if !core.IsHashHex(id) || index < 0 || index > core.MaxTxPerBlock || view.Amount < 0 || view.Fee < 0 || view.ExpiryHeight < 0 {
		return txInfo{}, badResponse("işlem alanları")
	}
	tx, err := view.ToCore(network)
	if err != nil {
		return txInfo{}, badResponse("işlemdeki adres: " + cleanText(err.Error()))
	}
	if tx.ID() != id {
		return txInfo{}, badResponse("işlem kimliği içeriğiyle tutmuyor")
	}
	receiver, err := address.Encode(network, tx.Receiver)
	if err != nil {
		return txInfo{}, badResponse("alıcı adresi")
	}
	info := txInfo{ID: id, Index: index, Coinbase: tx.IsCoinbase, Receiver: string(receiver), Amount: tx.Amount, Fee: tx.Fee,
		ExpiryHeight: tx.ExpiryHeight, Nonce: tx.Nonce, PublicKeyBytes: len(tx.PublicKey), SignatureBytes: len(tx.Signature)}
	if !tx.IsCoinbase {
		sender, err := address.Encode(network, tx.Sender)
		if err != nil {
			return txInfo{}, badResponse("gönderen adresi")
		}
		info.Sender = string(sender)
	} else if tx.Sender != core.CoinbaseSender {
		return txInfo{}, badResponse("kazım ödülünün göndereni")
	}
	return info, nil
}

// blockInfo bir bloğun başlığı ve işlemlerinin bir sayfasıdır (GET /block).
type blockInfo struct {
	Header        core.BlockHeader
	Confirmations int64
	TxCount       int
	Offset        int
	Txs           []txInfo
}

// block ana zincirdeki bir bloğu özetiyle ya da (hash boşsa) yüksekliğiyle okur.
func (c *client) block(ctx context.Context, hash string, height int64, offset int) (*blockInfo, error) {
	q := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(blockTxPage)}}
	if hash != "" {
		q.Set("hash", hash)
	} else {
		q.Set("height", strconv.FormatInt(height, 10))
	}
	var r struct {
		Header        core.BlockHeader `json:"header"`
		Confirmations int64            `json:"confirmations"`
		TxCount       int              `json:"tx_count"`
		Offset        int              `json:"offset"`
		Transactions  []struct {
			TxID  string `json:"txid"`
			Index int    `json:"index"`
			apitx.Tx
		} `json:"transactions"`
	}
	if err := c.get(ctx, "/block", q, &r); err != nil {
		return nil, err
	}
	if err := checkHeader(&r.Header); err != nil {
		return nil, err
	}
	if (hash != "" && r.Header.Hash != hash) || (hash == "" && r.Header.Index != height) {
		return nil, badResponse("sorulmayan blok")
	}
	if r.Confirmations < 1 || r.TxCount < 1 || r.TxCount > core.MaxTxPerBlock+1 || r.Offset != offset ||
		len(r.Transactions) != min(blockTxPage, max(0, r.TxCount-offset)) {
		return nil, badResponse("blok sayfası")
	}
	info := &blockInfo{Header: r.Header, Confirmations: r.Confirmations, TxCount: r.TxCount, Offset: offset,
		Txs: make([]txInfo, 0, len(r.Transactions))}
	for i := range r.Transactions {
		t := &r.Transactions[i]
		// Kazım ödülü bloğun ilk işlemidir ve tektir.
		if t.Index != offset+i || t.IsCoinbase != (t.Index == 0) {
			return nil, badResponse("işlem sırası")
		}
		tx, err := newTxInfo(c.params.Name, t.TxID, t.Index, &t.Tx)
		if err != nil {
			return nil, err
		}
		info.Txs = append(info.Txs, tx)
	}
	return info, nil
}

// chainTx ana zincirdeki bir işlem ve yeridir (GET /transaction).
type chainTx struct {
	Tx            txInfo
	BlockHash     string
	Height        int64
	Confirmations int64
}

func (c *client) transaction(ctx context.Context, id string) (*chainTx, error) {
	var r struct {
		TxID          string   `json:"txid"`
		BlockHash     string   `json:"block_hash"`
		Height        int64    `json:"height"`
		Index         int      `json:"index"`
		Confirmations int64    `json:"confirmations"`
		Transaction   apitx.Tx `json:"transaction"`
	}
	if err := c.get(ctx, "/transaction", url.Values{"id": {id}}, &r, "height", "index"); err != nil {
		return nil, err
	}
	if r.TxID != id || !core.IsHashHex(r.BlockHash) || r.Height < 0 || r.Confirmations < 1 {
		return nil, badResponse("işlemin yeri")
	}
	tx, err := newTxInfo(c.params.Name, r.TxID, r.Index, &r.Transaction)
	if err != nil {
		return nil, err
	}
	return &chainTx{Tx: tx, BlockHash: r.BlockHash, Height: r.Height, Confirmations: r.Confirmations}, nil
}

// balance bir hesabın bakiyesidir (GET /balance). Bekleyen tutarlar ve Spendable havuzu kapalı
// düğümde gelmez.
type balance struct {
	Address         string `json:"address"`
	TipHash         string `json:"tip_hash"`
	Confirmed       int64  `json:"balance"`
	Immature        int64  `json:"immature"`
	PendingOutgoing *int64 `json:"pending_outgoing"`
	PendingIncoming *int64 `json:"pending_incoming"`
	Spendable       *int64 `json:"spendable"`
}

func (c *client) balance(ctx context.Context, addr address.Address) (*balance, error) {
	var b balance
	if err := c.get(ctx, "/balance", url.Values{"address": {string(addr)}}, &b, "balance", "immature"); err != nil {
		return nil, err
	}
	negative := func(v *int64) bool { return v != nil && *v < 0 }
	if b.Address != string(addr) || !core.IsHashHex(b.TipHash) || b.Confirmed < 0 || b.Immature < 0 ||
		negative(b.PendingOutgoing) || negative(b.PendingIncoming) || negative(b.Spendable) {
		return nil, badResponse("bakiye alanları")
	}
	return &b, nil
}

// historyEntry hesabın ana zincirdeki bir işlemidir.
type historyEntry struct {
	TxID          string `json:"txid"`
	BlockHash     string `json:"block_hash"`
	Height        int64  `json:"height"`
	Index         int    `json:"index"`
	Confirmations int64  `json:"confirmations"`
	Direction     string `json:"direction"`
	Amount        *int64 `json:"amount"`
	Fee           *int64 `json:"fee"`
	Counterparty  string `json:"counterparty"`
	Coinbase      bool   `json:"coinbase"`
}

// history hesap geçmişinin yeniden eskiye bir sayfasıdır (GET /history); Next boşsa daha eskisi yoktur.
type history struct {
	Address   string         `json:"address"`
	TipHeight int64          `json:"tip_height"`
	TipHash   string         `json:"tip_hash"`
	Txs       []historyEntry `json:"transactions"`
	Next      string         `json:"next"`
}

func (c *client) history(ctx context.Context, addr address.Address, before string) (*history, error) {
	q := url.Values{"address": {string(addr)}, "limit": {strconv.Itoa(historyPage)}}
	if before != "" {
		q.Set("before", before)
	}
	var h history
	if err := c.get(ctx, "/history", q, &h, "tip_height", "transactions"); err != nil {
		return nil, err
	}
	if h.Address != string(addr) || !core.IsHashHex(h.TipHash) || len(h.Txs) > historyPage {
		return nil, badResponse("hesap geçmişi")
	}
	lastHeight, lastIndex, bounded := int64(0), 0, before != ""
	if bounded {
		var err error
		if lastHeight, lastIndex, err = core.ParseAddrCursor(before); err != nil {
			return nil, err
		}
	}
	for i := range h.Txs {
		e := &h.Txs[i]
		if !core.IsHashHex(e.TxID) || !core.IsHashHex(e.BlockHash) || e.Height < 0 || e.Index < 0 || e.Confirmations < 1 ||
			e.Confirmations != h.TipHeight-e.Height+1 || e.Amount == nil || *e.Amount < 0 || e.Fee == nil || *e.Fee < 0 || (e.Direction != "in" && e.Direction != "out") || (e.Coinbase && e.Direction != "in") {
			return nil, badResponse("hesap geçmişi kaydı")
		}
		if bounded && (e.Height > lastHeight || (e.Height == lastHeight && e.Index >= lastIndex)) {
			return nil, badResponse("hesap geçmişinin sırası")
		}
		lastHeight, lastIndex, bounded = e.Height, e.Index, true
		if e.Coinbase {
			if e.Counterparty != core.CoinbaseSender {
				return nil, badResponse("kazım ödülünün göndereni")
			}
			e.Counterparty = ""
			continue
		}
		text, ok := canonicalAddress(c.params.Name, e.Counterparty)
		if !ok {
			return nil, badResponse("karşı tarafın adresi")
		}
		e.Counterparty = string(text)
	}
	if n := len(h.Txs); h.Next != "" && (n == 0 || h.Next != core.FormatAddrCursor(h.Txs[n-1].Height, h.Txs[n-1].Index)) {
		return nil, badResponse("hesap geçmişinin imleci")
	}
	return &h, nil
}

// canonicalAddress metin network ağının adresiyse kanonik (küçük harfli) yazımını döndürür.
func canonicalAddress(network, text string) (address.Address, bool) {
	id, err := address.Decode(network, text)
	if err != nil {
		return "", false
	}
	a, err := address.Encode(network, id)
	return a, err == nil
}
