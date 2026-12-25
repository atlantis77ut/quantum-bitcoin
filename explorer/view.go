package explorer

import (
	"embed"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"strconv"
	"time"

	"quantum-bitcoin/core"
)

//go:embed web
var web embed.FS

// Sayfa verileri. Şablonlara yalnızca düz türler gider; template.HTML, template.URL ve benzeri
// "kaçışlama" türleri kullanılmaz.
type (
	layoutView struct {
		Title   string
		Network string
		Alarms  []string
		Data    any
	}
	homeView struct {
		Info   *miningInfo
		Blocks []core.BlockHeader
	}
	// blocksView Older 0 ise daha eski, HasNewer false ise daha yeni blok yoktur; HasNewer true iken
	// Newer 0 ise yeni sayfa zincirin ucudur.
	blocksView struct {
		Blocks   []core.BlockHeader
		Older    int64
		HasNewer bool
		Newer    int64
	}
	blockView struct {
		Block          *blockInfo
		GenesisMessage string // yalnızca genesis bloğunda; ağ parametrelerinden, düğümden değil
		First, Last    int
		HasPrev        bool
		Prev           int
		HasNext        bool
		Next           int
	}
	addressView struct {
		Address string
		Balance *balance
		History *history
		Paged   bool // geçmişin ilk sayfası değil
		Moved   bool // bakiye ile geçmiş farklı uçlardan okundu
	}
	statusView struct {
		Info        *miningInfo
		GenesisHash string
	}
	errorView struct {
		Text string
	}
)

var templates = parseTemplates()

func parseTemplates() map[string]*template.Template {
	base := template.Must(template.New("layout.html").Funcs(template.FuncMap{
		"amount":   core.FormatAmount,
		"time":     formatTime,
		"isotime":  isoTime,
		"short":    shortHash,
		"hashrate": formatHashrate,
		"number":   formatNumber,
		"seconds":  formatSeconds,
		"bits":     func(b uint32) string { return fmt.Sprintf("%08x", b) },
	}).ParseFS(web, "web/layout.html"))
	out := map[string]*template.Template{}
	for _, name := range []string{"home", "blocks", "block", "tx", "address", "status", "error"} {
		out[name] = template.Must(template.Must(base.Clone()).ParseFS(web, "web/"+name+".html"))
	}
	return out
}

func serveCSS(w http.ResponseWriter, _ *http.Request) {
	data, err := web.ReadFile("web/style.css")
	if err != nil {
		http.Error(w, "iç hata", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(data)
}

// alarms onay sayılarına güvenilmemesi gereken durumların uyarılarıdır (core/mininginfo.go,
// network/api.go handleConfirmations). Durum okunamadıysa (nil) bu da bir uyarıdır.
func alarms(info *miningInfo) []string {
	if info == nil {
		return []string{"Düğümün alarm durumu okunamadı; bu sayfadaki onay sayılarına güvenmeyin."}
	}
	var out []string
	if *info.DeepReorg {
		out = append(out, "Derin reorg alarmı: düğüm zincirin uzun bir bölümünün değiştiğini gördü. Onay sayılarına güvenmeyin.")
	}
	if *info.MissingData {
		out = append(out, "Eksik veri alarmı: düğümün diskindeki zincir verisi eksik ya da bozuk. Gösterilenlere güvenmeyin.")
	}
	if *info.BelowMinWork {
		out = append(out, "Düğüm henüz senkronize değil: zincirin yalnızca bir bölümünü görüyor.")
	}
	if n := *info.BehindBlocks; n > 0 {
		out = append(out, fmt.Sprintf("Düğüm, bildiği daha çok işli zincirin yaklaşık %d blok gerisinde. Onay sayılarına güvenmeyin.", n))
	}
	return out
}

func formatTime(ts int64) string {
	return time.Unix(ts, 0).UTC().Format("2006-01-02 15:04:05") + " UTC"
}

func isoTime(ts int64) string {
	return time.Unix(ts, 0).UTC().Format(time.RFC3339)
}

// shortHash özetin başını ve sonunu gösterir; tam metin bağlantının başlığındadır.
func shortHash(s string) string {
	if len(s) <= 20 {
		return s
	}
	return s[:10] + "…" + s[len(s)-8:]
}

func formatHashrate(v *float64) string {
	if v == nil {
		return "henüz hesaplanamıyor"
	}
	units := []string{"H/sn", "kH/sn", "MH/sn", "GH/sn", "TH/sn", "PH/sn", "EH/sn"}
	x, i := *v, 0
	for x >= 1000 && i < len(units)-1 {
		x /= 1000
		i++
	}
	return formatNumber(x) + " " + units[i]
}

// formatNumber kayan noktalı bir ölçüyü (tutar değil) okunur yazar.
func formatNumber(v float64) string {
	if v >= 1e15 {
		return strconv.FormatFloat(v, 'e', 3, 64)
	}
	if v == math.Trunc(v) {
		return strconv.FormatFloat(v, 'f', 0, 64)
	}
	if v < 0.01 {
		return strconv.FormatFloat(v, 'g', 3, 64)
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}

func formatSeconds(v *float64) string {
	if v == nil {
		return "henüz hesaplanamıyor"
	}
	return formatNumber(*v) + " sn"
}
