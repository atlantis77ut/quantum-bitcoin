package core

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
)

// Dışarıda (havuz sunucusunda, ayrı bir kazıcı programında) kazılan işin yardımcıları
// (docs/HAVUZ.md). Uzlaşma kuralı değildir ve PoW'a ikinci bir yol açmaz: payın isabetini
// Block.PowHit verir, dışarıda bulunan blok zincire yalnızca SubmitBlock ile, kendi kazımımızla aynı
// denetimden geçerek girer.

// HeaderBytes bloğun sabit düzenli başlığıdır (headerBytes): kimliğin ve PoW girdisinin özetlendiği
// baytlar. Özet alanları kanonik değilse ErrBadHash döner.
func (b *Block) HeaderBytes() ([HeaderSize]byte, error) {
	hdr, ok := b.headerBytes()
	if !ok {
		return hdr, fmt.Errorf("%w: başlık kodlanamıyor", ErrBadHash)
	}
	return hdr, nil
}

// ParseHeader headerBytes'ın tersidir: başlığın alanlarını ve kimliğini taşıyan, işlemsiz bir blok
// döndürür. Hiçbir alan denetlenmez; her 96 bayt bir başlıktır.
func ParseHeader(hdr [HeaderSize]byte) *Block {
	id := hashHeader(hdr[:])
	return &Block{
		Nonce:      binary.BigEndian.Uint64(hdr[0:8]),
		Version:    binary.BigEndian.Uint32(hdr[8:12]),
		Index:      int64(binary.BigEndian.Uint64(hdr[12:20])),
		Timestamp:  int64(binary.BigEndian.Uint64(hdr[20:28])),
		Bits:       binary.BigEndian.Uint32(hdr[28:32]),
		PrevHash:   hex.EncodeToString(hdr[32:64]),
		MerkleRoot: hex.EncodeToString(hdr[64:96]),
		Hash:       hex.EncodeToString(id[:]),
	}
}

// cpuBackend işlemci kazımının (mineRound) MineBackend yüzüdür: zinciri olmayan kazıcı programı GPU
// ile işlemciyi aynı döngüden sürer. Düğümün kendi işlemci kazımı bunu kullanmaz (Mine).
type cpuBackend struct {
	p       *Params
	workers int
}

// NewCPUBackend p ağında workers parçacıkla tarayan tablosuz işlemci kazıcısıdır.
func NewCPUBackend(p *Params, workers int) (MineBackend, error) {
	if p == nil || workers < 1 || workers > MaxMineWorkers {
		return nil, fmt.Errorf("%w: kazım iş parçacığı sayısı 1 ile %d arasında olmalı", ErrBadParams, MaxMineWorkers)
	}
	return &cpuBackend{p: p, workers: workers}, nil
}

// Scan MineBackend'i uygular. count parçacıklara eşit bölünemiyorsa tek parçacıkla taranır: aralığın
// dışına çıkılmaz. Nonce bulununca diğer parçacıklar durur; aralığın kalanı denenmemiş olabilir.
func (c *cpuBackend) Scan(hdr [HeaderSize]byte, target [32]byte, start, count uint64) (uint64, bool, error) {
	workers, chunk := c.workers, count/uint64(c.workers)
	if count%uint64(c.workers) != 0 {
		workers, chunk = 1, count
	}
	height := int64(binary.BigEndian.Uint64(hdr[headerHeightStart:headerHeightEnd]))
	return mineRound(c.p, hdr, height, start, chunk, workers, &target)
}

// RoundSize parçacık başına mineChunk nonce'dur (~0,1 sn).
func (c *cpuBackend) RoundSize() uint64 { return uint64(c.workers) * mineChunk }

// Name loglar içindir.
func (c *cpuBackend) Name() string { return fmt.Sprintf("işlemci (%d iş parçacığı)", c.workers) }
