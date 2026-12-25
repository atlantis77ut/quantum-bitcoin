// Package wallet KuantBTC komut satırı cüzdanının kitaplığıdır: anahtar türetme, yedek kodu,
// şifreli cüzdan dosyası, düğüm istemcisi ve gönderim kuralları. Tasarım, biçimler ve tehdit
// modeli: docs/CUZDAN.md.
package wallet

import (
	"bytes"
	"crypto/hmac"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/crypto"
)

// MasterSize ana sırrın bayt uzunluğudur. Ana sır yedek kodunun taşıdığı ve cüzdan dosyasında
// şifreli saklanan tek gizli değerdir; cüzdanın bütün anahtarları ondan türetilir.
const MasterSize = 32

// keyTag anahtar türetmenin alan ayırıcısıdır. Değişirse aynı yedek kodu başka adresler üretir;
// bu yüzden yalnızca yedek kodunun sürümüyle birlikte değişebilir.
const keyTag = "QBTC-WALLET-KEY-v1"

var (
	ErrMainnetClosed   = errors.New("mainnet cüzdanı bu sürümle açılamaz: yedek kodu ve dosya biçimi lansmana kadar değişebilir")
	ErrUnknownNetwork  = errors.New("bilinmeyen ağ")
	ErrBadMaster       = errors.New("ana sır geçersiz")
	ErrNetworkMismatch = errors.New("cüzdanın ağı ile işlemin ağı farklı")
	ErrSignCheck       = errors.New("imzalanan işlem düğümün doğrulamasından geçmedi")
)

// CheckNetwork ağın cüzdan açmaya açık olduğunu denetler. Mainnet bilerek kapalıdır (kullanıcı
// kararı 2026-12-24): lansmandan önceki sürümlerle açılan cüzdan gerçek ağda geçerli olmaz,
// böylece yedek kodu ve dosya biçimi lansmana kadar düzeltilebilir kalır. Mainnet buraya
// eklendiği an o biçimler donar (docs/CUZDAN.md). Ödeme bağlantısının kilidi ayrıdır
// (payuri.CheckNetwork, kullanıcı kararı 2026-12-25): bu kilit kalkarken o kendiliğinden kalkmaz
// ve şartları sağlanmadan kaldırılmaz (docs/CUZDAN.md, "Mainnet'ten önce" madde 6).
func CheckNetwork(name string) error {
	switch name {
	case "testnet", "regtest":
		return nil
	case "mainnet":
		return ErrMainnetClosed
	}
	return fmt.Errorf("%w: %q (testnet, regtest)", ErrUnknownNetwork, name)
}

// Key açılmış bir cüzdandır: ana sır ve ondan türetilen ML-DSA-65 anahtarı (0 numaralı adres).
// Hesabın iki yazımı vardır: id zincirdeki addır (hesap kimliği, crypto/account.go; işlemlere bu
// yazılır ve imzalanır), address insanların gördüğü metindir (aynı kimlik, ağın öneki ve yazım
// denetimiyle; address paketi). Cüzdan kullanıcıya yalnızca adresi gösterir.
type Key struct {
	network string
	master  []byte
	priv    *mldsa.PrivateKey
	pub     []byte
	id      string
	address address.Address
}

// NewKey işletim sisteminin rastgeleliğinden yeni bir ana sır üretir ve cüzdanı kurar.
func NewKey(network string) (*Key, error) {
	master := make([]byte, MasterSize)
	if _, err := rand.Read(master); err != nil {
		return nil, err
	}
	defer clear(master)
	return KeyFromMaster(network, master)
}

// KeyFromMaster ana sırdan cüzdanı kurar; ana sırrı kopyalar. Anahtar Go'nun crypto/mldsa
// paketiyle FIPS 204 tohumundan üretilir: aynı ana sır ve ağ her zaman aynı adresi verir.
func KeyFromMaster(network string, master []byte) (*Key, error) {
	if err := CheckNetwork(network); err != nil {
		return nil, err
	}
	if len(master) != MasterSize {
		return nil, fmt.Errorf("%w: %d bayt, beklenen %d", ErrBadMaster, len(master), MasterSize)
	}
	seed := accountSeed(master, network, 0)
	defer clear(seed)
	priv, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), seed)
	if err != nil {
		return nil, fmt.Errorf("anahtar tohumdan üretilemedi: %w", err)
	}
	pub := priv.PublicKey().Bytes()
	if len(pub) != crypto.PublicKeySize {
		return nil, fmt.Errorf("açık anahtar %d bayt, beklenen %d", len(pub), crypto.PublicKeySize)
	}
	id := crypto.AccountIDFromPublicKey(pub)
	text, err := address.Encode(network, id)
	if err != nil {
		return nil, fmt.Errorf("adres yazılamadı: %w", err)
	}
	return &Key{network: network, master: append([]byte(nil), master...), priv: priv, pub: pub, id: id, address: text}, nil
}

// accountSeed ana sırdan index numaralı adresin ML-DSA-65 tohumunu (FIPS 204 ξ, 32 bayt) türetir:
// HMAC-SHA256(anahtar: ana sır, ileti: keyTag ‖ 0x00 ‖ ağ adı ‖ 0x00 ‖ index), index 4 baytlık
// büyük-endian sayıdır. Ağ adı iletidedir: aynı yedek kodu her ağda başka bir adres verir. Bu
// sürüm yalnızca index 0'ı kullanır; formül, ileride açılacak adresler aynı koddan kurtarılsın
// diye şimdiden sabittir (bağımsız vektörler: scripts/cuzdan_vektor.py).
func accountSeed(master []byte, network string, index uint32) []byte {
	mac := hmac.New(sha256.New, master)
	mac.Write([]byte(keyTag))
	mac.Write([]byte{0})
	mac.Write([]byte(network))
	mac.Write([]byte{0})
	var i [4]byte
	binary.BigEndian.PutUint32(i[:], index)
	mac.Write(i[:])
	return mac.Sum(nil)
}

// Network cüzdanın ağıdır.
func (k *Key) Network() string {
	return k.network
}

// Address cüzdanın adresidir: ağın önekini ve yazım denetimini taşıyan metin. Para almak için
// verilen ve kullanıcıya gösterilen budur.
func (k *Key) Address() address.Address {
	return k.address
}

// AccountID adresin gösterdiği hesap kimliğidir: işlemlerde ve zincirde geçen ad. Kullanıcıya
// gösterilmez; düğüme adres gönderilir (docs/CUZDAN.md, adres).
func (k *Key) AccountID() string {
	return k.id
}

// RecoveryCode ana sırrın kâğıda yazılan biçimidir (recovery.go). Kodu bilen parayı harcar.
func (k *Key) RecoveryCode() string {
	return EncodeRecovery(k.network, k.master)
}

// CheckRecovery yazılan yedek kodunun bu cüzdanın kodu olduğunu denetler. Yazım bozuksa
// ErrBadRecovery, kod başka ise ErrRecoveryMismatch döner; ikincisi kâğıtta hangi grupların yanlış
// olduğunu söyler (cüzdan açıkken doğru kod bilinir, sağlamadan tahmin gerekmez).
func (k *Key) CheckRecovery(text string) error {
	network, raw, err := splitRecovery(text)
	if err != nil {
		return err
	}
	defer clear(raw)
	if network != k.network {
		return fmt.Errorf("%w: kod %s ağı için, cüzdan %s ağında", ErrRecoveryMismatch, network, k.network)
	}
	want := append(append([]byte(nil), k.master...), recoveryChecksum(k.network, k.master)...)
	defer clear(want)
	var wrong []string
	for g := 0; g < recoveryGroups; g++ {
		if !bytes.Equal(groupBytes(raw, g), groupBytes(want, g)) {
			wrong = append(wrong, strconv.Itoa(g+1))
		}
	}
	if len(wrong) > 0 {
		return fmt.Errorf("%w: yanlış gruplar: %s", ErrRecoveryMismatch, strings.Join(wrong, ", "))
	}
	return nil
}

// SignTx işlemi cüzdanın anahtarıyla, verilen ağın imza alanında imzalar; Sender ve PublicKey
// alanlarını doldurur. İmza crypto/mldsa ile atılır (korumalı: her imzaya taze rastgelelik
// katılır) ve dönmeden önce düğümün kullandığı yolla, liboqs ile doğrulanır
// (core.Transaction.VerifyStateless). İki gerçekleme anlaşamazsa ya da işlemin biçimi geçersizse
// imza silinir ve hata döner: düğümün reddedeceği bir imza cüzdandan çıkmaz.
func (k *Key) SignTx(tx *core.Transaction, p *core.Params) error {
	if p == nil || p.Name != k.network {
		return ErrNetworkMismatch
	}
	domain, err := p.SigDomain()
	if err != nil {
		return err
	}
	tx.Sender = k.id
	tx.PublicKey = append([]byte(nil), k.pub...)
	sig, err := k.priv.Sign(nil, tx.SigningBytes(domain), nil)
	if err != nil {
		return fmt.Errorf("imza atılamadı: %w", err)
	}
	tx.Signature = sig
	if err := tx.VerifyStateless(p); err != nil {
		tx.Signature = nil
		return fmt.Errorf("%w: %w", ErrSignCheck, err)
	}
	return nil
}

// Wipe bellekteki ana sırrı sıfırlar. En iyi çabadır: crypto/mldsa anahtarının ve Go çalışma
// zamanının tuttuğu kopyalar silinemez (docs/CUZDAN.md, sınırlar).
func (k *Key) Wipe() {
	clear(k.master)
}
