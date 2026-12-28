package core

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"quantum-bitcoin/crypto"
)

// TestOlcumZinciri bir sınama değil, scripts/dugum_olcum.py'nin yük üreticisidir: QBTC_OLCUM_DIR
// verilince regtest'te boş ve dolu bloklu zincirler kazar ve istenen yüksekliklerde veri dizininin
// kopyasını bırakır. Verilmezse atlanır.
//
// Dolu blok bilerek sıkışmayan yüktür: her işlemin göndericisi (250 ayrı anahtar) ve alıcısı
// (yeni hesap) farklıdır. Tek göndericili blokta aynı açık anahtar 250 kez yinelenir, LevelDB
// sıkıştırması onu siler ve disk olduğundan küçük ölçülür.
func TestOlcumZinciri(t *testing.T) {
	root := os.Getenv("QBTC_OLCUM_DIR")
	if root == "" {
		t.Skip("yalnızca scripts/dugum_olcum.py için (QBTC_OLCUM_DIR)")
	}
	olcumZinciri(t, root, "bos", olcumYukseklikleri(t, "QBTC_OLCUM_BOS"), false)
	olcumZinciri(t, root, "dolu", olcumYukseklikleri(t, "QBTC_OLCUM_DOLU"), true)
}

func olcumYukseklikleri(t *testing.T, env string) []int64 {
	t.Helper()
	var out []int64
	for _, s := range strings.Split(os.Getenv(env), ",") {
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil || n <= 0 || (len(out) > 0 && n <= out[len(out)-1]) {
			t.Fatalf("%s artan pozitif sayılar olmalı: %q", env, os.Getenv(env))
		}
		out = append(out, n)
	}
	return out
}

func olcumZinciri(t *testing.T, root, kind string, heights []int64, full bool) {
	t.Helper()
	p := RegtestParams
	dir := filepath.Join(root, kind+"-kaynak")
	bc, err := NewBlockchain(dir, p)
	if err != nil {
		t.Fatal(err)
	}
	var height int64
	// Blok zamanları genesis + yükseklik·TargetSpacing: hızlı kazımda MTP kuralı damgaları
	// geleceğe itmez ve düğüm bunları gerçek saatle kabul eder.
	bc.now = func() int64 { return p.GenesisTimestamp + (height+1)*p.TargetSpacing }
	miner := newKey(t)
	add := func(txs []Transaction) {
		b, err := bc.AddBlock(txs, miner.AccountID)
		if err != nil {
			t.Fatal(err)
		}
		height = b.Index
		if len(b.Transactions) != len(txs)+1 {
			t.Fatalf("blok %d: %d işlem girdi, beklenen %d", height, len(b.Transactions)-1, len(txs))
		}
	}
	tx := func(from *crypto.KeyPair, to string, amount int64, nonce uint64) Transaction {
		x := Transaction{Receiver: to, Amount: amount, ExpiryHeight: height + 100, Nonce: nonce}
		if err := x.Sign(from, p); err != nil {
			t.Fatal(err)
		}
		return x
	}

	var senders []*crypto.KeyPair
	var sent uint64
	if full {
		for i := int64(0); i <= p.CoinbaseMaturity+1; i++ {
			add(nil)
		}
		fan := make([]Transaction, MaxTxPerBlock)
		for i := range fan {
			senders = append(senders, newKey(t))
			fan[i] = tx(miner, senders[i].AccountID, 1_000_000, uint64(i+1))
		}
		add(fan)
	}
	for _, target := range heights {
		if p.GenesisTimestamp+target*p.TargetSpacing > RegtestParams.GenesisTimestamp+40*86400 {
			t.Fatalf("yükseklik %d genesis'ten 40 günü aşıyor: damgalar gerçek saati geçebilir", target)
		}
		for height < target {
			var txs []Transaction
			if full {
				sent++
				for _, from := range senders {
					var id [32]byte
					if _, err := rand.Read(id[:]); err != nil {
						t.Fatal(err)
					}
					txs = append(txs, tx(from, "01"+hex.EncodeToString(id[:]), 1, sent))
				}
			}
			add(txs)
		}
		tip, err := bc.GetLatestBlock()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(tip)
		if err != nil {
			t.Fatal(err)
		}
		if err := bc.Close(); err != nil {
			t.Fatal(err)
		}
		olcumKopya(t, dir, filepath.Join(root, fmt.Sprintf("%s-%d", kind, target)))
		t.Logf("%s zinciri %d yükseklikte hazır; uç bloğun JSON boyu %d bayt", kind, target, len(raw))
		now := bc.now
		if bc, err = NewBlockchain(dir, p); err != nil {
			t.Fatal(err)
		}
		bc.now = now
	}
	if err := bc.Close(); err != nil {
		t.Fatal(err)
	}
}

func olcumKopya(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		in, err := os.Open(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out, err := os.Create(filepath.Join(dst, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(out, in); err != nil {
			t.Fatal(err)
		}
		in.Close()
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
