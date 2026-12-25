package pool

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/workapi"
)

const (
	// workTimeout GET /work'ün en uzun süresidir: düğüm isteği ~25 sn bekletir.
	workTimeout   = 45 * time.Second
	submitTimeout = 15 * time.Second

	maxNodeResponse = 16 << 10
)

var (
	ErrBadNodeURL = errors.New("düğüm adresi geçersiz")
	ErrWrongChain = errors.New("düğüm havuzun ağında değil")
	ErrNodeAuth   = errors.New("düğüm erişim anahtarını kabul etmedi")

	// errNodeNotReady düğümün "şu an kazılmaz" yanıtıdır (503).
	errNodeNotReady = errors.New("düğüm iş vermiyor")
	// errBlockStale bloğun işi bayatlamış ya da düğümce unutulmuştur; yeniden denenmez.
	errBlockStale = errors.New("iş bayat")
	// errBlockRejected düğümün bloğu kesin reddidir; yeniden denenmez.
	errBlockRejected = errors.New("düğüm bloğu reddetti")
	errNodeResponse  = errors.New("düğümün yanıtı beklenen biçimde değil")
)

// NodeClient düğümün kazım arayüzünün istemcisidir.
type NodeClient struct {
	base, token string
	hc          *http.Client
	params      *core.Params
}

// NewNodeClient rawURL'deki düğüme token ile bağlanan istemciyi kurar. Şifresiz http yalnızca bu
// bilgisayardaki düğüme açılır: anahtar ağda açık gitmez. caFile boş değilse sunucu sertifikası yalnızca
// o dosyadaki köklere (ör. kendinden imzalı sertifikaya) karşı doğrulanır.
func NewNodeClient(rawURL, token, caFile string, p *core.Params) (*NodeClient, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadNodeURL, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: yalnızca şema ve sunucu yazılır (örnek: http://127.0.0.1:9101)", ErrBadNodeURL)
	}
	if u.Scheme == "http" && !isLoopback(u.Hostname()) {
		return nil, fmt.Errorf("%w: şifresiz http yalnızca bu bilgisayardaki düğüme açılır; %q için https kullanın", ErrBadNodeURL, u.Host)
	}
	tlsConf, err := clientTLS(caFile)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.TLSClientConfig = tlsConf
	return &NodeClient{base: u.Scheme + "://" + u.Host, token: token, params: p,
		hc: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}}, nil
}

// clientTLS istemci TLS ayarıdır; caFile boşsa sistemin kökleri kullanılır.
func clientTLS(caFile string) (*tls.Config, error) {
	conf := &tls.Config{MinVersion: tls.VersionTLS13}
	if caFile == "" {
		return conf, nil
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("sertifika dosyası okunamadı: %w", err)
	}
	conf.RootCAs = x509.NewCertPool()
	if !conf.RootCAs.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("sertifika dosyasında PEM sertifikası yok: %s", caFile)
	}
	return conf, nil
}

// isLoopback sunucu adının bu bilgisayarı gösterdiğini söyler.
func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// do isteği gönderir; durum kodunu ve sınırlı gövdeyi döndürür.
func (c *NodeClient) do(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("düğüme ulaşılamadı: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxNodeResponse+1))
	if err != nil {
		return 0, nil, fmt.Errorf("düğümün yanıtı okunamadı: %w", err)
	}
	if len(data) > maxNodeResponse {
		return 0, nil, fmt.Errorf("%w: yanıt %d bayttan büyük", errNodeResponse, maxNodeResponse)
	}
	return resp.StatusCode, data, nil
}

// nodeText hata yanıtının günlüğe yazılabilir metnidir.
func nodeText(status int, data []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	text := string(data)
	if json.Unmarshal(data, &e) == nil && e.Error != "" {
		text = e.Error
	}
	text = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, text)
	if r := []rune(text); len(r) > 200 {
		text = string(r[:200]) + "..."
	}
	return fmt.Sprintf("%d %s", status, text)
}

// Work kazılacak işi alır; known düğümün son verdiği işin kimliğidir (yoksa boş).
func (c *NodeClient) Work(ctx context.Context, known string) (*work, error) {
	ctx, cancel := context.WithTimeout(ctx, workTimeout)
	defer cancel()
	path := workapi.PathWork
	if known != "" {
		path += "?known=" + url.QueryEscape(known)
	}
	status, data, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, ErrNodeAuth
	case http.StatusServiceUnavailable:
		return nil, fmt.Errorf("%w: %s", errNodeNotReady, nodeText(status, data))
	default:
		return nil, fmt.Errorf("düğüm iş vermedi: %s", nodeText(status, data))
	}
	var v workapi.Work
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("%w: iş çözülemedi", errNodeResponse)
	}
	return newWork(&v, c.params)
}

// Check düğüme bir kez sorar: erişim anahtarı ve ağ açılışta denetlenir.
func (c *NodeClient) Check(ctx context.Context) error {
	_, err := c.Work(ctx, "")
	return err
}

// Submit bulunan nonce'u gönderir ve zincire eklenen bloğun özetini döndürür.
func (c *NodeClient) Submit(ctx context.Context, id string, nonce uint64) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, submitTimeout)
	defer cancel()
	body, err := json.Marshal(workapi.Submit{ID: id, Nonce: formatNonce(nonce)})
	if err != nil {
		return "", err
	}
	status, data, err := c.do(ctx, http.MethodPost, workapi.PathSubmit, body)
	if err != nil {
		return "", err
	}
	switch status {
	case http.StatusOK:
		var r workapi.Result
		if err := json.Unmarshal(data, &r); err != nil || !core.IsHashHex(r.Hash) {
			return "", fmt.Errorf("%w: blok yanıtı", errNodeResponse)
		}
		return r.Hash, nil
	case http.StatusConflict, http.StatusNotFound:
		return "", fmt.Errorf("%w: %s", errBlockStale, nodeText(status, data))
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusUnprocessableEntity:
		return "", fmt.Errorf("%w: %s", errBlockRejected, nodeText(status, data))
	}
	return "", fmt.Errorf("düğüm bloğu almadı: %s", nodeText(status, data))
}

// newWork düğümün verdiği işi çözer ve denetler: ağ, adres, başlık ve yükseklik kendi içinde tutmalıdır.
func newWork(v *workapi.Work, p *core.Params) (*work, error) {
	if v.Network != p.Name || v.GenesisHash != p.GenesisHash {
		return nil, fmt.Errorf("%w: düğüm %.20q, havuz %s", ErrWrongChain, v.Network, p.Name)
	}
	if _, err := address.Decode(p.Name, v.Address); err != nil {
		return nil, fmt.Errorf("%w: ödül adresi: %w", errNodeResponse, err)
	}
	hdr, ok := parseHeader(v.Header)
	var id [16]byte
	if !ok || !parseHex(id[:], v.ID) || v.Reward < 0 {
		return nil, fmt.Errorf("%w: iş alanları", errNodeResponse)
	}
	b := core.ParseHeader(hdr)
	if b.Nonce != 0 || b.Version != core.BlockVersion || b.Index != v.Height || b.Index < 1 {
		return nil, fmt.Errorf("%w: başlık işle tutmuyor", errNodeResponse)
	}
	target, err := core.TargetFromBits(b.Bits)
	if err != nil {
		return nil, fmt.Errorf("%w: hedef: %w", errNodeResponse, err)
	}
	return &work{id: v.ID, block: b, header: v.Header, target: target, address: v.Address, reward: v.Reward,
		seen: map[uint64]struct{}{}, used: map[uint16]struct{}{}}, nil
}

// work düğümden alınan iştir. Kimliği dışındaki alanlar kurulduktan sonra değişmez.
type work struct {
	seq     uint64 // sunucunun verdiği sıra; block nil ise "iş yok" (duraklama)
	id      string
	block   *core.Block // yalnızca başlık alanları, nonce sıfır
	header  string
	target  *big.Int // blok hedefi
	address string
	reward  int64

	seen map[uint64]struct{} // sayılmış payların nonce'ları (Server.mu ile)
	used map[uint16]struct{} // iş sürerken bırakılmış bağlantıların önekleri (Server.mu ile)
}
