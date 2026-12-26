package core

import (
	"math/big"
	"testing"
)

func TestParseHeaderIsInverse(t *testing.T) {
	bc := newTestChain(t)
	b, err := bc.GetLatestBlock()
	if err != nil {
		t.Fatal(err)
	}
	hdr, err := b.HeaderBytes()
	if err != nil {
		t.Fatal(err)
	}
	p := ParseHeader(hdr)
	if p.Hash != b.Hash || p.Index != b.Index || p.Nonce != b.Nonce || p.Timestamp != b.Timestamp || p.Bits != b.Bits ||
		p.PrevHash != b.PrevHash || p.MerkleRoot != b.MerkleRoot || p.Version != b.Version || len(p.Transactions) != 0 {
		t.Fatalf("çözülen başlık %+v, beklenen %+v", p, b)
	}
	if again, err := p.HeaderBytes(); err != nil || again != hdr {
		t.Fatalf("yeniden kodlanan başlık farklı (%v)", err)
	}
	if _, err := (&Block{PrevHash: "AB", MerkleRoot: b.MerkleRoot}).HeaderBytes(); err == nil {
		t.Fatal("kanonik olmayan özetle başlık kodlandı")
	}
}

// TestCPUBackend işlemci arka ucunun verilen aralıkta kaldığını ve bulduğu nonce'un tek PoW giriş
// noktasından geçtiğini sınar.
func TestCPUBackend(t *testing.T) {
	for _, n := range []int{0, -1, MaxMineWorkers + 1} {
		if _, err := NewCPUBackend(RegtestParams, n); err == nil {
			t.Fatalf("%d iş parçacığı kabul edildi", n)
		}
	}
	be, err := NewCPUBackend(RegtestParams, 3)
	if err != nil {
		t.Fatal(err)
	}
	if be.RoundSize() != 3*mineChunk {
		t.Fatalf("tur boyu %d", be.RoundSize())
	}
	target, err := TargetFromBits(RegtestParams.Bits)
	if err != nil {
		t.Fatal(err)
	}
	hdr, err := (&Block{Version: BlockVersion, Index: 9, Timestamp: 1, Bits: RegtestParams.Bits, PrevHash: genesisPrevHash,
		MerkleRoot: genesisPrevHash}).HeaderBytes()
	if err != nil {
		t.Fatal(err)
	}
	for _, count := range []uint64{be.RoundSize(), 200} { // 200 üçe bölünmez
		start := uint64(0xffff) << 48
		n, found, err := be.Scan(hdr, targetBytes(target), start, count)
		if err != nil || !found || n-start >= count {
			t.Fatalf("sayı %d: nonce %x, bulundu %v, hata %v", count, n, found, err)
		}
		if _, err := checkNonce(RegtestParams, hdr, 9, n); err != nil {
			t.Fatal(err)
		}
	}
	if _, found, err := be.Scan(hdr, targetBytes(new(big.Int)), 0, 6); err != nil || found {
		t.Fatalf("sıfır hedefte bulundu %v, hata %v", found, err)
	}
}
