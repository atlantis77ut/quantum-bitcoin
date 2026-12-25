package wallet

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"quantum-bitcoin/core"
)

// Uzlaştırma (pending -reconcile) cüzdanın geçmişi ile düğümün zinciri arasındaki farkı,
// kullanıcının onayıyla giderir. Cüzdan yalnızca kendi sayacıyla imzalar (Prepare); sayaç düğümün
// bildirdiği sıradaki nonce'u tutmuyorsa imzalamaz ve fark kendiliğinden kapatılmaz: düğümün
// sözüne bakıp sayacı değiştirmek, zincirin gerisinde kalmış bir düğümün eski nonce'unu ya da
// cüzdanın başka bir kopyasının bu dosyanın bilmediği ödemelerini sessizce kabul etmek olurdu.
//
// Uzlaştırma körlemesine kabul değildir. Düğümden, bu adresten zincire girmiş işlemler okunur
// (adres geçmişi, ardından bilinmeyen her işlemin kendisi); her işlemin imzası, göndereni ve
// nonce'u doğrulanır: düğüm, hesabın anahtarıyla imzalanmamış bir işlemi içe aktartamaz. İşlemin
// zincirde olduğu yine düğümün sözüdür. Sonuç bir plandır (ReconcilePlan); kullanıcıya gösterilir
// ve ancak onayıyla uygulanır (ApplyReconcile):
//
//   - Bu dosyanın bilmediği, zincirdeki işlemler geçmişe "onaylandı, içe aktarıldı" diye eklenir
//     (cüzdanın başka bir kopyasının ödemeleri). Yinelenen ödeme denetimi onları da görür.
//   - Geçmişte "süresi doldu" ya da "çakıştı" yazan bir işlem zincirdeyse sonucu "onaylandı" olur.
//   - Geçmişte "onaylandı" yazan bir işlemin nonce'unu zincirde başka bir işlem tutuyorsa kayıt,
//     ancak işlem artık zincire giremeyecekken (uç, son kullanma yüksekliğini ExpiryDepth'ten fazla
//     geçmişken) "çakıştı" olur. O zamana kadar "onaylandı" kalır: sığ bir çatal geri dönerse işlem
//     yeniden zincire girer; "yapılmadı" denip aynı ödeme yeniden imzalanmış olsaydı iki ödeme
//     olurdu.
//   - Nonce'u başka bir işlemce harcanmış açık kayıt (ErrNonceMoved) "çakıştı" sonucuyla kapatılır.
//   - Düğüm sayacın gerisindeyse (cüzdanın onaylandığını bildiği işlemler düğümün zincirinde yok)
//     sayaç ancak düğümün zincirinin sonundan ötedeki bütün kayıtlar artık zincire giremeyecekken
//     geri alınır ve o kayıtlar "süresi doldu" olur. Biri bile hâlâ geçerliyse düğüm zincirin
//     gerisinde olabilir: hiçbiri değiştirilmez.
//
// Taranan aralık kesinleşme sınırından (History.Settled; varsa nonce'u harcanmış açık kaydın ve
// istenen istek kimliğinin kayıtlarının nonce'undan) düğümün sıradaki nonce'una kadardır:
// kesinleşmemiş her nonce'un zincirdeki işlemi kayıtlarla karşılaştırılır. Sayaç düğümün nonce'unu
// tutsa da tarama yapılır: sığ bir reorg, kapatılmış bir işlemin yerine başka bir işlem koymuş
// olabilir (sayı tutar, içerik tutmaz). Zincirden düşmüş ya da yeri değişmiş bir kayıt görülürse
// tarama, o kaydın bloğunun ExpiryDepth blok altına kadar olan daha eski nonce'lara da iner: o kaydı
// düşüren sığ bir reorg onları da değiştirmiş olabilir. Kesinleşmiş kayıtlar yeniden doğrulanmaz.
// Okunan zincirde ExpiryDepth'ten fazla onay taşıyan işlemlerin nonce'ları kesinleşir
// (ReconcilePlan.Settled).
const (
	// reconcileBatch bir uzlaştırmada düğümden okunup içe aktarılan en çok işlem sayısıdır; fazlası
	// için komut yeniden verilir (sayaç okunan yere kadar ilerler).
	reconcileBatch = 500
	// reconcileAttempts tarama sırasında zincir değişirse taramanın en çok kaç kez yapılacağıdır.
	reconcileAttempts = 3
	// maxHistoryPages bir taramada okunan en çok adres geçmişi sayfasıdır.
	maxHistoryPages = 20000
)

var (
	// ErrReconcileOpen cüzdanın, nonce'u harcanmamış bir açık kaydı varken döner: uzlaştırma o
	// kayıt kapatılmadan yapılmaz.
	ErrReconcileOpen = errors.New("cüzdanın kapatılmamış bir işlem kaydı var")
	// ErrChainMoved tarama boyunca düğümün zinciri ya da havuzu değişmeyi sürdürdüğünde döner.
	ErrChainMoved = errors.New("düğümün zinciri ya da havuzu tarama sırasında değişti")
)

// RecordChange geçmişteki bir kaydın uzlaştırmayla değişecek sonucudur.
type RecordChange struct {
	Old Record
	New Record
}

// Displaced zincirde nonce'unu başka bir işlemin tuttuğu, ama süresi dolmadığı için sonucu
// değiştirilmeyen "onaylandı" kaydıdır.
type Displaced struct {
	Record Record
	By     string // nonce'u zincirde tutan işlem
}

// ReconcilePlan uzlaştırmanın yapacaklarıdır (Reconcile hesaplar, ApplyReconcile uygular).
type ReconcilePlan struct {
	TipHeight  int64  // düğümün ucu
	NodeNonce  uint64 // düğümün bildirdiği sıradaki nonce (havuz boşken)
	Counter    uint64 // cüzdanın şimdiki sayacı
	NewCounter uint64 // plan uygulanınca sayaç
	Settled    uint64 // plan uygulanınca kesinleşme sınırı (onay gerektirmez; Empty onu saymaz)

	Imports []Record       // içe aktarılacak işlemler (nonce sırasıyla)
	Changes []RecordChange // sonucu değişecek kayıtlar
	// Close: "çakıştı" sonucuyla kapatılacak açık kayıt (nonce'unu CloseWith harcamış); yoksa nil.
	Close     *Pending
	CloseWith string

	// Waiting: nonce'unu zincirde başka bir işlem tutan, süresi dolmamış "onaylandı" kayıtları;
	// değiştirilmez, süre dolduktan sonra yeniden uzlaştırılır.
	Waiting []Displaced
	// Behind: düğümün zincirinin sonundan ötede (nonce >= NodeNonce) duran, hâlâ zincire girebilecek
	// kayıtlar: "onaylandı" yazanlar ve, düğüm sayacın gerisindeyse, sonucu ne yazarsa yazsın hepsi.
	// Varsa düğüm zincirin gerisinde olabilir: sayaç geri alınmaz ve cüzdan imzalamaz.
	Behind []Record
	// Gap: düğüm sayacın gerisinde, ama geçmiş aradaki nonce'ların hepsini açıklamıyor (elle
	// değiştirilmiş geçmiş); sayaç geri alınmaz.
	Gap bool
	// Remaining: bu çalıştırmada okunmadığı için içe aktarılmayan işlem sayısı (sınır ya da düğüm
	// hatası, Stopped); komut yeniden verilir.
	Remaining int
	Stopped   error

	pending string // plan hesaplanırken açık kaydın işlem kimliği (yoksa boş)
}

// Empty planın geçmişte ve kayıtta, kullanıcının onayını gerektiren hiçbir şeyi değiştirmediğini
// söyler. Kesinleşme sınırı sayılmaz: yalnızca düğümden gözlenenin kaydıdır, plan boşken de
// yazılabilir (ApplyReconcile).
func (pl *ReconcilePlan) Empty() bool {
	return len(pl.Imports) == 0 && len(pl.Changes) == 0 && pl.Close == nil && pl.NewCounter == pl.Counter
}

// Agrees plan uygulandıktan sonra cüzdanın düğümle aynı yerde olduğunu (sayaç düğümün sıradaki
// nonce'una eşit, okunmamış işlem ve düğümün zincirinin ötesinde geçerli kayıt yok) söyler.
func (pl *ReconcilePlan) Agrees() bool {
	return pl.NewCounter == pl.NodeNonce && len(pl.Behind) == 0 && !pl.Gap && pl.Remaining == 0
}

// PendingTxID plan hesaplanırken cüzdanın açık kaydındaki işlemin kimliğidir (kayıt yoksa boş):
// çağıran, planı uygulamadan önce kaydın değişmediğini bununla denetler.
func (pl *ReconcilePlan) PendingTxID() string { return pl.pending }

// chainOut zincirde bu hesaptan giden bir işlemdir (uzlaştırmanın düğümden okuduğu).
type chainOut struct {
	Nonce  uint64 // adres geçmişindeki sırasından çıkan nonce
	TxID   string
	Block  string
	Height int64
	Tx     *core.Transaction // düğümden okunup doğrulanan işlem; geçmişin bildiği ya da okunmamış işlemde nil
}

// chainView uzlaştırmanın düğümden okuduğu durumdur.
type chainView struct {
	Tip     int64      // düğümün ucu (tarama boyunca görülen en küçük)
	Next    uint64     // düğümün sıradaki nonce'u; havuz boş olduğundan zincirdeki giden işlem sayısı + 1
	Outs    []chainOut // nonce'ları kesintisiz ve artan, sonuncusu Next-1
	Stopped error      // bilinmeyen işlemler okunurken alınan düğüm hatası (okuma orada kesildi)
}

// Reconcile cüzdanın geçmişini düğümün zinciriyle karşılaştırır ve uzlaştırma planını hesaplar.
// Hiçbir şeyi değiştirmez. requestID boş değilse o istek kimliğinin kayıtlarının nonce'ları da
// taranır (geçmişte "onaylandı" yazıp düğümün göstermediği eski bir isteği çözmek için).
//
// Cüzdanın açık kaydı varsa uzlaştırma yalnızca kaydın nonce'u başka bir işlemce harcanmışken
// (ErrNonceMoved) yapılır; açık ya da sonuçlanmış kayıt önce pending ile izlenip kapatılır
// (ErrReconcileOpen). Düğümün havuzunda bu adresten işlem bekliyorsa ErrPoolBusy döner: sıradaki
// nonce havuzdaki işlemleri de sayar, zincirdeki işlemler onunla sayılamaz.
func Reconcile(c *Client, hist *History, pendingPath string, h Header, p *core.Params, requestID string, now time.Time) (*ReconcilePlan, error) {
	if p == nil || p.Name != h.Network {
		return nil, ErrNetworkMismatch
	}
	moved, err := LoadPending(pendingPath, h, p)
	if err != nil {
		return nil, err
	}
	pending := ""
	if moved != nil {
		pending = moved.TxID
		rep, err := ResolvePending(c, pendingPath, hist, h, p, false)
		switch {
		case errors.Is(err, ErrNonceMoved):
		case err != nil:
			return nil, err
		case rep != nil:
			return nil, fmt.Errorf("%w (%s): uzlaştırma yalnızca kayıt yokken ya da kaydın nonce'u başka bir işlemce harcanmışken "+
				"yapılır; önce pending ile sonucunu izleyin ve pending -close ile kapatın", ErrReconcileOpen, rep.Pending.TxID)
		default:
			moved, pending = nil, ""
		}
	}
	var extra []uint64
	if requestID != "" {
		for _, r := range hist.Request(requestID) {
			extra = append(extra, r.Nonce)
		}
	}
	cache := map[string]*ChainTx{}
	for range reconcileAttempts {
		v, err := gatherChain(c, hist, moved, extra, h, p, cache)
		if errors.Is(err, errRetryScan) {
			continue
		}
		if err != nil {
			return nil, err
		}
		plan, err := planReconcile(hist, v, moved, now)
		if err != nil {
			return nil, err
		}
		plan.pending, plan.Stopped = pending, v.Stopped
		if plan.Empty() && plan.Stopped != nil {
			return nil, plan.Stopped
		}
		return plan, nil
	}
	return nil, fmt.Errorf("%w (%d denemede de); biraz sonra yeniden deneyin", ErrChainMoved, reconcileAttempts)
}

// errRetryScan taramanın baştan yapılması gerektiğini söyler (gatherChain).
var errRetryScan = errors.New("tarama yinelenmeli")

// gatherChain düğümden, bu hesaptan zincire girmiş işlemlerin uzlaştırmanın baktığı bölümünü okur.
// Zincir ya da havuz okuma sırasında değiştiyse errRetryScan döner. cache, düğümden okunup
// doğrulanan işlemleri denemeler arasında saklar (imzalı işlem uçtan bağımsızdır).
//
// Tutarlılık: önce havuzun boş olduğu ve sıradaki nonce (m) okunur; sayfalar tek bir uç özetiyle
// gelmelidir; sonda havuz ve m yeniden okunur ve en yeni giden işlemin hâlâ aynı blokta olduğu
// sorulur. O blok yerindeyse altındaki zincir de okunduğu gibidir; m değişmediyse üstüne de bu
// hesaptan işlem girmemiştir. Böylece işlemler okunurken uç ilerlese de okunan geçerli kalır.
// Sayfalar okunurken uç değişirse tarama baştan yapılır; bir blok süresine sığmayacak kadar uzun bir
// adres geçmişinde denemeler tükenebilir (ErrChainMoved).
func gatherChain(c *Client, hist *History, moved *Pending, extra []uint64, h Header, p *core.Params, cache map[string]*ChainTx) (*chainView, error) {
	bal, pol, err := nodeState(c, h.Address)
	if err != nil {
		return nil, err
	}
	if bal.PendingOutgoing != 0 {
		return nil, fmt.Errorf("%w (%s KUANTBTC): uzlaştırma zincirdeki işlemleri sayar; o işlem onaylanana ya da havuzdan düşene kadar "+
			"bekleyin", ErrPoolBusy, core.FormatAmount(bal.PendingOutgoing))
	}
	m, tip := pol.NextNonce, min(pol.TipHeight, bal.TipHeight)
	low := min(hist.Settled(), m)
	if moved != nil {
		if moved.Tx.Nonce >= m {
			return nil, errRetryScan
		}
		low = min(low, moved.Tx.Nonce)
	}
	for _, n := range extra {
		low = min(low, n)
	}
	// floor: bu yükseklikten aşağı inmeyen girişler, nonce'ları low'un altında olsa da okunur.
	// Zincirden düşmüş ya da yeri değişmiş bir "onaylandı" kaydı, bloğunun ExpiryDepth blok altına
	// kadar bir reorg'un kanıtıdır. Aynı nonce'ta iki "onaylandı" kaydı varsa (yerini başka işlem
	// almış, süresi dolmadığı için bekletilen kayıt) o nonce yeniden okunur.
	at := hist.byNonce()
	floor := int64(math.MaxInt64)
	for n, recs := range at {
		confirmed := 0
		for _, r := range recs {
			if r.Outcome != OutcomeConfirmed {
				continue
			}
			confirmed++
			if n >= m {
				floor = min(floor, r.Height-ExpiryDepth)
			}
		}
		if confirmed > 1 {
			low = min(low, n)
		}
	}
	// stable okuma sırasında havuzun boş, sıradaki nonce'un m kaldığını söyler. Adres geçmişi m ile
	// tutmadığında değişmişlerse tarama yinelenir; değişmemişlerse düğümün yanıtı tutarsızdır.
	mismatch := func(format string, a ...any) error {
		bal, pol, err := nodeState(c, h.Address)
		if err != nil {
			return err
		}
		if bal.PendingOutgoing != 0 || pol.NextNonce != m {
			return errRetryScan
		}
		return fmt.Errorf("%w: %s", ErrNodeResponse, fmt.Sprintf(format, a...))
	}

	var outs []chainOut // yeniden eskiye
	if low < m || floor != math.MaxInt64 {
		before, tipHash := "", ""
	pages:
		for page := 0; ; page++ {
			if page == maxHistoryPages {
				return nil, fmt.Errorf("adres geçmişi %d sayfadan uzun; uzlaştırma bu kadar uzun bir geçmişi tarayamaz", maxHistoryPages)
			}
			pg, err := c.History(h.Address, before)
			if err != nil {
				return nil, err
			}
			if tipHash != "" && pg.TipHash != tipHash {
				return nil, errRetryScan
			}
			tipHash, tip = pg.TipHash, min(tip, pg.TipHeight)
			for i := range pg.Txs {
				e := &pg.Txs[i]
				if e.Direction != "out" {
					continue
				}
				if uint64(len(outs)) >= m-1 {
					return nil, mismatch("adres geçmişinde, düğümün bildirdiği sıradaki nonce'un (%d) gösterdiğinden çok giden işlem var", m)
				}
				n := m - 1 - uint64(len(outs))
				if n < low && e.Height < floor {
					break pages
				}
				outs = append(outs, chainOut{Nonce: n, TxID: e.TxID, Block: e.BlockHash, Height: e.Height})
				for _, r := range at[n] {
					if r.Outcome == OutcomeConfirmed && (r.TxID != e.TxID || r.Height != e.Height) {
						floor = min(floor, min(r.Height, e.Height)-ExpiryDepth)
					}
				}
				// Aranan en küçük nonce okundu ve daha eskiye inmeyi gerektiren bir kayıt görülmedi: ondan
				// önceki giden işlemi görmek için sayfa okunmaz (araya çok sayıda gelen işlem girmiş olabilir).
				if n == 1 || (n <= low && e.Height < floor) {
					break pages
				}
			}
			if pg.Next == "" {
				if got := uint64(len(outs)); got != m-1 {
					return nil, mismatch("düğüm sıradaki nonce'u %d bildiriyor ama adres geçmişinde %d giden işlem var", m, got)
				}
				break
			}
			before = pg.Next
		}
	}
	slices.Reverse(outs)

	v := &chainView{Next: m, Outs: outs}
	fetched := 0
	for i := range outs {
		o := &outs[i]
		if hist.effective(o.TxID) != nil || (moved != nil && o.TxID == moved.TxID) {
			continue
		}
		if fetched == reconcileBatch {
			break
		}
		ct := cache[o.TxID]
		if ct == nil {
			if ct, err = c.Transaction(p, o.TxID); err != nil {
				v.Stopped = err
				break
			}
			if ct == nil {
				return nil, errRetryScan
			}
			cache[o.TxID] = ct
		}
		if ct.BlockHash != o.Block || ct.Height != o.Height {
			delete(cache, o.TxID)
			return nil, errRetryScan
		}
		o.Tx = &ct.Tx
		fetched++
	}

	bal, pol, err = nodeState(c, h.Address)
	if err != nil {
		return nil, err
	}
	if bal.PendingOutgoing != 0 || pol.NextNonce != m {
		return nil, errRetryScan
	}
	if len(outs) > 0 {
		newest := &outs[len(outs)-1]
		st, err := c.TxStatus(newest.TxID)
		if err != nil {
			return nil, err
		}
		if !st.Found || st.BlockHash != newest.Block {
			return nil, errRetryScan
		}
	}
	v.Tip = min(tip, pol.TipHeight, bal.TipHeight)
	return v, nil
}

// planReconcile geçmişi düğümden okunan durumla karşılaştırıp planı hesaplar; ağa çıkmaz ve
// hiçbir şeyi değiştirmez (kurallar dosyanın başında). moved, nonce'u başka bir işlemce harcanmış
// açık kayıttır (yoksa nil).
func planReconcile(hist *History, v *chainView, moved *Pending, now time.Time) (*ReconcilePlan, error) {
	cnt := hist.NextNonce()
	plan := &ReconcilePlan{TipHeight: v.Tip, NodeNonce: v.Next, Counter: cnt, NewCounter: cnt}
	// gone: işlem artık bu zincire giremez (ResolvePending'in süre dolumu ölçüsü).
	gone := func(expiry int64) bool { return v.Tip-ExpiryDepth > expiry }
	if moved != nil && !gone(moved.Tx.ExpiryHeight) {
		return nil, fmt.Errorf("%w: açık kaydın süresi düğümün şimdiki ucuna göre dolmamış", ErrChainMoved)
	}
	at := hist.byNonce()
	done := v.Next // işlenen aralığın sonu (hariç); Outs boşsa aralık da boştur
	if len(v.Outs) > 0 {
		done = v.Outs[0].Nonce
	}
	for i := range v.Outs {
		o := &v.Outs[i]
		rec := hist.effective(o.TxID)
		if rec == nil && o.Tx == nil && (moved == nil || o.TxID != moved.TxID) {
			break // okunmamış işlem: sınır ya da düğüm hatası; kalanlar sonraki çalıştırmaya
		}
		switch {
		case moved != nil && o.TxID == moved.TxID:
			return nil, fmt.Errorf("%w: düğüm %s işlemini zincirde göstermiyor ama adres geçmişinde sayıyor", ErrNodeResponse, o.TxID)
		case rec == nil:
			if o.Tx.Sender != hist.h.AccountID || o.Tx.Nonce != o.Nonce || o.Tx.ID() != o.TxID {
				return nil, fmt.Errorf("%w: adres geçmişindeki %s işlemi bu hesabın %d nonce'lu işlemi değil", ErrNodeResponse, o.TxID, o.Nonce)
			}
			if o.Height > o.Tx.ExpiryHeight {
				return nil, lateBlock(o, o.Tx.ExpiryHeight)
			}
			plan.Imports = append(plan.Imports, Record{TxID: o.TxID, Receiver: o.Tx.Receiver, Amount: o.Tx.Amount, Fee: o.Tx.Fee,
				Nonce: o.Nonce, ExpiryHeight: o.Tx.ExpiryHeight, Outcome: OutcomeConfirmed, Height: o.Height, TipHeight: v.Tip,
				Closed: stamp(now), Source: SourceImport})
		case rec.Nonce != o.Nonce:
			return nil, fmt.Errorf("%w: %s işlemi geçmişte nonce %d ile kayıtlı, düğümün adres geçmişinde %d. sırada", ErrNodeResponse,
				o.TxID, rec.Nonce, o.Nonce)
		case o.Height > rec.ExpiryHeight:
			return nil, lateBlock(o, rec.ExpiryHeight)
		case rec.Outcome != OutcomeConfirmed || rec.Height != o.Height:
			plan.Changes = append(plan.Changes, RecordChange{Old: *rec, New: rec.revised(OutcomeConfirmed, o.Height, "", v.Tip, now)})
		}
		for _, r := range at[o.Nonce] {
			if r.TxID == o.TxID || r.Outcome != OutcomeConfirmed || (moved != nil && r.TxID == moved.TxID) {
				continue
			}
			if gone(r.ExpiryHeight) {
				plan.Changes = append(plan.Changes, RecordChange{Old: *r, New: r.revised(OutcomeConflicted, 0, o.TxID, v.Tip, now)})
			} else {
				plan.Waiting = append(plan.Waiting, Displaced{Record: *r, By: o.TxID})
			}
		}
		if moved != nil && o.Nonce == moved.Tx.Nonce {
			plan.Close, plan.CloseWith = moved, o.TxID
		}
		done = o.Nonce + 1
	}
	if done < v.Next {
		for i := range v.Outs {
			if o := &v.Outs[i]; o.Nonce >= done && hist.effective(o.TxID) == nil {
				plan.Remaining++
			}
		}
		plan.NewCounter = max(cnt, done)
		return plan.settled(hist, v, done), nil
	}

	// Düğümün zincirinin sonundan ötesi: nonce'u düğümün sıradaki nonce'undan küçük olmayan kayıtlar.
	// Hâlâ zincire girebilecek "onaylandı" kaydı düğümün geride olabileceğini gösterir. Sayaç geri
	// alınacaksa (düğüm sayacın gerisinde) sonucu ne yazarsa yazsın hâlâ geçerli her kayıt buna
	// engeldir: sayaç geri alınıp o nonce'lar yeniden imzalanırsa "yapılmadı" yazan işlem de araya
	// girip onaylanabilir.
	var lost []*Record // "onaylandı" yazan, artık zincire giremeyecek kayıtlar
	for i := range hist.f.Records {
		r := &hist.f.Records[i]
		if hist.eff[r.TxID] != i || r.Nonce < v.Next {
			continue
		}
		switch {
		case !gone(r.ExpiryHeight):
			if r.Outcome == OutcomeConfirmed || v.Next < cnt {
				plan.Behind = append(plan.Behind, *r)
			}
		case r.Outcome == OutcomeConfirmed:
			lost = append(lost, r)
		}
	}
	switch {
	case len(plan.Behind) > 0:
		// Ötedeki kayıtlara dokunulmaz, sayaç geri alınmaz. Sayaç düğümün gerisindeyse okunan işlemler
		// kadar ilerler; ötedeki "onaylandı" kaydı cüzdanı imzadan alıkoyar (History.SigningNonce).
		plan.NewCounter = max(cnt, v.Next)
		return plan.settled(hist, v, done), nil
	case v.Next < cnt && !covered(at, v.Next, cnt):
		plan.Gap = true
		return plan.settled(hist, v, done), nil
	}
	for _, r := range lost {
		plan.Changes = append(plan.Changes, RecordChange{Old: *r, New: r.revised(OutcomeExpired, 0, "", v.Tip, now)})
	}
	plan.NewCounter = v.Next
	return plan.settled(hist, v, done), nil
}

// settled plan uygulandıktan sonraki kesinleşme sınırını hesaplayıp planı döndürür. Sınır, planın
// dokunduğu en küçük nonce'a iner (sonucu değişen nonce kesinleşmiş sayılmaz) ve oradan, okunan
// zincirde işlemi ExpiryDepth'ten fazla onay taşıyan nonce'lar boyunca ilerler. İşlenmiş aralığın
// (done) ve yeni sayacın ötesine geçmez; o aralıktaki her nonce'un zincirdeki işlemi plan
// uygulanınca geçmişte "onaylandı" yazar.
func (pl *ReconcilePlan) settled(hist *History, v *chainView, done uint64) *ReconcilePlan {
	n := hist.Settled()
	for i := range pl.Imports {
		n = min(n, pl.Imports[i].Nonce)
	}
	for i := range pl.Changes {
		n = min(n, pl.Changes[i].Old.Nonce)
	}
	if pl.Close != nil {
		n = min(n, pl.Close.Tx.Nonce)
	}
	if len(v.Outs) > 0 && n >= v.Outs[0].Nonce {
		for _, o := range v.Outs[min(n-v.Outs[0].Nonce, uint64(len(v.Outs))):] {
			if o.Nonce >= done || v.Tip-o.Height < ExpiryDepth {
				break
			}
			n = o.Nonce + 1
		}
	}
	pl.Settled = min(n, pl.NewCounter)
	return pl
}

// lateBlock düğüm bir işlemi son kullanma yüksekliğinden (expiry) sonraki bir blokta gösterdiğinde
// dönen hatadır: uzlaşma kuralı buna izin vermez, öyle bir yükseklik geçmişe yazılmaz.
func lateBlock(o *chainOut, expiry int64) error {
	return fmt.Errorf("%w: adres geçmişi %s işlemini %d yüksekliğindeki blokta gösteriyor, işlem ise %d yüksekliğine kadar geçerli",
		ErrNodeResponse, o.TxID, o.Height, expiry)
}

// covered from'dan to'ya (hariç) her nonce'un geçmişte en az bir etkin kaydı olduğunu söyler.
func covered(at map[uint64][]*Record, from, to uint64) bool {
	if to-from > uint64(len(at)) {
		return false
	}
	for n := from; n < to; n++ {
		if len(at[n]) == 0 {
			return false
		}
	}
	return true
}

// ApplyReconcile planı uygular: önce geçmiş tek yazımla güncellenir (değişen sonuçlar, içe
// aktarılanlar, kapatılan açık kaydın sonucu ve sayaç), ancak ondan sonra kapatılan açık kayıt silinir.
// İki adım arasında kesilirse uzlaştırma yeniden verilir: geçmiş aynı sonucu ikinci kez yazmaz,
// kayıt silinir. Geçmiş, plan hesaplandıktan sonra değiştiyse hiçbir şey yazılmaz
// (ErrHistoryChanged). Sayaç ve kesinleşme sınırı kapanış kuralıyla değil, plandaki değerle yazılır.
func ApplyReconcile(hist *History, pendingPath string, h Header, p *core.Params, plan *ReconcilePlan, now time.Time) error {
	if hist.NextNonce() != plan.Counter {
		return ErrHistoryChanged
	}
	err := hist.update(func(w *History) bool {
		changed := false
		// Değişen sonuçlar içe aktarılanlardan önce yazılır: aynı uzlaştırmada öğrenilenlerden en yenisi
		// içe aktarılan (kimliksiz) ödeme sayılır; yineleme denetiminin "son ödeme" diye gösterdiği odur
		// (History.like). Kimlikli isteğin durdurulması bu sıraya bağlı değildir: gözden geçirilmemiş
		// kimliksiz ödeme, ardından kimlikli bir ödeme öğrenilmiş olsa da durdurur (History.Unidentified).
		for _, ch := range plan.Changes {
			w.add(ch.New)
			changed = true
		}
		for _, r := range plan.Imports {
			w.add(r)
			changed = true
		}
		if plan.Close != nil && w.note(plan.Close, OutcomeConflicted, 0, plan.CloseWith, plan.TipHeight, SourceReconcile, now) {
			changed = true
		}
		if w.f.NextNonce != plan.NewCounter {
			w.f.NextNonce, changed = plan.NewCounter, true
		}
		if w.f.SettledNonce != plan.Settled {
			w.f.SettledNonce, changed = plan.Settled, true
		}
		return changed
	})
	if err != nil {
		return err
	}
	if plan.Close != nil {
		return RemovePending(pendingPath, h, p, plan.Close.TxID)
	}
	return nil
}
