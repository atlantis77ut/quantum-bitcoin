package pool

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/workapi"
)

func hexText(b []byte) string { return hex.EncodeToString(b) }

// testAddress n'ye bağlı, geçerli bir regtest adresidir.
func testAddress(t *testing.T, n byte) string {
	t.Helper()
	a, err := address.Encode("regtest", "01"+strings.Repeat(fmt.Sprintf("%02x", n), 32))
	if err != nil {
		t.Fatal(err)
	}
	return string(a)
}

const waitLimit = 20 * time.Second

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(waitLimit); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: %s içinde olmadı", what, waitLimit)
		}
	}
}

// fakeNode düğümün kazım arayüzünün yerine geçer: zorluğu ve yanıtları test seçer.
type fakeNode struct {
	mu      sync.Mutex
	work    *workapi.Work // nil: 503
	submits []workapi.Submit
	answers []int // sıradaki /submit yanıtları; boşsa 200
}

func (f *fakeNode) set(w *workapi.Work) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.work = w
}

func (f *fakeNode) submitted() []workapi.Submit {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]workapi.Submit(nil), f.submits...)
}

func (f *fakeNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == workapi.PathWork {
		for i := 0; ; i++ {
			f.mu.Lock()
			work := f.work
			f.mu.Unlock()
			if work == nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "kazılmaz"})
				return
			}
			if work.ID != r.URL.Query().Get("known") || i == 20 {
				writeJSON(w, http.StatusOK, work)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	var in workapi.Submit
	_ = json.NewDecoder(r.Body).Decode(&in)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.submits = append(f.submits, in)
	status := http.StatusOK
	if len(f.answers) > 0 {
		status, f.answers = f.answers[0], f.answers[1:]
	}
	if status != http.StatusOK {
		writeJSON(w, status, map[string]string{"error": "ret"})
		return
	}
	writeJSON(w, status, workapi.Result{Hash: strings.Repeat("c", 64), Height: 1})
}

type poolFixture struct {
	srv  *Server
	node *fakeNode
	addr string
	stop func()
}

// newPool sahte düğüme bağlı bir havuzu 127.0.0.1'de açar; pay zorluğu sınamaya uygun küçüklüktedir.
func newPool(t *testing.T, w *workapi.Work) *poolFixture {
	t.Helper()
	f := &poolFixture{node: &fakeNode{work: w}}
	web := httptest.NewServer(f.node)
	t.Cleanup(web.Close)
	client, err := NewNodeClient(web.URL, "anahtar", "", core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	f.start(t, client)
	eventually(t, "ilk iş", func() bool { return f.srv.current().block != nil })
	return f
}

func (f *poolFixture) start(t *testing.T, client *NodeClient) {
	t.Helper()
	ledger, err := OpenLedger(t.TempDir(), core.RegtestParams)
	if err != nil {
		t.Fatal(err)
	}
	f.srv = NewServer(Config{Params: core.RegtestParams, Node: client, Ledger: ledger,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	f.srv.minShare, f.srv.firstShare = 4, 16
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.addr = ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.srv.Serve(ctx, ln) }()
	var once sync.Once
	f.stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("sunucu: %v", err)
			}
			ledger.Close()
		})
	}
	t.Cleanup(f.stop)
}

// rig elle sürülen bir kazıcı bağlantısıdır.
type rig struct {
	t      *testing.T
	c      net.Conn
	in     *bufio.Reader
	id     uint64
	prefix uint64
	job    *jobView
	paused bool
}

func (f *poolFixture) dial(t *testing.T) *rig {
	t.Helper()
	c, err := net.Dial("tcp", f.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return &rig{t: t, c: c, in: bufio.NewReader(c)}
}

func (r *rig) raw(line string) {
	r.t.Helper()
	r.c.SetWriteDeadline(time.Now().Add(waitLimit))
	if _, err := io.WriteString(r.c, line); err != nil {
		r.t.Logf("yazılamadı: %v", err) // sunucu kapatmış olabilir; sonucu okuma belirler
	}
}

// read sonraki iletiyi okur ve işi kaydeder; bağlantı kapandıysa nil döner.
func (r *rig) read() *serverMessage {
	r.t.Helper()
	r.c.SetReadDeadline(time.Now().Add(waitLimit))
	line, err := r.in.ReadBytes('\n')
	if err != nil {
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			r.t.Fatal("sunucu ne yanıtladı ne kapattı")
		}
		return nil
	}
	var m serverMessage
	if err := json.Unmarshal(line, &m); err != nil {
		r.t.Fatalf("ileti %q: %v", line, err)
	}
	switch m.Method {
	case methodJob:
		r.job, r.paused = m.Job, false
	case methodPause:
		r.paused = true
	}
	return &m
}

// call isteği gönderir ve yanıtını bekler; bağlantı yanıtsız kapandıysa nil döner.
func (r *rig) call(q request) *serverMessage {
	r.t.Helper()
	r.id++
	q.ID = r.id
	line, err := json.Marshal(q)
	if err != nil {
		r.t.Fatal(err)
	}
	r.raw(string(line) + "\n")
	for {
		if m := r.read(); m == nil || m.ID == q.ID {
			return m
		}
	}
}

func (r *rig) until(what string, ok func() bool) {
	r.t.Helper()
	for !ok() {
		if r.read() == nil {
			r.t.Fatalf("%s beklenirken bağlantı kapandı", what)
		}
	}
}

func loginRequest(t *testing.T, addr byte) request {
	return request{Method: methodLogin, Version: ProtocolVersion, Network: "regtest", Address: testAddress(t, addr),
		Worker: "rig", Hashrate: 1.6} // 16 denemede bir pay
}

func (f *poolFixture) login(t *testing.T, addr byte) *rig {
	t.Helper()
	r := f.dial(t)
	m := r.call(loginRequest(t, addr))
	if m == nil || !m.OK || len(m.Prefix) != 4 {
		t.Fatalf("giriş yanıtı %+v", m)
	}
	if _, err := fmt.Sscanf(m.Prefix, "%x", &r.prefix); err != nil {
		t.Fatal(err)
	}
	r.until("iş", func() bool { return r.job != nil || r.paused })
	return r
}

// solve işin [low, high] isabet aralığına düşen bir nonce bulur; from aynı nonce'u yeniden bulmamak içindir.
func (r *rig) solve(job *jobView, from uint64, low, high *big.Int) uint64 {
	r.t.Helper()
	hdr, ok := parseHeader(job.Header)
	if !ok {
		r.t.Fatal("başlık çözülemedi")
	}
	b := core.ParseHeader(hdr)
	for n := from; n < from+1<<14; n++ {
		b.Nonce = r.prefix<<nonceBits | n
		hit, err := b.PowHit(core.RegtestParams, b.Index)
		if err != nil {
			r.t.Fatal(err)
		}
		if v := new(big.Int).SetBytes(hit[:]); v.Cmp(low) >= 0 && v.Cmp(high) <= 0 {
			return b.Nonce
		}
	}
	r.t.Fatal("nonce bulunamadı")
	return 0
}

func (r *rig) target() *big.Int {
	v, _ := new(big.Int).SetString(r.job.Target, 16)
	return v
}

func (r *rig) good(from uint64) uint64 { return r.solve(r.job, from, new(big.Int), r.target()) }
func (r *rig) bad(from uint64) uint64 {
	return r.solve(r.job, from, new(big.Int).Add(r.target(), big.NewInt(1)), twoTo256)
}

func (r *rig) submit(job string, nonce uint64) string {
	r.t.Helper()
	m := r.call(request{Method: methodSubmit, Job: job, Nonce: formatNonce(nonce)})
	switch {
	case m == nil:
		return "kapandı"
	case m.OK:
		return ""
	}
	return m.Error
}

func (f *poolFixture) wantShares(t *testing.T, addr byte, shares int64, work *big.Int) {
	t.Helper()
	r, err := f.srv.ledger.Report(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range r.Shares {
		if s.Address == testAddress(t, addr) {
			if s.Shares != shares || s.Work != work.String() {
				t.Fatalf("kayıt %+v, beklenen %d pay, iş %s", s, shares, work)
			}
			return
		}
	}
	if shares != 0 {
		t.Fatalf("adres kayıtta yok: %+v", r.Shares)
	}
}

const hardBits = 0x1d00ffff // sınamada hiçbir payın karşılamadığı blok hedefi

func TestShares(t *testing.T) {
	w := testWork(t, 5, hardBits, 1, 1000)
	f := newPool(t, &w)
	f.srv.mu.Lock()
	prefix := uint16(0xabcd) // harfli önek: aşağıda büyük harfli yazımı denenir
	f.srv.randPrefix = func() uint16 { prefix++; return prefix }
	f.srv.mu.Unlock()
	r := f.login(t, 7)
	other := f.login(t, 8)
	if r.prefix == other.prefix {
		t.Fatal("iki bağlantı aynı öneki aldı")
	}
	if targetWork(r.target()).Int64() != 16 {
		t.Fatalf("pay zorluğu %s, beklenen 16", targetWork(r.target()))
	}
	first := r.good(0)
	if code := r.submit(r.job.ID, first); code != "" {
		t.Fatalf("geçerli pay: %s", code)
	}
	second := r.good(first&(1<<nonceBits-1) + 1)
	if code := r.submit(r.job.ID, second); code != "" {
		t.Fatalf("ikinci pay: %s", code)
	}
	for name, tc := range map[string]struct {
		job   string
		nonce uint64
		want  string
	}{
		"yineleme":         {r.job.ID, first, errDuplicate},
		"başkasının öneki": {r.job.ID, other.good(0), errBadNonce},
		"zorluk yetmez":    {r.job.ID, r.bad(0), errLowHash},
		"bilinmeyen iş":    {strings.Repeat("0", 32), first, errUnknownJob},
	} {
		if code := r.submit(tc.job, tc.nonce); code != tc.want {
			t.Errorf("%s: %q, beklenen %q", name, code, tc.want)
		}
	}
	for _, nonce := range []string{"", "xyz", strings.ToUpper(formatNonce(first)), formatNonce(first) + "00"} {
		if m := r.call(request{Method: methodSubmit, Job: r.job.ID, Nonce: nonce}); m == nil || m.Error != errBadNonce {
			t.Errorf("nonce %q: %+v", nonce, m)
		}
	}
	f.wantShares(t, 7, 2, big.NewInt(32))
	f.wantShares(t, 8, 0, nil)
	if n := len(f.node.submitted()); n != 0 {
		t.Fatalf("blok olmayan pay düğüme gönderildi (%d)", n)
	}

	// Uç değişti: eski işin payı bayattır, yeni işinki sayılır.
	old := r.job.ID
	stale := r.good(second&(1<<nonceBits-1) + 1)
	next := testWork(t, 6, hardBits, 2, 1060)
	f.node.set(&next)
	r.until("yeni iş", func() bool { return r.job.ID == next.ID })
	if code := r.submit(old, stale); code != errStale {
		t.Fatalf("bayat pay: %q", code)
	}
	if code := r.submit(next.ID, r.good(0)); code != "" {
		t.Fatalf("yeni işin payı: %q", code)
	}
	f.wantShares(t, 7, 3, big.NewInt(48))

	// Aynı uçta yenilenen iş öncekini bayatlatmaz.
	prev := *r.job
	refreshed := testWork(t, 6, hardBits, 2, 1090)
	f.node.set(&refreshed)
	r.until("yenilenen iş", func() bool { return r.job.ID == refreshed.ID })
	high, _ := new(big.Int).SetString(prev.Target, 16)
	if code := r.submit(prev.ID, r.solve(&prev, 1<<20, new(big.Int), high)); code != "" {
		t.Fatalf("aynı uçtaki önceki işin payı: %q", code)
	}
}

// TestShareCreditFollowsIssuedTarget bir işe tek hedef verildiğini sınar: kazıcı bulduğu nonce'a göre
// sonradan daha yüksek değerli bir hedef seçemez.
func TestShareCreditFollowsIssuedTarget(t *testing.T) {
	known := testWork(t, 5, hardBits, 1, 1000)
	f := newPool(t, &known)
	r := f.login(t, 7)
	w := testWork(t, 6, hardBits, 2, 1015) // girişten sonraki ilk uç: zorluk artık bağlantının kendi ölçümünden
	f.node.set(&w)
	r.until("ilk yeni iş", func() bool { return r.job.ID == w.ID })
	before := r.job.Target
	f.srv.mu.Lock()
	var c *conn
	for c = range f.srv.conns {
	}
	f.srv.mu.Unlock()
	c.mu.Lock()
	c.vd.shares, c.vd.done, c.vd.since = 1000, 16_000, time.Now().Add(-time.Minute) // sonraki uçta zorluk artacak
	c.mu.Unlock()

	// Duraklama ve aynı işin yeniden verilmesi: hedef aynı kalır, sayılmış pay yeniden sayılmaz.
	nonce := r.good(0)
	if code := r.submit(r.job.ID, nonce); code != "" {
		t.Fatal(code)
	}
	f.node.set(nil)
	r.until("duraklama", func() bool { return r.paused })
	if code := r.submit(r.job.ID, r.good(nonce&(1<<nonceBits-1)+1)); code != errStale {
		t.Fatalf("duraklamada pay: %q", code)
	}
	f.node.set(&w)
	r.until("devam", func() bool { return !r.paused })
	if r.job.ID != w.ID || r.job.Target != before {
		t.Fatalf("aynı işin hedefi değişti: %+v", r.job)
	}
	if code := r.submit(r.job.ID, nonce); code != errDuplicate {
		t.Fatalf("duraklamadan sonra yineleme: %q", code)
	}
	f.wantShares(t, 7, 1, big.NewInt(16))
	// Aynı uçta yenilenen işin başlığı önceden kurulabilir: pay sayısı onun hedefini değiştirmez.
	same := testWork(t, 6, hardBits, 2, 1030)
	f.node.set(&same)
	r.until("yenilenen iş", func() bool { return r.job.ID == same.ID })
	if r.job.Target != before {
		t.Fatalf("aynı uçta hedef değişti: %s", r.job.Target)
	}
	next := testWork(t, 7, hardBits, 3, 1060)
	f.node.set(&next)
	r.until("yeni uç", func() bool { return r.job.ID == next.ID })
	if got := targetWork(r.target()).Int64(); got != 64 {
		t.Fatalf("yeni ucun zorluğu %d, beklenen 64", got)
	}
	// İşlenmiş eski sıra yeni işin üstüne yazmaz.
	c.issue(&work{seq: 1})
	if m := r.call(request{Method: methodPing}); m == nil || !m.OK || r.paused {
		t.Fatal("eski iş yenisinin üstüne yazıldı")
	}
}

// TestHintDoesNotPriceKnownTip hashrate ipucunun girişteki ucun hiçbir işini etkilemediğini sınar: kazıcı
// o ucun işlerini girmeden kazıp ipucunu bulduğu nonce'un değerine göre seçebilir. Duraklamada girende
// sonra gelen ilk uç da böyledir: onu düğümünden daha önce öğrenmiş olabilir.
func TestHintDoesNotPriceKnownTip(t *testing.T) {
	w := testWork(t, 5, hardBits, 1, 1000)
	f := newPool(t, &w)
	greedy := loginRequest(t, 7)
	greedy.Hashrate = 1000 // 10.000 denemelik pay ister
	enter := func() *rig {
		r := f.dial(t)
		if m := r.call(greedy); m == nil || !m.OK {
			t.Fatalf("giriş yanıtı %+v", m)
		}
		r.until("iş", func() bool { return r.job != nil || r.paused })
		return r
	}
	// step yeni işi dağıtır ve bağlantıların pay zorluğunu denetler.
	step := func(what string, w workapi.Work, want map[*rig]int64) {
		t.Helper()
		f.node.set(&w)
		for r, work := range want {
			r.until(what, func() bool { return r.job != nil && r.job.ID == w.ID })
			got := targetWork(r.target()).Int64()
			if got < work*9/10 || got > work*11/10 {
				t.Fatalf("%s: zorluk %d, beklenen %d", what, got, work)
			}
		}
	}
	r := enter()
	step("girişteki iş", w, map[*rig]int64{r: 16})
	step("aynı uçta yenilenen iş", testWork(t, 5, hardBits, 1, 1030), map[*rig]int64{r: 16})
	f.node.set(nil)
	r.until("duraklama", func() bool { return r.paused })
	late := enter()
	if !late.paused {
		t.Fatal("duraklamada iş verildi")
	}
	step("duraklamadan sonraki uç", testWork(t, 6, hardBits, 2, 1060), map[*rig]int64{r: 10_000, late: 16})
	step("o uçta yenilenen iş", testWork(t, 6, hardBits, 2, 1090), map[*rig]int64{r: 10_000, late: 16})
	step("sonraki uç", testWork(t, 7, hardBits, 3, 1120), map[*rig]int64{late: 10_000})
}

// TestBlockSubmission blok hedefini de karşılayan payın düğüme gönderildiğini ve yalnızca düğümün
// aldığı bloğun kaydedildiğini sınar.
func TestBlockSubmission(t *testing.T) {
	for name, tc := range map[string]struct {
		answers []int
		sent    int
		blocks  int
	}{
		"kabul":             {nil, 1, 1},
		"bayat":             {[]int{http.StatusConflict}, 1, 0},
		"ret":               {[]int{http.StatusUnprocessableEntity}, 1, 0},
		"geçici hata":       {[]int{http.StatusInternalServerError, http.StatusTooManyRequests}, 3, 1},
		"düğüm hiç almıyor": {[]int{500, 500, 500, 500, 500}, submitAttempts, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testWork(t, 5, core.RegtestParams.Bits, 1, 1000)
			f := newPool(t, &w)
			f.node.answers = tc.answers
			r := f.login(t, 7)
			block, err := core.TargetFromBits(core.RegtestParams.Bits)
			if err != nil {
				t.Fatal(err)
			}
			if r.target().Cmp(block) < 0 {
				t.Fatal("pay hedefi blok hedefinden zor")
			}
			nonce := r.solve(r.job, 0, new(big.Int), block)
			if code := r.submit(r.job.ID, nonce); code != "" {
				t.Fatalf("pay: %q", code) // blok alınmasa da pay sayılır
			}
			got := f.node.submitted()
			if len(got) != tc.sent || got[0].ID != w.ID || got[0].Nonce != formatNonce(nonce) {
				t.Fatalf("düğüme giden %+v, beklenen %d", got, tc.sent)
			}
			rep, err := f.srv.ledger.Report(5, 5)
			if err != nil || len(rep.Blocks) != tc.blocks || len(rep.Shares) != 1 {
				t.Fatalf("kayıt %+v (%v), beklenen %d blok", rep, err, tc.blocks)
			}
			if tc.blocks == 1 && (rep.Blocks[0].Address != testAddress(t, 7) || rep.Blocks[0].Reward != 50) {
				t.Fatalf("blok kaydı %+v", rep.Blocks[0])
			}
		})
	}
}

// TestInvalidShareFlood geçersiz pay gönderen bağlantının kapatıldığını ve IP'sinin bir süre
// alınmadığını sınar.
func TestInvalidShareFlood(t *testing.T) {
	w := testWork(t, 5, hardBits, 1, 1000)
	f := newPool(t, &w)
	r := f.login(t, 7)
	var next uint64
	for i := 1; i <= maxInvalid; i++ {
		nonce := r.bad(next)
		next = nonce&(1<<nonceBits-1) + 1
		if code := r.submit(r.job.ID, nonce); code != errLowHash && !(i == maxInvalid && code == "kapandı") {
			t.Fatalf("%d. geçersiz pay: %q", i, code)
		}
	}
	if code := r.submit(r.job.ID, r.good(0)); code != "kapandı" {
		t.Fatalf("geçersiz pay selinden sonra bağlantı açık: %q", code)
	}
	if m := f.dial(t).call(loginRequest(t, 7)); m != nil {
		t.Fatalf("yasaklı IP alındı: %+v", m)
	}
	f.wantShares(t, 7, 0, nil)
	f.srv.sweepOnce(time.Now().Add(banPeriod))
	f.login(t, 7)
	f.srv.mu.Lock()
	defer f.srv.mu.Unlock()
	for _, w := range f.srv.works {
		if len(w.seen) != 0 {
			t.Fatalf("geçersiz %d nonce bellekte kaldı", len(w.seen))
		}
	}
}

func TestLoginRejects(t *testing.T) {
	w := testWork(t, 5, hardBits, 1, 1000)
	f := newPool(t, &w)
	for name, tc := range map[string]struct {
		change func(q *request)
		want   string
	}{
		"sürüm":         {func(q *request) { q.Version = 2 }, errBadVersion},
		"ağ":            {func(q *request) { q.Network = "testnet" }, errWrongNetwork},
		"adres yok":     {func(q *request) { q.Address = "" }, errBadAddress},
		"hesap kimliği": {func(q *request) { q.Address = "01" + strings.Repeat("ab", 32) }, errBadAddress},
		"testnet":       {func(q *request) { q.Address = strings.Replace(q.Address, "rkuant", "tkuant", 1) }, errBadAddress},
		"işçi":          {func(q *request) { q.Worker = "a\nb" }, errBadRequest},
		"uzun ajan":     {func(q *request) { q.Agent = strings.Repeat("a", maxAgentName+1) }, errBadRequest},
		"yöntem":        {func(q *request) { q.Method = "yok" }, errBadRequest},
		"giriş yok":     {func(q *request) { q.Method, q.Job = methodSubmit, w.ID }, errNotLoggedIn},
	} {
		q := loginRequest(t, 7)
		tc.change(&q)
		r := f.dial(t)
		if m := r.call(q); m == nil || m.OK || m.Error != tc.want {
			t.Errorf("%s: %+v, beklenen %s", name, m, tc.want)
		} else if m := r.read(); m != nil {
			t.Errorf("%s: bağlantı açık kaldı: %+v", name, m)
		}
	}
	upper := loginRequest(t, 7)
	upper.Address = strings.ToUpper(upper.Address)
	r := f.dial(t)
	if m := r.call(upper); m == nil || !m.OK {
		t.Fatalf("büyük harfli adres: %+v", m)
	}
	if m := r.call(loginRequest(t, 8)); m == nil || m.Error != errLoggedIn {
		t.Fatalf("ikinci giriş: %+v", m)
	}
	for name, line := range map[string]string{
		"JSON değil":   "merhaba\n",
		"kimliksiz":    `{"method":"ping"}` + "\n",
		"yanlış tür":   `{"id":"1","method":"ping"}` + "\n",
		"dev satır":    `{"id":1,"method":"` + strings.Repeat("a", 1<<20),
		"boş satırlar": "\n\n\n",
	} {
		r := f.dial(t)
		r.raw(line)
		for m := r.read(); m != nil; m = r.read() {
			if m.OK || m.Method != "" {
				t.Errorf("%s: %+v", name, m)
			}
		}
	}
	eventually(t, "kapanan bağlantıların bırakılması", func() bool { return f.srv.Status().Connections == 0 })
	f.srv.mu.Lock()
	defer f.srv.mu.Unlock()
	f.srv.forgetPeers(time.Now().Add(time.Hour))
	if len(f.srv.peers) != 0 || len(f.srv.prefixes) != 0 {
		t.Fatalf("bırakılmayan kayıt: %v %v", f.srv.peers, f.srv.prefixes)
	}
}

type fakeAddrConn struct {
	net.Conn
	addr string
}

func (c fakeAddrConn) RemoteAddr() net.Addr {
	a, _ := net.ResolveTCPAddr("tcp", c.addr)
	return a
}
func (c fakeAddrConn) Close() error { return nil }

func TestConnectionLimits(t *testing.T) {
	s := NewServer(Config{Params: core.RegtestParams})
	admit := func(format string, a ...any) *conn { return s.admit(fakeAddrConn{addr: fmt.Sprintf(format, a...)}) }
	for i := 0; i < maxConnsPerIP; i++ {
		// Aynı /64'ün adresleri tek istemcidir.
		if admit("[2001:db8::%x]:1", i+1) == nil {
			t.Fatalf("%d. bağlantı alınmadı", i)
		}
	}
	if admit("[2001:db8::ffff]:1") != nil {
		t.Fatal("IP başına sınır aşıldı")
	}
	busy := map[*conn]bool{}
	for i := 0; len(s.conns) < maxConns; i++ {
		c := admit("10.0.0.%d:1", i%250)
		if c == nil {
			t.Fatalf("%d. bağlantı alınmadı", i)
		}
		if i%2 == 0 { // iş yapan kazıcı
			c.total.SetInt64(1 << 40)
			busy[c] = true
		}
	}
	// En kalabalık grup yeni bağlantı kazanamaz; başka ağdan gelen, o grubun iş yapmayanının yerini alır.
	if admit("10.0.0.251:1") != nil || len(s.conns) != maxConns {
		t.Fatal("toplam sınır aşıldı")
	}
	for i := 0; i < 50; i++ {
		if admit("192.0.%d.1:1", i) == nil {
			t.Fatalf("dolu havuz %d. yeni ağı dışarıda bıraktı", i)
		}
	}
	if len(s.conns) != maxConns {
		t.Fatalf("%d bağlantı, sınır %d", len(s.conns), maxConns)
	}
	for c := range busy {
		if _, ok := s.conns[c]; !ok {
			t.Fatal("iş yapan kazıcı iş yapmayandan önce çıkarıldı")
		}
	}
	for k, p := range s.peers {
		n := 0
		for c := range s.conns {
			if c.key == k {
				n++
			}
		}
		if n != p.conns {
			t.Fatalf("%s: sayaç %d, bağlantı %d", k, p.conns, n)
		}
	}
	// Çıkarılan bağlantı kapanırken bir kez daha bırakılır: sayaç iki kez düşmez, önek verilmez.
	c := admit("192.0.99.1:1")
	s.release(c)
	s.release(c)
	if s.peers["192.0.99.1"].conns != 0 || s.assignPrefix(c) {
		t.Fatal("bırakılan bağlantı")
	}
}

// TestConnectionRate bir IP'nin bağlantı açıp kapatma hızının sınırlı olduğunu sınar.
func TestConnectionRate(t *testing.T) {
	s := NewServer(Config{Params: core.RegtestParams})
	n := 0
	for ; n < 10*connBurst; n++ {
		c := s.admit(fakeAddrConn{addr: "192.0.2.1:1"})
		if c == nil {
			break
		}
		s.release(c)
	}
	if n < connBurst || n > 2*connBurst {
		t.Fatalf("art arda %d bağlantı alındı", n)
	}
	if s.admit(fakeAddrConn{addr: "192.0.2.2:1"}) == nil {
		t.Fatal("başka IP etkilendi")
	}
	s.forgetPeers(time.Now())
	if s.admit(fakeAddrConn{addr: "192.0.2.1:1"}) != nil {
		t.Fatal("temizlik harcanmış hakkı geri verdi")
	}
	s.peers["192.0.2.1"].last = time.Now().Add(-time.Minute)
	if s.admit(fakeAddrConn{addr: "192.0.2.1:1"}) == nil {
		t.Fatal("hak zamanla dolmadı")
	}
}

// TestPrefixAssignment nonce önekinin hashrate ipucundan sonra, girişte ve rastgele verildiğini, süren bir
// işte kullanılmış önekin yeniden verilmediğini sınar. Öneki girişten önce bilen ya da aynı öneki yeniden
// alan kazıcı önce kazar, sonra bulduğu nonce'un tam değerinde hedef seçer: yapmadığı iş yazılır.
func TestPrefixAssignment(t *testing.T) {
	w := testWork(t, 5, hardBits, 1, 1000)
	f := newPool(t, &w)
	draws := []uint16{7, 7, 8, 7, 8, 9, 7}
	f.srv.mu.Lock()
	f.srv.randPrefix = func() uint16 {
		if len(draws) == 0 {
			return 7
		}
		p := draws[0]
		draws = draws[1:]
		return p
	}
	f.srv.mu.Unlock()
	silent := f.dial(t) // giriş yapmayan bağlantı
	eventually(t, "bağlantı", func() bool { return f.srv.Status().Connections == 1 })
	f.srv.mu.Lock()
	n := len(f.srv.prefixes)
	f.srv.mu.Unlock()
	if n != 0 {
		t.Fatal("girişten önce önek ayrıldı")
	}
	silent.c.Close()

	first := f.login(t, 7)
	if first.prefix != 7 {
		t.Fatalf("önek %d", first.prefix)
	}
	if r := f.login(t, 7); r.prefix != 8 { // 7 kullanımda
		t.Fatalf("önek %d, beklenen 8", r.prefix)
	}
	first.c.Close()
	eventually(t, "bırakma", func() bool { return f.srv.Status().Connections == 1 })
	if r := f.login(t, 7); r.prefix != 9 { // 7 bırakıldı ama iş sürüyor
		t.Fatalf("önek %d, beklenen 9", r.prefix)
	}
	if m := f.dial(t).call(loginRequest(t, 7)); m == nil || m.Error != errBusy {
		t.Fatalf("süren işte kullanılmış önek: %+v", m)
	}

	// Duraklama ve aynı işin yeniden verilmesi kaydı silmez.
	f.node.set(nil)
	eventually(t, "duraklama", func() bool { return f.srv.current().block == nil })
	if m := f.dial(t).call(loginRequest(t, 7)); m == nil || m.Error != errBusy {
		t.Fatalf("duraklamada kullanılmış önek: %+v", m)
	}
	f.node.set(&w)
	eventually(t, "devam", func() bool { return f.srv.current().block != nil })
	if m := f.dial(t).call(loginRequest(t, 7)); m == nil || m.Error != errBusy {
		t.Fatalf("devam edince kullanılmış önek: %+v", m)
	}
	// Uç değişince eski işler biter, önek yeniden kullanılabilir.
	next := testWork(t, 6, hardBits, 2, 1060)
	f.node.set(&next)
	eventually(t, "yeni uç", func() bool { return f.srv.current().id == next.ID })
	if r := f.login(t, 7); r.prefix != 7 {
		t.Fatalf("önek %d, beklenen 7", r.prefix)
	}

	seen := map[uint16]bool{}
	for i := 0; i < 64; i++ {
		seen[randomPrefix()] = true
	}
	if len(seen) < 60 {
		t.Fatalf("64 denemede %d ayrı önek", len(seen))
	}
}

func TestSweepIdle(t *testing.T) {
	w := testWork(t, 5, hardBits, 1, 1000)
	f := newPool(t, &w)
	r := f.login(t, 7)
	f.srv.sweepOnce(time.Now().Add(noShareTimeout - time.Minute))
	if m := r.call(request{Method: methodPing}); m == nil || !m.OK {
		t.Fatal("süre dolmadan bağlantı kapatıldı")
	}
	f.srv.sweepOnce(time.Now().Add(noShareTimeout + time.Minute))
	for r.read() != nil {
	}
}

func TestStatusPages(t *testing.T) {
	w := testWork(t, 5, hardBits, 1, 1000)
	f := newPool(t, &w)
	r := f.login(t, 7)
	if code := r.submit(r.job.ID, r.good(0)); code != "" {
		t.Fatal(code)
	}
	h := f.srv.StatusHandler()
	get := func(method, host, path string) (int, string) {
		q := httptest.NewRequest(method, path, nil)
		q.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, q)
		return rec.Code, rec.Body.String()
	}
	code, body := get("GET", "127.0.0.1:3380", "/status")
	var st Status
	if code != http.StatusOK || json.Unmarshal([]byte(body), &st) != nil || !st.Mining || !st.NodeOK || st.Height != 5 ||
		len(st.Workers) != 1 || st.Workers[0].Valid != 1 || st.Workers[0].Address != testAddress(t, 7) || st.Workers[0].Hashrate <= 0 {
		t.Fatalf("durum %d %s", code, body)
	}
	code, body = get("GET", "localhost:3380", "/report")
	var rep Report
	if code != http.StatusOK || json.Unmarshal([]byte(body), &rep) != nil || rep.From != 0 || rep.To != 5 ||
		len(rep.Shares) != 1 || rep.Shares[0].Percent != 100 {
		t.Fatalf("rapor %d %s", code, body)
	}
	for _, tc := range []struct {
		method, host, path string
		want               int
	}{
		{"GET", "kotu.example", "/report", http.StatusForbidden},
		{"POST", "127.0.0.1", "/report", http.StatusMethodNotAllowed},
		{"GET", "127.0.0.1", "/yok", http.StatusNotFound},
		{"GET", "127.0.0.1", "/report?from=-1", http.StatusBadRequest},
		{"GET", "127.0.0.1", "/report?from=x", http.StatusBadRequest},
		{"GET", "127.0.0.1", "/report?from=5&to=4", http.StatusBadRequest},
		{"GET", "127.0.0.1", "/report?from=0&to=9223372036854775807", http.StatusBadRequest},
	} {
		if code, body := get(tc.method, tc.host, tc.path); code != tc.want {
			t.Errorf("%+v: %d %s", tc, code, body)
		}
	}
}
