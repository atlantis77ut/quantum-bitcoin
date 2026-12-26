package pool

import (
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"sort"
	"time"
)

// Durum ve rapor sayfaları (JSON, salt okunur). Yalnızca yerel adreste dinler (cmd/qbtc-pool); Host
// başlığı da yerel olmalıdır, böylece tarayıcıdaki bir site DNS'i 127.0.0.1'e çevirip okuyamaz.

// WorkerStatus bağlı bir kazıcıdır.
type WorkerStatus struct {
	Address   string  `json:"address"`
	Worker    string  `json:"worker,omitempty"`
	Connected int64   `json:"connected_seconds"`
	Hashrate  float64 `json:"hashrate"` // bağlandığından beri sayılan iş / süre
	Valid     int64   `json:"valid"`
	Invalid   int64   `json:"invalid"`
	Stale     int64   `json:"stale"`
}

// Status sunucunun anlık durumudur.
type Status struct {
	Network     string         `json:"network"`
	NodeOK      bool           `json:"node_ok"`
	Mining      bool           `json:"mining"` // kazıcılara iş veriliyor
	Height      int64          `json:"height,omitempty"`
	PoolAddress string         `json:"pool_address,omitempty"`
	Connections int            `json:"connections"`
	Blocks      int64          `json:"blocks_since_start"`
	Workers     []WorkerStatus `json:"workers"`
}

// Status anlık durumu döndürür.
func (s *Server) Status() Status {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{Network: s.params.Name, NodeOK: s.nodeOK, Mining: s.cur.block != nil, Connections: len(s.conns),
		Blocks: s.blocks, Workers: []WorkerStatus{}}
	if s.cur.block != nil {
		st.Height, st.PoolAddress = s.cur.block.Index, s.cur.address
	}
	for c := range s.conns {
		c.mu.Lock()
		if c.address != "" {
			w := WorkerStatus{Address: c.address, Worker: c.worker, Connected: int64(now.Sub(c.since).Seconds()),
				Valid: c.valid, Invalid: c.invalid, Stale: c.stale}
			if sec := now.Sub(c.since).Seconds(); sec > 0 {
				total, _ := new(big.Float).SetInt(c.total).Float64()
				w.Hashrate = total / sec
			}
			st.Workers = append(st.Workers, w)
		}
		c.mu.Unlock()
	}
	sort.Slice(st.Workers, func(i, j int) bool {
		a, b := st.Workers[i], st.Workers[j]
		if a.Address != b.Address {
			return a.Address < b.Address
		}
		return a.Worker < b.Worker
	})
	return st
}

// StatusHandler GET /status ve GET /report[?from=<yükseklik>][&to=<yükseklik>] yollarıdır. Raporda
// varsayılan aralık güncel yüksekliğe kadar son 1440 yüksekliktir (60 sn'de ~1 gün).
func (s *Server) StatusHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, s.Status()) })
	mux.HandleFunc("/report", s.handleReport)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		switch {
		case !isLoopback(host):
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "yalnızca yerel adresten okunur"})
		case r.Method != http.MethodGet:
			w.Header().Set("Allow", "GET")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "yalnızca GET"})
		default:
			mux.ServeHTTP(w, r)
		}
	})
}

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	var tip int64
	if cur := s.current(); cur.block != nil {
		tip = cur.block.Index
	}
	to, err := parseHeightParam(r.URL.Query().Get("to"), tip)
	from := max(to-1439, 0)
	if err == nil {
		from, err = parseHeightParam(r.URL.Query().Get("from"), from)
	}
	var rep *Report
	if err == nil {
		rep, err = s.ledger.Report(from, to)
	}
	switch {
	case errors.Is(err, errLedgerRange):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case err != nil:
		s.log.Error("rapor okunamadı", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "iç hata"})
	default:
		writeJSON(w, http.StatusOK, rep)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // istemci bağlantıyı kopardıysa yapılacak bir şey yok
}
