package wallet

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
)

// fixedMaster 00 01 … 1f baytlarıdır; fixedCode onun regtest yedek kodudur (bağımsız hesap:
// scripts/cuzdan_vektor.py ile aynı formül).
var fixedMaster = []byte{
	0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f,
	0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f,
}

const fixedCode = "kuantbtc-yedek-v1 regtest\n" +
	"0001 0203 0405 0607 0809 0a0b\n" +
	"0c0d 0e0f 1011 1213 1415 1617\n" +
	"1819 1a1b 1c1d 1e1f 165d 4855"

func TestRecoveryFormat(t *testing.T) {
	if RecoveryFields != 20 {
		t.Fatalf("kod %d parça, 20 bekleniyor (etiket, ağ, 18 grup)", RecoveryFields)
	}
	if code := EncodeRecovery("regtest", fixedMaster); code != fixedCode {
		t.Fatalf("kod %q, beklenen %q", code, fixedCode)
	}
	network, master, err := DecodeRecovery(fixedCode)
	if err != nil || network != "regtest" || !bytes.Equal(master, fixedMaster) {
		t.Fatalf("çözülen %q %x, %v", network, master, err)
	}
}

// Büyük-küçük harf ile grupların arasındaki boşluğun türü ve sayısı önemsizdir: kod tek satırda,
// sekmeyle ya da Windows satır sonlarıyla yazılabilir.
func TestDecodeRecoveryTolerant(t *testing.T) {
	for name, text := range map[string]string{
		"büyük harf":       strings.ToUpper(fixedCode),
		"tek satır":        strings.ReplaceAll(fixedCode, "\n", " "),
		"sekme ve CRLF":    "  " + strings.ReplaceAll(strings.ReplaceAll(fixedCode, " ", "\t"), "\n", "\r\n") + "\r\n",
		"her grup satırda": strings.ReplaceAll(fixedCode, " ", "\n"),
	} {
		network, master, err := DecodeRecovery(text)
		if err != nil || network != "regtest" || !bytes.Equal(master, fixedMaster) {
			t.Errorf("%s: %q %x, %v", name, network, master, err)
		}
	}
}

func TestDecodeRecoveryErrors(t *testing.T) {
	groups := strings.Fields(fixedCode)[2:]
	join := func(head string, g []string) string {
		return head + " " + strings.Join(g, " ")
	}
	for _, c := range []struct {
		name string
		text string
		want error
		in   string // hata iletisinde geçmesi gereken parça
	}{
		{"boş", "", ErrBadRecovery, "kuantbtc-yedek-v1"},
		{"etiketsiz", strings.Join(groups, " "), ErrBadRecovery, "kuantbtc-yedek-v1"},
		{"başka sürüm etiketi", join("kuantbtc-yedek-v2 regtest", groups), ErrBadRecovery, "kuantbtc-yedek-v1"},
		{"ağ adı yok", join("kuantbtc-yedek-v1", groups), ErrBadRecovery, "bilinmeyen ağ"},
		{"bilinmeyen ağ", join("kuantbtc-yedek-v1 signet", groups), ErrUnknownNetwork, "ağ adı gelmeli (testnet, regtest)"},
		{"mainnet", join("kuantbtc-yedek-v1 mainnet", groups), ErrMainnetClosed, "mainnet"},
		{"eksik grup", join("kuantbtc-yedek-v1 regtest", groups[:17]), ErrBadRecovery, "17 grup var"},
		{"fazla grup", join("kuantbtc-yedek-v1 regtest", append(slices.Clone(groups), "0000")), ErrBadRecovery, "19 grup var"},
		{"kısa grup", join("kuantbtc-yedek-v1 regtest", replace(groups, 4, "080")), ErrBadRecovery, "5. grup"},
		{"uzun grup", join("kuantbtc-yedek-v1 regtest", replace(groups, 17, "48555")), ErrBadRecovery, "18. grup"},
		{"onaltılık olmayan hane", join("kuantbtc-yedek-v1 regtest", replace(groups, 0, "000g")), ErrBadRecovery, "1. grup"},
		{"O harfi", join("kuantbtc-yedek-v1 regtest", replace(groups, 1, "O203")), ErrBadRecovery, "2. grup"},
		// Yazımı düzgün ama bir hanesi yanlış kod sağlamaya takılır.
		{"yanlış hane", flipGroup(fixedCode, 7, 2), ErrRecoveryChecksum, "sağlaması"},
		{"yanlış sağlama hanesi", flipGroup(fixedCode, 18, 3), ErrRecoveryChecksum, "sağlaması"},
		{"yer değiştirmiş iki grup", join("kuantbtc-yedek-v1 regtest", swap(groups, 2, 3)), ErrRecoveryChecksum, "sağlaması"},
		// Ağ adı sağlamaya girer: bir ağın kodu başka ağın koduna çevrilemez.
		{"ağ adı değiştirilmiş", join("kuantbtc-yedek-v1 testnet", groups), ErrRecoveryChecksum, "sağlaması"},
	} {
		network, master, err := DecodeRecovery(c.text)
		if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.in) || network != "" || master != nil {
			t.Errorf("%s: %q %x, hata %v; beklenen %v ve iletide %q", c.name, network, master, err, c.want, c.in)
		}
	}
}

// Hata iletisi yazılanı tekrarlamaz: kod boşluksuz ya da ağ adı unutularak yazıldığında bozuk
// görünen parça ana sırrın kendisidir ve ileti ekrana, yönlendirilmişse bir dosyaya gider.
func TestDecodeRecoveryErrorsDoNotEcho(t *testing.T) {
	groups := strings.Fields(fixedCode)[2:]
	digits := strings.Join(groups, "")
	for _, c := range []struct {
		name string
		text string
	}{
		{"boşluksuz kod", "kuantbtc-yedek-v1 regtest " + digits},
		{"ağ adı yok, boşluksuz kod", "kuantbtc-yedek-v1 " + digits},
		{"ağ adı yok", "kuantbtc-yedek-v1 " + strings.Join(groups, " ")},
		{"sekizer haneli gruplar", "kuantbtc-yedek-v1 regtest " + digits[:8] + " " + digits[8:16]},
		{"onaltılık olmayan hane", "kuantbtc-yedek-v1 regtest " + strings.Join(replace(groups, 0, "000g"), " ")},
		{"etiketsiz", strings.Join(groups, " ")},
	} {
		_, _, err := DecodeRecovery(c.text)
		if !errors.Is(err, ErrBadRecovery) {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		for _, typed := range []string{digits[:8], groups[0], "000g"} {
			if strings.Contains(err.Error(), typed) {
				t.Errorf("%s: hata iletisi yazılan haneleri (%q) taşıyor: %v", c.name, typed, err)
			}
		}
	}
}

func replace(groups []string, i int, with string) []string {
	out := slices.Clone(groups)
	out[i] = with
	return out
}

func swap(groups []string, i, j int) []string {
	out := slices.Clone(groups)
	out[i], out[j] = out[j], out[i]
	return out
}

// Bir ya da iki hanesi yanlış yazılmış kod için öneri doğru kodu ve değişen grupları verir.
// Beklenen sonuçlar aynı aramayı yapan bağımsız bir betikle bu girdiler için doğrulandı (yanlış
// eşleşme yok).
func TestRepairRecovery(t *testing.T) {
	for _, c := range []struct {
		name   string
		text   string
		groups []int
	}{
		{"tek hane", flipGroup(fixedCode, 5, 2), []int{5}},
		{"sağlamada tek hane", flipGroup(fixedCode, 17, 0), []int{17}},
		{"iki grupta iki hane", flipGroup(flipGroup(fixedCode, 3, 0), 17, 3), []int{3, 17}},
		{"aynı grupta iki hane", flipGroup(flipGroup(fixedCode, 9, 0), 9, 3), []int{9}},
	} {
		if _, _, err := DecodeRecovery(c.text); !errors.Is(err, ErrRecoveryChecksum) {
			t.Fatalf("%s: bozulmuş kod sağlamadan geçti: %v", c.name, err)
		}
		repairs, err := RepairRecovery(c.text)
		if err != nil || len(repairs) != 1 || repairs[0].Code != fixedCode || !slices.Equal(repairs[0].Groups, c.groups) {
			t.Errorf("%s: öneriler %+v, %v; beklenen tek öneri, gruplar %v", c.name, repairs, err, c.groups)
		}
	}

	// Üç hanesi yanlış kod için öneri yoktur (bu girdide yanlış eşleşme de çıkmaz).
	three := flipGroup(flipGroup(flipGroup(fixedCode, 1, 0), 2, 0), 3, 0)
	if repairs, err := RepairRecovery(three); err != nil || len(repairs) != 0 {
		t.Errorf("üç yanlış hane: öneriler %+v, %v", repairs, err)
	}
	// Sağlaması tutan kodun bir hanelik komşuları tutmaz: kodun kendisi öneri olarak dönmez.
	if repairs, err := RepairRecovery(fixedCode); err != nil || len(repairs) != 0 {
		t.Errorf("doğru kod: öneriler %+v, %v", repairs, err)
	}
	// Yazımı bozuk kodda arama yapılmaz.
	if _, err := RepairRecovery("kuantbtc-yedek-v1 regtest 0001"); !errors.Is(err, ErrBadRecovery) {
		t.Errorf("eksik kod: %v", err)
	}
}
