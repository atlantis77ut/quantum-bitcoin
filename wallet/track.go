package wallet

import (
	"errors"
	"fmt"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
)

var (
	// ErrNodeBehind düğümün ucu, cüzdanın onaylandığını bildiği bir işlemin bloğunun altındayken döner.
	ErrNodeBehind = errors.New("düğüm cüzdanın gerisinde")
	// ErrRequestUnsure bir istek kimliğinin işlemi geçmişte onaylanmış yazarken düğüm onu zincirde
	// göstermediğinde döner.
	ErrRequestUnsure = errors.New("istek kimliğinin sonucu belirsiz")
	// ErrHistoryStale sayacın altındaki bir nonce'u, düğümün zincirinde bu dosyanın bildiği
	// işlemlerden hiçbiri harcamamışken döner (CheckRecent).
	ErrHistoryStale = errors.New("geçmiş düğümün zincirindeki son işlemleri açıklamıyor")
)

// lateChecks FindDuplicate'in düğüme sorduğu, geçmişte "yapılmadı" yazan en çok kayıt sayısıdır.
const lateChecks = 8

// chainStatus işlemin düğümün ana zincirindeki durumunu sorar. İşlem son kullanma yüksekliğinden
// (expiry) sonraki bir blokta olamaz (uzlaşma kuralı); öyle diyen yanıt reddedilir: olmayan bir
// yükseklik geçmişe yazılırsa kaydı sonradan soran her düğüm "geride" görünürdü.
func chainStatus(c *Client, txid string, expiry int64) (TxStatus, error) {
	st, err := c.TxStatus(txid)
	if err != nil {
		return TxStatus{}, err
	}
	if st.Found && st.Height > expiry {
		return TxStatus{}, fmt.Errorf("%w: düğüm %s işlemini %d yüksekliğindeki blokta gösteriyor, işlem ise %d yüksekliğine kadar geçerli",
			ErrNodeResponse, txid, st.Height, expiry)
	}
	return st, nil
}

// WatchLast kapatılmış kayıtları düğümün söylediğiyle karşılaştırır; çelişen kayıt varsa bekleyen
// işlem kaydını o işlemle yeniden açar ve açılan kaydı döndürür. Açık kayıt yokken, yeni bir
// imzadan ve "açık işlem yok" yanıtından önce çağrılır. İki çelişkiye bakar.
//
// "Yapılmadı" (süresi doldu, çakıştı) diye kapatılan son işlem sonradan zincire girmişse kayıt
// yeniden açılır: süre dolumu düğümün sözüdür.
//
// "Onaylandı" diye kapatılan işlem zincirden düşmüşse (sığ reorg) ve yeniden gönderilebilecekse
// kayıt yeniden açılır: işlem düğüme yeniden ulaşmadıkça ne o ne de sonraki nonce'lar onaylanır.
// İmzalı işlemi saklanan onaylı kayıtların en büyük nonce'lusu sorulur (o zincirdeyse öncekilerin
// nonce'ları da harcanmıştır); açılan kayıt izlenirken önündeki düşmüş işlemler de yeniden
// gönderilir (ResolvePending). Nonce'u zincirde başka bir işlem tutuyorsa kayıt açılmaz: işlem artık
// gönderilemez ve açık bir kayıt cüzdanı süresi dolana kadar kilitlerdi. O durumu CheckRecent görür,
// uzlaştırma nonce'u tutan işlemi içe aktarır ve kayıt, süresi dolana kadar "onaylandı" kalır
// (bekletilir: sığ çatal geri dönerse işlem yeniden zincire girer). Düğüm nonce'u dolu sayarken
// kayıt yalnızca nonce'u havuzdaki bir işlem tutuyorsa açılır (işlemin kendisi olabilir); düğümün
// sıradaki nonce'u daha ötedeyse nonce'u zincirde bilinmeyen bir işlem tutuyor olabilir ve kayıt
// açılmaz.
//
// İkisinde de cüzdanın bildiği, yeni bir ödemeye dayanak olamaz: işlem yeniden sonuçlanana kadar
// cüzdan imzalamaz. Yeniden açmak geçmişi değiştirmez; yeni sonuç, kayıt yeniden kapatılırken
// yazılır (History.closeOwn).
//
// Önce uç, sonra işlem sorulur (ResolvePending'deki gerekçeyle). "Onaylandı" yazan işlemi
// göstermeyen düğümün ucu o işlemin bloğunun altındaysa düğüm zincirin gerisindedir: kayıt
// açılmaz, ErrNodeBehind döner.
func WatchLast(c *Client, hist *History, pendingPath string, h Header, p *core.Params) (*Closed, error) {
	last := hist.Last()
	if last == nil {
		return nil, nil
	}
	pol, err := c.Policy(h.Address)
	if err != nil {
		return nil, err
	}
	reopen := func(cl *Closed) (*Closed, error) {
		if err := writePending(pendingPath, p, &cl.Pending); err != nil {
			return nil, err
		}
		return cl, nil
	}
	if last.Record.Outcome != OutcomeConfirmed {
		st, err := chainStatus(c, last.Record.TxID, last.Record.ExpiryHeight)
		if err != nil {
			return nil, err
		}
		if st.Found {
			return reopen(last)
		}
	}
	lost := hist.keptConfirmed()
	if lost == nil {
		return nil, nil
	}
	rec := &lost.Record
	st, err := chainStatus(c, rec.TxID, rec.ExpiryHeight)
	if err != nil || st.Found {
		return nil, err
	}
	if pol.TipHeight < rec.Height {
		return nil, fmt.Errorf("%w: kapatılmış %s işlemi %d yüksekliğindeki blokta onaylanmıştı; düğümün ucu %d. Düğümün zinciri "+
			"yakalamasını bekleyin ya da başka bir düğüm kullanın", ErrNodeBehind, rec.TxID, rec.Height, pol.TipHeight)
	}
	if pol.NextNonce > rec.Nonce {
		// Düğüm bu nonce'u dolu sayıyor. İşlemin kendisi havuza dönmüş olabilir (kayıt açılır ve işlem
		// izlenir); nonce'u zincirde başka bir işlem tutuyorsa kayıt açılmaz.
		for _, o := range hist.byNonce()[rec.Nonce] {
			if o.TxID == rec.TxID || o.Outcome != OutcomeConfirmed {
				continue
			}
			st, err := chainStatus(c, o.TxID, o.ExpiryHeight)
			if err != nil || st.Found {
				return nil, err
			}
		}
		// Düğümün sıradaki nonce'u havuzdaki işlemleri de sayar (onaylı nonce + havuzdaki işlem sayısı +
		// 1). Kaydın nonce'unun tam bir fazlasıysa ve havuzda bu adresten işlem bekliyorsa o nonce'u
		// havuzdaki işlem tutuyordur: işlemin kendisi olabilir. Daha büyükse nonce'u zincirde bilinmeyen
		// bir işlem tutuyor olabilir (cüzdanın başka bir kopyasının işlemi; ardından gönderdiği havuzda):
		// kayıt açılmaz. Havuz boşalana kadar cüzdan zaten imzalamaz (ErrPoolBusy); sonrasında ya işlem
		// zincirdedir ya da farkı sayaç denetimi (ErrNonceMismatch) ya da CheckRecent görür.
		if pol.NextNonce-1 > rec.Nonce {
			return nil, nil
		}
		bal, err := c.Balance(h.Address)
		if err != nil || bal.PendingOutgoing == 0 {
			return nil, err
		}
	}
	return reopen(lost)
}

// recent kesinleşme sınırı ile sayaç arasındaki nonce'ların düğüme göre durumudur (watchRecent).
type recent struct {
	Settled  uint64  // gözlenen kesinleşme sınırı (History.Settled'dan küçük olmaz)
	Missing  uint64  // bilinen onaylı kayıtlarından hiçbiri zincirde olmayan ilk nonce; yoksa 0
	Believed *Record // Missing nonce'unun "onaylandı" yazan kaydı; o nonce'un onaylı kaydı yoksa nil
}

// watchRecent kesinleşme sınırı ile sayaç arasındaki her nonce için, geçmişte "onaylandı" yazan
// kayıtları düğüme sorar. Bir nonce'un onaylı kayıtlarından biri zincirdeyse o nonce'u harcayan
// işlemi cüzdan biliyordur (aynı nonce'ta iki onaylı kayıt: yeri değişmiş, bekletilen kayıt ve
// yerini alan). Hiçbiri zincirde değilse tarama orada durur (Missing). Baştan kesintisiz olarak
// ExpiryDepth'ten fazla onayla görülen nonce'lar kesinleşmiştir (Settled).
func watchRecent(c *Client, hist *History) (recent, error) {
	v := recent{Settled: hist.Settled()}
	at := hist.byNonce()
	settling := true
	for n := hist.Settled(); n < hist.NextNonce(); n++ {
		var found *TxStatus
		var believed *Record
		for _, r := range at[n] {
			if r.Outcome != OutcomeConfirmed {
				continue
			}
			believed = r
			st, err := chainStatus(c, r.TxID, r.ExpiryHeight)
			if err != nil {
				return recent{}, err
			}
			if st.Found {
				found = &st
				break
			}
		}
		if found == nil {
			v.Missing, v.Believed = n, believed
			return v, nil
		}
		if settling = settling && found.Confirmations > ExpiryDepth; settling {
			v.Settled = n + 1
		}
	}
	return v, nil
}

// CheckRecent sayacın altındaki kesinleşmemiş nonce'ların kayıtlarını düğüme sorar; birinin
// karşılığı zincirde yoksa ErrHistoryStale döner. Düğümün sıradaki nonce'u sayaçla aynıyken ve
// havuzda bu adresten işlem beklemezken anlamlıdır (Prepare'den sonra ve recheck'in içinde
// çağrılır): o durumda zincirde sayacın altındaki her nonce harcanmıştır; karşılığı bulunamayan
// nonce'u bu dosyanın bilmediği bir işlem harcamıştır. Sığ bir reorg, kapatılmış bir işlemin yerine
// cüzdanın başka bir kopyasının işlemini koyduğunda olur: nonce sayısı tutar, içerik tutmaz ve o
// kopyanın ödemesi, uzlaştırmayla öğrenilmeden yineleme denetimine girmez.
func CheckRecent(c *Client, hist *History) error {
	v, err := watchRecent(c, hist)
	switch {
	case err != nil:
		return err
	case v.Missing == 0:
		return nil
	case v.Believed == nil:
		return fmt.Errorf("%w: sayacın (%d) altındaki %d nonce'unun geçmişte onaylanmış kaydı yok", ErrHistoryStale, hist.NextNonce(), v.Missing)
	}
	return fmt.Errorf("%w: geçmişte %d yüksekliğinde onaylandı yazan %s işlemi (nonce %d) düğümün zincirinde yok, düğüm ise o nonce'u "+
		"harcanmış sayıyor. Zincirin son blokları değişmiş ve işlemin yerini bu adresten başka bir işlem (cüzdanın başka bir kopyasının "+
		"ödemesi) almış olabilir", ErrHistoryStale, v.Believed.Height, v.Believed.TxID, v.Missing)
}

// InStep cüzdanın geçmişinin düğümün zincirini açıkladığını denetler ("cüzdan şimdi imzalayabilir
// mi" sorusunun, istenen ödemeden bağımsız bölümü). Sırayla: geçmişte sayacın üstünde onaylı kayıt
// yok (ErrUnreconciled), havuzda bu adresten işlem beklemiyor (ErrPoolBusy), düğümün sıradaki
// nonce'u sayaçta (ErrNonceMismatch), sayacın altındaki kesinleşmemiş kayıtlar zincirde
// (ErrHistoryStale). Hiçbir şeyi değiştirmez.
func InStep(c *Client, hist *History, addr address.Address) error {
	nonce, err := hist.SigningNonce()
	if err != nil {
		return err
	}
	bal, pol, err := nodeState(c, addr)
	if err != nil {
		return err
	}
	if err := PoolBusy(bal); err != nil {
		return err
	}
	if pol.NextNonce != nonce {
		return nonceMismatch(nonce, pol.NextNonce)
	}
	return CheckRecent(c, hist)
}

// Observe kesinleşme sınırının, düğümün şimdi söylediğine göre ilerleyebileceği yeri verir; kayıt
// kapatılırken geçmişe yazılır (ClosePending). Düğüme ulaşılamazsa şimdiki sınırı verir: sınırın
// ilerlememesi yalnızca sonraki imzalardan önce daha çok kaydın sorulması demektir.
func Observe(c *Client, hist *History) uint64 {
	v, err := watchRecent(c, hist)
	if err != nil {
		return hist.Settled()
	}
	return v.Settled
}

// Resubmission düğüme yeniden gönderilen bir işlem ve düğümün yanıtıdır.
type Resubmission struct {
	TxID  string
	Nonce uint64
	Err   error // nil: havuza alındı
}

// Resubmit düğümün sıradaki nonce'u upTo'nun gerisindeyse, aradaki nonce'ları taşıyan ve cüzdanın
// onaylandı bildiği işlemleri (History.kept) düğüme nonce sırasıyla yeniden gönderir. Onaylanmış
// bir işlem sığ bir reorg ile zincirden düşmüş ve bağlanılan düğümün havuzuna dönmemiş olabilir
// (düğüm o sırada kapalıydı ya da başka bir düğüme bağlanıldı); işlem düğüme yeniden ulaşmadıkça
// ne o ne de ondan sonraki nonce'lar onaylanır. Aynı imzalı işlemler gönderilir: ikinci bir ödeme
// doğmaz. Son kullanma yüksekliğine havuzun kabul marjından (core.MempoolExpiryMargin) az kalmış
// işlem gönderilmez (düğüm onu almaz) ve dizi ilk gönderilemeyen ya da reddedilen işlemde kesilir:
// sonrakiler onsuz kabul edilmez.
func Resubmit(c *Client, hist *History, p *core.Params, pol Policy, upTo uint64) []Resubmission {
	var out []Resubmission
	for _, tx := range hist.kept(pol.NextNonce, upTo) {
		if tx.ExpiryHeight-pol.TipHeight < core.MempoolExpiryMargin {
			break
		}
		err := c.Submit(p.Name, &tx)
		out = append(out, Resubmission{TxID: tx.ID(), Nonce: tx.Nonce, Err: err})
		if err != nil {
			break
		}
	}
	return out
}

// RequestState bir istek kimliğinin (send -id) düğüme göre durumudur.
type RequestState int

const (
	// RequestNone: bu kimlikle kapatılmış kayıt yok.
	RequestNone RequestState = iota + 1
	// RequestPaid: kimliğin denemelerinden biri düğümün ana zincirinde.
	RequestPaid
	// RequestUnpaid: kimliğin bütün denemeleri "süresi doldu" ya da "çakıştı" diye kapatılmış ve
	// hiçbiri zincirde değil.
	RequestUnpaid
	// RequestPaidElsewhere: kimliğin hiçbir denemesi zincirde değil, ama bir denemesinin nonce'unu
	// aynı alıcıya aynı tutarı ödeyen başka bir işlem harcamış (büyük olasılıkla aynı ödeme kimlik
	// verilmeden ya da cüzdanın başka bir kopyasından yapılmış). "Ödeme yapılmadı" denemez ve yeni
	// bir deneme ancak açık istekle imzalanır.
	RequestPaidElsewhere
)

// RequestReport ResolveRequest'in bulduğu durumdur.
type RequestReport struct {
	State         RequestState
	Attempts      []Record // kimliğin denemeleri (etkin kayıtlar), eskiden yeniye
	Paid          Record   // RequestPaid: zincirdeki deneme; RequestPaidElsewhere: nonce'u harcayan işlem
	Height        int64    // RequestPaid: işlemin bloğunun yüksekliği
	Confirmations int64    // RequestPaid: onay sayısı
}

// ResolveRequest id istek kimliğiyle kapatılmış denemelerin sonucunu düğüme sorar. Açık kayda
// bakmaz (onu çağıran bilir). Denemelerden biri zincirdeyse ödeme yapılmıştır, kayıtta "süresi
// doldu" ya da "çakıştı" yazsa bile (sonradan onaylanmış). Hiçbiri zincirde değilse ve biri
// geçmişte "onaylandı" yazıyorsa sonuç belirsizdir (ErrRequestUnsure): düğüm zincirin gerisinde
// olabilir ya da işlem zincirden düşmüştür; cüzdan "ödenmedi" deyip aynı isteği yeniden imzalamaz.
func ResolveRequest(c *Client, hist *History, id string) (*RequestReport, error) {
	rep := &RequestReport{State: RequestNone, Attempts: hist.Request(id)}
	if len(rep.Attempts) == 0 {
		return rep, nil
	}
	var believed *Record
	for i := len(rep.Attempts) - 1; i >= 0; i-- {
		r := &rep.Attempts[i]
		st, err := chainStatus(c, r.TxID, r.ExpiryHeight)
		if err != nil {
			return nil, err
		}
		if st.Found {
			rep.State, rep.Paid, rep.Height, rep.Confirmations = RequestPaid, *r, st.Height, st.Confirmations
			return rep, nil
		}
		if r.Outcome == OutcomeConfirmed && believed == nil {
			believed = r
		}
	}
	if believed != nil {
		return nil, fmt.Errorf("%w: istek kimliği %s ile gönderilen işlem %s geçmişte %d yüksekliğinde onaylandı yazıyor, düğüm ise onu "+
			"zincirde göstermiyor (düğüm zincirin gerisinde olabilir ya da işlem zincirden düşmüştür)", ErrRequestUnsure, id,
			believed.TxID, believed.Height)
	}
	// Hiçbir deneme zincirde değil. Bir denemenin nonce'unu aynı alıcıya aynı tutarı ödeyen başka bir
	// işlem harcadıysa ödeme o işlemle yapılmış olabilir: çakışan denemede nonce'u harcayan işlem
	// (ConflictWith), süresi dolan denemede o nonce'u sonradan harcayan kimliksiz işlem (aynı ödeme
	// kimlik verilmeden ya da cüzdanın başka bir kopyasından gönderilmiş). Kimlik taşıyan başka bir
	// istek ayrı bir ödemedir.
	at := hist.byNonce()
	for i := len(rep.Attempts) - 1; i >= 0; i-- {
		r := &rep.Attempts[i]
		for _, o := range at[r.Nonce] {
			if o.TxID == r.TxID || o.Outcome != OutcomeConfirmed || o.Receiver != r.Receiver || o.Amount != r.Amount {
				continue
			}
			if o.RequestID == "" || (r.Outcome == OutcomeConflicted && o.TxID == r.ConflictWith) {
				rep.State, rep.Paid = RequestPaidElsewhere, *o
				return rep, nil
			}
		}
	}
	rep.State = RequestUnpaid
	return rep, nil
}

// Duplicate aynı alıcıya aynı tutarda daha önce yapılmış ödemedir (FindDuplicate).
type Duplicate struct {
	Record Record
	// Late: kayıt geçmişte "süresi doldu" ya da "çakıştı" yazıyor, ama düğüm işlemi zincirde
	// gösteriyor (sonradan onaylanmış).
	Late   bool
	Height int64 // Late: işlemin bloğunun yüksekliği
	// Unreviewed: o alıcıya o tutarda yapılmış, istek kimliği taşımayan ve gözden geçirildi diye
	// işaretlenmemiş ödemeler, yeniden eskiye (History.Unidentified). Biri varken o alıcıya o tutardaki
	// kimlikli istek sorulmadan imzalanmaz: o ödeme, isteğin kimlik verilmeden yapılmış ödemesi olabilir.
	Unreviewed []Record
}

// FindDuplicate aynı alıcıya aynı tutarda yapılmış en yeni ödemeyi arar: geçmişte "onaylandı" yazan
// (içe aktarılanlar dahil) ya da geçmişte "süresi doldu" / "çakıştı" yazdığı hâlde düğümün zincirde
// gösterdiği en yeni kayıt. Yoksa (nil, nil) döner. "En yeni", bu dosyanın en son öğrendiğidir
// (History.like): sonradan içe aktarılan ya da sonradan onaylandığı öğrenilen bir ödeme, ondan önce
// imzalanmış her ödemeden yenidir.
// İkinci tür kayıtlar düğüme sorulur (en yeni lateChecks kayıt): "yapılmadı" diye kapatılmış bir
// ödeme sonradan zincire girdiyse aynısını uyarısız yeniden imzalamak iki ödeme olurdu. "Onaylandı"
// yazan kayıtlar sorulmaz: bayatlamış bir "onaylandı" yalnızca gereksiz bir onay sorusuna yol açar.
//
// En yeni ödemenin ötesi: bulunan ödemeyle birlikte, o alıcıya o tutardaki gözden geçirilmemiş
// kimliksiz ödemelerin hepsi döner (Duplicate.Unreviewed). Onlar yalnızca geçmişten okunur ve her
// biri geçmişte "onaylandı" yazar: biri varsa bu işlev nil dönmez.
func FindDuplicate(c *Client, hist *History, receiver string, amount int64) (*Duplicate, error) {
	unreviewed, _ := hist.Unidentified(receiver, amount)
	asked := 0
	for _, r := range hist.like(receiver, amount) {
		if r.Outcome == OutcomeConfirmed {
			return &Duplicate{Record: *r, Unreviewed: unreviewed}, nil
		}
		if asked == lateChecks {
			continue
		}
		asked++
		st, err := chainStatus(c, r.TxID, r.ExpiryHeight)
		if err != nil {
			return nil, err
		}
		if st.Found {
			return &Duplicate{Record: *r, Late: true, Height: st.Height, Unreviewed: unreviewed}, nil
		}
	}
	return nil, nil
}
