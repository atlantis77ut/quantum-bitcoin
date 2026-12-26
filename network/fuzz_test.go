package network

import (
	"bufio"
	"bytes"
	"crypto/mldsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"quantum-bitcoin/apitx"
	"quantum-bitcoin/core"
	"quantum-bitcoin/crypto"
	"quantum-bitcoin/workapi"
)

// Eşten gelen baytların fuzz hedefleri (docs/TESTNET.md "Sınama"): gelen bağlantının iletisi
// (FuzzHandleConnection), kendi isteklerimizin yanıtları (FuzzPeerResponse) ve öğrenilen adresler
// (FuzzLearnAddrs); ayrıca HTTP API'nin (FuzzNodeAPI) ve kazım arayüzünün (FuzzMiningAPI) istekleri. Girdi
// ham JSON'dur. Rastgele bozulmuş blok kimlik denetiminde, işlem imzada düşeceğinden fix bitleri
// çözülebilen iletiyi yeniden mühürler; tohumlardaki işlemlerin imzası boştur (girdi kısa kalır), fixSign
// tamamlar.
//
// Zincir core/fuzz_test.go'daki gibi süreçten sürece aynıdır. Durum değiştirmiş olabilecek girdiden sonra
// yeniden kurulur; sunucu ve havuz her girdide yenidir.

const (
	fixSign     = 1 << iota // imzası boş işlemleri göndereninin anahtarıyla imzala
	fixCoinbase             // ödülün tutarı ve sırası içeriğe göre
	fixMerkle               // Merkle kökü işlemlerden
	fixWork                 // nonce, ilan edilen yükseklikte hedefi karşılayana kadar
	fixHash                 // kimlik başlıktan
	fixBind                 // FuzzPeerResponse: ilk yanıtın son başlığı ve kimlikleri ikinci yanıttakilerdir
	fixHonest               // FuzzPeerResponse: sabit zincirlerin gövdeleri istendiğinde olduğu gibi verilir
	fixPeer                 // FuzzHandleConnection: gönderen yapılandırılmış bir eştir
	fixSeal     = fixSign | fixCoinbase | fixMerkle | fixWork | fixHash
)

const (
	fuzzRemote     = "203.0.113.7"
	fuzzGrindTries = 128 // regtest hedefinde ~16 deneme yeter
)

// Boş imzalı tohumların imzalayanları.
type fuzzKey struct {
	priv *mldsa.PrivateKey
	pub  []byte
	id   string
}

type fuzzNode struct {
	root    string
	seq     int
	bc      *core.Blockchain
	script  []*core.Block
	keys    []*fuzzKey
	domain  string
	ahead   []*core.Block // ucu uzatan zincir: 9.–13. blok
	fork    []*core.Block // 5. bloktan ayrılan, ucu geçen dal: 6.–10. blok
	side    *core.Block   // uçla eşit işte kardeş
	bodies  map[string]*core.Block
	pending core.Transaction // her sunucunun havuzunda bekleyen işlem
}

func newFuzzNode(f *testing.F) *fuzzNode {
	f.Helper()
	old := slog.Default()
	// Kayıtlar atılır ama biçimlenir: eşin verdiği alanların kayda biçimlenmesi de sınanmış olur.
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug})))
	f.Cleanup(func() { slog.SetDefault(old) })
	p := core.RegtestParams
	n := &fuzzNode{root: f.TempDir(), bodies: map[string]*core.Block{}}
	for seed := byte(1); seed <= 3; seed++ { // alice, bob, kazıcı
		priv, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), bytes.Repeat([]byte{seed}, 32))
		if err != nil {
			f.Fatal(err)
		}
		pub := priv.PublicKey().Bytes()
		n.keys = append(n.keys, &fuzzKey{priv: priv, pub: pub, id: crypto.AccountIDFromPublicKey(pub)})
	}
	var err error
	if n.domain, err = p.SigDomain(); err != nil {
		f.Fatal(err)
	}
	genesis, err := core.NewGenesisBlock(p)
	if err != nil {
		f.Fatal(err)
	}
	alice, bob, miner := n.keys[0].id, n.keys[1].id, n.keys[2].id
	child := func(parent *core.Block, to string, mark byte, txs ...core.Transaction) *core.Block {
		cb := core.Transaction{Sender: core.CoinbaseSender, Receiver: to, IsCoinbase: true,
			Commitment: make([]byte, core.CoinbaseCommitmentSize)}
		cb.Commitment[0] = mark
		b := &core.Block{Index: parent.Index + 1, Timestamp: parent.Timestamp + p.TargetSpacing,
			PrevHash: parent.Hash, Transactions: append([]core.Transaction{cb}, txs...)}
		sealCoinbase(b)
		if err := b.MineBlock(p, p.Bits); err != nil {
			f.Fatal(err)
		}
		n.bodies[b.Hash] = b
		return b
	}
	chain := []*core.Block{genesis}
	for _, to := range []string{alice, bob, miner, miner, miner, miner, miner, miner} {
		chain = append(chain, child(chain[len(chain)-1], to, 0))
	}
	n.script = chain[1:]
	tip := chain[8]
	n.side = child(chain[7], miner, 1)
	last := tip
	for len(n.ahead) < 5 {
		var txs []core.Transaction
		if len(n.ahead) == 0 {
			txs = append(txs, n.pay(0, bob, core.Coin, 1000, 1))
		}
		last = child(last, miner, 0, txs...)
		n.ahead = append(n.ahead, last)
	}
	last = chain[5]
	for len(n.fork) < 5 {
		last = child(last, miner, 2)
		n.fork = append(n.fork, last)
	}
	n.pending = n.pay(0, bob, 2*core.Coin, core.MempoolMinFee, 1)
	n.open(f)
	f.Cleanup(func() { n.bc.Close() })
	return n
}

// pay kimden'in imzalı ödemesidir.
func (n *fuzzNode) pay(from int, to string, amount, fee int64, nonce uint64) core.Transaction {
	tx := core.Transaction{Sender: n.keys[from].id, Receiver: to, Amount: amount, Fee: fee, Nonce: nonce,
		ExpiryHeight: 8 + 2*core.MempoolExpiryMargin}
	n.sign(&tx)
	return tx
}

func (n *fuzzNode) sign(tx *core.Transaction) {
	for _, k := range n.keys {
		if k.id == tx.Sender && len(tx.Signature) == 0 {
			tx.PublicKey = bytes.Clone(k.pub)
			sig, err := k.priv.SignDeterministic(tx.SigningBytes(n.domain), nil)
			if err != nil {
				panic(err)
			}
			tx.Signature = sig
		}
	}
}

// signed imzayı standart kütüphaneyle, düğümün doğrulayıcısını (liboqs) çağırmadan doğrular.
func (n *fuzzNode) signed(tx *core.Transaction) bool {
	pub, err := mldsa.NewPublicKey(mldsa.MLDSA65(), tx.PublicKey)
	return err == nil && mldsa.Verify(pub, tx.SigningBytes(n.domain), tx.Signature, nil) == nil
}

func (n *fuzzNode) open(tb testing.TB) {
	tb.Helper()
	n.seq++
	bc, err := core.NewBlockchain(filepath.Join(n.root, strconv.Itoa(n.seq)), core.RegtestParams)
	if err != nil {
		tb.Fatal(err)
	}
	for _, b := range n.script {
		if err := bc.AcceptBlock(b); err != nil {
			tb.Fatal(err)
		}
	}
	n.bc = bc
}

// reset zinciri, blocks içinde iş taşıyan bir blok varsa (saklanmış ya da geçersiz işaretlenmiş olabilir)
// ya da uç değiştiyse yeniden kurar. İş taşımayan bloğun durum değiştirmediğini core'un hedefleri sınar.
func (n *fuzzNode) reset(tb testing.TB, blocks ...*core.Block) {
	tb.Helper()
	dirty := n.bc.TipHash() != n.tip().Hash
	for _, b := range blocks {
		dirty = dirty || (b != nil && fuzzHasWork(b))
	}
	if dirty {
		n.bc.Close()
		if err := os.RemoveAll(filepath.Join(n.root, strconv.Itoa(n.seq))); err != nil {
			tb.Fatal(err)
		}
		n.open(tb)
	}
}

func (n *fuzzNode) tip() *core.Block { return n.script[len(n.script)-1] }

// newServer havuzunda pending bekleyen yeni bir sunucudur.
func (n *fuzzNode) newServer(tb testing.TB) *P2PServer {
	tb.Helper()
	ps := NewP2PServer("127.0.0.1:0", n.bc)
	ps.tipWait = time.Millisecond
	if _, err := ps.Mempool.Add(n.pending); err != nil {
		tb.Fatal(err)
	}
	return ps
}

func sealCoinbase(b *core.Block) {
	if len(b.Transactions) == 0 {
		return
	}
	cb := &b.Transactions[0]
	cb.Nonce, cb.Amount = uint64(b.Index), core.BlockSubsidy(b.Index, core.RegtestParams)
	for _, tx := range b.Transactions[1:] {
		cb.Amount += tx.Fee
	}
}

// fuzzHashable başlığın seedHit'in çözebildiği alanlar taşıdığını söyler.
func fuzzHashable(b *core.Block) bool {
	_, err := core.TargetFromBits(b.Bits)
	return err == nil && core.IsHashHex(b.PrevHash) && core.IsHashHex(b.MerkleRoot) && b.Index >= 0 &&
		b.Index/core.RegtestParams.PowEpochBlocks <= math.MaxUint32
}

// fuzzHasWork b'nin kimliğinin başlığıyla tuttuğunu ve ilan ettiği yükseklikte iş ispatı taşıdığını,
// uzlaşmanın denetim yolunu çağırmadan söyler.
func fuzzHasWork(b *core.Block) bool {
	return b.Version == core.BlockVersion && fuzzHashable(b) && b.CalculateHash() == b.Hash &&
		meetsBits(seedHit(b, b.Index), b)
}

func blockOf(h core.BlockHeader) *core.Block {
	return &core.Block{Version: h.Version, Index: h.Index, Timestamp: h.Timestamp, PrevHash: h.PrevHash,
		MerkleRoot: h.MerkleRoot, Bits: h.Bits, Nonce: h.Nonce, Hash: h.Hash}
}

// sealWork nonce'u sınırlı sayıda dener (hedefi değiştirilmiş blokta arama bitmeyebilir) ve kimliği yazar.
func sealWork(b *core.Block, fix uint8) {
	if fix&fixWork != 0 && fuzzHashable(b) {
		first := b.Nonce
		for b.Nonce = 0; b.Nonce < fuzzGrindTries && !meetsBits(seedHit(b, b.Index), b); b.Nonce++ {
		}
		if b.Nonce == fuzzGrindTries {
			b.Nonce = first
		}
	}
	if fix&fixHash != 0 {
		b.Hash = b.CalculateHash()
	}
}

// decodeFuzz data'yı alıcının okuduğu gibi çözer (ilk JSON değeri; ardındaki baytlar okunmaz).
func decodeFuzz(data []byte) (*message, error) {
	var m message
	err := json.NewDecoder(bytes.NewReader(data)).Decode(&m)
	return &m, err
}

// seal çözülebilen iletiyi fix bitlerine göre yeniden mühürler; diğerleri olduğu gibi döner.
func (n *fuzzNode) seal(data []byte, fix uint8) []byte {
	m, err := decodeFuzz(data)
	if err != nil || fix&fixSeal == 0 {
		return data
	}
	if fix&fixSign != 0 {
		for i := range m.Txs {
			n.sign(&m.Txs[i])
		}
	}
	if b := m.Block; b != nil {
		if fix&fixSign != 0 {
			for i := range b.Transactions {
				n.sign(&b.Transactions[i])
			}
		}
		if fix&fixCoinbase != 0 {
			sealCoinbase(b)
		}
		if fix&fixMerkle != 0 {
			b.MerkleRoot = b.ComputeMerkleRoot()
		}
		sealWork(b, fix)
	}
	for i := range m.Headers {
		b := blockOf(m.Headers[i])
		sealWork(b, fix)
		m.Headers[i] = headerOf(b)
	}
	return encodeFuzz(m)
}

func encodeFuzz(m *message) []byte {
	out, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return out
}

// idle bloğun iş taşımayan kopyasıdır.
func idle(b *core.Block) *core.Block {
	cp := *b
	for cp.Nonce++; meetsBits(seedHit(&cp, cp.Index), &cp); cp.Nonce++ {
	}
	cp.Hash = cp.CalculateHash()
	return &cp
}

// compact bloğun imzaları boş kopyasıdır.
func compact(b *core.Block) *core.Block {
	cp := *b
	cp.Transactions = unsigned(b.Transactions...)
	return &cp
}

func unsigned(txs ...core.Transaction) []core.Transaction {
	out := slices.Clone(txs)
	for i := range out {
		out[i].PublicKey, out[i].Signature = nil, nil
	}
	return out
}

func headersOf(blocks ...*core.Block) []core.BlockHeader {
	out := make([]core.BlockHeader, len(blocks))
	for i, b := range blocks {
		out[i] = headerOf(b)
	}
	return out
}

// checkIdle sunucunun hiçbir yuva ya da kota tutmadığını sınar.
func checkIdle(t *testing.T, ps *P2PServer) {
	t.Helper()
	for _, p := range []*slotPool{ps.conns, ps.decodes, ps.serves, ps.waits} {
		if len(p.all)+len(p.shared)+len(p.open) != 0 {
			t.Fatal("yuva bırakılmadı")
		}
	}
	for _, q := range []*groupQuota{ps.connQuota, ps.decodeQuota, ps.serveQuota, ps.waitQuota} {
		for g, c := range q.counts {
			if c != 0 {
				t.Fatalf("kota bırakılmadı: %s %d", g, c)
			}
		}
	}
	if len(ps.probes) != 0 {
		t.Fatal("sınama belirteci kaldı")
	}
}

// checkPool havuza pending'den başka yalnızca sent içindeki, imzası geçerli işlemlerin girdiğini sınar.
func (n *fuzzNode) checkPool(t *testing.T, ps *P2PServer, sent []core.Transaction) {
	t.Helper()
	ids, err := ps.Mempool.Inventory(core.MempoolMaxTxs)
	if err != nil {
		t.Fatal(err)
	}
	valid := map[string]bool{n.pending.ID(): true}
	for i := range sent {
		if sent[i].VerifyStateless(core.RegtestParams) == nil && n.signed(&sent[i]) {
			valid[sent[i].ID()] = true
		}
	}
	for _, id := range ids {
		if !valid[id] {
			t.Fatalf("havuza eşin göndermediği ya da geçersiz bir işlem girdi: %s", id)
		}
	}
	if n.bc.TipHash() != n.tip().Hash || slices.Contains(ids, n.pending.ID()) {
		return
	}
	for i := range sent { // yerini aynı sıradaki işlem almış olmalı
		if sent[i].Sender == n.pending.Sender && sent[i].Nonce == n.pending.Nonce && slices.Contains(ids, sent[i].ID()) {
			return
		}
	}
	t.Fatal("bekleyen işlem havuzdan düştü")
}

// fuzzConn gelen bir bağlantıdır: okuma data'dan, yazma out'a.
type fuzzConn struct {
	net.Conn
	in  *bytes.Reader
	out bytes.Buffer
}

func (c *fuzzConn) Read(p []byte) (int, error)       { return c.in.Read(p) }
func (c *fuzzConn) Write(p []byte) (int, error)      { return c.out.Write(p) }
func (c *fuzzConn) Close() error                     { return nil }
func (c *fuzzConn) SetReadDeadline(time.Time) error  { return nil }
func (c *fuzzConn) SetWriteDeadline(time.Time) error { return nil }
func (c *fuzzConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP(fuzzRemote), Port: 40000}
}

// fuzzReplies istek türüne verilen yanıtın türüdür.
var fuzzReplies = map[string]string{msgGetHeaders: msgHeaders, msgGetBlock: msgBlock, msgGetMempool: msgInv,
	msgGetTxs: msgTxs, msgWaitTip: msgTip, msgGetAddr: msgAddr}

// FuzzHandleConnection gelen bağlantıda keyfi baytlardır. İş taşımayan blok senkronizasyon tetiklemez ve
// ucu değiştirmez; havuza yalnızca geçerli işlem girer; eş yalnızca bozuk JSON ya da blok yüzünden geri
// çevrilir; yanıt isteğin türündedir ve bütün yuvalar bırakılır.
func FuzzHandleConnection(f *testing.F) {
	n := newFuzzNode(f)
	alice, bob := n.keys[0].id, n.keys[1].id
	genesis := n.script[0].PrevHash
	add := func(fix uint8, m message) { f.Add(encodeFuzz(&m), fix) }
	for _, b := range []*core.Block{n.ahead[0], n.ahead[1], n.ahead[3], n.side, n.tip(), n.fork[0], n.fork[1], {}} {
		add(0, stamped(message{Type: msgBlock, Block: b}))
		add(fixSign, message{Type: msgBlock, Block: compact(b), Port: 9000, Network: genesis})
		add(fixSeal, message{Type: msgBlock, Block: compact(b)})
		add(fixSeal|fixPeer, message{Type: msgBlock, Block: compact(b), Port: 9000})
	}
	for _, b := range []*core.Block{n.ahead[0], n.ahead[1], n.fork[1]} {
		add(fixHash, message{Type: msgBlock, Block: idle(b)})
	}
	add(0, message{Type: msgBlock, Block: n.ahead[0], Network: strings.Repeat("0", 64)})
	add(0, message{Type: msgBlock})
	for _, hash := range []string{"", "x", n.tip().Hash, n.side.Hash, n.script[3].Hash, strings.ToUpper(n.tip().Hash)} {
		add(0, message{Type: msgGetBlock, Hash: hash})
		add(fixPeer, message{Type: msgWaitTip, Hash: hash, Port: 9000})
		add(0, message{Type: msgGetHeaders, Locator: []string{hash, genesis}})
		add(0, message{Type: msgGetTxs, TxIDs: []string{hash, n.pending.ID()}})
	}
	add(0, message{Type: msgGetHeaders})
	add(0, message{Type: msgGetHeaders, Locator: slices.Repeat([]string{genesis}, core.MaxLocatorHashes+1)})
	add(0, message{Type: msgGetTxs, TxIDs: slices.Repeat([]string{n.pending.ID()}, maxPullTxs+1)})
	add(0, message{Type: msgGetTxs, TxIDs: []string{n.pending.ID(), n.pending.ID()}})
	add(0, message{Type: msgGetMempool})
	add(0, message{Type: msgGetAddr, Network: genesis, Probe: "x"})
	add(0, message{Type: msgAddr, Addrs: []string{"1.2.3.4:5"}})
	add(0, message{Type: msgHeaders, Headers: headersOf(n.ahead...)})
	add(0, message{Type: "yeni", Version: math.MaxUint32, Services: math.MaxUint64})
	next := n.pay(0, bob, core.Coin, core.MempoolMinFee, 2)
	gap := n.pay(0, bob, core.Coin, core.MempoolMinFee, 3)
	back := n.pay(1, alice, core.Coin, core.MempoolMinFee, 1)
	big := n.pay(0, bob, math.MaxInt64, math.MaxInt64, 2)
	bare := n.pay(0, bob, -1, -1, 0)
	add(0, message{Type: msgTxs, Txs: []core.Transaction{next}})
	forged := next
	forged.Signature = bytes.Clone(next.Signature)
	forged.Signature[100] ^= 1
	add(0, message{Type: msgTxs, Txs: []core.Transaction{forged}})
	for _, txs := range [][]core.Transaction{{next}, {gap, next}, {gap, gap, back, next}, {next, next}, {big}, {bare}, {{}},
		{n.pending, next, {Sender: core.CoinbaseSender, IsCoinbase: true}}, slices.Repeat([]core.Transaction{next}, maxTxsPerMsg+1)} {
		add(fixSign, message{Type: msgTxs, Txs: unsigned(txs...)})
		add(0, message{Type: msgTxs, Txs: unsigned(txs...)})
	}
	for _, s := range []string{"", "{", "null", "[]", "1", `"block"`, `{"type":1}`, `{"type":"block","block":[]}`, "{}{}", "\x00", "{]",
		`{"type":"getblock","hash":null}`, `{"type":"txs","txs":[null]}`, `{"type":"block","block":{"transactions":[null]}}`} {
		f.Add([]byte(s), uint8(0))
	}
	f.Fuzz(func(t *testing.T, data []byte, fix uint8) {
		data = n.seal(data, fix)
		m, derr := decodeFuzz(data)
		ps := n.newServer(t)
		if fix&fixPeer != 0 {
			ps.AddPeer(net.JoinHostPort(fuzzRemote, "9000"))
		}
		conn := &fuzzConn{in: bytes.NewReader(data)}
		id := peerIDOf(conn.RemoteAddr())
		ps.handleConnection(conn, id)
		defer n.reset(t, m.Block)
		checkIdle(t, ps)
		if len(data) > maxBlockMessageBytes {
			return // sınır iletiyi keser: m alıcının okuduğu ileti olmayabilir
		}

		block := derr == nil && m.Type == msgBlock && m.Block != nil && !ps.otherNetwork(m.Network)
		work := block && fuzzHasWork(m.Block)
		if tip := n.bc.TipHash(); tip != n.tip().Hash && (!work || tip != m.Block.Hash) {
			t.Fatalf("ileti ucu %s yaptı", tip)
		}
		if len(ps.syncCh) != 0 && (!work || m.Block.MerkleRoot != m.Block.ComputeMerkleRoot()) {
			t.Fatal("iş taşımayan ya da gövdesi başlığına bağlı olmayan blok senkronizasyon tetikledi")
		}
		if len(ps.relayCh) != 0 && !work {
			t.Fatal("iş taşımayan blok yayına girdi")
		}
		var syn *json.SyntaxError
		honest := block && n.bodies[m.Block.Hash] != nil && bytes.Equal(encodeFuzz(&message{Block: m.Block}), encodeFuzz(&message{Block: n.bodies[m.Block.Hash]}))
		if ps.prot.isDiscouraged(id) && (fix&fixPeer != 0 || honest || (!block && !errors.As(derr, &syn))) {
			t.Fatalf("eş haksız yere geri çevrildi (%v)", derr)
		}
		var sent []core.Transaction
		if derr == nil && m.Type == msgTxs && !ps.otherNetwork(m.Network) {
			sent = m.Txs
		}
		n.checkPool(t, ps, sent)
		if len(sent) == 1 && sent[0].ID() == next.ID() && mempoolLen(t, ps.Mempool) != 2 {
			t.Fatal("eşin geçerli işlemi havuza girmedi")
		}
		if conn.out.Len() == 0 {
			return
		}
		dec := json.NewDecoder(&conn.out)
		var resp message
		if err := dec.Decode(&resp); err != nil || dec.More() || derr != nil || resp.Type != fuzzReplies[m.Type] || resp.Type == "" {
			t.Fatalf("%q iletisine %q yanıtı (%v, %v)", m.Type, resp.Type, err, derr)
		}
	})
}

// fuzzPeer isteklere yazılı yanıtları veren eştir. request TCP ile bağlandığından yerel bir dinleyicidir.
type fuzzPeer struct {
	addr string
	mu   sync.Mutex
	left int // kalan yanıt: sonsuz başlık döngüsü istek sayısıyla sınırlanır
	// body gövde ve işlem isteklerinin, other diğerlerinin yanıtıdır; honest kimliği bilinen gövdeyi verir.
	body, other []byte
	honest      map[string]*core.Block
}

func newFuzzPeer(f *testing.F) *fuzzPeer {
	f.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { ln.Close() })
	p := &fuzzPeer{addr: ln.Addr().String()}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go p.serve(conn)
		}
	}()
	return p
}

func (p *fuzzPeer) script(other, body []byte, honest map[string]*core.Block) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.left, p.other, p.body, p.honest = 12, other, body, honest
}

func (p *fuzzPeer) serve(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return
	}
	req, err := decodeFuzz(line)
	if err != nil {
		return
	}
	p.mu.Lock()
	out := p.other
	if req.Type == msgGetBlock || req.Type == msgGetTxs {
		out = p.body
		if b := p.honest[req.Hash]; b != nil {
			out = encodeFuzz(&message{Type: msgBlock, Block: b})
		}
	}
	p.left--
	done := p.left < 0
	p.mu.Unlock()
	if !done {
		conn.Write(out)
	}
}

// FuzzPeerResponse'un istekleri.
const (
	askSync     = iota // başlık öncelikli senkronizasyon
	askPresync         // küçük pencereyle: derin dalda ön-senkronizasyon
	askTip             // uç yoklaması
	askAddrs           // adres öğrenme
	askMempool         // havuz eşitlemesi
	askProbe           // yedek adayı sınaması
	askHasBlock        // kazılan bloğun eşte olup olmadığı
	fuzzAsks
	askBackup = 1 << 7 // eş yapılandırılmış değil, yedektir
)

// FuzzPeerResponse kendi isteklerimize verilen keyfi yanıtlardır: other başlık, uç, envanter ve adres
// isteklerinin, body gövde ve işlem isteklerinin yanıtıdır. Senkronizasyonu yalnızca uç yoklamasında iş
// taşıyan bir başlık tetikler; ucu yalnızca iş taşıyan blok, havuzu yalnızca geçerli işlem değiştirir.
func FuzzPeerResponse(f *testing.F) {
	n := newFuzzNode(f)
	peer := newFuzzPeer(f)
	genesis := n.script[0].PrevHash
	add := func(kind, fix uint8, other, body message) { f.Add(kind, fix, encodeFuzz(&other), encodeFuzz(&body)) }
	hdrs := func(typ string, blocks ...*core.Block) message {
		return message{Type: typ, Headers: headersOf(blocks...)}
	}
	first := message{Type: msgBlock, Block: compact(n.ahead[0])}
	for _, role := range []uint8{0, askBackup} {
		add(askSync|role, fixHonest, hdrs(msgHeaders, n.ahead...), first)
		add(askSync|role, fixHonest, hdrs(msgHeaders, n.fork...), first)
		add(askSync|role, fixSign, hdrs(msgHeaders, n.ahead[0]), first)
		add(askSync|role, fixSeal|fixBind, hdrs(msgHeaders, n.ahead[0]), first)
		add(askPresync|role, fixHonest, hdrs(msgHeaders, n.fork...), first)
		add(askPresync|role, fixHonest, hdrs(msgHeaders, n.fork[:3]...), first)
		add(askPresync|role, 0, hdrs(msgHeaders, n.fork...), message{Type: msgBlock})
		add(askTip|role, fixHonest, hdrs(msgTip, n.ahead[0]), first)
		add(askTip|role, fixSeal|fixBind, hdrs(msgTip, n.ahead[0]), first)
		add(askTip|role, 0, hdrs(msgTip, n.ahead[2]), first)
		add(askTip|role, 0, hdrs(msgTip, n.side), first)
		add(askTip|role, 0, hdrs(msgTip, n.tip()), first)
		add(askMempool|role, fixSign|fixBind, message{Type: msgInv}, message{Type: msgTxs,
			Txs: unsigned(n.pay(0, n.keys[1].id, core.Coin, core.MempoolMinFee, 2), n.pay(1, n.keys[0].id, core.Coin, core.MempoolMinFee, 1))})
		add(askAddrs|role, 0, message{Type: msgAddr, Network: genesis, Addrs: []string{"127.0.0.1:5", "[::1]:6", "x", "8.8.8.8:0"}}, message{})
		add(askProbe|role, 0, message{Type: msgAddr, Network: genesis}, message{})
	}
	bad := compact(n.ahead[0])
	bad.Transactions = append(bad.Transactions, bad.Transactions[1])
	add(askSync|askBackup, fixSign|fixWork|fixHash|fixBind, hdrs(msgHeaders, n.ahead[0]), message{Type: msgBlock, Block: bad})
	add(askSync, fixSeal|fixBind, hdrs(msgHeaders, n.ahead[0]), message{Type: msgBlock, Block: bad})
	add(askTip, fixHash, hdrs(msgTip, idle(n.ahead[0])), message{})
	add(askTip, fixHash, hdrs(msgTip, idle(n.ahead[1])), message{})
	add(askTip, 0, message{Type: msgTip}, message{})
	add(askTip, 0, hdrs(msgTip, n.ahead...), message{})
	add(askMempool, 0, message{Type: msgInv, TxIDs: []string{n.pending.ID(), "x"}}, message{})
	add(askAddrs, 0, message{Type: msgAddr, Network: strings.Repeat("0", 64)}, message{})
	add(askAddrs, 0, message{Type: msgAddr, Network: genesis, Addrs: slices.Repeat([]string{"1.2.3.4:5"}, maxAddrsPerMsg+1)}, message{})
	add(askHasBlock, fixHonest, message{}, message{Type: msgBlock})
	add(askHasBlock, 0, message{}, message{Type: msgBlock, Block: &core.Block{}})
	for kind := uint8(0); kind < fuzzAsks; kind++ {
		f.Add(kind, uint8(0), []byte("{"), []byte("null"))
		f.Add(kind, uint8(0), []byte("null"), []byte("{]"))
		f.Add(kind|askBackup, uint8(0), []byte("]"), []byte{})
	}
	stop := make(chan struct{})
	f.Fuzz(func(t *testing.T, kind, fix uint8, other, body []byte) {
		other, body = n.seal(other, fix), n.seal(body, fix)
		om, oerr := decodeFuzz(other)
		bm, berr := decodeFuzz(body)
		if fix&fixBind != 0 && oerr == nil && berr == nil {
			if bm.Block != nil && len(om.Headers) > 0 {
				om.Headers[len(om.Headers)-1] = headerOf(bm.Block)
			}
			for i := range bm.Txs {
				om.TxIDs = append(om.TxIDs, bm.Txs[i].ID())
			}
			other = encodeFuzz(om)
		}
		honest := map[string]*core.Block{}
		if fix&fixHonest != 0 {
			honest = n.bodies
		}
		peer.script(other, body, honest)
		ps := n.newServer(t)
		backup := kind&askBackup != 0
		if backup {
			ps.addBackup(peer.addr)
		} else {
			ps.AddPeer(peer.addr)
		}
		ps.EnableDiscovery(MemoryAddrBook(n.bc), nil)
		blocks := []*core.Block{bm.Block}
		for _, h := range om.Headers {
			blocks = append(blocks, blockOf(h))
		}
		defer n.reset(t, blocks...)

		ask := kind &^ askBackup % fuzzAsks
		switch ask {
		case askSync:
			ps.syncFrom(peer.addr, stop)
		case askPresync:
			ps.syncWindow = 2
			ps.syncFrom(peer.addr, stop)
			ps.syncFrom(peer.addr, stop) // ikinci tur: süren ön-senkronizasyon ya da erteleme
		case askTip:
			ps.pollTip(peer.addr, "", stop)
		case askAddrs:
			if added, err := ps.askAddrs(peer.addr, time.Now()); added != ps.addrs.Len() || (err == nil && om.Network != ps.genesis) {
				t.Fatalf("%q ağından %d adres öğrenildi, tabloda %d (%v)", om.Network, added, ps.addrs.Len(), err)
			}
		case askMempool:
			ps.pullMempool(peer.addr, stop)
		case askProbe:
			if err := ps.probeBackup(peer.addr); err == nil && om.Network != ps.genesis {
				t.Fatalf("%q ağındaki aday yedek sayıldı", om.Network)
			}
		case askHasBlock:
			if ok, _ := ps.PeerHasBlock(peer.addr, n.tip().Hash); ok && len(honest) == 0 && bm.Block.Hash != n.tip().Hash {
				t.Fatal("eş bloğu vermedi ama var sayıldı")
			}
		}

		checkIdle(t, ps)
		if ask != askAddrs && ps.addrs.Len() != 0 {
			t.Fatal("istenmemiş adres öğrenildi")
		}
		if tip := n.bc.TipHeader(); tip.Hash != n.tip().Hash && (ask > askTip || !fuzzHasWork(blockOf(tip))) {
			t.Fatalf("yanıt ucu %s yaptı", tip.Hash)
		}
		if len(ps.syncCh) != 0 && (ask != askTip || len(om.Headers) != 1 || !fuzzHasWork(blockOf(om.Headers[0]))) {
			t.Fatal("iş taşımayan başlık senkronizasyon tetikledi")
		}
		var sent []core.Transaction
		if ask == askMempool && berr == nil {
			sent = bm.Txs
		}
		n.checkPool(t, ps, sent)
		if !backup && (!ps.isConfigured(peer.addr) || ps.prot.isDiscouraged(peerIDFor("127.0.0.1"))) {
			t.Fatal("yapılandırılmış eş çıkarıldı ya da geri çevrildi")
		}
	})
}

// FuzzLearnAddrs bir kaynağın verdiği adres listesidir (satır başına bir adres). Tabloya yalnızca kanonik
// biçimli ve regtest dışında yalnızca yönlendirilebilir adres girer, kaynağın payı aşılmaz.
func FuzzLearnAddrs(f *testing.F) {
	for _, s := range []string{"8.8.8.8:18001", "[2001:4860:4860::8888]:1", "[::ffff:8.8.8.8]:1", "127.0.0.1:1", "10.0.0.1:1",
		"[::1]:1", "[fe80::1%eth0]:1", "[64:ff9b::a00:1]:1", "[2002:a00:1::]:1", "0.0.0.0:1", "[::]:1", "224.0.0.1:1", "[ff02::1]:1",
		"8.8.8.8:0", "8.8.8.8:65536", "8.8.8.8:+1", "8.8.8.8:01", "8.8.8.8", "ad:1", "08.8.8.8:1", "[8.8.8.8]:1", ":1", "", "[::ffff:127.0.0.1]:1",
		"8.8.8.8:1\n[::ffff:808:808]:1\n8.8.4.4:1"} {
		f.Add(s, false)
		f.Add(s, true)
	}
	var many []string
	for i := range addrPerSource + 5 {
		many = append(many, fmt.Sprintf("8.8.%d.8:1", i))
	}
	f.Add(strings.Join(many, "\n"), false)
	now := time.Unix(1_800_000_000, 0)
	f.Fuzz(func(t *testing.T, data string, local bool) {
		book := &AddrBook{allowLocal: local, entries: map[string]*addrEntry{}, log: slog.New(slog.DiscardHandler)}
		list := strings.Split(data, "\n")
		known := func(a string) bool { return a == "8.8.4.4:1" }
		added := book.learn("kaynak", list, known, now)
		if added != book.Len() || added > addrPerSource || added > len(list) {
			t.Fatalf("%d adresten %d eklendi, tabloda %d", len(list), added, book.Len())
		}
		for a, e := range book.snapshot() {
			ap, err := netip.ParseAddrPort(a)
			if err != nil || ap.String() != a || ap.Port() == 0 || ap.Addr().Zone() != "" || ap.Addr().Is4In6() || known(a) || e.Addr != a {
				t.Fatalf("kanonik olmayan ya da bilinen adres öğrenildi: %q (%v)", a, err)
			}
			if again, ok := canonicalAddr(a, local); !ok || again != a {
				t.Fatalf("kanonik biçim durağan değil: %q → %q", a, again)
			}
			ip := ap.Addr()
			if ip.IsUnspecified() || ip.IsMulticast() || (!local && (!ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback())) {
				t.Fatalf("yönlendirilemez adres öğrenildi: %q", a)
			}
		}
		if book.learn("kaynak", list, known, now) != 0 && added < addrPerSource {
			t.Fatal("aynı liste ikinci kez yeni adres ekledi")
		}
		if book.learn("başka", list, known, now); book.Len() > addrTableMax || book.Len() > len(list) {
			t.Fatalf("tablo sınırı aşıldı: %d", book.Len())
		}
	})
}

// FuzzNodeAPI düğümün HTTP API'sidir: gövde boşsa target okunur, değilse gövde POST /tx ile gönderilir. fix'in
// ilk biti gövdedeki işlemi göndereninin anahtarıyla imzalar. Hiçbir istek iç hata (500) vermemeli, havuza
// yalnızca geçerli işlem girmelidir.
func FuzzNodeAPI(f *testing.F) {
	n := newFuzzNode(f)
	view := func(tx core.Transaction) *apitx.Tx {
		v, err := apitx.FromCore(core.RegtestParams.Name, &tx)
		if err != nil {
			f.Fatal(err)
		}
		return &v
	}
	pending := view(n.pending)
	tip, txid := n.tip().Hash, n.tip().Transactions[0].ID()
	for _, target := range []string{"/balance?address=" + pending.Sender, "/balance?address=" + n.pending.Sender, "/balance", "/latestblock", "/latestblock?offset=1&limit=1",
		"/latestblock?txid=" + txid, "/latestblock?offset=-1", "/header", "/header?hash=" + tip, "/header?hash=" + n.side.Hash, "/headers?from=0", "/headers?from=8&count=500",
		"/headers?from=9223372036854775807&count=1", "/headers?from=-1", "/block?height=0", "/block?hash=" + tip, "/block?height=8&offset=9223372036854775807&limit=200",
		"/block?height=8&hash=" + tip, "/block?height=8&txid=" + txid, "/transaction?id=" + txid, "/transaction?id=" + strings.ToUpper(txid), "/merkleproof?id=" + txid,
		"/history?address=" + pending.Sender, "/history?address=" + pending.Sender + "&before=1:0&limit=200", "/history?address=" + pending.Sender + "&before=9223372036854775807:2147483647",
		"/confirmations?hash=" + tip, "/confirmations?hash=" + n.script[0].Hash, "/mininginfo", "/mininginfo?blocks=1", "/mininginfo?blocks=10080", "/mininginfo?blocks=0",
		"/tx", "/txpolicy?address=" + pending.Receiver, "/", "//block", "/block?height=8;hash=1", "/block?%zz"} {
		f.Add(target, uint8(0), []byte(nil))
	}
	next := n.pay(0, n.keys[1].id, core.Coin, core.MempoolMinFee, 2)
	odd := next
	odd.Commitment = []byte{1}
	coinbase := n.tip().Transactions[0]
	for _, tx := range []core.Transaction{next, n.pending, odd, coinbase, n.pay(0, n.keys[1].id, math.MaxInt64, math.MaxInt64, 2),
		n.pay(0, n.keys[0].id, 1, core.MempoolMinFee, 2), n.pay(1, n.keys[0].id, core.Coin, 2*core.MempoolMinFee, 1)} {
		v := view(tx)
		v.PublicKey, v.Signature = nil, nil
		body, err := json.Marshal(v)
		if err != nil {
			f.Fatal(err)
		}
		f.Add("/tx", uint8(0), body)
		f.Add("/tx", uint8(1), body)
	}
	for _, s := range []string{"{", "null", "{}", "[]", "{}{}", `{"x":1}`, `{"amount":1e3}`} {
		f.Add("/tx", uint8(0), []byte(s))
	}
	f.Fuzz(func(t *testing.T, target string, fix uint8, body []byte) {
		u, err := url.ParseRequestURI(target) // net/http'nin istek satırını çözdüğü gibi
		if err != nil || strings.ContainsAny(target, " \r\n") {
			return
		}
		if fix&1 != 0 {
			var v apitx.Tx
			if json.Unmarshal(body, &v) == nil {
				if tx, err := v.ToCore(core.RegtestParams.Name); err == nil {
					n.sign(&tx)
					v.PublicKey, v.Signature = tx.PublicKey, tx.Signature
					if body, err = json.Marshal(&v); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		ps := n.newServer(t)
		api := NewAPIServer(":0", n.bc)
		api.Mempool = ps.Mempool
		var accepted []core.Transaction
		api.OnTxAccepted = func(tx core.Transaction) { accepted = append(accepted, tx) }
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if len(body) > 0 {
			req = httptest.NewRequest(http.MethodPost, "/tx", bytes.NewReader(body))
		} else {
			req.URL, req.RequestURI = u, target
		}
		rec := httptest.NewRecorder()
		api.Handler().ServeHTTP(rec, req)
		if rec.Code >= http.StatusInternalServerError {
			t.Fatalf("%s: durum %d %s", req.URL, rec.Code, rec.Body)
		}
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") && !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("%s: yanıt JSON değil: %s", req.URL, rec.Body)
		}
		if (len(accepted) == 1) != (len(body) > 0 && rec.Code == http.StatusOK) {
			t.Fatalf("durum %d, kabul edilen işlem %d", rec.Code, len(accepted))
		}
		n.checkPool(t, ps, accepted)
		if n.bc.TipHash() != n.tip().Hash {
			t.Fatal("API ucu değiştirdi")
		}
	})
}

// FuzzMiningAPI kazım arayüzünün istekleridir: auth Authorization başlığı, body /submit gövdesi (boşsa iş
// istenir). fix'in ilk bitinde anahtar doğrudur ve gövdedeki kimliğin yerine düğümün verdiği iş yazılır;
// ikincisinde nonce, gövdedekinden başlayarak işin hedefini tutana kadar aranır (işin damgası yerel saatten
// geldiğinden sabit bir nonce her koşuda tutmaz) ve gönderim kabul edilmelidir. Uç yalnızca 200 alan
// gönderimle değişir.
func FuzzMiningAPI(f *testing.F) {
	n := newFuzzNode(f)
	for _, auth := range []string{"", "Bearer ", "Bearer " + testToken, "bearer " + testToken, testToken} {
		f.Add(auth, "", uint8(0), []byte(nil))
	}
	for _, known := range []string{"", "x", "&%zz", strings.Repeat("0", 32)} {
		f.Add("", known, uint8(1), []byte(nil))
	}
	for i := range 4 {
		f.Add("", "", uint8(1), []byte(submitBody("x", fmt.Sprintf("%016x", i))))
	}
	f.Add("", "", uint8(3), []byte(submitBody("x", "0000000000000000")))
	for _, s := range []string{submitBody("x", "0"), submitBody("x", "00000000000000FF"), submitBody(strings.Repeat("0", 32), "0000000000000000"),
		"{", "{}", "null", "[]", `{"id":"x","nonce":"0000000000000000"}{}`, `{"id":"x","nonce":"0000000000000000","x":1}`} {
		f.Add("Bearer "+testToken, "", uint8(0), []byte(s))
	}
	f.Fuzz(func(t *testing.T, auth, known string, fix uint8, body []byte) {
		ps := n.newServer(t)
		api, err := NewMiningAPI(ps, n.keys[2].id, testToken)
		if err != nil {
			t.Fatal(err)
		}
		api.hold, api.miner.checkDelay = time.Millisecond, time.Hour
		defer n.reset(t)
		defer api.quitOnce.Do(func() { close(api.quit) }) // kabul denetimi zincir kapanmadan biter
		do := func(method, target string, body []byte) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, target, bytes.NewReader(body))
			req.Header.Set("Authorization", auth)
			rec := httptest.NewRecorder()
			api.Handler().ServeHTTP(rec, req)
			if rec.Code >= http.StatusInternalServerError || !json.Valid(rec.Body.Bytes()) {
				t.Fatalf("%s %s: durum %d %s", method, target, rec.Code, rec.Body)
			}
			if auth != "Bearer "+testToken && rec.Code != http.StatusUnauthorized {
				t.Fatalf("anahtarsız istek: durum %d", rec.Code)
			}
			return rec
		}
		if fix&1 != 0 {
			auth = "Bearer " + testToken
		}
		rec := do(http.MethodGet, workapi.PathWork+"?known="+url.QueryEscape(known), nil)
		if len(body) == 0 {
			return
		}
		var in workapi.Submit
		solved := false
		if fix&1 != 0 && json.Unmarshal(body, &in) == nil {
			var w workapi.Work
			if err := json.Unmarshal(rec.Body.Bytes(), &w); err != nil {
				t.Fatal(err)
			}
			if start, ok := parseNonce(in.Nonce); ok && fix&2 != 0 {
				raw, err := hex.DecodeString(w.Header)
				if err != nil {
					t.Fatal(err)
				}
				b := core.ParseHeader([core.HeaderSize]byte(raw))
				for b.Nonce = start; !meetsBits(seedHit(b, b.Index), b); b.Nonce++ {
				}
				in.Nonce, solved = fmt.Sprintf("%016x", b.Nonce), true
			}
			body = []byte(submitBody(w.ID, in.Nonce))
		}
		rec = do(http.MethodPost, workapi.PathSubmit, body)
		if ok := rec.Code == http.StatusOK; ok != (n.bc.TipHash() != n.tip().Hash) || (solved && !ok) {
			t.Fatalf("durum %d, uç %s", rec.Code, n.bc.TipHash())
		}
	})
}
