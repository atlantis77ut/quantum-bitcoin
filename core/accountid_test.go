package core

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"quantum-bitcoin/address"
	"quantum-bitcoin/crypto"
)

// Hesap kimliği kuralının uzlaşma yüzü (kullanıcı kararı 2026-12-24; docs/MAINNET-ONCESI.md madde 8):
// zincirde hesaplar 66 küçük harf hex karakterlik hesap kimliğiyle adlandırılır (crypto/account.go).
// Adres metni (address paketi: Bech32m, ağ önekli) yalnızca metin katmanındadır; gövdeye, imzaya,
// deftere ve çekirdeğin sorgularına giremez. Bu dosyadaki sınamalar address paketini yalnızca
// reddedilecek girdileri kurmak için kullanır: uzlaşma kodu onu içe aktarmaz (addressdep_test.go).

// notAccountIDs kp'nin hesabının, hesap kimliği SAYILMAYAN yazımlarıdır: eski adres biçimi, üç ağın
// adres metni, kimliğin harf büyüklüğü, uzunluğu, tür baytı ya da çevresi değişmiş kopyaları.
// Testnet ve regtest adresleri kimlikle aynı uzunluktadır (66 karakter): ret uzunluktan değildir.
func notAccountIDs(t *testing.T, kp *crypto.KeyPair) map[string]string {
	t.Helper()
	id := kp.AccountID
	if !crypto.IsValidAccountID(id) {
		t.Fatalf("anahtarın hesap kimliği geçersiz: %q", id)
	}
	plain := sha256.Sum256(kp.PublicKey)
	oneUpper := strings.ToUpper(id)
	for i := 2; i < len(id); i++ {
		if id[i] >= 'a' && id[i] <= 'f' {
			oneUpper = id[:i] + strings.ToUpper(id[i:i+1]) + id[i+1:]
			break
		}
	}
	out := map[string]string{
		"eski biçim (QBTC + 40 hex)": "QBTC" + hex.EncodeToString(plain[:20]),
		"eski önek, yeni uzunluk":    "QBTC" + id[4:],
		"tür baytı yok (64 hex)":     id[2:],
		"tümü büyük harf":            strings.ToUpper(id),
		"tek büyük harf":             oneUpper,
		"tür 00":                     "00" + id[2:],
		"tür 02":                     "02" + id[2:],
		"tür ff":                     "ff" + id[2:],
		"bir karakter kısa":          id[:len(id)-1],
		"bir karakter uzun":          id + "0",
		"hex olmayan karakter":       id[:len(id)-1] + "g",
		"sonda boşluk":               id + " ",
		"başta boşluk":               " " + id,
		"sonda satır sonu":           id + "\n",
		"0x önekli":                  "0x" + id,
		"boş":                        "",
		"coinbase göndereni":         CoinbaseSender,
	}
	for _, network := range []string{"mainnet", "testnet", "regtest"} {
		a, err := address.Encode(network, id)
		if err != nil {
			t.Fatal(err)
		}
		out[network+" adres metni"] = string(a)
		out[network+" adres metni (büyük harf)"] = strings.ToUpper(string(a))
	}
	for name, s := range out {
		if crypto.IsValidAccountID(s) {
			t.Fatalf("%s: %q hesap kimliği sayılıyor", name, s)
		}
	}
	if len(out["testnet adres metni"]) != crypto.AccountIDLen || len(out["regtest adres metni"]) != crypto.AccountIDLen {
		t.Fatalf("testnet ve regtest adresleri kimlikle aynı uzunlukta olmalı: %d, %d",
			len(out["testnet adres metni"]), len(out["regtest adres metni"]))
	}
	return out
}

// Alıcı hesap kimliği olmalıdır: adres metni, eski biçim ya da kimliğin başka bir yazımı alıcı olan
// işlem, imzası geçerli olsa da havuza ve bloğa giremez; şablon onu ayıklar. Böyle bir işlem
// kabul edilseydi para kimsenin harcayamayacağı bir defter anahtarına giderdi.
func TestReceiverMustBeAccountID(t *testing.T) {
	bc := newTestChain(t)
	alice, bob, miner := newKey(t), newKey(t), newKey(t)
	fund(t, bc, alice, 1)
	m := NewMempool(bc)
	tip := tipHash(t, bc)
	for name, receiver := range notAccountIDs(t, bob) {
		tx := mpTx(t, bc, alice, receiver, Coin, MempoolMinFee, 1)
		if err := tx.VerifyStateless(testParams); !errors.Is(err, ErrBadReceiver) {
			t.Fatalf("%s: işlem doğrulaması %v, beklenen ErrBadReceiver", name, err)
		}
		if _, err := m.Add(tx); !errors.Is(err, ErrBadReceiver) {
			t.Fatalf("%s: havuz %v, beklenen ErrBadReceiver", name, err)
		}
		if err := m.CheckOrphan(tx); !errors.Is(err, ErrBadReceiver) {
			t.Fatalf("%s: yetim süzgeci %v, beklenen ErrBadReceiver", name, err)
		}
		tpl, err := bc.NewTemplate([]Transaction{tx}, miner.AccountID)
		if err != nil || len(tpl.Block.Transactions) != 1 || !tpl.Block.Transactions[0].IsCoinbase {
			t.Fatalf("%s: şablon işlemi ayıklamadı: %v", name, err)
		}
		b := craftBlock(t, bc, []Transaction{coinbaseWithFees(miner.AccountID, tx), tx})
		if err := bc.AcceptBlock(b); !errors.Is(err, ErrBadReceiver) {
			t.Fatalf("%s: blok %v, beklenen ErrBadReceiver", name, err)
		}
		if !bc.rejected.has(b.Hash) {
			t.Fatalf("%s: iş ispatı taşıyan, gövdesi geçersiz blok ret önbelleğine yazılmadı", name)
		}
	}
	if tipHash(t, bc) != tip || poolLen(t, m) != 0 || mustBalance(t, bc, alice.AccountID) != testReward {
		t.Fatal("reddedilen işlemler durumu değiştirdi")
	}

	// Aynı işlem, alıcısı hesap kimliğiyle yazılınca geçer: yukarıdaki retlerin nedeni alıcının yazımıdır.
	tx := mpTx(t, bc, alice, bob.AccountID, Coin, MempoolMinFee, 1)
	mustAdd(t, m, tx)
	b := craftBlock(t, bc, []Transaction{coinbaseWithFees(miner.AccountID, tx), tx})
	if err := bc.AcceptBlock(b); err != nil {
		t.Fatal(err)
	}
	if got := mustBalance(t, bc, bob.AccountID); got != Coin {
		t.Fatalf("alıcının bakiyesi %d, beklenen %d", got, Coin)
	}
}

// Gönderen, açık anahtarın hesap kimliği olmalıdır: aynı anahtarın adres metni, eski biçimli adresi
// ya da kimliğinin başka bir yazımı gönderen olamaz. İşlem bu gönderenle doğru imzalanmış olsa da
// (imza gövdeyi, gövde göndereni kapsar) biçim denetiminde düşer: imza doğrulamasına ve durum
// sorgularına (nonce, bakiye) kanonik olmayan bir gönderen ulaşmaz. Ağ katmanındaki ret önbelleği
// ve yetim tamponu buna dayanır (network/rejectcache.go, network/orphans.go).
func TestSenderMustBeAccountIDOfKey(t *testing.T) {
	bc := newTestChain(t)
	alice, bob, miner := newKey(t), newKey(t), newKey(t)
	fund(t, bc, alice, 1)
	m := NewMempool(bc)
	domain, err := testParams.SigDomain()
	if err != nil {
		t.Fatal(err)
	}
	expiry := tipBlock(t, bc).Index + bc.params.DefaultTxLifetime()
	signAs := func(sender string, nonce uint64) Transaction {
		tx := Transaction{Sender: sender, Receiver: bob.AccountID, Amount: Coin, Fee: MempoolMinFee,
			ExpiryHeight: expiry, Nonce: nonce, PublicKey: append([]byte(nil), alice.PublicKey...)}
		sig, err := crypto.Sign(alice.SecretKey, tx.SigningBytes(domain))
		if err != nil {
			t.Fatal(err)
		}
		tx.Signature = sig
		return tx
	}
	// Yardımcı, doğru kimlikle geçerli bir işlem kurar: aşağıdaki retlerin nedeni gönderenin yazımıdır.
	good := signAs(alice.AccountID, 1)
	if err := good.VerifyStateless(testParams); err != nil {
		t.Fatal(err)
	}
	tip := tipHash(t, bc)
	for name, sender := range notAccountIDs(t, alice) {
		tx := signAs(sender, 1)
		if !crypto.Verify(alice.PublicKey, tx.SigningBytes(domain), tx.Signature) {
			t.Fatalf("%s: sınamanın imzası gövdeyi kapsamıyor", name)
		}
		if err := tx.VerifyStateless(testParams); !errors.Is(err, ErrBadSender) {
			t.Fatalf("%s: işlem doğrulaması %v, beklenen ErrBadSender", name, err)
		}
		if _, err := m.Add(tx); !errors.Is(err, ErrBadSender) {
			t.Fatalf("%s: havuz %v, beklenen ErrBadSender", name, err)
		}
		if err := m.CheckOrphan(tx); !errors.Is(err, ErrBadSender) {
			t.Fatalf("%s: yetim süzgeci %v, beklenen ErrBadSender", name, err)
		}
		// Nonce'u ilerideki işlem de aynı yerde düşer: boşluk (ErrNonceGap) dalına, yani yetim
		// tamponuna ve onun durum sorgularına varmaz.
		if _, err := m.Add(signAs(sender, 5)); !errors.Is(err, ErrBadSender) {
			t.Fatalf("%s: nonce'u ileride işlem %v, beklenen ErrBadSender", name, err)
		}
		b := craftBlock(t, bc, []Transaction{coinbaseWithFees(miner.AccountID, tx), tx})
		if err := bc.AcceptBlock(b); !errors.Is(err, ErrBadSender) {
			t.Fatalf("%s: blok %v, beklenen ErrBadSender", name, err)
		}
	}
	if tipHash(t, bc) != tip || poolLen(t, m) != 0 || mustBalance(t, bc, alice.AccountID) != testReward {
		t.Fatal("reddedilen işlemler durumu değiştirdi")
	}
	mustAdd(t, m, good)
}

// Coinbase'in alıcısı (madenci) hesap kimliği olmalıdır: başka yazımla şablon kurulmaz ve öyle bir
// blok, iş ispatı taşısa da reddedilir. Ödül kimsenin harcayamayacağı bir anahtara yazılmaz.
func TestCoinbaseReceiverMustBeAccountID(t *testing.T) {
	bc := newTestChain(t)
	miner := newKey(t)
	tip := tipHash(t, bc)
	for name, receiver := range notAccountIDs(t, miner) {
		if _, err := bc.NewTemplate(nil, receiver); !errors.Is(err, ErrBadReceiver) {
			t.Fatalf("%s: şablon %v, beklenen ErrBadReceiver", name, err)
		}
		if _, err := bc.AddBlock(nil, receiver); !errors.Is(err, ErrBadReceiver) {
			t.Fatalf("%s: blok üretimi %v, beklenen ErrBadReceiver", name, err)
		}
		b := craftBlock(t, bc, []Transaction{coinbaseTo(receiver)})
		if err := bc.AcceptBlock(b); !errors.Is(err, ErrBadCoinbase) {
			t.Fatalf("%s: blok %v, beklenen ErrBadCoinbase", name, err)
		}
	}
	if tipHash(t, bc) != tip {
		t.Fatal("reddedilen bloklar ucu değiştirdi")
	}
	b := craftBlock(t, bc, []Transaction{coinbaseTo(miner.AccountID)})
	if err := bc.AcceptBlock(b); err != nil {
		t.Fatal(err)
	}
}

// Çekirdeğin dışa açık sorguları yalnızca hesap kimliği kabul eder. Adres metni ya da eski biçim
// verilirse "hiç işlem görmemiş hesap" (bakiye 0, sıradaki nonce 1) yanıtı dönmez: böyle bir yanıt,
// adresi kimliğe çevirmeyi unutan bir çağıranı (API, cüzdan) sessizce yanlış hesaba baktırırdı.
func TestQueriesRequireAccountID(t *testing.T) {
	bc := newTestChain(t)
	miner := newKey(t)
	fund(t, bc, miner, 1)
	m := NewMempool(bc)
	for name, q := range notAccountIDs(t, miner) {
		if _, err := bc.GetBalance(q); !errors.Is(err, ErrBadAccountID) {
			t.Fatalf("%s: GetBalance %v", name, err)
		}
		if _, err := bc.GetNonce(q); !errors.Is(err, ErrBadAccountID) {
			t.Fatalf("%s: GetNonce %v", name, err)
		}
		if _, err := bc.Balance(q); !errors.Is(err, ErrBadAccountID) {
			t.Fatalf("%s: Balance %v", name, err)
		}
		if _, err := m.Balance(q); !errors.Is(err, ErrBadAccountID) {
			t.Fatalf("%s: havuz Balance %v", name, err)
		}
		if _, err := m.Policy(q); !errors.Is(err, ErrBadAccountID) {
			t.Fatalf("%s: Policy %v", name, err)
		}
		if _, err := bc.AddressHistory(q, "", 10); !errors.Is(err, ErrBadCursor) {
			t.Fatalf("%s: AddressHistory %v", name, err)
		}
	}

	// Geçerli ama zincirde hiç görülmemiş kimlik hata değildir: boş hesaptır.
	fresh := newKey(t).AccountID
	if bal, err := bc.GetBalance(fresh); err != nil || bal != 0 {
		t.Fatalf("boş hesap bakiyesi %d, %v", bal, err)
	}
	if n, err := bc.GetNonce(fresh); err != nil || n != 0 {
		t.Fatalf("boş hesap nonce'u %d, %v", n, err)
	}
	if info, err := bc.Balance(fresh); err != nil || info.Balance != 0 || info.Immature != 0 {
		t.Fatalf("boş hesap %+v, %v", info, err)
	}
	if pb, err := m.Balance(fresh); err != nil || pb.Balance != 0 || pb.Immature != 0 {
		t.Fatalf("boş hesap (havuz) %+v, %v", pb, err)
	}
	if p, err := m.Policy(fresh); err != nil || p.NextNonce != 1 {
		t.Fatalf("boş hesap politikası %+v, %v", p, err)
	}
	if h, err := bc.AddressHistory(fresh, "", 10); err != nil || len(h.Txs) != 0 {
		t.Fatalf("boş hesap geçmişi %+v, %v", h, err)
	}

	// Madencinin kimliğiyle aynı sorgular gerçek değerleri verir.
	if got := mustBalance(t, bc, miner.AccountID); got != testReward {
		t.Fatalf("madencinin bakiyesi %d, beklenen %d", got, testReward)
	}
	if h, err := bc.AddressHistory(miner.AccountID, "", 10); err != nil || len(h.Txs) != 1 || !h.Txs[0].Coinbase {
		t.Fatalf("madencinin geçmişi %+v, %v", h, err)
	}
}

// Bağımsız betiğin (scripts/adres_vektor.py) zincir vektörü: hesap kimliklerinden kanonik gövdeye,
// işlem kimliğine ve imzalanan iletiye. Vektörün metin ucunu (adres → kimlik) address paketi sınar
// (TestVectorChainAddresses); burada adres metni yalnızca gövdeye giremeyeceği gösterilmek için
// okunur.
func TestAddressChainVector(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "address", "testdata", "vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Chain struct {
			SenderPublicKeyRule string `json:"sender_public_key_rule"`
			SenderAddress       string `json:"sender_address"`
			ReceiverAddress     string `json:"receiver_address"`
			Sender              string `json:"sender"`
			Receiver            string `json:"receiver"`
			Amount              int64  `json:"amount"`
			Fee                 int64  `json:"fee"`
			ExpiryHeight        int64  `json:"expiry_height"`
			Nonce               uint64 `json:"nonce"`
			Signature           string `json:"signature"`
			SigDomain           string `json:"sig_domain"`
			Body                string `json:"body"`
			BodySHA256          string `json:"body_sha256"`
			WitnessSHA256       string `json:"witness_sha256"`
			TxID                string `json:"txid"`
			SigningSHA256       string `json:"signing_sha256"`
		} `json:"chain"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	c := doc.Chain
	sig, err := hex.DecodeString(c.Signature)
	if err != nil || len(sig) == 0 || c.TxID == "" || c.Amount <= 0 {
		t.Fatalf("zincir vektörü okunamadı: %+v, %v", c, err)
	}
	// Kural anahtarı: 61 blok SHA256(ad ‖ i), 1952 bayt (betikteki rule_key).
	key := make([]byte, 0, crypto.PublicKeySize)
	for i := uint32(0); i < crypto.PublicKeySize/sha256.Size; i++ {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], i)
		sum := sha256.Sum256(append([]byte(c.SenderPublicKeyRule), n[:]...))
		key = append(key, sum[:]...)
	}
	tx := Transaction{Sender: c.Sender, Receiver: c.Receiver, Amount: c.Amount, Fee: c.Fee,
		ExpiryHeight: c.ExpiryHeight, Nonce: c.Nonce, PublicKey: key, Signature: sig}
	check := func(name, got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("%s %s, vektörde %s", name, got, want)
		}
	}
	body := tx.BodyBytes()
	bh, wh, sb := sha256.Sum256(body), tx.WitnessHash(), sha256.Sum256(tx.SigningBytes(c.SigDomain))
	check("gövde", hex.EncodeToString(body), c.Body)
	check("gövde özeti", hex.EncodeToString(bh[:]), c.BodySHA256)
	check("tanık özeti", hex.EncodeToString(wh[:]), c.WitnessSHA256)
	check("işlem kimliği", tx.ID(), c.TxID)
	check("imzalanan ileti özeti", hex.EncodeToString(sb[:]), c.SigningSHA256)
	// Gövdede gönderen ve alıcı, kimliğin 66 karakterlik ASCII yazımıdır.
	if dec, err := DecodeTxBody(body); err != nil || dec.Sender != c.Sender || dec.Receiver != c.Receiver ||
		len(dec.Sender) != crypto.AccountIDLen || len(dec.Receiver) != crypto.AccountIDLen {
		t.Fatalf("gövde çözülemedi: %+v, %v", dec, err)
	}
	// Vektördeki kimlikler biçim denetiminden geçer (gönderen, açık anahtarın kimliğidir); aynı
	// hesapların adres metinleri geçmez.
	if err := tx.checkFormat(); err != nil {
		t.Fatalf("vektördeki işlem biçim denetiminden geçmedi: %v", err)
	}
	asText := tx
	asText.Receiver = c.ReceiverAddress
	if err := asText.checkFormat(); !errors.Is(err, ErrBadReceiver) {
		t.Fatalf("alıcısı adres metni olan işlem: %v, beklenen ErrBadReceiver", err)
	}
	asText = tx
	asText.Sender = c.SenderAddress
	if err := asText.checkFormat(); !errors.Is(err, ErrBadSender) {
		t.Fatalf("göndereni adres metni olan işlem: %v, beklenen ErrBadSender", err)
	}
}
