package wallet

import (
	"bytes"
	"crypto/mldsa"
	"errors"
	"fmt"

	"quantum-bitcoin/crypto"
)

// ErrSelfTest cüzdanın imzalama yolu bilinen-yanıt denetiminden geçemediğinde döner.
var ErrSelfTest = errors.New("cüzdanın ML-DSA-65 imzalama denetimi başarısız")

// SelfTest cüzdanın anahtar türetme ve imzalama gerçeklemesini (Go'nun crypto/mldsa paketi)
// düğümün kullandığı vektöre (crypto.KnownAnswer; OpenSSL ile üretilmiş, liboqs ile doğrulanan)
// karşı denetler: tohumdan türeyen açık anahtar ve belirlenimci imza vektörle bayt bayt aynı
// olmalı, cüzdanın gönderimde attığı türden imza da liboqs'ta doğrulanmalıdır. Cüzdan ikilisi
// anahtara dokunmadan önce bunu çağırır ve hata dönerse çalışmaz: adresi başka türetilmiş bir
// cüzdan, yedek kodundan geri gelmeyen bir cüzdandır.
//
// crypto.SelfTest'in yerine geçmez (o, liboqs'un doğrulamasını denetler); ikisi birlikte çağrılır.
// Her imza ayrıca gönderilmeden önce liboqs ile doğrulanır (Key.SignTx).
func SelfTest() error {
	seed, pk, msg, sig, err := crypto.KnownAnswer()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrSelfTest, err)
	}
	priv, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), seed)
	if err != nil {
		return fmt.Errorf("%w: anahtar tohumdan üretilemedi: %v", ErrSelfTest, err)
	}
	if !bytes.Equal(priv.PublicKey().Bytes(), pk) {
		return fmt.Errorf("%w: tohumdan türeyen açık anahtar vektörle aynı değil", ErrSelfTest)
	}
	det, err := priv.SignDeterministic(msg, nil)
	if err != nil || !bytes.Equal(det, sig) {
		return fmt.Errorf("%w: belirlenimci imza vektörle aynı değil (%v)", ErrSelfTest, err)
	}
	fresh, err := priv.Sign(nil, msg, nil)
	if err != nil || !crypto.Verify(pk, msg, fresh) {
		return fmt.Errorf("%w: atılan imza liboqs ile doğrulanmadı (%v)", ErrSelfTest, err)
	}
	return nil
}
