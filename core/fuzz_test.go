package core

import (
	"bytes"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"quantum-bitcoin/crypto"
)

// Güvenilmeyen girdinin çekirdekteki giriş noktalarının fuzz hedefleri (docs/TESTNET.md "Sınama"). Sıradan
// sınamada (go test) yalnızca tohumlar koşar.
//
// Zincir süreçten sürece aynıdır: anahtarlar sabit tohumdan üretilir, imzalar belirlenimcidir (ML-DSA'nın
// rastgelesiz kipi), bloklar sabit damgalarla nonce 0'dan kazılır, saat sabittir. Fuzz işçileri ayrı
// süreçlerdir; aynı girdi hepsinde ve bulgunun yeniden koşulduğu bilgisayarda aynı bloğu vermelidir.
//
// Rastgele değiştirilmiş blok kimlik denetiminde düşer. Hedefler bu yüzden değişikliği bir işlem dizisi
// olarak alır (fuzzOp) ve isteğe göre bloğu yeniden mühürler (fuzzSeal: Merkle kökü, iş ispatı, kimlik):
// geçersiz içerik kabulün ve durum denetiminin içine ulaşır.

// fuzzTipHash sabit zincirin ucudur; değişirse testdata altındaki girdiler başka blokları gösterir.
const fuzzTipHash = "6c5a777931f49815bb18932d5d00bbeb5821a0a6a3ab944600db6caee42b407b"

// fuzzMaxOps bir girdideki en çok değişikliktir, fuzzGrindTries iş ispatı aramasının sınırı: hedefi
// değiştirilmiş blokta arama bitmeyebilir (regtest'in kendi hedefinde ~16 deneme yeter).
const (
	fuzzMaxOps     = 8
	fuzzOpSize     = 10
	fuzzGrindTries = 128
)

type fuzzSigner struct {
	priv *mldsa.PrivateKey
	pub  []byte
	id   string
}

func newFuzzSigner(tb testing.TB, seed byte) *fuzzSigner {
	tb.Helper()
	priv, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), bytes.Repeat([]byte{seed}, 32))
	if err != nil {
		tb.Fatal(err)
	}
	pub := priv.PublicKey().Bytes()
	return &fuzzSigner{priv: priv, pub: pub, id: crypto.AccountIDFromPublicKey(pub)}
}

func (k *fuzzSigner) sign(tx *Transaction) {
	domain, err := testParams.SigDomain()
	if err != nil {
		panic(err)
	}
	tx.Sender, tx.PublicKey = k.id, bytes.Clone(k.pub)
	if tx.Signature, err = k.priv.SignDeterministic(tx.SigningBytes(domain), nil); err != nil {
		panic(err)
	}
}

func (k *fuzzSigner) pay(to string, amount, fee int64, nonce uint64) Transaction {
	tx := Transaction{Receiver: to, Amount: amount, Fee: fee, ExpiryHeight: 1000, Nonce: nonce}
	k.sign(&tx)
	return tx
}

// fuzzChain hedeflerin zinciridir: 8 blokluk ana zincir (6. blokta bir ödeme), uçla eşit işte saklı bir
// yan blok ve durumca geçersiz işaretli bir blok. Değişen zincir script'ten yeniden kurulur.
type fuzzChain struct {
	root       string
	seq        int
	bc         *Blockchain
	clock      int64
	script     []*Block
	base       string // değişmemiş zincirin özeti (digest)
	alice, bob *fuzzSigner
	miner      string

	blocks  []*Block      // değiştirilecek bloklar
	hashes  []string      // özet alanlarına konacak değerler
	headers []BlockHeader // ardışık başlıklar: 6.–14. blok
}

func newFuzzChain(f *testing.F) *fuzzChain {
	f.Helper()
	old := slog.Default()
	// Kayıtlar atılır ama biçimlenir: kayda yazılan alanların biçimlenmesi de sınanmış olur.
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug})))
	f.Cleanup(func() { slog.SetDefault(old) })

	c := &fuzzChain{root: f.TempDir(), alice: newFuzzSigner(f, 1), bob: newFuzzSigner(f, 2),
		miner: newFuzzSigner(f, 3).id}
	genesis, err := NewGenesisBlock(testParams)
	if err != nil {
		f.Fatal(err)
	}
	child := func(parent *Block, to string, mark byte, txs ...Transaction) *Block {
		cb := coinbaseWithFees(to, txs...)
		cb.Nonce, cb.Commitment[0] = uint64(parent.Index+1), mark
		b := &Block{Index: parent.Index + 1, Timestamp: parent.Timestamp + testParams.TargetSpacing,
			PrevHash: parent.Hash, Transactions: append([]Transaction{cb}, txs...)}
		if err := b.MineBlock(testParams, testParams.Bits); err != nil {
			f.Fatal(err)
		}
		return b
	}
	main := []*Block{genesis}
	for _, to := range []string{c.alice.id, c.bob.id, c.miner, c.miner, c.miner} {
		main = append(main, child(main[len(main)-1], to, 0))
	}
	main = append(main, child(main[5], c.miner, 0, c.alice.pay(c.bob.id, 10*Coin, 1000, 1)))
	main = append(main, child(main[6], c.miner, 0))
	main = append(main, child(main[7], c.miner, 0))
	tip := main[8]
	side := child(main[7], c.miner, 1)
	poor := child(tip, c.miner, 2, c.alice.pay(c.bob.id, 1000*Coin, 0, 2))
	c.script = append(append([]*Block{}, main[1:]...), side, poor)
	c.clock = tip.Timestamp + 600

	next := child(tip, c.miner, 0, c.alice.pay(c.bob.id, Coin, 2000, 2), c.bob.pay(c.alice.id, 2*Coin, 0, 1))
	ahead := []*Block{next}
	for len(ahead) < 6 {
		ahead = append(ahead, child(ahead[len(ahead)-1], c.miner, 0))
	}
	reorg := child(side, c.miner, 0, c.alice.pay(c.miner, 3*Coin, 1, 2))
	c.blocks = []*Block{next, child(tip, c.miner, 3), reorg, ahead[2], child(poor, c.miner, 0), main[6], side, poor, genesis}
	for _, b := range append(append(append([]*Block{}, main[6:]...), ahead...), side, poor) {
		c.headers = append(c.headers, BlockHeader{Version: b.Version, Index: b.Index, Timestamp: b.Timestamp,
			PrevHash: b.PrevHash, MerkleRoot: b.MerkleRoot, Bits: b.Bits, Nonce: b.Nonce, Hash: b.Hash})
	}
	c.hashes = []string{genesis.Hash, main[7].Hash, tip.Hash, side.Hash, poor.Hash, next.Hash, ahead[1].Hash,
		"", strings.ToUpper(tip.Hash), tip.Hash[:63], strings.Repeat("z", 64), strings.Repeat("0", 64), "lh"}

	c.open(f)
	f.Cleanup(func() { c.bc.Close() })
	if c.bc.TipHash() != fuzzTipHash {
		f.Fatalf("sabit zincirin ucu %s, beklenen %s", c.bc.TipHash(), fuzzTipHash)
	}
	return c
}

// open zinciri boş bir dizinde script'ten kurar.
func (c *fuzzChain) open(tb testing.TB) {
	tb.Helper()
	c.seq++
	bc, err := NewBlockchain(filepath.Join(c.root, strconv.Itoa(c.seq)), testParams)
	if err != nil {
		tb.Fatal(err)
	}
	bc.now = func() int64 { return c.clock }
	bc.retryDefer = 0
	for i, b := range c.script {
		err := bc.AcceptBlock(b)
		if last := i == len(c.script)-1; (last && !errors.Is(err, ErrInsufficientBal)) || (!last && err != nil) {
			tb.Fatalf("sabit zincirin %d. bloğu: %v", i, err)
		}
	}
	bc.rejected = rejectCache{}
	bc.bodyChecks.Store(0)
	c.bc = bc
	c.base = c.digest(tb)
	c.checkMoney(tb)
}

// reset zinciri başlangıç durumuna getirir.
func (c *fuzzChain) reset(tb testing.TB) {
	tb.Helper()
	if c.digest(tb) == c.base {
		c.bc.rejected = rejectCache{}
		c.bc.bodyChecks.Store(0)
		return
	}
	c.bc.Close()
	if err := os.RemoveAll(filepath.Join(c.root, strconv.Itoa(c.seq))); err != nil {
		tb.Fatal(err)
	}
	c.open(tb)
}

// digest zincirin bütün durumunun özetidir: veritabanının her kaydı ve bellekteki indeks.
func (c *fuzzChain) digest(tb testing.TB) string {
	tb.Helper()
	h := sha256.New()
	it := c.bc.db.NewIterator(nil, nil)
	defer it.Release()
	for it.Next() {
		fmt.Fprintf(h, "%d %d %s%s", len(it.Key()), len(it.Value()), it.Key(), it.Value())
	}
	if err := it.Error(); err != nil {
		tb.Fatal(err)
	}
	bc := c.bc
	index := make([]string, 0, len(bc.index))
	for hash, e := range bc.index {
		index = append(index, fmt.Sprint(hash, e.Status, len(bc.children[hash]), bc.perHeight[e.Height], bc.main[e.Height]))
	}
	sort.Strings(index)
	fmt.Fprint(h, index, bc.lastHash, bc.tip.Hash, len(bc.main), len(bc.children), len(bc.perHeight), len(bc.syncAllow),
		bc.behind, bc.deepReorg != nil, bc.dataAlarm != nil)
	return hex.EncodeToString(h.Sum(nil))
}

// checkMoney toplam arzı sınar: harcanabilir bakiyeler ile olgunlaşmamış ödüllerin toplamı, uca kadarki
// ödüllerin toplamıdır (ücretler yalnızca el değiştirir) ve hiçbir bakiye negatif değildir.
func (c *fuzzChain) checkMoney(tb testing.TB) {
	tb.Helper()
	bc := c.bc
	var total int64
	it := bc.db.NewIterator(nil, nil)
	defer it.Release()
	for it.Next() {
		if !strings.HasPrefix(string(it.Key()), prefixBalance) {
			continue
		}
		v, err := strconv.ParseInt(string(it.Value()), 10, 64)
		if err != nil || v < 0 {
			tb.Fatalf("bakiye %s: %q (%v)", it.Key(), it.Value(), err)
		}
		total += v
	}
	for h := max(1, bc.tip.Height-testParams.CoinbaseMaturity+1); h <= bc.tip.Height; h++ {
		total += bc.index[bc.main[h]].CbValue
	}
	if want, ok := SupplyAt(bc.tip.Height, testParams); !ok || total != want {
		tb.Fatalf("yükseklik %d: toplam bakiye %d, arz %d", bc.tip.Height, total, want)
	}
}

// fuzzSigned imzayı standart kütüphaneyle, düğümün doğrulayıcısını (liboqs) çağırmadan doğrular.
func fuzzSigned(tx *Transaction) bool {
	domain, err := testParams.SigDomain()
	if err != nil {
		return false
	}
	pub, err := mldsa.NewPublicKey(mldsa.MLDSA65(), tx.PublicKey)
	return err == nil && mldsa.Verify(pub, tx.SigningBytes(domain), tx.Signature, nil) == nil
}

// checkRules kabul edilen b'nin kurallara uyduğunu, zincirin denetim yolunu çağırmadan yeniden hesaplar: hedef,
// yükseklik, zaman, her işlemin imzası ve süresi; b uçsa ayrıca zincirindeki her gönderenin nonce sırası.
func (c *fuzzChain) checkRules(t *testing.T, b *Block) {
	t.Helper()
	genesis, err := NewGenesisBlock(testParams)
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]*Block{genesis.Hash: genesis}
	for _, s := range c.script {
		known[s.Hash] = s
	}
	chain := []*Block{b} // uçtan genesis'e
	for p := known[b.PrevHash]; p != nil; p = known[p.PrevHash] {
		chain = append(chain, p)
	}
	if chain[len(chain)-1] != genesis || len(chain) != int(b.Index)+1 || b.Bits != testParams.Bits {
		t.Fatalf("kabul edilen blok: yükseklik %d, ata sayısı %d, bits %08x", b.Index, len(chain)-1, b.Bits)
	}
	var times []int64
	for _, p := range chain[1:min(len(chain), 12)] {
		times = append(times, p.Timestamp)
	}
	slices.Sort(times)
	if b.Timestamp <= times[len(times)/2] || b.Timestamp > c.clock+300 {
		t.Fatalf("kabul edilen bloğun zamanı %d, medyan %d, saat %d", b.Timestamp, times[len(times)/2], c.clock)
	}
	for i := range b.Transactions[1:] {
		tx := &b.Transactions[i+1]
		if err := tx.checkFormat(); err != nil || !fuzzSigned(tx) || tx.ExpiryHeight < b.Index {
			t.Fatalf("kabul edilen blokta geçersiz işlem %d: %v, imza %v, son kullanma %d", i+1, err, fuzzSigned(tx), tx.ExpiryHeight)
		}
	}
	if c.bc.tip.Hash != b.Hash {
		return // yan dal: durum denetimi ancak uç olunca yapılır
	}
	nonces := map[string]uint64{}
	for _, p := range slices.Backward(chain) {
		for _, tx := range p.Transactions {
			if tx.IsCoinbase {
				continue
			}
			if nonces[tx.Sender]++; tx.Nonce != nonces[tx.Sender] {
				t.Fatalf("blok %d: %s nonce %d, sıradaki %d", p.Index, tx.Sender, tx.Nonce, nonces[tx.Sender])
			}
		}
	}
}

// fuzzHasWork b'nin kimliğinin başlığıyla tuttuğunu ve ilan ettiği yükseklikte iş ispatı taşıdığını,
// uzlaşmanın denetim yolunu (checkedHeader, checkPoW) çağırmadan söyler.
func fuzzHasWork(b *Block) bool {
	hdr, ok := b.headerBytes()
	if !ok || b.Version != BlockVersion || b.CalculateHash() != b.Hash || b.Index < 0 ||
		b.Index/testParams.PowEpochBlocks > math.MaxUint32 {
		return false
	}
	target, err := TargetFromBits(b.Bits)
	return err == nil && hashMeetsTarget(testHit(testParams, &hdr, b.Index), target)
}

// fuzzSeal'in adımları (fix bitleri).
const (
	fixCoinbase = 1 << iota // ödülün tutarı ve sırası içeriğe göre
	fixMerkle               // Merkle kökü işlemlerden
	fixWork                 // nonce, ilan edilen yükseklikte hedefi karşılayana kadar
	fixHash                 // kimlik başlıktan
	fixAll      = fixCoinbase | fixMerkle | fixWork | fixHash
)

// fuzzSeal değiştirilmiş bloğu fix bitlerine göre yeniden mühürler.
func fuzzSeal(b *Block, fix uint8) {
	if fix&fixCoinbase != 0 && len(b.Transactions) > 0 {
		cb := &b.Transactions[0]
		cb.Nonce, cb.Amount = uint64(b.Index), BlockSubsidy(b.Index, testParams)
		for _, tx := range b.Transactions[1:] {
			cb.Amount += tx.Fee
		}
	}
	if fix&fixMerkle != 0 {
		b.MerkleRoot = b.ComputeMerkleRoot()
	}
	if fix&fixWork != 0 {
		if hdr, ok := b.headerBytes(); ok {
			if target, err := TargetFromBits(b.Bits); err == nil {
				for n := uint64(0); n < fuzzGrindTries; n++ {
					binary.BigEndian.PutUint64(hdr[:headerNonceSize], n)
					if hashMeetsTarget(testHit(testParams, &hdr, b.Index), target) {
						b.Nonce = n
						break
					}
				}
			}
		}
	}
	if fix&fixHash != 0 {
		b.Hash = b.CalculateHash()
	}
}

// Değişiklikler. Bir değişiklik fuzzOpSize bayttır: tür, işlem sırası, 8 baytlık büyük-endian değer.
const (
	opVersion = iota
	opIndex
	opTime
	opTimeAdd
	opBits
	opNonce
	opPrev
	opMerkle
	opHash
	opTxDrop
	opTxCopy
	opTxSwap
	opTxNone
	opTxMany
	opTxAdd
	opAmount
	opAmountAdd
	opFee
	opExpiry
	opTxNonce
	opSender
	opReceiver
	opPublicKey
	opSignature
	opCommitment
	opCoinbase
	opSign
	fuzzOps
)

func fuzzOp(op, i byte, v uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte{op, i}, v)
}

// fuzzInt op'u v değeriyle kurar (negatif değerler için).
func fuzzInt(op, i byte, v int64) []byte { return fuzzOp(op, i, uint64(v)) }

func fuzzProg(ops ...[]byte) []byte { return bytes.Join(ops, nil) }

// each prog'daki değişiklikleri sırayla verir; eksik kalan son parça sıfırla tamamlanır.
func eachFuzzOp(prog []byte, do func(op, i byte, v uint64)) {
	for n := 0; n < fuzzMaxOps && len(prog) > 0; n++ {
		var p [fuzzOpSize]byte
		prog = prog[copy(p[:], prog):]
		do(p[0]%fuzzOps, p[1], binary.BigEndian.Uint64(p[2:]))
	}
}

func (c *fuzzChain) hash(v uint64) string {
	if v < uint64(len(c.hashes)) {
		return c.hashes[v]
	}
	h := sha256.Sum256(binary.BigEndian.AppendUint64(nil, v))
	return hex.EncodeToString(h[:])
}

func (c *fuzzChain) account(v uint64) string {
	known := []string{c.alice.id, c.bob.id, c.miner, CoinbaseSender, "", strings.ToUpper(c.alice.id),
		"02" + c.alice.id[2:], c.alice.id[:65], c.bob.id + "\x00"}
	if v < uint64(len(known)) {
		return known[v]
	}
	return "01" + c.hash(v)
}

// fuzzBytes b'nin bir baytını bozar ya da boyunu değiştirir.
func fuzzBytes(b []byte, v uint64) []byte {
	b = bytes.Clone(b)
	if v>>63 == 0 && len(b) > 0 {
		b[v%uint64(len(b))] ^= byte(v>>32) | 1
		return b
	}
	n := int(v % (2 * crypto.SignatureSize))
	return append(b, make([]byte, 2*crypto.SignatureSize)...)[:n]
}

func (c *fuzzChain) apply(b *Block, prog []byte) {
	eachFuzzOp(prog, func(op, i byte, v uint64) {
		switch op {
		case opVersion:
			b.Version = uint32(v)
		case opIndex:
			b.Index = int64(v)
		case opTime:
			b.Timestamp = int64(v)
		case opTimeAdd:
			b.Timestamp += int64(int16(v))
		case opBits:
			b.Bits = uint32(v)
		case opNonce:
			b.Nonce = v
		case opPrev:
			b.PrevHash = c.hash(v)
		case opMerkle:
			b.MerkleRoot = c.hash(v)
		case opHash:
			b.Hash = c.hash(v)
		case opTxNone:
			b.Transactions = nil
		case opTxAdd:
			from := c.alice
			if i&1 != 0 {
				from = c.bob
			}
			b.Transactions = append(b.Transactions, from.pay(c.account(v>>32), int64(uint32(v)), 0, uint64(i>>1)))
		default:
			if len(b.Transactions) == 0 {
				return
			}
			at := int(i) % len(b.Transactions)
			c.applyTx(b, at, op, v)
		}
	})
}

func (c *fuzzChain) applyTx(b *Block, at int, op byte, v uint64) {
	txs := b.Transactions
	tx := &txs[at]
	switch op {
	case opTxDrop:
		b.Transactions = append(txs[:at:at], txs[at+1:]...)
	case opTxCopy:
		b.Transactions = append(txs, *tx)
	case opTxSwap:
		to := int(v % uint64(len(txs)))
		txs[at], txs[to] = txs[to], txs[at]
	case opTxMany:
		last := *tx
		for n := v % (MaxTxPerBlock + 4); uint64(len(b.Transactions)) < n; {
			b.Transactions = append(b.Transactions, last)
		}
	case opAmount:
		tx.Amount = int64(v)
	case opAmountAdd:
		tx.Amount += int64(int32(v))
	case opFee:
		tx.Fee = int64(v)
	case opExpiry:
		tx.ExpiryHeight = int64(v)
	case opTxNonce:
		tx.Nonce = v
	case opSender:
		tx.Sender = c.account(v)
	case opReceiver:
		tx.Receiver = c.account(v)
	case opPublicKey:
		tx.PublicKey = fuzzBytes(tx.PublicKey, v)
	case opSignature:
		tx.Signature = fuzzBytes(tx.Signature, v)
	case opCommitment:
		tx.Commitment = bytes.Repeat([]byte{byte(v >> 8)}, int(v%70))
	case opCoinbase:
		tx.IsCoinbase = !tx.IsCoinbase
	case opSign:
		from := c.alice
		if v&1 != 0 {
			from = c.bob
		}
		from.sign(tx)
	}
}

func cloneFuzzBlock(b *Block) *Block {
	cp := *b
	cp.Transactions = append([]Transaction(nil), b.Transactions...)
	return &cp
}

// fuzzProgs sınır değerleri ve bilinen saldırı biçimleridir; blok ve işlem hedeflerinin tohumlarıdır.
func fuzzProgs() [][]byte {
	progs := [][]byte{
		nil,
		fuzzOp(opVersion, 0, 2),
		fuzzOp(opNonce, 0, math.MaxUint64),
		fuzzOp(opTxDrop, 0, 0),
		fuzzOp(opTxDrop, 1, 0),
		fuzzOp(opTxCopy, 1, 0),
		fuzzOp(opTxCopy, 0, 0),
		fuzzOp(opTxSwap, 0, 1),
		fuzzOp(opTxNone, 0, 0),
		fuzzOp(opTxMany, 0, MaxTxPerBlock+2),
		fuzzOp(opTxMany, 0, MaxTxPerBlock+1),
		fuzzOp(opPublicKey, 1, 1<<63),
		fuzzOp(opPublicKey, 1, 7),
		fuzzOp(opSignature, 1, 1<<63),
		fuzzOp(opSignature, 1, 7),
		fuzzOp(opCommitment, 0, 0),
		fuzzOp(opCommitment, 0, CoinbaseCommitmentSize),
		fuzzOp(opCommitment, 1, 1),
		fuzzOp(opCoinbase, 0, 0),
		fuzzOp(opCoinbase, 1, 0),
		fuzzOp(opTimeAdd, 0, 1),
		fuzzOp(opTimeAdd, 0, 1000),
		fuzzInt(opTimeAdd, 0, -600),
		// Aynı blokta çift harcama, taşan tutar ve ücret: imzaları geçerli.
		fuzzProg(fuzzInt(opAmount, 1, math.MaxInt64), fuzzOp(opSign, 1, 0)),
		fuzzProg(fuzzInt(opAmount, 1, math.MaxInt64), fuzzInt(opFee, 1, math.MaxInt64), fuzzOp(opSign, 1, 0)),
		fuzzProg(fuzzInt(opFee, 1, math.MaxInt64), fuzzOp(opSign, 1, 0)),
		fuzzProg(fuzzInt(opFee, 1, -1), fuzzOp(opSign, 1, 0)),
		fuzzProg(fuzzInt(opAmount, 1, -1), fuzzOp(opSign, 1, 0)),
		fuzzProg(fuzzOp(opTxNonce, 1, math.MaxUint64), fuzzOp(opSign, 1, 0)),
		fuzzProg(fuzzOp(opReceiver, 1, 0), fuzzOp(opSign, 1, 0)),
		fuzzProg(fuzzOp(opExpiry, 1, 8), fuzzOp(opSign, 1, 0)), // 9. blokta süresi dolmuş
		fuzzProg(fuzzOp(opExpiry, 1, 9), fuzzOp(opSign, 1, 0)),
		fuzzProg(fuzzOp(opTxAdd, 3<<1, 1<<32|uint64(39*Coin)), fuzzOp(opTxAdd, 4<<1, 1<<32|uint64(39*Coin))),
		fuzzProg(fuzzOp(opTxAdd, 2<<1|1, 1), fuzzOp(opTxAdd, 3<<1|1, 1)),
	}
	for _, op := range []byte{opPrev, opMerkle, opHash, opSender, opReceiver} {
		for v := uint64(0); v < 14; v++ {
			progs = append(progs, fuzzOp(op, 1, v))
		}
	}
	for _, v := range []uint64{0, 1, 0x200fffff, 0x20100000, 0x1d00ffff, 0x01010000, 0x04800000, 0x2300ffff, 0xffffffff} {
		progs = append(progs, fuzzOp(opBits, 0, v))
	}
	for _, op := range []byte{opIndex, opTime, opAmount, opFee, opExpiry, opTxNonce} {
		for _, v := range []int64{math.MinInt64, -1, 0, 1, 9, 1 << 34, math.MaxInt64} {
			progs = append(progs, fuzzInt(op, 0, v), fuzzInt(op, 1, v))
		}
	}
	return progs
}

// checkAccept b'yi AcceptBlock'a verir ve kabul kurallarını sınar: iş taşımayan blok hiçbir durumu
// değiştirmez ve senkronizasyon tetikleyen yanıtı alamaz; gövde denetimine gelmeden reddedilen blok (iş
// taşısa da) hiçbir durumu değiştirmez; reddedilen blok ucu ve bakiyeleri değiştirmez; kabul edilen blok
// kurallara uyar (checkRules) ve toplam arzı korur.
func (c *fuzzChain) checkAccept(t *testing.T, b *Block) error {
	t.Helper()
	bc := c.bc
	defer c.reset(t)
	work := fuzzHasWork(b)
	tip := bc.tip.Hash
	err := bc.AcceptBlock(b)
	changed := c.digest(t) != c.base
	checks := bc.bodyChecks.Load()
	if len(bc.inflight.m) != 0 || bc.behind != "" || bc.dataAlarm != nil || bc.deepReorg != nil {
		t.Fatalf("doğrulama kaydı ya da alarm kaldı: %d %q %v %v (%v)", len(bc.inflight.m), bc.behind, bc.dataAlarm, bc.deepReorg, err)
	}
	if errors.Is(err, ErrCorruptState) || errors.Is(err, ErrLocalIO) {
		t.Fatalf("eşin bloğu yerel veri hatası verdi: %v", err)
	}
	switch {
	case !work:
		if err == nil || errors.Is(err, ErrBadPrevHash) || changed || checks != 0 || len(bc.rejected.set) != 0 {
			t.Fatalf("iş taşımayan blok: %v, durum değişti %v, gövde denetimi %d, ret önbelleği %d", err, changed, checks, len(bc.rejected.set))
		}
	case err == nil:
		e := bc.index[b.Hash]
		if e == nil || e.Status == statusInvalid || !changed {
			t.Fatalf("kabul edilen blok indekste yok: %+v", e)
		}
		c.checkRules(t, b)
		c.checkMoney(t)
		if again := bc.AcceptBlock(b); !errors.Is(again, ErrKnownBlock) {
			t.Fatalf("bilinen blok yeniden kabul edildi: %v", again)
		}
	default:
		if checks == 0 && (changed || len(bc.rejected.set) != 0) {
			t.Fatalf("gövde denetiminden önceki ret durum değiştirdi (%v, ret önbelleği %d): %v", changed, len(bc.rejected.set), err)
		}
		if errors.Is(err, ErrBadPrevHash) && (changed || len(b.Transactions) == 0 || b.MerkleRoot != b.ComputeMerkleRoot()) {
			t.Fatalf("gövdesi başlığına bağlı olmayan yetim ya da değişen durum (%v): %v", changed, err)
		}
		if bc.tip.Hash != tip || bc.lastHash != tip {
			t.Fatalf("reddedilen blok ucu değiştirdi: %v", err)
		}
		if e := bc.index[b.Hash]; changed && (e == nil || e.Status != statusInvalid) {
			t.Fatalf("reddedilen blok durumu değiştirdi: %+v, %v", e, err)
		}
		for h := range bc.rejected.set {
			if h != b.Hash {
				t.Fatalf("ret önbelleğine başka blok girdi: %s", h)
			}
		}
		c.checkMoney(t)
	}
	return err
}

// FuzzAcceptBlock geçerli bloklardan türetilmiş bozuk blokları zincire verir.
func FuzzAcceptBlock(f *testing.F) {
	c := newFuzzChain(f)
	for i := range c.blocks {
		f.Add(uint8(i), uint8(0), []byte(nil))
	}
	for _, p := range fuzzProgs() {
		f.Add(uint8(0), uint8(fixAll), p)
		if len(p) > 0 && p[0] >= opTxDrop && p[0] != opAmount { // yan dalda (reorg) yalnızca içerik
			f.Add(uint8(2), uint8(fixMerkle|fixWork|fixHash), p)
		}
	}
	for _, v := range []int64{math.MinInt64, -1, 0, math.MaxInt64} { // tutar: coinbase'inki ve imzalı ödemeninki
		for _, base := range []uint8{0, 2} {
			f.Add(base, uint8(fixMerkle|fixWork|fixHash), fuzzInt(opAmount, 0, v))
		}
		f.Add(uint8(2), uint8(fixAll), fuzzProg(fuzzInt(opAmount, 1, v), fuzzOp(opSign, 1, 0)))
	}
	for i := range c.blocks {
		f.Add(uint8(i), uint8(fixHash), fuzzOp(opNonce, 0, 0))
		f.Add(uint8(i), uint8(fixWork|fixHash), fuzzOp(opMerkle, 0, 99))
		f.Add(uint8(i), uint8(fixAll), fuzzOp(opTxAdd, 1<<1|1, 1))
	}
	f.Fuzz(func(t *testing.T, base, fix uint8, prog []byte) {
		b := cloneFuzzBlock(c.blocks[int(base)%len(c.blocks)])
		c.apply(b, prog)
		fuzzSeal(b, fix)
		if err := c.checkAccept(t, b); err != nil && base < 3 && fix == 0 && len(prog) == 0 {
			t.Fatalf("geçerli blok reddedildi: %v", err)
		}
	})
}

// FuzzBlockJSON keyfi JSON'dan çözülen blok ve işlemdir (eş iletileri ve disk kayıtları bu yoldan okunur).
// Yeniden yazılıp okunan blok aynı bloktur: kabul edilen blok diske ve eşlere JSON olarak gider.
func FuzzBlockJSON(f *testing.F) {
	c := newFuzzChain(f)
	add := func(v any) {
		data, err := json.Marshal(v)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	for _, b := range c.blocks {
		add(b)
	}
	small := cloneFuzzBlock(c.blocks[0])
	for i := range small.Transactions {
		small.Transactions[i].PublicKey, small.Transactions[i].Signature = nil, nil
	}
	add(small)
	for _, s := range []string{"null", "{}", "[]", `{"transactions":null}`, `{"transactions":[]}`, `{"transactions":[null]}`,
		`{"transactions":[{},null,{"commitment":""}]}`, `{"index":-9223372036854775808,"timestamp":9223372036854775807}`,
		`{"nonce":18446744073709551615,"bits":4294967295,"version":4294967295}`, `{"index":1e3}`, `{"index":9223372036854775808}`,
		`{"transactions":[{"sender":"\ud800","receiver":"\u0000","public_key":"AA==","signature":"","amount":-1}]}`,
		`{"INDEX":1,"index":2,"Hash":"x"}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var b Block
		if json.Unmarshal(data, &b) != nil {
			return
		}
		out, err := json.Marshal(&b)
		if err != nil {
			t.Fatal(err)
		}
		var again Block
		if err := json.Unmarshal(out, &again); err != nil {
			t.Fatal(err)
		}
		if again.Hash != b.Hash || again.CalculateHash() != b.CalculateHash() || again.ComputeMerkleRoot() != b.ComputeMerkleRoot() {
			t.Fatalf("blok yeniden okununca değişti:\n%s", out)
		}
		for i := range b.Transactions {
			tx := &b.Transactions[i]
			if tx.String() == "" || tx.ID() != again.Transactions[i].ID() {
				t.Fatalf("işlem %d yeniden okununca değişti", i)
			}
		}
		c.checkAccept(t, &b)
	})
}

// FuzzParseHeader her 96 baytın bir başlığa çözüldüğünü, aynı baytlara geri yazıldığını ve başlığın
// yalnızca iş taşıyorsa yetim sayıldığını sınar.
func FuzzParseHeader(f *testing.F) {
	c := newFuzzChain(f)
	for _, b := range c.blocks {
		hdr, err := b.HeaderBytes()
		if err != nil {
			f.Fatal(err)
		}
		f.Add(hdr[:])
	}
	f.Add([]byte{})
	f.Add(bytes.Repeat([]byte{0xff}, HeaderSize))
	f.Fuzz(func(t *testing.T, data []byte) {
		var hdr [HeaderSize]byte
		copy(hdr[:], data)
		b := ParseHeader(hdr)
		back, err := b.HeaderBytes()
		if err != nil || back != hdr || b.CalculateHash() != b.Hash {
			t.Fatalf("başlık geri yazılınca değişti: %x (%v)", back, err)
		}
		c.checkHeaders(t, 2, []BlockHeader{{Version: b.Version, Index: b.Index, Timestamp: b.Timestamp, PrevHash: b.PrevHash,
			MerkleRoot: b.MerkleRoot, Bits: b.Bits, Nonce: b.Nonce, Hash: b.Hash}})
		c.checkAccept(t, b)
	})
}

// fuzzSyncWindow senkronizasyon hedefinin oturum penceresidir: birkaç başlıkta dolar.
const fuzzSyncWindow = 4

// checkHeaders başlıkları mode'a göre oturuma (0), ön-senkronizasyona ve yeniden indirmeye (1) ya da
// yetim başlık denetimine (2) verir. Oturuma giren her başlık iş taşır; hiçbiri zinciri değiştirmez.
func (c *fuzzChain) checkHeaders(t *testing.T, mode uint8, hs []BlockHeader) {
	t.Helper()
	bc := c.bc
	session := func(s *HeaderSync) {
		s.SetLimit(fuzzSyncWindow)
		// İki yanıt: ikincisi ilkinin kaldığı yerden sürer.
		half := len(hs) / 2
		for _, part := range [][]BlockHeader{hs[:half], hs[half:]} {
			if n, err := s.Add(part); n < 0 || n > len(part) || (err == nil && n != len(part)) {
				t.Fatalf("%d başlıktan %d eklendi (%v)", len(part), n, err)
			}
		}
		if s.Len() > fuzzSyncWindow || len(s.order) != s.Len() {
			t.Fatalf("oturumda %d başlık (%d sıralı)", s.Len(), len(s.order))
		}
		for hash, x := range s.headers {
			if b := x.h.asBlock(); hash != b.Hash || !fuzzHasWork(b) {
				t.Fatalf("iş taşımayan başlık oturuma girdi: %+v", x.h)
			}
		}
		if c.digest(t) != c.base {
			t.Fatal("başlıklar zincir durumunu değiştirdi")
		}
		if !s.MoreWork() {
			return
		}
		for _, h := range s.Missing() {
			if s.headers[h] == nil {
				t.Fatalf("oturumda olmayan gövde istendi: %s", h)
			}
		}
		clear(bc.syncAllow)
	}
	switch mode % 3 {
	case 0:
		session(bc.NewHeaderSync())
	case 1:
		p := bc.NewPresync(fuzzSyncWindow)
		half := len(hs) / 2
		for _, part := range [][]BlockHeader{hs[:half], hs[half:]} {
			if n, err := p.Add(part); n < 0 || n > len(part) || (err == nil && !p.Done() && n != len(part)) {
				t.Fatalf("ön-senkronizasyon: %d başlıktan %d (%v)", len(part), n, err)
			}
		}
		if len(p.window) > presyncWindow {
			t.Fatalf("ön-senkronizasyon %d ata tuttu", len(p.window))
		}
		if p.Done() {
			session(bc.NewProvenSync(p, fuzzSyncWindow))
		}
	case 2:
		for _, h := range hs {
			if err := bc.CheckOrphanHeader(h); err == nil && !fuzzHasWork(h.asBlock()) {
				t.Fatalf("iş taşımayan başlık senkronizasyon tetikleyebilir: %+v", h)
			}
		}
	}
	if len(bc.rejected.set) != 0 || c.digest(t) != c.base {
		t.Fatal("başlıklar durum değiştirdi")
	}
}

// FuzzHeaders eşten gelen başlık dizilerini başlık öncelikli senkronizasyona, ön-senkronizasyona ve yetim
// başlık denetimine verir. fix'in üst biti diziyi yeniden bağlar: her başlık öncekini gösterir.
func FuzzHeaders(f *testing.F) {
	c := newFuzzChain(f)
	const relink = 1 << 7
	for mode := uint8(0); mode < 3; mode++ {
		for from := range c.headers {
			f.Add(mode, uint8(from), uint8(6), uint8(0), []byte(nil))
		}
		for _, p := range fuzzProgs() {
			if len(p) > 0 && p[0] <= opTxSwap {
				f.Add(mode, uint8(1), uint8(4), uint8(0), p)
				if mode < 2 {
					f.Add(mode, uint8(3), uint8(3), uint8(relink|fixWork|fixHash), p)
				}
			}
		}
	}
	f.Fuzz(func(t *testing.T, mode, from, count, fix uint8, prog []byte) {
		start := int(from) % len(c.headers)
		end := min(len(c.headers), start+int(count%16))
		hs := append([]BlockHeader(nil), c.headers[start:end]...)
		eachFuzzOp(prog, func(op, i byte, v uint64) {
			if len(hs) == 0 {
				return
			}
			at := int(i) % len(hs)
			switch op {
			case opTxDrop:
				hs = append(hs[:at:at], hs[at+1:]...)
			case opTxCopy:
				hs = append(hs, hs[at])
			case opTxSwap:
				to := int(v % uint64(len(hs)))
				hs[at], hs[to] = hs[to], hs[at]
			default:
				if op < opTxDrop {
					b := hs[at].asBlock()
					c.apply(b, fuzzOp(op, 0, v))
					hs[at] = fuzzHeader(b)
				}
			}
		})
		for i := range hs {
			b := hs[i].asBlock()
			if fix&relink != 0 && i > 0 {
				b.PrevHash = hs[i-1].Hash
			}
			fuzzSeal(b, fix&(fixWork|fixHash))
			hs[i] = fuzzHeader(b)
		}
		c.checkHeaders(t, mode, hs)
	})
}

func fuzzHeader(b *Block) BlockHeader {
	return BlockHeader{Version: b.Version, Index: b.Index, Timestamp: b.Timestamp, PrevHash: b.PrevHash,
		MerkleRoot: b.MerkleRoot, Bits: b.Bits, Nonce: b.Nonce, Hash: b.Hash}
}

// checkPool havuzun kendi içinde tutarlı olduğunu sınar: her gönderenin zinciri onaylı nonce'tan
// boşluksuz sürer, sayaçlar içerikle tutar ve (template ise) bütün işlemler sonraki bloğa birlikte girebilir.
func (c *fuzzChain) checkPool(t *testing.T, m *Mempool, template bool) {
	t.Helper()
	count, size := 0, 0
	for sender, chain := range m.senders {
		confirmed, err := c.bc.GetNonce(sender)
		if err != nil {
			t.Fatal(err)
		}
		for i, p := range chain {
			if p.tx.Sender != sender || p.tx.Nonce != confirmed+1+uint64(i) || p.id != p.tx.IDBytes() || m.ids[p.id] != p {
				t.Fatalf("havuzda bozuk zincir: %s, sıra %d", p.tx.String(), i)
			}
			if p.tx.Fee < MempoolMinFee {
				t.Fatalf("en düşük ücretin altında: %s", p.tx.String())
			}
			if m.incoming[p.tx.Receiver][p.id] != p {
				t.Fatalf("gelen dizininde yok: %s", p.tx.String())
			}
			count, size = count+1, size+p.size
		}
	}
	incoming := 0
	for _, set := range m.incoming {
		incoming += len(set)
	}
	if count != incoming || count != m.count || count != len(m.ids) || size != m.bytes {
		t.Fatalf("havuz sayaçları: %d işlem %d bayt, sayaçlar %d %d %d %d", count, size, incoming, m.count, len(m.ids), m.bytes)
	}
	if !template {
		return
	}
	txs, err := m.Select(MaxTxPerBlock)
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := c.bc.NewTemplate(txs, c.miner)
	if err != nil || len(tpl.Block.Transactions) != count+1 {
		t.Fatalf("havuzdaki %d işlem bloğa birlikte girmiyor (%v)", count, err)
	}
}

// FuzzMempool geçerli işlemlerden türetilmiş bozuk işlemleri havuza ve yetim denetimine verir. sign işlemi
// değişiklikten sonra yeniden imzalar (1: alice, 2: bob): geçersiz içerik imzadan önceki ve sonraki
// denetimlere geçerli imzayla ulaşır.
func FuzzMempool(f *testing.F) {
	c := newFuzzChain(f)
	expiry := func(k *fuzzSigner, tx Transaction) Transaction {
		tx.ExpiryHeight = 8 + 2*MempoolExpiryMargin
		k.sign(&tx)
		return tx
	}
	pending := expiry(c.alice, c.alice.pay(c.bob.id, Coin, MempoolMinFee, 2))
	bases := []Transaction{
		expiry(c.alice, c.alice.pay(c.bob.id, 2*Coin, 3*MempoolMinFee, 2)), // yer değiştirme
		expiry(c.alice, c.alice.pay(c.bob.id, 2*Coin, MempoolMinFee, 3)),   // sıradaki
		expiry(c.alice, c.alice.pay(c.bob.id, 2*Coin, MempoolMinFee, 5)),   // yetim
		expiry(c.bob, c.bob.pay(c.alice.id, 2*Coin, MempoolMinFee, 1)),
		pending,
		c.blocks[0].Transactions[0],
	}
	for i := range bases {
		f.Add(uint8(i), uint8(0), []byte(nil))
	}
	for _, p := range fuzzProgs() {
		if len(p) > 0 && p[0] >= opAmount {
			f.Add(uint8(0), uint8(0), p)
			f.Add(uint8(0), uint8(1), p)
			f.Add(uint8(3), uint8(2), p)
		}
	}
	for _, v := range []uint64{4, 5, 26, 27, 28, math.MaxUint64 - 1} {
		f.Add(uint8(2), uint8(1), fuzzOp(opTxNonce, 0, v))
	}
	for _, v := range []int64{8, 8 + MempoolExpiryMargin - 1, 8 + MempoolExpiryMargin, 8 + testParams.MaxTxLifetime(), 9 + testParams.MaxTxLifetime()} {
		f.Add(uint8(1), uint8(1), fuzzInt(opExpiry, 0, v))
	}
	for base := range bases {
		for _, v := range []int64{MempoolMinFee - 1, MempoolMinFee, MempoolMinFee + 1} {
			for sign := range uint8(3) {
				f.Add(uint8(base), sign, fuzzProg(fuzzInt(opFee, 0, v)))
			}
		}
	}
	for _, v := range []int64{39 * Coin, 40*Coin - 3*MempoolMinFee - 1000, 40 * Coin} {
		f.Add(uint8(0), uint8(1), fuzzInt(opAmount, 0, v))
	}
	pool := func(tb testing.TB) *Mempool {
		m := NewMempool(c.bc)
		if _, err := m.Add(pending); err != nil {
			tb.Fatal(err)
		}
		return m
	}
	m := pool(f)
	f.Fuzz(func(t *testing.T, base, sign uint8, prog []byte) {
		b := &Block{Transactions: []Transaction{bases[int(base)%len(bases)]}}
		eachFuzzOp(prog, func(op, i byte, v uint64) {
			if op >= opAmount {
				c.applyTx(b, 0, op, v)
			}
		})
		tx := b.Transactions[0]
		switch sign % 3 {
		case 1:
			c.alice.sign(&tx)
		case 2:
			c.bob.sign(&tx)
		}
		valid := tx.checkFormat() == nil && fuzzSigned(&tx)
		before, err := m.Inventory(MempoolMaxTxs)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.CheckOrphan(tx); err == nil && !valid {
			t.Fatalf("imzasız işlem yetim tamponuna girebilir: %s", tx.String())
		}
		id, err := m.Add(tx)
		after, ierr := m.Inventory(MempoolMaxTxs)
		if ierr != nil {
			t.Fatal(ierr)
		}
		switch {
		case err != nil:
			if sign == 0 && len(prog) == 0 && (base < 2 || base == 3) {
				t.Fatalf("geçerli işlem reddedildi: %v", err)
			}
			if id != "" || strings.Join(before, " ") != strings.Join(after, " ") {
				t.Fatalf("reddedilen işlem havuzu değiştirdi: %v", err)
			}
			c.checkPool(t, m, false)
		case !valid || id != tx.ID() || !strings.Contains(strings.Join(after, " "), id):
			t.Fatalf("geçersiz işlem havuza girdi: %s", tx.String())
		default:
			if again, err := m.Add(tx); again != "" || !errors.Is(err, ErrTxKnown) {
				t.Fatalf("aynı işlem ikinci kez girdi: %v", err)
			}
			c.checkPool(t, m, true)
			m = pool(t)
		}
		if c.bc.TipHash() != fuzzTipHash || len(c.bc.index) != len(c.script)+1 {
			t.Fatal("havuz zinciri değiştirdi")
		}
	})
}

// FuzzDecodeTxBody kanonik gövde çözücüsüdür: kabul edilen gövde bayt bayt aynı yazılır.
func FuzzDecodeTxBody(f *testing.F) {
	c := newFuzzChain(f)
	for _, b := range c.blocks {
		for i := range b.Transactions {
			body := b.Transactions[i].BodyBytes()
			f.Add(body)
			f.Add(body[:len(body)-1])
			f.Add(append(bytes.Clone(body), 0))
		}
	}
	f.Add([]byte{})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Add(make([]byte, 4*txBodyFields))
	f.Fuzz(func(t *testing.T, body []byte) {
		tx, err := DecodeTxBody(body)
		if err != nil {
			if tx != nil || !errors.Is(err, ErrBadTxBody) {
				t.Fatalf("%x: %+v (%v)", body, tx, err)
			}
			return
		}
		if !bytes.Equal(tx.BodyBytes(), body) || len(tx.PublicKey) != 0 || len(tx.Signature) != 0 {
			t.Fatalf("%x kabul edildi ama %x yazıldı", body, tx.BodyBytes())
		}
		if TxIDFromParts(body, tx.WitnessHash()) != tx.IDBytes() || tx.String() == "" {
			t.Fatal("gövdeden hesaplanan kimlik işleminkiyle aynı değil")
		}
	})
}
