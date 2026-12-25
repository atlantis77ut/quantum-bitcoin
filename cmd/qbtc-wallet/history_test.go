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
