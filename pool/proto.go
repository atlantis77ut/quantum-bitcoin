// Package pool madencilik havuzudur (docs/HAVUZ.md): düğümün kazım arayüzünden (network.MiningAPI)
// aldığı işi kazıcılara böler, paylarını doğrular ve sayar (Server, Ledger); havuza bağlanan kazıcının
// kendisi de buradadır (Miner).
//
// Havuz para göndermez ve özel anahtar tutmaz: ödül düğümde ayarlanan adrese gider, havuz yalnızca kimin
// ne kadar iş yaptığını kaydeder. Uzlaşma kuralı içermez; bulunan blok düğümde baştan doğrulanır.
package pool

import (
	"encoding/binary"
	"encoding/hex"
	"math"
	"math/big"
	"strings"

	"quantum-bitcoin/core"
)

// Havuz protokolü (docs/HAVUZ.md "Protokol"): TCP ya da TLS üzerinde satır başına bir JSON nesnesi.
const (
	// ProtocolVersion login'de istenen protokol sürümüdür.
	ProtocolVersion = 1

	// maxRequestLine kazıcının, maxServerLine sunucunun gönderebileceği en uzun satırdır.
	maxRequestLine = 1 << 10
	maxServerLine  = 4 << 10

	// Nonce'un üst nonceBits'in üzerindeki 16 biti bağlantının önekidir: kazıcılar aynı nonce'u denemez.
	nonceBits = 48

	maxWorkerName = 32
	maxAgentName  = 64
)

// Kazıcıdan sunucuya istekler.
const (
	methodLogin  = "login"
	methodSubmit = "submit"
	methodPing   = "ping"
)

// Sunucudan kazıcıya bildirimler.
const (
	methodJob   = "job"
	methodPause = "pause" // iş yok: yeni job gelene kadar kazılmaz
)

// Ret kodları protokolün parçasıdır; var olanların anlamı değişmez.
const (
	errBadRequest   = "bad-request"
	errBadVersion   = "bad-version"
	errWrongNetwork = "wrong-network"
	errBadAddress   = "bad-address"
	errNotLoggedIn  = "not-logged-in"
	errLoggedIn     = "already-logged-in"
	errUnknownJob   = "unknown-job"
	errStale        = "stale"
	errBadNonce     = "bad-nonce" // biçim ya da başka bağlantının öneki
	errDuplicate    = "duplicate"
	errLowHash      = "low-hash"
	errBusy         = "busy" // boş nonce aralığı yok; sonra yeniden denenir
	errInternal     = "internal"
)

// request kazıcının isteğidir; hangi alanların okunduğunu Method belirler.
type request struct {
	ID     uint64 `json:"id"` // 1'den büyük ya da eşit; yanıt aynı kimliği taşır
	Method string `json:"method"`

	// login
	Version  int     `json:"v,omitempty"`
	Network  string  `json:"network,omitempty"`
	Address  string  `json:"address,omitempty"`
	Worker   string  `json:"worker,omitempty"`
	Agent    string  `json:"agent,omitempty"`
	Hashrate float64 `json:"hashrate,omitempty"` // ilk pay zorluğu için ipucu (deneme/sn)

	// submit
	Job   string `json:"job,omitempty"`
	Nonce string `json:"nonce,omitempty"` // 16 küçük harf hex
}

// serverMessage sunucunun satırıdır: ID doluysa bir isteğin yanıtı, Method doluysa bildirimdir.
type serverMessage struct {
	ID     uint64   `json:"id,omitempty"`
	OK     bool     `json:"ok,omitempty"`
	Error  string   `json:"error,omitempty"`
	Prefix string   `json:"prefix,omitempty"` // login yanıtı: 4 küçük harf hex, nonce'un ilk iki baytı
	Method string   `json:"method,omitempty"`
	Job    *jobView `json:"job,omitempty"`
}

// jobView kazıcıya giden iştir. Yeni iş öncekinin yerine geçer.
type jobView struct {
	ID     string `json:"id"`
	Height int64  `json:"height"`
	Header string `json:"header"` // 96 bayt, nonce alanı sıfır
	Target string `json:"target"` // pay hedefi: 32 bayt büyük-endian; isabet <= hedef olan nonce paydır
}

// parseHex tam olarak len(dst) baytlık, küçük harfli hex metni dst'ye çözer.
func parseHex(dst []byte, s string) bool {
	if len(s) != 2*len(dst) || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.Decode(dst, []byte(s))
	return err == nil
}

func parseNonce(s string) (uint64, bool) {
	var b [8]byte
	ok := parseHex(b[:], s)
	return binary.BigEndian.Uint64(b[:]), ok
}

func formatNonce(n uint64) string {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], n)
	return hex.EncodeToString(b[:])
}

func parseHeader(s string) (hdr [core.HeaderSize]byte, ok bool) {
	ok = parseHex(hdr[:], s)
	return hdr, ok
}

// validWorker işçi adını denetler: boş olabilir; harf, rakam, nokta, alt çizgi ve kısa çizgi.
func validWorker(s string) bool {
	if len(s) > maxWorkerName {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

var twoTo256 = new(big.Int).Lsh(big.NewInt(1), 256)

// targetWork hedefin beklenen deneme sayısıdır: 2^256 / (hedef + 1), en az 1.
func targetWork(target *big.Int) *big.Int {
	return new(big.Int).Div(twoTo256, new(big.Int).Add(target, big.NewInt(1)))
}

// shareTarget beklenen work denemede bir pay veren hedeftir; blok hedefinden zor olamaz (her blok aynı
// zamanda paydır).
func shareTarget(work float64, block *big.Int) *big.Int {
	if !(work >= 1) { // NaN dahil
		work = 1
	}
	w, _ := big.NewFloat(math.Min(work, 1e70)).Int(nil)
	t := new(big.Int).Div(twoTo256, w)
	t.Sub(t, big.NewInt(1)) // hedef dahildir (isabet <= hedef): t+1 değer pay sayılır
	if t.Cmp(block) < 0 {
		return new(big.Int).Set(block)
	}
	return t
}
