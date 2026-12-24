package wallet

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Yedek kodu (sürüm 1) ana sırrın kâğıda yazılan biçimidir: recoveryLabel, ağ adı ve dörder
// haneli recoveryGroups onaltılık grup. Gruplar ana sırrın 32 baytı ile ardından gelen 4 baytlık
// sağlamadır: SHA-256(recoveryTag ‖ 0x00 ‖ ağ adı ‖ 0x00 ‖ ana sır) özetinin ilk 4 baytı. Etiket
// kâğıdı yıllar sonra bulan kişiye ne olduğunu, sürüm hangi kuralla okunacağını söyler; ağ adı
// sağlamaya girer, yani bir ağın kodu başka ağın koduna çevrilemez.
const (
	recoveryLabel   = "kuantbtc-yedek-v1"
	recoveryTag     = "QBTC-WALLET-RECOVERY-v1"
	recoverySumSize = 4
	recoveryGroup   = 4
	recoveryGroups  = 2 * (MasterSize + recoverySumSize) / recoveryGroup
	recoveryPerLine = 6
	// maxRepairs RepairRecovery'nin döndürdüğü en çok öneri sayısıdır.
	maxRepairs = 4

	// RecoveryFields yedek kodunun boşlukla ayrılan parça sayısıdır: etiket, ağ adı ve gruplar.
	RecoveryFields = 2 + recoveryGroups
)

var (
	ErrBadRecovery      = errors.New("yedek kodunun yazımı geçersiz")
	ErrRecoveryChecksum = errors.New("yedek kodunun sağlaması tutmuyor: en az bir hane yanlış")
	ErrRecoveryMismatch = errors.New("yazılan kod bu cüzdanın kodu değil")
)

// recoveryChecksum kodun sağlamasıdır.
func recoveryChecksum(network string, master []byte) []byte {
	msg := make([]byte, 0, len(recoveryTag)+len(network)+len(master)+2)
	msg = append(msg, recoveryTag...)
	msg = append(msg, 0)
	msg = append(msg, network...)
	msg = append(msg, 0)
	msg = append(msg, master...)
	sum := sha256.Sum256(msg)
	return sum[:recoverySumSize]
}

// EncodeRecovery ana sırrı yedek kodu olarak yazar: ilk satır etiket ve ağ adı, ardından her
// satırda recoveryPerLine grup.
func EncodeRecovery(network string, master []byte) string {
	body := hex.EncodeToString(append(append([]byte(nil), master...), recoveryChecksum(network, master)...))
	var b strings.Builder
	b.WriteString(recoveryLabel + " " + network)
	for i := 0; i < len(body); i += recoveryGroup {
		if i/recoveryGroup%recoveryPerLine == 0 {
			b.WriteByte('\n')
		} else {
			b.WriteByte(' ')
		}
		b.WriteString(body[i : i+recoveryGroup])
	}
	return b.String()
}

// DecodeRecovery yedek kodunu çözer: ağ adını ve ana sırrı döndürür. Büyük-küçük harf önemsizdir.
// Etiket, ağ adı ve dörder haneli gruplar birbirinden boşlukla ayrılır; aradaki boşluğun türü
// (boşluk, sekme, satır sonu) ve sayısı önemsizdir, ama gruplar bitişik yazılamaz: hata iletisi
// bozuk grubu sırasıyla gösterebilsin. Yazım bozuksa ErrBadRecovery (hangi grubun bozuk
// olduğuyla), yazım düzgün ama sağlama tutmuyorsa ErrRecoveryChecksum döner; ikinci durumda
// RepairRecovery öneri arar.
//
// Hata iletileri yazılan parçaları tekrarlamaz: kod boşluksuz ya da ağ adı unutularak yazıldığında
// bozuk görünen parça ana sırrın kendisidir ve ileti ekrana, yönlendirilmişse bir dosyaya gider.
func DecodeRecovery(text string) (string, []byte, error) {
	network, raw, err := splitRecovery(text)
	if err != nil {
		return "", nil, err
	}
	if !bytes.Equal(recoveryChecksum(network, raw[:MasterSize]), raw[MasterSize:]) {
		return "", nil, ErrRecoveryChecksum
	}
	return network, raw[:MasterSize], nil
}

// splitRecovery kodun yazımını denetler; ağ adını ve grupların baytlarını (ana sır ‖ sağlama)
// döndürür. Sağlamayı denetlemez.
func splitRecovery(text string) (string, []byte, error) {
	fields := strings.Fields(strings.ToLower(text))
	if len(fields) < 2 || fields[0] != recoveryLabel {
		return "", nil, fmt.Errorf("%w: kod %q ile başlamalı, ardından ağ adı ve %d grup gelmeli", ErrBadRecovery, recoveryLabel, recoveryGroups)
	}
	network := fields[1]
	if err := CheckNetwork(network); err != nil {
		if errors.Is(err, ErrUnknownNetwork) {
			err = fmt.Errorf("%w: etiketten sonra ağ adı gelmeli (testnet, regtest)", ErrUnknownNetwork)
		}
		return "", nil, fmt.Errorf("%w: %w", ErrBadRecovery, err)
	}
	groups := fields[2:]
	for i, g := range groups {
		if len(g) != recoveryGroup {
			return "", nil, fmt.Errorf("%w: %d. grup %d haneli, her grup %d hane olmalı (gruplar boşlukla ayrılır)", ErrBadRecovery, i+1, len(g), recoveryGroup)
		}
		if _, err := hex.DecodeString(g); err != nil {
			return "", nil, fmt.Errorf("%w: %d. grup onaltılık değil (yalnızca 0-9 ve a-f)", ErrBadRecovery, i+1)
		}
	}
	if len(groups) != recoveryGroups {
		return "", nil, fmt.Errorf("%w: %d grup var, %d olmalı", ErrBadRecovery, len(groups), recoveryGroups)
	}
	raw, err := hex.DecodeString(strings.Join(groups, ""))
	if err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrBadRecovery, err)
	}
	return network, raw, nil
}

// Repair sağlaması tutmayan bir kod için öneridir: Code düzeltilmiş kod, Groups ise değişen
// grupların 1'den başlayan sıra numaralarıdır.
type Repair struct {
	Code   string
	Groups []int
}

// RepairRecovery yazımı düzgün ama sağlaması tutmayan kod için öneri arar: önce tek hanesi, hiç
// bulunamazsa iki hanesi değiştirilince sağlaması tutan kodlar (en çok maxRepairs). Öneri
// kanıt değildir: 32 bitlik sağlama iki haneli aramada yaklaşık on binde bir olasılıkla yanlış
// bir kodu da geçirir, üç ve daha çok hane yanlışsa bulunan öneri yanlıştır. Çağıran öneriyi
// kullanıcıya gösterir; kullanıcı kâğıdıyla karşılaştırır ve türeyen adresi denetler.
func RepairRecovery(text string) ([]Repair, error) {
	network, orig, err := splitRecovery(text)
	if err != nil {
		return nil, err
	}
	buf := append([]byte(nil), orig...)
	var found [][]byte
	try := func() {
		if len(found) < maxRepairs && bytes.Equal(recoveryChecksum(network, buf[:MasterSize]), buf[MasterSize:]) {
			found = append(found, append([]byte(nil), buf...))
		}
	}
	digits := 2 * len(orig)
	for i := 0; i < digits; i++ {
		for v := byte(0); v < 16; v++ {
			if v != nibble(orig, i) {
				setNibble(buf, i, v)
				try()
			}
		}
		setNibble(buf, i, nibble(orig, i))
	}
	single := len(found) > 0
	for i := 0; i < digits && !single; i++ {
		for vi := byte(0); vi < 16; vi++ {
			if vi == nibble(orig, i) {
				continue
			}
			setNibble(buf, i, vi)
			for j := i + 1; j < digits; j++ {
				for vj := byte(0); vj < 16; vj++ {
					if vj != nibble(orig, j) {
						setNibble(buf, j, vj)
						try()
					}
				}
				setNibble(buf, j, nibble(orig, j))
			}
		}
		setNibble(buf, i, nibble(orig, i))
	}
	repairs := make([]Repair, 0, len(found))
	for _, c := range found {
		r := Repair{Code: EncodeRecovery(network, c[:MasterSize])}
		for g := 0; g < recoveryGroups; g++ {
			if !bytes.Equal(groupBytes(orig, g), groupBytes(c, g)) {
				r.Groups = append(r.Groups, g+1)
			}
		}
		repairs = append(repairs, r)
	}
	return repairs, nil
}

// groupBytes kodun baytlarından (ana sır ‖ sağlama) g numaralı grubun (0'dan başlar) baytlarını
// döndürür.
func groupBytes(raw []byte, g int) []byte {
	return raw[g*recoveryGroup/2:][:recoveryGroup/2]
}

// nibble buf'ın i numaralı onaltılık hanesidir (0: ilk baytın üst yarısı).
func nibble(buf []byte, i int) byte {
	if i%2 == 0 {
		return buf[i/2] >> 4
	}
	return buf[i/2] & 0x0f
}

// setNibble buf'ın i numaralı onaltılık hanesini v yapar.
func setNibble(buf []byte, i int, v byte) {
	if i%2 == 0 {
		buf[i/2] = buf[i/2]&0x0f | v<<4
	} else {
		buf[i/2] = buf[i/2]&0xf0 | v
	}
}
