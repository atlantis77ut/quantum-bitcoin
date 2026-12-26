package pool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/workapi"
)

// Havuz protokolünün iki ucunun fuzz hedefleri (docs/TESTNET.md "Sınama"): kazıcının havuza gönderdiği
// satırlar (FuzzMinerSession; bağlantılar kimliksizdir) ve havuzun kazıcıya gönderdikleri (FuzzPoolMessages).

const fuzzPrefix = 0x0102 // sınama sunucusunun verdiği nonce öneki

// fuzzConn okunacak baytları belli bir bağlantıdır; yazılanlar out'a gider.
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
	return &net.TCPAddr{IP: net.IPv4(203, 0, 113, 7), Port: 40000}
}

// okNode her bloğu kabul eden düğümdür.
type okNode struct{}

func (okNode) RoundTrip(r *http.Request) (*http.Response, error) {
	body := fmt.Sprintf(`{"hash":"%s","height":9}`, strings.Repeat("c", 64))
	return &http.Response{StatusCode: http.StatusOK, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{},
		Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func fuzzAddress(f *testing.F) string {
	a, err := address.Encode("regtest", "01"+strings.Repeat("ab", 32))
	if err != nil {
		f.Fatal(err)
	}
	return string(a)
}

// fuzzWork bits hedefli, belirlenimci bir iştir; mark başlığı değiştirir.
func fuzzWork(f *testing.F, bits uint32, mark string) *workapi.Work {
	b := core.Block{Version: core.BlockVersion, Index: 9, Timestamp: 1_800_000_000, PrevHash: strings.Repeat(mark, 32),
		MerkleRoot: strings.Repeat("22", 32), Bits: bits}
	hdr, err := b.HeaderBytes()
	if err != nil {
		f.Fatal(err)
	}
	return &workapi.Work{ID: strings.Repeat(mark, 16), Network: "regtest", GenesisHash: core.RegtestParams.GenesisHash,
		Address: fuzzAddress(f), Height: 9, Header: hex.EncodeToString(hdr[:]), TxCount: 1, Reward: 1}
}

// FuzzMinerSession kazıcının bir bağlantıda gönderdiği satırlardır. Sayılan her pay ayrı bir nonce'tur ve
// işin hedefini tutar; bağlantı bitince yuvası bırakılır.
func FuzzMinerSession(f *testing.F) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ledger, err := OpenLedger(f.TempDir(), core.RegtestParams) // paylaşılır: yalnızca toplamı büyür
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { ledger.Close() })
	node, err := NewNodeClient("http://127.0.0.1:9101", "anahtar", "", core.RegtestParams)
	if err != nil {
		f.Fatal(err)
	}
	node.hc.Transport = okNode{}
	views := []*workapi.Work{fuzzWork(f, 0x1f00ffff, "11"), fuzzWork(f, core.RegtestParams.Bits, "33")} // ikincisinde her pay bloktur
	line := func(r request) string {
		out, err := json.Marshal(r)
		if err != nil {
			f.Fatal(err)
		}
		return string(out) + "\n"
	}
	login := request{ID: 1, Method: methodLogin, Version: ProtocolVersion, Network: "regtest", Address: fuzzAddress(f), Worker: "a", Agent: "b", Hashrate: 1000}
	for i, v := range views {
		w, err := newWork(v, core.RegtestParams)
		if err != nil {
			f.Fatal(err)
		}
		target := shareTarget(16, w.target)
		var good, bad string
		for n := uint64(fuzzPrefix) << nonceBits; good == "" || bad == ""; n++ {
			b := *w.block
			b.Nonce = n
			raw, err := b.PowHit(core.RegtestParams, b.Index)
			if err != nil {
				f.Fatal(err)
			}
			if new(big.Int).SetBytes(raw[:]).Cmp(target) <= 0 {
				good = formatNonce(n)
			} else {
				bad = formatNonce(n)
			}
		}
		sub := func(id uint64, job, nonce string) string {
			return line(request{ID: id, Method: methodSubmit, Job: job, Nonce: nonce})
		}
		in := line(login)
		easy := i == 1
		f.Add([]byte(in+sub(2, w.id, good)+sub(3, w.id, good)+sub(4, w.id, bad)), easy)
		f.Add([]byte(in+strings.Repeat(sub(2, w.id, bad), maxInvalid+2)), easy)
		f.Add([]byte(in+sub(2, w.id, "0000000000000000")+sub(3, "x", good)+line(request{ID: 4, Method: methodPing})+in), easy)
		f.Add([]byte(sub(2, w.id, good)), easy)
	}
	for _, change := range []func(*request){
		func(r *request) { r.Version = 2 },
		func(r *request) { r.Network = "mainnet" },
		func(r *request) { r.Address = "x" },
		func(r *request) { r.Address = strings.ToUpper(r.Address) },
		func(r *request) { r.Worker = "<b>" },
		func(r *request) { r.Hashrate = 1e308 },
		func(r *request) { r.Hashrate = -1 },
		func(r *request) { r.ID = 0 },
		func(r *request) { r.Method = "x" },
	} {
		r := login
		change(&r)
		f.Add([]byte(line(r)), false)
	}
	f.Add([]byte("{\n"), false)
	f.Add([]byte("null\n"), false)
	f.Add(bytes.Repeat([]byte("a"), maxRequestLine+1), false)
	f.Fuzz(func(t *testing.T, data []byte, easy bool) {
		if bytes.Count(data, []byte("\n")) >= messageBurst {
			return // hız sınırı bekletir
		}
		s := NewServer(Config{Params: core.RegtestParams, Node: node, Ledger: ledger, Log: quiet})
		s.minShare, s.firstShare, s.randPrefix = 4, 16, func() uint16 { return fuzzPrefix }
		view := views[0]
		if easy {
			view = views[1]
		}
		w, err := newWork(view, core.RegtestParams)
		if err != nil {
			t.Fatal(err)
		}
		s.setWork(w)
		nc := &fuzzConn{in: bytes.NewReader(data)}
		c := s.admit(nc)
		if c == nil {
			t.Fatal("bağlantı alınmadı")
		}
		go func() { defer s.wg.Done(); c.writeLoop() }()
		c.readLoop(context.Background())
		s.wg.Done()
		s.wg.Wait()

		if len(s.conns) != 0 || len(s.prefixes) != 0 || s.peers[c.key].conns != 0 {
			t.Fatal("bağlantının yuvası bırakılmadı")
		}
		if int64(len(w.seen)) != c.valid || (c.address == "" && c.valid+c.invalid+c.stale != 0) {
			t.Fatalf("%d pay sayıldı, %d nonce kayıtlı", c.valid, len(w.seen))
		}
		target := c.targets[w.id]
		for n := range w.seen {
			b := *w.block
			b.Nonce = n
			raw, err := b.PowHit(core.RegtestParams, b.Index)
			if err != nil || n>>nonceBits != fuzzPrefix || new(big.Int).SetBytes(raw[:]).Cmp(target) > 0 {
				t.Fatalf("hedefi tutmayan ya da başka önekteki nonce sayıldı: %x (%v)", n, err)
			}
		}
		for dec := json.NewDecoder(&nc.out); ; {
			var m serverMessage
			if err := dec.Decode(&m); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("yanıt çözülemiyor: %v", err)
			}
		}
	})
}

// FuzzPoolMessages havuzun kazıcıya gönderdiği satırlardır (kazıcı havuza güvenir ama çökmemelidir). Kazılacak
// iş yalnızca biçimi doğru, nonce'u sıfır bir başlıktır.
func FuzzPoolMessages(f *testing.F) {
	work := fuzzWork(f, core.RegtestParams.Bits, "11")
	job := jobView{ID: work.ID, Height: work.Height, Header: work.Header, Target: strings.Repeat("0f", 32)}
	lines := func(ms ...serverMessage) []byte {
		var out []byte
		for _, m := range ms {
			b, err := json.Marshal(m)
			if err != nil {
				f.Fatal(err)
			}
			out = append(append(out, b...), '\n')
		}
		return out
	}
	ok := serverMessage{ID: 1, OK: true, Prefix: "0102"}
	f.Add(lines(ok, serverMessage{Method: methodJob, Job: &job}, serverMessage{ID: 2, OK: true}, serverMessage{ID: 3, Error: errStale}, serverMessage{ID: 3}, serverMessage{Method: methodPause}))
	f.Add(lines(ok, serverMessage{ID: 2, Error: errLowHash}, serverMessage{ID: 99, OK: true}, serverMessage{}))
	f.Add(lines(ok, serverMessage{Method: methodJob}))
	for _, change := range []func(*jobView){
		func(j *jobView) { j.ID = "" },
		func(j *jobView) { j.Height = -1 },
		func(j *jobView) { j.Header = strings.Repeat("ff", core.HeaderSize) },
		func(j *jobView) { j.Header = strings.ToUpper(j.Header) },
		func(j *jobView) { j.Target = "" },
	} {
		j := job
		change(&j)
		f.Add(lines(ok, serverMessage{Method: methodJob, Job: &j}))
	}
	f.Add(lines(serverMessage{ID: 1, Error: errBusy}))
	f.Add(lines(serverMessage{ID: 1, Error: "\x00<b>"}))
	f.Add(lines(serverMessage{ID: 1, OK: true, Prefix: "01"}))
	f.Add([]byte("null\n"))
	f.Add(bytes.Repeat([]byte("a"), maxServerLine+1))
	f.Fuzz(func(t *testing.T, data []byte) {
		m := &Miner{cfg: MinerConfig{Params: core.RegtestParams, Address: work.Address}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		nc := &fuzzConn{in: bytes.NewReader(data)}
		s := &session{m: m, c: nc, wake: make(chan struct{}, 1), pending: map[uint64]struct{}{2: {}, 3: {}},
			inflight: make(chan struct{}, maxInflight), nextID: 1}
		s.inflight <- struct{}{}
		s.inflight <- struct{}{}
		in := bufio.NewReaderSize(nc, maxServerLine)
		if s.login(in) != nil {
			return
		}
		if err := s.readLoop(in); err == nil {
			t.Fatal("okuma döngüsü hatasız bitti")
		}
		if len(s.pending) != len(s.inflight) || m.accepted.Load()+m.rejected.Load()+m.stale.Load() != int64(2-len(s.pending)) {
			t.Fatalf("bekleyen %d, yuva %d", len(s.pending), len(s.inflight))
		}
		if j := s.job.Load(); j != nil {
			if b := core.ParseHeader(j.header); b.Nonce != 0 || b.Index != j.height || j.height < 1 || j.id == "" {
				t.Fatalf("bozuk iş kazılacak: %+v", j)
			}
		}
	})
}
