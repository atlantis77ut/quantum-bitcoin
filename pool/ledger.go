package pool

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/util"

	"quantum-bitcoin/core"
)

// Ledger payların ve bulunan blokların kalıcı kaydıdır (LevelDB; düğümün veri dizininden ayrıdır):
//
//	meta                               → şema ve genesis özeti
//	s_<16 hex yükseklik>_<adres>       → o yükseklik için kazılan paylar (sayı, toplam iş)
//	b_<16 hex yükseklik>_<blok özeti>  → düğümün zincire eklediği blok
//
// Paylar tek tek değil yükseklik ve adres başına toplanır: ödeme yöntemi (PROP, PPLNS ...) seçilmemiştir,
// yükseklik çözünürlüğü ikisine de yeter. Pay kaydı süreç çökse de kalır; makine çökerse son birkaç
// saniyesi kaybolabilir. Blok kaydı diske eşzamanlı yazılır.
type Ledger struct {
	mu sync.Mutex
	db *leveldb.DB
}

const ledgerSchema = "1"

var (
	ErrLedgerNetwork = errors.New("pay kaydı başka bir ağa ya da sürüme ait")
	errLedgerRange   = errors.New("geçersiz yükseklik aralığı")

	ledgerMeta = []byte("meta")
	syncWrite  = &opt.WriteOptions{Sync: true}
)

// maxReportHeights bir raporun kapsayabileceği yükseklik sayısıdır (~70 gün).
const maxReportHeights = 100_000

type shareEntry struct {
	Shares int64    `json:"shares"`
	Work   *big.Int `json:"work"`
}

// BlockEntry havuzun bulduğu ve düğümün zincire eklediği bloktur. Sonradan zincirden düşmüş olabilir:
// kayıt o anki durumdur.
type BlockEntry struct {
	Height  int64  `json:"height"`
	Hash    string `json:"hash"`
	Time    int64  `json:"time"` // bulunma anı (Unix saniyesi, havuzun saati)
	Address string `json:"address"`
	Worker  string `json:"worker,omitempty"`
	Reward  int64  `json:"reward"` // ödül + ücretler, taban birim
}

// AddressShares bir adresin rapor aralığındaki toplamıdır.
type AddressShares struct {
	Address string  `json:"address"`
	Shares  int64   `json:"shares"`
	Work    string  `json:"work"`    // ondalık; JSON sayısı 2^53'ü aşabilir
	Percent float64 `json:"percent"` // aralıktaki toplam işin yüzdesi
}

// Report [From, To] yüksekliklerinin özetidir.
type Report struct {
	From      int64           `json:"from"`
	To        int64           `json:"to"`
	TotalWork string          `json:"total_work"`
	Shares    []AddressShares `json:"shares"` // işe göre azalan
	Blocks    []BlockEntry    `json:"blocks"` // yüksekliğe göre artan
}

// OpenLedger dizindeki kaydı p ağı için açar; yoksa kurar.
func OpenLedger(path string, p *core.Params) (*Ledger, error) {
	db, err := leveldb.OpenFile(path, nil)
	if err != nil {
		return nil, fmt.Errorf("pay kaydı açılamadı: %w", err)
	}
	want := ledgerSchema + " " + p.GenesisHash
	got, err := db.Get(ledgerMeta, nil)
	switch {
	case errors.Is(err, leveldb.ErrNotFound):
		it := db.NewIterator(nil, nil)
		empty := !it.Next()
		it.Release()
		if err = it.Error(); err == nil {
			if !empty {
				err = ErrLedgerNetwork
			} else {
				err = db.Put(ledgerMeta, []byte(want), syncWrite)
			}
		}
	case err == nil && string(got) != want:
		err = ErrLedgerNetwork
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Ledger{db: db}, nil
}

// Close kaydı diske yazıp kapatır.
func (l *Ledger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.db.Close()
}

func shareKey(height int64, addr string) []byte {
	return fmt.Appendf(nil, "s_%016x_%s", height, addr)
}

// AddShare adresin height yüksekliğindeki toplamına work değerinde bir pay ekler.
func (l *Ledger) AddShare(height int64, addr string, work *big.Int) error {
	if height < 0 || work.Sign() <= 0 {
		return errLedgerRange
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	key := shareKey(height, addr)
	e := shareEntry{Work: new(big.Int)}
	raw, err := l.db.Get(key, nil)
	if err == nil {
		err = decodeShare(raw, &e)
	} else if errors.Is(err, leveldb.ErrNotFound) {
		err = nil
	}
	if err != nil {
		return err
	}
	e.Shares++
	e.Work.Add(e.Work, work)
	if raw, err = json.Marshal(e); err != nil {
		return err
	}
	return l.db.Put(key, raw, nil)
}

func decodeShare(raw []byte, e *shareEntry) error {
	if err := json.Unmarshal(raw, e); err != nil {
		return fmt.Errorf("pay kaydı bozuk: %w", err)
	}
	if e.Work == nil || e.Work.Sign() <= 0 || e.Shares <= 0 {
		return errors.New("pay kaydı bozuk")
	}
	return nil
}

// AddBlock bulunan bloğu kaydeder.
func (l *Ledger) AddBlock(b BlockEntry) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.db.Put(fmt.Appendf(nil, "b_%016x_%s", b.Height, b.Hash), raw, syncWrite)
}

// Report [from, to] yüksekliklerini toplar. Okuma tek bir anlık görüntüdendir, pay kabulünü bekletmez.
func (l *Ledger) Report(from, to int64) (*Report, error) {
	if from < 0 || to < from || to-from >= maxReportHeights {
		return nil, fmt.Errorf("%w: from <= to olmalı ve aralık en çok %d yükseklik", errLedgerRange, maxReportHeights)
	}
	snap, err := l.db.GetSnapshot()
	if err != nil {
		return nil, err
	}
	defer snap.Release()
	scan := func(prefix string, visit func(suffix string, raw []byte) error) error {
		// Sınır to+1'in önekidir; to < 2^63 - 1 olduğundan (aralık denetimi) sayı taşmaz.
		it := snap.NewIterator(&util.Range{Start: fmt.Appendf(nil, "%s_%016x_", prefix, from),
			Limit: fmt.Appendf(nil, "%s_%016x_", prefix, uint64(to)+1)}, nil)
		defer it.Release()
		for it.Next() {
			if err := visit(strings.TrimPrefix(string(it.Key()), prefix+"_"), it.Value()); err != nil {
				return err
			}
		}
		return it.Error()
	}

	totals := map[string]*shareEntry{}
	sum := new(big.Int)
	err = scan("s", func(suffix string, raw []byte) error {
		_, addr, ok := strings.Cut(suffix, "_")
		var e shareEntry
		if err := decodeShare(raw, &e); err != nil || !ok {
			return errors.Join(errors.New("pay kaydı bozuk"), err)
		}
		t := totals[addr]
		if t == nil {
			t = &shareEntry{Work: new(big.Int)}
			totals[addr] = t
		}
		t.Shares += e.Shares
		t.Work.Add(t.Work, e.Work)
		sum.Add(sum, e.Work)
		return nil
	})
	if err != nil {
		return nil, err
	}
	r := &Report{From: from, To: to, TotalWork: sum.String(), Shares: []AddressShares{}, Blocks: []BlockEntry{}}
	addrs := make([]string, 0, len(totals))
	for a := range totals {
		addrs = append(addrs, a)
	}
	sort.Slice(addrs, func(i, j int) bool {
		if c := totals[addrs[i]].Work.Cmp(totals[addrs[j]].Work); c != 0 {
			return c > 0
		}
		return addrs[i] < addrs[j]
	})
	for _, a := range addrs {
		t := totals[a]
		pct, _ := new(big.Rat).SetFrac(new(big.Int).Mul(t.Work, big.NewInt(100)), sum).Float64()
		r.Shares = append(r.Shares, AddressShares{Address: a, Shares: t.Shares, Work: t.Work.String(), Percent: pct})
	}
	err = scan("b", func(_ string, raw []byte) error {
		var b BlockEntry
		if err := json.Unmarshal(raw, &b); err != nil {
			return fmt.Errorf("blok kaydı bozuk: %w", err)
		}
		r.Blocks = append(r.Blocks, b)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return r, nil
}

// parseHeightParam sorgu parametresini yüksekliğe çevirir; boşsa def.
func parseHeightParam(s string, def int64) (int64, error) {
	if s == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, errLedgerRange
	}
	return n, nil
}

func unixNow() int64 { return time.Now().Unix() }
