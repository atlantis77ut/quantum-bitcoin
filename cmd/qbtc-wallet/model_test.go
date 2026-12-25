package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"

	"quantum-bitcoin/core"
	"quantum-bitcoin/wallet"
)

// modelIntent rastgele senaryodaki bir ödeme isteğidir: her isteğin alıcısı ayrıdır, böylece alıcının
// bakiyesi o isteğin kaç kez ödendiğini gösterir.
type modelIntent struct {
	to     string
	amount string
	units  int64
	id     string // boşsa istek kimliksiz gönderilir
}

// modelTx cüzdanın imzaladığı bir işlemdir.
type modelTx struct {
	intent int
	expiry int64
}

// Cüzdanın güvencesi rastgele senaryolarla: dürüst ama biri zincirin gerisinde kalan iki düğüm,
// rastgele sırayla verilen komutlar (aynı isteğin yinelenmesi, sonucu sorma, kaydı kapatma), araya
// giren bloklar, onaylanmadan süresi dolan işlemler ve düğümler arasında geç iletilen işlemler.
// İnsanın açık adımı (-repeat-of, "yinele", uzlaştırma, review) hiç atılmaz. Her adımdan sonra:
//   - hiçbir istek birden çok kez ödenmemiştir;
//   - hiçbir istek için aynı anda zincire girebilecek iki işlem imzalanmamıştır.
//
// Sonunda cüzdanın geçmişi zincirle uyumludur ve ödenmemiş her istek bir kez ödenebilir.
func TestNoDoublePaymentModel(t *testing.T) {
	seeds, steps := 3, 120
	if testing.Short() {
		seeds, steps = 1, 60
	}
	codes := map[string]int{}
	for seed := 1; seed <= seeds; seed++ {
		t.Run(fmt.Sprintf("tohum-%d", seed), func(t *testing.T) { runModel(t, uint64(seed), steps, codes) })
	}
	if t.Failed() || testing.Short() {
		return
	}
	// Senaryolar güvencenin dayandığı yolların hepsinden geçmiş olmalı; geçmediyse sınama bir şey
	// kanıtlamıyordur (ör. komutların iletileri ya da çıkış kodları değişmiştir).
	for _, path := range []string{
		"send:0", "send:1", "send:3", "send:4", "send:7", "pending:0", "pending:1", "pending:3", "pending:4", "pending:5",
		"yeniden imza", "gerideki düğümle imza",
	} {
		if codes[path] == 0 {
			t.Errorf("senaryolar %q yolundan hiç geçmedi: %v", path, codes)
		}
	}
	t.Logf("komut:çıkış kodu sayıları %v", codes)
}

// runModel bir tohumun senaryosunu yürütür; komutların çıkış kodlarını codes'a sayar.
func runModel(t *testing.T, seed uint64, steps int, codes map[string]int) {
	rng := rand.New(rand.NewPCG(seed, 0x6b75616e74))
	chain, lag := newNode(t), newNode(t)
	nodes, names := []*node{chain, lag}, []string{"uçtaki", "gerideki"}
	w := newPurse(t)
	miner := newAddress(t)
	chain.fund(w.address)
	lag.follow(chain, 1, chain.tip())
	pendingPath := wallet.PendingPath(w.path)

	intents := make([]modelIntent, 6)
	for i := range intents {
		intents[i] = modelIntent{to: newAddress(t), amount: strconv.Itoa(i + 1), units: int64(i+1) * core.Coin}
		if i%2 == 0 {
			intents[i].id = fmt.Sprintf("istek-%d", i)
		}
	}
	signed := map[string]modelTx{}
	attempts := make([]int, len(intents))
	var trace []string
	note := func(format string, args ...any) { trace = append(trace, fmt.Sprintf(format, args...)) }
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("tohum %d: %s\nson adımlar:\n%s", seed, fmt.Sprintf(format, args...), strings.Join(trace[max(0, len(trace)-30):], "\n"))
	}
	// record send'in imzaladığı işlemi bekleyen işlem kaydından okur.
	record := func(intent int) {
		t.Helper()
		data, err := os.ReadFile(pendingPath)
		if err != nil {
			fail("imzalanan işlemin kaydı okunamadı: %v", err)
		}
		var rec struct {
			TxID        string `json:"txid"`
			Transaction struct {
				ExpiryHeight int64 `json:"expiry_height"`
			} `json:"transaction"`
		}
		if err := json.Unmarshal(data, &rec); err != nil || !core.IsHashHex(rec.TxID) || rec.Transaction.ExpiryHeight <= 0 {
			fail("imzalanan işlemin kaydı çözülemedi: %v", err)
		}
		if _, known := signed[rec.TxID]; known {
			fail("send yeni işlem imzaladığını söyledi, kayıttaki işlem (%s) eski", rec.TxID)
		}
		signed[rec.TxID] = modelTx{intent, rec.Transaction.ExpiryHeight}
		if attempts[intent]++; attempts[intent] > 1 {
			codes["yeniden imza"]++
		}
	}
	confirmed := func(id string) bool {
		t.Helper()
		_, _, _, err := chain.bc.TxByID(id)
		if err != nil && !errors.Is(err, core.ErrUnknownTx) {
			fail("işlem sorgusu: %v", err)
		}
		return err == nil
	}
	// check güvenceyi denetler; her isteğin kaç kez ödendiğini döndürür.
	check := func() []int {
		t.Helper()
		tip := chain.tip()
		paid, live := make([]int, len(intents)), make([]int, len(intents))
		for id, tx := range signed {
			in := confirmed(id)
			if in {
				paid[tx.intent]++
			}
			// Zincire girmiş ya da hâlâ girebilecek işlem (son kullanma yüksekliği uçtan büyük).
			if in || tip < tx.expiry {
				live[tx.intent]++
			}
		}
		for i, in := range intents {
			if got := chain.balance(in.to); paid[i] > 1 || got != int64(paid[i])*in.units {
				fail("%d. istek %d kez ödendi (alıcının bakiyesi %d)", i, paid[i], got)
			}
			if live[i] > 1 {
				fail("%d. istek için aynı anda zincire girebilecek %d işlem imzalandı", i, live[i])
			}
		}
		return paid
	}
	// run komutu çalıştırır ve çıkış kodunun izin verilenlerden biri olduğunu denetler.
	run := func(what string, r result, allowed ...int) result {
		t.Helper()
		note("%s → %d", what, r.code)
		codes[fmt.Sprintf("%s:%d", strings.Fields(what)[0], r.code)]++
		for _, code := range allowed {
			if r.code == code {
				return r
			}
		}
		fail("%s: beklenmeyen çıkış kodu\n%v", what, r)
		return r
	}
	send := func(nd *node, name string, i int, lifetime string) result {
		t.Helper()
		in := intents[i]
		extra := []string{"-lifetime", lifetime}
		if in.id != "" {
			extra = append(extra, "-id", in.id)
		}
		r := run(fmt.Sprintf("send (%d. istek, %s düğüm, %s blok)", i, name, lifetime), w.send(nd, in.to, in.amount, extra...),
			exitOK, exitError, exitOpen, exitConfirmed, exitUnsure, exitConflict)
		if signs := strings.Contains(r.out, "İşlem imzalandı"); signs != (r.code == exitOK || r.code == exitUnsure) {
			fail("send'in çıkış kodu ile imza bildirimi tutmuyor\n%v", r)
		}
		if r.code == exitOK || r.code == exitUnsure {
			record(i)
			if nd == lag {
				codes["gerideki düğümle imza"]++
			}
		}
		return r
	}

	// expiryGap 120 blok geçerli bir işlemin süresinin dolmuş sayılması için geçmesi gereken blok sayısıdır.
	const expiryGap = 120 + wallet.ExpiryDepth + 1
	gaps := 0
	for step := 0; step < steps; step++ {
		x := rng.IntN(len(nodes))
		nd, name := nodes[x], names[x]
		switch r := rng.IntN(100); {
		case r < 30:
			send(nd, name, rng.IntN(len(intents)), "120")
		case r < 38:
			run("pending ("+name+" düğüm)", w.pending(nd), exitOK, exitError, exitOpen, exitConfirmed, exitExpired)
		case r < 58:
			run("pending -close ("+name+" düğüm)", w.pending(nd, "-close"), exitOK, exitError, exitOpen, exitConfirmed, exitExpired)
		case r < 70:
			count := 1 + rng.IntN(2)
			note("uçtaki düğüm havuzundaki işlemlerle %d blok kazdı", count)
			chain.mine(count, miner)
		case r < 76:
			count := 1 + rng.IntN(3)
			note("uçtaki düğüm işlem almayan %d blok kazdı", count)
			chain.idle(count, miner)
		case r < 82:
			// Uzun ara: açık işlemin süresi dolar. Zincirin zamanı gerçek saatin çok önüne geçmesin diye sınırlı.
			if gaps < 4 {
				gaps++
				note("uçtaki düğüm işlem almayan %d blok kazdı", expiryGap)
				chain.idle(expiryGap, miner)
			}
		case r < 92:
			if from, to := lag.tip(), chain.tip(); from < to {
				upTo := from + 1 + rng.Int64N(to-from)
				note("gerideki düğüm %d yüksekliğine ilerledi (uç %d)", upTo, to)
				lag.follow(chain, from+1, upTo)
			}
		default:
			note("düğümler havuzlarındaki işlemleri birbirine iletti")
			lag.relay(chain)
			chain.relay(lag)
		}
		check()
	}

	// Kapanış: düğümler eşitlenir, açık kayıt sonuçlanır ve kapatılır.
	lag.follow(chain, lag.tip()+1, chain.tip())
	lag.relay(chain)
	run("pending (kapanış)", w.pending(chain), exitOK, exitOpen, exitConfirmed, exitExpired)
	chain.mine(1, miner)
	if r := run("pending -close (kapanış)", w.pending(chain, "-close"), exitOK, exitOpen, exitConfirmed, exitExpired); r.code == exitOpen {
		chain.idle(expiryGap, miner)
		run("pending -close (süre dolumundan sonra)", w.pending(chain, "-close"), exitConfirmed, exitExpired)
	}
	lag.follow(chain, lag.tip()+1, chain.tip())
	paid := check()
	if fileExists(t, pendingPath) || chain.pooled() != 0 {
		fail("kapanışta kayıt duruyor ya da havuzda %d işlem var", chain.pooled())
	}
	// Cüzdanın geçmişi iki düğümün zinciriyle de uyumludur: uzlaştırılacak bir şey yoktur.
	for i, nd := range nodes {
		if r := w.reconcile(nd, ""); r.code != exitOK || !strings.Contains(r.out, "değiştirilecek bir şey yok") {
			fail("kapanışta cüzdanın geçmişi %s düğümün zinciriyle uyumlu değil\n%v", names[i], r)
		}
	}
	// Ödenmemiş her istek ödenebilir; ödenmiş olanlar yeniden imzalanmaz. Sonunda her istek bir kez ödenmiştir.
	early := 0
	for i := range intents {
		early += paid[i]
		r := send(chain, names[0], i, "120")
		switch {
		case paid[i] == 0 && r.code == exitOK:
			chain.mine(1, miner)
			run("pending -close (son ödeme)", w.pending(chain, "-close"), exitConfirmed)
		case paid[i] == 1 && (r.code == exitConfirmed || r.code == exitConflict):
		default:
			fail("%d. istek (şimdiye dek %d kez ödendi): beklenmeyen sonuç\n%v", i, paid[i], r)
		}
	}
	for i, count := range check() {
		if count != 1 {
			fail("%d. istek sonunda %d kez ödenmiş", i, count)
		}
	}
	if early == 0 {
		fail("senaryo boyunca hiçbir istek ödenmedi: senaryo güvenceyi sınamadı")
	}
	t.Logf("tohum %d: %d imzalı işlem, senaryo boyunca %d istek ödendi, zincir %d blok", seed, len(signed), early, chain.tip())
}
