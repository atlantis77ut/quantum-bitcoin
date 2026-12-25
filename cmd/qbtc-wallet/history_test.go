package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"quantum-bitcoin/core"
	"quantum-bitcoin/wallet"
)

// purse sınamanın cüzdanıdır: dosyası, parola dosyası, adresi ve yedek kodu.
type purse struct {
	t                         *testing.T
	path, pass, address, code string
}

func newPurse(t *testing.T) *purse {
	t.Helper()
	pass := passFile(t, testPassword)
	path, address, code := newWallet(t, pass)
	return &purse{t, path, pass, address, code}
}

// copy cüzdanı yedek kodundan başka bir dosyaya geri getirir: aynı hesap; bekleyen işlem kaydı ve
// geçmiş ilk dosyanın yanında kalır.
func (w *purse) copy() *purse {
	w.t.Helper()
	path := filepath.Join(w.t.TempDir(), "kopya.json")
	cli(w.t, w.code+"\n", "restore", "-wallet", path, "-password-file", w.pass).want(w.t, exitOK, "Cüzdan geri getirildi", "qbtc-wallet pending -reconcile -wallet "+path)
	return &purse{w.t, path, w.pass, w.address, w.code}
}

// send ödemeyi betik gibi (-yes) ister.
func (w *purse) send(n *node, to, amount string, extra ...string) result {
	w.t.Helper()
	args := []string{"send", "-wallet", w.path, "-node", n.url(), "-password-file", w.pass, "-to", to, "-amount", amount, "-yes"}
	return cli(w.t, "", append(args, extra...)...)
}

// ask ödemeyi etkileşimli ister: özetin ardından sorulan soruya reply'ın döndürdüğü yazılır. reply
// soru sorulduğu anda çalışır; komut o sırada yanıt bekliyordur.
func (w *purse) ask(n *node, reply func() string, to, amount string, extra ...string) result {
	w.t.Helper()
	args := []string{"send", "-wallet", w.path, "-node", n.url(), "-password-file", w.pass, "-to", to, "-amount", amount}
	return cliReply(w.t, func(string) string { return reply() }, append(args, extra...)...)
}

func (w *purse) pending(n *node, extra ...string) result {
	w.t.Helper()
	return cli(w.t, "", append([]string{"pending", "-wallet", w.path, "-node", n.url()}, extra...)...)
}

func (w *purse) info(n *node) result {
	w.t.Helper()
	return cli(w.t, "", "info", "-wallet", w.path, "-node", n.url())
}

// reconcile uzlaştırmayı çalıştırır; onay sorusuna answer yazılır.
func (w *purse) reconcile(n *node, answer string, extra ...string) result {
	w.t.Helper()
	return cli(w.t, answer, append([]string{"pending", "-reconcile", "-wallet", w.path, "-node", n.url()}, extra...)...)
}

// pay ödemeyi gönderir, bir blokta onaylatır ve kaydını kapatır; işlemin kimliğini döndürür.
func (w *purse) pay(n *node, to, amount, miner string, extra ...string) string {
	w.t.Helper()
	id := txidOf(w.t, w.send(n, to, amount, extra...).want(w.t, exitOK, "Düğüm işlemi havuza aldı"))
	n.mine(1, miner)
	w.pending(n, "-close").want(w.t, exitConfirmed, "Durum: ONAYLANDI.")
	return id
}

// records cüzdanın kayıt dosyalarının (bekleyen işlem kaydı, geçmiş) içeriğidir; olmayan dosya nil'dir.
func (w *purse) records() [2][]byte {
	w.t.Helper()
	var out [2][]byte
	for i, path := range []string{wallet.PendingPath(w.path), wallet.HistoryPath(w.path)} {
		data, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			w.t.Fatal(err)
		}
		out[i] = data
	}
	return out
}

// same kayıt dosyalarının before'daki içeriği taşıdığını denetler.
func (w *purse) same(before [2][]byte) bool {
	w.t.Helper()
	now := w.records()
	return bytes.Equal(now[0], before[0]) && bytes.Equal(now[1], before[1])
}

var signedID = regexp.MustCompile(`İşlem imzalandı\. Kimlik: ([0-9a-f]{64})\n`)

// txidOf send çıktısından imzalanan işlemin kimliğini okur.
func txidOf(t *testing.T, r result) string {
	t.Helper()
	m := signedID.FindStringSubmatch(r.out)
	if m == nil {
		t.Fatalf("çıktıda imzalanan işlemin kimliği yok:\n%v", r)
	}
	return m[1]
}

// unsigned komutun işlem imzalamadığını denetler.
func (r result) unsigned(t *testing.T) result {
	t.Helper()
	return r.lacks(t, "İşlem imzalandı")
}

// lacks komutun çıktısında (standart çıktı ve hata) parts'tan hiçbirinin geçmediğini denetler.
func (r result) lacks(t *testing.T, parts ...string) result {
	t.Helper()
	for _, part := range parts {
		if strings.Contains(r.out+r.err, part) {
			t.Fatalf("çıktıda %q olmamalıydı:\n%v", part, r)
		}
	}
	return r
}

// tip düğümün zincirinin uç yüksekliğidir.
func (n *node) tip() int64 {
	n.t.Helper()
	b, err := n.bc.GetLatestBlock()
	if err != nil {
		n.t.Fatal(err)
	}
	return b.Index
}

// follow src düğümünün ana zincirindeki from–to yüksekliklerindeki blokları n düğümüne verir (ağdan
// gelen blok gibi, tam doğrulamayla).
func (n *node) follow(src *node, from, to int64) {
	n.t.Helper()
	for height := from; height <= to; height++ {
		b, _, err := src.bc.MainBlockByHeight(height)
		if err != nil {
			n.t.Fatal(err)
		}
		if err := n.bc.AcceptBlock(b); err != nil {
			n.t.Fatalf("%d. blok kabul edilmedi: %v", height, err)
		}
	}
}

// idle havuzdaki işlemleri almayan count blok kazar.
func (n *node) idle(count int, miner string) {
	n.t.Helper()
	id := accountOf(n.t, miner)
	for i := 0; i < count; i++ {
		if _, err := n.bc.AddBlock(nil, id); err != nil {
			n.t.Fatal(err)
		}
	}
}

// relay n düğümünün havuzundaki işlemleri dst düğümünün havuzuna iletir; dst'nin almadıkları (zaten
// bildiği, süresi dolmuş, nonce'u uymayan) atlanır.
func (n *node) relay(dst *node) {
	n.t.Helper()
	txs, err := n.mp.Select(core.MaxTxPerBlock)
	if err != nil {
		n.t.Fatal(err)
	}
	for _, tx := range txs {
		dst.mp.Add(tx)
	}
}

// Kaydı kapatılmış bir ödemenin aynısı (aynı alıcı, aynı tutar) yeniden istenirse cüzdan onu
// kendiliğinden imzalamaz. Betikte (-yes) komut 7 ile biter ve yinelemek için o ödemenin işlem
// kimliği -repeat-of ile verilir; etkileşimli kullanımda "yinele" yazılır.
func TestSendRepeat(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, other, miner := newAddress(t), newAddress(t), newAddress(t)
	n.fund(w.address)
	idle := func() {
		t.Helper()
		if n.pooled() != 0 || fileExists(t, wallet.PendingPath(w.path)) {
			t.Fatalf("reddedilen istekten sonra havuzda %d işlem ya da bekleyen işlem kaydı var", n.pooled())
		}
	}

	first := w.pay(n, to, "7", miner)
	// Betik aynı komutu kaç kez verirse versin ikinci ödeme imzalanmaz; özet de gösterilmez.
	for i := 0; i < 2; i++ {
		r := w.send(n, to, "7").want(t, exitConflict, "DİKKAT: bu alıcıya bu tutarda bir ödeme daha önce yapıldı", first,
			"ONAYLANDI (5 yüksekliğindeki blokta)", "Yeni işlem imzalanmadı. Aynı ödemeyi bilerek yinelemek için komuta şunu ekleyin: -repeat-of "+first).unsigned(t)
		if strings.Contains(r.out+r.err, "Gönderim özeti") {
			t.Fatalf("reddedilen yinelemede özet gösterildi:\n%v", r)
		}
	}
	// Adresin büyük harfli, tutarın başka yazımı aynı ödemedir.
	w.send(n, strings.ToUpper(to), "7.0").want(t, exitConflict, "-repeat-of "+first).unsigned(t)
	// -repeat-of yanlışsa: yazımı bozuk kimlik kullanım hatasıdır; bu alıcıya bu tutarda yapılmış son
	// ödemeyi göstermeyen kimlik ve yinelenecek ödemesi olmayan istek reddedilir.
	w.send(n, to, "7", "-repeat-of", "abc").want(t, exitUsage, "-repeat-of bir işlem kimliği olmalı")
	w.send(n, to, "7", "-repeat-of", strings.ToUpper(first)).want(t, exitUsage, "-repeat-of bir işlem kimliği olmalı")
	w.send(n, to, "7", "-repeat-of", strings.Repeat("ab", 32)).want(t, exitConflict, "bu alıcıya bu tutarda yapılmış son ödeme değil", first).unsigned(t)
	w.send(n, to, "8", "-repeat-of", first).want(t, exitConflict, "cüzdanın geçmişinde bu alıcıya bu tutarda yapılmış bir ödeme yok").unsigned(t)
	w.send(n, other, "7", "-repeat-of", first).want(t, exitConflict, "cüzdanın geçmişinde bu alıcıya bu tutarda yapılmış bir ödeme yok").unsigned(t)
	idle()

	// Etkileşimli kullanım: özetin ardından önceki ödeme gösterilir ve "yinele" yazılması istenir;
	// "evet" yetmez.
	for _, answer := range []string{"evet\n", "\n", "", "yine\n"} {
		r := w.ask(n, func() string { return answer }, to, "7").want(t, exitError, "Gönderim özeti", "Nonce 2;",
			"DİKKAT: bu alıcıya bu tutarda bir ödeme daha önce yapıldı", first, "Bu komut İKİNCİ bir ödeme gönderir. Bilerek yinelemek için yinele yazın: ",
			"Vazgeçildi; hiçbir şey imzalanmadı.").unsigned(t)
		if strings.Contains(r.err, "Göndermek için evet yazın") {
			t.Fatalf("yinelenen ödemede olağan onay sorusu soruldu:\n%v", r)
		}
	}
	idle()
	second := txidOf(t, w.ask(n, func() string { return "yinele\n" }, to, "7").want(t, exitOK, "Düğüm işlemi havuza aldı"))
	n.mine(1, miner)
	w.pending(n, "-close").want(t, exitConfirmed)

	// Son ödeme artık ikincisidir. İlkinin kimliğini taşıyan komut (aynı -repeat-of ile ikinci kez
	// çalışan betik) üçüncü ödemeyi yapmaz.
	w.send(n, to, "7", "-repeat-of", first).want(t, exitConflict, "bu alıcıya bu tutarda yapılmış son ödeme değil", second).unsigned(t)
	w.send(n, to, "7").want(t, exitConflict, "-repeat-of "+second).unsigned(t)
	idle()
	third := txidOf(t, w.send(n, to, "7", "-repeat-of", second).want(t, exitOK, "Nonce 3;", "Düğüm işlemi havuza aldı"))
	// Yinelenen ödeme açıkken ve onaylanıp kaydı dururken aynı komut yalnızca durumu bildirir.
	w.send(n, to, "7", "-repeat-of", second).want(t, exitOpen, "Durum: AÇIK.", "Yeni işlem imzalanmadı").unsigned(t)
	n.mine(1, miner)
	w.send(n, to, "7", "-repeat-of", second).want(t, exitOpen, "Yeni işlem imzalanmadı: önceki ödeme yapıldı").unsigned(t)
	w.pending(n, "-close").want(t, exitConfirmed)
	w.send(n, to, "7", "-repeat-of", second).want(t, exitConflict, "bu alıcıya bu tutarda yapılmış son ödeme değil", third).unsigned(t)
	idle()

	// Başka tutar ya da başka alıcı yineleme değildir.
	w.pay(n, to, "7.00000001", miner)
	w.pay(n, other, "7", miner)
	if got := n.balance(to); got != 3*7*core.Coin+7*core.Coin+1 {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
	if got := n.balance(other); got != 7*core.Coin {
		t.Fatalf("öteki alıcının bakiyesi %d", got)
	}
	w.info(n).want(t, exitOK, "Cüzdanın sayacı: sıradaki nonce 6 (geçmişte 5 kayıt).")
}

// İstek kimliği (send -id): aynı kimlik aynı ödemedir. Ödendiyse komut 4 ile biter ve yeni işlem
// imzalanmaz; kimlik başka bir alıcı ya da tutarla gelirse 7 ile reddedilir; bütün denemeleri
// sonuçsuz kaldıysa yeni deneme imzalanır. pending -id yalnızca o kimliği yanıtlar.
func TestSendID(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, other, miner := newAddress(t), newAddress(t), newAddress(t)
	n.fund(w.address)
	pendingPath := wallet.PendingPath(w.path)
	const id, next = "fatura-2026.17", "fatura-2026.18"

	// Yazımı bozuk kimlik kullanım hatasıdır; hiçbir şeye bakılmaz. Boş verilen kimlik de öyledir
	// (betikte boş kalmış bir değişken): "kimlik verilmedi" sayılıp kimliksiz imzalanmaz.
	for _, bad := range []string{"", "iki sözcük", "a/b", ".nokta", strings.Repeat("a", 65), "kimlik\n"} {
		w.send(n, to, "7", "-id", bad).want(t, exitUsage, "istek kimliği geçersiz").unsigned(t)
		w.pending(n, "-id", bad).want(t, exitUsage, "istek kimliği geçersiz")
	}
	w.send(n, to, "7", "-repeat-of", "").want(t, exitUsage, "-repeat-of bir işlem kimliği olmalı").unsigned(t)
	w.pending(n, "-id", id).want(t, exitOK, "İstek kimliği "+id+": bu cüzdan dosyası bu kimlikle işlem imzalamadı")

	const otherID = "Not: bu alıcıya bu tutarda bir ödeme yakın zamanda başka bir istek kimliğiyle yapıldı"
	const reused = "Yeni işlem imzalanmadı: istek kimliği " + id + " daha önce başka bir ödeme için kullanıldı"
	const mine = "Kayıttaki işlem bu istek kimliğiyle"
	sent := txidOf(t, w.send(n, to, "7", "-id", id).want(t, exitOK, "Nonce 1;", "  İstek kimliği: "+id, "Düğüm işlemi havuza aldı").lacks(t, otherID))
	// İşlem açıkken: aynı kimlik yeniden gelirse 3; pending -id o işlemi bildirir.
	w.send(n, to, "7", "-id", id).want(t, exitOpen, "Durum: AÇIK.", "  İstek kimliği: "+id, mine+" ("+id+") imzalandı.").unsigned(t)
	w.pending(n, "-id", id).want(t, exitOpen, sent, "Durum: AÇIK.")
	// Kayıt dururken aynı kimlik başka tutarla ya da başka alıcıyla gelirse 3 değil 7: "kayıt bu
	// isteğin" denmez (betik başka tutardaki ödemeyi kendi isteğinin ödemesi sayardı).
	w.send(n, to, "8", "-id", id).want(t, exitConflict, sent, reused+" (cüzdanın yukarıdaki, kaydı kapatılmamış işlemi).").lacks(t, mine).unsigned(t)
	w.send(n, other, "7", "-id", id).want(t, exitConflict, reused).lacks(t, mine).unsigned(t)
	// Başka kimlik: pending -id yalnızca sorulan kimliği yanıtlar, duran kayda dokunmaz; send ise
	// kayıt dururken hiçbir kimlikle imzalamaz.
	w.pending(n, "-id", next, "-close").want(t, exitOK, "Cüzdanın kapatılmamış kaydı başka bir işleme ait ("+sent+"): bu komut yalnızca sorulan "+
		"kimliği yanıtlar, o kaydı kapatmaz.", "İstek kimliği "+next+": bu cüzdan dosyası bu kimlikle işlem imzalamadı")
	w.send(n, to, "3", "-id", next).want(t, exitOpen, "Yeni işlem imzalanmadı: önceki işlemin sonucu belli olmadan").lacks(t, mine).unsigned(t)

	// Onaylandı, kayıt duruyor: aynı kimlik 3 (kaydı kapatın); pending -id 4. Başka tutarla yine 7.
	n.mine(1, miner)
	w.send(n, to, "7", "-id", id).want(t, exitOpen, "Yeni işlem imzalanmadı: önceki ödeme yapıldı", mine+" ("+id+") imzalandı.").unsigned(t)
	w.send(n, to, "8", "-id", id).want(t, exitConflict, reused).lacks(t, mine).unsigned(t)
	w.pending(n, "-id", id).want(t, exitConfirmed, "Durum: ONAYLANDI.", "Kayıt duruyor")
	// Başka kimlikle verilen -close duran kaydı kapatmaz; kendi kimliğiyle verilen kapatır.
	w.pending(n, "-id", next, "-close").want(t, exitOK, "o kaydı kapatmaz")
	if !fileExists(t, pendingPath) {
		t.Fatal("başka kimlikle verilen pending -close kaydı kapattı")
	}
	w.pending(n, "-id", id, "-close").want(t, exitConfirmed, "Kayıt kapatılıyor")
	if fileExists(t, pendingPath) {
		t.Fatal("pending -id -close kaydı kapatmadı")
	}

	// Kayıt kapandıktan sonra aynı kimlik kaç kez gelirse gelsin: ödeme yapılmış, 4.
	for i := 0; i < 2; i++ {
		w.send(n, to, "7", "-id", id).want(t, exitConfirmed, "Yeni işlem imzalanmadı: istek kimliği "+id+" ile ödeme zaten yapıldı. İşlem "+sent+
			", 5 yüksekliğindeki blokta, 1 onay.").unsigned(t)
		w.pending(n, "-id", id).want(t, exitConfirmed, "İstek kimliği "+id+": ÖDENDİ. İşlem "+sent+", 5 yüksekliğindeki blokta, 1 onay.",
			"Alıcı: "+to, "Tutar: 7.00000000 KUANTBTC")
	}
	// Aynı kimlik başka tutarla ya da başka alıcıyla: 7. -repeat-of bunu aşmaz.
	w.send(n, to, "8", "-id", id).want(t, exitConflict, reused+":", sent, "başka bir ödeme için başka bir kimlik verin").unsigned(t)
	w.send(n, other, "7", "-id", id).want(t, exitConflict, reused).unsigned(t)
	w.send(n, to, "8", "-id", id, "-repeat-of", sent).want(t, exitConflict, reused).unsigned(t)
	if n.pooled() != 0 || fileExists(t, pendingPath) {
		t.Fatalf("reddedilen isteklerden sonra havuzda %d işlem ya da kayıt var", n.pooled())
	}

	// Başka kimlik başka ödemedir: aynı alıcıya aynı tutar da olsa sorulmadan imzalanır. Önceki ödeme
	// yakın zamanda yapıldıysa özetin ardından söylenir (yanlışlıkla yeni kimlik verilmiş olabilir).
	second := txidOf(t, w.send(n, to, "7", "-id", next).want(t, exitOK, "Nonce 2;", "  İstek kimliği: "+next, otherID, sent,
		"istek kimliği "+id, "İstek kimlikleri farklı olduğu için bu istek ayrı bir ödeme sayılır."))
	// O işlem açıkken ilk kimliğin sonucu yine sorulabilir.
	w.pending(n, "-id", id).want(t, exitConfirmed, "başka bir işleme ait ("+second+")", "İstek kimliği "+id+": ÖDENDİ.")
	n.mine(1, miner)
	w.pending(n, "-close").want(t, exitConfirmed)
	// Kimliksiz aynı ödeme ise yinelemedir.
	w.send(n, to, "7").want(t, exitConflict, "-repeat-of "+second).unsigned(t)
	// Kimliksiz yapılmış bir ödemenin aynısı kimlikle istenirse de sorulur: o ödeme bu isteğin
	// kendisi olabilir.
	plain := w.pay(n, to, "3", miner)
	w.send(n, to, "3", "-id", "fatura-2026.19").want(t, exitConflict, "-repeat-of "+plain).unsigned(t)
	w.send(n, to, "3", "-id", "fatura-2026.19", "-repeat-of", plain).want(t, exitOK, "Nonce 4;").lacks(t, otherID, "DİKKAT")
	n.mine(1, miner)
	w.pending(n, "-close").want(t, exitConfirmed)

	// Süresi dolan deneme: kayıt dururken 5 (pending) ve 3 (send); kapatıldıktan sonra pending -id
	// "ödenmedi" der, send aynı kimlikle yeni denemeyi aynı nonce ile imzalar.
	const late = "kira-ocak"
	w.send(n, to, "1", "-id", late, "-lifetime", "120").want(t, exitOK, "Nonce 5;")
	n.idle(127, miner)
	w.pending(n, "-id", late).want(t, exitExpired, "Durum: SÜRESİ DOLDU.", "Kayıt duruyor")
	w.send(n, to, "1", "-id", late, "-lifetime", "120").want(t, exitOpen, "Yeni işlem imzalanmadı: önceki ödeme yapılmadı, kaydı henüz kapatılmadı.").unsigned(t)
	w.pending(n, "-close").want(t, exitExpired)
	w.pending(n, "-id", late).want(t, exitExpired, "İstek kimliği "+late+": ÖDENMEDİ. 1 deneme sonuçsuz kaldı", "SÜRESİ DOLDU (ödeme yapılmadı)")
	w.send(n, to, "1", "-id", late, "-lifetime", "120").want(t, exitOK, "İstek kimliği "+late+": önceki 1 deneme sonuçsuz kaldı (ödeme yapılmadı); yeni deneme hazırlanıyor.",
		"Nonce 5;", "Düğüm işlemi havuza aldı")
	n.mine(1, miner)
	w.pending(n, "-id", late, "-close").want(t, exitConfirmed)
	w.send(n, to, "1", "-id", late, "-lifetime", "120").want(t, exitConfirmed, "ile ödeme zaten yapıldı").unsigned(t)
	w.pending(n, "-id", late).want(t, exitConfirmed, "ÖDENDİ")

	if got := n.balance(to); got != (7+7+3+3+1)*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
	if got := n.balance(other); got != 0 {
		t.Fatalf("öteki alıcının bakiyesi %d", got)
	}
}

// İstek kimliğiyle imzalanan işlemin nonce'unu aynı alıcıya aynı tutarı ödeyen başka bir işlem
// harcadıysa (aynı ödeme cüzdanın başka bir kopyasından ya da kimlik verilmeden gönderilmiş) cüzdan
// o istek için "ödenmedi" demez ve yeni denemeyi kendiliğinden imzalamaz; araya aynı alıcıya aynı
// tutarda, kimlik taşıyan başka bir ödeme girmiş olsa da.
func TestSendIDPaidElsewhere(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	const elsewhere = "nonce'unu aynı alıcıya aynı tutarı ödeyen başka bir işlem"

	// İstek imzalanır ve onaylanmadan süresi dolar; kopya aynı ödemeyi kimliksiz gönderir, onaylanır.
	w.send(n, to, "1", "-id", "fatura-a", "-lifetime", "120").want(t, exitOK, "Nonce 1;")
	n.idle(127, miner)
	c := w.copy()
	theirs := txidOf(t, c.send(n, to, "1").want(t, exitOK, "Nonce 1;"))
	n.mine(1, miner)
	w.pending(n).want(t, exitError, "sıradaki nonce'u bu işlemi geçmiş")
	w.reconcile(n, "evet\n").want(t, exitOK, "Sonuç: ÇAKIŞTI.")

	// İstek için ne "ödendi" ne "ödenmedi" denir; yeni deneme ancak açık istekle imzalanır.
	w.pending(n, "-id", "fatura-a").want(t, exitError, elsewhere, theirs, "Alıcıyla doğrulayın")
	w.send(n, to, "1", "-id", "fatura-a").want(t, exitConflict, "DİKKAT: istek kimliği fatura-a", elsewhere, "-repeat-of "+theirs).unsigned(t)

	// Aynı alıcıya aynı tutarda, başka bir kimlikle bilerek yapılan ödeme araya girer. İlk istek yine
	// kendiliğinden imzalanmaz: son ödeme kimlikli olsa da isteğin denemesinin yerini aynı ödeme almıştır.
	other := w.pay(n, to, "1", miner, "-id", "fatura-b", "-repeat-of", theirs)
	before := w.records()
	w.send(n, to, "1", "-id", "fatura-a").want(t, exitConflict, elsewhere, "-repeat-of "+other).unsigned(t)
	w.pending(n, "-id", "fatura-a").want(t, exitError, elsewhere)
	if !w.same(before) || n.pooled() != 0 || n.balance(to) != 2*core.Coin {
		t.Fatalf("reddedilen istekten sonra: havuzda %d işlem, alıcının bakiyesi %d ya da kayıtlar değişmiş", n.pooled(), n.balance(to))
	}
	// Açık istekle imzalanır ve kimliğin denemesi olarak kaydedilir.
	w.pay(n, to, "1", miner, "-id", "fatura-a", "-repeat-of", other)
	w.pending(n, "-id", "fatura-a").want(t, exitConfirmed, "İstek kimliği fatura-a: ÖDENDİ.")

	// Süresi dolan denemenin ardından aynı ödeme aynı dosyadan kimlik verilmeden gönderilirse de öyledir.
	v := newPurse(t)
	n.fund(v.address)
	v.send(n, to, "2", "-id", "fatura-c", "-lifetime", "120").want(t, exitOK)
	n.idle(127, miner)
	v.pending(n, "-close").want(t, exitExpired)
	plain := v.pay(n, to, "2", miner)
	v.pending(n, "-id", "fatura-c").want(t, exitError, elsewhere, plain)
	v.send(n, to, "2", "-id", "fatura-c").want(t, exitConflict, elsewhere, "-repeat-of "+plain).unsigned(t)
	if got := n.balance(to); got != (3+2)*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
}

// Zincirin gerisinde kalmış düğümün bildirdiği eski nonce ile işlem imzalanmaz: cüzdan kendi
// sayacıyla imzalar ve düğüm onu tutmuyorsa durur.
func TestSendStaleNode(t *testing.T) {
	n, stale := newNode(t), newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	// Gerideki düğüm cüzdanın parasını bilir, ödemelerini bilmez.
	stale.follow(n, 1, n.tip())
	first := w.pay(n, to, "7", miner)
	untouched := func() {
		t.Helper()
		if n.pooled() != 0 || fileExists(t, wallet.PendingPath(w.path)) {
			t.Fatalf("havuzda %d işlem ya da bekleyen işlem kaydı var", n.pooled())
		}
	}

	// Cüzdanın son kapattığı işlem 5. blokta; gerideki düğümün ucu 4. Düğüm "o işlem yok, sıradaki
	// nonce 1" der: cüzdan buna dayanarak ne imzalar ne de kaydı yeniden açar.
	behind := "düğüm cüzdanın gerisinde: kapatılmış " + first + " işlemi 5 yüksekliğindeki blokta onaylanmıştı; düğümün ucu 4"
	w.send(stale, to, "3").want(t, exitError, behind, "Düğümün zinciri yakalamasını bekleyin ya da başka bir düğüm kullanın").unsigned(t)
	w.send(stale, to, "7").want(t, exitError, behind).unsigned(t)
	w.pending(stale).want(t, exitError, behind)
	w.info(stale).want(t, exitOK, "DİKKAT: düğümün bildirdiği sıradaki nonce 1, cüzdanın sayacı 2. Düğüm zincirin gerisinde olabilir")
	untouched()
	if stale.pooled() != 0 {
		t.Fatalf("gerideki düğümün havuzunda %d işlem", stale.pooled())
	}

	// İkinci ödeme onaylanmadan süresi dolar ve kaydı kapatılır: cüzdanın son kaydı artık "yapılmadı"
	// yazan bir işlemdir ve gerideki düğümün söylediğiyle çelişmez. Onaylandığını bildiği ilk işlem ise
	// o düğümün ucunun üstündeki bir bloktadır: cüzdan yine imzalamaz, kaydı yeniden açmaz ve gerideki
	// düğüme hiçbir işlem göndermez (hata veren bir komut ağa işlem yollamaz).
	w.send(n, to, "2", "-lifetime", "120").want(t, exitOK, "Nonce 2;")
	n.idle(127, miner)
	w.pending(n, "-close").want(t, exitExpired)
	before := w.records()
	w.send(stale, to, "3").want(t, exitError, behind).lacks(t, "yeniden gönderildi", "yeniden açıldı").unsigned(t)
	w.pending(stale).want(t, exitError, behind).lacks(t, "yeniden gönderildi", "yeniden açıldı")
	w.info(stale).want(t, exitOK, "DİKKAT: düğümün bildirdiği sıradaki nonce 1, cüzdanın sayacı 2. Düğüm zincirin gerisinde olabilir")
	// Uzlaştırma da gerideki düğümle sayacı geri almaz ve hiçbir kaydı değiştirmez: o düğümün ucunda
	// iki kayıt da (onaylanan ilk işlem ve "süresi doldu" yazan ikincisi) hâlâ geçerlidir.
	w.reconcile(stale, "evet\n").want(t, exitError, "Düğümün zincirinin sonundan ötede duran, hâlâ zincire girebilecek kayıtlar: 2. Değiştirilmediler.",
		first, "düğüm zincirin gerisinde olabilir. Sayaç geri alınmadı ve cüzdan imzalamaz")
	if !w.same(before) || stale.pooled() != 0 {
		t.Fatalf("gerideki düğümle kayıtlar değişti ya da havuzuna %d işlem gitti", stale.pooled())
	}
	untouched()

	// Düğüm zinciri yakalayınca cüzdan kaldığı yerden sürer.
	stale.follow(n, 5, n.tip())
	w.send(stale, to, "3").want(t, exitOK, "Nonce 2;", "Düğüm işlemi havuza aldı")
	if stale.pooled() != 1 || stale.balance(to) != 7*core.Coin {
		t.Fatalf("yakalayan düğümde havuzda %d işlem, alıcının bakiyesi %d", stale.pooled(), stale.balance(to))
	}
}

// Özet gösterildikten sonra, onay beklenirken durum değişirse hiçbir şey imzalanmaz: başka bir
// kopyanın ödemesi düğümün sıradaki nonce'unu ilerletmiş ya da aynı dosyayla başka bir komut
// çalışmış olabilir. Onay beklenirken cüzdanın kilidi tutulmaz.
func TestSendRace(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	second := w.copy()
	pendingPath := wallet.PendingPath(w.path)

	// Onay beklenirken kopya ödeme yapar ve onaylanır: özetteki nonce artık harcanmıştır.
	r := w.ask(n, func() string {
		second.pay(n, to, "5", miner)
		return "evet\n"
	}, to, "7").want(t, exitError, "Gönderim özeti", "Nonce 1;", "hiçbir şey gönderilmedi", "cüzdanın sayacı 1, düğümün bildirdiği sıradaki nonce 2",
		"qbtc-wallet pending -reconcile -wallet <cüzdan dosyası>").unsigned(t)
	if !strings.Contains(r.err, "Göndermek için evet yazın") {
		t.Fatalf("onay sorulmadı:\n%v", r)
	}
	if n.pooled() != 0 || fileExists(t, pendingPath) || n.balance(to) != 5*core.Coin {
		t.Fatalf("bayat özetten sonra havuzda %d işlem, alıcının bakiyesi %d ya da kayıt var", n.pooled(), n.balance(to))
	}
	// Kopyanın işlemi havuzdayken (henüz onaylanmamışken) verilen onay da imzalatmaz.
	w.reconcile(n, "evet\n").want(t, exitOK, "Geçmişe aktarılacak işlemler: 1")
	w.ask(n, func() string {
		second.send(n, to, "4").want(t, exitOK, "Nonce 2;")
		return "evet\n"
	}, to, "7").want(t, exitOpen, "Nonce 2;", "Yeni işlem imzalanmadı: düğümün havuzunda bu adresten giden bir işlem bekliyor").unsigned(t)
	if n.pooled() != 1 || fileExists(t, pendingPath) {
		t.Fatalf("havuzda %d işlem ya da ilk dosyanın kaydı var", n.pooled())
	}
	n.mine(1, miner)
	second.pending(n, "-close").want(t, exitConfirmed)
	w.reconcile(n, "evet\n").want(t, exitOK, "Geçmişe aktarılacak işlemler: 1", "Cüzdanın sayacı: 2 yerine 3 olacak.")

	// Onay beklenirken aynı dosyayla başka bir komut işlem imzalar: kayıtlar özetin dayandığı gibi
	// değildir.
	const changed = "cüzdanın kayıtları özet gösterildikten sonra değişti"
	w.ask(n, func() string {
		w.send(n, to, "1").want(t, exitOK, "Nonce 3;")
		return "evet\n"
	}, to, "7").want(t, exitError, "Nonce 3;", changed, "hiçbir şey imzalanmadı").unsigned(t)
	if n.pooled() != 1 {
		t.Fatalf("havuzda %d işlem", n.pooled())
	}
	// Aynı dosyayla bir ödeme baştan sona yapılıp kaydı kapatılır: bekleyen kayıt yoktur ama geçmiş
	// değişmiştir.
	n.mine(1, miner)
	w.pending(n, "-close").want(t, exitConfirmed)
	w.ask(n, func() string {
		w.pay(n, to, "2", miner)
		return "evet\n"
	}, to, "7").want(t, exitError, "Nonce 4;", changed).unsigned(t)
	if n.pooled() != 0 || fileExists(t, pendingPath) || n.balance(to) != (5+4+1+2)*core.Coin {
		t.Fatalf("havuzda %d işlem, alıcının bakiyesi %d ya da kayıt var", n.pooled(), n.balance(to))
	}
	// Hiçbir şey değişmediyse onay imzalatır.
	w.ask(n, func() string { return "evet\n" }, to, "7").want(t, exitOK, "Nonce 5;", "Düğüm işlemi havuza aldı")
}

// partition bir ağ bölünmesini kurar: cüzdanın düğümü (n) ile öteki düğüm aynı zincirden başlar;
// cüzdanın 120 blok geçerli işlemi yalnızca öteki düğümün zincirinde onaylanır, n ise işlemi almayan
// bloklarla süre dolumunu geçer. İşlemin kimliğini döndürür; kayıt n'de açıktır.
func partition(t *testing.T, w *purse, n, other *node, to, miner string, extra ...string) string {
	t.Helper()
	other.follow(n, 1, n.tip())
	sent := txidOf(t, w.send(n, to, "1", append([]string{"-lifetime", "120"}, extra...)...).want(t, exitOK, "Nonce 1;"))
	n.relay(other)
	if other.pooled() != 1 {
		t.Fatalf("öteki düğümün havuzunda %d işlem", other.pooled())
	}
	other.mine(1, miner)
	n.idle(127, miner)
	if n.balance(to) != 0 || other.balance(to) != core.Coin {
		t.Fatalf("bölünme kurulamadı: alıcının bakiyesi %d ve %d", n.balance(to), other.balance(to))
	}
	return sent
}

// "Süresi doldu" diye kapatılan işlem sonradan onaylanmış çıkarsa (cüzdanın düğümü zincirin kısa
// kalan kolundaymış) cüzdan aynı ödemeyi yeniden imzalamaz: kapatılmış son kayıt yeniden açılır,
// "onaylandı" diye kapanır ve aynı ödeme artık yinelemedir.
func TestExpiredThenConfirmed(t *testing.T) {
	n, other := newNode(t), newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	const id = "fatura-1"
	sent := partition(t, w, n, other, to, miner, "-id", id)
	pendingPath := wallet.PendingPath(w.path)

	// Cüzdanın düğümüne göre işlemin süresi doldu: ödeme yapılmadı.
	w.pending(n, "-id", id).want(t, exitExpired, "Durum: SÜRESİ DOLDU.")
	w.pending(n, "-close").want(t, exitExpired)
	w.pending(n, "-id", id).want(t, exitExpired, "ÖDENMEDİ")
	w.info(n).want(t, exitOK, "Cüzdanın sayacı: sıradaki nonce 1 (geçmişte 1 kayıt).", "SÜRESİ DOLDU (ödeme yapılmadı)")

	// İşlemin onaylandığı zinciri gösteren düğümle: aynı ödeme istenince kapatılmış kayıt yeniden
	// açılır; yeni işlem imzalanmaz.
	const reopened = "Kapatılmış son işlemin kaydı yeniden açıldı: geçmişte ödeme yapılmadı yazıyor, düğüm ise işlemi zincirinde gösteriyor"
	w.send(other, to, "1", "-lifetime", "120", "-id", id).want(t, exitOpen, reopened, sent, "Durum: ONAYLANDI. 5 yüksekliğindeki blokta",
		"Yeni işlem imzalanmadı: önceki ödeme yapıldı", "Kayıttaki işlem bu istek kimliğiyle ("+id+") imzalandı.").unsigned(t)
	if !fileExists(t, pendingPath) || other.pooled() != 0 {
		t.Fatalf("kayıt yeniden açılmadı ya da havuzda %d işlem var", other.pooled())
	}
	// Açılan kayıt olağan kayıttır: sonucu sorulur, -close ile kapatılır.
	w.pending(other, "-id", id).want(t, exitConfirmed, "Durum: ONAYLANDI.", "Kayıt duruyor")
	w.send(other, to, "1").want(t, exitOpen, "DİKKAT: kayıttaki işlem bu komutla istenenle aynı alıcıya ve aynı tutarda").unsigned(t)
	w.pending(other, "-close").want(t, exitConfirmed)
	w.info(other).want(t, exitOK, "Cüzdanın sayacı: sıradaki nonce 2 (geçmişte 2 kayıt).", "ONAYLANDI (5 yüksekliğindeki blokta)", "Açık işlem yok.")
	// Aynı ödeme artık yapılmış ödemedir: kimlikle 4, kimliksiz 7.
	w.send(other, to, "1", "-id", id).want(t, exitConfirmed, "ile ödeme zaten yapıldı. İşlem "+sent).unsigned(t)
	w.pending(other, "-id", id).want(t, exitConfirmed, "ÖDENDİ")
	w.send(other, to, "1").want(t, exitConflict, "-repeat-of "+sent).unsigned(t)
	if other.pooled() != 0 || fileExists(t, pendingPath) || other.balance(to) != core.Coin {
		t.Fatalf("havuzda %d işlem, alıcının bakiyesi %d: ödeme bir kez yapılmalıydı", other.pooled(), other.balance(to))
	}
}

// Sonradan onaylanan işlem cüzdanın son kaydı değilse (ardından başka bir işlem kapatılmışsa) kayıt
// yeniden açılmaz; cüzdan onu yine tanır: kimlikle istenirse 4, kimliksiz istenirse yineleme (7).
// Geçmişi uzlaştırma düzeltir.
func TestLateConfirmation(t *testing.T) {
	n, other := newNode(t), newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	const id = "fatura-1"
	sent := partition(t, w, n, other, to, miner, "-id", id)
	w.pending(n, "-close").want(t, exitExpired)
	// Ardından başka bir ödeme denenir; onun da süresi dolar ve kaydı kapatılır.
	w.send(n, to, "2", "-lifetime", "120").want(t, exitOK, "Nonce 1;")
	n.idle(127, miner)
	w.pending(n, "-close").want(t, exitExpired)

	// İlk işlemin onaylandığı zinciri gösteren düğümle. Son kayıt (ikinci ödeme) düğümle çelişmez.
	const note = "geçmişte bu işlem için ödeme yapılmadı yazıyor (işlem sonradan onaylanmış)"
	w.send(other, to, "1", "-id", id).want(t, exitConfirmed, "ile ödeme zaten yapıldı. İşlem "+sent+", 5 yüksekliğindeki blokta", note,
		"qbtc-wallet pending -reconcile -wallet "+w.path).unsigned(t)
	w.pending(other, "-id", id).want(t, exitConfirmed, "ÖDENDİ. İşlem "+sent, note)
	w.send(other, to, "1").want(t, exitConflict, "DİKKAT: bu alıcıya bu tutarda bir ödeme daha önce yapıldı",
		"Geçmişte bu işlem için ödeme yapılmadı yazıyor, ama düğüm onu 5 yüksekliğindeki blokta gösteriyor: işlem sonradan onaylanmış.", "-repeat-of "+sent).unsigned(t)
	// Başka bir ödeme de imzalanmaz: sayaç (1) düğümün sıradaki nonce'unu (2) tutmuyor.
	w.send(other, to, "3").want(t, exitError, "cüzdanın sayacı 1, düğümün bildirdiği sıradaki nonce 2").unsigned(t)
	if other.pooled() != 0 || fileExists(t, wallet.PendingPath(w.path)) {
		t.Fatalf("havuzda %d işlem ya da kayıt var", other.pooled())
	}
	// Uzlaştırma kaydın sonucunu düzeltir ve sayacı ilerletir.
	w.reconcile(other, "evet\n").want(t, exitOK, "Sonucu değişecek kayıtlar: 1.", sent, "yeni sonuç: ONAYLANDI (5 yüksekliğindeki blokta)",
		"Cüzdanın sayacı: 1 yerine 2 olacak.", "Geçmiş güncellendi. Cüzdanın sayacı: sıradaki nonce 2.")
	r := w.send(other, to, "1", "-id", id).want(t, exitConfirmed, "ile ödeme zaten yapıldı").unsigned(t)
	if strings.Contains(r.out, note) {
		t.Fatalf("düzeltilen kayıt için not yazıldı:\n%v", r)
	}
	w.send(other, to, "3").want(t, exitOK, "Nonce 2;")
	if other.balance(to) != core.Coin {
		t.Fatalf("alıcının bakiyesi %d", other.balance(to))
	}
}

// İstek kimliğinin "yapılmadı" diye kapatılmış denemesi, kimliğin sorulması ile yinelenen ödeme
// denetimi arasında düğümün zincirinde görünürse (zincir o sırada değişmiş) aynı kimlikle ikinci bir
// işlem imzalanmaz.
func TestSendIDChainMoves(t *testing.T) {
	n, other := newNode(t), newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	const id = "fatura-1"
	sent := partition(t, w, n, other, to, miner, "-id", id)
	w.pending(n, "-close").want(t, exitExpired)
	// Cüzdanın düğümünde başka bir ödemenin de süresi dolar: cüzdanın son kaydı artık o işlemdir
	// (kapatılmış son kaydı izleyen sorgu ilk işlemi sormaz).
	w.send(n, newAddress(t), "3", "-lifetime", "120").want(t, exitOK, "Nonce 1;")
	n.idle(127, miner)
	w.pending(n, "-close").want(t, exitExpired)

	// Öteki düğüm ilk işlemi ilk soruluşta göstermez (o an zincirinde değilmiş gibi), sonra gösterir.
	var asked atomic.Int32
	hide := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if q := r.URL.Query(); r.URL.Path == "/transaction" && q.Get("id") == sent && asked.Add(1) == 1 {
				q.Set("id", strings.Repeat("ab", 32))
				r = r.Clone(r.Context())
				r.URL.RawQuery = q.Encode()
			}
			next.ServeHTTP(rw, r)
		})
	}
	cli(t, "", "send", "-wallet", w.path, "-node", other.url(hide), "-password-file", w.pass, "-to", to, "-amount", "1", "-yes", "-id", id).
		want(t, exitError, "istek kimliği "+id+" ile gönderilen "+sent+" işleminin durumu bu sırada değişti", "hiçbir şey imzalanmadı").unsigned(t)
	if asked.Load() != 2 {
		t.Fatalf("ilk işlem düğüme %d kez soruldu, 2 bekleniyordu", asked.Load())
	}
	// pending -id de öyledir: kimliğin denemesi iki sorgu arasında zincirde görünürse "ödenmedi" denmez.
	asked.Store(0)
	cli(t, "", "pending", "-wallet", w.path, "-node", other.url(hide), "-id", id).
		want(t, exitError, `ama cüzdan bu istek için "ödenmedi" diyemiyor: aynı alıcıya aynı tutarda bir ödeme yapılmış görünüyor`, sent).lacks(t, "ÖDENMEDİ")
	if asked.Load() != 2 {
		t.Fatalf("ilk işlem düğüme %d kez soruldu, 2 bekleniyordu", asked.Load())
	}
	// Yinelenen komut işlemi zincirde bulur: ödeme yapılmış.
	w.send(other, to, "1", "-id", id).want(t, exitConfirmed, "ile ödeme zaten yapıldı. İşlem "+sent).unsigned(t)
	if other.pooled() != 0 || other.balance(to) != core.Coin {
		t.Fatalf("havuzda %d işlem, alıcının bakiyesi %d: ödeme bir kez yapılmalıydı", other.pooled(), other.balance(to))
	}
}

// pending -reconcile: geçmişi olmayan ya da geride kalan cüzdan dosyası zincirdeki ödemeleri
// düğümden okur, gösterir ve yalnızca "evet" denince geçmişine yazar.
func TestReconcileCommand(t *testing.T) {
	n, stale := newNode(t), newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	first := w.pay(n, to, "7", miner, "-id", "fatura-1")
	stale.follow(n, 1, n.tip())
	second := w.pay(n, to, "2", miner)
	c := w.copy()
	historyPath := wallet.HistoryPath(c.path)

	// Kopya ilk dosyanın ödemelerini bilmez: info söyler, send imzalamaz.
	c.info(n).want(t, exitOK, "DİKKAT: düğümün bildirdiği sıradaki nonce 3, cüzdanın sayacı 1. Bu adresten, bu cüzdan dosyasının bilmediği 2 işlem onaylanmış",
		"qbtc-wallet pending -reconcile -wallet "+c.path)
	c.send(n, to, "1").want(t, exitError, "hiçbir şey imzalanmadı").unsigned(t)
	c.reconcile(n, "evet\n", "-close").want(t, exitUsage, "-reconcile ile -close birlikte kullanılmaz")

	// Plan satır satır gösterilir; "evet" denmezse hiçbir şey yazılmaz.
	for _, answer := range []string{"hayır\n", "", "e\n", "yinele\n"} {
		r := c.reconcile(n, answer).want(t, exitError, "Uzlaştırma: düğümün ucu 6, düğümün bildirdiği sıradaki nonce 3, cüzdanın sayacı 1.",
			"Geçmişe aktarılacak işlemler: 2.", "imzaları doğrulandı", "  nonce 1: "+first, "  nonce 2: "+second,
			"alıcı "+to+", tutar 7.00000000 KUANTBTC, ücret 0.00001000 KUANTBTC, 5 yüksekliğindeki blokta",
			"alıcı "+to+", tutar 2.00000000 KUANTBTC, ücret 0.00001000 KUANTBTC, 6 yüksekliğindeki blokta",
			"Cüzdanın sayacı: 1 yerine 3 olacak.", "Vazgeçildi; hiçbir şey değişmedi.")
		// Onaylanacak plan, sorunun yazıldığı yere (standart hata) yazılır: standart çıktısı dosyaya
		// yönlendirilmiş komutta kullanıcı neyi onayladığını görür.
		if strings.Contains(r.out, "Geçmişe aktarılacak işlemler") || !strings.Contains(r.err, "Geçmişe aktarılacak işlemler: 2.") ||
			!strings.Contains(r.err, "  nonce 2: "+second) || !strings.Contains(r.err, "Cüzdanın sayacı: 1 yerine 3 olacak.") ||
			!strings.Contains(r.err, "Bu değişiklikleri cüzdanın geçmişine yazmak için evet yazın: ") {
			t.Fatalf("plan ya da soru yerinde değil:\n%v", r)
		}
	}
	if fileExists(t, historyPath) {
		t.Fatal("onaylanmayan uzlaştırma geçmiş dosyası yazdı")
	}
	c.reconcile(n, "evet\n").want(t, exitOK, "Geçmişe aktarılacak işlemler: 2.", "Geçmiş güncellendi. Cüzdanın sayacı: sıradaki nonce 3.")
	if err := wallet.CheckPrivate(historyPath); err != nil {
		t.Fatal(err)
	}
	// Uyumlu cüzdanda uzlaştırma soru sormaz ve bir şey değiştirmez.
	before := c.records()
	c.reconcile(n, "").want(t, exitOK, "Cüzdanın geçmişi düğümün zinciriyle uyumlu; değiştirilecek bir şey yok.")
	if !c.same(before) {
		t.Fatal("uyumlu cüzdanda uzlaştırma kayıtları değiştirdi")
	}
	r := c.info(n).want(t, exitOK, "Cüzdanın sayacı: sıradaki nonce 3 (geçmişte 2 kayıt).", "Açık işlem yok.")
	if strings.Contains(r.out, "DİKKAT") {
		t.Fatalf("uzlaşmış kopyada uyarı:\n%v", r)
	}
	// İstek kimliği zincirde yazmaz: içe aktarılan ödeme kimlik taşımaz. Aynı ödeme kimlikle
	// istenirse yine de tanınır (yineleme).
	c.pending(n, "-id", "fatura-1").want(t, exitOK, "bu cüzdan dosyası bu kimlikle işlem imzalamadı")
	c.send(n, to, "7", "-id", "fatura-1").want(t, exitConflict, "Bu ödemeyi bu cüzdan dosyası imzalamadı (uzlaştırmayla öğrenildi)", "-repeat-of "+first).unsigned(t)

	// Kopya bir ödeme yapar; şimdi ilk dosya geridedir. Onay beklenirken kayıtlar değişirse (burada
	// aynı dosyayla ikinci bir uzlaştırma) bayat plan yazılmaz.
	third := c.pay(n, to, "4", miner)
	w.send(n, to, "1").want(t, exitError, "cüzdanın sayacı 3, düğümün bildirdiği sıradaki nonce 4").unsigned(t)
	cliReply(t, func(string) string {
		w.reconcile(n, "evet\n").want(t, exitOK, "Geçmişe aktarılacak işlemler: 1.", "  nonce 3: "+third)
		return "evet\n"
	}, "pending", "-reconcile", "-wallet", w.path, "-node", n.url()).want(t, exitError, "Geçmişe aktarılacak işlemler: 1.",
		"cüzdanın kayıtları onay beklenirken değişti", "hiçbir şey yazılmadı")
	w.reconcile(n, "").want(t, exitOK, "değiştirilecek bir şey yok")
	w.info(n).want(t, exitOK, "Cüzdanın sayacı: sıradaki nonce 4 (geçmişte 3 kayıt).")
	// İlk dosya kendi ödemesinin kimliğini bilir.
	w.pending(n, "-id", "fatura-1").want(t, exitConfirmed, "ÖDENDİ. İşlem "+first)

	// Zincirin gerisindeki düğümle (ucu 5: yalnızca ilk ödemeyi biliyor) uzlaştırma bunu söyler,
	// soru sormaz ve hiçbir şeyi değiştirmez: sayaç geri alınmaz.
	before = w.records()
	w.reconcile(stale, "evet\n").want(t, exitError, "Uzlaştırma: düğümün ucu 5, düğümün bildirdiği sıradaki nonce 2, cüzdanın sayacı 4.",
		"Düğümün zincirinin sonundan ötede duran, hâlâ zincire girebilecek kayıtlar: 2. Değiştirilmediler.", second, third,
		"düğüm zincirin gerisinde olabilir. Sayaç geri alınmadı ve cüzdan imzalamaz")
	if !w.same(before) {
		t.Fatal("gerideki düğümle uzlaştırma kayıtları değiştirdi")
	}
	if got := n.balance(to); got != 13*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
}

// Okunamayan kayıt dosyası (geçmiş ya da bekleyen işlem kaydı): hiçbir komut imzalamaz, kayıt
// kapatmaz, dosyayı değiştirmez ya da silmez; hata nedeni ve çıkış yolunu söyler.
func TestBadRecordFiles(t *testing.T) {
	n := newNode(t)
	w, stranger := newPurse(t), newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	n.fund(stranger.address)
	paid := w.pay(n, to, "7", miner, "-id", "fatura-1")
	stranger.pay(n, to, "1", miner)
	stranger.send(n, to, "2").want(t, exitOK)
	historyPath, pendingPath := wallet.HistoryPath(w.path), wallet.PendingPath(w.path)
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	history := read(historyPath)
	// commands kayıtları okuyan komutlardır.
	commands := map[string]func() result{
		"info":               func() result { return w.info(n) },
		"pending":            func() result { return w.pending(n) },
		"pending -close":     func() result { return w.pending(n, "-close") },
		"pending -id":        func() result { return w.pending(n, "-id", "fatura-1") },
		"pending -reconcile": func() result { return w.reconcile(n, "evet\n") },
		"send":               func() result { return w.send(n, to, "3") },
		"send -id":           func() result { return w.send(n, to, "7", "-id", "fatura-1") },
		"send -repeat-of":    func() result { return w.send(n, to, "7", "-repeat-of", paid) },
		"review":             func() result { return cliTTY(t, "incelendi\n", "review", "-wallet", w.path, "-to", to, "-amount", "7") },
	}
	// refused her komutun want iletisiyle reddedildiğini ve path dosyasının content olarak kaldığını denetler.
	refused := func(name, path string, content []byte, want ...string) {
		t.Helper()
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		before, pooled := w.records(), n.pooled()
		for cmd, run := range commands {
			r := run()
			if r.code != exitError || strings.Contains(r.out, "İşlem imzalandı") {
				t.Errorf("%s, %s: çıkış kodu %d\n%v", name, cmd, r.code, r)
			}
			for _, part := range want {
				if !strings.Contains(r.err, part) {
					t.Errorf("%s, %s: hata çıktısında %q yok\n%v", name, cmd, part, r)
				}
			}
		}
		if !w.same(before) || n.pooled() != pooled {
			t.Errorf("%s: kayıt dosyaları değişti ya da havuzdaki işlem sayısı %d oldu (önce %d)", name, n.pooled(), pooled)
		}
	}

	for name, content := range map[string][]byte{
		"boş dosya":             {},
		"JSON değil":            []byte("geçmiş"),
		"boş nesne":             []byte("{}"),
		"yarım dosya":           history[:len(history)/2],
		"sonuna ek":             append(bytes.Clone(history), []byte("{}")...),
		"başka cüzdanın":        read(wallet.HistoryPath(stranger.path)),
		"bekleyen işlem kaydı":  read(wallet.PendingPath(stranger.path)),
		"değiştirilmiş tek bit": flipByte(history, bytes.Index(history, []byte(paid))),
	} {
		refused("geçmiş: "+name, historyPath, content, "geçmiş dosyası geçersiz", "Cüzdan geçmiş dosyasını okuyamadığı sürece",
			"başka bir ada taşıyın (silmeyin)", "qbtc-wallet pending -reconcile -wallet <cüzdan dosyası>")
	}
	if err := os.WriteFile(historyPath, history, 0o600); err != nil {
		t.Fatal(err)
	}
	w.info(n).want(t, exitOK, "Cüzdanın sayacı: sıradaki nonce 2 (geçmişte 1 kayıt).")

	// Bekleyen işlem kaydı: önce gerçek bir kayıt, sonra bozulmuşları.
	w.send(n, to, "3").want(t, exitOK, "Nonce 2;")
	record := read(pendingPath)
	n.mine(1, miner)
	for name, content := range map[string][]byte{
		"boş dosya":      {},
		"JSON değil":     []byte("kayıt"),
		"boş nesne":      []byte("{}"),
		"yarım dosya":    record[:len(record)/2],
		"başka cüzdanın": read(wallet.PendingPath(stranger.path)),
		"geçmiş dosyası": history,
	} {
		refused("kayıt: "+name, pendingPath, content, "bekleyen işlem kaydı geçersiz", "kaydı hiçbir komut silmez")
	}
	// Kayıt yerine konunca cüzdan kaldığı yerden sürer.
	if err := os.WriteFile(pendingPath, record, 0o600); err != nil {
		t.Fatal(err)
	}
	w.pending(n, "-close").want(t, exitConfirmed)
	if got := n.balance(to); got != (7+1+2+3)*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
}

// flipByte data'nın i. baytının bir bitini değiştirir.
func flipByte(data []byte, i int) []byte {
	out := bytes.Clone(data)
	out[i] ^= 1
	return out
}

// Kayıt yazılamıyorsa (dolu disk, yazılamayan dizin): bekleyen işlem kaydı yazılamadan işlem
// gönderilmez; geçmiş yazılamadan kayıt kapatılmaz ve sayaç ilerlemez.
func TestRecordsUnwritable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("yönetici dizin izinlerine takılmaz")
	}
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	dir := filepath.Dir(w.path)
	pendingPath, historyPath := wallet.PendingPath(w.path), wallet.HistoryPath(w.path)
	writable := func(on bool) {
		t.Helper()
		mode := os.FileMode(0o500)
		if on {
			mode = 0o700
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })

	// Bekleyen işlem kaydı yazılamıyor: imzalanan işlem düğüme gönderilmez.
	writable(false)
	w.send(n, to, "7").want(t, exitError, "hiçbir şey gönderilmedi").unsigned(t)
	if n.pooled() != 0 || fileExists(t, pendingPath) {
		t.Fatalf("kaydı yazılamayan işlem gönderildi: havuzda %d işlem", n.pooled())
	}
	writable(true)
	w.send(n, to, "7").want(t, exitOK, "Nonce 1;")
	n.mine(1, miner)

	// Geçmiş yazılamıyor: kayıt kapatılmaz, sonuç yeniden sorulabilir, yeni işlem imzalanmaz.
	writable(false)
	for i := 0; i < 2; i++ {
		w.pending(n, "-close").want(t, exitError, "Durum: ONAYLANDI.", "kayıt kapatılmadı")
	}
	if !fileExists(t, pendingPath) || fileExists(t, historyPath) {
		t.Fatal("geçmişi yazılamayan kayıt kapatıldı")
	}
	w.pending(n).want(t, exitConfirmed, "Kayıt duruyor")
	w.send(n, to, "3").want(t, exitOpen, "Yeni işlem imzalanmadı").unsigned(t)
	writable(true)
	w.pending(n, "-close").want(t, exitConfirmed)
	w.info(n).want(t, exitOK, "Cüzdanın sayacı: sıradaki nonce 2 (geçmişte 1 kayıt).")

	// Gözden geçirme işareti yazılamıyor: review hata verir, geçmiş değişmez ve kimlikli istek durmaya
	// devam eder. Dizin yazılabilir olunca işaret konur.
	writable(false)
	before := w.records()
	cliTTY(t, "incelendi\n", "review", "-wallet", w.path, "-to", to, "-amount", "7").want(t, exitError, reviewPrompt, "işaret yazılamadı ya da yazıldığı doğrulanamadı").
		lacks(t, "İşaretlendi")
	if !w.same(before) {
		t.Fatal("yazılamayan işaret geçmişi değiştirdi")
	}
	writable(true)
	w.send(n, to, "7", "-id", "fatura-1").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 1)).unsigned(t)
	cliTTY(t, "incelendi\n", "review", "-wallet", w.path, "-to", to, "-amount", "7").want(t, exitOK, "İşaretlendi: 1 ödeme gözden geçirildi sayılır.")

	// Uzlaştırmanın sonucu yazılamıyor: kopyanın geçmişi oluşmaz, kopya imzalamaz.
	c := w.copy()
	cdir := filepath.Dir(c.path)
	if err := os.Chmod(cdir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(cdir, 0o700) })
	c.reconcile(n, "evet\n").want(t, exitError, "Geçmişe aktarılacak işlemler: 1.", "uzlaştırma tamamlanmadı, komutu yeniden verin")
	if fileExists(t, wallet.HistoryPath(c.path)) {
		t.Fatal("yazılamayan uzlaştırma geçmiş dosyası bıraktı")
	}
	c.send(n, to, "3").want(t, exitError, "hiçbir şey imzalanmadı").unsigned(t)
	if n.pooled() != 0 || n.balance(to) != 7*core.Coin {
		t.Fatalf("havuzda %d işlem, alıcının bakiyesi %d", n.pooled(), n.balance(to))
	}
}

// Cüzdan dosyasının kilidi başka bir komuttayken kayıtları okuyup değiştiren komutlar çalışmaz;
// yalnızca okuyan komutlar (info, address) çalışır.
func TestWalletLocked(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	w.pay(n, to, "7", miner, "-id", "fatura-1")
	w.send(n, to, "2").want(t, exitOK)

	held, err := wallet.Lock(w.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	before := w.records()
	for name, r := range map[string]result{
		"send":               w.send(n, to, "3"),
		"send -id":           w.send(n, to, "7", "-id", "fatura-1"),
		"pending":            w.pending(n),
		"pending -close":     w.pending(n, "-close"),
		"pending -id":        w.pending(n, "-id", "fatura-1"),
		"pending -reconcile": w.reconcile(n, "evet\n"),
		"review":             cliTTY(t, "incelendi\n", "review", "-wallet", w.path, "-to", to, "-amount", "7"),
	} {
		if r.code != exitError || !strings.Contains(r.err, "cüzdan dosyasını şu anda başka bir qbtc-wallet komutu kullanıyor") || r.out != "" {
			t.Errorf("%s: kilitliyken beklenen hata verilmedi:\n%v", name, r)
		}
	}
	if !w.same(before) || n.pooled() != 1 {
		t.Fatalf("kilitliyken kayıtlar değişti ya da havuzda %d işlem var", n.pooled())
	}
	w.info(n).want(t, exitOK, "Durum: AÇIK.")
	cli(t, "", "address", "-wallet", w.path).want(t, exitOK, w.address)

	held.Unlock()
	w.pending(n).want(t, exitOpen, "Durum: AÇIK.")
}

// Yeni cüzdan dosyasının yolunda önceki bir cüzdandan kalmış kayıt dosyaları varsa new ve restore
// uyarır. Başka bir cüzdanın kayıtlarıyla hiçbir komut çalışmaz ve onları silmez; aynı cüzdan o
// yola geri getirilirse kayıtlarını kullanır.
func TestLeftoverRecords(t *testing.T) {
	n := newNode(t)
	old := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(old.address)
	old.pay(n, to, "7", miner)
	old.send(n, to, "1").want(t, exitOK)
	pendingPath, historyPath := wallet.PendingPath(old.path), wallet.HistoryPath(old.path)
	before := old.records()
	const left = " zaten var: bu yolda daha önce duran bir cüzdandan kalmış."

	// Eski cüzdan dosyası silinir, kayıtları kalır; aynı yola yeni bir cüzdan kurulur.
	if err := os.Remove(old.path); err != nil {
		t.Fatal(err)
	}
	r := cli(t, "", "new", "-wallet", old.path, "-network", "regtest", "-password-file", old.pass, "-skip-backup-check").want(t, exitOK, "Cüzdan hazır",
		"uyarı: "+pendingPath+left, "uyarı: "+historyPath+left, "başka bir cüzdana aitse send ve pending hata verir, o zaman dosyayı başka bir ada taşıyın")
	fresh := &purse{t, old.path, old.pass, strings.TrimSpace(cli(t, "", "address", "-wallet", old.path).want(t, exitOK).out), codeIn(t, r.out)}
	if fresh.address == old.address {
		t.Fatal("yeni cüzdan eskisiyle aynı adresi taşıyor")
	}
	for name, r := range map[string]result{
		"info":           fresh.info(n),
		"pending":        fresh.pending(n),
		"pending -close": fresh.pending(n, "-close"),
		"send":           fresh.send(n, to, "3"),
		"uzlaştırma":     fresh.reconcile(n, "evet\n"),
	} {
		if r.code != exitError || !strings.Contains(r.err, "geçersiz") || strings.Contains(r.out, "İşlem imzalandı") {
			t.Errorf("%s: başka cüzdanın kayıtlarıyla beklenen hata verilmedi:\n%v", name, r)
		}
	}
	if !old.same(before) || n.pooled() != 1 {
		t.Fatalf("başka cüzdanın kayıtları değişti ya da havuzda %d işlem var", n.pooled())
	}

	// Eski cüzdan aynı yola geri getirilir: uyarı yine yazılır, kayıtlar onundur ve kullanılır.
	if err := os.Remove(old.path); err != nil {
		t.Fatal(err)
	}
	cli(t, old.code+"\n", "restore", "-wallet", old.path, "-password-file", old.pass).want(t, exitOK, "Cüzdan geri getirildi",
		"uyarı: "+pendingPath+left, "uyarı: "+historyPath+left, "Bu cüzdana aitse kullanılır")
	old.pending(n).want(t, exitOpen, "Durum: AÇIK.")
	n.mine(1, miner)
	old.pending(n, "-close").want(t, exitConfirmed)
	old.info(n).want(t, exitOK, "Cüzdanın sayacı: sıradaki nonce 3 (geçmişte 2 kayıt).")
	// Kayıt dosyası kalmamış yolda uyarı yazılmaz.
	clean := newPurse(t)
	if r := cli(t, clean.code+"\n", "restore", "-wallet", filepath.Join(t.TempDir(), "temiz.json"), "-password-file", clean.pass).want(t, exitOK); strings.Contains(r.err, "uyarı") {
		t.Fatalf("kayıt dosyası olmayan yolda uyarı:\n%v", r)
	}
}

// Sığ bir reorg, kaydı kapatılmış bir ödemenin yerine cüzdanın başka bir kopyasının ödemesini koyar
// ve bu dosyanın sonraki işlemi onun üstünde onaylanır: cüzdanın sayacı düğümün sıradaki nonce'unu
// tutar, ama geçmiş zincirdeki ödemeleri açıklamaz. Cüzdan imzalamaz; uzlaştırma kopyanın ödemesini
// öğretir ve o ödemenin aynısı artık yinelemedir.
func TestReorgSwapsPayment(t *testing.T) {
	n, other := newNode(t), newNode(t)
	w := newPurse(t)
	to, elsewhere, miner := newAddress(t), newAddress(t), newAddress(t)
	n.fund(w.address)
	other.follow(n, 1, n.tip())
	c := w.copy()
	pendingPath := wallet.PendingPath(w.path)

	// Bu dosyanın ödemesi cüzdanın düğümünde onaylanır ve kaydı kapatılır.
	lost := w.pay(n, elsewhere, "3", miner, "-id", "fatura-s")
	// Kopya aynı nonce ile öteki kolda ödeme yapar: alıcıya 4 KUANTBTC.
	theirs := txidOf(t, c.send(other, to, "4").want(t, exitOK, "Nonce 1;"))
	other.mine(1, miner)
	// Bu dosyanın sonraki ödemesi (aynı alıcıya aynı tutar, kendi istek kimliğiyle) iki kola da ulaşır
	// ve öteki kolda kopyanın ödemesinin üstünde onaylanır.
	w.send(n, to, "4", "-id", "fatura-t").want(t, exitOK, "Nonce 2;")
	n.relay(other)
	other.mine(2, miner)
	// Cüzdanın düğümü öteki kola geçer (iki blokluk reorg): ilk ödeme zincirden düşer.
	n.follow(other, 5, other.tip())
	if n.balance(elsewhere) != 0 || n.balance(to) != 8*core.Coin {
		t.Fatalf("reorg kurulamadı: bakiyeler %d ve %d", n.balance(elsewhere), n.balance(to))
	}
	w.pending(n, "-close").want(t, exitConfirmed, "Durum: ONAYLANDI. 6 yüksekliğindeki blokta")

	// Sayaç (3) düğümün sıradaki nonce'unu tutuyor; geçmiş ise 1. nonce'u harcayan işlemi bilmiyor.
	// Cüzdan bunu söyler, kayıt açmaz ve imzalamaz: aynı alıcıya aynı tutarda yeni bir istek, bu dosyanın
	// bildiği son ödemeden (kimlikli, ayrı bir ödeme) farklıdır; kopyanınkini ise dosya bilmiyor.
	const unexplained = "geçmiş düğümün zincirindeki son işlemleri açıklamıyor: "
	stale := "geçmişte 5 yüksekliğinde onaylandı yazan " + lost + " işlemi (nonce 1) düğümün zincirinde yok, düğüm ise o nonce'u harcanmış sayıyor"
	w.info(n).want(t, exitOK, "Cüzdanın sayacı: sıradaki nonce 3 (geçmişte 2 kayıt).", "Açık işlem yok.", "DİKKAT: "+unexplained+stale,
		"send bu durumda imzalamaz.", "qbtc-wallet pending -reconcile -wallet "+w.path)
	w.pending(n).want(t, exitOK, "Açık işlem yok.", "DİKKAT: "+unexplained+stale, "qbtc-wallet pending -reconcile -wallet "+w.path).lacks(t, "yeniden açıldı")
	w.send(n, to, "4", "-id", "fatura-y").want(t, exitError, "hiçbir şey imzalanmadı: "+unexplained+stale,
		"qbtc-wallet pending -reconcile -wallet <cüzdan dosyası>").unsigned(t)
	w.send(n, elsewhere, "1").want(t, exitError, "hiçbir şey imzalanmadı: "+unexplained+stale).unsigned(t)
	// Zincirden düşen ödemenin isteği için ne "ödendi" ne "ödenmedi" denir.
	const unsure = "istek kimliğinin sonucu belirsiz"
	w.pending(n, "-id", "fatura-s").want(t, exitError, unsure, lost)
	w.send(n, elsewhere, "3", "-id", "fatura-s").want(t, exitError, unsure).unsigned(t)
	if n.pooled() != 0 || fileExists(t, pendingPath) {
		t.Fatalf("havuzda %d işlem ya da bekleyen işlem kaydı var", n.pooled())
	}

	// Uzlaştırma kopyanın ödemesini içe aktarır; yeri değişen kayıt, süresi dolana kadar bekletilir.
	w.reconcile(n, "evet\n").want(t, exitOK, "Geçmişe aktarılacak işlemler: 1.", "  nonce 1: "+theirs, "Bekletilen kayıtlar: 1.", lost,
		"zincirde yerinde: "+theirs, "Geçmiş güncellendi. Cüzdanın sayacı: sıradaki nonce 3.")
	w.info(n).want(t, exitOK, "Açık işlem yok.").lacks(t, "DİKKAT")
	w.pending(n, "-id", "fatura-s").want(t, exitError, unsure, lost)
	// Kopyanın ödemesi artık bilinen en yeni ödemedir (bu dosya onu, kendi kimlikli ödemesinden sonra
	// öğrendi): aynısı yeni bir kimlikle istense de kendiliğinden imzalanmaz.
	w.send(n, to, "4", "-id", "fatura-y").want(t, exitConflict, "Bu ödemeyi bu cüzdan dosyası imzalamadı (uzlaştırmayla öğrenildi)", "-repeat-of "+theirs).unsigned(t)
	w.send(n, to, "4").want(t, exitConflict, "-repeat-of "+theirs).unsigned(t)
	if n.pooled() != 0 || n.balance(to) != 8*core.Coin {
		t.Fatalf("reddedilen isteklerden sonra havuzda %d işlem, alıcının bakiyesi %d", n.pooled(), n.balance(to))
	}
	// Bilerek yinelenirse imzalanır.
	w.pay(n, to, "4", miner, "-id", "fatura-y", "-repeat-of", theirs)
	if n.balance(to) != 12*core.Coin || n.balance(elsewhere) != 0 {
		t.Fatalf("alıcıların bakiyeleri %d ve %d", n.balance(to), n.balance(elsewhere))
	}
}

// Reorg, özet gösterildikten sonra, onay beklenirken olursa da imzalanmaz: sayacın altındaki
// kesinleşmemiş kayıtlar imzadan hemen önce düğüme yeniden sorulur.
func TestReorgWhileAsking(t *testing.T) {
	n, other := newNode(t), newNode(t)
	w := newPurse(t)
	to, elsewhere, miner := newAddress(t), newAddress(t), newAddress(t)
	n.fund(w.address)
	other.follow(n, 1, n.tip())
	c := w.copy()
	lost := w.pay(n, elsewhere, "3", miner)
	c.send(other, to, "4").want(t, exitOK, "Nonce 1;")
	other.mine(1, miner)
	// Bu dosyanın sonraki ödemesi iki kolda da onaylanır; kaydı kapatılır.
	w.send(n, elsewhere, "1").want(t, exitOK, "Nonce 2;")
	n.relay(other)
	n.mine(1, miner)
	other.mine(2, miner)
	w.pending(n, "-close").want(t, exitConfirmed)
	w.info(n).want(t, exitOK, "Açık işlem yok.").lacks(t, "DİKKAT")

	// Özet hazırlanırken geçmiş zinciri açıklıyor; onay beklenirken düğüm öteki kola geçiyor.
	r := w.ask(n, func() string {
		n.follow(other, 5, other.tip())
		return "evet\n"
	}, to, "4").want(t, exitError, "Gönderim özeti", "Nonce 3;", "hiçbir şey gönderilmedi: geçmiş düğümün zincirindeki son işlemleri açıklamıyor",
		"geçmişte 5 yüksekliğinde onaylandı yazan "+lost+" işlemi (nonce 1) düğümün zincirinde yok", "qbtc-wallet pending -reconcile -wallet <cüzdan dosyası>").unsigned(t)
	if !strings.Contains(r.err, "Göndermek için evet yazın") {
		t.Fatalf("onay sorulmadı:\n%v", r)
	}
	if n.pooled() != 0 || fileExists(t, wallet.PendingPath(w.path)) || n.balance(to) != 4*core.Coin || n.balance(elsewhere) != core.Coin {
		t.Fatalf("havuzda %d işlem, alıcıların bakiyeleri %d ve %d ya da kayıt var", n.pooled(), n.balance(to), n.balance(elsewhere))
	}
}

// Sığ bir reorg cüzdanın kapattığı son ödemenin yerine başka bir kopyanın ödemesini koyarsa kayıt
// yeniden açılmaz (işlem artık gönderilemez; açık kayıt cüzdanı süresi dolana kadar kilitlerdi) ve
// cüzdan imzalamaz. Denemesi süresi dolmuş bir isteği soran betiğe "ödenmedi" denmez: kopyanın
// ödemesi o isteğin ödemesi olabilir. Uzlaştırma, önce başka komutlar denense de denenmese de aynı
// yere varır.
func TestReorgSwapsLastPayment(t *testing.T) {
	for name, probe := range map[string]bool{"önce pending ve send": true, "doğrudan uzlaştırma": false} {
		t.Run(name, func(t *testing.T) {
			n, other := newNode(t), newNode(t)
			w := newPurse(t)
			to, elsewhere, miner := newAddress(t), newAddress(t), newAddress(t)
			n.fund(w.address)
			const id = "fatura-1"
			pendingPath := wallet.PendingPath(w.path)

			// İstek imzalanır, onaylanmadan süresi dolar ve kaydı kapatılır: betiğe göre "ödenmedi".
			w.send(n, to, "4", "-id", id, "-lifetime", "120").want(t, exitOK, "Nonce 1;")
			n.idle(127, miner)
			w.pending(n, "-id", id, "-close").want(t, exitExpired, "ÖDENMEDİ. 1 deneme sonuçsuz kaldı; sonuncusu yukarıdaki işlem.", "Kayıt kapatılıyor")
			other.follow(n, 1, n.tip())
			c := w.copy()
			// Başka bir ödeme cüzdanın düğümünde onaylanır; kopya ise isteğin ödemesini öteki kolda yapar ve
			// cüzdanın düğümü o kola geçer.
			lost := w.pay(n, elsewhere, "3", miner)
			height := n.tip()
			theirs := txidOf(t, c.send(other, to, "4").want(t, exitOK, "Nonce 1;"))
			other.mine(2, miner)
			n.follow(other, height, other.tip())
			if n.balance(elsewhere) != 0 || n.balance(to) != 4*core.Coin {
				t.Fatalf("reorg kurulamadı: bakiyeler %d ve %d", n.balance(elsewhere), n.balance(to))
			}

			if probe {
				stale := fmt.Sprintf("geçmişte %d yüksekliğinde onaylandı yazan %s işlemi (nonce 1) düğümün zincirinde yok", height, lost)
				w.pending(n).want(t, exitOK, "Açık işlem yok.", "DİKKAT: geçmiş düğümün zincirindeki son işlemleri açıklamıyor: "+stale).lacks(t, "yeniden açıldı")
				w.pending(n, "-id", id).want(t, exitError, `ama cüzdan bu istek için "ödenmedi" diyemiyor: geçmiş düğümün zincirindeki son işlemleri açıklamıyor: `+stale,
					"qbtc-wallet pending -reconcile -wallet <cüzdan dosyası>").lacks(t, "ÖDENMEDİ")
				w.send(n, to, "4", "-id", id).want(t, exitError, "hiçbir şey imzalanmadı", stale).lacks(t, "yeniden açıldı").unsigned(t)
				if n.pooled() != 0 || fileExists(t, pendingPath) {
					t.Fatalf("havuzda %d işlem ya da bekleyen işlem kaydı var", n.pooled())
				}
			}

			w.reconcile(n, "evet\n").want(t, exitOK, "Geçmişe aktarılacak işlemler: 1.", "  nonce 1: "+theirs, "Bekletilen kayıtlar: 1.", lost)
			// Kopyanın ödemesi isteğin denemesinin nonce'unu harcadı: istek için "ödenmedi" denmez ve yeni
			// deneme kendiliğinden imzalanmaz.
			const elsewhereText = "nonce'unu aynı alıcıya aynı tutarı ödeyen başka bir işlem"
			w.pending(n, "-id", id).want(t, exitError, elsewhereText, theirs, "Alıcıyla doğrulayın").lacks(t, "ÖDENMEDİ")
			w.send(n, to, "4", "-id", id).want(t, exitConflict, elsewhereText, "-repeat-of "+theirs).unsigned(t)
			w.send(n, to, "4").want(t, exitConflict, "-repeat-of "+theirs).unsigned(t)
			w.info(n).want(t, exitOK, "Cüzdanın sayacı: sıradaki nonce 2 (geçmişte 3 kayıt).", "Açık işlem yok.").lacks(t, "DİKKAT")
			if n.pooled() != 0 || fileExists(t, pendingPath) || n.balance(to) != 4*core.Coin {
				t.Fatalf("havuzda %d işlem, alıcının bakiyesi %d: ödeme bir kez yapılmalıydı", n.pooled(), n.balance(to))
			}
		})
	}
}

// Onaylandı diye kapatılan ödemeyi zincirinde taşımayan, ama o yüksekliğe varmış bir düğümle (sığ
// reorg sonrası ya da zincirin başka bir kolundaki düğüm): işlem yeniden gönderilebildiği için kaydı
// yeniden açılır, aynı imzalı işlem düğüme yeniden gönderilir ve işlem yeniden sonuçlanana kadar
// cüzdan imzalamaz. Kapatılmış son kayıt o işlem olmasa da (ardından bir ödemenin süresi dolmuş).
func TestDroppedPaymentReopens(t *testing.T) {
	for name, later := range map[string]bool{"son kayıt": false, "önceki kayıt": true} {
		t.Run(name, func(t *testing.T) {
			n, other := newNode(t), newNode(t)
			w := newPurse(t)
			to, miner := newAddress(t), newAddress(t)
			n.fund(w.address)
			other.follow(n, 1, n.tip())
			pendingPath := wallet.PendingPath(w.path)
			paid := w.pay(n, to, "7", miner)
			which := "Kapatılmış son işlemin"
			if later {
				w.send(n, to, "2", "-lifetime", "120").want(t, exitOK, "Nonce 2;")
				n.idle(127, miner)
				w.pending(n, "-close").want(t, exitExpired)
				which = "Kapatılmış bir işlemin (son kapatılandan önceki)"
			}
			// Öteki düğüm ödemenin bloğunun yüksekliğini, ödemeyi taşımayan bloklarla geçmiştir.
			other.idle(3, miner)

			w.send(other, to, "3").want(t, exitOpen, which+" kaydı yeniden açıldı: geçmişte onaylandı yazıyor, düğüm ise işlemi zincirinde göstermiyor",
				"İşlem yeniden sonuçlanıp kaydı kapatılana kadar cüzdan yeni işlem imzalamaz", paid, "Durum: AÇIK.",
				"Aynı işlem düğüme yeniden gönderildi ve havuza alındı.", "Yeni işlem imzalanmadı").unsigned(t)
			if other.pooled() != 1 || !fileExists(t, pendingPath) {
				t.Fatalf("kayıt yeniden açılmadı ya da öteki düğümün havuzunda %d işlem var", other.pooled())
			}
			// Açılan kayıt olağan kayıttır: izlenir, sonuçlanınca -close ile kapatılır.
			w.pending(other).want(t, exitOpen, "Durum: AÇIK.").lacks(t, "yeniden açıldı")
			other.mine(1, miner)
			w.pending(other, "-close").want(t, exitConfirmed, "Durum: ONAYLANDI. 8 yüksekliğindeki blokta")
			w.info(other).want(t, exitOK, "Cüzdanın sayacı: sıradaki nonce 2", "ONAYLANDI (8 yüksekliğindeki blokta)", "Açık işlem yok.").lacks(t, "DİKKAT")
			// Ödeme bir kez yapıldı; cüzdan kaldığı yerden sürer.
			w.send(other, to, "7").want(t, exitConflict, "-repeat-of "+paid).unsigned(t)
			w.send(other, to, "3").want(t, exitOK, "Nonce 2;")
			if other.pooled() != 1 || other.balance(to) != 7*core.Coin {
				t.Fatalf("öteki düğümün havuzunda %d işlem, alıcının bakiyesi %d", other.pooled(), other.balance(to))
			}
		})
	}
}

// settledOf cüzdanın geçmiş dosyasındaki kesinleşme sınırıdır (settled_nonce).
func settledOf(t *testing.T, w *purse) uint64 {
	t.Helper()
	data, err := os.ReadFile(wallet.HistoryPath(w.path))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		SettledNonce uint64 `json:"settled_nonce"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	return f.SettledNonce
}

// Kesinleşme sınırı: ExpiryDepth'ten fazla onay almış ödemeler, bir kayıt kapatılırken ya da
// uzlaştırmada kesinleşmiş diye işaretlenir ve sonraki imzalardan önce düğüme yeniden sorulmaz.
func TestSettledNonceAdvances(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	// queried bir komutun düğüme sorduğu işlemlerin kimlikleridir.
	var mu sync.Mutex
	queried := map[string]bool{}
	watch := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/transaction" {
				mu.Lock()
				queried[r.URL.Query().Get("id")] = true
				mu.Unlock()
			}
			next.ServeHTTP(rw, r)
		})
	}
	want := func(when string, settled uint64) {
		t.Helper()
		if got := settledOf(t, w); got != settled {
			t.Fatalf("%s: kesinleşme sınırı %d, %d bekleniyordu", when, got, settled)
		}
	}

	first := w.pay(n, to, "1", miner)
	second := w.pay(n, to, "2", miner)
	want("az onaylı iki ödeme", 1)
	// İki ödeme de ExpiryDepth'ten fazla onay alır; sınır, sonraki kayıt kapatılırken ilerler.
	n.idle(wallet.ExpiryDepth, miner)
	third := w.pay(n, to, "3", miner)
	want("derindeki iki ödemeden sonraki kapanış", 3)
	// Kesinleşmiş ödemeler imzadan önce düğüme yeniden sorulmaz; kesinleşmemiş olan sorulur.
	cli(t, "", "send", "-wallet", w.path, "-node", n.url(watch), "-password-file", w.pass, "-to", to, "-amount", "4", "-yes").want(t, exitOK, "Nonce 4;")
	mu.Lock()
	if queried[first] || queried[second] || !queried[third] {
		t.Fatalf("imzadan önce sorulan işlemler: %v", queried)
	}
	mu.Unlock()
	// Kapatılan işlemin kendisi de derindeyse ve altındakilerin hepsi kesinleşmişse sınır onu da geçer.
	n.mine(1, miner)
	n.idle(wallet.ExpiryDepth, miner)
	w.pending(n, "-close").want(t, exitConfirmed)
	want("derindeki işlemin kapanışı", 5)

	// Uzlaştırma, değiştirecek başka bir şey olmasa da gözlediği sınırı sormadan yazar; kayıtlar değişmez.
	w.pay(n, to, "5", miner)
	want("az onaylı ödeme", 5)
	n.idle(wallet.ExpiryDepth, miner)
	w.reconcile(n, "").want(t, exitOK, "Cüzdanın geçmişi düğümün zinciriyle uyumlu; değiştirilecek bir şey yok.")
	want("uzlaştırma", 6)
	w.info(n).want(t, exitOK, "Cüzdanın sayacı: sıradaki nonce 6 (geçmişte 5 kayıt).", "Açık işlem yok.").lacks(t, "DİKKAT")
	// Sınır yerindeyse uzlaştırma dosyayı yeniden yazmaz.
	before := w.records()
	w.reconcile(n, "").want(t, exitOK, "değiştirilecek bir şey yok")
	if !w.same(before) {
		t.Fatal("uyumlu cüzdanda uzlaştırma kayıtları değiştirdi")
	}
}

// pending -id "ödenmedi" (5) derse betik aynı kimlikle yeniden gönderir. Bu yüzden 5 yalnızca
// send -id şimdi yeni bir deneme imzalayacaksa söylenir; değilse komut nedenini söyler ve 5 dönmez.
func TestPendingIDUnpaid(t *testing.T) {
	n := newNode(t)
	to, other, miner := newAddress(t), newAddress(t), newAddress(t)
	const unsure = `ama cüzdan bu istek için "ödenmedi" diyemiyor: `

	// Aynı alıcıya aynı tutarda kimliksiz bir ödeme varken (istek, o ödeme bilerek yinelenerek
	// imzalanmıştı): denemenin süresi dolunca istek için "ödenmedi" denmez; kayıt yine kapatılır.
	w := newPurse(t)
	n.fund(w.address)
	plain := w.pay(n, to, "2", miner)
	sent := txidOf(t, w.send(n, to, "2", "-id", "fatura-1", "-repeat-of", plain, "-lifetime", "120").want(t, exitOK, "Nonce 2;"))
	n.idle(127, miner)
	const same = "aynı alıcıya aynı tutarda bir ödeme yapılmış görünüyor"
	w.pending(n, "-id", "fatura-1").want(t, exitError, "Durum: SÜRESİ DOLDU.", unsure+same, plain, "Kayıt duruyor").lacks(t, "ÖDENMEDİ")
	if !fileExists(t, wallet.PendingPath(w.path)) {
		t.Fatal("-close verilmeden kayıt kapatıldı")
	}
	r := w.pending(n, "-id", "fatura-1", "-close").want(t, exitError, "Durum: SÜRESİ DOLDU.", unsure+same,
		"Kayıt kapatılıyor (işlemin süresi doldu; bildirilen hata isteğin sonucuyla ilgili)").lacks(t, "ÖDENMEDİ", "hata vermeden biterse")
	if fileExists(t, wallet.PendingPath(w.path)) {
		t.Fatalf("süresi dolan işlemin kaydı kapatılmadı:\n%v", r)
	}
	w.pending(n, "-id", "fatura-1").want(t, exitError, unsure+same, plain).lacks(t, "ÖDENMEDİ")
	w.send(n, to, "2", "-id", "fatura-1").want(t, exitConflict, "-repeat-of "+plain).unsigned(t)
	// İşlemin kendi sonucu değişmez: geçmişte süresi dolmuş yazar.
	w.info(n).want(t, exitOK, sent, "SÜRESİ DOLDU (ödeme yapılmadı)", "Açık işlem yok.")

	// Kimliksiz aynı ödeme yokken denemesi süresi dolan istek "ödenmedi"dir.
	v := newPurse(t)
	n.fund(v.address)
	v.send(n, to, "3", "-id", "fatura-2", "-lifetime", "120").want(t, exitOK, "Nonce 1;")
	n.idle(127, miner)
	v.pending(n, "-id", "fatura-2", "-close").want(t, exitExpired, "ÖDENMEDİ. 1 deneme sonuçsuz kaldı; sonuncusu yukarıdaki işlem.", "Kayıt kapatılıyor")
	v.pending(n, "-id", "fatura-2").want(t, exitExpired, "ÖDENMEDİ. 1 deneme sonuçsuz kaldı; sonuncusu:")
	// Cüzdanda başka bir işlemin kaydı dururken yeni deneme imzalanmaz: "ödenmedi" denmez.
	open := txidOf(t, v.send(n, other, "1").want(t, exitOK, "Nonce 1;"))
	v.pending(n, "-id", "fatura-2").want(t, exitError, "Cüzdanın kapatılmamış kaydı başka bir işleme ait ("+open+")",
		unsure+"cüzdanda başka bir işlemin ("+open+") kaydı duruyor", "O kayıt kapatıldıktan sonra yeniden sorun").lacks(t, "ÖDENMEDİ")
	n.mine(1, miner)
	v.pending(n, "-close").want(t, exitConfirmed)
	v.pending(n, "-id", "fatura-2").want(t, exitExpired, "ÖDENMEDİ")
	// Düğümün havuzunda bu adresten bir işlem beklerken (cüzdanın başka bir kopyası göndermiş): 3.
	c := v.copy()
	c.reconcile(n, "evet\n").want(t, exitOK, "Geçmişe aktarılacak işlemler: 1.")
	c.send(n, other, "2").want(t, exitOK, "Nonce 2;")
	v.pending(n, "-id", "fatura-2").want(t, exitOpen, "İstek kimliği fatura-2: denemeleri sonuçsuz kaldı, ama düğümün havuzunda bu adresten bir işlem bekliyor.",
		"Açık işlem: düğümün havuzunda bu adresten giden bir işlem bekliyor").lacks(t, "ÖDENMEDİ")
	// Kopyanın işlemi onaylanır: sayaç düğümün sıradaki nonce'unu tutmaz, yeni deneme imzalanmaz.
	n.mine(1, miner)
	v.pending(n, "-id", "fatura-2").want(t, exitError, unsure+"cüzdanın sayacı düğümün bildirdiği sıradaki nonce'u tutmuyor",
		"cüzdanın sayacı 2, düğümün bildirdiği sıradaki nonce 3", "qbtc-wallet pending -reconcile -wallet <cüzdan dosyası>").lacks(t, "ÖDENMEDİ")
	// Uzlaştırmadan sonra istek yine "ödenmedi"dir ve aynı kimlikle yeni deneme imzalanır.
	v.reconcile(n, "evet\n").want(t, exitOK, "Geçmişe aktarılacak işlemler: 1.")
	v.pending(n, "-id", "fatura-2").want(t, exitExpired, "ÖDENMEDİ")
	v.send(n, to, "3", "-id", "fatura-2").want(t, exitOK, "önceki 1 deneme sonuçsuz kaldı (ödeme yapılmadı); yeni deneme hazırlanıyor", "Nonce 3;")
	n.mine(1, miner)
	v.pending(n, "-id", "fatura-2", "-close").want(t, exitConfirmed, "Durum: ONAYLANDI.")
	v.pending(n, "-id", "fatura-2").want(t, exitConfirmed, "ÖDENDİ")
	if got := n.balance(to); got != (2+3)*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
}

// Geçmiş dosyası sınıra (wallet.HistoryLimit kayıt) yaklaşınca send uyarır, sınıra varınca imzalamaz;
// sonuçlanan işlemin kaydı sınırda da kapatılır ve duran kayıtlar sorulabilir. Yeni deneme
// imzalanamayacakken pending -id "ödenmedi" (5) demez.
func TestHistoryRoom(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	w.pay(n, to, "1", miner)
	w.send(n, to, "2", "-id", "fatura-2", "-lifetime", "120").want(t, exitOK, "Nonce 2;")
	n.idle(127, miner)
	w.pending(n, "-close").want(t, exitExpired)
	w.pending(n, "-id", "fatura-2").want(t, exitExpired, "ÖDENMEDİ")
	const unsure = `ama cüzdan bu istek için "ödenmedi" diyemiyor: `
	historyPath := wallet.HistoryPath(w.path)
	// grow geçmişi, süresi dolmuş ikinci işlemin kaydının kopyalarıyla (başka işlem kimlikleri, istek
	// kimliği yok) count kayda çıkarır: sayaç ve düğümle uyum değişmez.
	grow := func(count int) {
		t.Helper()
		data, err := os.ReadFile(historyPath)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		records := m["records"].([]any)
		for i := len(records); i < count; i++ {
			c := maps.Clone(records[1].(map[string]any))
			c["txid"] = fmt.Sprintf("%064x", i)
			delete(c, "request_id")
			records = append(records, c)
		}
		m["records"] = records
		out, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(historyPath, out, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const warn = "uyarı: geçmiş dosyasında"
	decline := func() string { return "hayır\n" }

	grow(wallet.HistoryWarn - 1)
	w.ask(n, decline, to, "3").want(t, exitError, "Nonce 2;", "Vazgeçildi").lacks(t, warn)
	grow(wallet.HistoryWarn)
	w.ask(n, decline, to, "3").want(t, exitError, fmt.Sprintf("%s %d kayıt var, sınır %d.", warn, wallet.HistoryWarn, wallet.HistoryLimit), "Vazgeçildi")
	grow(wallet.HistoryLimit - 2)
	w.send(n, to, "3").want(t, exitOK, warn, "Nonce 2;")
	n.mine(1, miner)
	w.pending(n, "-close").want(t, exitConfirmed)
	w.pending(n, "-id", "fatura-2").want(t, exitExpired, "ÖDENMEDİ")
	// Sınırın bir altında imzalanır; sonuçlanan işlemin kaydı kapatılınca geçmiş dolar. İşlemin süresi
	// dolar: kaydı kapatılınca geçmişte yeni denemeye yer kalmayacağından istek için "ödenmedi" denmez.
	w.send(n, to, "5", "-id", "fatura-3", "-lifetime", "120").want(t, exitOK, warn, "Nonce 3;")
	n.idle(127, miner)
	full := fmt.Sprintf("geçmiş dosyası dolu: %d kayıt var, sınır %d", wallet.HistoryLimit, wallet.HistoryLimit)
	closing := fmt.Sprintf("geçmiş dosyası dolu (kapatılacak kayıtla birlikte): %d kayıt var, sınır %d", wallet.HistoryLimit-1, wallet.HistoryLimit)
	w.pending(n, "-id", "fatura-3").want(t, exitError, "Durum: SÜRESİ DOLDU.", unsure+closing, "Kayıt duruyor").lacks(t, "ÖDENMEDİ")
	w.pending(n, "-id", "fatura-3", "-close").want(t, exitError, unsure+closing, "Kayıt kapatılıyor").lacks(t, "ÖDENMEDİ")
	w.info(n).want(t, exitOK, fmt.Sprintf("Cüzdanın sayacı: sıradaki nonce 3 (geçmişte %d kayıt).", wallet.HistoryLimit))
	w.send(n, to, "4").want(t, exitError, full).unsigned(t)
	// Dolu geçmişle yeni deneme imzalanmaz: sonuçsuz kalan istekler için "ödenmedi" denmez.
	for _, id := range []string{"fatura-2", "fatura-3"} {
		w.pending(n, "-id", id).want(t, exitError, unsure+full).lacks(t, "ÖDENMEDİ")
	}
	w.send(n, to, "5", "-id", "fatura-3").want(t, exitError, full).unsigned(t)
	// Dolu geçmişle de duran kayıtlar sorulur ve uzlaştırma çalışır.
	w.pending(n).want(t, exitOK, "Açık işlem yok.")
	w.reconcile(n, "").want(t, exitOK, "değiştirilecek bir şey yok")
	if n.pooled() != 0 || n.balance(to) != (1+3)*core.Coin {
		t.Fatalf("havuzda %d işlem, alıcının bakiyesi %d", n.pooled(), n.balance(to))
	}
}

// paidLine geçmişteki onaylanmış bir ödemenin komutlarda yazılan satırıdır (recordLine).
func paidLine(txid string, nonce int, to, amount, id string, height int) string {
	if id != "" {
		id = ", istek kimliği " + id
	}
	return fmt.Sprintf("%s (nonce %d, alıcı %s, tutar %s KUANTBTC%s): ONAYLANDI (%d yüksekliğindeki blokta)", txid, nonce, to, amount, id, height)
}

const (
	// unreviewedWarning kimlikli isteği durduran gözden geçirilmemiş ödemelerin başlığıdır (sayıyla).
	unreviewedWarning = "DİKKAT: bu alıcıya bu tutarda, istek kimliği verilmeden yapılmış ve gözden geçirilmemiş %d ödeme var; bu istek onlardan birinin ödemesi olabilir:"
	// repeatHint -yes ile verilen ve sorulmadan imzalanmayan isteğin son satırının başıdır.
	repeatHint = "Yeni işlem imzalanmadı. Aynı ödemeyi bilerek yinelemek için komuta şunu ekleyin: -repeat-of "
	// reviewPrompt review'ün onay sorusudur.
	reviewPrompt = "Bu ödemeleri gözden geçirildi diye işaretlemek için incelendi yazın: "
)

// Kimliksiz bir ödeme, aynı alıcıya aynı tutardaki kimlikli isteklerden birinin elle yapılmış ödemesi
// olabilir. Gözden geçirilene kadar o alıcıya o tutardaki her kimlikli istek 7 ile durur: araya kimlikli
// ödemeler girmiş olsa da (eskiden yalnızca son ödemeye bakılırdı ve ikinci kimlikli istek sorulmadan
// imzalanırdı). -repeat-of yalnızca verildiği isteği geçirir. review ödemeleri gösterir ve "incelendi"
// yazılınca işaretler; ardından istekler sorulmadan imzalanır, sonradan yapılan kimliksiz ödeme ise
// yeniden sorulur.
func TestReview(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, other, miner := newAddress(t), newAddress(t), newAddress(t)
	n.fund(w.address)
	historyPath, pendingPath := wallet.HistoryPath(w.path), wallet.PendingPath(w.path)
	review := func(answer string, extra ...string) result {
		t.Helper()
		return cliTTY(t, answer, append([]string{"review", "-wallet", w.path, "-to", to, "-amount", "3"}, extra...)...)
	}
	const (
		lastPaid = "Bu alıcıya bu tutarda yapılmış son ödeme:"
		plainDup = "DİKKAT: bu alıcıya bu tutarda bir ödeme daha önce yapıldı"
		otherID  = "Not: bu alıcıya bu tutarda bir ödeme yakın zamanda başka bir istek kimliğiyle yapıldı"
		marked   = "Not: bu alıcıya bu tutarda bir ödeme yakın zamanda istek kimliği verilmeden yapıldı ve gözden geçirildi diye işaretlendi"
	)
	help := "Ödemeleri görmek ve işaretlemek için: qbtc-wallet review -wallet " + w.path + " -to " + to + " -amount 3.00000000\n"
	line := func(txid string, nonce int, id string, height int) string {
		return "  " + paidLine(txid, nonce, to, "3.00000000", id, height) + "\n"
	}
	// stopped id kimlikli isteğin, gözden geçirilmemiş count ödeme yüzünden imzalanmadığını denetler:
	// komut 7 ile biter, ödemeleri (parts) ve review komutunu yazar, -repeat-of ile yalnızca yapılmış son
	// ödemeyi (last) gösterir, özet göstermez ve hiçbir şeyi değiştirmez.
	stopped := func(id string, count int, last string, parts ...string) result {
		t.Helper()
		before := w.records()
		r := w.send(n, to, "3", "-id", id).want(t, exitConflict, append([]string{fmt.Sprintf(unreviewedWarning, count), repeatHint + last + "\n", help}, parts...)...).unsigned(t)
		if strings.Count(r.out, "-repeat-of ") != 1 || strings.Contains(r.out+r.err, "Gönderim özeti") || r.err != "" {
			t.Fatalf("durdurulan istekte birden çok -repeat-of, özet ya da hata çıktısı var:\n%v", r)
		}
		// Ödemeleri bu dosya imzaladı: "bu cüzdan dosyası imzalamadı" notu yazılmaz.
		r.lacks(t, "imzalamadı")
		if !w.same(before) || n.pooled() != 0 {
			t.Fatalf("durdurulan istekten sonra kayıtlar değişti ya da havuzda %d işlem var", n.pooled())
		}
		return r
	}

	// Kullanım: review'ün -yes seçeneği yoktur (yanıt terminalden yazılarak verilir) ve düğüme bağlanmaz.
	for _, extra := range [][]string{{"-yes"}, {"-node", n.url()}, {"-id", "fatura-1"}} {
		review("incelendi\n", extra...).want(t, exitUsage)
	}
	for _, missing := range [][]string{{"-to", to, "-amount", "3"}, {"-wallet", w.path, "-amount", "3"}, {"-wallet", w.path, "-to", to}} {
		cli(t, "incelendi\n", append([]string{"review"}, missing...)...).want(t, exitUsage, "-wallet, -to ve -amount gerekli")
	}
	cli(t, "", "review", "-wallet", w.path, "-to", to, "-amount", "0").want(t, exitUsage, "-amount sıfır olamaz")
	cli(t, "", "review", "-wallet", w.path, "-to", to, "-amount", "3,5").want(t, exitUsage, "örnek: 12.5")
	// Negatif ve int64'e sığmayan tutar okunmaz; sığan en büyük tutar okunur (öyle bir ödeme yoktur).
	cli(t, "", "review", "-wallet", w.path, "-to", to, "-amount", "-3").want(t, exitUsage, "örnek: 12.5")
	cli(t, "", "review", "-wallet", w.path, "-to", to, "-amount", "92233720368.54775808").want(t, exitUsage, "çok büyük")
	cli(t, "", "review", "-wallet", w.path, "-to", to, "-amount", "92233720368.54775807").want(t, exitOK, "92233720368.54775807 KUANTBTC tutarında",
		"gözden geçirilmemiş ödeme yok.")
	cli(t, "", "review", "-wallet", w.path, "-to", to[:len(to)-1], "-amount", "3").want(t, exitError, "alıcı adresi geçerli değil")
	cli(t, "", "review", "-wallet", w.path, "-to", addressOn(t, "testnet", to), "-amount", "3").want(t, exitError, "alıcı adresi geçerli değil")
	cli(t, "", "review", "-wallet", filepath.Join(t.TempDir(), "yok.json"), "-to", to, "-amount", "3").want(t, exitError)
	// Geçmişi olmayan cüzdanda gözden geçirilecek ödeme yoktur: soru sorulmaz, dosya oluşturulmaz.
	if r := review("incelendi\n").want(t, exitOK, to+" adresine 3.00000000 KUANTBTC tutarında, istek kimliği verilmeden yapılmış ve gözden geçirilmemiş ödeme yok.").
		lacks(t, reviewPrompt, "İşaretlendi"); r.err != "" || fileExists(t, historyPath) {
		t.Fatalf("geçmişi olmayan cüzdanda review:\n%v", r)
	}

	// Elle (kimlik verilmeden) yapılmış bir ödeme. Aynı alıcıya aynı tutardaki kimlikli istek durur.
	plain := w.pay(n, to, "3", miner)
	stopped("fatura-1", 1, plain, line(plain, 1, "", 5)).lacks(t, lastPaid, plainDup)
	// İstek, o ödeme bilerek yinelenerek imzalanır: şimdi yapılmış son ödeme kimliklidir.
	tagged := w.pay(n, to, "3", miner, "-id", "fatura-1", "-repeat-of", plain)
	// Sonraki kimlikli istek yine durur: kimliksiz ödeme gözden geçirilmedi. İleti onu ve yapılmış son
	// ödemeyi ayrı ayrı yazar; -repeat-of yalnızca son ödemeyi gösterir. Betik komutu kaç kez verirse
	// versin sonuç aynıdır.
	for range 2 {
		stopped("fatura-2", 1, tagged, line(plain, 1, "", 5), lastPaid+"\n"+line(tagged, 2, "fatura-1", 6)).lacks(t, plainDup)
	}
	w.pending(n, "-id", "fatura-2").want(t, exitOK, "bu cüzdan dosyası bu kimlikle işlem imzalamadı")
	// Ödenmiş kimlik yine "ödendi"dir (4); kimliksiz istek eskisi gibi son ödemeyle sorulur ve review
	// önerilmez (işaret kimliksiz isteği açmaz).
	w.send(n, to, "3", "-id", "fatura-1").want(t, exitConfirmed, "ile ödeme zaten yapıldı. İşlem "+tagged).unsigned(t)
	w.send(n, to, "3").want(t, exitConflict, plainDup, repeatHint+tagged).lacks(t, "qbtc-wallet review", "gözden geçirilmemiş").unsigned(t)
	// -repeat-of yapılmış son ödemeyi göstermelidir (kimliksiz olanı değil) ve yalnızca verildiği isteği
	// geçirir: ondan sonraki kimlikli istek yine durur.
	w.send(n, to, "3", "-id", "fatura-2", "-repeat-of", plain).want(t, exitConflict, "bu alıcıya bu tutarda yapılmış son ödeme değil", tagged).unsigned(t)
	third := w.pay(n, to, "3", miner, "-id", "fatura-2", "-repeat-of", tagged)
	stopped("fatura-3", 1, third, line(plain, 1, "", 5), lastPaid+"\n"+line(third, 3, "fatura-2", 7))
	// Etkileşimli kullanımda özetin ardından aynı ödemeler gösterilir ve "yinele" istenir.
	r := w.ask(n, func() string { return "evet\n" }, to, "3", "-id", "fatura-3").want(t, exitError, "Gönderim özeti", "Nonce 4;", fmt.Sprintf(unreviewedWarning, 1),
		line(plain, 1, "", 5), help, "Bu komut İKİNCİ bir ödeme gönderir. Bilerek yinelemek için yinele yazın: ", "Vazgeçildi; hiçbir şey imzalanmadı.").unsigned(t)
	if strings.Contains(r.out, plain) || strings.Contains(r.err, "Göndermek için evet yazın") {
		t.Fatalf("ödemeler sorunun yazıldığı yere yazılmadı ya da olağan onay soruldu:\n%v", r)
	}
	// Başka alıcıya ya da başka tutarda kimlikli istek bundan etkilenmez.
	w.pay(n, other, "3", miner, "-id", "fatura-o")

	// review: gözden geçirilmemiş kimliksiz ödemeleri (kimlikli olanları değil) ve işaretin sonucunu sorunun
	// yazıldığı yere yazar; "incelendi" dışındaki yanıtla hiçbir şey yazılmaz.
	before := w.records()
	for _, answer := range []string{"evet\n", "\n", "", "yinele\n", "incelendi evet\n"} {
		r := review(answer).want(t, exitError, to+" adresine 3.00000000 KUANTBTC tutarında, istek kimliği verilmeden yapılmış ve gözden geçirilmemiş ödemeler: 1.\n"+line(plain, 1, "", 5),
			"İşaretlenirse bu alıcıya bu tutardaki istek kimlikli istekler (send -id) yukarıdaki ödemeler yüzünden durdurulmaz ve sorulmadan imzalanır.",
			"önce o isteği betiğin kendi kaydında kapatın: yoksa o istek ikinci kez ödenir.", reviewPrompt, "Vazgeçildi; hiçbir şey değişmedi.").
			lacks(t, tagged, third, "İşaretlendi", "denemeleri sonuçsuz kalmış", "Uzlaştırmayla öğrenilen", "imzalamadı", "Daha önce gözden geçirildi",
				"kapatılmamış kaydındaki")
		if strings.Contains(r.out, plain) || !strings.Contains(r.err, plain) || !strings.HasSuffix(r.err, reviewPrompt) {
			t.Fatalf("liste ya da soru yerinde değil:\n%v", r)
		}
	}
	if !w.same(before) {
		t.Fatal("onaylanmayan review kayıtları değiştirdi")
	}
	review("incelendi\n").want(t, exitOK, line(plain, 1, "", 5), reviewPrompt, "İşaretlendi: 1 ödeme gözden geçirildi sayılır.")
	if w.same(before) || fileExists(t, pendingPath) {
		t.Fatal("işaret geçmişe yazılmadı ya da bekleyen işlem kaydı oluştu")
	}
	if err := wallet.CheckPrivate(historyPath); err != nil {
		t.Fatal(err)
	}
	// Yinelenen review soru sormaz: gözden geçirilmemiş ödeme yoktur; işaretlenmiş olanı gösterir.
	before = w.records()
	if r := review("").want(t, exitOK, "gözden geçirilmemiş ödeme yok.", "Daha önce gözden geçirildi diye işaretlenmiş ödemeler: 1.\n"+line(plain, 1, "", 5)).
		lacks(t, reviewPrompt, "İşaretlendi"); r.err != "" || !w.same(before) {
		t.Fatalf("yinelenen review:\n%v", r)
	}

	// İşaretten sonra kimlikli istek sorulmadan imzalanır (son ödeme başka bir kimliğin ödemesidir: not
	// yazılır). Kimliksiz istek yine sorulur.
	fourth := txidOf(t, w.send(n, to, "3", "-id", "fatura-3").want(t, exitOK, "Nonce 5;", otherID, third, "Düğüm işlemi havuza aldı").lacks(t, "DİKKAT", "qbtc-wallet review"))
	n.mine(1, miner)
	w.pending(n, "-close").want(t, exitConfirmed)
	w.send(n, to, "3").want(t, exitConflict, plainDup, repeatHint+fourth).lacks(t, "qbtc-wallet review").unsigned(t)

	// Sonradan elle yapılan ödeme işaretin dışındadır: kimlikli istek yeniden durur ve yalnızca yeni ödeme
	// gösterilir. review yenisini sorar, işaretlenmiş olanı ayrıca yazar.
	manual := w.pay(n, to, "3", miner, "-repeat-of", fourth)
	stopped("fatura-4", 1, manual, line(manual, 6, "", 10)).lacks(t, plain, lastPaid)
	review("hayır\n").want(t, exitError, "gözden geçirilmemiş ödemeler: 1.\n"+line(manual, 6, "", 10),
		"Daha önce gözden geçirildi diye işaretlenmiş ödemeler: 1.\n"+line(plain, 1, "", 5), "Vazgeçildi; hiçbir şey değişmedi.")
	stopped("fatura-4", 1, manual)
	review("incelendi\n").want(t, exitOK, "İşaretlendi: 1 ödeme gözden geçirildi sayılır.")
	// Son ödeme kimliksiz ve işaretli: istek imzalanır, özet bunu söyler.
	w.send(n, to, "3", "-id", "fatura-4").want(t, exitOK, "Nonce 7;", marked+":\n"+line(manual, 6, "", 10)+"İşaret nedeniyle bu istek ayrı bir ödeme sayılır.").
		lacks(t, otherID, "DİKKAT")
	n.mine(1, miner)
	w.pending(n, "-id", "fatura-4", "-close").want(t, exitConfirmed)
	if got := n.balance(to); got != 6*3*core.Coin || n.balance(other) != 3*core.Coin {
		t.Fatalf("alıcıların bakiyeleri %d ve %d", got, n.balance(other))
	}
	w.info(n).want(t, exitOK, "Cüzdanın sayacı: sıradaki nonce 8 (geçmişte 7 kayıt).")
}

// Yedekten geri getirilen cüzdan dosyası, ilk dosyanın istek kimliğiyle yaptığı ödemeleri kimliksiz
// öğrenir (istek kimliği zincirde yazmaz). Gözden geçirilene kadar o alıcıya o tutardaki kimlikli
// istekler durur: betik eski isteği aynı kimlikle yeniden gönderse de imzalanmaz. İşaret bunu açar; o
// yüzden review, uzlaştırmayla öğrenilen ödemelerin kimlikli ödemeler olabileceğini söyler.
func TestReviewImported(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	first := w.pay(n, to, "3", miner, "-id", "fatura-1")
	second := w.pay(n, to, "3", miner, "-id", "fatura-2")
	c := w.copy()
	c.reconcile(n, "evet\n").want(t, exitOK, "Geçmişe aktarılacak işlemler: 2.")
	review := func(answer string) result {
		t.Helper()
		return cliTTY(t, answer, "review", "-wallet", c.path, "-to", to, "-amount", "3")
	}
	const imported = "    Bu ödemeyi bu cüzdan dosyası imzalamadı (uzlaştırmayla öğrenildi): cüzdanın başka bir kopyası yapmış olabilir.\n"
	line := func(txid string, nonce, height int) string {
		return "  " + paidLine(txid, nonce, to, "3.00000000", "", height) + "\n" + imported
	}

	// Betik, ilk dosyayla ödenmiş isteği kopyayla aynı kimlikle yeniden gönderir: kopya kimliği tanımaz,
	// ama aynı alıcıya aynı tutarda gözden geçirilmemiş ödemeler olduğu için imzalamaz.
	before := c.records()
	for _, id := range []string{"fatura-1", "fatura-2", "fatura-3"} {
		c.pending(n, "-id", id).want(t, exitOK, "bu cüzdan dosyası bu kimlikle işlem imzalamadı")
		r := c.send(n, to, "3", "-id", id).want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 2)+"\n"+line(second, 2, 6)+line(first, 1, 5)+repeatHint+second+"\n",
			"qbtc-wallet review -wallet "+c.path+" -to "+to+" -amount 3.00000000").unsigned(t)
		if strings.Contains(r.out, "yapılmış son ödeme:") {
			t.Fatalf("son ödeme gözden geçirilmemişlerin ilkiyken ayrıca yazıldı:\n%v", r)
		}
	}
	if !c.same(before) || n.pooled() != 0 {
		t.Fatalf("durdurulan isteklerden sonra kayıtlar değişti ya da havuzda %d işlem var", n.pooled())
	}
	// review ödemelerin bu dosyayla imzalanmadığını ve kimlikli ödemeler olabileceğini söyler.
	const mayBeTagged = "Uzlaştırmayla öğrenilen ödemeler, cüzdanın başka bir dosyasının istek kimliğiyle yaptığı ödemeler olabilir: istek kimliği zincirde yazmaz."
	review("hayır\n").want(t, exitError, "gözden geçirilmemiş ödemeler: 2.\n"+line(second, 2, 6)+line(first, 1, 5), mayBeTagged, "Vazgeçildi; hiçbir şey değişmedi.")
	review("incelendi\n").want(t, exitOK, mayBeTagged, "İşaretlendi: 2 ödeme gözden geçirildi sayılır.")
	// İşaretten sonra yeni kimlikli istek sorulmadan imzalanır.
	c.pay(n, to, "3", miner, "-id", "fatura-3")
	// Belgelenen bedel: işaret, kullanıcının "bu ödemeler betiğin göndereceği bir isteğin ödemesi değil"
	// demesidir. Yanlışsa (burada ilk dosyanın fatura-1 ödemesi işaretlendi) kopya o kimliği tanımadığı
	// için aynı istek ikinci kez ödenir.
	again := txidOf(t, c.send(n, to, "3", "-id", "fatura-1").want(t, exitOK, "Nonce 4;", "Düğüm işlemi havuza aldı"))
	n.mine(1, miner)
	c.pending(n, "-id", "fatura-1", "-close").want(t, exitConfirmed)
	if got := n.balance(to); got != 4*3*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}

	// İşaret konduğu andaki ödemeleri kapsar. İlk dosya bir ödeme daha yapar (önce kopyanın ödemelerini
	// öğrenir: onlar da orada kimliksizdir ve kimlikli isteği durdurur); kopya o ödemeyi uzlaştırmayla
	// öğrenince kimlikli istek yeniden durur ve yalnızca yeni ödeme gösterilir.
	w.reconcile(n, "evet\n").want(t, exitOK, "Geçmişe aktarılacak işlemler: 2.")
	w.send(n, to, "3", "-id", "fatura-5").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 2), repeatHint+again).unsigned(t)
	fifth := w.pay(n, to, "3", miner, "-id", "fatura-5", "-repeat-of", again)
	c.send(n, to, "3", "-id", "fatura-6").want(t, exitError, "cüzdanın sayacı 5, düğümün bildirdiği sıradaki nonce 6").unsigned(t)
	c.reconcile(n, "evet\n").want(t, exitOK, "Geçmişe aktarılacak işlemler: 1.")
	r := c.send(n, to, "3", "-id", "fatura-6").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 1)+"\n"+line(fifth, 5, 9)+repeatHint+fifth+"\n").unsigned(t)
	if strings.Contains(r.out, first) || strings.Contains(r.out, second) {
		t.Fatalf("işaretlenmiş ödemeler yeniden gösterildi:\n%v", r)
	}
	review("incelendi\n").want(t, exitOK, "gözden geçirilmemiş ödemeler: 1.\n"+line(fifth, 5, 9),
		"Daha önce gözden geçirildi diye işaretlenmiş ödemeler: 2.\n"+line(second, 2, 6)+line(first, 1, 5), "İşaretlendi: 1 ödeme gözden geçirildi sayılır.")
	c.send(n, to, "3", "-id", "fatura-6").want(t, exitOK, "Nonce 6;", "Düğüm işlemi havuza aldı")
	if n.pooled() != 1 || n.balance(to) != 5*3*core.Coin {
		t.Fatalf("havuzda %d işlem, alıcının bakiyesi %d", n.pooled(), n.balance(to))
	}
}

// pending -id "ödenmedi" (5) derse betik aynı kimlikle yeniden gönderir. O alıcıya o tutarda gözden
// geçirilmemiş kimliksiz bir ödeme varken, araya kimlikli bir ödeme girmiş olsa da, 5 denmez; ileti o
// ödemeyi ve review komutunu gösterir. İşaretten sonra 5 denir ve send gerçekten imzalar.
func TestReviewPendingID(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	const unsure = `ama cüzdan bu istek için "ödenmedi" diyemiyor: aynı alıcıya aynı tutarda bir ödeme yapılmış görünüyor (`
	plain := w.pay(n, to, "2", miner)
	tagged := w.pay(n, to, "2", miner, "-id", "fatura-a", "-repeat-of", plain)
	w.send(n, to, "2", "-id", "fatura-b", "-repeat-of", tagged, "-lifetime", "120").want(t, exitOK, "Nonce 3;")
	n.idle(127, miner)
	// Gösterilen ödeme kimliksiz olandır; yapılmış son ödeme (fatura-a'nın ödemesi) ayrı bir ödemedir.
	shown := unsure + paidLine(plain, 1, to, "2.00000000", "", 5) + ")"
	hint := "O alıcıya o tutarda istek kimliği verilmeden yapılmış, gözden geçirilmemiş 1 ödeme var; görmek ve gözden geçirildi diye işaretlemek için: " +
		"qbtc-wallet review -wallet " + w.path + " -to " + to + " -amount 2.00000000"
	w.pending(n, "-id", "fatura-b").want(t, exitError, "Durum: SÜRESİ DOLDU.", shown, hint, "Kayıt duruyor").lacks(t, "ÖDENMEDİ", tagged)
	// Kaydı duran kimlikli işlem: review onun kimliğini de söyler (kapatılmış kayıtların listesinde yoktur).
	const openID = "Cüzdanın kapatılmamış kaydındaki işlem de bu alıcıya bu tutarda, fatura-b istek kimliğiyle gönderildi: sonuçsuz kalırsa işaretten sonra " +
		"aynı kimlikle yeniden gönderilebilir.\n"
	cliTTY(t, "hayır\n", "review", "-wallet", w.path, "-to", to, "-amount", "2").want(t, exitError, "gözden geçirilmemiş ödemeler: 1.", openID, "Vazgeçildi; hiçbir şey değişmedi.").
		lacks(t, "denemeleri sonuçsuz kalmış", "kapatılmamış kaydındaki işlem (", "fatura-a")
	w.pending(n, "-id", "fatura-b", "-close").want(t, exitError, shown, hint, "Kayıt kapatılıyor").lacks(t, "ÖDENMEDİ", tagged)
	if fileExists(t, wallet.PendingPath(w.path)) {
		t.Fatal("süresi dolan işlemin kaydı kapatılmadı")
	}
	w.pending(n, "-id", "fatura-b").want(t, exitError, shown, hint).lacks(t, "ÖDENMEDİ", tagged)
	w.send(n, to, "2", "-id", "fatura-b").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 1), repeatHint+tagged).unsigned(t)

	// review, işaretten sonra yeniden gönderilebilecek isteği adıyla söyler.
	cliTTY(t, "incelendi\n", "review", "-wallet", w.path, "-to", to, "-amount", "2").want(t, exitOK, "gözden geçirilmemiş ödemeler: 1.",
		"Bu alıcıya bu tutarda, bu cüzdan dosyasında denemeleri sonuçsuz kalmış istek kimlikleri: 1. İşaretten sonra pending -id bunlar için \"ödenmedi\" (5) diyebilir "+
			"ve betik aynı kimlikle yeniden gönderir.\n  fatura-b\n", "İşaretlendi: 1 ödeme gözden geçirildi sayılır.").lacks(t, "fatura-a", "kapatılmamış kaydındaki")
	// İşaretten sonra "ödenmedi" denir ve bu doğrudur: send aynı kimlikle yeni denemeyi imzalar.
	w.pending(n, "-id", "fatura-b").want(t, exitExpired, "İstek kimliği fatura-b: ÖDENMEDİ. 1 deneme sonuçsuz kaldı")
	w.send(n, to, "2", "-id", "fatura-b").want(t, exitOK, "önceki 1 deneme sonuçsuz kaldı (ödeme yapılmadı); yeni deneme hazırlanıyor", "Nonce 3;", "Düğüm işlemi havuza aldı")
	n.mine(1, miner)
	w.pending(n, "-id", "fatura-b", "-close").want(t, exitConfirmed)
	if got := n.balance(to); got != 3*2*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}

	// Kaydı duran kimlikli işlem başka bir alıcıya ya da başka bir tutardaysa anılmaz.
	other := newAddress(t)
	w.pay(n, to, "9", miner)
	w.pay(n, other, "2", miner)
	w.send(n, to, "2", "-id", "fatura-z").want(t, exitOK, "Nonce 6;")
	for _, class := range [][2]string{{to, "9"}, {other, "2"}} {
		cliTTY(t, "hayır\n", "review", "-wallet", w.path, "-to", class[0], "-amount", class[1]).want(t, exitError, "gözden geçirilmemiş ödemeler: 1.", "Vazgeçildi").
			lacks(t, "fatura-z", "kapatılmamış kaydındaki")
	}
}

// İşaret, kimliğin kendi denemesinin yerini alan ödemeyi açmaz: denemesinin nonce'unu aynı alıcıya aynı
// tutarı ödeyen kimliksiz bir işlem harcamış istek, o ödeme gözden geçirildi diye işaretlense de
// kendiliğinden imzalanmaz ve o istek için "ödenmedi" denmez. Başka kimlikler işaretten sonra akar.
func TestReviewElsewhere(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	const elsewhere = "nonce'unu aynı alıcıya aynı tutarı ödeyen başka bir işlem"
	w.send(n, to, "2", "-id", "fatura-c", "-lifetime", "120").want(t, exitOK, "Nonce 1;")
	n.idle(127, miner)
	w.pending(n, "-close").want(t, exitExpired)
	plain := w.pay(n, to, "2", miner)
	// stuck fatura-c isteğinin ne "ödenmedi" denip ne de kendiliğinden imzalandığını denetler; last o
	// alıcıya o tutarda yapılmış son ödemedir (-repeat-of ile gösterilen).
	stuck := func(last string) {
		t.Helper()
		before := w.records()
		w.pending(n, "-id", "fatura-c").want(t, exitError, elsewhere, plain, "Alıcıyla doğrulayın").lacks(t, "ÖDENMEDİ")
		w.send(n, to, "2", "-id", "fatura-c").want(t, exitConflict, "DİKKAT: istek kimliği fatura-c", elsewhere, "DİKKAT: bu alıcıya bu tutarda bir ödeme daha önce yapıldı",
			repeatHint+last).lacks(t, "qbtc-wallet review", "gözden geçirilmemiş").unsigned(t)
		if !w.same(before) || n.pooled() != 0 {
			t.Fatalf("reddedilen istekten sonra kayıtlar değişti ya da havuzda %d işlem var", n.pooled())
		}
	}
	stuck(plain)
	// Başka bir kimlik de durur (kimliksiz ödeme gözden geçirilmedi); onu işaret açar.
	w.send(n, to, "2", "-id", "fatura-d").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 1), "qbtc-wallet review -wallet "+w.path).unsigned(t)
	cliTTY(t, "incelendi\n", "review", "-wallet", w.path, "-to", to, "-amount", "2").want(t, exitOK, "denemeleri sonuçsuz kalmış istek kimlikleri: 1.", "  fatura-c\n",
		"İşaretlendi: 1 ödeme gözden geçirildi sayılır.")
	stuck(plain)
	stuck(w.pay(n, to, "2", miner, "-id", "fatura-d"))
	if got := n.balance(to); got != 2*2*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
}

// "Yapılmadı" diye kapatılmış kimliksiz bir ödeme sonradan onaylanmışsa işaret onu kapsayamaz: geçmişte
// "onaylandı" yazmıyordur ve review onu göstermez. Kimlikli istek yine durur; denemesi sonuçsuz kalmış
// kimlik için de "ödenmedi" denmez. Uzlaştırma ödemeyi geçmişe yazınca ödeme gözden geçirilmemiş sayılır
// ve ancak o zaman işaretlenebilir.
func TestReviewLate(t *testing.T) {
	n, other := newNode(t), newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	sent := partition(t, w, n, other, to, miner)
	w.pending(n, "-close").want(t, exitExpired)
	// Ardından başka bir ödeme denenir; onun da süresi dolar (cüzdanın son kaydı artık o işlemdir).
	w.send(n, to, "2", "-lifetime", "120").want(t, exitOK, "Nonce 1;")
	n.idle(127, miner)
	w.pending(n, "-close").want(t, exitExpired)
	// Aynı alıcıya aynı tutarda kimlikli bir istek de denenir (cüzdanın düğümü ilk ödemeyi zincirinde
	// görmüyor); onun da süresi dolar ve o düğüme göre istek "ödenmedi"dir.
	w.send(n, to, "1", "-lifetime", "120", "-id", "fatura-8").want(t, exitOK, "Nonce 1;")
	n.idle(127, miner)
	w.pending(n, "-id", "fatura-8", "-close").want(t, exitExpired, "ÖDENMEDİ")
	review := func(answer string) result {
		t.Helper()
		return cliTTY(t, answer, "review", "-wallet", w.path, "-to", to, "-amount", "1")
	}
	const late = "Geçmişte bu işlem için ödeme yapılmadı yazıyor, ama düğüm onu 5 yüksekliğindeki blokta gösteriyor: işlem sonradan onaylanmış."
	const unsure = `ama cüzdan bu istek için "ödenmedi" diyemiyor: aynı alıcıya aynı tutarda bir ödeme yapılmış görünüyor (`

	// İşlemin onaylandığı zinciri gösteren düğümle: kimlikli istek durur ve denemesi sonuçsuz kalmış kimlik
	// için "ödenmedi" denmez; gözden geçirilecek ödeme yoktur (review düğüme sormaz) ve işaret konamaz.
	for range 2 {
		w.send(other, to, "1", "-id", "fatura-9").want(t, exitConflict, "DİKKAT: bu alıcıya bu tutarda bir ödeme daha önce yapıldı", late, repeatHint+sent).
			lacks(t, "qbtc-wallet review", "gözden geçirilmemiş").unsigned(t)
		w.pending(other, "-id", "fatura-8").want(t, exitError, unsure+sent).lacks(t, "ÖDENMEDİ", "qbtc-wallet review")
		w.send(other, to, "1", "-id", "fatura-8").want(t, exitConflict, late, repeatHint+sent).lacks(t, "qbtc-wallet review").unsigned(t)
		if r := review("incelendi\n").want(t, exitOK, "gözden geçirilmemiş ödeme yok.").lacks(t, reviewPrompt, "İşaretlendi"); r.err != "" {
			t.Fatalf("gözden geçirilecek ödeme yokken review:\n%v", r)
		}
	}
	// Uzlaştırma ödemeyi geçmişe "onaylandı" diye yazar: ödeme şimdi öğrenilmiştir, gözden geçirilmemiştir.
	w.reconcile(other, "evet\n").want(t, exitOK, "Sonucu değişecek kayıtlar: 1.", sent, "Cüzdanın sayacı: 1 yerine 2 olacak.")
	w.send(other, to, "1", "-id", "fatura-9").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 1), "  "+paidLine(sent, 1, to, "1.00000000", "", 5)+"\n",
		repeatHint+sent, "qbtc-wallet review -wallet "+w.path).lacks(t, late).unsigned(t)
	review("incelendi\n").want(t, exitOK, "denemeleri sonuçsuz kalmış istek kimlikleri: 1.", "  fatura-8\n", "İşaretlendi: 1 ödeme gözden geçirildi sayılır.")
	// fatura-8'in denemesinin nonce'unu o ödeme harcamıştır (aynı alıcı, aynı tutar, kimliksiz): işaretten
	// sonra da "ödenmedi" denmez ve istek kendiliğinden imzalanmaz.
	const elsewhere = "nonce'unu aynı alıcıya aynı tutarı ödeyen başka bir işlem"
	w.pending(other, "-id", "fatura-8").want(t, exitError, elsewhere, sent, "Alıcıyla doğrulayın").lacks(t, "ÖDENMEDİ")
	w.send(other, to, "1", "-id", "fatura-8").want(t, exitConflict, "DİKKAT: istek kimliği fatura-8", elsewhere, repeatHint+sent).lacks(t, "qbtc-wallet review").unsigned(t)
	w.send(other, to, "1", "-id", "fatura-9").want(t, exitOK, "Nonce 2;", "Düğüm işlemi havuza aldı")
	if other.pooled() != 1 || other.balance(to) != core.Coin {
		t.Fatalf("havuzda %d işlem, alıcının bakiyesi %d", other.pooled(), other.balance(to))
	}
}

// Yapılmış son ödeme, geçmişte "yapılmadı" yazan ve sonradan onaylanmış kimlikli bir işlemken daha eski
// kimliksiz bir ödeme gözden geçirilmemişse kimlikli istek durur ve ileti ikisini ayrı yazar. İşaretten
// sonra istek yineleme sayılmaz (iki istek kimliği iki ayrı ödemedir); geçmiş düğümün zincirini
// açıklamadığı için yine imzalanmaz, ama 7 ile değil. Kimliğin kendi denemesi iki sorgu arasında zincirde
// görünürse pending -id o denemeyi gösterir, kimliksiz ödemeyi değil.
func TestReviewLateTagged(t *testing.T) {
	n, other := newNode(t), newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	first := w.pay(n, to, "1", miner)
	other.follow(n, 1, n.tip())
	// Kimlikli ödeme yalnızca öteki düğümün zincirinde onaylanır; cüzdanın düğümünde süresi dolar.
	const id = "fatura-8"
	late := txidOf(t, w.send(n, to, "1", "-id", id, "-repeat-of", first, "-lifetime", "120").want(t, exitOK, "Nonce 2;"))
	n.relay(other)
	other.mine(1, miner)
	n.idle(127, miner)
	w.pending(n, "-close").want(t, exitExpired)
	// Ardından başka bir ödemenin de süresi dolar: cüzdanın son kaydı artık o işlemdir.
	w.send(n, newAddress(t), "3", "-lifetime", "120").want(t, exitOK, "Nonce 2;")
	n.idle(127, miner)
	w.pending(n, "-close").want(t, exitExpired)
	if n.balance(to) != core.Coin || other.balance(to) != 2*core.Coin {
		t.Fatalf("bölünme kurulamadı: alıcının bakiyesi %d ve %d", n.balance(to), other.balance(to))
	}

	firstLine := "  " + paidLine(first, 1, to, "1.00000000", "", 5) + "\n"
	lateLine := late + " (nonce 2, alıcı " + to + ", tutar 1.00000000 KUANTBTC, istek kimliği " + id + "): SÜRESİ DOLDU (ödeme yapılmadı)"
	const lateAt6 = "  Geçmişte bu işlem için ödeme yapılmadı yazıyor, ama düğüm onu 6 yüksekliğindeki blokta gösteriyor: işlem sonradan onaylanmış.\n"
	// İşlemin onaylandığı zinciri gösteren düğümle: başka kimlikli istek, gözden geçirilmemiş kimliksiz
	// ödeme yüzünden durur; yapılmış son ödeme (sonradan onaylanan işlem) ayrıca yazılır.
	w.send(other, to, "1", "-id", "fatura-9").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 1)+"\n"+firstLine+
		"Bu alıcıya bu tutarda yapılmış son ödeme:\n  "+lateLine+"\n"+lateAt6+repeatHint+late+"\n", "qbtc-wallet review -wallet "+w.path).unsigned(t)

	// Kimliğin kendi denemesi: öteki düğüm işlemi ilk soruluşta göstermez (o an zincirinde değilmiş gibi),
	// sonra gösterir. "Ödenmedi" denmez ve gösterilen ödeme o denemedir: engeli review kaldırmaz.
	var asked atomic.Int32
	hide := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if q := r.URL.Query(); r.URL.Path == "/transaction" && q.Get("id") == late && asked.Add(1) == 1 {
				q.Set("id", strings.Repeat("ab", 32))
				r = r.Clone(r.Context())
				r.URL.RawQuery = q.Encode()
			}
			next.ServeHTTP(rw, r)
		})
	}
	cli(t, "", "pending", "-wallet", w.path, "-node", other.url(hide), "-id", id).
		want(t, exitError, `ama cüzdan bu istek için "ödenmedi" diyemiyor: aynı alıcıya aynı tutarda bir ödeme yapılmış görünüyor (`+lateLine+")").
		lacks(t, "ÖDENMEDİ", "qbtc-wallet review", first)
	if asked.Load() != 2 {
		t.Fatalf("kimliğin denemesi düğüme %d kez soruldu, 2 bekleniyordu", asked.Load())
	}
	w.pending(other, "-id", id).want(t, exitConfirmed, "ÖDENDİ. İşlem "+late)

	// İşaret kimliksiz ödemeyi kapsar; review, denemesi bu dosyada sonuçsuz yazan kimliği de söyler.
	cliTTY(t, "incelendi\n", "review", "-wallet", w.path, "-to", to, "-amount", "1").want(t, exitOK, "gözden geçirilmemiş ödemeler: 1.\n"+firstLine,
		"denemeleri sonuçsuz kalmış istek kimlikleri: 1.", "  "+id+"\n", "İşaretlendi: 1 ödeme gözden geçirildi sayılır.").lacks(t, late)
	// Artık yineleme sorulmaz (son ödeme kimlikli, istek başka kimlikli); sayaç düğümün sıradaki nonce'unu
	// tutmadığı için yine imzalanmaz.
	w.send(other, to, "1", "-id", "fatura-9").want(t, exitError, "hiçbir şey imzalanmadı", "cüzdanın sayacı 2, düğümün bildirdiği sıradaki nonce 3").
		lacks(t, "DİKKAT", "-repeat-of").unsigned(t)
	// Uzlaştırmadan sonra istek ayrı bir ödeme olarak imzalanır.
	w.reconcile(other, "evet\n").want(t, exitOK, "Sonucu değişecek kayıtlar: 1.", late, "Cüzdanın sayacı: 2 yerine 3 olacak.")
	w.send(other, to, "1", "-id", "fatura-9").want(t, exitOK, "Nonce 3;", "Not: bu alıcıya bu tutarda bir ödeme yakın zamanda başka bir istek kimliğiyle yapıldı",
		"Düğüm işlemi havuza aldı").lacks(t, "DİKKAT")
	if other.pooled() != 1 || other.balance(to) != 2*core.Coin {
		t.Fatalf("havuzda %d işlem, alıcının bakiyesi %d", other.pooled(), other.balance(to))
	}
}

// review onay beklerken cüzdanın kilidini tutmaz; o sırada geçmiş değişirse (yeni bir ödeme kapatılmış)
// gösterilen liste bayattır ve işaret yazılmaz. Açık işlemin kaydı işaretlemeye engel değildir, ama
// işaret o işlemi kapsamaz. Onay bekleyen send, o sırada işaret yazılırsa imzalamaz.
func TestReviewRace(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	review := func(reply func() string) result {
		t.Helper()
		return cliOn(t, fakeTTY, func(string) string { return reply() }, "review", "-wallet", w.path, "-to", to, "-amount", "3")
	}
	yes := func() string { return "incelendi\n" }
	first := w.pay(n, to, "3", miner)

	// Onay beklenirken aynı dosyayla ikinci bir kimliksiz ödeme yapılıp kaydı kapatılır.
	var second string
	review(func() string {
		second = w.pay(n, to, "3", miner, "-repeat-of", first)
		return "incelendi\n"
	}).want(t, exitError, "gözden geçirilmemiş ödemeler: 1.", "cüzdanın geçmişi onay beklenirken değişti", "hiçbir şey yazılmadı, komutu yeniden verin").lacks(t, "İşaretlendi")
	// İşaret yazılmadı: iki ödeme de gözden geçirilmemiş.
	w.send(n, to, "3", "-id", "fatura-1").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 2), first, repeatHint+second).unsigned(t)
	// Yanıt yazıldıktan sonra kilit alınamazsa (o sırada başka bir komut çalışıyor) işaret yine yazılmaz.
	kept := w.records()
	var held *wallet.FileLock
	review(func() string {
		var err error
		if held, err = wallet.Lock(w.path, 0); err != nil {
			t.Fatal(err)
		}
		return "incelendi\n"
	}).want(t, exitError, reviewPrompt, "hiçbir şey yazılmadı", "cüzdan dosyasını şu anda başka bir qbtc-wallet komutu kullanıyor").lacks(t, "İşaretlendi")
	held.Unlock()
	if !w.same(kept) {
		t.Fatal("kilit alınamadığı hâlde kayıtlar değişti")
	}

	// Açık işlem (aynı alıcıya aynı tutarda, kimliksiz) dururken işaret konur; kayıt yerinde kalır ve işaret
	// o işlemi kapsamaz: kaydı kapatılınca kimlikli istek yeniden durur.
	open := txidOf(t, w.send(n, to, "3", "-repeat-of", second).want(t, exitOK, "Nonce 3;"))
	// Açık işlemin notu yalnızca işlem sorulan alıcıya sorulan tutardaysa yazılır.
	const openNote = "kapatılmamış kaydındaki"
	cli(t, "", "review", "-wallet", w.path, "-to", to, "-amount", "4").want(t, exitOK, "gözden geçirilmemiş ödeme yok.").lacks(t, openNote)
	cli(t, "", "review", "-wallet", w.path, "-to", miner, "-amount", "3").want(t, exitOK, "gözden geçirilmemiş ödeme yok.").lacks(t, openNote)
	review(yes).want(t, exitOK, "gözden geçirilmemiş ödemeler: 2.", "Not: cüzdanın kapatılmamış kaydındaki işlem ("+open+") de bu alıcıya bu tutarda ve istek kimliği taşımıyor. "+
		"İşaret onu kapsamaz: kaydı kapatılıp ödeme geçmişe yazılınca yeniden gözden geçirilir.", "İşaretlendi: 2 ödeme gözden geçirildi sayılır.")
	if !fileExists(t, wallet.PendingPath(w.path)) || n.pooled() != 1 {
		t.Fatalf("review bekleyen işlem kaydına dokundu ya da havuzda %d işlem var", n.pooled())
	}
	n.mine(1, miner)
	w.pending(n, "-close").want(t, exitConfirmed)
	w.send(n, to, "3", "-id", "fatura-1").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 1), repeatHint+open).lacks(t, first, second).unsigned(t)

	// Onay bekleyen send, o sırada işaret yazılırsa imzalamaz: kayıtlar özetin dayandığı gibi değildir.
	// Yinelenen komut işareti görür ve sorulmadan imzalar.
	w.ask(n, func() string {
		review(yes).want(t, exitOK, "İşaretlendi: 1 ödeme gözden geçirildi sayılır.")
		return "yinele\n"
	}, to, "3", "-id", "fatura-1").want(t, exitError, "Bilerek yinelemek için yinele yazın", "cüzdanın kayıtları özet gösterildikten sonra değişti", "hiçbir şey imzalanmadı").unsigned(t)
	w.send(n, to, "3", "-id", "fatura-1").want(t, exitOK, "Nonce 4;", "Düğüm işlemi havuza aldı")
	if n.pooled() != 1 || n.balance(to) != 3*3*core.Coin {
		t.Fatalf("havuzda %d işlem, alıcının bakiyesi %d", n.pooled(), n.balance(to))
	}
	// Açık işlem istek kimliği taşıyorsa not yazılmaz: kimlikli ödeme gözden geçirilecek ödeme değildir.
	cli(t, "", "review", "-wallet", w.path, "-to", to, "-amount", "3").want(t, exitOK, "gözden geçirilmemiş ödeme yok.",
		"Daha önce gözden geçirildi diye işaretlenmiş ödemeler: 3.").lacks(t, openNote, reviewPrompt)
}

// Kaydı duran (yeniden açılmış) kimliksiz işlem ve işaret. Geçmişte "onaylandı" yazıp zincirden düşen
// ödemenin kaydı yeniden açılmışsa ödeme listelenir ve işaret onu kapsar: işlem başka bir blokta yeniden
// onaylanınca aynı ödemedir ve gözden geçirilmiş kalır; komut "işaret onu kapsamaz" demez. Geçmişte
// "yapılmadı" yazıp zincirde görünen işlemin kaydı yeniden açılmışsa ödeme listelenmez ve işaret onu
// kapsamaz: kaydı "onaylandı" diye kapatılınca kimlikli istek durur.
func TestReviewReopened(t *testing.T) {
	const (
		covers = " işleminin kaydı kapatılmamış (zincirden düşüp yeniden açılmış olabilir). Geçmişte onaylandı yazdığı için işaret onu da kapsar: " +
			"yeniden onaylanırsa gözden geçirilmiş kalır."
		notCovers = "İşaret onu kapsamaz: kaydı kapatılıp ödeme geçmişe yazılınca yeniden gözden geçirilir."
	)
	t.Run("onaylandı yazan ödeme zincirden düşmüş", func(t *testing.T) {
		n, other := newNode(t), newNode(t)
		w := newPurse(t)
		to, miner := newAddress(t), newAddress(t)
		n.fund(w.address)
		other.follow(n, 1, n.tip())
		review := func(answer string) result {
			t.Helper()
			return cliTTY(t, answer, "review", "-wallet", w.path, "-to", to, "-amount", "7")
		}
		paid := w.pay(n, to, "7", miner)
		// Öteki düğüm ödemenin bloğunun yüksekliğini, ödemeyi taşımayan bloklarla geçmiştir: kayıt yeniden
		// açılır ve aynı işlem o düğüme yeniden gönderilir.
		other.idle(3, miner)
		w.send(other, to, "3").want(t, exitOpen, "kaydı yeniden açıldı: geçmişte onaylandı yazıyor, düğüm ise işlemi zincirinde göstermiyor").unsigned(t)
		note := "Not: yukarıdaki ödemelerden " + paid + covers
		listed := "gözden geçirilmemiş ödemeler: 1.\n  " + paidLine(paid, 1, to, "7.00000000", "", 5) + "\n"
		review("hayır\n").want(t, exitError, listed, note, "Vazgeçildi; hiçbir şey değişmedi.").lacks(t, notCovers, "istek kimliğiyle gönderildi")
		review("incelendi\n").want(t, exitOK, listed, note, "İşaretlendi: 1 ödeme gözden geçirildi sayılır.").lacks(t, notCovers)
		// İşaretlenmiş ödemenin kaydı dururken de not aynıdır; soru sorulmaz.
		if r := review("").want(t, exitOK, "gözden geçirilmemiş ödeme yok.", "Daha önce gözden geçirildi diye işaretlenmiş ödemeler: 1.", note).
			lacks(t, notCovers, reviewPrompt); r.err != "" {
			t.Fatalf("işaretlenmiş ödemenin kaydı dururken review:\n%v", r)
		}
		if !fileExists(t, wallet.PendingPath(w.path)) || other.pooled() != 1 {
			t.Fatalf("review bekleyen işlem kaydına dokundu ya da öteki düğümün havuzunda %d işlem var", other.pooled())
		}
		// İşlem başka bir blokta yeniden onaylanır: aynı ödemedir, gözden geçirilmiş kalır ve kimlikli istek
		// sorulmadan imzalanır.
		other.mine(1, miner)
		w.pending(other, "-close").want(t, exitConfirmed, "Durum: ONAYLANDI. 8 yüksekliğindeki blokta")
		review("").want(t, exitOK, "gözden geçirilmemiş ödeme yok.", "Daha önce gözden geçirildi diye işaretlenmiş ödemeler: 1.\n  "+
			paidLine(paid, 1, to, "7.00000000", "", 8)+"\n").lacks(t, "kapatılmamış", reviewPrompt)
		w.send(other, to, "7", "-id", "fatura-1").want(t, exitOK, "Nonce 2;", "gözden geçirildi diye işaretlendi", "Düğüm işlemi havuza aldı").lacks(t, "DİKKAT")
		if other.pooled() != 1 || other.balance(to) != 7*core.Coin {
			t.Fatalf("öteki düğümün havuzunda %d işlem, alıcının bakiyesi %d", other.pooled(), other.balance(to))
		}
	})
	t.Run("yapılmadı yazan işlem zincirde", func(t *testing.T) {
		n, other := newNode(t), newNode(t)
		w := newPurse(t)
		to, miner := newAddress(t), newAddress(t)
		n.fund(w.address)
		review := func(answer string) result {
			t.Helper()
			return cliTTY(t, answer, "review", "-wallet", w.path, "-to", to, "-amount", "1")
		}
		sent := partition(t, w, n, other, to, miner)
		w.pending(n, "-close").want(t, exitExpired)
		w.send(other, to, "3").want(t, exitOpen, "kaydı yeniden açıldı: geçmişte ödeme yapılmadı yazıyor, düğüm ise işlemi zincirinde gösteriyor").unsigned(t)
		// Ödeme geçmişte "onaylandı" yazmıyor: listelenmez, işaret konamaz ve not işaretin onu kapsamadığını
		// söyler.
		if r := review("incelendi\n").want(t, exitOK, "gözden geçirilmemiş ödeme yok.",
			"Not: cüzdanın kapatılmamış kaydındaki işlem ("+sent+") de bu alıcıya bu tutarda ve istek kimliği taşımıyor. "+notCovers).
			lacks(t, covers, reviewPrompt, "İşaretlendi"); r.err != "" {
			t.Fatalf("yapılmadı yazan işlemin kaydı dururken review:\n%v", r)
		}
		// Kayıt "onaylandı" diye kapatılınca ödeme öğrenilmiştir: kimlikli istek durur, review onu sorar.
		w.pending(other, "-close").want(t, exitConfirmed)
		w.send(other, to, "1", "-id", "fatura-1").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 1), repeatHint+sent).unsigned(t)
		review("incelendi\n").want(t, exitOK, "gözden geçirilmemiş ödemeler: 1.", "İşaretlendi: 1 ödeme gözden geçirildi sayılır.").lacks(t, "kapatılmamış")
		w.send(other, to, "1", "-id", "fatura-1").want(t, exitOK, "Nonce 2;", "Düğüm işlemi havuza aldı")
		if other.pooled() != 1 || other.balance(to) != core.Coin {
			t.Fatalf("öteki düğümün havuzunda %d işlem, alıcının bakiyesi %d", other.pooled(), other.balance(to))
		}
	})
}

// review'ün yanıtı yalnızca terminalden okunur (işaret insanın beyanıdır): standart girdisi terminal olmayan
// komut (boru, dosya, betik) ödemeleri listeler, soruyu sormaz, işaretlemez ve 1 ile biter. Gözden
// geçirilecek ödeme yoksa soru da sorulmaz ve terminal aranmaz.
func TestReviewNeedsTerminal(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	const refused = "yanıt yalnızca terminalden okunur ve standart girdi bir terminal değil"
	piped := func(answer string) result {
		t.Helper()
		return cli(t, answer, "review", "-wallet", w.path, "-to", to, "-amount", "3")
	}
	if r := piped("incelendi\n").want(t, exitOK, "gözden geçirilmemiş ödeme yok.").lacks(t, refused); r.err != "" {
		t.Fatalf("gözden geçirilecek ödeme yokken terminalsiz review:\n%v", r)
	}
	plain := w.pay(n, to, "3", miner)
	before := w.records()
	for _, answer := range []string{"incelendi\n", "", "evet\n"} {
		r := piped(answer).want(t, exitError, "gözden geçirilmemiş ödemeler: 1.\n  "+paidLine(plain, 1, to, "3.00000000", "", 5)+"\n",
			"önce o isteği betiğin kendi kaydında kapatın", refused, "Hiçbir şey değişmedi").lacks(t, reviewPrompt, "İşaretlendi", "Vazgeçildi")
		if r.out != "" {
			t.Fatalf("terminalsiz review standart çıktıya yazdı:\n%v", r)
		}
	}
	// Komutun gerçek girişi (run) de aynı şartı uygular: standart girdisi bir boru olan komut, yanıt
	// boruda hazır beklese de işaretlemez.
	stdin, feed, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if _, err := feed.WriteString("incelendi\n"); err != nil {
		t.Fatal(err)
	}
	feed.Close()
	var out, errb bytes.Buffer
	if code := run([]string{"review", "-wallet", w.path, "-to", to, "-amount", "3"}, stdin, &out, &errb); code != exitError ||
		!strings.Contains(errb.String(), refused) || strings.Contains(out.String()+errb.String(), "İşaretlendi") {
		t.Fatalf("borudan yanıtlanan review: çıkış kodu %d\n--- stdout\n%s--- stderr\n%s", code, out.String(), errb.String())
	}
	if !w.same(before) {
		t.Fatal("terminalsiz review kayıtları değiştirdi")
	}
	w.send(n, to, "3", "-id", "fatura-1").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 1)).unsigned(t)
	// Aynı yanıt terminalden yazılınca işaret konur.
	cliTTY(t, "incelendi\n", "review", "-wallet", w.path, "-to", to, "-amount", "3").want(t, exitOK, reviewPrompt, "İşaretlendi: 1 ödeme gözden geçirildi sayılır.").
		lacks(t, refused)
	w.send(n, to, "3", "-id", "fatura-1").want(t, exitOK, "Nonce 2;", "Düğüm işlemi havuza aldı")
}

// Etkileşimli kullanımda yazılan "yinele" yalnızca o isteği geçirir (-repeat-of gibi): işaret konmaz ve o
// alıcıya o tutardaki sonraki kimlikli istek aynı ödeme yüzünden yine durur. İşaretten sonra aynı komut
// aynı kimlikle imzalanır.
func TestReviewRepeatWord(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	plain := w.pay(n, to, "3", miner)
	listed := "  " + paidLine(plain, 1, to, "3.00000000", "", 5) + "\n"
	tagged := txidOf(t, w.ask(n, func() string { return "yinele\n" }, to, "3", "-id", "fatura-1").want(t, exitOK, fmt.Sprintf(unreviewedWarning, 1), listed,
		"Bilerek yinelemek için yinele yazın: ", "Nonce 2;", "Düğüm işlemi havuza aldı"))
	n.mine(1, miner)
	w.pending(n, "-id", "fatura-1", "-close").want(t, exitConfirmed)
	for range 2 {
		w.send(n, to, "3", "-id", "fatura-2").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 1), listed, repeatHint+tagged).unsigned(t)
	}
	cliTTY(t, "incelendi\n", "review", "-wallet", w.path, "-to", to, "-amount", "3").want(t, exitOK, "gözden geçirilmemiş ödemeler: 1.\n"+listed,
		"İşaretlendi: 1 ödeme gözden geçirildi sayılır.").lacks(t, tagged, "Daha önce gözden geçirildi")
	w.send(n, to, "3", "-id", "fatura-2").want(t, exitOK, "Nonce 3;", "Düğüm işlemi havuza aldı")
}

// Gözden geçirilmemiş ödeme çoksa send en yenilerini yazar ve kalanların sayısını söyler; review hepsini
// gösterir ve hepsini işaretler.
func TestReviewMany(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	// Altı kimliksiz ödeme (her biri bir öncekini bilerek yineler); en yenisi sonda.
	var paid []string
	for i := range 6 {
		var extra []string
		if i > 0 {
			extra = []string{"-repeat-of", paid[i-1]}
		}
		paid = append(paid, w.pay(n, to, "1", miner, extra...))
	}
	// lines newest ile oldest arasındaki ödemelerin satırlarını yeniden eskiye verir (paid[i]: nonce i+1,
	// blok 5+i).
	lines := func(newest, oldest int) string {
		var b strings.Builder
		for i := newest; i >= oldest; i-- {
			b.WriteString("  " + paidLine(paid[i], i+1, to, "1.00000000", "", 5+i) + "\n")
		}
		return b.String()
	}
	w.send(n, to, "1", "-id", "fatura-1").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 6)+"\n"+lines(5, 1)+
		"  ... ve 1 ödeme daha (hepsini qbtc-wallet review gösterir)\n"+repeatHint+paid[5]+"\n").lacks(t, paid[0]).unsigned(t)
	cliTTY(t, "incelendi\n", "review", "-wallet", w.path, "-to", to, "-amount", "1").want(t, exitOK, "gözden geçirilmemiş ödemeler: 6.\n"+lines(5, 0),
		"İşaretlendi: 6 ödeme gözden geçirildi sayılır.")
	w.send(n, to, "1", "-id", "fatura-1").want(t, exitOK, "Nonce 7;", "Düğüm işlemi havuza aldı")
	if n.pooled() != 1 || n.balance(to) != 6*core.Coin {
		t.Fatalf("havuzda %d işlem, alıcının bakiyesi %d", n.pooled(), n.balance(to))
	}
}
