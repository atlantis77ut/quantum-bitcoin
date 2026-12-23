package core

import "math/big"

// İş ve zamana dayalı onay göstergesi (CLAUDE.md mainnet engeli). Blok sayısı tek başına
// kesinlik ölçüsü değildir: mutlak ASERT'te uzun bir duraklamadan sonra biriken açık, taban
// zorluğunda saniyeler içinde kazılan bir blok seli olarak boşalır ve "100 onay" anlamsızlaşır.
// Bu yüzden onaylar üç ölçüyle birlikte bildirilir:
//
//   - Work: bloğun ve üzerine eklenen tüm blokların toplam işi (onu geri almak için yeniden
//     yapılması gereken iş). Taban zorluğundaki sel, taban başlangıç hedefinden belirgin
//     kolaysa neredeyse iş eklemez.
//   - ElapsedSeconds: ucun medyan zamanı ile bloğun medyan zamanı arasındaki fark. Damgası
//     kazıldığı an olan bir sel onu ancak gerçek saat kadar ilerletir; ucun son 11 bloğunun
//     çoğunu kazan biri damgaları FTL'ye dayayarak FTL (300 sn) kadar şişirebilir, bloğun
//     çevresindeki blokların çoğunu da kazandıysa onun medyan zamanını geride tutarak daha
//     fazla; eşikler bu payı hesaba katmalıdır. İşlem uzun bir duraklamadan sonraki
//     bloklardaysa bu pay sınır değildir: damga yalnızca ebeveynin medyan zamanından büyük
//     olmak zorundadır, duraklamanın boşluğuna 60 sn aralıklı damgalarla dizilen sel saniyeler
//     içinde kazılsa da süre saatler gösterir. Onu yalnızca iş (Work, WorkInBlocks) ayırt eder.
//   - Blocks: klasik onay sayısı.
//
// AtFloor, bloğun ya da ucun zorluk tabanında (Params.PowLimitBits) olduğunu söyler: zorluk daha
// aşağı inemediğinden hedef ağın hashrate'ini göstermez ve bloklar olabilecek en ucuz bloklardır.
// Alarm değildir (başlangıç hedefi tabana eşit olan ağda, ör. regtest'te, olağan durumdur) ama o
// sırada blok sayısı ve süre değil mutlak iş eşiği esas alınmalıdır.
//
// Entegrasyonlar (borsa vb.) üçünü birden eşik olarak kullanmalı; ayrıca derin reorg alarmı,
// eksik veri alarmı, en az zincir işinin altındaki uç ya da geride kalma (BehindBlocks > 0)
// onayların hiçbirine güvenilmemesi demektir.
// Uzlaşma kuralı değildir.

// Confirmation bir bloğun ana zincirdeki onay bilgisidir.
type Confirmation struct {
	Blocks         int64    // uç = 1; ana zincirde değilse 0
	Work           *big.Int // bloğun ve torunlarının toplam işi (ana zincirde değilse 0)
	BlockWork      *big.Int // bloğun kendi işi (ana zincirde değilse nil); bkz. AttackDepth
	StartWork      *big.Int // başlangıç hedefindeki (Params.Bits) bir bloğun işi (ana zincirde değilse nil)
	ElapsedSeconds int64    // MTP(uç) − MTP(blok); ana zincirde değilse 0
	AtFloor        bool     // blok ya da uç zorluk tabanında; ana zincirde değilse false
	DeepReorg      bool     // derin reorg alarmı: onaylara güvenilmez
	MissingData    bool     // eksik ya da bozuk veri alarmı: düğüm daha çok işli zincire geçemeyebilir
	BelowMinWork   bool     // uç en az zincir işinin altında: düğüm senkronize değil
	BehindBlocks   int64    // bildiği ama geçemediği daha çok işli zincirin kaç blokluk iş gerisinde (behind.go)
}

// ConfirmationOf bir bloğun iş ve zamana dayalı onay bilgisini döndürür.
func (bc *Blockchain) ConfirmationOf(hash string) (Confirmation, error) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	c := Confirmation{
		Work:         new(big.Int),
		DeepReorg:    bc.deepReorg != nil,
		MissingData:  bc.dataAlarm != nil,
		BelowMinWork: bc.tip.work.Cmp(bc.params.minChainWork()) < 0,
		BehindBlocks: bc.behindLeadLocked(),
	}
	e, ok := bc.index[hash]
	if !ok || !bc.isMain(e) {
		return c, nil
	}
	c.Blocks = bc.tip.Height - e.Height + 1
	parentWork := new(big.Int)
	if e.Height > 0 {
		p, ok := bc.index[e.Prev]
		if !ok {
			return c, ErrCorruptState
		}
		parentWork = p.work
	}
	c.Work.Sub(bc.tip.work, parentWork)
	c.BlockWork = new(big.Int).Sub(e.work, parentWork)
	startWork, err := blockWork(bc.params.Bits)
	if err != nil {
		return c, err
	}
	c.StartWork = startWork
	c.AtFloor = e.Bits == bc.params.PowLimitBits || bc.tip.Bits == bc.params.PowLimitBits
	tipMTP, err := bc.mtpLocked(bc.tip.Hash, nil)
	if err != nil {
		return c, err
	}
	blockMTP, err := bc.mtpLocked(e.Hash, nil)
	if err != nil {
		return c, err
	}
	c.ElapsedSeconds = tipMTP - blockMTP
	return c, nil
}

// WorkInBlocks işi, ağın başlangıç hedefinde (Params.Bits) kazılmış blok sayısı cinsinden
// ifade eder: insan okuması için sabit bir ölçek (taban zorluğundaki sel çok küçük çıkar).
func (bc *Blockchain) WorkInBlocks(w *big.Int) float64 {
	ref, err := blockWork(bc.params.Bits)
	if err != nil || ref.Sign() == 0 || w == nil {
		return 0
	}
	f, _ := new(big.Rat).SetFrac(w, ref).Float64()
	return f
}
