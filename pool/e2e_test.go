package pool

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"quantum-bitcoin/core"
	"quantum-bitcoin/network"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func startP2P(t *testing.T, peers ...string) (*core.Blockchain, *network.P2PServer, string) {
	t.Helper()
	bc, err := core.NewBlockchain(t.TempDir(), core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bc.Close() })
	ps := network.NewP2PServer("127.0.0.1:0", bc)
	for _, p := range peers {
		ps.AddPeer(p)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go ps.Serve(ln)
	t.Cleanup(func() { ln.Close() })
	return bc, ps, ln.Addr().String()
}

func newTestMiner(t *testing.T, addr string, account byte) *Miner {
	t.Helper()
	be, err := core.NewCPUBackend(core.RegtestParams, 2)
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewMiner(MinerConfig{Params: core.RegtestParams, URL: "tcp://" + addr, Address: testAddress(t, account),
		Worker: "rig", Agent: "sinama", Backend: be, Log: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// TestPoolMinesRealChain gerçek düğüm, havuz ve iki kazıcıyla uçtan uca sınar: zincir PoW dönemi
// sınırlarını (regtest'te 4 blok) aşarak uzar, blok ikinci düğüme ulaşır, ödül düğümde ayarlanan hesaba
// gider ve kayıttaki bloklar zincirdekilerdir.
func TestPoolMinesRealChain(t *testing.T) {
	peerChain, _, peerAddr := startP2P(t)
	bc, ps, _ := startP2P(t, peerAddr)
	const token = "0123456789abcdef0123456789abcdef"
	account := "01" + "ee00000000000000000000000000000000000000000000000000000000000000"
	api, err := network.NewMiningAPI(ps, account, token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { api.Shutdown(context.Background()) })
	web := httptest.NewServer(api.Handler())
	t.Cleanup(web.Close)
	client, err := NewNodeClient(web.URL, token, "", core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := NewNodeClient(web.URL, token+"0", "", core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	if err := wrong.Check(context.Background()); !errors.Is(err, ErrNodeAuth) {
		t.Fatalf("yanlış anahtar: %v", err)
	}
	f := &poolFixture{}
	f.start(t, client)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	miners := []*Miner{newTestMiner(t, f.addr, 7), newTestMiner(t, f.addr, 8)}
	done := make(chan error, len(miners))
	for _, m := range miners {
		go func() { done <- m.Run(ctx) }()
	}
	const want = 14
	eventually(t, "zincirin uzaması", func() bool { return bc.TipHeader().Index >= want })
	eventually(t, "ikinci düğümün yetişmesi", func() bool { return peerChain.TipHeader().Index >= want })
	eventually(t, "iki kazıcının da payı", func() bool { return miners[0].accepted.Load() > 0 && miners[1].accepted.Load() > 0 })
	cancel()
	for range miners {
		if err := <-done; err != nil {
			t.Fatalf("kazıcı: %v", err)
		}
	}
	rejected := miners[0].rejected.Load() + miners[1].rejected.Load()
	if rejected != 0 {
		t.Fatalf("dürüst kazıcının %d payı reddedildi", rejected)
	}
	eventually(t, "bağlantıların kapanması", func() bool { return f.srv.Status().Connections == 0 })
	tip := bc.TipHeader().Index
	rep, err := f.srv.ledger.Report(0, tip)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(rep.Blocks)) != tip {
		t.Fatalf("kayıtta %d blok, zincirde %d", len(rep.Blocks), tip)
	}
	for _, e := range rep.Blocks {
		b, err := bc.BlockByHash(e.Hash)
		if err != nil || b.Index != e.Height || b.Transactions[0].Receiver != account || b.Transactions[0].Amount != e.Reward {
			t.Fatalf("kayıttaki blok %+v zincirle tutmuyor (%v)", e, err)
		}
	}
	total, _ := new(big.Int).SetString(rep.TotalWork, 10)
	if total.Cmp(big.NewInt(16*tip)) < 0 { // her blok en az blok hedefi değerinde bir paydır
		t.Fatalf("toplam iş %s", total)
	}
}

// TestMinerReconnects havuz kapanıp aynı adreste yeniden açılınca kazıcının sürdüğünü, kalıcı rette ise
// durduğunu sınar.
func TestMinerReconnects(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	logins := make(chan struct{}, 8)
	go func() {
		for i := 0; ; i++ {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 1024)
			c.Read(buf)
			logins <- struct{}{}
			if i == 1 {
				io.WriteString(c, `{"id":1,"error":"bad-address"}`+"\n")
			}
			c.Close()
		}
	}()
	err = newTestMiner(t, ln.Addr().String(), 7).Run(context.Background())
	if !errors.Is(err, ErrPoolRefused) || len(logins) != 2 {
		t.Fatalf("hata %v, giriş denemesi %d", err, len(logins))
	}
}

type brokenBackend struct{ core.MineBackend }

func (brokenBackend) RoundSize() uint64 { return 1 }
func (brokenBackend) Name() string      { return "bozuk" }
func (brokenBackend) Scan([core.HeaderSize]byte, [32]byte, uint64, uint64) (uint64, bool, error) {
	return 0, false, errors.New("arıza")
}

func TestMinerStopsOnBackendError(t *testing.T) {
	m := newTestMiner(t, "127.0.0.1:1", 7)
	m.cfg.Backend = brokenBackend{}
	if err := m.Run(context.Background()); !errors.Is(err, ErrBackend) {
		t.Fatalf("hata %v", err)
	}
}

func TestParseJobRejects(t *testing.T) {
	w := testWork(t, 5, hardBits, 1, 1000)
	good := jobView{ID: w.ID, Height: 5, Header: w.Header, Target: hexText(make([]byte, 32))}
	if _, err := parseJob(&good); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(j *jobView){
		"kimlik":    func(j *jobView) { j.ID = "" },
		"yükseklik": func(j *jobView) { j.Height = 6 },
		"başlık":    func(j *jobView) { j.Header = j.Header[1:] },
		"nonce":     func(j *jobView) { j.Header = "01" + j.Header[2:] },
		"hedef":     func(j *jobView) { j.Target = "00" },
	} {
		j := good
		change(&j)
		if _, err := parseJob(&j); err == nil {
			t.Errorf("%s: iş kabul edildi", name)
		}
	}
	if _, err := parseJob(nil); err == nil {
		t.Error("boş iş kabul edildi")
	}
}

// TestNodeLoss düğüm yokken havuzun açık kaldığını ve kazıcıya "iş yok" dediğini sınar.
func TestNodeLoss(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	client, err := NewNodeClient(down.URL, "anahtar", "", core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	f := &poolFixture{}
	f.start(t, client)
	if r := f.login(t, 7); !r.paused || r.job != nil {
		t.Fatalf("düğüm yokken iş verildi: %+v", r.job)
	}
	if st := f.srv.Status(); st.NodeOK || st.Mining {
		t.Fatalf("durum %+v", st)
	}
}
