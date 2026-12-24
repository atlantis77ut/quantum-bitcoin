package core

import (
	"encoding/binary"
	"math/big"
	"testing"

	"quantum-bitcoin/crypto"
)

// easierThanLimitBits powLimit'ten kolay (kural dışı) bir hedeftir: 2^255.
func easierThanLimitBits() uint32 {
	return bigToCompact(new(big.Int).Lsh(big.NewInt(1), 255))
}

// testParams testlerin ağıdır: en kolay hedef, sabit genesis.
var testParams = RegtestParams

// testExpiry testlerde süre kuralına takılmayacak kadar uzak bir son kullanma yüksekliğidir.
const testExpiry int64 = 1 << 40

// testReward regtest'in ilk dönem ödülüdür. Bunu kullanan testler yükseklik
// HalvingInterval'a (150) ulaşmadan biter; craftBlock ve fund bunu denetler.
var testReward = RegtestParams.InitialSubsidy

// newTestChain geçici dizinde, sabit saatli ve düşük zorluklu bir zincir açar.
func newTestChain(t *testing.T) *Blockchain {
	t.Helper()
	bc, err := NewBlockchain(t.TempDir(), testParams)
	if err != nil {
		t.Fatal(err)
	}
	clock := int64(1_900_000_000)
	bc.now = func() int64 { clock++; return clock }
	bc.retryDefer = 0 // yeniden gönderim seyreltmesi yalnızca kendi testinde (retry_test.go)
	t.Cleanup(func() { bc.Close() })
	return bc
}

func newKey(t *testing.T) *crypto.KeyPair {
	t.Helper()
	kp, err := crypto.GenerateQuantumKeys()
	if err != nil {
		t.Fatal(err)
	}
	return kp
}

// fund madenciye n blok kazdırarak n*testReward verir (ilk dönemde); ardından ödüller
// harcanabilir olsun diye olgunluk süresince başka bir adrese blok kazar.
func fund(t *testing.T, bc *Blockchain, kp *crypto.KeyPair, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		requireFirstEpoch(t, bc)
		if _, err := bc.AddBlock(nil, kp.AccountID); err != nil {
			t.Fatal(err)
		}
	}
	mature(t, bc)
}

// mature olgunluk süresince (CoinbaseMaturity blok) yeni bir adrese boş blok kazar: o ana
// kadarki bütün coinbase'ler harcanabilir olur.
func mature(t *testing.T, bc *Blockchain) {
	t.Helper()
	burn := newKey(t).AccountID
	for i := int64(0); i < bc.params.CoinbaseMaturity; i++ {
		requireFirstEpoch(t, bc)
		if _, err := bc.AddBlock(nil, burn); err != nil {
			t.Fatal(err)
		}
	}
}

func signedTx(t *testing.T, from *crypto.KeyPair, to string, amount int64, nonce uint64) Transaction {
	t.Helper()
	return signedTxFee(t, from, to, amount, 0, nonce)
}

func signedTxFee(t *testing.T, from *crypto.KeyPair, to string, amount, fee int64, nonce uint64) Transaction {
	t.Helper()
	tx := Transaction{Receiver: to, Amount: amount, Fee: fee, ExpiryHeight: testExpiry, Nonce: nonce}
	if err := tx.Sign(from, testParams); err != nil {
		t.Fatal(err)
	}
	return tx
}

// craftBlock zincir ucunun üzerine verilen işlemlerle (coinbase dahil) bir blok kazar;
// doğrulamadan geçmeyen blokları denemek için kullanılır.
func craftBlock(t *testing.T, bc *Blockchain, txs []Transaction) *Block {
	t.Helper()
	prev, err := bc.GetLatestBlock()
	if err != nil {
		t.Fatal(err)
	}
	requireFirstEpoch(t, bc)
	b := &Block{
		Index:        prev.Index + 1,
		Timestamp:    bc.now(),
		Transactions: txs,
		PrevHash:     prev.Hash,
	}
	mineAt(t, bc, b)
	return b
}

// testSeed height yüksekliğinin tablo tohumunun uzlaşma kodundan (PowSeed) ayrı yazılmış hesabıdır:
// height / E'nin 4 baytlık büyük-endian kodlaması. Aralık denetimi bilerek yoktur (negatif ya da tohuma
// sığmayan yükseklikte dönem numarası sessizce kırpılır): yardımcılar uzlaşmanın PoW'dan önce
// reddetmesi gereken başlıkları da kurabilmelidir. Geçerli yüksekliklerde PowSeed ile aynı değeri
// verdiğini TestPowTestHelpers sabitler.
func testSeed(p *Params, height int64) []byte {
	seed := make([]byte, AutolykosHeightSize)
	binary.BigEndian.PutUint32(seed, uint32(height/p.PowEpochBlocks))
	return seed
}

// testHit başlığın p ağında, seedHeight yüksekliğinin tohumuyla hesaplanan Autolykos v2 isabetidir.
// checkPoW'u ve powHitHeader'ı çağırmaz; tohumu testSeed'den alır. msg, M ve Autolykos fonksiyonu
// uzlaşmanınkidir: bunları Go'dan bağımsız vektörler sabitler (TestPowVectorFile, TestGenesisVectorFiles;
// ikisi de Python betiklerinden). Böylece testler yanlış dönemin tohumuyla kazılmış, yüksekliği tohum
// alanının dışında ya da başlıktaki yüksekliği başka olan bloklar kurabilir; uzlaşma kodu bunları
// üretmez. Uzlaşma koduna "PoW atla" kancası eklenmez: testler gerçek iş ispatı kazar.
func testHit(p *Params, hdr *[HeaderSize]byte, seedHeight int64) [32]byte {
	msg := powMessage(hdr)
	hit, err := AutolykosV2Hit(msg[:], hdr[:headerNonceSize], testSeed(p, seedHeight), p.PowTableSize, powM[:])
	if err != nil {
		panic(err)
	}
	return hit
}

// grind b'nin başlık alanlarını değiştirmeden (MineBlock'un aksine Version/Bits/MerkleRoot'a dokunmadan)
// nonce'u 0'dan başlayarak arar: seedHeight yüksekliğinin tohumuyla hesaplanan isabetin b.Bits hedefini
// karşılaması want olan ilk nonce'u yazar ve kimliği (Hash) yeniden hesaplar. Bits compact olarak
// çözülemiyorsa hiçbir isabet hedefi karşılamaz sayılır (want true ise arama anlamsızdır: panik).
func grind(p *Params, b *Block, seedHeight int64, want bool) {
	hdr, ok := b.headerBytes()
	if !ok {
		panic("grind: başlık kodlanamıyor")
	}
	target, ok := compactToBig(b.Bits)
	if !ok && want {
		panic("grind: hedefi çözülemeyen blok iş ispatı taşıyamaz")
	}
	for nonce := uint64(0); ; nonce++ {
		binary.BigEndian.PutUint64(hdr[:headerNonceSize], nonce)
		if meets := ok && hashMeetsTarget(testHit(p, &hdr, seedHeight), target); meets == want {
			b.Nonce = nonce
			b.Hash = b.CalculateHash()
			return
		}
	}
}

// regrind b'yi testlerin ağında, kendi yüksekliğinin (Index) tohumuyla yeniden kazar: o yükseklik için
// geçerli iş ispatı. Başlık alanlarına dokunmaz (grind).
func regrind(b *Block) {
	grind(testParams, b, b.Index, true)
}

// grindWrongSeed b'yi seedHeight yüksekliğinin tohumuyla kazar ve bulunan nonce'un b'nin kendi
// yüksekliğinin tohumuyla hedefi karşılamadığını da şart koşar: başka dönem için kazılmış, kendi
// yüksekliğinde iş ispatı olmayan blok. İki yükseklik aynı dönemdeyse tohum aynıdır ve böyle bir blok
// yoktur: panik.
func grindWrongSeed(p *Params, b *Block, seedHeight int64) {
	if string(testSeed(p, seedHeight)) == string(testSeed(p, b.Index)) {
		panic("grindWrongSeed: iki yükseklik aynı dönemde")
	}
	hdr, ok := b.headerBytes()
	target, okBits := compactToBig(b.Bits)
	if !ok || !okBits {
		panic("grindWrongSeed: başlık ya da hedef çözülemiyor")
	}
	for nonce := uint64(0); ; nonce++ {
		binary.BigEndian.PutUint64(hdr[:headerNonceSize], nonce)
		if hashMeetsTarget(testHit(p, &hdr, seedHeight), target) && !hashMeetsTarget(testHit(p, &hdr, b.Index), target) {
			b.Nonce = nonce
			b.Hash = b.CalculateHash()
			return
		}
	}
}

// minedOK b'nin kimliğinin başlığıyla tuttuğunu ve iş ispatını taşıdığını söyler: p ağında, kendi
// yüksekliğinin tohumuyla hesaplanan isabet b.Bits hedefini karşılar. İsabet test yardımcısından
// (testHit) gelir; tek PoW giriş noktasının (checkPoW) kararı onunla aynı olmalıdır. Kazıcının ürettiği
// blokları sınayan testler içindir: kazıcı isabeti uzlaşmanın çekirdeğinden alır, bu denetim almaz.
func minedOK(t *testing.T, p *Params, b *Block) bool {
	t.Helper()
	hdr := mustHeader(t, b)
	target, err := TargetFromBits(b.Bits)
	if err != nil {
		t.Fatal(err)
	}
	meets := hashMeetsTarget(testHit(p, &hdr, b.Index), target)
	if got := checkPoW(p, &hdr, b.Index) == nil; got != meets {
		t.Fatalf("blok %d: checkPoW kabul %v, test isabeti hedefi karşılıyor mu %v", b.Index, got, meets)
	}
	return meets && b.CalculateHash() == b.Hash
}

// mineAt coinbase nonce'u boşsa bloğun yüksekliğine ayarlar ve bloğu zincirin ağında, ebeveynine göre
// beklenen hedefle (ebeveyn bilinmiyorsa ucun hedefiyle) kazar.
func mineAt(t *testing.T, bc *Blockchain, b *Block) {
	t.Helper()
	if len(b.Transactions) > 0 && b.Transactions[0].IsCoinbase && b.Transactions[0].Nonce == 0 {
		b.Transactions[0].Nonce = uint64(b.Index)
	}
	bits, err := bc.BitsAfter(b.PrevHash)
	if err != nil {
		bits = bc.Bits()
	}
	if err := b.MineBlock(bc.params, bits); err != nil {
		t.Fatal(err)
	}
}

// requireFirstEpoch, testReward varsayan yardımcıların ilk yarılanmayı geçmesini engeller.
func requireFirstEpoch(t *testing.T, bc *Blockchain) {
	t.Helper()
	tip, err := bc.GetLatestBlock()
	if err != nil {
		t.Fatal(err)
	}
	if bc.params == RegtestParams && tip.Index+1 >= RegtestParams.HalvingInterval {
		t.Fatal("testReward ilk dönem içindir; bu test BlockSubsidy kullanmalı")
	}
}

func coinbaseTo(addr string) Transaction {
	return Transaction{Sender: CoinbaseSender, Receiver: addr, Amount: testReward, IsCoinbase: true, Commitment: make([]byte, CoinbaseCommitmentSize)}
}

// coinbaseWithFees ödül + verilen işlemlerin ücretleri kadar coinbase üretir.
func coinbaseWithFees(addr string, txs ...Transaction) Transaction {
	cb := coinbaseTo(addr)
	for _, tx := range txs {
		cb.Amount += tx.Fee
	}
	return cb
}

func mustBalance(t *testing.T, bc *Blockchain, addr string) int64 {
	t.Helper()
	b, err := bc.GetBalance(addr)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
