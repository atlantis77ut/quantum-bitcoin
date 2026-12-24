// Package apitx bir işlemin düğümün HTTP API'sindeki görünümüdür.
//
// Zincirde, P2P iletilerinde ve diskte işlem core.Transaction'dır; gönderen ve alıcı hesap
// kimliğidir (crypto/account.go). API'de aynı işlem aynı alan adlarıyla görünür, ama gönderen ve
// alıcı düğümün ağının adres metnidir (address paketi): insanlar ve cüzdanlar kimliği değil
// adresi görür; yazım hatası ya da başka ağın adresini taşıyan işlem havuza varmadan reddedilir.
// Düğüm (network paketi) yanıtlarını FromCore ile yazar ve POST /tx gövdesini ToCore ile okur;
// cüzdan (wallet paketi) işlemini aynı türle gönderir.
//
// Görünüm imzalanan şey değildir: imza ve işlem kimliği, hesap kimliklerini taşıyan gövdenin
// üzerindendir (core/transaction.go). Hafif istemcinin okuduğu gövde (GET /merkleproof, body) bu
// yüzden çevrilmez; içindeki gönderen ve alıcı hesap kimliğidir.
package apitx

import (
	"errors"
	"fmt"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
)

var (
	// ErrSender görünümdeki gönderen çevrilemediğinde döner.
	ErrSender = errors.New("gönderen çevrilemedi")
	// ErrReceiver görünümdeki alıcı çevrilemediğinde döner.
	ErrReceiver = errors.New("alıcı çevrilemedi")
)

// Tx core.Transaction'ın API görünümüdür. Alanları, sıraları, türleri ve JSON adları
// core.Transaction ile aynıdır (TestFieldParity bunu sabitler: core.Transaction'a eklenen alan
// buraya da eklenmeden sınama geçmez); fark Sender ve Receiver'ın anlamındadır: burada adres
// metnidir. Coinbase'de Sender core.CoinbaseSender sabitidir: bir hesap değildir, adresi yoktur
// ve olduğu gibi geçer.
type Tx struct {
	Sender       string `json:"sender"`
	Receiver     string `json:"receiver"`
	Amount       int64  `json:"amount"`
	Fee          int64  `json:"fee"`
	ExpiryHeight int64  `json:"expiry_height"`
	Nonce        uint64 `json:"nonce"`
	PublicKey    []byte `json:"public_key"`
	Signature    []byte `json:"signature"`
	IsCoinbase   bool   `json:"is_coinbase"`
	Commitment   []byte `json:"commitment,omitempty"`
}

// isCoinbaseSender gönderenin çevrilmeden geçen coinbase sabiti olduğunu söyler. Sabit yalnızca
// coinbase işaretiyle birlikte geçer: işaretsiz bir işlemde bir hesap kimliği ya da adres
// olmadığı için çevrilemez ve reddedilir.
func isCoinbaseSender(coinbase bool, sender string) bool {
	return coinbase && sender == core.CoinbaseSender
}

// FromCore işlemi network ağının adresleriyle gösterir. Dilimler (açık anahtar, imza, taahhüt)
// kopyalanmaz: görünüm yalnızca okunmalıdır. Hata, işlemdeki gönderen ya da alıcının bir hesap
// kimliği olmadığını söyler; zincirden okunan işlemde bu bozuk veridir.
func FromCore(network string, tx *core.Transaction) (Tx, error) {
	out := Tx{Sender: tx.Sender, Amount: tx.Amount, Fee: tx.Fee, ExpiryHeight: tx.ExpiryHeight, Nonce: tx.Nonce,
		PublicKey: tx.PublicKey, Signature: tx.Signature, IsCoinbase: tx.IsCoinbase, Commitment: tx.Commitment}
	if !isCoinbaseSender(tx.IsCoinbase, tx.Sender) {
		a, err := address.Encode(network, tx.Sender)
		if err != nil {
			return Tx{}, fmt.Errorf("%w: %w", ErrSender, err)
		}
		out.Sender = string(a)
	}
	a, err := address.Encode(network, tx.Receiver)
	if err != nil {
		return Tx{}, fmt.Errorf("%w: %w", ErrReceiver, err)
	}
	out.Receiver = string(a)
	return out, nil
}

// ToCore görünümü zincirdeki işleme çevirir: gönderen ve alıcı network ağının adresi olmalıdır
// (address.Decode: yazım denetimi, ağ öneki). Dilimler kopyalanmaz. İşlemin geçerliliğini
// denetlemez; onu havuz ve uzlaşma kuralları yapar (core).
func (t *Tx) ToCore(network string) (core.Transaction, error) {
	out := core.Transaction{Sender: t.Sender, Amount: t.Amount, Fee: t.Fee, ExpiryHeight: t.ExpiryHeight, Nonce: t.Nonce,
		PublicKey: t.PublicKey, Signature: t.Signature, IsCoinbase: t.IsCoinbase, Commitment: t.Commitment}
	if !isCoinbaseSender(t.IsCoinbase, t.Sender) {
		id, err := address.Decode(network, t.Sender)
		if err != nil {
			return core.Transaction{}, fmt.Errorf("%w: %w", ErrSender, err)
		}
		out.Sender = id
	}
	id, err := address.Decode(network, t.Receiver)
	if err != nil {
		return core.Transaction{}, fmt.Errorf("%w: %w", ErrReceiver, err)
	}
	out.Receiver = id
	return out, nil
}
