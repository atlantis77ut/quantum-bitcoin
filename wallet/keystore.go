package wallet

import (
	"bytes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"

	"quantum-bitcoin/address"
)

// Cüzdan dosyası (sürüm 2) tek bir JSON nesnesidir; alanları keyFile'dadır, ikili alanlar base64
// yazılır. Şifreli metin 32 baytlık ana sır ile 16 baytlık kimlik doğrulama etiketidir. Şifreleme
// anahtarı Argon2id(parola, tuz, kdf_params) çıktısının 32 baytıdır; şifreli metin dışındaki
// bütün alanlar şifreli ana sırra ek veri olarak bağlanır (keyFile.aad). Ağ ve adres dosyada açık
// durur: bakiye sorgusu parola istemez. Anahtar dosyada saklanmaz, her açılışta ana sırdan
// türetilir ve dosyadaki adresle karşılaştırılır.
//
// address alanı adres metnidir (address paketi; ağın öneki ve yazım denetimiyle), kanonik
// yazımıyla. Sürüm 1 aynı alanda adres biçimi değişmeden önceki adresi ("QBTC" + 40 hex) taşırdı;
// o dosyalar açılmaz (ErrOldFile): adres değişti, test ağları sıfırlandı. Anahtar türetme ve
// yedek kodu değişmedi; cüzdan yedek kodundan yeni bir dosyaya geri getirilir.
const (
	fileFormat    = "qbtc-wallet"
	fileVersion   = 2
	oldVersion    = 1
	kdfName       = "argon2id"
	cipherName    = "xchacha20-poly1305"
	fileTag       = "QBTC-WALLET-FILE-v2"
	saltSize      = 16
	maxFileBytes  = 16 << 10
	maxMemoryKiB  = 1 << 20
	maxKDFTime    = 16
	maxKDFThreads = 16
)

var (
	ErrWrongPassword = errors.New("parola yanlış ya da cüzdan dosyası değiştirilmiş")
	ErrBadFile       = errors.New("cüzdan dosyası geçersiz")
	ErrOldFile       = errors.New("dosya adres biçimi değişmeden önceki sürümle yazılmış")
	ErrKeyMismatch   = errors.New("cüzdan dosyasındaki adres ana sırdan türetilen adresle uyuşmuyor")
	ErrBadKDF        = errors.New("geçersiz anahtar türetme parametreleri")
	ErrLooseMode     = errors.New("cüzdan dosyasını başka kullanıcılar da okuyabiliyor")
)

// KDFParams Argon2id parametreleridir ve cüzdan dosyasında saklanır.
type KDFParams struct {
	Time      uint32 `json:"time"`
	MemoryKiB uint32 `json:"memory_kib"`
	Threads   uint8  `json:"threads"`
}

// DefaultKDF yeni cüzdan dosyalarının parametreleridir: 3 geçiş, 256 MiB, 4 iş parçacığı (RFC
// 9106'nın bellek kısıtlı ortam önerisinin dört katı bellek). Parametreler dosyada saklandığı
// için sonraki sürümler eski dosyaları bozmadan değiştirebilir.
func DefaultKDF() KDFParams {
	return KDFParams{Time: 3, MemoryKiB: 256 << 10, Threads: 4}
}

// validate parametrelerin kabul edilen aralıkta olduğunu denetler. Üst sınırlar, hazırlanmış bir
// dosyanın açılırken gigabaytlarca bellek ya da dakikalarca işlemci harcatmasını önler; alt sınır
// Argon2'nin kendi koşuludur (iş parçacığı başına en az 8 KiB).
func (p KDFParams) validate() error {
	if p.Time < 1 || p.Time > maxKDFTime || p.Threads < 1 || p.Threads > maxKDFThreads ||
		p.MemoryKiB < 8*uint32(p.Threads) || p.MemoryKiB > maxMemoryKiB {
		return fmt.Errorf("%w: time=%d memory_kib=%d threads=%d", ErrBadKDF, p.Time, p.MemoryKiB, p.Threads)
	}
	return nil
}

type keyFile struct {
	Format     string    `json:"format"`
	Version    int       `json:"version"`
	Network    string    `json:"network"`
	Address    string    `json:"address"`
	KDF        string    `json:"kdf"`
	KDFParams  KDFParams `json:"kdf_params"`
	Salt       []byte    `json:"salt"`
	Cipher     string    `json:"cipher"`
	Nonce      []byte    `json:"nonce"`
	Ciphertext []byte    `json:"ciphertext"`

	// parseFile'ın Address alanından çözdükleri (dosyaya yazılmaz): hesap kimliği ve adresin türü
	// belli değeri.
	id   string
	addr address.Address
}

// aad şifreli ana sırra bağlanan başlıktır: sürüm etiketi ile dosyanın ağ, adres, KDF adı, KDF
// parametreleri, tuz ve şifre adı alanları, her biri 4 baytlık büyük-endian uzunluğuyla.
// Herhangi biri değiştirilirse dosya açılmaz.
func (f *keyFile) aad() []byte {
	var params [9]byte
	binary.BigEndian.PutUint32(params[0:], f.KDFParams.Time)
	binary.BigEndian.PutUint32(params[4:], f.KDFParams.MemoryKiB)
	params[8] = f.KDFParams.Threads
	var b bytes.Buffer
	for _, field := range [][]byte{[]byte(fileTag), []byte(f.Network), []byte(f.Address), []byte(f.KDF), params[:], f.Salt, []byte(f.Cipher)} {
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(field)))
		b.Write(l[:])
		b.Write(field)
	}
	return b.Bytes()
}

// Header cüzdan dosyasının parola gerekmeden okunan alanlarıdır. Parolayla doğrulanmamıştır:
// dosyayı değiştirebilen biri bunları da değiştirebilir. Open aynı alanları doğrular. Address
// dosyadaki adres metnidir; AccountID onun gösterdiği hesap kimliğidir (işlemlerde geçen ad).
// ReadHeader ikisini birlikte doldurur: AccountID, Address'in Network ağında çözülmüş hâlidir.
type Header struct {
	Network   string
	Address   address.Address
	AccountID string
}

// Seal ana sırrı parolayla şifreler ve cüzdan dosyasının içeriğini döndürür. Her çağrı yeni tuz
// ve nonce üretir.
func (k *Key) Seal(password []byte, p KDFParams) ([]byte, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	salt, nonce := make([]byte, saltSize), make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	aead, err := newAEAD(password, salt, p)
	if err != nil {
		return nil, err
	}
	f := keyFile{Format: fileFormat, Version: fileVersion, Network: k.network, Address: string(k.address), KDF: kdfName, KDFParams: p,
		Salt: salt, Cipher: cipherName, Nonce: nonce}
	f.Ciphertext = aead.Seal(nil, nonce, k.master, f.aad())
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// Open cüzdan dosyasının içeriğini parolayla çözer, anahtarı ana sırdan türetir ve dosyadaki
// adresle karşılaştırır. Parola yanlışsa ya da dosyanın herhangi bir alanı değiştirilmişse
// ErrWrongPassword döner (ikisi ayırt edilemez). ErrKeyMismatch, ana sır doğru çözüldüğü hâlde
// bu sürümün ondan dosyayı yazan sürümünkinden başka bir adres türettiğini söyler.
func Open(data, password []byte) (*Key, error) {
	f, err := parseFile(data)
	if err != nil {
		return nil, err
	}
	aead, err := newAEAD(password, f.Salt, f.KDFParams)
	if err != nil {
		return nil, err
	}
	master, err := aead.Open(nil, f.Nonce, f.Ciphertext, f.aad())
	if err != nil {
		return nil, ErrWrongPassword
	}
	defer clear(master)
	k, err := KeyFromMaster(f.Network, master)
	if err != nil {
		return nil, err
	}
	if k.address != f.addr || k.id != f.id {
		k.Wipe()
		return nil, ErrKeyMismatch
	}
	return k, nil
}

// ReadHeader cüzdan dosyasının ağını ve adresini parola istemeden okur (bkz. Header).
func ReadHeader(data []byte) (Header, error) {
	f, err := parseFile(data)
	if err != nil {
		return Header{}, err
	}
	return Header{Network: f.Network, Address: f.addr, AccountID: f.id}, nil
}

// parseFile dosya içeriğini çözer ve şifre çözmeden önce denetlenebilen her şeyi denetler.
func parseFile(data []byte) (*keyFile, error) {
	if len(data) > maxFileBytes {
		return nil, fmt.Errorf("%w: %d bayt, en çok %d", ErrBadFile, len(data), maxFileBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f keyFile
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%w: JSON çözülemedi: %v", ErrBadFile, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("%w: dosyada tek bir JSON nesnesi olmalı", ErrBadFile)
	}
	if f.Format == fileFormat && f.Version == oldVersion {
		return nil, fmt.Errorf("%w: %w (dosya sürümü %d). O sürümün adresleri artık geçerli değil ve test ağları sıfırlandı; "+
			"cüzdanı yedek kodundan yeni bir dosyaya geri getirin (qbtc-wallet restore). Yedek kodu elinizde yoksa onu yalnızca "+
			"bu dosyayı yazan eski sürüm gösterebilir (o sürümün backup komutu)", ErrBadFile, ErrOldFile, oldVersion)
	}
	if f.Format != fileFormat || f.Version != fileVersion {
		return nil, fmt.Errorf("%w: biçim %q sürüm %d, beklenen %q sürüm %d", ErrBadFile, f.Format, f.Version, fileFormat, fileVersion)
	}
	if f.KDF != kdfName || f.Cipher != cipherName {
		return nil, fmt.Errorf("%w: desteklenmeyen kdf %q ya da cipher %q", ErrBadFile, f.KDF, f.Cipher)
	}
	if err := CheckNetwork(f.Network); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadFile, err)
	}
	// Adres dosyanın ağının adresi olmalıdır (yazım denetimi ve ağ öneki) ve kanonik yazılmış
	// olmalıdır: aynı adresin büyük harfli yazımı ayrı bir dosya içeriği sayılmaz.
	id, err := address.Decode(f.Network, f.Address)
	if err != nil {
		return nil, fmt.Errorf("%w: adres alanı %s ağının adresi değil: %w", ErrBadFile, f.Network, err)
	}
	addr, err := address.Encode(f.Network, id)
	if err != nil || string(addr) != f.Address {
		return nil, fmt.Errorf("%w: adres alanı kanonik yazımda (küçük harf) değil", ErrBadFile)
	}
	f.id, f.addr = id, addr
	if err := f.KDFParams.validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadFile, err)
	}
	if len(f.Salt) != saltSize || len(f.Nonce) != chacha20poly1305.NonceSizeX || len(f.Ciphertext) != MasterSize+chacha20poly1305.Overhead {
		return nil, fmt.Errorf("%w: tuz, nonce ya da şifreli metin uzunluğu beklenmedik", ErrBadFile)
	}
	return &f, nil
}

// newAEAD paroladan Argon2id ile 256 bitlik anahtar türetir ve XChaCha20-Poly1305'i kurar.
func newAEAD(password, salt []byte, p KDFParams) (cipher.AEAD, error) {
	key := argon2.IDKey(password, salt, p.Time, p.MemoryKiB, p.Threads, chacha20poly1305.KeySize)
	defer clear(key)
	return chacha20poly1305.NewX(key)
}

// WriteNew içeriği yeni bir dosyaya yazar ve diske indirir. Dosya zaten varsa hata verir
// (os.ErrExist): var olan bir cüzdanın ya da kaydın üzerine asla yazılmaz. İzinler yalnızca
// sahibine okuma ve yazmadır.
//
// İçerik önce aynı dizinde geçici bir dosyaya (path + ".tmp-" + rastgele ek) yazılıp diske
// indirilir; dosya asıl adını sabit bağla (link) alır. Böylece asıl adda ya dosya yoktur ya da
// içeriğin tamamı vardır: yarıda kesilen bir yazım (elektrik kesintisi, öldürülen süreç) asıl adda
// boş ya da yarım dosya bırakmaz. Bekleyen işlem kaydı için bu şarttır: yarım kayıt okunamaz,
// cüzdan da okuyamadığı kaydı silmediğinden hiçbir şey gönderilmemişken kilitli kalırdı. Kesilen
// yazımdan geriye ".tmp-" ekli bir dosya kalabilir; silinebilir. Sabit bağı desteklemeyen dosya
// sistemlerinde (ör. FAT) hata verir.
//
// Dizin girdisi diske indirilemezse (syncDir) dosya geri alınır ve hata döner: çağıran, dosya
// kalıcı olmadan devam etmez. Geri alma da başarısız olursa hata iletisi dosyanın yerinde kalmış
// olabileceğini söyler.
func WriteNew(path string, data []byte) error {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp-%x", path, suffix)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := linkFile(tmp, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return &os.PathError{Op: "link", Path: path, Err: os.ErrExist}
		}
		return fmt.Errorf("%s oluşturulamadı (dosya sistemi sabit bağı desteklemiyor olabilir): %w", path, err)
	}
	if err := syncParent(path); err != nil {
		if rmErr := os.Remove(path); rmErr != nil {
			return fmt.Errorf("%s diske indirilemedi ve geri alınamadı (%v), dosya yerinde kalmış olabilir: %w", path, rmErr, err)
		}
		return fmt.Errorf("%s diske indirilemedi: %w", path, err)
	}
	return nil
}

// WriteNew'un sınamalarda araya girilen dosya sistemi çağrıları.
var (
	linkFile   = os.Link
	syncParent = syncDir
)

// syncDir path'in dizin girdisini diske indirir. Dizin eşitlemeyi desteklemeyen dosya sistemleri
// vardır (EINVAL ya da "desteklenmiyor" döner); orada yapılabilecek bir şey yoktur ve hata
// sayılmaz. Başka her hata (ör. G/Ç hatası) döner.
func syncDir(path string) error {
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	return nil
}

// ReadFile cüzdan dosyasını okur. Düzenli bir dosya olmalı ve maxFileBytes'ı aşmamalıdır.
func ReadFile(path string) ([]byte, error) {
	data, err := readRegular(path, maxFileBytes)
	if errors.Is(err, errNotRegular) {
		return nil, fmt.Errorf("%w: %s düzenli bir dosya değil ya da %d bayttan büyük", ErrBadFile, path, maxFileBytes)
	}
	return data, err
}

// errNotRegular readRegular'ın dosyayı okumayı reddetmesidir.
var errNotRegular = errors.New("düzenli bir dosya değil ya da çok büyük")

// readRegular en çok limit baytlık düzenli bir dosyayı okur; aygıt, boru ya da daha büyük dosya
// için errNotRegular döner (içeriğin tamamı belleğe alınmadan). Tür dosya açılmadan önce de
// denetlenir: yazanı olmayan bir boruyu (FIFO) açmak süresiz beklerdi.
func readRegular(path string, limit int64) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errNotRegular
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err = f.Stat(); err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > limit {
		return nil, errNotRegular
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errNotRegular
	}
	return data, nil
}

// CheckPrivate dosyanın yalnızca sahibine açık olduğunu denetler; grup ya da diğer kullanıcılara
// açık bir izin varsa ErrLooseMode döner. İzinleri uygulamayan dosya sistemlerinde (ör. WSL'de
// Windows sürücüleri) yeni yazılan dosya da böyle görünür: çağıran bunu uyarı olarak gösterir.
func CheckPrivate(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: %s izinleri %04o, beklenen 0600", ErrLooseMode, path, fi.Mode().Perm())
	}
	return nil
}
