package address

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"quantum-bitcoin/crypto"
)

// vectorFile bağımsız betiğin (scripts/adres_vektor.py) ürettiği testdata/vectors.json dosyasıdır.
// Betik Go kodunu çağırmaz; CI dosyayı betikle yeniden üretip karşılaştırır. İkisi birlikte:
// Go = dosya = betik.
type vectorFile struct {
	Generator       string            `json:"generator"`
	AccountIDTag    string            `json:"account_id_tag"`
	AccountIDPrefix string            `json:"account_id_prefix"`
	AccountType     string            `json:"account_type"`
	HRP             map[string]string `json:"hrp"`
	Bech32m         struct {
		Valid   []string `json:"valid"`
		Invalid []string `json:"invalid"`
	} `json:"bech32m"`
	Accounts []struct {
		Name            string            `json:"name"`
		PublicKey       *string           `json:"public_key"`
		PublicKeyRule   string            `json:"public_key_rule"`
		PublicKeySHA256 string            `json:"public_key_sha256"`
		AccountID       string            `json:"account_id"`
		Addresses       map[string]string `json:"addresses"`
	} `json:"accounts"`
	DecodeValid []struct {
		Network   string `json:"network"`
		Text      string `json:"text"`
		AccountID string `json:"account_id"`
		Canonical string `json:"canonical"`
	} `json:"decode_valid"`
	DecodeInvalid []struct {
		Network string `json:"network"`
		Text    string `json:"text"`
		Why     string `json:"why"`
	} `json:"decode_invalid"`
	InvalidIDs []struct {
		Text string `json:"text"`
		Why  string `json:"why"`
	} `json:"invalid_ids"`
	Chain struct {
		Network               string `json:"network"`
		SenderPublicKeyRule   string `json:"sender_public_key_rule"`
		ReceiverPublicKeyRule string `json:"receiver_public_key_rule"`
		SenderAddress         string `json:"sender_address"`
		ReceiverAddress       string `json:"receiver_address"`
		Sender                string `json:"sender"`
		Receiver              string `json:"receiver"`
		Amount                int64  `json:"amount"`
		Fee                   int64  `json:"fee"`
		ExpiryHeight          int64  `json:"expiry_height"`
		Nonce                 uint64 `json:"nonce"`
		Signature             string `json:"signature"`
		SigDomain             string `json:"sig_domain"`
		Body                  string `json:"body"`
		BodySHA256            string `json:"body_sha256"`
		WitnessSHA256         string `json:"witness_sha256"`
		TxID                  string `json:"txid"`
		SigningSHA256         string `json:"signing_sha256"`
	} `json:"chain"`
}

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
	if len(v.Accounts) < 3 || len(v.DecodeValid) < 6 || len(v.DecodeInvalid) < 40 || len(v.InvalidIDs) < 10 ||
		len(v.Bech32m.Valid) < 7 || len(v.Bech32m.Invalid) < 14 {
		t.Fatalf("vektör dosyası beklenenden kısa: %d hesap, %d geçerli, %d geçersiz, %d geçersiz kimlik",
			len(v.Accounts), len(v.DecodeValid), len(v.DecodeInvalid), len(v.InvalidIDs))
	}
	return &v
}

// ruleKey betikteki kural anahtarıdır: 61 blok SHA256(ad ‖ i), 1952 bayt.
func ruleKey(name string) []byte {
	key := make([]byte, 0, crypto.PublicKeySize)
	for i := uint32(0); i < crypto.PublicKeySize/sha256.Size; i++ {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], i)
		sum := sha256.Sum256(append([]byte(name), n[:]...))
		key = append(key, sum[:]...)
	}
	return key
}

func mustEncode(t testing.TB, network, id string) string {
	t.Helper()
	a, err := Encode(network, id)
	if err != nil {
		t.Fatalf("Encode(%s, %s): %v", network, id, err)
	}
	return string(a)
}

// sampleID sınamaların kendi kurduğu, bir anahtardan türetilmiş hesap kimliğidir.
func sampleID(label string) string {
	return crypto.AccountIDFromPublicKey(ruleKey(label))
}

// Önek tablosu, etiket ve tür baytı betiğin bildiğiyle aynıdır.
func TestVectorHeader(t *testing.T) {
	v := loadVectors(t)
	if !reflect.DeepEqual(v.HRP, prefixes) {
		t.Fatalf("önekler %v, betikte %v", prefixes, v.HRP)
	}
	for _, n := range networks {
		if p, err := Prefix(n); err != nil || p != v.HRP[n] {
			t.Fatalf("Prefix(%s) = %q, %v", n, p, err)
		}
	}
	if got := hex.EncodeToString([]byte{crypto.AccountTypeMLDSA65}); got != v.AccountType {
		t.Fatalf("tür baytı %s, betikte %s", got, v.AccountType)
	}
	// Kimlik kuralı dosyadaki alan önekinden yeniden kurulur: 01 ‖ SHA256(önek ‖ açık anahtar).
	prefix, err := hex.DecodeString(v.AccountIDPrefix)
	if err != nil || !bytes.HasSuffix(prefix, []byte(v.AccountIDTag)) || len(prefix) != 4+len(v.AccountIDTag) ||
		binary.BigEndian.Uint32(prefix) != uint32(len(v.AccountIDTag)) {
		t.Fatalf("alan öneki %q etiketle (%q) tutmuyor", v.AccountIDPrefix, v.AccountIDTag)
	}
	key := ruleKey("başlık sınaması")
	sum := sha256.Sum256(append(prefix, key...))
	if want := v.AccountType + hex.EncodeToString(sum[:]); crypto.AccountIDFromPublicKey(key) != want {
		t.Fatalf("kimlik %s, dosyadaki önekle hesaplanan %s", crypto.AccountIDFromPublicKey(key), want)
	}
}

func TestVectorAccounts(t *testing.T) {
	v := loadVectors(t)
	for _, a := range v.Accounts {
		t.Run(a.Name, func(t *testing.T) {
			var key []byte
			switch {
			case a.PublicKey != nil && a.PublicKeyRule == "":
				var err error
				if key, err = hex.DecodeString(*a.PublicKey); err != nil {
					t.Fatal(err)
				}
			case a.PublicKey == nil && a.PublicKeyRule != "":
				key = ruleKey(a.PublicKeyRule)
			default:
				t.Fatal("vektörde açık anahtar ya da kural tam olarak biri olmalı")
			}
			if sum := sha256.Sum256(key); hex.EncodeToString(sum[:]) != a.PublicKeySHA256 {
				t.Fatalf("açık anahtarın özeti %x, vektörde %s", sum, a.PublicKeySHA256)
			}
			id := crypto.AccountIDFromPublicKey(key)
			if id != a.AccountID || !crypto.IsValidAccountID(id) || len(id) != crypto.AccountIDLen {
				t.Fatalf("hesap kimliği %s, vektörde %s", id, a.AccountID)
			}
			if len(a.Addresses) != len(networks) {
				t.Fatalf("vektörde %d ağın adresi var, beklenen %d", len(a.Addresses), len(networks))
			}
			for _, n := range networks {
				got := mustEncode(t, n, id)
				if got != a.Addresses[n] {
					t.Fatalf("%s adresi %s, vektörde %s", n, got, a.Addresses[n])
				}
				if back, err := Decode(n, got); err != nil || back != id {
					t.Fatalf("%s adresi geri çözülmedi: %q, %v", n, back, err)
				}
				// Uzunluk sabittir: önek + ayırıcı + 53 veri + 6 sağlama karakteri.
				if want := len(v.HRP[n]) + 1 + 53 + 6; len(got) != want || !strings.HasPrefix(got, v.HRP[n]+"1q") {
					t.Fatalf("%s adresi %d karakter (%s), beklenen %d", n, len(got), got, want)
				}
			}
		})
	}
}

func TestVectorDecodeValid(t *testing.T) {
	v := loadVectors(t)
	for _, c := range v.DecodeValid {
		id, err := Decode(c.Network, c.Text)
		if err != nil || id != c.AccountID {
			t.Errorf("Decode(%s, %q) = %q, %v; beklenen %s", c.Network, c.Text, id, err, c.AccountID)
			continue
		}
		if got := mustEncode(t, c.Network, id); got != c.Canonical {
			t.Errorf("%q yeniden yazılınca %q, beklenen %q", c.Text, got, c.Canonical)
		}
	}
}

func TestVectorDecodeInvalid(t *testing.T) {
	v := loadVectors(t)
	for _, c := range v.DecodeInvalid {
		id, err := Decode(c.Network, c.Text)
		if err == nil || id != "" || !errors.Is(err, ErrInvalid) {
			t.Errorf("%s (%s ağı): Decode(%q) = %q, %v; beklenen ErrInvalid", c.Why, c.Network, c.Text, id, err)
			continue
		}
		// Başka bir ağın geçerli adresi ayrıca ErrWrongNetwork'tür; başka hiçbir ret öyle değildir.
		elsewhere := false
		for _, n := range networks {
			if _, err := Decode(n, c.Text); err == nil {
				elsewhere = true
			}
		}
		if errors.Is(err, ErrWrongNetwork) != elsewhere {
			t.Errorf("%s: ErrWrongNetwork %v, başka ağda geçerli %v (%v)", c.Why, errors.Is(err, ErrWrongNetwork), elsewhere, err)
		}
		if len(c.Text) > 12 && strings.Contains(err.Error(), c.Text) {
			t.Errorf("%s: hata iletisi girdiyi içeriyor: %v", c.Why, err)
		}
	}
}

func TestVectorInvalidAccountIDs(t *testing.T) {
	v := loadVectors(t)
	for _, c := range v.InvalidIDs {
		if crypto.IsValidAccountID(c.Text) {
			t.Errorf("%s: %q hesap kimliği sayıldı", c.Why, c.Text)
		}
		for _, n := range networks {
			if a, err := Encode(n, c.Text); !errors.Is(err, ErrAccountID) || a != "" {
				t.Errorf("%s: Encode(%s, %q) = %q, %v; beklenen ErrAccountID", c.Why, n, c.Text, a, err)
			}
		}
	}
}

// Zincir vektörünün metin ucu: API'deki adresler hesap kimliklerine çözülür. Kimlikten gövdeye,
// işlem kimliğine ve imzalanan iletiye giden kısım core paketinde sınanır (TestAddressChainVector).
func TestVectorChainAddresses(t *testing.T) {
	c := loadVectors(t).Chain
	for _, e := range []struct{ rule, addr, id string }{
		{c.SenderPublicKeyRule, c.SenderAddress, c.Sender},
		{c.ReceiverPublicKeyRule, c.ReceiverAddress, c.Receiver},
	} {
		if got := crypto.AccountIDFromPublicKey(ruleKey(e.rule)); got != e.id {
			t.Fatalf("%q anahtarının kimliği %s, vektörde %s", e.rule, got, e.id)
		}
		if got, err := Decode(c.Network, e.addr); err != nil || got != e.id {
			t.Fatalf("Decode(%s, %s) = %q, %v; beklenen %s", c.Network, e.addr, got, err, e.id)
		}
		if got := mustEncode(t, c.Network, e.id); got != e.addr {
			t.Fatalf("Encode(%s, %s) = %s, vektörde %s", c.Network, e.id, got, e.addr)
		}
	}
}

// Bir ağın adresi başka hiçbir ağda çözülmez; ret hangi ağın adresi olduğunu söyler.
func TestWrongNetwork(t *testing.T) {
	id := sampleID("yanlış ağ")
	for _, from := range networks {
		addr := mustEncode(t, from, id)
		for _, to := range networks {
			got, err := Decode(to, addr)
			if from == to {
				if err != nil || got != id {
					t.Fatalf("%s adresi kendi ağında çözülmedi: %v", from, err)
				}
				continue
			}
			if got != "" || !errors.Is(err, ErrWrongNetwork) || !errors.Is(err, ErrInvalid) {
				t.Fatalf("%s adresi %s ağında: %q, %v; beklenen ErrWrongNetwork", from, to, got, err)
			}
			if !strings.Contains(err.Error(), from) || !strings.Contains(err.Error(), to) {
				t.Fatalf("ret iki ağı da söylemiyor: %v", err)
			}
		}
	}
}

func TestUnknownNetwork(t *testing.T) {
	id := sampleID("bilinmeyen ağ")
	addr := mustEncode(t, "mainnet", id)
	for _, n := range []string{"", "devnet", "Mainnet", "kuant", "mainnet "} {
		if _, err := Prefix(n); !errors.Is(err, ErrUnknownNetwork) {
			t.Errorf("Prefix(%q): %v", n, err)
		}
		if a, err := Encode(n, id); !errors.Is(err, ErrUnknownNetwork) || a != "" {
			t.Errorf("Encode(%q): %q, %v", n, a, err)
		}
		// Yapılandırma hatasıdır, adresin hatası değil: ErrInvalid sayılmaz.
		if got, err := Decode(n, addr); !errors.Is(err, ErrUnknownNetwork) || errors.Is(err, ErrInvalid) || got != "" {
			t.Errorf("Decode(%q): %q, %v", n, got, err)
		}
	}
}

// Tek karakteri değişmiş hiçbir adres kabul edilmez: veri ve sağlama karakterlerinin her biri
// alfabedeki öteki 31 karakterle, önekin her harfi öteki küçük harf ve rakamlarla denenir.
func TestEverySingleCharacterChangeRejected(t *testing.T) {
	id := sampleID("tek karakter")
	for _, n := range networks {
		addr := mustEncode(t, n, id)
		sep := strings.LastIndexByte(addr, '1')
		tried := 0
		for i := 0; i < len(addr); i++ {
			alphabet := bech32Charset
			if i <= sep {
				alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
			}
			for j := 0; j < len(alphabet); j++ {
				if alphabet[j] == addr[i] {
					continue
				}
				mutated := addr[:i] + string(alphabet[j]) + addr[i+1:]
				tried++
				for _, on := range networks {
					if got, err := Decode(on, mutated); err == nil || got != "" || !errors.Is(err, ErrInvalid) {
						t.Fatalf("%s adresinin %d. karakteri %q yapılınca %s ağında kabul edildi: %q, %v", n, i, alphabet[j], on, got, err)
					}
				}
			}
		}
		if tried < 59*31 {
			t.Fatalf("%s: yalnızca %d değişiklik denendi", n, tried)
		}
	}
}

// Yer değiştirmiş komşu iki karakter, eklenmiş ya da silinmiş tek karakter kabul edilmez.
func TestTranspositionInsertionDeletionRejected(t *testing.T) {
	id := sampleID("yer değiştirme")
	for _, n := range networks {
		addr := mustEncode(t, n, id)
		var mutated []string
		for i := 0; i+1 < len(addr); i++ {
			if addr[i] != addr[i+1] {
				mutated = append(mutated, addr[:i]+string(addr[i+1])+string(addr[i])+addr[i+2:])
			}
		}
		for i := 0; i < len(addr); i++ {
			mutated = append(mutated, addr[:i]+addr[i+1:])
		}
		for i := 0; i <= len(addr); i++ {
			for _, c := range []byte("qpl0ktr1") {
				mutated = append(mutated, addr[:i]+string(c)+addr[i:])
			}
		}
		for _, m := range mutated {
			for _, on := range networks {
				if got, err := Decode(on, m); err == nil || got != "" {
					t.Fatalf("%s adresinden bozulan %q, %s ağında kabul edildi: %q", n, m, on, got)
				}
			}
		}
	}
}

// Harf büyüklüğü: tümü küçük ya da tümü büyük harf kabul edilir, karışık harf reddedilir; yazılan
// adres hep küçük harflidir.
func TestCase(t *testing.T) {
	id := sampleID("harf büyüklüğü")
	for _, n := range networks {
		addr := mustEncode(t, n, id)
		if addr != strings.ToLower(addr) {
			t.Fatalf("yazılan adres küçük harfli değil: %s", addr)
		}
		if got, err := Decode(n, strings.ToUpper(addr)); err != nil || got != id {
			t.Fatalf("büyük harfli adres çözülmedi: %q, %v", got, err)
		}
		for i := 0; i < len(addr); i++ {
			if addr[i] < 'a' || addr[i] > 'z' {
				continue
			}
			mixed := addr[:i] + strings.ToUpper(addr[i:i+1]) + addr[i+1:]
			if got, err := Decode(n, mixed); !errors.Is(err, ErrInvalid) || got != "" {
				t.Fatalf("karışık harfli %q kabul edildi: %q, %v", mixed, got, err)
			}
			mixed = strings.ToUpper(addr[:i]) + addr[i:i+1] + strings.ToUpper(addr[i+1:])
			if got, err := Decode(n, mixed); !errors.Is(err, ErrInvalid) || got != "" {
				t.Fatalf("karışık harfli %q kabul edildi: %q, %v", mixed, got, err)
			}
		}
	}
}

// Çevresindeki boşluk, denetim karakteri ya da başka bir ek adresi geçersiz kılar: çözücü girdiyi
// kırpmaz.
func TestSurroundingBytesRejected(t *testing.T) {
	id := sampleID("çevre")
	addr := mustEncode(t, "testnet", id)
	for _, m := range []string{" " + addr, addr + " ", "\t" + addr, addr + "\n", addr + "\r\n", addr + "\x00", "\x00" + addr,
		addr + addr, "kuantbtc:" + addr, addr + "?amount=1", "\ufeff" + addr, addr + "\u200b"} {
		if got, err := Decode("testnet", m); !errors.Is(err, ErrInvalid) || got != "" {
			t.Errorf("%q kabul edildi: %q, %v", m, got, err)
		}
	}
}

// Yalnızca bilinen tür baytı ve tam 33 baytlık veri adrestir: öteki 255 tür ve öteki bütün
// uzunluklar, sağlaması doğru olsa da reddedilir.
func TestTypeAndLength(t *testing.T) {
	raw, err := hex.DecodeString(sampleID("tür ve uzunluk"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range networks {
		prefix := prefixes[n]
		for typ := 0; typ < 256; typ++ {
			payload := append([]byte{byte(typ)}, raw[1:]...)
			text, err := bech32mEncode(prefix, toBase32(payload))
			if err != nil {
				t.Fatal(err)
			}
			got, err := Decode(n, text)
			if byte(typ) == crypto.AccountTypeMLDSA65 {
				if err != nil || got != hex.EncodeToString(raw) {
					t.Fatalf("tür %#02x çözülmedi: %v", typ, err)
				}
				continue
			}
			if !errors.Is(err, ErrInvalid) || got != "" {
				t.Fatalf("tür %#02x kabul edildi: %q, %v", typ, got, err)
			}
		}
		for size := 0; size <= 48; size++ {
			payload := make([]byte, size)
			copy(payload, raw)
			if size > len(raw) {
				copy(payload[len(raw):], raw)
			}
			text, err := bech32mEncode(prefix, toBase32(payload))
			if err != nil {
				t.Fatal(err)
			}
			got, err := Decode(n, text)
			if size == crypto.AccountIDSize {
				if err != nil || got != hex.EncodeToString(raw) {
					t.Fatalf("%d bayt çözülmedi: %v", size, err)
				}
				continue
			}
			if !errors.Is(err, ErrInvalid) || got != "" {
				t.Fatalf("%d baytlık veri kabul edildi: %q, %v", size, got, err)
			}
		}
	}
}

// Aynı hesabın tek bir yazımı vardır: dolgu biti sıfırdan farklı ya da fazladan bir veri karakteri
// taşıyan, sağlaması doğru metin reddedilir.
func TestNonCanonicalEncodingRejected(t *testing.T) {
	id := sampleID("kanonik")
	raw, _ := hex.DecodeString(id)
	for _, n := range networks {
		values := toBase32(raw)
		if len(values) != 53 {
			t.Fatalf("33 bayt %d değere çevrildi, beklenen 53", len(values))
		}
		padded := append([]byte(nil), values...)
		padded[len(padded)-1] |= 1 // 264 bit 53 değere sığar; son değerin son biti dolgudur
		text, err := bech32mEncode(prefixes[n], padded)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Decode(n, text); !errors.Is(err, ErrInvalid) || got != "" {
			t.Fatalf("dolgu biti dolu adres kabul edildi: %q, %v", got, err)
		}
		for _, extra := range []byte{0, 1, 31} {
			text, err := bech32mEncode(prefixes[n], append(append([]byte(nil), values...), extra))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := Decode(n, text); !errors.Is(err, ErrInvalid) || got != "" {
				t.Fatalf("fazladan %d değeri taşıyan adres kabul edildi: %q, %v", extra, got, err)
			}
		}
		// Bech32 sağlaması (Bech32m değil) taşıyan aynı veri de reddedilir.
		mod := bech32Polymod(prefixes[n], append(append([]byte(nil), values...), 0, 0, 0, 0, 0, 0)) ^ 1
		var b strings.Builder
		b.WriteString(prefixes[n] + "1")
		for _, v := range values {
			b.WriteByte(bech32Charset[v])
		}
		for i := 0; i < bech32ChecksumLen; i++ {
			b.WriteByte(bech32Charset[mod>>uint(5*(bech32ChecksumLen-1-i))&31])
		}
		if got, err := Decode(n, b.String()); !errors.Is(err, ErrInvalid) || got != "" {
			t.Fatalf("Bech32 sağlamalı adres kabul edildi: %q, %v", got, err)
		}
	}
}

// Rastgele olmayan ama çok sayıda kimlik: yazılan her adres aynı kimliğe geri çözülür ve hesap
// kimliği olarak geçmez; hesap kimliği de adres olarak geçmez.
func TestRoundTripMany(t *testing.T) {
	for i := 0; i < 2000; i++ {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(i))
		id := crypto.AccountIDFromDigest(sha256.Sum256(n[:]))
		for _, net := range networks {
			addr := mustEncode(t, net, id)
			if got, err := Decode(net, addr); err != nil || got != id {
				t.Fatalf("%s: %s geri çözülmedi: %q, %v", net, addr, got, err)
			}
			if crypto.IsValidAccountID(addr) {
				t.Fatalf("adres metni hesap kimliği sayıldı: %s", addr)
			}
			if got, err := Decode(net, id); !errors.Is(err, ErrInvalid) || got != "" {
				t.Fatalf("hesap kimliği adres sayıldı: %s (%v)", id, err)
			}
		}
	}
}

func TestBech32mVectors(t *testing.T) {
	v := loadVectors(t)
	for _, s := range v.Bech32m.Valid {
		hrp, values, err := bech32mDecode(s)
		if err != nil {
			t.Errorf("BIP-350'nin geçerli vektörü reddedildi: %q (%v)", s, err)
			continue
		}
		if again, err := bech32mEncode(hrp, values); err != nil || again != strings.ToLower(s) {
			t.Errorf("%q yeniden yazılınca %q (%v)", s, again, err)
		}
	}
	for _, s := range v.Bech32m.Invalid {
		if hrp, values, err := bech32mDecode(s); err == nil {
			t.Errorf("BIP-350'nin geçersiz vektörü kabul edildi: %q (önek %q, %d değer)", s, hrp, len(values))
		}
	}
}

func TestBase32RoundTrip(t *testing.T) {
	for size := 0; size <= 64; size++ {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(31*i + size)
		}
		values := toBase32(data)
		if want := (size*8 + 4) / 5; len(values) != want {
			t.Fatalf("%d bayt %d değere çevrildi, beklenen %d", size, len(values), want)
		}
		back, err := fromBase32(values)
		if err != nil || !bytes.Equal(back, data) {
			t.Fatalf("%d bayt geri çevrilemedi: %x, %v", size, back, err)
		}
	}
	if _, err := bech32mEncode("kuant", []byte{32}); err == nil {
		t.Fatal("5 bite sığmayan değer yazıldı")
	}
	if _, err := bech32mEncode("", nil); err == nil {
		t.Fatal("boş önek yazıldı")
	}
	if _, err := bech32mEncode("Kuant", nil); err == nil {
		t.Fatal("büyük harfli önek yazıldı")
	}
	if _, err := bech32mEncode("kuant", make([]byte, bech32MaxLen)); err == nil {
		t.Fatal("90 karakteri aşan dizge yazıldı")
	}
}

// FuzzDecode: çözücü hiçbir girdide çökmez; kabul ettiği her metin, kimliğinden yeniden yazılan
// adresin kendisidir (harf büyüklüğü dışında) ve kimlik kanoniktir.
func FuzzDecode(f *testing.F) {
	v := loadVectors(f)
	for _, c := range v.DecodeValid {
		f.Add(c.Network, c.Text)
	}
	for _, c := range v.DecodeInvalid {
		f.Add(c.Network, c.Text)
	}
	for _, s := range append(v.Bech32m.Valid, v.Bech32m.Invalid...) {
		f.Add("mainnet", s)
	}
	f.Fuzz(func(t *testing.T, network, text string) {
		id, err := Decode(network, text)
		if err != nil {
			if id != "" {
				t.Fatalf("hata ile birlikte kimlik döndü: %q", id)
			}
			return
		}
		if !crypto.IsValidAccountID(id) {
			t.Fatalf("kanonik olmayan kimlik: %q", id)
		}
		again, err := Encode(network, id)
		if err != nil || string(again) != strings.ToLower(text) {
			t.Fatalf("%q kabul edildi ama yeniden yazılınca %q (%v)", text, again, err)
		}
	})
}
