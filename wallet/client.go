package wallet

import (
	"bytes"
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
	// DefaultNode cüzdanın varsayılan düğümüdür: bu bilgisayardaki düğümün API'si.
	DefaultNode = "http://127.0.0.1:9001"

	nodeTimeout     = 20 * time.Second
	maxNodeResponse = 1 << 20
	// maxRateRetries düğüm "çok fazla istek" (429) dediğinde yapılan en çok yeniden deneme sayısıdır.
	maxRateRetries = 3
	maxRetryAfter  = 5 * time.Second
	maxNodeMessage = 200
)

var (
	ErrBadNodeURL   = errors.New("düğüm adresi geçersiz")
	ErrInsecureNode = errors.New("şifresiz (http) bağlantı yalnızca bu bilgisayardaki düğüme açılır")
	ErrNodeResponse = errors.New("düğümün yanıtı beklenen biçimde değil")
	ErrWrongChain   = errors.New("düğüm cüzdanın ağında değil")
)

// NodeError düğümün hata durumuyla verdiği yanıttır. Message düğümün metnidir (yazdırılamayan
// karakterlerden arındırılmış ve kısaltılmış); makinece okunan bir hata kodu yoktur.
type NodeError struct {
	Status  int
	Message string
	// structured gövdenin düğümün kendi hata biçiminde ({"error": "..."}) olduğunu söyler; araya
	// giren bir sunucunun hata sayfasını düğümün yanıtından ayırır.
	structured bool
}

func (e *NodeError) Error() string {
	return fmt.Sprintf("düğüm %d döndürdü: %s", e.Status, e.Message)
}

// Client bir düğümün HTTP API'sine bağlanır. Düğüme güvenilir: bakiye, sıradaki nonce, ucun
// yüksekliği ve bir işlemin zincirde olup olmadığı düğümün sözüdür, cüzdan bunları başlık
// zincirinden kendisi doğrulamaz (docs/CUZDAN.md, düğüme güven).
type Client struct {
	base  string
	hc    *http.Client
	sleep func(time.Duration)
}

// NewClient düğüm adresini denetler ve istemciyi kurar. Adres yalnızca şema ve sunucudan oluşur
// (http://127.0.0.1:9001, https://dugum.example). Şifresiz http yalnızca bu bilgisayara
// (localhost ya da geri döngü adresi) açılır; başka sunucuya http, allowInsecure verilmedikçe
// reddedilir: aradaki herkes bakiyeyi ve nonce'u değiştirebilir, gönderilen işlemi tutabilir.
// Yönlendirmeler izlenmez ve ortamdaki vekil sunucu (HTTP_PROXY) kullanılmaz: cüzdan yalnızca
// adı verilen sunucuyla konuşur.
func NewClient(nodeURL string, allowInsecure bool) (*Client, error) {
	u, err := url.Parse(nodeURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadNodeURL, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: %q (örnek: %s ya da https://sunucu:9001)", ErrBadNodeURL, nodeURL, DefaultNode)
	}
	if u.Scheme == "http" && !isLoopback(u.Hostname()) && !allowInsecure {
		return nil, fmt.Errorf("%w: %q için https kullanın ya da riski bilerek -allow-insecure-http verin", ErrInsecureNode, u.Host)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	return &Client{
		base: u.Scheme + "://" + u.Host,
		hc: &http.Client{
			Transport: tr,
			Timeout:   nodeTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		sleep: time.Sleep,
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

// do isteği gönderir ve 200 yanıtının gövdesini out'a çözer. Düğüm 429 derse Retry-After kadar
// bekleyip en çok maxRateRetries kez yeniden dener (429 isteğin işlenmediğini söyler, yineleme
// güvenlidir). 200 dışındaki her durum *NodeError olur.
func (c *Client) do(method, path string, query url.Values, body []byte, out any) error {
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	for attempt := 0; ; attempt++ {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequest(method, target, rd)
		if err != nil {
			return err
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			return fmt.Errorf("düğüme ulaşılamadı: %w", err)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxNodeResponse+1))
		resp.Body.Close()
		if err != nil {
			return fmt.Errorf("düğümün yanıtı okunamadı: %w", err)
		}
		if len(data) > maxNodeResponse {
			return fmt.Errorf("%w: yanıt %d bayttan büyük", ErrNodeResponse, maxNodeResponse)
		}
		if resp.StatusCode == http.StatusTooManyRequests && attempt < maxRateRetries {
			c.sleep(retryAfter(resp.Header.Get("Retry-After")))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			msg, structured := nodeMessage(data)
			return &NodeError{Status: resp.StatusCode, Message: msg, structured: structured}
		}
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%w: %v", ErrNodeResponse, err)
		}
		return nil
	}
}

// retryAfter Retry-After başlığını (saniye) bekleme süresine çevirir: en az 1 saniye, en çok
// maxRetryAfter.
func retryAfter(header string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(header))
	if err != nil || n < 1 {
		return time.Second
	}
	// Çarpmadan önce sınırlanır: çok büyük bir sayı time.Duration'ı taşırıp negatif süre verirdi.
	if n >= int(maxRetryAfter/time.Second) {
		return maxRetryAfter
	}
	return time.Duration(n) * time.Second
}

// nodeMessage hata yanıtının gövdesinden düğümün metnini çıkarır ({"error": "..."}) ve gövdenin
// o biçimde olup olmadığını söyler; değilse gövdenin başını döndürür.
func nodeMessage(data []byte) (string, bool) {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &e) == nil && e.Error != "" {
		return cleanText(e.Error), true
	}
	return cleanText(string(data)), false
}

// cleanText düğümden gelen metni terminale yazılabilir kılar: yazdırılamayan karakterler (kaçış
// dizileri dahil) atılır, metin maxNodeMessage karaktere kısaltılır. Düğümün gönderdiği hiçbir
// metin bundan geçmeden ekrana yazılmaz.
func cleanText(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			continue
		}
		if n == maxNodeMessage {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
		n++
	}
	if b.Len() == 0 {
		return "(boş yanıt)"
	}
	return b.String()
}

// CheckChain düğümün genesis'inin cüzdanın ağınınkiyle aynı olduğunu denetler. Yanlış ağdaki
// düğüme (ör. testnet cüzdanıyla regtest düğümü) bağlanmayı baştan yakalar; kötü niyetli düğüme
// karşı koruma değildir (imzalar zaten ağa ve genesis'e bağlıdır, başka ağda geçmez).
func (c *Client) CheckChain(p *core.Params) error {
	var r struct {
		Headers []struct {
			Index int64  `json:"index"`
			Hash  string `json:"hash"`
		} `json:"headers"`
	}
	if err := c.do(http.MethodGet, "/headers", url.Values{"from": {"0"}, "count": {"1"}}, nil, &r); err != nil {
		return err
	}
	if len(r.Headers) != 1 || r.Headers[0].Index != 0 || !core.IsHashHex(r.Headers[0].Hash) {
		return fmt.Errorf("%w: genesis başlığı okunamadı", ErrNodeResponse)
	}
	if r.Headers[0].Hash != p.GenesisHash {
		return fmt.Errorf("%w: düğümün genesis'i %s, %s ağınınki %s", ErrWrongChain, r.Headers[0].Hash, p.Name, p.GenesisHash)
	}
	return nil
}

// Policy düğümün bir adres için bildirdiği işlem politikasıdır (GET /txpolicy).
type Policy struct {
	Address         string `json:"address"`
	TipHeight       int64  `json:"tip_height"`
	NextNonce       uint64 `json:"next_nonce"`
	MinFee          int64  `json:"min_fee"`
	MinExpiryHeight int64  `json:"min_expiry_height"`
	MaxExpiryHeight int64  `json:"max_expiry_height"`
}

// Policy adresin sıradaki nonce'unu ve düğümün işlem politikasını okur. Düğüme adres metni
// gönderilir; düğüm yanıtında aynı adresi (kanonik yazımıyla) geri yazmalıdır.
func (c *Client) Policy(addr address.Address) (Policy, error) {
	var p Policy
	if err := c.do(http.MethodGet, "/txpolicy", url.Values{"address": {string(addr)}}, nil, &p); err != nil {
		return Policy{}, err
	}
	if p.Address != string(addr) || p.TipHeight < 0 || p.NextNonce < 1 || p.MinFee < 0 ||
		p.MinExpiryHeight < p.TipHeight || p.MaxExpiryHeight < p.MinExpiryHeight {
		return Policy{}, fmt.Errorf("%w: işlem politikası tutarsız", ErrNodeResponse)
	}
	return p, nil
}

// Balance düğümün bir adres için bildirdiği bakiyedir (GET /balance); tutarlar taban birimdir.
// Confirmed onaylı ve harcanabilir bakiye, Immature henüz olgunlaşmamış kazım ödülleridir.
// Spendable düğümün yeni işlemi kabul ederken kullandığı tutardır: onaylı bakiye ile sıradaki
// blokta olgunlaşan kazım ödülünden havuzda bekleyen giden işlemler düşülmüştür.
type Balance struct {
	Address         string `json:"address"`
	TipHeight       int64  `json:"tip_height"`
	Confirmed       int64  `json:"balance"`
	Immature        int64  `json:"immature"`
	PendingOutgoing int64  `json:"pending_outgoing"`
	PendingIncoming int64  `json:"pending_incoming"`
	Spendable       *int64 `json:"spendable"`
}

// Balance adresin bakiyesini okur. İşlem kabulü kapalı bir düğüm (havuzsuz) spendable alanını
// göndermez; cüzdan öyle bir düğümle gönderim yapamayacağından bu da hata sayılır.
func (c *Client) Balance(addr address.Address) (Balance, error) {
	var b Balance
	if err := c.do(http.MethodGet, "/balance", url.Values{"address": {string(addr)}}, nil, &b); err != nil {
		return Balance{}, err
	}
	if b.Address != string(addr) || b.TipHeight < 0 || b.Confirmed < 0 || b.Immature < 0 || b.PendingOutgoing < 0 ||
		b.PendingIncoming < 0 || b.Spendable == nil || *b.Spendable < 0 {
		return Balance{}, fmt.Errorf("%w: bakiye yanıtı tutarsız ya da düğümde işlem kabulü kapalı", ErrNodeResponse)
	}
	return b, nil
}

// TxStatus bir işlemin ana zincirdeki yeridir (GET /transaction).
type TxStatus struct {
	Found         bool
	BlockHash     string
	Height        int64
	Confirmations int64
}

// TxStatus işlemin düğümün ana zincirinde olup olmadığını sorar. Yalnızca düğümün kendi "ana
// zincirde değil" yanıtı (404 ve JSON hata gövdesi) bulunamadı sayılır; başka her hata (ağ,
// 5xx, araya giren bir sunucunun 404 sayfası) hatadır: sonuç bilinmiyordur ve çağıran hiçbir
// şeyi değiştirmez. Havuzda bekleyen işlem de "ana zincirde değil"dir.
func (c *Client) TxStatus(txid string) (TxStatus, error) {
	var r struct {
		TxID          string `json:"txid"`
		BlockHash     string `json:"block_hash"`
		Height        int64  `json:"height"`
		Confirmations int64  `json:"confirmations"`
	}
	err := c.do(http.MethodGet, "/transaction", url.Values{"id": {txid}}, nil, &r)
	var ne *NodeError
	if errors.As(err, &ne) && ne.Status == http.StatusNotFound && ne.structured {
		return TxStatus{}, nil
	}
	if err != nil {
		return TxStatus{}, err
	}
	if r.TxID != txid || !core.IsHashHex(r.BlockHash) || r.Height < 1 || r.Confirmations < 1 {
		return TxStatus{}, fmt.Errorf("%w: işlem yanıtı tutarsız", ErrNodeResponse)
	}
	return TxStatus{Found: true, BlockHash: r.BlockHash, Height: r.Height, Confirmations: r.Confirmations}, nil
}

// ChainTx ana zincirdeki bir işlem ve yeridir (GET /transaction).
type ChainTx struct {
	Tx            core.Transaction
	BlockHash     string
	Height        int64
	Confirmations int64
}

// Transaction ana zincirdeki bir işlemin kendisini okur ve doğrular: düğümün gönderdiği işlem
// sorulan kimliği taşımalı ve p ağının imza alanında geçerli imzalı olmalıdır. Düğüm cüzdana,
// hesabın anahtarıyla imzalanmamış bir işlemi o hesabın ödemesi diye gösteremez; işlemin zincirde
// olup olmadığı ise yine düğümün sözüdür. İşlem ana zincirde değilse (nil, nil) döner (TxStatus'un
// kuralıyla).
func (c *Client) Transaction(p *core.Params, txid string) (*ChainTx, error) {
	var r struct {
		TxID          string   `json:"txid"`
		BlockHash     string   `json:"block_hash"`
		Height        int64    `json:"height"`
		Confirmations int64    `json:"confirmations"`
		Transaction   apitx.Tx `json:"transaction"`
	}
	err := c.do(http.MethodGet, "/transaction", url.Values{"id": {txid}}, nil, &r)
	var ne *NodeError
	if errors.As(err, &ne) && ne.Status == http.StatusNotFound && ne.structured {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if r.TxID != txid || !core.IsHashHex(r.BlockHash) || r.Height < 1 || r.Confirmations < 1 {
		return nil, fmt.Errorf("%w: işlem yanıtı tutarsız", ErrNodeResponse)
	}
	tx, err := r.Transaction.ToCore(p.Name)
	if err != nil {
		return nil, fmt.Errorf("%w: düğümün gönderdiği işlem okunamadı: %s", ErrNodeResponse, cleanText(err.Error()))
	}
	if tx.ID() != txid {
		return nil, fmt.Errorf("%w: düğümün gönderdiği işlem sorulan kimliği taşımıyor", ErrNodeResponse)
	}
	if err := tx.VerifyStateless(p); err != nil {
		return nil, fmt.Errorf("%w: düğümün gönderdiği işlem doğrulanamadı: %v", ErrNodeResponse, err)
	}
	return &ChainTx{Tx: tx, BlockHash: r.BlockHash, Height: r.Height, Confirmations: r.Confirmations}, nil
}

// historyPageSize adres geçmişinden bir istekte istenen kayıt sayısıdır (düğümün üst sınırı).
const historyPageSize = core.AddrHistoryMaxLimit

// HistoryEntry adresin ana zincirdeki bir işlemidir (GET /history). Direction "out" adresin
// gönderdiği, "in" aldığı işlemdir; kazım ödülü (Coinbase) yalnızca alınır.
type HistoryEntry struct {
	TxID      string `json:"txid"`
	BlockHash string `json:"block_hash"`
	Height    int64  `json:"height"`
	Index     int    `json:"index"`
	Direction string `json:"direction"`
	Coinbase  bool   `json:"coinbase"`
}

// HistoryPage adres geçmişinin bir sayfasıdır: işlemler yeniden eskiye sıralıdır. Next boş değilse
// daha eski kayıtlar vardır ve sonraki sayfa onunla istenir.
type HistoryPage struct {
	Address   string         `json:"address"`
	TipHeight int64          `json:"tip_height"`
	TipHash   string         `json:"tip_hash"`
	Txs       []HistoryEntry `json:"transactions"`
	Next      string         `json:"next"`
}

// History adresin ana zincirdeki işlemlerinin bir sayfasını okur (GET /history): before boşsa en
// yeni sayfa, değilse o imleçten eskiler. Sayfa tutarlılık için denetlenir: sorulan adres, uç,
// kayıtların alanları, yeniden eskiye kesin sıra, sayfanın istenen imleçten eski olması ve imlecin
// sayfanın son kaydını göstermesi (sayfalarda dönüp duran ya da kayıt atlayan bir imleç kabul
// edilmez). Sayfa tek anlık görüntüdür; sayfalar arasında zincir değişebilir (çağıran TipHash ile
// denetler).
func (c *Client) History(addr address.Address, before string) (HistoryPage, error) {
	q := url.Values{"address": {string(addr)}, "limit": {strconv.Itoa(historyPageSize)}}
	if before != "" {
		q.Set("before", before)
	}
	var pg HistoryPage
	if err := c.do(http.MethodGet, "/history", q, nil, &pg); err != nil {
		return HistoryPage{}, err
	}
	bad := func(what string) (HistoryPage, error) {
		return HistoryPage{}, fmt.Errorf("%w: adres geçmişi tutarsız (%s)", ErrNodeResponse, what)
	}
	if pg.Address != string(addr) || pg.TipHeight < 0 || !core.IsHashHex(pg.TipHash) || len(pg.Txs) > historyPageSize {
		return bad("adres, uç ya da kayıt sayısı")
	}
	for i := range pg.Txs {
		e := &pg.Txs[i]
		if !core.IsHashHex(e.TxID) || !core.IsHashHex(e.BlockHash) || e.Height < 0 || e.Height > pg.TipHeight || e.Index < 0 ||
			(e.Direction != "in" && e.Direction != "out") || (e.Coinbase && e.Direction != "in") {
			return bad("kayıt alanları")
		}
		if i > 0 {
			if prev := &pg.Txs[i-1]; e.Height > prev.Height || (e.Height == prev.Height && e.Index >= prev.Index) {
				return bad("sıra")
			}
		}
	}
	if before != "" && len(pg.Txs) > 0 {
		height, index, err := core.ParseAddrCursor(before)
		if first := &pg.Txs[0]; err != nil || first.Height > height || (first.Height == height && first.Index >= index) {
			return bad("istenen imleçten eski olmayan kayıt")
		}
	}
	if pg.Next != "" {
		if n := len(pg.Txs); n == 0 || pg.Next != core.FormatAddrCursor(pg.Txs[n-1].Height, pg.Txs[n-1].Index) {
			return bad("imleç")
		}
	}
	return pg, nil
}

// Submit imzalı işlemi düğüme gönderir (POST /tx) ve düğümün döndürdüğü kimliği işleminkiyle
// karşılaştırır. Düğümün reddi *NodeError olarak döner: 409 işlemin zaten havuzda olduğunu ya
// da nonce çakışmasını, 400 kalıcı bir reddi, 503 düğümün şu an işlem almadığını söyler.
//
// İşlem API görünümüyle gönderilir (apitx): gönderen ve alıcı network ağının adres metni olarak
// yazılır, düğüm onları yeniden hesap kimliğine çevirir. İmza ve işlem kimliği hesap kimliklerini
// taşıyan gövdenin üzerindedir; çevrim bir alanı değiştirseydi düğümün döndürdüğü kimlik cüzdanın
// imzaladığı işleminkini tutmazdı.
func (c *Client) Submit(network string, tx *core.Transaction) error {
	view, err := apitx.FromCore(network, tx)
	if err != nil {
		return fmt.Errorf("işlem düğüme gönderilecek biçime çevrilemedi: %w", err)
	}
	body, err := json.Marshal(view)
	if err != nil {
		return err
	}
	var r struct {
		TxID string `json:"txid"`
	}
	if err := c.do(http.MethodPost, "/tx", nil, body, &r); err != nil {
		return err
	}
	if r.TxID != tx.ID() {
		return fmt.Errorf("%w: düğüm işlemi başka bir kimlikle kabul etti", ErrNodeResponse)
	}
	return nil
}
