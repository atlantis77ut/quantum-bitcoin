package payuri

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
)

// vectorFile bağımsız betiğin (scripts/odeme_baglantisi_vektor.py) ürettiği testdata/vectors.json
// dosyasıdır. Betik Go kodunu çağırmaz; CI dosyayı betikle yeniden üretip karşılaştırır. İkisi
// birlikte: Go = dosya = betik.
type vectorFile struct {
	Generator       string            `json:"generator"`
	Scheme          string            `json:"scheme"`
	MaxLength       int               `json:"max_length"`
	AmountParameter string            `json:"amount_parameter"`
	OptionalPrefix  string            `json:"optional_prefix"`
	OptionalNameMax int               `json:"optional_name_max"`
	AmountDecimals  int               `json:"amount_decimals"`
	MaxAmount       string            `json:"max_amount"`
	HRP             map[string]string `json:"hrp"`
	Accounts        []struct {
		Name      string            `json:"name"`
		AccountID string            `json:"account_id"`
		Addresses map[string]string `json:"addresses"`
	} `json:"accounts"`
	Format []struct {
		Name    string `json:"name"`
		Network string `json:"network"`
		Address string `json:"address"`
		Amount  string `json:"amount"`
		Link    string `json:"link"`
		QR      string `json:"qr"`
	} `json:"format"`
	ParseValid []struct {
		Name      string `json:"name"`
		Network   string `json:"network"`
		Text      string `json:"text"`
		Address   string `json:"address"`
		AccountID string `json:"account_id"`
		Amount    string `json:"amount"`
		Ignored   int    `json:"ignored"`
	} `json:"parse_valid"`
	ParseInvalid []struct {
		Name    string `json:"name"`
		Network string `json:"network"`
		Text    string `json:"text"`
		Class   string `json:"class"`
		Why     string `json:"why"`
	} `json:"parse_invalid"`
	Amounts struct {
		Valid []struct {
			Text  string `json:"text"`
			Value string `json:"value"`
		} `json:"valid"`
		Invalid []struct {
			Text string `json:"text"`
			Why  string `json:"why"`
			Zero bool   `json:"zero"`
		} `json:"invalid"`
	} `json:"amounts"`
}

// Vektör dosyasındaki ret sınıfları: "adres" adresin çözülmesindeki rettir (address.ErrInvalid),
// "yazım" öteki her ret.
const (
	classAddress = "adres"
	classSyntax  = "yazım"
)

var networks = []string{"mainnet", "testnet", "regtest"}

func loadVectors(t testing.TB) *vectorFile {
	t.Helper()
	data, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields() // dosyaya eklenen ve burada okunmayan alan sınanmadan kalmasın
	var v vectorFile
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("vektör dosyası çözülemedi: %v", err)
	}
	if len(v.Accounts) < 2 || len(v.Format) < 30 || len(v.ParseValid) < 25 || len(v.ParseInvalid) < 120 ||
		len(v.Amounts.Valid) < 15 || len(v.Amounts.Invalid) < 30 {
		t.Fatalf("vektör dosyası beklenenden kısa: %d hesap, %d üretim, %d geçerli, %d geçersiz metin, %d geçerli, %d geçersiz tutar",
			len(v.Accounts), len(v.Format), len(v.ParseValid), len(v.ParseInvalid), len(v.Amounts.Valid), len(v.Amounts.Invalid))
	}
	return &v
}

// units vektördeki taban birim dizgesini okur.
func units(t testing.TB, text string) int64 {
	t.Helper()
	v, err := strconv.ParseInt(text, 10, 64)
	if err != nil || v < 0 || strconv.FormatInt(v, 10) != text {
		t.Fatalf("vektördeki tutar %q kanonik bir taban birim değil", text)
	}
	return v
}

// sample testnet'in ilk vektör hesabının adresi ve hesap kimliğidir.
func sample(t testing.TB, network string) (address.Address, string) {
	t.Helper()
	v := loadVectors(t)
	return address.Address(v.Accounts[0].Addresses[network]), v.Accounts[0].AccountID
}

func TestVectorHeader(t *testing.T) {
	v := loadVectors(t)
	if v.Generator != "scripts/odeme_baglantisi_vektor.py" {
		t.Errorf("üreten betik %q", v.Generator)
	}
	if v.Scheme != Scheme || v.MaxLength != MaxLen || v.AmountParameter != AmountParam || v.OptionalPrefix != OptionalPrefix ||
		v.OptionalNameMax != OptionalNameMax {
		t.Errorf("biçim sabitleri: dosyada %q %d %q %q %d", v.Scheme, v.MaxLength, v.AmountParameter, v.OptionalPrefix, v.OptionalNameMax)
	}
	if v.AmountDecimals != core.AmountDecimals || v.MaxAmount != strconv.FormatInt(math.MaxInt64, 10) {
		t.Errorf("tutar sabitleri: dosyada %d ondalık, en çok %s", v.AmountDecimals, v.MaxAmount)
	}
	if len(v.HRP) != len(networks) {
		t.Errorf("dosyada %d ağ", len(v.HRP))
	}
	for _, network := range networks {
		prefix, err := address.Prefix(network)
		if err != nil || v.HRP[network] != prefix {
			t.Errorf("%s öneki: dosyada %q, address paketinde %q (%v)", network, v.HRP[network], prefix, err)
		}
	}
	for _, a := range v.Accounts {
		if len(a.Addresses) != len(networks) {
			t.Errorf("%s: %d adres", a.Name, len(a.Addresses))
		}
		for _, network := range networks {
			got, err := address.Encode(network, a.AccountID)
			if err != nil || string(got) != a.Addresses[network] {
				t.Errorf("%s, %s: adres %q, dosyada %q (%v)", a.Name, network, got, a.Addresses[network], err)
			}
		}
	}
}

// Üretim: Go'nun yazdığı bağlantı ve QR yazımı betiğinkiyle bayt bayt aynıdır ve ikisi de aynı alıcıya
// ve tutara çözülür. Mainnet yazımı da sabittir, ama dışa açık işlevler mainnet'i reddeder.
func TestVectorFormat(t *testing.T) {
	v := loadVectors(t)
	seen := make(map[string]bool)
	for _, c := range v.Format {
		amount := units(t, c.Amount)
		addr := address.Address(c.Address)
		id, err := address.Decode(c.Network, c.Address)
		if err != nil {
			t.Fatalf("%s: vektördeki adres çözülemedi: %v", c.Name, err)
		}
		for _, form := range []struct {
			qr   bool
			want string
		}{{false, c.Link}, {true, c.QR}} {
			got, err := format(c.Network, addr, amount, form.qr)
			if err != nil || got != form.want {
				t.Errorf("%s (qr=%v): %q, beklenen %q (%v)", c.Name, form.qr, got, form.want, err)
				continue
			}
			back, err := parse(c.Network, got)
			if err != nil || back != (Request{Address: addr, AccountID: id, Amount: amount}) {
				t.Errorf("%s (qr=%v): geri okunan %+v (%v)", c.Name, form.qr, back, err)
			}
			public := Format
			if form.qr {
				public = FormatQR
			}
			out, err := public(c.Network, addr, amount)
			if c.Network == "mainnet" {
				if !errors.Is(err, ErrMainnetClosed) || out != "" {
					t.Errorf("%s (qr=%v): mainnet bağlantısı üretildi: %q (%v)", c.Name, form.qr, out, err)
				}
			} else if err != nil || out != form.want {
				t.Errorf("%s (qr=%v): dışa açık işlev %q verdi (%v)", c.Name, form.qr, out, err)
			}
		}
		// Kanonik yazım tümü küçük harftir; QR yazımında yalnızca adres büyür.
		if c.Link != strings.ToLower(c.Link) || !strings.HasPrefix(c.Link, Scheme+":"+c.Address) {
			t.Errorf("%s: kanonik yazım %q", c.Name, c.Link)
		}
		if want := Scheme + ":" + strings.ToUpper(c.Address) + strings.TrimPrefix(c.Link, Scheme+":"+c.Address); c.QR != want {
			t.Errorf("%s: QR yazımı %q, beklenen %q", c.Name, c.QR, want)
		}
		if (amount == 0) != !strings.Contains(c.Link, "?") {
			t.Errorf("%s: tutar %d, bağlantı %q", c.Name, amount, c.Link)
		}
		seen[c.Network+" "+c.Amount] = true
	}
	// Her ağ için tutarsız bağlantı, en küçük ve en büyük tutar ile tam sayı tutarlar (10 ve 100: sondaki
	// sıfırları tamsayı kısmından da atan bir yazım ikisini 1 yapardı) dosyadadır.
	for _, network := range networks {
		for _, amount := range []int64{0, 1, 10 * core.Coin, 100 * core.Coin, math.MaxInt64} {
			if !seen[network+" "+strconv.FormatInt(amount, 10)] {
				t.Errorf("%s: %d tutarlı üretim vektörü yok", network, amount)
			}
		}
	}
}

func TestVectorParseValid(t *testing.T) {
	v := loadVectors(t)
	for _, c := range v.ParseValid {
		want := Request{Address: address.Address(c.Address), AccountID: c.AccountID, Amount: units(t, c.Amount), Ignored: c.Ignored}
		got, err := parse(c.Network, c.Text)
		if err != nil || got != want {
			t.Errorf("%s: %+v, beklenen %+v (%v)", c.Name, got, want, err)
			continue
		}
		if id, err := address.Decode(c.Network, c.Address); err != nil || id != c.AccountID {
			t.Errorf("%s: vektördeki adres %q kimliğe çözülmüyor (%v)", c.Name, c.Address, err)
		}
		public, err := Parse(c.Network, c.Text)
		if c.Network == "mainnet" {
			if !errors.Is(err, ErrMainnetClosed) || errors.Is(err, ErrInvalid) || public != (Request{}) {
				t.Errorf("%s: mainnet bağlantısı kabul edildi: %+v (%v)", c.Name, public, err)
			}
		} else if err != nil || public != want {
			t.Errorf("%s: dışa açık işlev %+v verdi (%v)", c.Name, public, err)
		}
	}
}

// Reddedilen her metin ErrInvalid'dir ve ret sınıfı betiğinkiyle aynıdır: adresin çözülmesindeki ret
// address.ErrInvalid'dir (cüzdan 1 ile biter), öteki retler değildir (cüzdan 2 ile biter).
func TestVectorParseInvalid(t *testing.T) {
	v := loadVectors(t)
	classes := make(map[string]int)
	for _, c := range v.ParseInvalid {
		got, err := parse(c.Network, c.Text)
		if !errors.Is(err, ErrInvalid) || got != (Request{}) {
			t.Errorf("%s (%s): reddedilmedi: %+v (%v)", c.Name, c.Why, got, err)
			continue
		}
		if c.Class != classAddress && c.Class != classSyntax {
			t.Errorf("%s: bilinmeyen ret sınıfı %q", c.Name, c.Class)
		}
		if isAddress := errors.Is(err, address.ErrInvalid); isAddress != (c.Class == classAddress) {
			t.Errorf("%s: ret sınıfı %q, hata %v", c.Name, c.Class, err)
		}
		classes[c.Class]++
		if c.Network != "mainnet" {
			if _, err := Parse(c.Network, c.Text); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: dışa açık işlev reddetmedi (%v)", c.Name, err)
			}
		}
	}
	if classes[classAddress] < 15 || classes[classSyntax] < 100 {
		t.Errorf("ret sınıfları: %v", classes)
	}
}

// Tutar yazımı cüzdanın -amount yazımıdır (core.ParseAmount): betiğin kabul ettiği her yazımı
// core.ParseAmount aynı değere çevirir, reddettiğini reddeder. Tek fark sıfırdır: yazımı geçerlidir,
// ama bağlantı sıfır tutar taşıyamaz.
func TestVectorAmounts(t *testing.T) {
	v := loadVectors(t)
	addr, id := sample(t, "testnet")
	head := Scheme + ":" + string(addr) + "?" + AmountParam + "="
	for _, c := range v.Amounts.Valid {
		want := units(t, c.Value)
		if want == 0 {
			t.Fatalf("geçerli tutar %q sıfır", c.Text)
		}
		if got, err := core.ParseAmount(c.Text); err != nil || got != want {
			t.Errorf("core.ParseAmount(%q) = %d, beklenen %d (%v)", c.Text, got, want, err)
		}
		got, err := parse("testnet", head+c.Text)
		if err != nil || got != (Request{Address: addr, AccountID: id, Amount: want}) {
			t.Errorf("tutar %q: %+v (%v)", c.Text, got, err)
		}
		if back, err := core.ParseAmount(shortAmount(want)); err != nil || back != want {
			t.Errorf("tutar %q: en kısa yazım %q geri okunmuyor (%v)", c.Text, shortAmount(want), err)
		}
	}
	zeros := 0
	for _, c := range v.Amounts.Invalid {
		if strings.ContainsAny(c.Text, "&=?#") {
			t.Fatalf("geçersiz tutar %q bağlantıya gömülemez", c.Text)
		}
		got, err := core.ParseAmount(c.Text)
		if c.Zero {
			zeros++
			if err != nil || got != 0 {
				t.Errorf("core.ParseAmount(%q) = %d (%v): sıfır bekleniyordu", c.Text, got, err)
			}
		} else if !errors.Is(err, core.ErrBadAmountText) {
			t.Errorf("core.ParseAmount(%q) reddetmedi: %d (%v)", c.Text, got, err)
		}
		req, err := parse("testnet", head+c.Text)
		if !errors.Is(err, ErrInvalid) || errors.Is(err, address.ErrInvalid) || req != (Request{}) {
			t.Errorf("tutar %q (%s) bağlantıda reddedilmedi: %+v (%v)", c.Text, c.Why, req, err)
			continue
		}
		// İleti nedeni doğru söyler: yazımı bozuk tutara "sıfır olamaz" denmez, sıfıra "geçerli değil" denmez.
		// Boşluk ya da ASCII dışı karakter taşıyan tutar, tutara bakılmadan önce metin denetiminde reddedilir.
		msg := err.Error()
		printable := strings.IndexFunc(c.Text, func(r rune) bool { return r < 0x21 || r > 0x7e }) < 0
		if strings.Contains(msg, "tutar sıfır olamaz") != c.Zero || printable && strings.Contains(msg, "tutar geçerli değil") == c.Zero {
			t.Errorf("tutar %q (%s): ileti nedeni yanlış söylüyor: %s", c.Text, c.Why, msg)
		}
	}
	if zeros < 3 {
		t.Errorf("sıfır tutar vektörü: %d", zeros)
	}
}

func TestCheckNetwork(t *testing.T) {
	for _, network := range []string{"testnet", "regtest"} {
		if err := CheckNetwork(network); err != nil {
			t.Errorf("%s: %v", network, err)
		}
	}
	if err := CheckNetwork("mainnet"); !errors.Is(err, ErrMainnetClosed) {
		t.Errorf("mainnet: %v", err)
	}
	for _, network := range []string{"", "Testnet", "testnet ", "main", "signet"} {
		if err := CheckNetwork(network); !errors.Is(err, address.ErrUnknownNetwork) || errors.Is(err, ErrMainnetClosed) {
			t.Errorf("%q: %v", network, err)
		}
	}
}

// Mainnet kilidi: biçim deneyseldir, dışa açık işlevler mainnet'te ayrıştırmaz ve üretmez. Kilit metne
// bakılmadan uygulanır: geçerli bir mainnet bağlantısı da, bozuk bir metin de aynı hatayı alır ve hata
// ErrInvalid değildir (cüzdan onu yazım hatası diye bildirmez).
func TestMainnetClosed(t *testing.T) {
	addr, _ := sample(t, "mainnet")
	link, err := format("mainnet", addr, 5*core.Coin, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parse("mainnet", link); err != nil {
		t.Fatalf("mainnet yazımı iç işlevde ayrıştırılamadı: %v", err)
	}
	for _, text := range []string{link, strings.ToUpper(link), "", "kuantbtc:", "bozuk"} {
		got, err := Parse("mainnet", text)
		if !errors.Is(err, ErrMainnetClosed) || errors.Is(err, ErrInvalid) || errors.Is(err, address.ErrInvalid) || got != (Request{}) {
			t.Errorf("Parse(mainnet, %q) = %+v (%v)", text, got, err)
		}
	}
	for name, produce := range map[string]func(string, address.Address, int64) (string, error){"Format": Format, "FormatQR": FormatQR} {
		for _, amount := range []int64{0, 5 * core.Coin, -1} {
			if got, err := produce("mainnet", addr, amount); !errors.Is(err, ErrMainnetClosed) || got != "" {
				t.Errorf("%s(mainnet, %d) = %q (%v)", name, amount, got, err)
			}
		}
		if got, err := produce("signet", addr, 0); !errors.Is(err, address.ErrUnknownNetwork) || got != "" {
			t.Errorf("%s(signet) = %q (%v)", name, got, err)
		}
	}
	if got, err := Parse("signet", link); !errors.Is(err, address.ErrUnknownNetwork) || errors.Is(err, ErrInvalid) || got != (Request{}) {
		t.Errorf("Parse(signet) = %+v (%v)", got, err)
	}
	if got, err := parse("signet", link); !errors.Is(err, address.ErrUnknownNetwork) || got != (Request{}) {
		t.Errorf("parse(signet) = %+v (%v)", got, err)
	}
}

// Bir ağın bağlantısı başka bir ağda çözülmez: ret adresten gelir ve address.ErrWrongNetwork'tür.
func TestWrongNetwork(t *testing.T) {
	v := loadVectors(t)
	for _, from := range networks {
		for _, on := range networks {
			for _, amount := range []int64{0, core.Coin} {
				link, err := format(from, address.Address(v.Accounts[0].Addresses[from]), amount, false)
				if err != nil {
					t.Fatal(err)
				}
				for _, text := range []string{link, Scheme + ":" + strings.ToUpper(strings.TrimPrefix(link, Scheme+":"))} {
					got, err := parse(on, text)
					if from == on {
						// Büyük harfe çevrilen metinde "amount" adı da büyür: ad harf büyüklüğüne bakılmadan okunur.
						if err != nil || got.AccountID != v.Accounts[0].AccountID || got.Amount != amount {
							t.Errorf("%s bağlantısı kendi ağında: %+v (%v)", from, got, err)
						}
						continue
					}
					if !errors.Is(err, ErrInvalid) || !errors.Is(err, address.ErrInvalid) || !errors.Is(err, address.ErrWrongNetwork) || got != (Request{}) {
						t.Errorf("%s bağlantısı %s ağında: %+v (%v)", from, on, got, err)
					}
				}
			}
		}
	}
}

// Şemanın harf büyüklüğüne bakılmaz (RFC 3986): sekiz harfin 256 yazımı da kabul edilir. Karşılaştırma
// yalnızca ASCII'dir: Unicode'un harf eşlemesinde "k" olan Kelvin işareti (U+212A) şemayı tutturmaz.
func TestSchemeCase(t *testing.T) {
	addr, id := sample(t, "testnet")
	for mask := 0; mask < 1<<len(Scheme); mask++ {
		scheme := []byte(Scheme)
		for i := range scheme {
			if mask&(1<<i) != 0 {
				scheme[i] -= 'a' - 'A'
			}
		}
		got, err := parse("testnet", string(scheme)+":"+string(addr)+"?amount=2")
		if err != nil || got != (Request{Address: addr, AccountID: id, Amount: 2 * core.Coin}) {
			t.Fatalf("şema %q: %+v (%v)", scheme, got, err)
		}
	}
	if !strings.EqualFold("\u212auantbtc", Scheme) {
		t.Fatal("sınamanın varsayımı tutmuyor: Kelvin işareti k ile eşlenmiyor")
	}
	// Kelvin işareti, birleşen nokta, Kiril "с", tam genişlikli "ｋ", sıfır genişlikli boşluk.
	for _, scheme := range []string{"\u212auantbtc", "KUANTBTC\u0307", "kuantbt\u0441", "\uff4buantbtc", "kuantbtc\u200b"} {
		if got, err := parse("testnet", scheme+":"+string(addr)); !errors.Is(err, ErrInvalid) || errors.Is(err, address.ErrInvalid) || got != (Request{}) {
			t.Errorf("şema %q kabul edildi: %+v (%v)", scheme, got, err)
		}
	}
	// Parametre adı da yalnızca ASCII ile karşılaştırılır.
	for _, name := range []string{"\u212amount", "amount\u200b", "\uff41mount", "opt-\u212a"} {
		if got, err := parse("testnet", Scheme+":"+string(addr)+"?"+name+"=1"); !errors.Is(err, ErrInvalid) || got != (Request{}) {
			t.Errorf("parametre adı %q kabul edildi: %+v (%v)", name, got, err)
		}
	}
}

// Yazdırılabilir ASCII dışındaki her bayt (boşluk, denetim karakterleri, DEL, 0x80 ve üstü: geçersiz
// UTF-8 dahil) metnin neresinde olursa olsun bağlantıyı geçersiz kılar. Ret adresten önce gelir.
func TestOnlyPrintableASCII(t *testing.T) {
	addr, _ := sample(t, "testnet")
	link := Scheme + ":" + string(addr) + "?amount=12.5&opt-a=b"
	positions := []int{0, 3, len(Scheme), len(Scheme) + 1, len(Scheme) + 10, strings.Index(link, "?"), strings.Index(link, "=") + 1, len(link)}
	for b := 0; b < 256; b++ {
		if b >= 0x21 && b <= 0x7e {
			continue
		}
		for _, pos := range positions {
			for _, text := range []string{
				link[:pos] + string([]byte{byte(b)}) + link[pos:],                   // araya eklenmiş
				link[:pos] + string([]byte{byte(b)}) + link[min(pos+1, len(link)):], // yerine konmuş
			} {
				got, err := parse("testnet", text)
				if !errors.Is(err, ErrInvalid) || errors.Is(err, address.ErrInvalid) || got != (Request{}) {
					t.Fatalf("bayt %#02x, konum %d: %+v (%v)", b, pos, got, err)
				}
			}
		}
	}
}

// Tek baytı değişen bağlantı: adresteki her değişiklik reddedilir (adresin sağlaması), şemadaki ve
// parametre adındaki değişiklik yalnızca harf büyüklüğüyse aynı bağlantıdır. Tutarın sağlaması yoktur:
// tutarın içindeki bir değişiklik başka bir geçerli tutar verebilir, ama alıcıyı değiştiremez. Cüzdan
// bu yüzden tutarı özette gösterir ve betikten beklenen tutarı ayrıca ister.
func TestEverySingleByteChange(t *testing.T) {
	addr, id := sample(t, "testnet")
	const amountText = "12.5"
	link := Scheme + ":" + string(addr) + "?" + AmountParam + "=" + amountText
	want := Request{Address: addr, AccountID: id, Amount: 1250000000}
	if got, err := parse("testnet", link); err != nil || got != want {
		t.Fatalf("%+v (%v)", got, err)
	}
	addrStart := len(Scheme) + 1
	nameStart := addrStart + len(addr) + 1
	valueStart := nameStart + len(AmountParam) + 1
	otherAmounts := 0
	for i := 0; i < len(link); i++ {
		for b := 0; b < 256; b++ {
			if byte(b) == link[i] {
				continue
			}
			text := link[:i] + string([]byte{byte(b)}) + link[i+1:]
			got, err := parse("testnet", text)
			if err != nil {
				if !errors.Is(err, ErrInvalid) || got != (Request{}) {
					t.Fatalf("konum %d, bayt %#02x: %+v (%v)", i, b, got, err)
				}
				continue
			}
			caseOnly := lowerASCII(text) == link
			switch {
			case i >= valueStart:
				if got.Address != addr || got.AccountID != id || got.Ignored != 0 || got.Amount <= 0 {
					t.Fatalf("tutarda konum %d, bayt %#02x: %+v", i, b, got)
				}
				if got.Amount != want.Amount {
					otherAmounts++
				}
			case i < len(Scheme), i >= nameStart && i < nameStart+len(AmountParam):
				if !caseOnly || got != want {
					t.Fatalf("şemada ya da parametre adında konum %d, bayt %#02x kabul edildi: %+v", i, b, got)
				}
			default:
				// Ayırıcılar (":", "?", "=") ve adres: hiçbir değişiklik kabul edilmez.
				t.Fatalf("konum %d, bayt %#02x kabul edildi: %+v", i, b, got)
			}
		}
	}
	if otherAmounts == 0 {
		t.Error("tutardaki hiçbir değişiklik başka bir tutar vermedi: sınama varsayımını yitirmiş")
	}
	// Kırpılan bağlantı: tutarın içinden kesilen metin daha küçük bir geçerli tutar taşıyabilir
	// ("...=12.5" -> "...=12", "...=1"); alıcı yine değişmez. Adresin içinden kesilen metin reddedilir.
	accepted := map[string]int64{}
	for n := 0; n < len(link); n++ {
		got, err := parse("testnet", link[:n])
		if err != nil {
			continue
		}
		if got.Address != addr || got.AccountID != id {
			t.Fatalf("%d bayta kırpılan bağlantı başka bir alıcı verdi: %+v", n, got)
		}
		accepted[link[n:]] = got.Amount
	}
	if len(accepted) != 3 || accepted["?"+AmountParam+"="+amountText] != 0 || accepted["2.5"] != core.Coin || accepted[".5"] != 12*core.Coin {
		t.Errorf("kırpılmış bağlantılardan kabul edilenler (atılan kısım -> tutar): %v", accepted)
	}
}

func TestFormatRejects(t *testing.T) {
	v := loadVectors(t)
	testnet := address.Address(v.Accounts[0].Addresses["testnet"])
	regtest := address.Address(v.Accounts[0].Addresses["regtest"])
	for name, produce := range map[string]func(string, address.Address, int64) (string, error){"Format": Format, "FormatQR": FormatQR} {
		if got, err := produce("testnet", testnet, -1); err == nil || got != "" {
			t.Errorf("%s: negatif tutar: %q", name, got)
		}
		if got, err := produce("testnet", testnet, math.MinInt64); err == nil || got != "" {
			t.Errorf("%s: en küçük int64: %q", name, got)
		}
		if got, err := produce("testnet", regtest, 0); !errors.Is(err, address.ErrWrongNetwork) || got != "" {
			t.Errorf("%s: başka ağın adresi: %q (%v)", name, got, err)
		}
		for _, bad := range []string{"", "abc", string(testnet) + "q", string(testnet)[:len(testnet)-1], v.Accounts[0].AccountID, string(testnet) + "?amount=1",
			Scheme + ":" + string(testnet)} {
			if got, err := produce("testnet", address.Address(bad), 0); !errors.Is(err, address.ErrInvalid) || got != "" {
				t.Errorf("%s: geçersiz adres %q: %q (%v)", name, bad, got, err)
			}
		}
	}
	// Büyük harfli adres aynı adrestir; üretilen yazım yine kanoniktir.
	got, err := Format("testnet", address.Address(strings.ToUpper(string(testnet))), core.Coin)
	if want := Scheme + ":" + string(testnet) + "?amount=1"; err != nil || got != want {
		t.Errorf("büyük harfli adresten: %q, beklenen %q (%v)", got, want, err)
	}
}

func TestShortAmount(t *testing.T) {
	for v, want := range map[int64]string{
		1:                       "0.00000001",
		10:                      "0.0000001",
		101:                     "0.00000101",
		core.Coin / 2:           "0.5",
		core.Coin:               "1",
		core.Coin + 1:           "1.00000001",
		10 * core.Coin:          "10",
		10*core.Coin + 10:       "10.0000001",
		100 * core.Coin:         "100",
		1000 * core.Coin:        "1000",
		1250000000:              "12.5",
		9007199254740993:        "90071992.54740993", // 2^53 + 1: kayan noktayla yazılsa yuvarlanırdı
		math.MaxInt64:           "92233720368.54775807",
		math.MaxInt64 - 7:       "92233720368.547758",
		92233720368 * core.Coin: "92233720368",
		2100000000000000:        "21000000",
		2100000000000000 + 1:    "21000000.00000001",
	} {
		got := shortAmount(v)
		if got != want {
			t.Errorf("shortAmount(%d) = %q, beklenen %q", v, got, want)
		}
		if back, err := core.ParseAmount(got); err != nil || back != v {
			t.Errorf("shortAmount(%d) = %q geri okunmuyor: %d (%v)", v, got, back, err)
		}
	}
}

// Hata iletileri başkasının yazdığı metni taşımaz: bağlantı bir QR kodundan ya da bir iletiden gelir
// ve ileti ekrana yazılır. Tek istisna tanınmayan parametrenin adıdır: yalnızca harf, rakam ve tireden
// oluşan kısa bir adsa yazılır (kullanıcı hangi alanın eksik kalacağını görsün).
func TestErrorsDoNotEchoInput(t *testing.T) {
	addr, _ := sample(t, "testnet")
	head := Scheme + ":" + string(addr)
	const marker = "ZQXJ"
	for _, text := range []string{
		head + "?amount=12" + marker,
		head + "?amount=" + strings.Repeat("9", 40) + marker,
		head + "?memo=" + marker,
		head + "?me;mo" + marker + "=1",
		head + "?me%20mo" + marker + "=1",
		head + "?" + strings.Repeat("m", OptionalNameMax+1) + marker + "=1",
		head + "?opt-a=" + marker + "+",
		head + "?opt-a_" + marker + "=1",
		head + "?" + marker,
		head + "/" + marker,
		head + marker,
		Scheme + ":" + marker,
		marker + ":" + string(addr),
		marker,
		head + "?amount=1&amount=" + marker,
	} {
		_, err := parse("testnet", text)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%q reddedilmedi (%v)", text, err)
			continue
		}
		if msg := err.Error(); strings.Contains(strings.ToLower(msg), strings.ToLower(marker)) || strings.Contains(msg, string(addr)) {
			t.Errorf("%q: ileti girdiyi taşıyor: %s", text, msg)
		}
	}
	for text, shown := range map[string]string{
		head + "?memo=1":           "(memo)",
		head + "?MEMO=1":           "(memo)",
		head + "?req-tag=1":        "(req-tag)",
		head + "?amount=1&label=x": "(label)",
		head + "?opt-=1":           "(opt-)",
		head + "?opt=1":            "(opt)",
		head + "?a=1":              "(a)",
		head + "?=1":               "",
		head + "?me_mo=1":          "",
		head + "?m%65mo=1":         "",
		head + "?opt-a.b=1":        "",
		head + "?" + strings.Repeat("m", OptionalNameMax+1) + "=1": "",
	} {
		_, err := parse("testnet", text)
		if !errors.Is(err, ErrInvalid) || !errors.Is(err, ErrUnknownParameter) || errors.Is(err, address.ErrInvalid) {
			t.Errorf("%q: %v", text, err)
			continue
		}
		msg := err.Error()
		if shown != "" && !strings.Contains(msg, shown) || shown == "" && strings.Contains(msg, "(") {
			t.Errorf("%q: iletide parametre adı beklenen %q: %s", text, shown, msg)
		}
		if !strings.Contains(msg, "not, etiket ya da ödeme kimliği taşımaz") {
			t.Errorf("%q: ileti nedenini söylemiyor: %s", text, msg)
		}
	}
	// Öteki retler tanınmayan parametre değildir.
	for _, text := range []string{head + "?amount=0", head + "?amount=1&amount=1", head + "?opt-a=1&opt-a=1", head + "?", head + "?amount", "bitcoin:" + string(addr)} {
		if _, err := parse("testnet", text); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrUnknownParameter) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

// check kabul edilen bir metnin sonucunun tutarlı olduğunu denetler: sonuç alanları birbirini tutar ve
// sonuçtan yeniden üretilen bağlantı (iki yazımıyla) aynı alıcıya ve tutara çözülür.
func check(t *testing.T, network, text string, got Request) {
	t.Helper()
	if len(text) == 0 || len(text) > MaxLen {
		t.Fatalf("%d baytlık metin kabul edildi", len(text))
	}
	for i := 0; i < len(text); i++ {
		if text[i] < 0x21 || text[i] > 0x7e {
			t.Fatalf("yazdırılamayan bayt taşıyan metin kabul edildi: %q", text)
		}
	}
	if !strings.HasPrefix(lowerASCII(text), Scheme+":"+string(got.Address)) {
		t.Fatalf("%q: sonuçtaki adres %q metnin başında değil", text, got.Address)
	}
	if got.Amount < 0 || got.Ignored < 0 || (got.Amount == 0 && got.Ignored == 0) != !strings.Contains(text, "?") {
		t.Fatalf("%q: %+v", text, got)
	}
	if id, err := address.Decode(network, string(got.Address)); err != nil || id != got.AccountID {
		t.Fatalf("%q: adres %q kimliği %q vermiyor (%v)", text, got.Address, got.AccountID, err)
	}
	want := Request{Address: got.Address, AccountID: got.AccountID, Amount: got.Amount}
	for _, qr := range []bool{false, true} {
		link, err := format(network, got.Address, got.Amount, qr)
		if err != nil {
			t.Fatalf("%q: sonuç yeniden üretilemedi: %v", text, err)
		}
		if back, err := parse(network, link); err != nil || back != want {
			t.Fatalf("%q: yeniden üretilen %q başka bir sonuç verdi: %+v (%v)", text, link, back, err)
		}
	}
}

// Rastgele bozulmuş bağlantılar: ayrıştırıcı çökmez; kabul ettiği her metnin sonucu tutarlıdır ve
// bozulmamış bağlantının alıcısından başka bir alıcı hiçbir zaman çıkmaz (adresin sağlaması en çok
// dört karakterlik hatayı kesin yakalar; burada en çok üç bayt değişir).
func TestRandomMutations(t *testing.T) {
	v := loadVectors(t)
	rng := rand.New(rand.NewSource(20261225))
	const alphabet = "kuantbcKUANTBCqpzry9x8gf2tvdw0s3jn54he6m7l1QPZ?&=:%.-_~/#+ \x00\xffamountopt-AMOUNT0123456789"
	accepted, rejected := 0, 0
	for _, c := range v.ParseValid {
		if len(c.Text) > 200 {
			continue
		}
		for n := 0; n < 4000; n++ {
			text := []byte(c.Text)
			for k := 1 + rng.Intn(3); k > 0; k-- {
				switch i := rng.Intn(len(text)); rng.Intn(3) {
				case 0:
					text[i] = alphabet[rng.Intn(len(alphabet))]
				case 1:
					text = append(text[:i], text[i+1:]...)
				default:
					text = append(text[:i], append([]byte{alphabet[rng.Intn(len(alphabet))]}, text[i:]...)...)
				}
				if len(text) == 0 {
					break
				}
			}
			got, err := parse(c.Network, string(text))
			if err != nil {
				rejected++
				if !errors.Is(err, ErrInvalid) || got != (Request{}) {
					t.Fatalf("%q: %+v (%v)", text, got, err)
				}
				continue
			}
			accepted++
			if got.AccountID != c.AccountID {
				t.Fatalf("%q (kaynak %q): başka bir alıcı: %+v", text, c.Text, got)
			}
			check(t, c.Network, string(text), got)
		}
	}
	if accepted < 1000 || rejected < 10000 {
		t.Errorf("kabul edilen %d, reddedilen %d: sınama iki yolu da yeterince denemiyor", accepted, rejected)
	}
}

// FuzzParse: hiçbir girdi ayrıştırıcıyı çökertmez; kabul edilen her metnin sonucu tutarlıdır. Olağan
// sınamada (go test) yalnızca tohumlar koşar: vektör dosyasının bütün metinleri.
func FuzzParse(f *testing.F) {
	v := loadVectors(f)
	index := func(network string) uint8 {
		for i, name := range networks {
			if name == network {
				return uint8(i)
			}
		}
		f.Fatalf("bilinmeyen ağ %q", network)
		return 0
	}
	for _, c := range v.ParseValid {
		f.Add(index(c.Network), c.Text)
	}
	for _, c := range v.ParseInvalid {
		f.Add(index(c.Network), c.Text)
	}
	for _, c := range v.Format {
		f.Add(index(c.Network), c.QR)
	}
	f.Fuzz(func(t *testing.T, which uint8, text string) {
		network := networks[int(which)%len(networks)]
		got, err := parse(network, text)
		if err != nil {
			if !errors.Is(err, ErrInvalid) || got != (Request{}) {
				t.Fatalf("%q: %+v (%v)", text, got, err)
			}
			return
		}
		check(t, network, text, got)
	})
}
