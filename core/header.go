package core

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
)

// BlockVersion desteklenen tek başlık sürümüdür.
const BlockVersion uint32 = 1

// HeaderSize sabit boyutlu başlığın bayt uzunluğudur.
//
// Düzen (büyük-endian):
//
//	[0:8]   nonce        ─ PoW girdisine (msg) girmez; Autolykos v2'ye nonce olarak verilir
//	[8:12]  version      ┐
//	[12:20] height       │
//	[20:28] timestamp    │ PoW girdisi: msg = SHA256(etiket ‖ başlık[8:96]) (pow.go)
//	[28:32] bits         │
//	[32:64] prev_hash    │
//	[64:96] merkle_root  ┘
//
// Blok kimliği 96 baytın tamamının SHA256d özetidir (hashHeader). İş ispatı kimlikten ayrıdır:
// Autolykos v2 isabeti aynı 96 bayttan üretilir (pow.go) ve hedefle karşılaştırılan odur. Düzen
// SHA256d kazımı dönemindendir (nonce ilk 64 baytlık SHA-256 bloğunda, toplam 96 bayt); PoW
// geçişinde (docs/MAINNET-ONCESI.md madde 7) değiştirilmemiştir.
const HeaderSize = 96

var (
	ErrBadVersion    = errors.New("desteklenmeyen blok sürümü")
	ErrBadMerkleRoot = errors.New("merkle kökü işlemlerle eşleşmiyor")
)

// decodeHash yalnızca kanonik (64 küçük harf hex) özetleri kabul eder; böylece aynı
// baytlara karşılık gelen farklı metin (ör. büyük harf) aynı bloğun takma adı olamaz.
func decodeHash(s string) ([32]byte, bool) {
	var h [32]byte
	if len(s) != 64 {
		return h, false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return h, false
		}
	}
	if _, err := hex.Decode(h[:], []byte(s)); err != nil {
		return h, false
	}
	return h, true
}

// headerBytes başlığı sabit düzende kodlar; özet alanları kanonik değilse hata döner.
func (b *Block) headerBytes() ([HeaderSize]byte, bool) {
	var hdr [HeaderSize]byte
	prev, ok := decodeHash(b.PrevHash)
	if !ok {
		return hdr, false
	}
	root, ok := decodeHash(b.MerkleRoot)
	if !ok {
		return hdr, false
	}
	binary.BigEndian.PutUint64(hdr[0:8], b.Nonce)
	binary.BigEndian.PutUint32(hdr[8:12], b.Version)
	binary.BigEndian.PutUint64(hdr[12:20], uint64(b.Index))
	binary.BigEndian.PutUint64(hdr[20:28], uint64(b.Timestamp))
	binary.BigEndian.PutUint32(hdr[28:32], b.Bits)
	copy(hdr[32:64], prev[:])
	copy(hdr[64:96], root[:])
	return hdr, true
}

func hashHeader(hdr []byte) [32]byte {
	first := sha256.Sum256(hdr)
	return sha256.Sum256(first[:])
}

// checkedHeader her doğrulama yolunun ilk adımıdır (docs/MAINNET-ONCESI.md madde 7, denetim sırası):
// biçim → sürüm → kimlik. Biçim: özet alanları (Hash, PrevHash, MerkleRoot) kanonik olmalıdır. Sürüm:
// BlockVersion. Kimlik: Hash başlığın SHA256d özetidir. Başlığı bir kez kodlar ve kimliğin özetlendiği
// diziyi döndürür; PoW (checkPoW) aynı diziden denetlenir, ikinci bir kodlama yapılmaz.
//
// Kimlik diğer her denetimden önce doğrulanır: sonraki denetimlerin ve verilen her kararın (bilinen
// blok, ret önbelleği, senkronizasyon tetikleme) konusu bloğun ilan ettiği değil, gerçek özetidir.
// Dürüst bir bloğun özetini ilan edip alanlarını değiştiren blok burada ErrBadHash ile düşer. Hata
// ErrBadHash ya da ErrBadVersion'dır; durum değiştirmez.
func (b *Block) checkedHeader() ([HeaderSize]byte, error) {
	hdr, ok := b.headerBytes()
	id, okID := decodeHash(b.Hash)
	if !ok || !okID {
		return [HeaderSize]byte{}, ErrBadHash
	}
	if b.Version != BlockVersion {
		return [HeaderSize]byte{}, ErrBadVersion
	}
	if id != hashHeader(hdr[:]) {
		return [HeaderSize]byte{}, ErrBadHash
	}
	return hdr, nil
}

// CalculateHash başlığın çift SHA-256 özetini hex olarak döndürür. İşlemler özete
// yalnızca MerkleRoot üzerinden bağlanır; kökün işlemlerle eşleştiği ayrıca doğrulanmalıdır.
func (b *Block) CalculateHash() string {
	hdr, ok := b.headerBytes()
	if !ok {
		return "" // boş özet hiçbir doğrulamadan geçmez
	}
	h := hashHeader(hdr[:])
	return hex.EncodeToString(h[:])
}

// MineBlock sürümü, hedefi ve Merkle kökünü ayarlar; ardından p ağında, bloğun kendi yüksekliğinde
// (Index) isabeti hedefi karşılayan ilk nonce'u b.Nonce'tan başlayarak arar ve kimliği (Hash) yazar.
// Tarama işlemci kazımıyla aynıdır (scanNonces: tablosuz, isabet powHitHeader'dan); tek parçacıkla
// ve durdurulmadan çalışır, bu yüzden yalnızca kolay hedefler içindir (testler ve araçlar; düğüm Mine
// ile kazar). Bulunan nonce burada checkPoW'dan geçirilmez: blok zincire girerken geçer.
//
// Hedef çözülemezse ErrBadBits, özet alanları kanonik değilse ErrBadHash, PoW girdileri geçersizse
// (parametreler, tohum alanının dışındaki yükseklik) powHitHeader'ın hatası, b.Nonce'tan sonraki hiçbir
// nonce hedefi karşılamıyorsa ErrInsufficientPoW döner. Testlerin kural dışı (powLimit'ten kolay)
// hedeflerle blok üretebilmesi için yalnızca compact çözümü şarttır.
func (b *Block) MineBlock(p *Params, bits uint32) error {
	target, ok := compactToBig(bits)
	if !ok {
		return ErrBadBits
	}
	b.Version = BlockVersion
	b.Bits = bits
	b.MerkleRoot = b.ComputeMerkleRoot()
	hdr, ok := b.headerBytes()
	if !ok {
		return ErrBadHash
	}
	tgt := targetBytes(target)
	// b.Nonce'tan 2^64 - 2'ye kadar: sayaç sarmaz, aynı nonce iki kez denenmez (deneme sayısı uint64'e
	// sığsın diye son nonce dışarıda kalır).
	nonce, found, _, err := scanNonces(p, hdr, b.Index, b.Nonce, math.MaxUint64-b.Nonce, &tgt, nil)
	if err != nil {
		return err
	}
	if !found {
		return ErrInsufficientPoW
	}
	b.Nonce = nonce
	b.Hash = b.CalculateHash()
	return nil
}
