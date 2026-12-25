package core

// Uzlaşma (consensus) parametreleri. Değiştirmeden önce kullanıcıya sorulmalı.
const (
	Coin           int64 = 100_000_000     // 1 KUANTBTC = 10^8 taban birim; tüm tutarlar taban birim cinsindendir
	CoinbaseSender       = "SYSTEM_REWARD" // Ödül işlemlerinin göndereni
	MaxTxPerBlock        = 250             // Coinbase hariç blok başına en fazla işlem (bayt bütçesi, aşağıda)
	MaxFutureDrift       = 5 * 60          // Saniye (FTL): blok zamanı yerel saatten en fazla bu kadar ileride olabilir
	MedianTimeSpan       = 11              // Blok zamanı son N bloğun medyanından büyük olmalı
)

// MaxTxPerBlock blok başına bayt bütçesidir (kullanıcı kararı 2026-11-15, devils-advocate sonrası):
// işlem dışı alanlar sabit uzunluklu (açık anahtar, imza, adresler) olduğundan sayı boyutu sınırlar,
// dolu blok ~1,8 MB JSON'dur (işlem başına ~7,2 KB: base64 açık anahtar ve imza). Uzlaşma ücretsiz
// işlemi kabul ettiğinden madenci kendi bloğunu bedava doldurabilir; disk büyümesinin tek sınırı
// budur (bloklar diske JSON yazıldığından dolu bloklarda ~2,6 GB/gün, 60 sn'de). Genesis'ten
// sonra artırmak hard fork, düşürmek madenci çoğunluğuyla yumuşak çatal ister.

// MaxFutureDrift blok süresinin katı değil, mutlak bir süredir: dürüst düğümlerin saat
// kayması blok süresiyle küçülmez (kullanıcı kararı, 2026-11-08). LWMA'nın pencere uzunluğu
// N seçildiğinde N·TargetSpacing/20 üst sınırına göre yeniden sınanmalıdır. Zaman yalnızca
// yerel saatten okunur; eşlerden ayarlanmış ağ zamanı kullanılmaz.

// Block başlık alanları (Version..Nonce) ve işlemlerden oluşur. Hash yalnızca sabit
// boyutlu başlığın özetidir (bkz. header.go); işlemler MerkleRoot ile bağlanır.
type Block struct {
	Version      uint32        `json:"version"`
	Index        int64         `json:"index"`
	Timestamp    int64         `json:"timestamp"`
	Transactions []Transaction `json:"transactions"`
	PrevHash     string        `json:"prev_hash"`
	MerkleRoot   string        `json:"merkle_root"`
	Bits         uint32        `json:"bits"`
	Nonce        uint64        `json:"nonce"`
	Hash         string        `json:"hash"`
}

// genesisPrevHash genesis'in önceki blok özetidir (yok: 32 sıfır bayt).
const genesisPrevHash = "0000000000000000000000000000000000000000000000000000000000000000"

// NewGenesisBlock ağın sabit genesis bloğunu parametrelerden deterministik olarak üretir.
// Premine yoktur: tek işlem, tutarı sıfır olan ve alıcısı genesis mesajından türetilen
// bir coinbase'dir. Blok, ağın başlangıç hedefine sabit nonce ile kazılmıştır; özetin
// p.GenesisHash'e eşit olduğu NewBlockchain'de ve testlerde doğrulanır.
func NewGenesisBlock(p *Params) (*Block, error) {
	if p == nil || p.GenesisHash == "" {
		return nil, ErrNoGenesis
	}
	return genesisCandidate(p), nil
}

// genesisCandidate p'nin genesis alanlarından (zaman damgası, mesaj, nonce) ve başlangıç hedefinden
// bloğu kurar; p.GenesisHash'e bakmaz. NewGenesisBlock'un ürettiği blok budur. Genesis kazım aracı
// (launchmine.go) özeti henüz bilinmeyen adayın başlığını da bununla kurar: aranan başlık ile
// düğümün sonradan kuracağı genesis aynı koddan çıkar.
func genesisCandidate(p *Params) *Block {
	coinbase := Transaction{
		Sender:     CoinbaseSender,
		Receiver:   p.GenesisReceiver(),
		Amount:     0,
		Nonce:      0, // yükseklik
		IsCoinbase: true,
		Commitment: make([]byte, CoinbaseCommitmentSize),
	}
	block := &Block{
		Version:      BlockVersion,
		Index:        0,
		Timestamp:    p.GenesisTimestamp,
		Transactions: []Transaction{coinbase},
		PrevHash:     genesisPrevHash,
		Bits:         p.Bits,
		Nonce:        p.GenesisNonce,
	}
	block.MerkleRoot = block.ComputeMerkleRoot()
	block.Hash = block.CalculateHash()
	return block
}
