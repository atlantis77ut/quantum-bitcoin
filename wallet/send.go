package wallet

import (
	"errors"
	"fmt"
	"math"
	"time"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/crypto"
)

const (
	// FeeAuto SendRequest.Fee'de "en az ücret" demektir: düğümün bildirdiği, yerleşik en az ücretten
	// (core.MempoolMinFee) az olamaz.
	FeeAuto int64 = -1

	// lifetimeSlack en kısa işlem süresinin havuzun kabul marjını (core.MempoolExpiryMargin)
	// aştığı blok sayısıdır: özet gösterilip parola yazılırken gelen bloklar işlemi marjın altına
	// düşürmesin.
	lifetimeSlack = 20
	// unusualFeeFactor bir ücretin, yerleşik en az ücretin (core.MempoolMinFee) kaç katından
	// sonra olağan dışı sayılacağıdır (UnusualFee).
	unusualFeeFactor = 100

	// ExpiryDepth süresi dolan bir işlemin "artık zincire giremez" sayılması için düğümün ucunun
	// son kullanma yüksekliğini kaç bloktan fazla geçmesi gerektiğidir. Uç o yüksekliğe vardığında
	// işlem bu zincire giremez, ama sığ bir reorg onu son anda içeren bir dalı öne geçirebilir:
	// cüzdan "ödeme yapılmadı" deyip ikincisini imzaladıktan sonra ilki de onaylanırdı. Bundan
	// derin bir reorg bu payı da aşar (docs/CUZDAN.md, sınırlar).
	ExpiryDepth = 6
)

var (
	ErrBadRequest   = errors.New("gönderim isteği geçersiz")
	ErrInsufficient = errors.New("bakiye yetersiz")
	ErrFeeQuote     = errors.New("düğümün istediği en az ücret olağan dışı yüksek")
	ErrTipAhead     = errors.New("düğümün bildirdiği yükseklik bu bilgisayarın saatine göre olanaksız")
	ErrPoolBusy     = errors.New("düğümün havuzunda bu adresten giden bir işlem bekliyor")
	ErrNonceMoved   = errors.New("düğüm işlemi zincirde göstermiyor ama adresin sıradaki nonce'u bu işlemi geçmiş")
)

// ParamsFor cüzdanın açılabildiği bir ağın parametrelerini döndürür.
func ParamsFor(network string) (*core.Params, error) {
	if err := CheckNetwork(network); err != nil {
		return nil, err
	}
	return core.ParamsByName(network)
}

// UnusualFee ücretin olağan en az ücretin çok üstünde olduğunu söyler. Düğümün bildirdiği en az
// ücret böyleyse cüzdan onu kendiliğinden ödemez (ErrFeeQuote); kullanıcının verdiği ücret
// böyleyse özet uyarır.
func UnusualFee(fee int64) bool {
	return fee > unusualFeeFactor*core.MempoolMinFee
}

// MinTxLifetime cüzdanın imzaladığı en kısa işlem süresidir (blok).
func MinTxLifetime() int64 {
	return core.MempoolExpiryMargin + lifetimeSlack
}

// SendRequest kullanıcının gönderim isteğidir; tutarlar taban birimdir. Receiver alıcının hesap
// kimliğidir: çağıran, kullanıcının yazdığı adres metnini cüzdanın ağıyla address.Decode'dan
// geçirir (yazım denetimi ve ağ öneki orada denetlenir) ve çıkan kimliği verir.
type SendRequest struct {
	Receiver string
	Amount   int64
	Fee      int64 // FeeAuto: en az ücret
	Lifetime int64 // blok; 0: ağın varsayılanı (core.Params.DefaultTxLifetime)
}

// Quote imzalanmaya hazır işlem ve kullanıcıya gösterilecek özetidir.
type Quote struct {
	Tx        core.Transaction // imzasız: Sender, PublicKey ve Signature boş
	TipHeight int64            // düğümün ucu
	Spendable int64            // düğümün bildirdiği harcanabilir bakiye
	Remaining int64            // gönderimden sonra kalan harcanabilir bakiye
}

// Prepare isteği denetler, düğümden nonce'u, politikayı ve bakiyeyi alır ve imzalanacak işlemi
// kurar. Hiçbir şey imzalamaz ve diske yazmaz.
//
// Son kullanma yüksekliği düğümün ucundan sayılır (uç + süre). Uç düğümün sözüdür; yalan söyleyen
// bir düğüm cüzdana çok ileri bir yükseklik imzalatıp işlemi elinde tutabilirdi. Bu yüzden
// yükseklik saatle sınırlanır: genesis zamanından bugüne geçen süreden kestirilen yükseklik + en
// uzun işlem süresi aşılırsa ErrTipAhead döner. Zincir bu kestirimin gerisinde kalabilir (test
// ağlarında kazım durur), belirgin biçimde önüne geçemez; sınır geride kalan zincirde gevşektir.
// Kestirim genesis damgasından sayıldığından, zincirin ilk bloğu damgadan ne kadar sonra
// kazıldıysa sınır da o kadar gevşektir (docs/CUZDAN.md, düğüme güven).
//
// Düğümün havuzunda bu adresten giden işlem bekliyorsa ErrPoolBusy döner (PoolBusy).
func Prepare(c *Client, h Header, p *core.Params, req SendRequest, now time.Time) (*Quote, error) {
	if p == nil || p.Name != h.Network {
		return nil, ErrNetworkMismatch
	}
	if !crypto.IsValidAccountID(req.Receiver) {
		return nil, fmt.Errorf("%w: alıcı bir hesap kimliği değil (adres metni address.Decode ile çözülerek verilir)", ErrBadRequest)
	}
	// Başlığın iki alanı aynı hesabı göstermelidir (ReadHeader öyle doldurur): düğüme adresle
	// sorulur, kendine gönderim ve kayıt denetimi kimlikle yapılır.
	if id, err := address.Decode(h.Network, string(h.Address)); err != nil || id != h.AccountID {
		return nil, fmt.Errorf("%w: cüzdan başlığındaki adres ile hesap kimliği uyuşmuyor", ErrBadRequest)
	}
	if req.Receiver == h.AccountID {
		return nil, fmt.Errorf("%w: alıcı cüzdanın kendi adresi", ErrBadRequest)
	}
	if req.Amount <= 0 {
		return nil, fmt.Errorf("%w: tutar sıfırdan büyük olmalı", ErrBadRequest)
	}
	lifetime := req.Lifetime
	if lifetime == 0 {
		lifetime = p.DefaultTxLifetime()
	}
	if lifetime < MinTxLifetime() || lifetime > p.MaxTxLifetime() {
		return nil, fmt.Errorf("%w: işlem süresi %d blok, %d ile %d arasında olmalı", ErrBadRequest, lifetime, MinTxLifetime(), p.MaxTxLifetime())
	}

	pol, err := c.Policy(h.Address)
	if err != nil {
		return nil, err
	}
	bal, err := c.Balance(h.Address)
	if err != nil {
		return nil, err
	}
	if err := PoolBusy(bal); err != nil {
		return nil, err
	}

	// Düğüm yerleşik en az ücretin (core.MempoolMinFee) altını bildirse de cüzdan onun altında
	// imzalamaz: öyle bir işlemi öteki düğümler havuzuna almaz, işlem onaylanmaz ve cüzdan süre
	// dolana kadar kilitli kalırdı.
	minFee := max(pol.MinFee, core.MempoolMinFee)
	fee := req.Fee
	switch {
	case fee == FeeAuto && UnusualFee(minFee):
		return nil, fmt.Errorf("%w: %s KUANT; ödemek istiyorsanız ücreti -fee ile açıkça verin", ErrFeeQuote, core.FormatAmount(minFee))
	case fee == FeeAuto:
		fee = minFee
	case fee < 0:
		return nil, fmt.Errorf("%w: ücret negatif olamaz", ErrBadRequest)
	case fee < minFee:
		return nil, fmt.Errorf("%w: ücret %s KUANT, en az ücret %s KUANT", ErrBadRequest, core.FormatAmount(fee), core.FormatAmount(minFee))
	}
	if req.Amount > math.MaxInt64-fee {
		return nil, fmt.Errorf("%w: tutar ile ücretin toplamı çok büyük", ErrBadRequest)
	}
	total := req.Amount + fee
	if total > *bal.Spendable {
		return nil, fmt.Errorf("%w: gereken %s KUANT (tutar + ücret), harcanabilir %s KUANT", ErrInsufficient,
			core.FormatAmount(total), core.FormatAmount(*bal.Spendable))
	}

	if limit := expiryHorizon(p, now); pol.TipHeight > limit-lifetime {
		return nil, fmt.Errorf("%w: düğümün ucu %d, saatten kestirilen yükseklik %d; düğümü ve bilgisayarın saatini denetleyin (zincir gerçekten ilerideyse daha kısa bir -lifetime verin)",
			ErrTipAhead, pol.TipHeight, limit-p.MaxTxLifetime())
	}
	expiry := pol.TipHeight + lifetime
	if expiry < pol.MinExpiryHeight || expiry > pol.MaxExpiryHeight {
		return nil, fmt.Errorf("%w: %d blokluk süre düğümün kabul aralığının dışında (uçtan %d ile %d blok arası); -lifetime ile değiştirin",
			ErrBadRequest, lifetime, pol.MinExpiryHeight-pol.TipHeight, pol.MaxExpiryHeight-pol.TipHeight)
	}
	return &Quote{
		Tx:        core.Transaction{Receiver: req.Receiver, Amount: req.Amount, Fee: fee, ExpiryHeight: expiry, Nonce: pol.NextNonce},
		TipHeight: pol.TipHeight,
		Spendable: *bal.Spendable,
		Remaining: *bal.Spendable - total,
	}, nil
}

// PoolBusy düğümün havuzunda bu adresten giden işlem bekliyorsa ErrPoolBusy döner. Cüzdan aynı
// anda tek işlem açık tutar ve onu kendi kaydından izler (ResolvePending). Kaydı olmayan bir
// dosya havuzda bu adresten işlem görüyorsa onu cüzdanın başka bir kopyası (başka dosyaya
// restore, kopyalanmış ya da taşınmış dosya) göndermiştir ya da kaydı kapanmış bir işlem reorg
// ile havuza dönmüştür. Üstüne imzalanan işlem sıradaki nonce'u alır ve ikisi de onaylanır:
// yanıtı görülmeyen bir ödemenin kayıtsız kopyadan yinelenmesi iki ödeme olurdu. Düğümün
// sözüdür: işlemi havuzunda tutmayan ya da göstermeyen düğümde bir şey yakalamaz, başka bir
// kopyanın çoktan onaylanmış ödemesini de göstermez (docs/CUZDAN.md, bekleyen işlem kaydı).
func PoolBusy(b Balance) error {
	if b.PendingOutgoing == 0 {
		return nil
	}
	return fmt.Errorf("%w (%s KUANT) ve bu cüzdan dosyasında açık kaydı yok: cüzdanın başka bir kopyası göndermiş ya da kaydı "+
		"kapanmış bir işlem havuza dönmüş olmalı. O işlem onaylanana ya da havuzdan düşene kadar bu dosyadan yeni işlem imzalanmaz. "+
		"Bu dosya o işlemin sonucunu izlemez: yapmak istediğiniz ödeme oysa, alıcıya ulaşıp ulaşmadığına bakmadan yeniden göndermeyin",
		ErrPoolBusy, core.FormatAmount(b.PendingOutgoing))
}

// expiryHorizon şimdi imzalanan bir işlemin taşıyabileceği en ileri son kullanma yüksekliğidir:
// genesis zamanından bu yana geçen süreden kestirilen yükseklik + en uzun işlem süresi.
func expiryHorizon(p *core.Params, now time.Time) int64 {
	return (now.Unix()-p.GenesisTimestamp)/p.TargetSpacing + p.MaxTxLifetime()
}

// SendResult Send'in sonucudur. İşlem imzalanmış ve kaydı diske yazılmıştır; SubmitErr düğümün
// onu kabul edip etmediğini söyler (nil: kabul etti). SubmitErr dolu olsa da işlem son kullanma
// yüksekliğine kadar geçerlidir ve ağa ulaşmış olabilir: kayıt açık kalır.
type SendResult struct {
	TxID      string
	Tx        core.Transaction
	SubmitErr error
}

// Send işlemi imzalar, bekleyen işlem kaydını diske yazar ve ancak ondan sonra düğüme gönderir.
// Hata dönerse hiçbir şey gönderilmemiştir; kayıt da yazılmamıştır (tek istisna: dizini diske
// indirilemeyen kayıt geri de alınamadıysa yerinde kalmış olabilir ve hata iletisi bunu söyler,
// WriteNew). Cüzdanın bir kaydı varsa ErrPendingExists döner (kayıt önce ResolvePending ile çözülür
// ve sonuçlandıysa ClosePending ile kapatılır).
func Send(c *Client, k *Key, p *core.Params, q *Quote, pendingPath string, now time.Time) (*SendResult, error) {
	tx := q.Tx
	if err := k.SignTx(&tx, p); err != nil {
		return nil, err
	}
	if err := SavePending(pendingPath, k.Network(), &tx, now); err != nil {
		return nil, err
	}
	return &SendResult{TxID: tx.ID(), Tx: tx, SubmitErr: c.Submit(p.Name, &tx)}, nil
}

// PendingState bekleyen işlemin düğüme göre durumudur.
type PendingState int

const (
	// PendingOpen: işlem ana zincirde değil ve süresi dolmamış; hâlâ onaylanabilir.
	PendingOpen PendingState = iota + 1
	// PendingConfirmed: işlem düğümün ana zincirinde.
	PendingConfirmed
	// PendingExpired: düğümün ucu son kullanma yüksekliğini ExpiryDepth'ten fazla geçmiş ve işlem
	// ana zincirde değil; artık zincire giremez.
	PendingExpired
)

// PendingReport ResolvePending'in bulduğu durumdur.
type PendingReport struct {
	State         PendingState
	Pending       *Pending
	TipHeight     int64 // düğümün ucu
	Height        int64 // PendingConfirmed: işlemin bloğunun yüksekliği
	Confirmations int64 // PendingConfirmed: onay sayısı
	Resubmitted   bool  // PendingOpen: işlem düğüme yeniden gönderildi (süresi dolmamışsa ve resubmit ise)
	SubmitErr     error // Resubmitted ise düğümün yanıtı (nil: havuza alındı)
}

// ResolvePending cüzdanın bekleyen işlem kaydı varsa durumunu düğüme sorar; kayıt yoksa
// (nil, nil) döner. Kaydı silmez: onaylanmış ya da süresi dolmuş işlemin kaydını, sonucu
// kullanıcıya bildirdikten sonra çağıran kapatır (ClosePending). resubmit true ise açık işlemi
// düğüme yeniden gönderir (aynı işlem: ikinci bir ödeme doğmaz); false ise yalnızca bakar.
//
// Önce uç, sonra işlem sorulur: uç son kullanma yüksekliğini geçtikten sonra sorulan işlem ana
// zincirde değilse bu zincire artık giremez. Ters sırada, iki sorgu arasında gelen bloklarla
// onaylanan bir işlem "süresi doldu" sanılabilirdi. Süre dolumu, uç son kullanma yüksekliğini
// ExpiryDepth bloktan fazla geçene kadar ilan edilmez. Düğüm yanıt veremezse hata döner.
//
// Süresi dolan ve onaylanmayan işlemin nonce'u harcanmamış olmalıdır. Düğümün bildirdiği sıradaki
// nonce onu geçmişse ErrNonceMoved döner: ya işlem aslında onaylanmıştır (işlem sorgusunu düğüm
// değil araya giren bir sunucu yanıtlıyor olabilir) ya da aynı nonce'la başka bir işlem
// onaylanmıştır (cüzdanın başka bir kopyası göndermiştir ya da bu işlem, zincirin gerisinde kalmış
// bir düğümün bildirdiği eski nonce'la imzalanmıştır). İkisinde de "ödeme yapılmadı" denemez.
// İkinci durumda her düğüm aynı yanıtı verir ve kayıt kendiliğinden kapanmaz: kullanıcı ödemeyi
// kendisi doğrulayıp kayıt dosyasını elle siler (docs/CUZDAN.md, bekleyen işlem kaydı).
//
// Onay da süre dolumu da düğümün sözüdür (docs/CUZDAN.md, düğüme güven); bir onay kesinlik
// değildir, reorg işlemi zincirden düşürebilir.
func ResolvePending(c *Client, pendingPath string, h Header, p *core.Params, resubmit bool) (*PendingReport, error) {
	pend, err := LoadPending(pendingPath, h, p)
	if err != nil || pend == nil {
		return nil, err
	}
	pol, err := c.Policy(h.Address)
	if err != nil {
		return nil, err
	}
	st, err := c.TxStatus(pend.TxID)
	if err != nil {
		return nil, err
	}
	r := &PendingReport{State: PendingOpen, Pending: pend, TipHeight: pol.TipHeight}
	switch {
	case st.Found:
		r.State, r.Height, r.Confirmations = PendingConfirmed, st.Height, st.Confirmations
	case pol.TipHeight-ExpiryDepth > pend.Tx.ExpiryHeight:
		if pol.NextNonce > pend.Tx.Nonce {
			return nil, fmt.Errorf("%w: işlem %s (alıcı %s, tutar %s KUANT, nonce %d), düğümün bildirdiği sıradaki nonce %d; kayıt yerinde bırakıldı (%s)",
				ErrNonceMoved, pend.TxID, AddressText(p.Name, pend.Tx.Receiver), core.FormatAmount(pend.Tx.Amount), pend.Tx.Nonce, pol.NextNonce, pendingPath)
		}
		r.State = PendingExpired
	}
	// Uç son kullanma yüksekliğine vardıysa işlem sıradaki bloğa giremez; yeniden göndermek
	// yalnızca ret üretirdi.
	if resubmit && r.State == PendingOpen && pol.TipHeight < pend.Tx.ExpiryHeight {
		r.Resubmitted, r.SubmitErr = true, c.Submit(p.Name, &pend.Tx)
	}
	return r, nil
}

// AddressText bir işlemdeki hesap kimliğini kullanıcıya gösterilecek adres metniyle yazar. Kimlik
// cüzdanın doğruladığı bir işlemden gelir ve çevrilememesi beklenmez; çevrilemezse kullanıcı boş
// bir satır değil, neyin yazılamadığını görür.
func AddressText(network, accountID string) string {
	text, err := address.Encode(network, accountID)
	if err != nil {
		return fmt.Sprintf("(adres yazılamadı: hesap kimliği %q)", accountID)
	}
	return string(text)
}

// ClosePending sonucu belli olmuş (onaylanmış ya da süresi dolmuş) işlemin kaydını kapatır; cüzdan
// yeniden imzalayabilir. Çağıran önce sonucu kullanıcıya bildirir: kayıt kapandıktan sonra cüzdan
// o işlemi hatırlamaz, sonucu görmeyen kullanıcı aynı ödemeyi yeniden gönderebilir. Açık işlemin
// kaydı kapatılmaz. Kayıt bu arada kapatıldıysa ya da değiştiyse RemovePending'in kuralı geçer.
func ClosePending(pendingPath string, h Header, p *core.Params, r *PendingReport) error {
	if r == nil || r.State == PendingOpen {
		return errors.New("sonucu belli olmayan işlemin kaydı kapatılmaz")
	}
	return RemovePending(pendingPath, h, p, r.Pending.TxID)
}
