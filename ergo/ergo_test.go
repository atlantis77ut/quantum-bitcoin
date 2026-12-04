package ergo

import (
	"encoding/hex"
	"testing"

	"golang.org/x/crypto/blake2b"
)

// mBlake2b256 M'nin Blake2b256 özetidir (bağımsız betiğin hesabı: scripts/autolykos_vektor.py).
const mBlake2b256 = "7ceb9f68dcbf0c5a6c4dc7737810d73766f1c9ec87e72dedd70638def097a930"

// N değerleri Ergo'nun kendi testindendir (AutolykosPowSchemeSpec.scala, calcN).
func TestN(t *testing.T) {
	cases := []struct {
		height uint32
		n      uint32
	}{
		{0, 67108864},
		{500000, 67108864},
		{600000, 67108864},
		{614399, 67108864},
		{614400, 70464240},
		{665600, 73987410},
		{700000, 73987410},
		{788400, 81571035},
		{1051200, 104107290},
		{4198400, 2143944600},
		{41984000, 2143944600},
		{0xffffffff, 2143944600},
	}
	for _, c := range cases {
		if got := N(c.height); got != c.n {
			t.Errorf("N(%d) = %d, beklenen %d", c.height, got, c.n)
		}
	}
}

func TestM(t *testing.T) {
	m := M()
	if len(m) != MSize {
		t.Fatalf("M %d bayt, beklenen %d", len(m), MSize)
	}
	digest := blake2b.Sum256(m)
	if got := hex.EncodeToString(digest[:]); got != mBlake2b256 {
		t.Fatalf("M özeti %s, beklenen %s", got, mBlake2b256)
	}
	// Her çağrı ayrı bir dilimdir: çağıran M'yi bozsa da sonraki çağrı etkilenmez.
	m[0] ^= 0xff
	if M()[0] != 0 {
		t.Fatal("M paylaşılan belleği döndürüyor")
	}
}
