package wallet

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"time"

	"quantum-bitcoin/core"
)

// Bekleyen işlem kaydı cüzdan dosyasının yanındaki tek dosyadır (PendingPath): cüzdanın imzalayıp
// sonucu henüz belli olmayan ya da belli olup kaydı henüz kapatılmamış işlemi. Kayıt, işlem ağa
// gönderilmeden önce diske yazılır ve işlem sonuçlanıp (onay ya da süre dolumu) sonucu bildiren
// çağıran onu kapatana kadar durur (ClosePending); dururken cüzdan yeni işlem imzalamaz. Böylece
// yanıtı alınamayan bir gönderim "olmadı" sanılıp aynı ödeme ikinci kez imzalanamaz: aynı işlem
// yeniden gönderilir. Kaydın varlığı kilittir; içeriği oluşturulduktan sonra değişmez.
//
// Kayıttaki işlem zincirdeki biçimiyle durur (core.Transaction: gönderen ve alıcı hesap
// kimliğidir), çünkü saklanan imza o baytların üzerindedir; kullanıcıya adres metniyle gösterilir.
// Sürüm 1 kayıtları adres biçimi değişmeden önce yazılmıştır: o işlemler eski adresleri taşır ve
// o değişiklikle sıfırlanan test ağlarının eski zincirinde imzalanmıştır, yeni zincirde geçmez.
// "Elle silinebilir" sözü yalnızca göndereni gerçekten eski biçimli olan kayda verilir: göndereni
// hesap kimliği olan bir sürüm 1 kaydı (ara bir derlemenin yazdığı) yeni zincirde geçerli olabilir.
const (
	pendingFormat   = "qbtc-wallet-pending"
	pendingVersion  = 2
	oldPending      = 1
	pendingSuffix   = ".pending.json"
	maxPendingBytes = 64 << 10
)

var (
	ErrBadPending     = errors.New("bekleyen işlem kaydı geçersiz")
	ErrPendingExists  = errors.New("cüzdanın kapatılmamış bir işlem kaydı var; yeni işlem imzalanmaz")
	ErrPendingChanged = errors.New("bekleyen işlem kaydı bu sırada değişti: aynı cüzdan dosyasıyla çalışan başka bir qbtc-wallet süreci önceki kaydı kapatıp yeni bir işlem imzalamış; yeni kayda dokunulmadı, komutu yeniden verin")
)

// oldAddress adres biçimi değişmeden önceki adresin yazımıdır (yalnızca eski kaydı tanımak için).
var oldAddress = regexp.MustCompile(`^QBTC[0-9a-f]{40}$`)

type pendingFile struct {
	Format      string           `json:"format"`
	Version     int              `json:"version"`
	Network     string           `json:"network"`
	TxID        string           `json:"txid"`
	Created     string           `json:"created"`
	Transaction core.Transaction `json:"transaction"`
}

// Pending kayıttaki işlemdir: cüzdanın imzaladığı ve kaydı henüz kapatılmamış son işlem.
type Pending struct {
	TxID    string
	Created time.Time
	Tx      core.Transaction
}

// PendingPath cüzdan dosyasına ait bekleyen işlem kaydının yoludur.
func PendingPath(walletPath string) string {
	return walletPath + pendingSuffix
}

// SavePending imzalı işlemi yeni bir kayda yazar ve diske indirir. Kayıt zaten varsa
// ErrPendingExists döner ve hiçbir şey değişmez.
func SavePending(path, network string, tx *core.Transaction, now time.Time) error {
	data, err := json.MarshalIndent(pendingFile{Format: pendingFormat, Version: pendingVersion, Network: network, TxID: tx.ID(),
		Created: now.UTC().Format(time.RFC3339), Transaction: *tx}, "", "  ")
	if err != nil {
		return err
	}
	if err := WriteNew(path, append(data, '\n')); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrPendingExists
		}
		return fmt.Errorf("bekleyen işlem kaydı yazılamadı: %w", err)
	}
	return nil
}

// LoadPending kaydı okur ve doğrular: işlem bu ağın imza alanında geçerli imzalı olmalı,
// göndereni cüzdanın adresi, kimliği kayıttaki kimlik olmalıdır. Kayıt yoksa (nil, nil) döner.
// Doğrulanamayan kayıt ErrBadPending'dir: açık bir işlem olup olmadığı bilinemez, cüzdan yeni
// işlem imzalamaz ve kaydı kendiliğinden silmez.
func LoadPending(path string, h Header, p *core.Params) (*Pending, error) {
	data, err := readRegular(path, maxPendingBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %s okunamadı: %v", ErrBadPending, path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f pendingFile
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%w: JSON çözülemedi: %v", ErrBadPending, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("%w: dosyada tek bir JSON nesnesi olmalı", ErrBadPending)
	}
	if f.Format == pendingFormat && f.Version == oldPending && oldAddress.MatchString(f.Transaction.Sender) {
		return nil, fmt.Errorf("%w: %s adres biçimi değişmeden önceki sürümle yazılmış (kayıt sürümü %d). Test ağları o değişiklikle "+
			"sıfırlandı: eski zincirde imzalanmış bu işlem yeni zincirde geçmez ve dosya elle silinebilir", ErrBadPending, path, oldPending)
	}
	if f.Format != pendingFormat || f.Version != pendingVersion {
		return nil, fmt.Errorf("%w: biçim %q sürüm %d", ErrBadPending, f.Format, f.Version)
	}
	if f.Network != h.Network || p == nil || p.Name != h.Network {
		return nil, fmt.Errorf("%w: kayıt %q ağı için, cüzdan %q ağında", ErrBadPending, f.Network, h.Network)
	}
	created, err := time.Parse(time.RFC3339, f.Created)
	if err != nil {
		return nil, fmt.Errorf("%w: created alanı okunamadı", ErrBadPending)
	}
	if err := f.Transaction.VerifyStateless(p); err != nil {
		return nil, fmt.Errorf("%w: işlem doğrulanamadı: %v", ErrBadPending, err)
	}
	if f.Transaction.Sender != h.AccountID {
		return nil, fmt.Errorf("%w: işlem bu cüzdanın adresinden değil", ErrBadPending)
	}
	if f.TxID != f.Transaction.ID() {
		return nil, fmt.Errorf("%w: txid alanı işlemin kimliği değil", ErrBadPending)
	}
	return &Pending{TxID: f.TxID, Created: created, Tx: f.Transaction}, nil
}

// RemovePending txid kimlikli işlemin kaydını siler (işlem onaylandığında ya da süresi
// dolduğunda; ClosePending). Silmeden önce kaydı yeniden okur. Kayıt yoksa silinecek bir şey
// kalmamıştır (başka bir komut kapatmıştır) ve hata dönmez. Yerinde başka bir işlemin kaydı varsa
// ErrPendingChanged döner ve hiçbir şeyi silmez: aynı cüzdan dosyasıyla çalışan başka bir süreç
// bu arada kaydı kapatıp yeni bir işlem imzalamıştır; bayatlamış bir okumayla o yeni kayıt
// silinirse kilit, sonucu belli olmayan bir işlem varken kalkardı. Okuma ile silme arasında
// kilit yoktur: araya yeni bir kaydın girmesi için o aralıkta bir sürecin kaydı kapatması, bir
// başkasının da düğüme sorup parolayı türeterek imzalaması gerekir. Yine de aynı cüzdan
// dosyasıyla aynı anda birden çok komut çalıştırılmamalıdır (docs/CUZDAN.md, bekleyen işlem
// kaydı).
func RemovePending(path string, h Header, p *core.Params, txid string) error {
	cur, err := LoadPending(path, h, p)
	if err != nil || cur == nil {
		return err
	}
	if cur.TxID != txid {
		return ErrPendingChanged
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("bekleyen işlem kaydı silinemedi: %w", err)
	}
	// Dizin girdisi diske inmeden elektrik kesilirse kayıt geri gelir ve yeniden kapatılır: silme
	// yapılmış sayılır, eşitleme hatası bildirilmez.
	_ = syncDir(path)
	return nil
}
