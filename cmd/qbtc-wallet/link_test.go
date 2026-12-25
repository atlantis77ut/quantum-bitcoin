package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/payuri"
	"quantum-bitcoin/wallet"
)

// stepReader standart girdiyi adım adım üretir: her adım, komut okumaya geldiği anda çalışır ve komutun
// o ana kadar standart hataya yazdıklarını görür. Ödeme bağlantısıyla gönderimin onay kodu soruyla
// birlikte üretilir; sınama onu ancak böyle okuyup yazabilir. Adımlar bitince (ya da bir adım boş
// dönünce) girdi biter.
type stepReader struct {
	steps  []func(stderr string) string
	stderr *bytes.Buffer
	buf    []byte
}

func (s *stepReader) Read(p []byte) (int, error) {
	if len(s.buf) == 0 {
		if len(s.steps) == 0 {
			return 0, io.EOF
		}
		s.buf = []byte(s.steps[0](s.stderr.String()))
		s.steps = s.steps[1:]
		if len(s.buf) == 0 {
			s.steps = nil
			return 0, io.EOF
		}
	}
	n := copy(p, s.buf)
	s.buf = s.buf[n:]
	return n, nil
}

// cliSteps komutu, standart girdisi steps'in sırayla ürettiği parçalar olacak biçimde çalıştırır; tty
// komutun standart girdi için gördüğü terminal tanıtıcısıdır (terminal değilse -1).
func cliSteps(t *testing.T, tty int, steps []func(stderr string) string, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	a := &app{
		in:    bufio.NewReader(&stepReader{steps: steps, stderr: &errb}),
		out:   &out,
		err:   &errb,
		tty:   tty,
		now:   func() time.Time { return testNow },
		kdf:   testKDF,
		queue: noQueue{},
	}
	code := a.run(args)
	return result{code, out.String(), errb.String()}
}

// typed sabit bir girdi adımıdır.
func typed(text string) func(string) string {
	return func(string) string { return text }
}

var (
	// linkPrompt ödeme bağlantısıyla gönderimin onay sorusudur; kod soruyla birlikte üretilir.
	linkPrompt = regexp.MustCompile(`Göndermek için onay kodunu yazın \(([0-9]{4})\): $`)
	// linkRepeatPrompt aynı gönderim yinelenen bir ödemeyse sorulan sorudur.
	linkRepeatPrompt = regexp.MustCompile(`Bilerek yinelemek için yinele sözcüğünü ve onay kodunu yazın \(yinele ([0-9]{4})\): $`)
)

const (
	linkAsk       = "Göndermek için onay kodunu yazın ("
	linkRepeatAsk = "Bilerek yinelemek için yinele sözcüğünü ve onay kodunu yazın (yinele "
	linkSummary   = "Alıcı ve tutar bir ödeme bağlantısından okundu."
	linkWarning   = "alıcı adresini ve tutarı, bağlantının geldiği yoldan bağımsız bir kaynakla karşılaştırın"
	plainWarning  = "alıcı adresini kaynağıyla karşılaştırın"
	needsTerminal = "ödeme bağlantısıyla gönderimde onay yalnızca terminalden okunur ve standart girdi bir terminal değil"
	manyLines     = "terminalden tek satır beklenirken birden çok satır geldi"
)

// answer onay sorusundaki kodu okur ve make'in ondan ürettiği yanıtı yazar.
func answer(t *testing.T, prompt *regexp.Regexp, make func(code string) string) func(string) string {
	return func(stderr string) string {
		m := prompt.FindStringSubmatch(stderr)
		if m == nil {
			t.Errorf("onay sorusu sorulmadan yanıt okundu; standart hata:\n%s", stderr)
			return "\n"
		}
		return make(m[1]) + "\n"
	}
}

// code sorulan kodu olduğu gibi yazar.
func code(t *testing.T) func(string) string {
	return answer(t, linkPrompt, func(code string) string { return code })
}

// otherCode sorulandan başka bir kod yazar.
func otherCode(code string) string {
	return fmt.Sprintf("%04d", (int(code[0]-'0')*1000+int(code[1]-'0')*100+int(code[2]-'0')*10+int(code[3]-'0')+1)%10000)
}

// misspelled adresin son hanesi değiştirilmiş yazımıdır: yazım denetimi (sağlama) tutmaz. Adresler
// rastgeledir; son hanesi zaten "q" olan adreste "q" yazmak hiçbir şeyi değiştirmezdi.
func misspelled(addr string) string {
	if strings.HasSuffix(addr, "q") {
		return addr[:len(addr)-1] + "p"
	}
	return addr[:len(addr)-1] + "q"
}

func linkTo(to, query string) string {
	return payuri.Scheme + ":" + to + query
}

// address -uri adresi ödeme bağlantısı olarak, -qr QR koduna konacak yazımıyla yazar. Standart çıktı tek
// satırdır (betik onu olduğu gibi alır); açıklamalar standart hatadadır.
func TestAddressLink(t *testing.T) {
	pass := passFile(t, testPassword)
	path, addr, _ := newWallet(t, pass)
	upper := strings.ToUpper(addr)
	show := func(extra ...string) result {
		t.Helper()
		return cli(t, "", append([]string{"address", "-wallet", path}, extra...)...)
	}
	verified := []string{"-verify", "-password-file", pass}
	for _, c := range []struct {
		args   []string
		want   string
		amount int64
	}{
		{nil, addr, 0},
		{[]string{"-uri"}, linkTo(addr, ""), 0},
		{[]string{"-uri", "-amount", "12.5"}, linkTo(addr, "?amount=12.5"), 1250000000},
		{[]string{"-uri", "-amount", "12.50000000"}, linkTo(addr, "?amount=12.5"), 1250000000},
		{[]string{"-uri", "-amount", "10"}, linkTo(addr, "?amount=10"), 10 * core.Coin},
		{[]string{"-uri", "-amount", "100.0"}, linkTo(addr, "?amount=100"), 100 * core.Coin},
		{[]string{"-uri", "-amount", "0.00000001"}, linkTo(addr, "?amount=0.00000001"), 1},
		{[]string{"-uri", "-amount", "92233720368.54775807"}, linkTo(addr, "?amount=92233720368.54775807"), 1<<63 - 1},
		{[]string{"-qr"}, upper, 0},
		{[]string{"-uri", "-qr"}, linkTo(upper, ""), 0},
		{[]string{"-qr", "-uri", "-amount", "7"}, linkTo(upper, "?amount=7"), 7 * core.Coin},
		{append([]string{"-uri", "-amount", "3"}, verified...), linkTo(addr, "?amount=3"), 3 * core.Coin},
		{append([]string{"-qr"}, verified...), upper, 0},
		{append([]string{"-qr", "-uri"}, verified...), linkTo(upper, ""), 0},
	} {
		r := show(c.args...).want(t, exitOK, "(regtest ağı; ")
		if r.out != c.want+"\n" {
			t.Fatalf("address %v: standart çıktı %q, beklenen %q", c.args, r.out, c.want+"\n")
		}
		args := strings.Join(c.args, " ")
		isLink, isQR := strings.Contains(args, "-uri"), strings.Contains(args, "-qr")
		if strings.Contains(r.err, "ödeme bağlantısı biçimi deneyseldir") != isLink || strings.Contains(r.err, "QR yazımı") != isQR ||
			strings.Contains(r.err, "ana sırdan türetildi") != strings.Contains(args, "-verify") {
			t.Fatalf("address %v: açıklamalar:\n%v", c.args, r)
		}
		// Yazılan metin cüzdanın kendi adresidir: bağlantı ayrıştırılınca, adres çözülünce aynı hesap çıkar.
		if isLink {
			got, err := payuri.Parse("regtest", c.want)
			if err != nil || string(got.Address) != addr || got.AccountID != accountOf(t, addr) || got.Amount != c.amount || got.Ignored != 0 {
				t.Fatalf("address %v: %q ayrıştırılınca %+v (%v)", c.args, c.want, got, err)
			}
		} else if id, err := address.Decode("regtest", c.want); err != nil || id != accountOf(t, addr) {
			t.Fatalf("address %v: %q çözülünce %q (%v)", c.args, c.want, id, err)
		}
	}
	// Tutar yalnızca bağlantıya yazılır; boş, sıfır ya da yazımı bozuk tutar tutarsız bir bağlantıya dönüşmez.
	for want, args := range map[string][]string{
		"-amount yalnızca -uri ile kullanılır":     {"-amount", "5"},
		"-amount yalnızca -uri ile kullanılır (":   {"-qr", "-amount", "5"},
		"-amount sıfır olamaz":                     {"-uri", "-amount", "0"},
		"-amount sıfır olamaz (":                   {"-uri", "-amount", "0.00000000"},
		`geçersiz tutar yazımı: ""`:                {"-uri", "-amount", ""},
		`geçersiz tutar yazımı: "1.123456789"`:     {"-uri", "-amount", "1.123456789"},
		`geçersiz tutar yazımı: "-1"`:              {"-uri", "-amount", "-1"},
		`geçersiz tutar yazımı: "1e3"`:             {"-uri", "-amount", "1e3"},
		`geçersiz tutar yazımı: "12,5"`:            {"-uri", "-amount", "12,5"},
		`"92233720368.54775808" çok büyük`:         {"-uri", "-amount", "92233720368.54775808"},
		"-password-file yalnızca -verify ile":      {"-uri", "-password-file", pass},
		"beklenmeyen argüman":                      {"-uri", "kuantbtc:x"},
		"flag provided but not defined: -to":       {"-uri", "-to", addr},
		"invalid boolean value":                    {"-uri=belki"},
		"flag provided but not defined: -password": {"-password", "x"},
	} {
		if r := show(args...).want(t, exitUsage, want); r.out != "" {
			t.Fatalf("address %v: reddedilen komut standart çıktıya yazdı:\n%v", args, r)
		}
	}
	// Dosya okunamıyorsa hiçbir şey yazılmaz.
	if r := cli(t, "", "address", "-wallet", path+".yok", "-uri").want(t, exitError); r.out != "" {
		t.Fatalf("olmayan cüzdan dosyası:\n%v", r)
	}
}

// address -qr büyük harfli yazımı yalnızca cüzdanın kendi yazdığı (küçük harfli) adresten üretir: yazılmadan
// önce çözülür ve aynı adrese dönmesi beklenir. Dosyadan başka bir yazım gelirse hiçbir şey yazılmaz.
func TestAddressLinkSpelling(t *testing.T) {
	addr := newAddress(t)
	upper := strings.ToUpper(addr)
	if got, err := addressOutput("regtest", address.Address(addr), false, 0, true); err != nil || got != upper {
		t.Fatalf("QR yazımı: %q (%v)", got, err)
	}
	if got, err := addressOutput("regtest", address.Address(addr), false, 0, false); err != nil || got != addr {
		t.Fatalf("adres: %q (%v)", got, err)
	}
	mixed := upper[:len(upper)-1] + strings.ToLower(upper[len(upper)-1:])
	if mixed == upper {
		mixed = strings.ToLower(upper[:1]) + upper[1:]
	}
	for _, other := range []string{upper, mixed, addr[:len(addr)-1], addressOn(t, "testnet", addr), ""} {
		if got, err := addressOutput("regtest", address.Address(other), false, 0, true); err == nil || got != "" {
			t.Errorf("%q adresinin QR yazımı yazıldı: %q", other, got)
		}
	}
}

// Ödeme bağlantısı biçimi deneyseldir: mainnet'te üretilmez ve kabul edilmez. Mainnet cüzdanı bu sürümle
// açılamadığı için kilit komuttan sınanamaz; komutun kullandığı işlevlerden sınanır. Cüzdanın mainnet
// kilidi (wallet.CheckNetwork) kalktığında bu sınama, bağlantının ayrıca açılması gerektiğini gösterir.
func TestLinkMainnetClosed(t *testing.T) {
	mainnet := address.Address(addressOn(t, "mainnet", newAddress(t)))
	for _, qr := range []bool{false, true} {
		if got, err := addressOutput("mainnet", mainnet, true, 0, qr); !errors.Is(err, payuri.ErrMainnetClosed) || got != "" {
			t.Errorf("mainnet bağlantısı yazıldı (qr=%v): %q (%v)", qr, got, err)
		}
	}
	// Adresin kendisi ve büyük harfli yazımı bağlantı değildir; kilit onları kapsamaz.
	if got, err := addressOutput("mainnet", mainnet, false, 0, true); err != nil || got != strings.ToUpper(string(mainnet)) {
		t.Errorf("mainnet adresinin QR yazımı: %q (%v)", got, err)
	}
	var req wallet.SendRequest
	for _, text := range []string{linkTo(string(mainnet), "?amount=1"), linkTo(string(mainnet), ""), "bozuk"} {
		addr, link, exit, err := resolveLink("mainnet", text, "", true, &req)
		if !errors.Is(err, payuri.ErrMainnetClosed) || exit != exitError || addr != "" || link != nil || req != (wallet.SendRequest{}) {
			t.Errorf("mainnet'te %q: %q %+v çıkış %d (%v)", text, addr, link, exit, err)
		}
	}
	if err := wallet.CheckNetwork("mainnet"); !errors.Is(err, wallet.ErrMainnetClosed) {
		t.Errorf("cüzdanın mainnet kilidi kalkmış (%v): ödeme bağlantısının mainnet'e açılması ayrı bir karardır (docs/CUZDAN.md)", err)
	}
}

// resolveLink'in çıkış kodları ve karşılaştırması: adres hesap kimliğiyle, tutar taban birimle.
func TestResolveLink(t *testing.T) {
	to, other := newAddress(t), newAddress(t)
	id := accountOf(t, to)
	upper := strings.ToUpper(to)
	type want struct {
		exit    int
		amount  int64
		fromURI bool
		ignored int
		message string
	}
	for _, c := range []struct {
		name, text, to string
		given          bool
		amount         int64
		want           want
	}{
		{"tutarlı bağlantı", linkTo(to, "?amount=7"), "", false, 0, want{exitOK, 7 * core.Coin, true, 0, ""}},
		{"QR yazımı", linkTo(upper, "?amount=7"), "", false, 0, want{exitOK, 7 * core.Coin, true, 0, ""}},
		{"beklenen değerler aynı", linkTo(to, "?amount=7"), to, true, 7 * core.Coin, want{exitOK, 7 * core.Coin, true, 0, ""}},
		{"beklenen adres büyük harfle", linkTo(to, "?amount=7"), upper, true, 7 * core.Coin, want{exitOK, 7 * core.Coin, true, 0, ""}},
		{"bağlantı büyük, beklenen küçük harfle", linkTo(upper, "?amount=7"), to, true, 7 * core.Coin, want{exitOK, 7 * core.Coin, true, 0, ""}},
		{"tutarsız bağlantı, tutar seçenekten", linkTo(to, ""), "", true, 3, want{exitOK, 3, false, 0, ""}},
		{"tutarsız bağlantı, sıfır tutar seçenekten", linkTo(to, ""), "", true, 0, want{exitOK, 0, false, 0, ""}},
		{"yok sayılan parametreler", linkTo(to, "?opt-a=1&amount=2&opt-b="), "", false, 0, want{exitOK, 2 * core.Coin, true, 2, ""}},
		{"tutar yok", linkTo(to, ""), "", false, 0, want{exitUsage, 0, false, 0, "ödeme bağlantısı tutar taşımıyor: tutarı -amount ile verin"}},
		{"tutar yok, yalnızca opt-", linkTo(to, "?opt-a=1"), to, false, 0, want{exitUsage, 0, false, 0, "ödeme bağlantısı tutar taşımıyor"}},
		{"başka tutar bekleniyor", linkTo(to, "?amount=7"), "", true, 7*core.Coin + 1, want{exitUsage, 0, false, 0,
			"-amount ile verilen tutar (7.00000001 KUANTBTC) ödeme bağlantısındaki tutar değil (7.00000000 KUANTBTC); hiçbir şey imzalanmadı"}},
		{"sıfır tutar bekleniyor", linkTo(to, "?amount=7"), "", true, 0, want{exitUsage, 0, false, 0, "ödeme bağlantısındaki tutar değil"}},
		{"başka alıcı bekleniyor", linkTo(to, "?amount=7"), other, true, 7 * core.Coin, want{exitUsage, 0, false, 0,
			"-to ile verilen adres ödeme bağlantısındaki alıcı değil (bağlantıdaki alıcı " + to + "); hiçbir şey imzalanmadı"}},
		{"beklenen adres bozuk", linkTo(to, "?amount=7"), to[:len(to)-1], true, 7 * core.Coin, want{exitError, 0, false, 0, "alıcı adresi geçerli değil"}},
		{"beklenen adres başka ağın", linkTo(to, "?amount=7"), addressOn(t, "testnet", to), true, 7 * core.Coin, want{exitError, 0, false, 0, "adres başka bir ağa ait"}},
		{"bağlantıdaki adres bozuk", linkTo(misspelled(to), "?amount=7"), "", false, 0, want{exitError, 0, false, 0, "geçersiz ödeme bağlantısı: alıcı adresi: geçersiz adres"}},
		{"bağlantıdaki adres başka ağın", linkTo(addressOn(t, "testnet", to), "?amount=7"), "", false, 0, want{exitError, 0, false, 0,
			"adres başka bir ağa ait: testnet adresi (önek tkuant), beklenen ağ regtest (önek rkuant)"}},
		{"bağlantıdaki adres mainnet'in", linkTo(addressOn(t, "mainnet", to), ""), "", true, 1, want{exitError, 0, false, 0, "mainnet adresi (önek kuant)"}},
		{"çıplak adres", to, "", true, 1, want{exitUsage, 0, false, 0, "bu metin bir adres, ödeme bağlantısı değil: adres -to ile verilir"}},
		{"büyük harfli çıplak adres", upper, "", true, 1, want{exitUsage, 0, false, 0, "bu metin bir adres, ödeme bağlantısı değil"}},
		{"başka şema", "bitcoin:" + to, "", true, 1, want{exitUsage, 0, false, 0, `metin "kuantbtc:" ile başlamıyor`}},
		{"not parametresi", linkTo(to, "?amount=7&memo=fatura42"), to, true, 7 * core.Coin, want{exitUsage, 0, false, 0, "tanınmayan parametre (memo)"}},
		{"zorunlu parametre", linkTo(to, "?req-etiket=1"), "", true, 1, want{exitUsage, 0, false, 0, "tanınmayan parametre (req-etiket)"}},
		{"sıfır tutar", linkTo(to, "?amount=0"), "", false, 0, want{exitUsage, 0, false, 0, "tutar sıfır olamaz"}},
		{"negatif tutar", linkTo(to, "?amount=-1"), "", false, 0, want{exitUsage, 0, false, 0, "tutar geçerli değil"}},
		{"taşan tutar", linkTo(to, "?amount=92233720368.54775808"), "", false, 0, want{exitUsage, 0, false, 0, "tutar geçerli değil"}},
		{"dokuz ondalık", linkTo(to, "?amount=1.123456789"), "", false, 0, want{exitUsage, 0, false, 0, "tutar geçerli değil"}},
		{"yinelenen tutar", linkTo(to, "?amount=1&amount=1"), "", false, 0, want{exitUsage, 0, false, 0, "amount parametresi birden çok kez verilmiş"}},
		{"boş metin", "", "", true, 1, want{exitUsage, 0, false, 0, "metin boş"}},
		{"içinde boşluk", linkTo(to, "?amount=1 -fee 40"), "", false, 0, want{exitUsage, 0, false, 0, "metinde boşluk"}},
	} {
		req := wallet.SendRequest{Amount: c.amount, Fee: wallet.FeeAuto, ID: "kimlik"}
		addr, link, exit, err := resolveLink("regtest", c.text, c.to, c.given, &req)
		if c.want.exit == exitOK {
			if err != nil || exit != exitOK || string(addr) != to || link == nil || *link != (linkSource{amount: c.want.fromURI, ignored: c.want.ignored}) ||
				req != (wallet.SendRequest{Receiver: id, Amount: c.want.amount, Fee: wallet.FeeAuto, ID: "kimlik"}) {
				t.Errorf("%s: %q %+v çıkış %d istek %+v (%v)", c.name, addr, link, exit, req, err)
			}
			continue
		}
		if err == nil || exit != c.want.exit || addr != "" || link != nil || !strings.Contains(err.Error(), c.want.message) {
			t.Errorf("%s: %q %+v çıkış %d, beklenen %d ve %q (%v)", c.name, addr, link, exit, c.want.exit, c.want.message, err)
		}
		// Reddedilen bağlantı isteğe alıcı yazmaz; tutar verilen değerde kalır.
		if req.Receiver != "" || req.Amount != c.amount {
			t.Errorf("%s: reddedilen bağlantı isteği değiştirdi: %+v", c.name, req)
		}
	}
}

// readLink standart girdiden tek satır okur; satırdan sonra boşluktan başka bir şey gelmemelidir.
func TestReadLink(t *testing.T) {
	const link = "kuantbtc:rkuant1qxyz?amount=1"
	read := func(tty int, stdin string) (string, string, *app, error) {
		var errb bytes.Buffer
		a := &app{in: bufio.NewReader(strings.NewReader(stdin)), err: &errb, tty: tty, queue: noQueue{}}
		got, err := a.readLink()
		return got, errb.String(), a, err
	}
	for _, stdin := range []string{link, link + "\n", link + "\r\n", "  " + link + " \t\r\n", "\t" + link, link + "\n\n", link + "\r\n \t\r\n\n",
		link + "\n" + strings.Repeat(" ", maxLinkTail-1)} {
		got, prompt, _, err := read(-1, stdin)
		if err != nil || got != link || prompt != "" {
			t.Errorf("girdi %q: %q, soru %q (%v)", stdin, got, prompt, err)
		}
	}
	// En uzun bağlantı sığar; ayrıştırıcının sınırını aşan satır da okunur (onu ayrıştırıcı reddeder),
	// maxLinkLine baytta bitmeyen satır okunmaz.
	if maxLinkLine < payuri.MaxLen+2 {
		t.Fatalf("okunan satırın sınırı (%d bayt) en uzun bağlantıyı (%d bayt) taşımıyor", maxLinkLine, payuri.MaxLen)
	}
	longest := strings.Repeat("x", payuri.MaxLen)
	if got, _, _, err := read(-1, longest+"\r\n"); err != nil || got != longest {
		t.Errorf("en uzun satır: %d bayt okundu (%v)", len(got), err)
	}
	edge := strings.Repeat("x", maxLinkLine-1)
	if got, _, _, err := read(-1, edge+"\n"); err != nil || got != edge {
		t.Errorf("sınırdaki satır: %d bayt okundu (%v)", len(got), err)
	}
	if got, _, _, err := read(-1, edge+"x\n"); err == nil || got != "" || !strings.Contains(err.Error(), "olamayacak kadar uzun") {
		t.Errorf("sınırı bir bayt aşan satır: %d bayt okundu (%v)", len(got), err)
	}
	for want, stdin := range map[string]string{
		"ilk satır boş": "",
		"standart girdide ödeme bağlantısı yok": "\n" + link + "\n",
		"yok: ilk satır boş":                    " \t\r\n",
		"olamayacak kadar uzun":                 strings.Repeat("x", 3*payuri.MaxLen) + "\n",
		"olamayacak kadar uzun (en çok":         strings.Repeat("x", 1<<20),
		"sonra başka girdi var":                 link + "\nevet\n",
		"başka girdi var: bağlantı tek":         link + "\n" + link + "\n",
		"bağlantısından sonra başka girdi":      link + "\n\n\nx",
		"ödeme bağlantısından sonra başka":      link + "\n" + strings.Repeat(" ", maxLinkTail+1),
		"tek satırdır":                          link + "\n" + strings.Repeat("\n", 1<<16),
	} {
		if got, _, _, err := read(-1, stdin); err == nil || got != "" || !strings.Contains(err.Error(), want) {
			t.Errorf("girdi %.40q: %q, beklenen hata %q (%v)", stdin, got, want, err)
		}
	}
	// Terminalde soru sorulur. Satırdan sonra gelen yalnızca boşluksa (satır sonu CR LF olan yapıştırmanın
	// boş ikinci satırı) bağlantı okunur.
	for _, stdin := range []string{link + "\n", " " + link + " \r\n", link + "\n\n", link + "\r\n \t\r\n\n", link + "\n" + strings.Repeat("\n", maxLinkTail)} {
		got, prompt, a, err := read(fakeTTY, stdin)
		if err != nil || got != link || prompt != "Ödeme bağlantısı: " || a.in.Buffered() != 0 {
			t.Errorf("terminalden %.40q: %q, soru %q, okunmamış %d bayt (%v)", stdin, got, prompt, a.in.Buffered(), err)
		}
	}
	// Çok satırlı metin (yapıştırılmış) reddedilir ve hepsi atılır: kalan satırlar sıradaki soruya ya da
	// kabuğa kalmaz. Boş ilk satır da, bozuk ilk satır da öyle; satır sonu gelmemiş kalan da girdidir.
	// Sahte terminalde komutun okumadığı girdi okuyucunun arabelleğindedir; gerçek terminalin kuyruğunu
	// TestSendLinkOnTerminal sınar.
	for _, stdin := range []string{" " + link + "\r\nevet\nyinele\n", link + "\n./qbtc-wallet send -to x -amount 1\nevet\n", "bozuk\nevet\n", "\n" + link + "\n",
		link + "\n\n\nx\n", link + "\nx", link + "\n" + strings.Repeat("\n", maxLinkTail+1), link + "\n" + strings.Repeat(" ", maxLinkTail+1),
		link + "\n" + strings.Repeat("x", 3*maxLinkTail) + "\n"} {
		got, prompt, a, err := read(fakeTTY, stdin)
		if err == nil || got != "" || prompt != "Ödeme bağlantısı: " || !strings.Contains(err.Error(), manyLines) ||
			!strings.Contains(err.Error(), "ödeme bağlantısı tek satırdır. Terminal susana kadar gelen girdi atılır; hiçbir şey imzalanmadı") {
			t.Errorf("terminalden %.40q: %q, soru %q (%v)", stdin, got, prompt, err)
		}
		if next, rerr := a.in.ReadString('\n'); next != "" || rerr != io.EOF {
			t.Errorf("terminalden %.40q: reddedilen girdinin kalanı okuyucuda duruyor: %.40q (%v)", stdin, next, rerr)
		}
	}
	// Boş girdi ve bağlantı olamayacak kadar uzun satır kendi iletisiyle reddedilir.
	for want, stdin := range map[string]string{
		"ilk satır boş":                      "\n",
		"standart girdide ödeme bağlantısı":  "",
		"olamayacak kadar uzun (en çok 2048": strings.Repeat("x", 1<<20),
		"bağlantısı olamayacak kadar uzun":   strings.Repeat("x", 3*payuri.MaxLen) + "\n",
	} {
		if got, _, _, err := read(fakeTTY, stdin); err == nil || got != "" || !strings.Contains(err.Error(), want) {
			t.Errorf("terminalden %.40q: %q, beklenen hata %q (%v)", stdin, got, want, err)
		}
	}
	// Soru sırasında basılan kesme tuşu (Ctrl-C) satırı bitirir: bağlantı okunmuş sayılmaz. Bağlantı
	// satırının hemen ardından basılan tuş da soruyu keser; iki kez basılan, basılı tutulan ya da boşlukla
	// birlikte gelen tuş yine tuştur. Ardından başka girdi geldiyse o bir tuş değil, yapıştırılmış bir
	// metindir.
	for _, stdin := range []string{"\x03", link + "\x03", " \x03", "\x03\x03", "\x03 \n\x03\r\n", link + "\n\x03", link + "\r\n \x03\x03\n",
		"\x03" + strings.Repeat("\x03", maxLinkTail+1), "\x03" + strings.Repeat("\n", maxLinkTail+1)} {
		if got, prompt, a, err := read(fakeTTY, stdin); !errors.Is(err, errLinkCut) || got != "" || prompt != "Ödeme bağlantısı: " || a.in.Buffered() != 0 {
			t.Errorf("terminalden %.40q: %q, soru %q (%v)", stdin, got, prompt, err)
		}
	}
	for _, stdin := range []string{"\x03evet\n", link + "\x03" + link + "\n", "\x03\x03x", "\x03 x", link + "\n\x03x\n", link + "\nx\x03"} {
		if got, _, a, err := read(fakeTTY, stdin); err == nil || got != "" || !strings.Contains(err.Error(), manyLines) || a.in.Buffered() != 0 {
			t.Errorf("terminalden %q: %q (%v)", stdin, got, err)
		}
	}
	// Borudan gelen girdide o bayt sıradan bir karakterdir (bağlantıyı ayrıştırıcı reddeder).
	if got, _, _, err := read(-1, "a\x03b\n"); err != nil || got != "a\x03b" {
		t.Errorf("borudan gelen kesme karakteri: %q (%v)", got, err)
	}
}

// slowPaste terminalin girdi kuyruğunu, ona parça parça varan bir yapıştırmayla taklit eder: her turda
// (discard) sıradaki parça kuyruğa varır ve kuyruktaki her şey, satır sonu gelmemiş olanla birlikte, alınır.
// Okuyucu olarak gerçek terminal gibi girdiyi satır satır verir (susturulmuşken kesme karakteri de satırı
// bitirir). Kuyrukta satır yokken gelen okuma önce answer'a sorar (klavyenin başındaki kişi); o da yoksa
// blocked'a yazılır: gerçek terminalde okuma klavyeyi bekleyip asılı kalırdı. Kipler sırasıyla kullanılmazsa
// (susturulmamış terminalin ham kipe alınması, olağan kipte boşaltma, ham kipte satır okuma) misused'a
// yazılır.
type slowPaste struct {
	parts  []string
	queue  []byte
	answer func() string

	rounds, mutes, restores        int
	muted, inRaw, blocked, misused bool
	// Verilmişse o işlem bu hatayı döndürür.
	failMute, failRaw, failCooked, failDiscard, failRestore error
}

func (s *slowPaste) mute() (int, func() error, error) {
	if s.failMute != nil {
		return -1, nil, s.failMute
	}
	s.misused = s.misused || s.muted
	s.muted = true
	s.mutes++
	return fakeIntr, func() error {
		s.misused = s.misused || !s.muted || s.inRaw
		s.muted = false
		s.restores++
		return s.failRestore
	}, nil
}

func (s *slowPaste) raw() (func() error, error) {
	if s.failRaw != nil {
		return nil, s.failRaw
	}
	s.misused = s.misused || !s.muted || s.inRaw
	s.inRaw = true
	return func() error {
		s.misused = s.misused || !s.inRaw
		s.inRaw = false
		return s.failCooked
	}, nil
}

func (s *slowPaste) discard(window time.Duration, intr int) (int, bool, bool, error) {
	s.misused = s.misused || !s.inRaw || window != linkQuiet
	s.rounds++
	if len(s.parts) > 0 {
		s.queue = append(s.queue, s.parts[0]...)
		s.parts = s.parts[1:]
	}
	// Kesme karakteri metin sayılmaz, ayrıca bildirilir; verilmemişse (-1) o da sıradan bir bayttır.
	blank, cut := linkBlank, false
	if intr >= 0 {
		blank += string(byte(intr))
		cut = bytes.IndexByte(s.queue, byte(intr)) >= 0
	}
	n, text := len(s.queue), strings.Trim(string(s.queue), blank) != ""
	s.queue = nil
	return n, text, cut, s.failDiscard
}

func (s *slowPaste) Read(p []byte) (int, error) {
	s.misused = s.misused || s.inRaw
	ends := "\n"
	if s.muted {
		ends = "\n\x03"
	}
	if bytes.IndexAny(s.queue, ends) < 0 && s.answer != nil {
		s.queue = append(s.queue, s.answer()...)
		s.answer = nil
	}
	end := bytes.IndexAny(s.queue, ends) + 1
	if end == 0 {
		s.blocked = true
		return 0, io.EOF
	}
	n := copy(p, s.queue[:end])
	s.queue = s.queue[n:]
	return n, nil
}

// Terminale yapıştırılan metnin kalanı bağlantı satırından sonra, parça parça varabilir. Bağlantı, terminal
// art arda linkSilence tur sustuktan sonra okunmuş sayılır; o zamana kadar boşluktan başka bir bayt geldiyse
// okunmuş sayılmaz. Komut biterken (finish) terminal yine o kadar susana kadar gelen her bayt, satır sonu
// gelmemiş olanla birlikte, atılır: metnin kalanı yolda olabilir ve komut çıktıktan sonra varan satır
// kabuğa kalırdı. Okunmayan bağlantının ardından terminal, boşaltma bitene kadar susturulmuş kalır; okunan
// bağlantının ardından hemen eski kipine döner. Komut, kuyrukta satır beklerken okuyucudan okumaz (asılı
// kalırdı).
func TestReadLinkSettles(t *testing.T) {
	const (
		link   = "kuantbtc:rkuant1qxyz?amount=1"
		notice = "Terminalden girdi gelmeyi sürdürüyor"
	)
	long := strings.Repeat("x", 2*maxLinkTail) + "\n"
	blanks := func(n int) []string { return append([]string{link + "\n"}, slices.Repeat([]string{"\n"}, n)...) }
	silence := func(n int) []string { return slices.Repeat([]string{""}, n) }
	// parts'ın ilki bağlantı satırıyla birlikte, kalanı sırayla sonraki turlarda varır (boş parça: o turda
	// bir şey gelmez). decide bağlantının okunup okunmadığına kaç turda karar verildiğidir, drain komut
	// biterken kaç tur beklendiği; late komut bittiğinde henüz varmamış parça sayısıdır, told girdinin
	// sürdüğünün kullanıcıya söylendiğini gösterir.
	for _, c := range []struct {
		name          string
		parts         []string
		ok            bool
		decide, drain int
		late          int
		told          bool
	}{
		// Bağlantı, terminal linkSilence tur sustuktan sonra okunmuş sayılır; gelen boşluk sessizliği yeniden
		// başlatır.
		{"tek satır", []string{link + "\n"}, true, linkSilence, linkSilence, 0, false},
		{"yalnızca boş satırlar", []string{link + "\r\n", "\n", " \t\n\n"}, true, 2 + linkSilence, linkSilence, 0, false},
		{"sınırdaki boşluk", []string{link + "\n", strings.Repeat("\n", maxLinkTail)}, true, 1 + linkSilence, linkSilence, 0, false},
		{"sessizliği bölen boş satır", []string{link + "\n", "\n", "", "", "\n"}, true, 4 + linkSilence, linkSilence, 0, false},
		{"susmadan önce biten boş satırlar", blanks(linkSettleRounds - 1), true, linkSettleRounds - 1 + linkSilence, linkSilence, 0, false},
		// Bağlantı okunduktan sonra varan satır da komut biterken atılır.
		{"sustuktan sonra varan satır", slices.Concat([]string{link + "\n", "\n"}, silence(linkSilence), []string{"evet\n"}), true,
			1 + linkSilence, 1 + linkSilence, 0, false},
		// Boşluktan başka bir bayt: karar o turda verilir, kalanı komut biterken atılır.
		{"aynı anda varan ikinci satır", []string{link + "\nevet\n"}, false, 1, linkSilence, 0, false},
		{"geç varan ikinci satır", []string{link + "\n", "evet\n"}, false, 1, linkSilence, 0, false},
		{"boş satırdan sonra varan satır", []string{link + "\n", "\r\n", "evet\n"}, false, 2, linkSilence, 0, false},
		// Kısa bir sessizlik bağlantıyı okutmaz: takılan bir uzak bağlantıda metnin kalanı geç varır.
		{"kısa sessizlikten sonra varan satır", slices.Concat([]string{link + "\n"}, silence(linkSilence-1), []string{"evet\n"}), false,
			linkSilence, linkSilence, 0, false},
		{"boş satır ve kısa sessizlikten sonra varan satır", slices.Concat([]string{link + "\n", "\n"}, silence(linkSilence-1), []string{"evet\n"}), false,
			1 + linkSilence, linkSilence, 0, false},
		{"satır sonu gelmemiş ikinci satır", []string{link + "\n", "yarım"}, false, 1, linkSilence, 0, false},
		{"bağlantı olmayan ilk satır", []string{"bozuk\n", "./qbtc-wallet send -to x -amount 1\nevet\n"}, false, 1, linkSilence, 0, false},
		{"boş ilk satır", []string{"\n", link + "\n"}, false, 1, linkSilence, 0, false},
		{"sınırı aşan boşluk", []string{link + "\n", strings.Repeat("\n", maxLinkTail+1)}, false, 1, linkSilence, 0, false},
		{"sınırı turlar boyunca aşan boşluk", []string{link + "\n", strings.Repeat("\n", maxLinkTail), "\n"}, false, 2, linkSilence, 0, false},
		{"kesilmeyen boş satırlar", blanks(linkSettleRounds + 5), false, linkSettleRounds, 5 + linkSilence, 0, false},
		// Reddedildikten sonra varan parçalar da atılır; kısa bir sessizlik boşaltmayı bitirmez ve
		// boşaltmanın üst sınırı yoktur (uzun sürerse kullanıcıya söylenir).
		{"reddedildikten sonra varan satırlar", []string{link + "\n", long, "geç\n", "daha geç\n", "yarım"}, false, 1, 3 + linkSilence, 0, false},
		{"kısa sessizliklerle bölünen girdi", slices.Concat([]string{link + "\n", long, "geç\n"}, silence(linkSilence-1), []string{"çok geç\n"}), false,
			1, 1 + (linkSilence - 1) + 1 + linkSilence, 0, false},
		{"üst sınırı olmayan boşaltma", blanks(5 * linkSettleRounds), false, linkSettleRounds, 4*linkSettleRounds + linkSilence, 0, true},
		{"söylenmeden biten boşaltma", blanks(2 * linkSettleRounds), false, linkSettleRounds, linkSettleRounds + linkSilence, 0, false},
		// Sınır: terminal linkSilence tur sustuktan sonra varan girdi görülmez.
		{"uzun sessizlikten sonra varan girdi", slices.Concat([]string{link + "\n", "evet\n"}, silence(linkSilence), []string{"geç\n"}), false, 1, linkSilence, 1, false},
	} {
		q := &slowPaste{queue: []byte(c.parts[0]), parts: c.parts[1:]}
		var errb bytes.Buffer
		a := &app{in: bufio.NewReader(q), err: &errb, tty: fakeTTY, queue: q}
		got, err := a.readLink()
		switch {
		case c.ok && (err != nil || got != link):
			t.Errorf("%s: %q (%v)", c.name, got, err)
		case !c.ok && (err == nil || got != "" || !strings.Contains(err.Error(), manyLines)):
			t.Errorf("%s: %q, beklenen hata %q (%v)", c.name, got, manyLines, err)
		}
		// Okunan bağlantının ardından terminal eski kipindedir; okunmayanın ardından susturulmuş kalır.
		if q.rounds != c.decide || q.muted == c.ok || q.inRaw || !a.drain {
			t.Errorf("%s: karar %d turda verildi (beklenen %d); terminal susturulmuş: %v, ham kipte: %v", c.name, q.rounds, c.decide, q.muted, q.inRaw)
		}
		a.finish()
		// Komut bittiğinde kuyruk boşaltılmış, terminal eski kipine dönmüştür.
		mutes := 1
		if c.ok {
			mutes = 2
		}
		if drained := q.rounds - c.decide; drained != c.drain || len(q.parts) != c.late || len(q.queue) != 0 || a.in.Buffered() != 0 ||
			q.muted || q.inRaw || q.mutes != mutes || q.restores != mutes || q.blocked || q.misused {
			t.Errorf("%s: komut biterken %d tur beklendi (beklenen %d), %d parça varmadı (beklenen %d), kuyrukta %d ve okuyucuda %d bayt kaldı; "+
				"terminal %d kez susturuldu ve %d kez geri alındı (beklenen %d), okuma asılı kaldı: %v, kipler karıştı: %v",
				c.name, drained, c.drain, len(q.parts), c.late, len(q.queue), a.in.Buffered(), q.mutes, q.restores, mutes, q.blocked, q.misused)
		}
		if told := strings.Count(errb.String(), notice); told > 1 || (told == 1) != c.told || strings.Count(errb.String(), "Ödeme bağlantısı: ") != 1 ||
			strings.Contains(errb.String(), "uyarı") {
			t.Errorf("%s: girdinin sürdüğü %d kez söylendi (beklenen: %v); standart hata %q", c.name, told, c.told, errb.String())
		}
	}
	// Soru sırasında basılan kesme tuşu satır sonu beklenmeden okunur. Bağlantı satırının ardından, terminal
	// susmadan basılan tuş da soruyu keser; iki kez basılan ya da basılı tutulan tuş yine tuştur. Ardından
	// boşluktan ve o tuştan başka girdi geldiyse o bir tuş değil, yapıştırılmış bir metindir. Terminal, komut
	// bitene kadar susturulmuş kalır. rounds karar verilene ve komut bitene kadar geçen turların toplamıdır.
	for _, c := range []struct {
		parts  []string
		cut    bool
		rounds int
	}{
		{[]string{"\x03"}, true, 2 * linkSilence},
		{[]string{link + "\x03"}, true, 2 * linkSilence},
		{[]string{"\x03\x03"}, true, 1 + 2*linkSilence},
		{[]string{"\x03", "\x03", "", "\x03"}, true, 3 + 2*linkSilence},
		{[]string{link + "\n", "\x03"}, true, 1 + 2*linkSilence},
		{[]string{link + "\n", " \r\n", "", "\x03\n"}, true, 3 + 2*linkSilence},
		// Basılı tutulan tuş: girdi kesilmese de, sınırı aşsa da soru kesilmiştir.
		{slices.Repeat([]string{"\x03"}, linkSettleRounds+6), true, linkSettleRounds + 5 + linkSilence},
		{[]string{"\x03", strings.Repeat("\x03", maxLinkTail+1)}, true, 1 + linkSilence},
		{[]string{"\x03evet\n"}, false, 1 + linkSilence},
		{[]string{"\x03", "yarım"}, false, 1 + linkSilence},
		{[]string{"\x03", "\n", "evet\n"}, false, 2 + linkSilence},
		{[]string{link + "\n", "\x03", "x"}, false, 2 + linkSilence},
	} {
		q := &slowPaste{queue: []byte(c.parts[0]), parts: c.parts[1:]}
		a := &app{in: bufio.NewReader(q), err: io.Discard, tty: fakeTTY, queue: q}
		got, err := a.readLink()
		if got != "" || !q.muted || errors.Is(err, errLinkCut) != c.cut || (!c.cut && (err == nil || !strings.Contains(err.Error(), manyLines))) {
			t.Errorf("kesme tuşu %.40q: %q, terminal susturulmuş: %v (%v)", c.parts, got, q.muted, err)
		}
		if a.finish(); q.muted || q.restores != 1 || len(q.queue) != 0 || len(q.parts) != 0 || q.rounds != c.rounds || q.blocked || q.misused {
			t.Errorf("kesme tuşu %.40q: komut bittiğinde terminal susturulmuş: %v, %d kez geri alındı, %d tur beklendi (beklenen %d), okuma asılı kaldı: %v, kipler karıştı: %v",
				c.parts, q.muted, q.restores, q.rounds, c.rounds, q.blocked, q.misused)
		}
	}
	// Satır sınırında bitmeyen ilk satır okunmaz; kalanı yine komut biterken atılır.
	over := &slowPaste{queue: []byte(strings.Repeat("x", maxLinkLine+100) + "\nevet\n")}
	a := &app{in: bufio.NewReader(over), err: io.Discard, tty: fakeTTY, queue: over}
	got, err := a.readLink()
	if a.finish(); err == nil || got != "" || !strings.Contains(err.Error(), "olamayacak kadar uzun") || over.blocked || over.misused || len(over.queue) != 0 ||
		over.rounds != 1+linkSilence || over.muted || over.restores != 1 {
		t.Errorf("sınırda bitmeyen ilk satır: %q, %d tur beklendi, kuyrukta %d bayt kaldı, terminal %d kez geri alındı (%v)", got, over.rounds, len(over.queue), over.restores, err)
	}
	// Terminal susturulamıyorsa (kuyruğu denetlenemeyen terminal) soru sorulmaz ve hiçbir şey okunmaz.
	q := &slowPaste{queue: []byte(link + "\n"), failMute: errors.ErrUnsupported}
	var errb bytes.Buffer
	a = &app{in: bufio.NewReader(q), err: &errb, tty: fakeTTY, queue: q}
	got, err = a.readLink()
	if a.finish(); !errors.Is(err, errors.ErrUnsupported) || got != "" || !strings.Contains(err.Error(), "bu terminalden okunamıyor") ||
		errb.Len() != 0 || string(q.queue) != link+"\n" || q.rounds+q.mutes+q.restores != 0 || a.drain {
		t.Errorf("susturulamayan terminal: %q, standart hata %q, kuyruk %q (%v)", got, errb.String(), q.queue, err)
	}
	// Kuyruk boşaltılamıyorsa bağlantı okunmuş sayılmaz; terminal yine de eski kipine döndürülür. Okuma
	// hatası veren kuyruk komut biterken bir kez daha denenir, hata sürerse boşaltma bırakılır.
	for _, c := range []struct {
		name   string
		q      *slowPaste
		rounds int
	}{
		{"ham kipe alınamayan terminal", &slowPaste{queue: []byte(link + "\n"), failRaw: errors.ErrUnsupported}, 0},
		{"boşaltılamayan kuyruk", &slowPaste{queue: []byte(link + "\n"), failDiscard: errors.ErrUnsupported}, 2},
		{"ham kipten döndürülemeyen terminal", &slowPaste{queue: []byte(link + "\n"), failCooked: errors.ErrUnsupported}, 2 * linkSilence},
	} {
		a := &app{in: bufio.NewReader(c.q), err: io.Discard, tty: fakeTTY, queue: c.q}
		got, err := a.readLink()
		if a.finish(); !errors.Is(err, errors.ErrUnsupported) || got != "" || !strings.Contains(err.Error(), "terminalin girdi kuyruğu denetlenemedi") ||
			c.q.muted || c.q.inRaw || c.q.restores != 1 || c.q.rounds != c.rounds || c.q.misused {
			t.Errorf("%s: %q, terminal %d kez geri alındı, %d tur beklendi (beklenen %d), kipler karıştı: %v (%v)", c.name, got, c.q.restores, c.q.rounds, c.rounds,
				c.q.misused, err)
		}
	}
	// Terminal eski kipine döndürülemiyorsa bağlantı okunmuş sayılmaz ve komut biterken kullanıcı uyarılır.
	q = &slowPaste{queue: []byte(link + "\n"), failRestore: errors.ErrUnsupported}
	a = &app{in: bufio.NewReader(q), err: &errb, tty: fakeTTY, queue: q}
	got, err = a.readLink()
	if a.finish(); !errors.Is(err, errors.ErrUnsupported) || got != "" || !strings.Contains(err.Error(), "terminal eski kipine döndürülemedi") || q.restores != 2 ||
		strings.Count(errb.String(), "uyarı: terminal eski kipine döndürülemedi") != 1 || !strings.Contains(errb.String(), "stty sane") {
		t.Errorf("geri alınamayan kip: %q, terminal %d kez geri alınmaya çalışıldı, standart hata %q (%v)", got, q.restores, errb.String(), err)
	}
}

// Belgelenen süreler (docs/CUZDAN.md) burada sabitlenir: bağlantıdan sonraki boş satırlar en çok 3 saniye
// sürebilir ve terminal yaklaşık 1 saniye sustuğunda susmuş sayılır (bağlantı okunurken ve komut biterken).
// İkisi de 0,15 saniyelik turlardan oluşur (linkQuiet; belgede yazmaz). Gerçek kuyruğun gerçekten
// beklediğini TestTerminalQueue sınar.
func TestReadLinkQuiet(t *testing.T) {
	round, blank, quiet := linkQuiet, linkSettleRounds*linkQuiet, linkSilence*linkQuiet
	if round != 150*time.Millisecond || blank != 3*time.Second || quiet < time.Second || quiet > 1200*time.Millisecond {
		t.Fatalf("bir tur %v (beklenen 0,15 sn), boş satırlar %v sürebiliyor (belgelenen 3 sn), terminal %v sustuğunda susmuş sayılıyor (belgelenen yaklaşık 1 sn)", round, blank, quiet)
	}
}

// tailKind bağlantı satırının ardından gelen baytları sınıflar: boşluk girdi sayılmaz, kesme karakteri
// basılan tuştur, başka her bayt metindir. Kesme karakteri olmayan terminalde (-1) hiçbir bayt tuş değildir.
func TestTailKind(t *testing.T) {
	for _, c := range []struct {
		tail      string
		intr      int
		text, cut bool
	}{
		{"", 0x03, false, false},
		{" \t\r\n", 0x03, false, false},
		{"\x03", 0x03, false, true},
		{" \x03\n\x03\r", 0x03, false, true},
		{"x", 0x03, true, false},
		{"\x03x", 0x03, true, true},
		{" x \x03", 0x03, true, true},
		{"\x00", 0x03, true, false},
		{"\v", 0x03, true, false},
		{"\x03", -1, true, false},
		{"\x03", 0x07, true, false},
		{"\a", 0x07, false, true},
		{"\xff", -1, true, false},
		{"\xff", 0xff, false, true},
	} {
		if text, cut := tailKind([]byte(c.tail), c.intr); text != c.text || cut != c.cut {
			t.Errorf("%q (kesme karakteri %#x): metin: %v, kesme: %v; beklenen %v, %v", c.tail, c.intr, text, cut, c.text, c.cut)
		}
	}
}

// Bağlantı terminalden okunduysa onay sorusu da susturulmuş terminalden okunur: yapıştırılan metnin geç
// varan kalanı o soruya yazılmış sayılır ve içindeki bir Ctrl-C komutu öldürmemelidir. Doğru kodun ardından
// terminal eski kipine döner; yanlış yanıtın ve kesme tuşunun ardından susturulmuş kalır ve komut biterken
// boşaltılır, kesme tuşunun etkisi de o zaman üretilir. Bağlantı komut satırından verildiyse terminale
// dokunulmaz.
func TestConfirmLinkHush(t *testing.T) {
	type asked struct {
		q           *slowPaste
		a           *app
		out         *bytes.Buffer
		ok          bool
		err         error
		interrupted int
	}
	// ask soruyu sorar; reply sorulan koddan yanıtı üretir, tail yanıttan sonra terminale varan parçalardır.
	ask := func(drain, repeat bool, reply func(code string) string, tail ...string) *asked {
		t.Helper()
		var errb bytes.Buffer
		r := &asked{q: &slowPaste{parts: tail}, out: &bytes.Buffer{}}
		r.q.answer = func() string {
			prompt := linkPrompt
			if repeat {
				prompt = linkRepeatPrompt
			}
			m := prompt.FindStringSubmatch(errb.String())
			if m == nil {
				t.Fatalf("soru beklenen biçimde değil: %q", errb.String())
			}
			return reply(m[1])
		}
		r.a = &app{in: bufio.NewReader(r.q), out: r.out, err: &errb, tty: fakeTTY, queue: r.q, drain: drain}
		r.a.interrupt = func() {
			// Tuşun etkisi terminal boşaltılıp eski kipine döndükten sonra üretilir.
			if r.q.muted || r.q.inRaw || r.q.rounds == 0 {
				t.Errorf("kesme, terminal boşaltılmadan ya da eski kipine dönmeden üretildi")
			}
			r.interrupted++
		}
		r.ok, r.err = r.a.confirmLink(repeat)
		return r
	}
	same := func(code string) string { return code + "\n" }
	// Doğru kod: terminal soru boyunca susturulur ve hemen eski kipine döner.
	for _, reply := range []func(string) string{same, func(code string) string { return " " + code + " \r\n" }} {
		if r := ask(true, false, reply); !r.ok || r.err != nil || r.q.mutes != 1 || r.q.restores != 1 || r.q.muted || r.q.rounds != 0 || r.q.misused {
			t.Errorf("doğru kod %q: onay %v, terminal %d kez susturuldu, %d kez geri alındı (%v)", reply("0000"), r.ok, r.q.mutes, r.q.restores, r.err)
		}
	}
	if r := ask(true, true, func(code string) string { return "yinele " + code + "\n" }); !r.ok || r.err != nil || r.q.muted {
		t.Errorf("yinelenen ödemede doğru yanıt: onay %v (%v)", r.ok, r.err)
	}
	// Yanlış yanıt: terminal susturulmuş kalır; komut biterken yanıtın ardından gelenler atılır.
	for _, c := range []struct {
		name   string
		repeat bool
		reply  func(string) string
		tail   []string
		drain  int
	}{
		{"başka kod", false, func(code string) string { return otherCode(code) + "\n" }, nil, linkSilence},
		{"evet", false, typed("evet\n"), nil, linkSilence},
		{"boş satır", false, typed("\n"), nil, linkSilence},
		{"yinelenen ödemede yalnızca kod", true, same, nil, linkSilence},
		{"yapıştırılan metnin geç varan kalanı", false, typed("yanlış\n"), []string{"\x03echo kabuğa kalan komut\n", "", "yarım"}, 3 + linkSilence},
	} {
		r := ask(true, c.repeat, c.reply, c.tail...)
		if r.ok || r.err != nil || !r.q.muted || r.q.restores != 0 {
			t.Errorf("%s: onay %v, terminal susturulmuş: %v (%v)", c.name, r.ok, r.q.muted, r.err)
		}
		if r.a.finish(); r.q.muted || r.q.mutes != 1 || r.q.restores != 1 || r.q.rounds != c.drain || len(r.q.parts) != 0 || r.interrupted != 0 || r.q.misused {
			t.Errorf("%s: komut biterken %d tur beklendi (beklenen %d), terminal %d kez geri alındı, kesme %d kez üretildi", c.name, r.q.rounds, c.drain, r.q.restores, r.interrupted)
		}
	}
	// Kesme tuşu: kodun ardından basılsa da onay değildir. Komut biterken terminal boşaltılır, eski kipine
	// döner ve tuşun etkisi üretilir.
	for _, reply := range []func(string) string{typed("\x03"), func(code string) string { return code + "\x03" }} {
		r := ask(true, false, reply)
		if r.ok || !errors.Is(r.err, errLinkCut) || !r.q.muted {
			t.Fatalf("kesme tuşu %q: onay %v, terminal susturulmuş: %v (%v)", reply("0000"), r.ok, r.q.muted, r.err)
		}
		code, err := r.a.cancelled()
		if r.a.finish(); code != exitError || err != nil || r.out.String() != "Vazgeçildi; hiçbir şey imzalanmadı.\n" || r.interrupted != 1 || r.q.muted ||
			r.q.restores != 1 || r.q.rounds != linkSilence || r.q.misused {
			t.Errorf("kesme tuşu %q: çıkış kodu %d (%v), standart çıktı %q, kesme %d kez üretildi, %d tur beklendi", reply("0000"), code, err, r.out.String(), r.interrupted, r.q.rounds)
		}
	}
	// Terminal susturulamıyorsa soru sorulmaz.
	r := &asked{q: &slowPaste{failMute: errors.ErrUnsupported, answer: func() string { return "0000\n" }}}
	var errb bytes.Buffer
	r.a = &app{in: bufio.NewReader(r.q), err: &errb, tty: fakeTTY, queue: r.q, drain: true}
	if ok, err := r.a.confirmLink(false); ok || !errors.Is(err, errors.ErrUnsupported) || !strings.Contains(err.Error(), "onay bu terminalden okunamıyor") ||
		errb.Len() != 0 || r.q.answer == nil {
		t.Errorf("susturulamayan terminal: onay %v, standart hata %q (%v)", ok, errb.String(), err)
	}
	// Bağlantı komut satırından verildiyse (terminalden okunmadıysa) terminal susturulmaz ve komut biterken
	// boşaltılmaz; kesme karakteri yanıtın sıradan bir baytıdır.
	if r := ask(false, false, same); !r.ok || r.err != nil || r.q.mutes != 0 {
		t.Errorf("komut satırından verilen bağlantı: onay %v, terminal %d kez susturuldu (%v)", r.ok, r.q.mutes, r.err)
	}
	if r := ask(false, false, func(code string) string { return code + "\x03\n" }); r.ok || r.err != nil || r.q.mutes != 0 {
		t.Errorf("komut satırından verilen bağlantı, kesme karakterli yanıt: onay %v (%v)", r.ok, r.err)
	} else if r.a.finish(); r.q.rounds != 0 || r.interrupted != 0 {
		t.Errorf("komut satırından verilen bağlantı: komut biterken terminal boşaltıldı (%d tur) ya da kesme üretildi (%d)", r.q.rounds, r.interrupted)
	}
}

// Onay kodu her soruda yeniden, işletim sisteminin rastgele kaynağından üretilir: dört hanedir (baştaki
// sıfırlar yazılır) ve bir sorudaki kod ötekinden kestirilemez. Yanıt yalnızca o sorunun koduyla tutar.
func TestConfirmLinkCode(t *testing.T) {
	const draws = 2000
	seen := map[string]bool{}
	leadingZero := 0
	for i := 0; i < draws; i++ {
		var errb bytes.Buffer
		a := &app{in: bufio.NewReader(strings.NewReader("evet\n")), err: &errb, tty: fakeTTY}
		repeat := i%2 == 1
		if ok, err := a.confirmLink(repeat); ok || err != nil {
			t.Fatalf("kod yazılmadan onaylandı: %v (%v)", ok, err)
		}
		prompt := linkPrompt
		if repeat {
			prompt = linkRepeatPrompt
		}
		m := prompt.FindStringSubmatch(errb.String())
		if m == nil {
			t.Fatalf("soru beklenen biçimde değil: %q", errb.String())
		}
		seen[m[1]] = true
		if m[1][0] == '0' {
			leadingZero++
		}
	}
	// 2000 çekilişte beklenen ayrı kod sayısı yaklaşık 1813, ilk hanesi sıfır olanların sayısı yaklaşık 200
	// (ölçünlü sapma 13); sınırlar rastlantıyla aşılmayacak kadar geniştir.
	if len(seen) < 1500 || leadingZero < 100 || leadingZero > 320 {
		t.Fatalf("%d çekilişte %d ayrı kod, %d tanesinin ilk hanesi sıfır: kod rastgele görünmüyor", draws, len(seen), leadingZero)
	}
	for _, repeat := range []bool{false, true} {
		for reply, want := range map[string]bool{"%s": !repeat, " %s \r": !repeat, "yinele %s": repeat, "  YINELE %s\t\r": repeat, "evet %s": false,
			"%s 1": false, "yinele  %s": false, "yinele": false, "yinele%s": false, "": false} {
			prompt := linkPrompt
			if repeat {
				prompt = linkRepeatPrompt
			}
			var errb bytes.Buffer
			step := answer(t, prompt, func(code string) string { return strings.ReplaceAll(reply, "%s", code) })
			a := &app{in: bufio.NewReader(&stepReader{steps: []func(string) string{step}, stderr: &errb}), err: &errb, tty: fakeTTY}
			if ok, err := a.confirmLink(repeat); ok != want || err != nil {
				t.Errorf("yanıt %q (yineleme %v): onay %v, beklenen %v (%v)", reply, repeat, ok, want, err)
			}
		}
	}
}

// Ödeme bağlantısıyla gönderim, etkileşimli: özet alıcının ve tutarın bağlantıdan okunduğunu söyler ve
// bağlantının geldiği yoldan bağımsız bir doğrulama ister; onay "evet" ile değil, soruyla birlikte
// üretilen kodla verilir. Bağlantının yanında verilen -to ve -amount beklenen değerlerdir.
func TestSendLink(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, other, miner := newAddress(t), newAddress(t), newAddress(t)
	n.fund(w.address)
	before := w.records()
	ask := func(steps []func(string) string, extra ...string) result {
		t.Helper()
		return cliSteps(t, fakeTTY, steps, append([]string{"send", "-wallet", w.path, "-node", n.url(), "-password-file", w.pass}, extra...)...)
	}
	idle := func() {
		t.Helper()
		if n.pooled() != 0 || !w.same(before) {
			t.Fatalf("imzalanmaması gereken istekten sonra havuzda %d işlem ya da cüzdanın kayıtları değişmiş", n.pooled())
		}
	}
	settle := func() {
		t.Helper()
		n.mine(1, miner)
		w.pending(n, "-close").want(t, exitConfirmed, "Durum: ONAYLANDI.")
		before = w.records()
	}
	link := linkTo(to, "?amount=7")

	// "evet", boş yanıt, kodun yanlışı ve "yinele" onay değildir.
	for _, reply := range []func(string) string{typed("evet\n"), typed("\n"), typed(""), typed("yinele\n"), answer(t, linkPrompt, otherCode),
		answer(t, linkPrompt, func(code string) string { return "evet " + code }), answer(t, linkPrompt, func(code string) string { return code + code })} {
		r := ask([]func(string) string{reply}, "-uri", link).want(t, exitError, "Gönderim özeti (regtest ağı)", "Alıcı:    "+to, groupAddress(to),
			"Tutar:    7.00000000 KUANTBTC", linkSummary, "Bağlantının yazımı ve adresin yazım denetimi tuttu", "tutarın yazım denetimi yoktur", linkWarning,
			linkAsk, "Vazgeçildi; hiçbir şey imzalanmadı.").unsigned(t).lacks(t, "Göndermek için evet yazın", plainWarning, "isteğe bağlı parametre", "Ödeme bağlantısı: ")
		if !linkPrompt.MatchString(r.err) || strings.Contains(r.out, "Gönderim özeti") {
			t.Fatalf("özet ve soru standart hatada değil:\n%v", r)
		}
	}
	idle()
	paid := ask([]func(string) string{code(t)}, "-uri", link).want(t, exitOK, linkSummary, "Nonce 1;", "İşlem imzalandı. Kimlik: ", "Düğüm işlemi havuza aldı")
	if strings.Contains(paid.out+paid.err, accountOf(t, to)) {
		t.Fatalf("çıktıda hesap kimliği var:\n%v", paid)
	}
	settle()
	if got := n.balance(to); got != 7*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}

	// QR yazımı (adres büyük harf), yok sayılan parametreler ve standart girdiden okunan bağlantı: özet
	// kanonik adresi gösterir. Bağlantıyla birlikte gelen ikinci satır (yapıştırılmış çok satırlı metin)
	// bağlantıyı da geçersiz kılar ve hiçbir şey sorulmaz; ayrıca yazılan "evet" soruyu yanıtlayamaz.
	second := linkTo(strings.ToUpper(to), "?opt-etiket=kahve&amount=1.5&OPT-X=")
	ask([]func(string) string{typed(second + "\nevet\n")}, "-uri", "-").want(t, exitUsage, "Ödeme bağlantısı: ", manyLines).unsigned(t).
		lacks(t, "Gönderim özeti", linkAsk, "Vazgeçildi", "Parola")
	ask([]func(string) string{typed(second + "\n"), typed("evet\n")}, "-uri", "-").want(t, exitError, "Ödeme bağlantısı: ", "Alıcı:    "+to+"\n", linkAsk,
		"Vazgeçildi; hiçbir şey imzalanmadı.").unsigned(t)
	idle()
	ask([]func(string) string{typed("  " + second + " \r\n"), code(t)}, "-uri", "-").want(t, exitOK, "Ödeme bağlantısı: ", "Alıcı:    "+to+"\n",
		"Tutar:    1.50000000 KUANTBTC", linkSummary, "Bağlantıda bu cüzdanın tanımadığı 2 isteğe bağlı parametre (opt-) vardı; yok sayıldı.", "Nonce 2;",
		"Düğüm işlemi havuza aldı")
	settle()

	// Tutar taşımayan bağlantı: tutar -amount ile verilir. Birlikte verilen -to beklenen alıcıdır.
	ask([]func(string) string{code(t)}, "-uri", linkTo(to, ""), "-amount", "2", "-to", strings.ToUpper(to)).want(t, exitOK,
		"Alıcı bir ödeme bağlantısından okundu; bağlantı tutar taşımıyor, tutar -amount ile verildi.", "Tutar:    2.00000000 KUANTBTC", linkWarning, "Nonce 3;").
		lacks(t, linkSummary)
	settle()
	if got := n.balance(to); got != 7*core.Coin+150_000_000+2*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}

	// Beklenen değerler bağlantıyı tutuyorsa özet gösterilir (yazım farkı uyuşmazlık değildir); tutmuyorsa
	// hiçbir şey sorulmaz.
	ask([]func(string) string{typed("\n")}, "-uri", linkTo(other, "?amount=3"), "-to", strings.ToUpper(other), "-amount", "3.00").want(t, exitError,
		"Alıcı:    "+other, linkSummary, "Vazgeçildi")
	for want, extra := range map[string][]string{
		"-to ile verilen adres ödeme bağlantısındaki alıcı değil (bağlantıdaki alıcı " + other + ")": {"-uri", linkTo(other, "?amount=3"), "-to", to},
		"-amount ile verilen tutar (3.00000001 KUANTBTC) ödeme bağlantısındaki tutar değil (3.00000000 KUANTBTC)": {"-uri", linkTo(other, "?amount=3"),
			"-amount", "3.00000001"},
		"ödeme bağlantısı tutar taşımıyor: tutarı -amount ile verin": {"-uri", linkTo(other, "")},
		"tanınmayan parametre (memo)":                                {"-uri", linkTo(other, "?amount=3&memo=fatura42")},
		"not, etiket ya da ödeme kimliği taşımaz":                    {"-uri", linkTo(other, "?label=Kahveci")},
		"tanınmayan parametre (req-kimlik)":                          {"-uri", linkTo(other, "?amount=3&req-kimlik=1")},
		"tutar sıfır olamaz":                                         {"-uri", linkTo(other, "?amount=0")},
		"tutar geçerli değil":                                        {"-uri", linkTo(other, "?amount=-3")},
		"tutar geçerli değil: ondalık ayırıcı nokta":                 {"-uri", linkTo(other, "?amount=92233720368.54775808")},
		"en çok 8 ondalık basamak":                                   {"-uri", linkTo(other, "?amount=3.000000001")},
		"amount parametresi birden çok kez verilmiş":                 {"-uri", linkTo(other, "?amount=3&amount=3")},
		"sorguda boş parametre var":                                  {"-uri", linkTo(other, "?")},
		`metin "kuantbtc:" ile başlamıyor`:                           {"-uri", "bitcoin:" + other + "?amount=3"},
		"bu metin bir adres, ödeme bağlantısı değil":                 {"-uri", other, "-amount", "3"},
		"metinde boşluk":                                             {"-uri", linkTo(other, "?amount=3") + " "},
		"şemadan hemen sonra adres gelmiyor":                         {"-uri", "kuantbtc://" + other},
		"-uri boş":                                                   {"-uri", "", "-to", other, "-amount", "3"},
		"-to boş":                                                    {"-uri", linkTo(other, "?amount=3"), "-to", ""},
		"-amount boş":                                                {"-uri", linkTo(other, "?amount=3"), "-amount", ""},
		`geçersiz tutar yazımı: "3,5"`:                               {"-uri", linkTo(other, "?amount=3"), "-amount", "3,5"},
		"-wallet gerekli":                                            nil,
		"standart girdide ödeme bağlantısı yok":                      {"-uri", "-"},
		"-yes ile ödeme bağlantısı komut satırından alınmaz":         {"-uri", linkTo(other, "?amount=3"), "-to", other, "-amount", "3", "-yes"},
		"-to ve -amount gerekli (bağlantıdakilerle aynı olmalıdır)":  {"-uri", "-", "-yes"},
		"-repeat-of ödeme bağlantısıyla yalnızca -yes ile":           {"-uri", linkTo(other, "?amount=3"), "-repeat-of", strings.Repeat("a", 64)},
	} {
		args := append([]string{"send", "-node", n.url(), "-password-file", w.pass}, extra...)
		if extra != nil {
			args = append(args, "-wallet", w.path)
		} else {
			args = append(args, "-uri", link)
		}
		r := cliSteps(t, fakeTTY, []func(string) string{typed("\n")}, args...).want(t, exitUsage, want).unsigned(t).lacks(t, "Gönderim özeti", linkAsk, "Parola")
		if r.out != "" {
			t.Fatalf("reddedilen bağlantı standart çıktıya yazdı (%v):\n%v", extra, r)
		}
	}
	// Adresin reddi, -to'nun reddi gibi 1'dir.
	for want, extra := range map[string][]string{
		"geçersiz ödeme bağlantısı: alıcı adresi: geçersiz adres":                                  {"-uri", linkTo(misspelled(other), "?amount=3")},
		"adres başka bir ağa ait: testnet adresi (önek tkuant), beklenen ağ regtest (önek rkuant)": {"-uri", linkTo(addressOn(t, "testnet", other), "?amount=3")},
		"mainnet adresi (önek kuant)":             {"-uri", linkTo(addressOn(t, "mainnet", other), "")},
		"büyük ve küçük harf karışık":             {"-uri", linkTo("R"+other[1:], "?amount=3")},
		"alıcı adresi geçerli değil":              {"-uri", linkTo(other, "?amount=3"), "-to", other + "q"},
		"tutar sıfırdan büyük olmalı":             {"-uri", linkTo(other, ""), "-amount", "0"},
		".json.yok":                               {"-uri", linkTo(other, "?amount=3"), "-wallet", w.path + ".yok"},
		"adres başka bir ağa ait: testnet adresi": {"-uri", linkTo(other, "?amount=3"), "-to", addressOn(t, "testnet", other)},
	} {
		args := append([]string{"send", "-wallet", w.path, "-node", n.url(), "-password-file", w.pass}, extra...)
		cliSteps(t, fakeTTY, []func(string) string{typed("\n")}, args...).want(t, exitError, want).unsigned(t).lacks(t, "Gönderim özeti", linkAsk, "Parola")
	}
	idle()
	if got := n.balance(other); got != 0 {
		t.Fatalf("öteki alıcının bakiyesi %d", got)
	}
}

// Onay yalnızca terminalden okunur: standart girdisi terminal olmayan komut, yanıt (ya da kodun kendisi)
// girdide hazır beklese de hiçbir şey okumaz, düğüme ve cüzdan dosyasına bakmaz. Bağlantıyı yazan,
// bağlantıyla aynı borudan onay da gönderebilirdi.
func TestSendLinkNeedsTerminal(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to := newAddress(t)
	n.fund(w.address)
	before := w.records()
	link := linkTo(to, "?amount=7")
	base := []string{"send", "-wallet", w.path, "-node", n.url(), "-password-file", w.pass}
	for _, c := range []struct {
		stdin string
		extra []string
	}{
		{"evet\n", []string{"-uri", link}},
		{"", []string{"-uri", link}},
		{link + "\nevet\n", []string{"-uri", "-"}},
		{link + "\n", []string{"-uri", "-"}},
		{"evet\n", []string{"-uri", link, "-to", to, "-amount", "7"}},
		{link + "\nevet\n", []string{"-uri", "-", "-to", to, "-amount", "7"}},
		{"evet\n", []string{"-uri", link, "-wallet", w.path + ".yok", "-node", "http://127.0.0.1:1"}},
	} {
		read := 0
		r := cliReply(t, func(string) string { read++; return c.stdin }, append(base, c.extra...)...).want(t, exitUsage, needsTerminal,
			"betikte -yes, -to, -amount ve -uri - birlikte kullanılır", "Hiçbir şey okunmadı ve imzalanmadı").unsigned(t).lacks(t, "Gönderim özeti", linkAsk, "Vazgeçildi")
		if read != 0 || r.out != "" {
			t.Fatalf("terminalsiz bağlantı gönderimi girdiyi okudu (%d kez) ya da standart çıktıya yazdı:\n%v", read, r)
		}
	}
	// Komutun gerçek girişi (run) de aynı şartı uygular: standart girdisi bir boru olan komut imzalamaz.
	stdin, feed, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if _, err := feed.WriteString("evet\n0000\n"); err != nil {
		t.Fatal(err)
	}
	feed.Close()
	var out, errb bytes.Buffer
	if code := run(append(base, "-uri", link), stdin, &out, &errb); code != exitUsage || !strings.Contains(errb.String(), needsTerminal) || out.Len() != 0 {
		t.Fatalf("borudan yanıtlanan bağlantı gönderimi: çıkış kodu %d\n--- stdout\n%s--- stderr\n%s", code, out.String(), errb.String())
	}
	if n.pooled() != 0 || !w.same(before) {
		t.Fatal("terminalsiz bağlantı gönderimi işlem imzaladı ya da kayıtları değiştirdi")
	}
	// Bağlantısız gönderim eskisi gibidir: "evet" standart girdiden okunur.
	cli(t, "evet\n", append(base, "-to", to, "-amount", "7")...).want(t, exitOK, "Göndermek için evet yazın: ", plainWarning, "Düğüm işlemi havuza aldı").
		lacks(t, linkSummary, linkAsk)
}

// Betik (-yes) bir ödeme bağlantısını ancak beklediği alıcıyı ve tutarı vererek öder; ikisi de
// bağlantıdakilerle aynı olmalıdır. Bağlantı yalnızca standart girdiden okunur: komut satırına yazılan
// bağlantı, tırnaksız bir değişkende seçeneklere bölünebilirdi.
func TestSendLinkScript(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, other, miner := newAddress(t), newAddress(t), newAddress(t)
	n.fund(w.address)
	before := w.records()
	link := linkTo(to, "?amount=7")
	pay := func(stdin string, extra ...string) result {
		t.Helper()
		args := []string{"send", "-wallet", w.path, "-node", n.url(), "-password-file", w.pass, "-yes", "-uri", "-"}
		return cli(t, stdin, append(args, extra...)...)
	}
	idle := func() {
		t.Helper()
		if n.pooled() != 0 || !w.same(before) {
			t.Fatalf("imzalanmaması gereken istekten sonra havuzda %d işlem ya da cüzdanın kayıtları değişmiş", n.pooled())
		}
	}
	settle := func() {
		t.Helper()
		n.mine(1, miner)
		w.pending(n, "-close").want(t, exitConfirmed, "Durum: ONAYLANDI.")
		before = w.records()
	}
	expected := []string{"-to", to, "-amount", "7"}

	// Beklenen değerler olmadan, ya da bağlantı komut satırındayken hiçbir şey okunmaz.
	for want, args := range map[string][]string{
		"-to ve -amount gerekli (bağlantıdakilerle aynı olmalıdır)": {"-yes", "-uri", "-"},
		"-yes ile ödeme bağlantısı ancak beklenen alıcı ve tutar":   {"-yes", "-uri", "-", "-to", to},
		"ancak beklenen alıcı ve tutar verilerek ödenir":            {"-yes", "-uri", "-", "-amount", "7"},
		"-yes ile ödeme bağlantısı komut satırından alınmaz":        {"-yes", "-uri", link, "-to", to, "-amount", "7"},
		"bağlantıyı standart girdiden verin (-uri -)":               {"-uri", link, "-yes", "-to", to, "-amount", "7", "-id", "fatura-1"},
		"-to boş: -uri ile birlikte verilen -to":                    {"-yes", "-uri", "-", "-to", "", "-amount", "7"},
		"-amount boş: -uri ile birlikte verilen -amount":            {"-yes", "-uri", "-", "-to", to, "-amount", ""},
		"-uri boş: ödeme bağlantısını ya da onu standart girdiden":  {"-yes", "-uri", "", "-to", to, "-amount", "7"},
		"-to ve -amount gerekli":                                    {"-yes", "-uri", link},
		`geçersiz tutar yazımı: "yedi"`:                             {"-yes", "-uri", "-", "-to", to, "-amount", "yedi"},
	} {
		read := 0
		r := cliReply(t, func(string) string { read++; return link + "\n" },
			append([]string{"send", "-wallet", w.path, "-node", n.url(), "-password-file", w.pass}, args...)...).want(t, exitUsage, want).unsigned(t)
		if read != 0 || r.out != "" {
			t.Fatalf("%v: reddedilen komut girdiyi okudu (%d kez) ya da standart çıktıya yazdı:\n%v", args, read, r)
		}
	}
	// Standart girdide tek bir bağlantı satırı olmalıdır.
	for want, stdin := range map[string]string{
		"standart girdide ödeme bağlantısı yok: ilk satır boş": "",
		"ilk satır boş":                        "\n" + link + "\n",
		"bağlantısından sonra başka girdi var": link + "\nevet\n",
		"sonra başka girdi var: bağlantı tek":  link + "\n" + link + "\n",
		"olamayacak kadar uzun":                link + strings.Repeat("x", 8192) + "\n",
		"metinde boşluk":                       linkTo(to, "?amount=7 -fee 40") + "\n",
		"metin 2048 bayttan uzun":              link + "&opt-a=" + strings.Repeat("x", 2048) + "\n",
		"tutar geçerli değil":                  linkTo(to, "?amount=7.") + "\n",
		"tanınmayan parametre (memo)":          link + "&memo=42\n",
		`metin "kuantbtc:" ile başlamıyor`:     to + "?amount=7\n",
		"bu metin bir adres, ödeme bağlantısı": to + "\n",
	} {
		if r := pay(stdin, expected...).want(t, exitUsage, want).unsigned(t); r.out != "" {
			t.Fatalf("girdi %.60q: reddedilen komut standart çıktıya yazdı:\n%v", stdin, r)
		}
	}
	// Bağlantı beklenen alıcıyı ya da tutarı göstermiyorsa hiçbir şey imzalanmaz (2); bağlantıdaki ya da
	// beklenen adres bozuksa 1.
	for _, c := range []struct {
		exit        int
		want, stdin string
		extra       []string
	}{
		{exitUsage, "-to ile verilen adres ödeme bağlantısındaki alıcı değil", linkTo(other, "?amount=7"), expected},
		{exitUsage, "(bağlantıdaki alıcı " + other + "); hiçbir şey imzalanmadı", linkTo(strings.ToUpper(other), "?amount=7"), expected},
		{exitUsage, "-amount ile verilen tutar (7.00000000 KUANTBTC) ödeme bağlantısındaki tutar değil (70.00000000 KUANTBTC)", linkTo(to, "?amount=70"), expected},
		{exitUsage, "ödeme bağlantısındaki tutar değil (7.00000001 KUANTBTC); hiçbir şey imzalanmadı", linkTo(to, "?amount=7.00000001"), expected},
		{exitUsage, "ödeme bağlantısındaki tutar değil (0.70000000 KUANTBTC)", linkTo(to, "?amount=0.7"), expected},
		{exitUsage, "-to ile verilen adres ödeme bağlantısındaki alıcı değil", link, []string{"-to", other, "-amount", "7"}},
		{exitError, "geçersiz ödeme bağlantısı: alıcı adresi: geçersiz adres", linkTo(misspelled(to), "?amount=7"), expected},
		{exitError, "adres başka bir ağa ait", linkTo(addressOn(t, "testnet", to), "?amount=7"), expected},
		{exitError, "alıcı adresi geçerli değil", link, []string{"-to", to + "q", "-amount", "7"}},
	} {
		if r := pay(c.stdin+"\n", c.extra...).want(t, c.exit, c.want).unsigned(t).lacks(t, "Gönderim özeti"); r.out != "" {
			t.Fatalf("%s: reddedilen komut standart çıktıya yazdı:\n%v", c.want, r)
		}
	}
	idle()

	// Beklenen değerleri tutan bağlantı sorulmadan ödenir; özet standart çıktıdadır. Boru satır sonunu
	// CR LF ile, çevresinde boşlukla verebilir; adres ve tutar başka yazımla da aynı değerdir.
	first := pay(" "+linkTo(strings.ToUpper(to), "?AMOUNT=7.0&opt-a=1")+" \r\n", "-to", to, "-amount", "7.00", "-id", "fatura-1").want(t, exitOK,
		"Gönderim özeti (regtest ağı)", "Alıcı:    "+to+"\n", "Tutar:    7.00000000 KUANTBTC", "İstek kimliği: fatura-1", linkSummary,
		"tanımadığı 1 isteğe bağlı parametre (opt-) vardı", linkWarning, "Düğüm işlemi havuza aldı").lacks(t, linkAsk, plainWarning, "Ödeme bağlantısı: ")
	if !strings.Contains(first.out, "Gönderim özeti") || first.err != "" {
		t.Fatalf("-yes ile özet standart çıktıda değil ya da standart hataya yazıldı:\n%v", first)
	}
	settle()
	// Aynı istek kimliği aynı ödemedir (4). Bağlantı kimlikten önce denetlenir: bozuk ya da beklenen
	// değerleri tutmayan bağlantıyla yinelenen aynı istek 4 değil 2 alır; 2 "ödenmedi" demek değildir.
	pay(link+"\n", append(expected, "-id", "fatura-1")...).want(t, exitConfirmed, "istek kimliği fatura-1 ile ödeme zaten yapıldı").unsigned(t)
	pay(linkTo(to, "?amount=8")+"\n", append(expected, "-id", "fatura-1")...).want(t, exitUsage, "ödeme bağlantısındaki tutar değil").unsigned(t)
	pay(link+"&memo=x\n", append(expected, "-id", "fatura-1")...).want(t, exitUsage, "tanınmayan parametre (memo)").unsigned(t)
	// Kimliksiz aynı bağlantı yinelenen ödemedir: -repeat-of olmadan imzalanmaz (7).
	again := pay(link+"\n", expected...).want(t, exitConflict, "DİKKAT: bu alıcıya bu tutarda bir ödeme daha önce yapıldı", repeatHint+txidOf(t, first)).unsigned(t)
	if strings.Contains(again.out+again.err, "Gönderim özeti") {
		t.Fatalf("reddedilen yinelemede özet gösterildi:\n%v", again)
	}
	idle()
	// Tutar taşımayan bağlantıda tutar -amount'tur; beklenen alıcı yine denetlenir.
	pay(linkTo(other, "")+"\n", "-to", other, "-amount", "0.5").want(t, exitOK, "Alıcı:    "+other+"\n", "Tutar:    0.50000000 KUANTBTC",
		"Alıcı bir ödeme bağlantısından okundu; bağlantı tutar taşımıyor, tutar -amount ile verildi.", "Nonce 2;")
	settle()
	pay(linkTo(other, "")+"\n", "-to", to, "-amount", "0.5").want(t, exitUsage, "-to ile verilen adres ödeme bağlantısındaki alıcı değil").unsigned(t)
	idle()
	if to, other := n.balance(to), n.balance(other); to != 7*core.Coin || other != core.Coin/2 {
		t.Fatalf("alıcıların bakiyesi %d ve %d", to, other)
	}
	// Betik, yinelenen ödemeyi -repeat-of ile bilerek gönderir (etkileşimli kullanımda -repeat-of
	// bağlantıyla verilmez, TestSendLinkRepeat).
	pay(link+"\n", append(expected, "-repeat-of", txidOf(t, first))...).want(t, exitOK, linkSummary, "Nonce 3;", "Düğüm işlemi havuza aldı")
}

// Bağlantıyla istenen ödeme daha önce yapılmışsa etkileşimli kullanımda "yinele" sözcüğü kodla birlikte
// istenir: kod tek başına (olağan onay) ve "yinele" tek başına (bağlantıyla birlikte yapıştırılabilir)
// yetmez.
func TestSendLinkRepeat(t *testing.T) {
	n := newNode(t)
	w := newPurse(t)
	to, miner := newAddress(t), newAddress(t)
	n.fund(w.address)
	first := w.pay(n, to, "7", miner)
	before := w.records()
	link := linkTo(to, "?amount=7")
	ask := func(reply func(string) string) result {
		t.Helper()
		return cliSteps(t, fakeTTY, []func(string) string{reply}, "send", "-wallet", w.path, "-node", n.url(), "-password-file", w.pass, "-uri", link)
	}
	for _, reply := range []func(string) string{typed("yinele\n"), typed("evet\n"), typed(""),
		answer(t, linkRepeatPrompt, func(code string) string { return code }),
		answer(t, linkRepeatPrompt, func(code string) string { return "yinele " + otherCode(code) }),
		answer(t, linkRepeatPrompt, func(code string) string { return "evet " + code })} {
		r := ask(reply).want(t, exitError, "Gönderim özeti", linkSummary, "DİKKAT: bu alıcıya bu tutarda bir ödeme daha önce yapıldı", first, linkRepeatAsk,
			"Bu komut İKİNCİ bir ödeme gönderir.", "Vazgeçildi; hiçbir şey imzalanmadı.").unsigned(t)
		if strings.Contains(r.err, linkAsk) || strings.Contains(r.err, "Bilerek yinelemek için yinele yazın: ") {
			t.Fatalf("yinelenen bağlantı ödemesinde başka bir onay sorusu soruldu:\n%v", r)
		}
	}
	// -repeat-of etkileşimli bağlantı gönderiminde verilemez: yineleme sorusunu ve ikinci ödeme uyarısını
	// kaldırırdı, ve komut satırına tırnaksız yapıştırılan bir bağlantı metnine eklenebilir (alıcı, son
	// ödemenin kimliğini zincirden bilir).
	cliSteps(t, fakeTTY, []func(string) string{code(t)}, "send", "-wallet", w.path, "-node", n.url(), "-password-file", w.pass, "-uri", link, "-repeat-of", first).
		want(t, exitUsage, "-repeat-of ödeme bağlantısıyla yalnızca -yes ile (betikte) verilir", "Hiçbir şey imzalanmadı").unsigned(t).
		lacks(t, "Gönderim özeti", linkAsk, linkRepeatAsk)
	if n.pooled() != 0 || !w.same(before) {
		t.Fatalf("vazgeçilen yineleme işlem imzaladı (havuzda %d) ya da kayıtları değiştirdi", n.pooled())
	}
	ask(answer(t, linkRepeatPrompt, func(code string) string { return "yinele " + code })).want(t, exitOK, "Nonce 2;", "Düğüm işlemi havuza aldı")
	n.mine(1, miner)
	w.pending(n, "-close").want(t, exitConfirmed)
	if got := n.balance(to); got != 14*core.Coin {
		t.Fatalf("alıcının bakiyesi %d", got)
	}
	// Bağlantıyla yapılan ödeme istek kimliği taşımaz (-id verilmedikçe): o alıcıya o tutardaki kimlikli
	// istekleri, gözden geçirilene kadar durdurur.
	w.send(n, to, "7", "-id", "fatura-1").want(t, exitConflict, fmt.Sprintf(unreviewedWarning, 2)).unsigned(t)
}
