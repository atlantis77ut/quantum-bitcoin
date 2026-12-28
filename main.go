// Go 1.24'ten beri dinleyiciler Linux'ta varsayılan olarak Multipath TCP kabul eder. Düğümün ağa
// açtığı yüzey araç zinciriyle birlikte kendiliğinden genişlemesin diye kapalıdır
// (docs/MAINNET-ONCESI.md, araç zinciri).
//
//go:debug multipathtcp=0

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"quantum-bitcoin/address"
	"quantum-bitcoin/core"
	"quantum-bitcoin/crypto"
	"quantum-bitcoin/gpu"
	"quantum-bitcoin/network"
	"quantum-bitcoin/workapi"
)

// mempoolSaveInterval havuzun düzenli kayıt aralığıdır.
const mempoolSaveInterval = 10 * time.Minute

// defaultAPIListen -api verilmediğinde dinlenen adrestir: yalnızca bu bilgisayar. API'de kimlik
// doğrulama yoktur; ağa açmak işletmecinin adresi açıkça yazmasını ister.
const defaultAPIListen = "127.0.0.1:9001"

func apiFlag(fs *flag.FlagSet) *string {
	return fs.String("api", defaultAPIListen, "HTTP API dinleme adresi (varsayılan yalnızca bu bilgisayar; ağa açmak için adresi açıkça yazın, ör. :9001)")
}

// isLocalListen dinleme adresinin yalnızca bu bilgisayardan erişilir olup olmadığını söyler.
// Boş sunucu (":9001") bütün arayüzlerdir.
func isLocalListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
}

func main() {
	fmt.Println("=== KUANTBTC PRODUCTION NODE ===")

	// 1. Komut satırı parametreleri
	port := flag.String("port", "", "P2P dinleme adresi (boşsa ağın varsayılan portu: mainnet :8001, testnet :18001, regtest :28001)")
	apiAddr := apiFlag(flag.CommandLine)
	dbPath := flag.String("db", "", "LevelDB klasör yolu (boşsa qbtc_<ağ>_db)")
	netName := flag.String("network", "testnet", networkHelp(core.MainnetParams.GenesisHash != ""))
	peerAddr := flag.String("peer", "", "Bağlanılacak diğer düğümlerin adresleri (virgülle ayrılmış; boşsa ağın gömülü başlangıç listesi)")
	discover := flag.Bool("discover", true, "Eş adreslerini güvenilen eşlerden öğrenir ve getaddr isteklerini yanıtlar (false: ikisi de kapalı, borsa profili)")
	tlsCert := flag.String("tls-cert", "", "API için TLS sertifika dosyası (boşsa HTTP)")
	tlsKey := flag.String("tls-key", "", "API için TLS anahtar dosyası")
	mineTo := flag.String("mine", "", "Kazım ödüllerinin gideceği adres: bu ağın adresi (mainnet kuant1..., testnet tkuant1..., regtest rkuant1...); boşsa kazım yapılmaz")
	mineWhileBehind := flag.Bool("mine-while-behind", false, "Düğüm bildiği daha çok işli zincire geçemeyip ~2 saatlik iş geride kalınca kazımı durdurmaz, bayat uca kazmaya devam eder (yalnızca nedeni bilen operatör için; ör. bütün düğümleri aynı blokta takan bir hatada dürüst zinciri sürdürmek)")
	clearAlarm := flag.Bool("clear-reorg-alarm", false, "Kalıcı derin reorg alarmını temizler ve çıkar (olay incelendikten sonra)")
	clearDataAlarm := flag.Bool("clear-data-alarm", false, "Kalıcı eksik veri alarmını (diskte olmayan ya da başlığıyla tutmayan blok gövdesi, diskte olmayan undo ya da indeks geri alma kaydı) temizler ve çıkar (disk ve bellek incelendikten sonra)")
	miningAPI := flag.String("mining-api", "", "Dış kazıcılara (havuz sunucusu) iş veren arayüzün adresi (ör. 127.0.0.1:9101); boşsa kapalı. -mining-address ve -mining-token-file ister (docs/HAVUZ.md)")
	miningAddress := flag.String("mining-address", "", "Kazım arayüzünden kazılan blokların ödül adresi: bu ağın adresi")
	miningToken := flag.String("mining-token-file", "", "Kazım arayüzünün erişim anahtarını taşıyan dosya (en az 32 karakter; ör. openssl rand -hex 32)")
	miningCert := flag.String("mining-tls-cert", "", "Kazım arayüzünün TLS sertifikası; yerel olmayan adreste zorunlu")
	miningKey := flag.String("mining-tls-key", "", "Kazım arayüzünün TLS anahtarı")
	mineThreads := flag.Int("mine-threads", 0, "Kazım iş parçacığı sayısı (0: tüm çekirdekler)")
	benchHashrate := flag.Duration("bench-hashrate", 0, "KuantBTC başlığında hashrate'i bu süre ölçer, yazdırır ve çıkar (ör. 30s)")
	mineGPU := flag.Bool("mine-gpu", false, "Kazımı OpenCL aygıtında yapar (-tags opencl ile derlenmiş olmalı). Açılışta ağın Autolykos tablosunu aygıtta kurar (N = 2^26'da 2 GiB; regtest 1024 eleman)")
	gpuDevice := flag.Int("gpu-device", 0, "Kazım için OpenCL aygıtı (-gpu-list ile listelenir)")
	gpuBatch := flag.Uint64("gpu-batch", 0, "GPU turundaki nonce sayısı (0: ~100 ms'ye ölçülerek seçilir)")
	gpuList := flag.Bool("gpu-list", false, "OpenCL aygıtlarını listeler ve çıkar")
	benchRuns := flag.Int("bench-runs", 1, "-bench-hashrate ve -bench-propagation ölçüm sayısı; hashrate'te 1'den büyükse önce bir ısınma ölçümü atılır, ortanca raporlanır")
	benchOut := flag.String("bench-out", "", "-bench-hashrate (docs/GPU-OLCUM.md) ya da -bench-propagation (docs/YAYILIM-OLCUM.md) raporunun yazılacağı JSON dosyası")
	benchAllowNonGPU := flag.Bool("bench-allow-non-gpu", false, "GPU ölçümünde GPU olmayan OpenCL aygıtına izin verir (yalnızca CI/pocl; sonuç GPU hashrate'i değildir)")
	benchProp := flag.Bool("bench-propagation", false, "Dolu bloğun boyutunu, doğrulama süresini ve kısıtlı bağlantılarda yayılımını ölçer, yazdırır ve çıkar (docs/YAYILIM-OLCUM.md)")
	propTxs := flag.Int("bench-prop-txs", core.MaxTxPerBlock, "-bench-propagation blok başına işlem sayısı")
	propHops := flag.Int("bench-prop-hops", 3, "-bench-propagation kazıcı dışındaki düğüm sayısı (hatta atlama sayısı)")
	propTopo := flag.String("bench-prop-topology", network.TopologyLine, "-bench-propagation topolojisi: line, star-leaf (yaprak kazar) ya da star-hub (merkez kazar)")
	propMbit := flag.Float64("bench-prop-mbit", 20, "-bench-propagation her düğümün yükleme hızı (Mbit/sn)")
	propLatency := flag.Duration("bench-prop-latency", 50*time.Millisecond, "-bench-propagation bağlantı başına tek yön gecikme")
	propTimeout := flag.Duration("bench-prop-timeout", 2*time.Minute, "-bench-propagation bir ölçümde bloğun bütün düğümlere ulaşması için beklenen en uzun süre")
	mineGenesis := flag.Bool("mine-genesis", false, "Mainnet genesis'ini GPU ile kazar, lansman dosyasını ve lansman kaydını yazar ve çıkar (docs/LANSMAN.md §4.1; -network mainnet ve -tags opencl ister)")
	launchPreflight := flag.Bool("launch-preflight", false, "-mine-genesis denetimlerini genesis kazmadan çalıştırır, kısa bir hashrate ölçümü yapar ve çıkar (lansmandan saatler önce ve hemen önce)")
	launchBlock := flag.String("launch-block", "", "-mine-genesis: genesis mesajına girecek, bir onay almış Bitcoin bloğunun 80 baytlık başlığı (160 küçük harf hex)")
	launchConfirmation := flag.String("launch-confirmation", "", "-mine-genesis: o bloğu onaylayan Bitcoin bloğunun 80 baytlık başlığı (160 küçük harf hex)")
	launchReport := flag.String("launch-report", "", "-mine-genesis: yayımlanan ölçüm raporu (scripts/gpu-olcum.sh çıktısı; docs/GPU-OLCUM.md)")
	launchOut := flag.String("launch-out", "core/mainnet.json", "-mine-genesis: lansman dosyası; yalnızca boş lansman dosyasının ({}) üzerine yazılır")
	launchRecordPath := flag.String("launch-record", "", "-mine-genesis: lansman kaydının yazılacağı yeni dosya (boşsa qbtc-genesis-<UTC zaman>.json); var olan dosyanın üzerine yazılmaz")
	flag.Parse()

	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	// İmza kütüphanesi her kipten önce sabit vektörle denetlenir (crypto/selftest.go). ML-DSA-65'i
	// etkin olmayan ya da farklı davranan bir liboqs ile düğüm açılır, imzalı ilk işlemi içeren
	// blokta uyarı vermeden ağdan kopardı; ölçüm kipleri de aynı kütüphaneyle anlamsız olurdu.
	if err := crypto.SelfTest(); err != nil {
		slog.Error("imza kütüphanesi denetimden geçemedi; çalışılmıyor", "err", err, "liboqs", crypto.LibraryVersion(),
			"ipucu", "liboqs ML-DSA-65 etkin olarak ve CI'da sınanan sürümle kurulmalı (.github/workflows/ci.yml, LIBOQS_VERSION)")
		os.Exit(1)
	}
	slog.Info("imza kütüphanesi denetimi geçti", "algoritma", crypto.Algorithm, "liboqs", crypto.LibraryVersion())

	if (*tlsCert == "") != (*tlsKey == "") {
		slog.Error("tls-cert ve tls-key birlikte verilmeli")
		os.Exit(2)
	}
	if *benchProp {
		// Ölçüm kendi geçici regtest zincirlerini kurar; -network ve -db kullanılmaz.
		os.Exit(runPropBench(network.PropConfig{Txs: *propTxs, Hops: *propHops, Topology: *propTopo, Mbit: *propMbit,
			Latency: *propLatency, Timeout: *propTimeout}, *benchRuns, *benchOut))
	}
	if *mineGenesis && *launchPreflight {
		slog.Error("-mine-genesis ve -launch-preflight birlikte verilemez: ön-uçuş genesis kazmaz")
		os.Exit(2)
	}
	if *mineGenesis || *launchPreflight {
		// Genesis kazım aracı ve ön-uçuşu (genesismine.go): zincir açılmaz, -db kullanılmaz.
		os.Exit(runLaunchTool(launchConfig{Preflight: *launchPreflight, Network: *netName, Block: *launchBlock,
			Confirmation: *launchConfirmation, Report: *launchReport, Out: *launchOut, Record: *launchRecordPath,
			Device: *gpuDevice, Batch: *gpuBatch}))
	}

	// 2. Blockchain
	params, err := core.ParamsByName(*netName)
	if err != nil {
		slog.Error("ağ seçilemedi", "err", err)
		os.Exit(2)
	}
	threads := *mineThreads
	if threads == 0 {
		threads = core.DefaultMineWorkers()
	}
	if threads < 1 || threads > core.MaxMineWorkers {
		slog.Error("geçersiz kazım iş parçacığı sayısı", "mine-threads", *mineThreads, "en_cok", core.MaxMineWorkers)
		os.Exit(2)
	}
	if *gpuList {
		devs, err := gpu.Devices()
		if err != nil {
			slog.Error("OpenCL aygıtları listelenemedi", "err", err)
			os.Exit(2)
		}
		if len(devs) == 0 {
			fmt.Println("OpenCL aygıtı yok")
		}
		for _, d := range devs {
			fmt.Printf("%d\t%s\t%s\t%s\tsürücü %s\n", d.Index, d.Type, d.Name, d.Platform, d.Driver)
		}
		return
	}
	var benchDev *gpu.Device
	if *mineGPU && *benchHashrate != 0 {
		// Aygıt türü açılmadan önce denetlenir: GPU olmayan aygıtın sonucu GPU hashrate'i değildir.
		devs, err := gpu.Devices()
		if err != nil {
			slog.Error("OpenCL aygıtları listelenemedi", "err", err)
			os.Exit(2)
		}
		d, err := benchDevice(devs, *gpuDevice, *benchAllowNonGPU)
		if err != nil {
			slog.Error("ölçüm başlatılamadı", "err", err, "ipucu", "-gpu-list ile aygıtları görün")
			os.Exit(2)
		}
		benchDev = &d
	}
	if *benchHashrate != 0 {
		// Ölçüm kazımla aynı turları kullanır; zincir açılmaz. Lansmanda açıklanan hashrate
		// aynı komutla yeniden üretilebilir (docs/MAINNET-ONCESI.md madde 6a). GPU ölçümü 0
		// yüksekliğinin tablosuyla yapılır (ölçüm sıfır başlıkla tarar); tablonun kurulma süresi
		// ölçüme girmez.
		var backend gpu.Backend
		if *mineGPU {
			if backend, err = openGPU(params, *gpuDevice, *gpuBatch, 0); err != nil {
				os.Exit(2)
			}
			defer backend.Close()
		}
		measure := func() (float64, error) { return core.MeasureHashrate(params, threads, *benchHashrate) }
		var round uint64
		if backend != nil {
			measure = func() (float64, error) { return core.MeasureBackendHashrate(backend, *benchHashrate) }
			round = backend.RoundSize()
		}
		rates, warmup, err := runBench(measure, *benchRuns)
		if err == nil {
			var rep benchReport
			rep, err = newBenchReport(params, benchDev, *benchAllowNonGPU, threads, round, *benchHashrate, rates, warmup)
			if err == nil {
				slog.Info("hashrate ölçümü", "network", rep.Network, "arka_uc", rep.Backend, "sure", benchHashrate.String(),
					"olcum", len(rates), "ortanca_hash_per_sn", rep.Median, "en_dusuk", rep.Min, "en_yuksek", rep.Max,
					"yayilim_yuzde", rep.SpreadPct, "tur", round, "is_parcacigi", threads,
					"bu_hashrate_icin_bits", rep.NetworkBits, "mainnet_baslangic_bits", rep.StartBits,
					"mainnet_taban_bits", rep.FloorBits)
				if *benchOut != "" {
					err = writeBenchReport(*benchOut, rep)
				}
			}
		}
		if err != nil {
			slog.Error("hashrate ölçülemedi", "err", err)
			backendClose(backend)
			os.Exit(2)
		}
		return
	}
	if *mineGPU && *mineTo == "" {
		slog.Warn("-mine-gpu verildi ama -mine yok: kazım yapılmayacak, GPU açılmayacak")
	}
	// Kazım adresi zincir açılmadan önce çözülür: yazımı bozuk ya da başka ağa ait bir adresle düğüm
	// hiç başlamaz (ödül yanlış ya da kimsenin harcayamayacağı bir hesaba gitmez). Coinbase'e adres
	// metni değil, adresin gösterdiği hesap kimliği yazılır (crypto/account.go); minerAddr aynı
	// adresin kanonik yazımıdır (günlükte bu görünür).
	var (
		minerID   string
		minerAddr address.Address
	)
	if *mineTo != "" {
		minerID, minerAddr = mustAddress(params, *mineTo)
	}
	var miningID, miningSecret string
	if *miningAPI != "" {
		if *miningAddress == "" || *miningToken == "" {
			slog.Error("-mining-api, -mining-address ve -mining-token-file ile birlikte verilmeli")
			os.Exit(2)
		}
		miningID, _ = mustAddress(params, *miningAddress)
		if miningSecret, err = workapi.ReadToken(*miningToken); err != nil {
			slog.Error("kazım arayüzü açılamadı", "err", err)
			os.Exit(2)
		}
	} else if *miningAddress != "" || *miningToken != "" || *miningCert != "" || *miningKey != "" {
		slog.Warn("-mining-api verilmedi: diğer -mining-... seçenekleri etkisiz")
	}
	if *dbPath == "" {
		*dbPath = "qbtc_" + params.Name + "_db"
	}
	bc, err := core.NewBlockchain(*dbPath, params)
	if errors.Is(err, core.ErrNoGenesis) {
		slog.Error("bu ağ henüz başlatılamaz: genesis lansmanda tanımlanacak", "network", params.Name)
		os.Exit(2)
	}
	if errors.Is(err, core.ErrLocalIO) {
		// Okunamayan dizin başka ağın ya da eski şemanın dizini değildir: silmek veriyi kaybettirir.
		slog.Error("zincir başlatılamadı: veri dizini okunamıyor; dizini silmeyin, diski, izinleri ve boş alanı denetleyin",
			"db", *dbPath, "err", err)
		os.Exit(1)
	}
	if err != nil {
		slog.Error("zincir başlatılamadı", "err", err)
		os.Exit(1)
	}
	defer bc.Close()
	if err := bc.SetMineWorkers(threads); err != nil {
		slog.Error("kazım iş parçacığı sayısı ayarlanamadı", "err", err)
		os.Exit(2)
	}
	if *mineGPU && *mineTo != "" {
		// İlk tablo ucun bir üstündeki bloğun dönemi içindir; dönem değişince kazıcı yeniden kurar
		// (gpu/miner.go). Tablo aygıta sığmazsa düğüm burada durur, sessizce işlemciye düşmez.
		backend, err := openGPU(params, *gpuDevice, *gpuBatch, bc.TipHeader().Index+1)
		if err != nil {
			bc.Close()
			os.Exit(2)
		}
		defer backend.Close()
		bc.SetMineBackend(backend)
	}
	if *mineWhileBehind {
		if *mineTo == "" && *miningAPI == "" {
			slog.Warn("-mine-while-behind, -mine ya da -mining-api olmadan etkisiz")
		} else {
			// Yapılandırmada kalabilir ama her açılışta uyarılır: duraklama kalıcı olarak kapalıdır.
			bc.SetMineWhileBehind(true)
			slog.Warn("-mine-while-behind açık: düğüm bildiği daha çok işli zincirin çok gerisinde kalsa da kazım durmaz; ağ o dalda ilerliyorsa bayat uca kazılan bloklar boşa gider")
		}
	}
	if *clearAlarm {
		rec, err := bc.ClearDeepReorgAlarm()
		if err != nil {
			slog.Error("derin reorg alarmı temizlenemedi", "err", err)
			os.Exit(1)
		}
		if rec == nil {
			slog.Info("temizlenecek derin reorg alarmı yok")
		}
		// Düğüm çalışmaya devam etmez: bayrak servis yapılandırmasında kalırsa her yeniden
		// başlatma (açılıştaki kurtarmanın yeni alarmı dahil) alarmı sessizce silerdi.
		slog.Info("derin reorg alarmı işlendi; düğüm bayraksız yeniden başlatılmalı")
	}
	if *clearDataAlarm {
		rec, err := bc.ClearMissingDataAlarm()
		if err != nil {
			slog.Error("eksik veri alarmı temizlenemedi", "err", err)
			os.Exit(1)
		}
		if rec == nil {
			slog.Info("temizlenecek eksik veri alarmı yok")
		}
		// -clear-reorg-alarm gibi: bayrak yapılandırmada kalırsa her açılış alarmı silerdi.
		slog.Info("eksik veri alarmı işlendi; düğüm bayraksız yeniden başlatılmalı")
	}
	if *clearAlarm || *clearDataAlarm {
		return // iki bayrak birlikte verilirse ikisi de işlenir
	}

	// 3. P2P sunucusu ve eşler
	if *port == "" {
		*port = ":" + network.DefaultPort(params.Name)
	}
	p2p := network.NewP2PServer(*port, bc)
	// Havuz kaydı ağ ve API işlem almadan önce yüklenir; her işlem kabul yolundan yeniden geçer.
	// Yüklenenler ilk senkronizasyondan sonra eşlere yeniden yayılır (network/restorerelay.go).
	if restored, skipped, err := p2p.LoadMempool(); err != nil {
		slog.Error("havuz kaydı yüklenemedi; boş havuzla devam ediliyor", "err", err)
	} else if restored+skipped > 0 {
		slog.Info("havuz kaydı yüklendi", "geri_yuklenen", restored, "atlanan", skipped)
	}
	var peers []string
	for _, p := range strings.Split(*peerAddr, ",") {
		if p = strings.TrimSpace(p); p != "" {
			peers = append(peers, p)
		}
	}
	// Gömülü başlangıç listesi (docs/ES-KESFI.md §4.6): -peer yoksa yapılandırılmış eş yerine
	// geçer, varsa yalnızca adres kaynağıdır.
	seeds := network.SeedPeers(params.Name)
	if len(peers) == 0 {
		peers = seeds
	}
	for _, p := range peers {
		p2p.AddPeer(p)
		slog.Info("eş eklendi", "peer", p)
	}
	// Adres öğrenme (network/addr.go): tablo zincir dizininin yanında ayrı bir LevelDB'dedir.
	// Açılamazsa keşif bellekteki tabloyla sürer (ipucu önbelleğidir, durum değil). Tablo
	// ertelenmiş bc.Close'dan önce kapanır; kapanıştan sonraki kayıtlar sessizce atlanır.
	var book *network.AddrBook
	if *discover {
		var err error
		book, err = network.OpenAddrBook(filepath.Clean(*dbPath)+"_peers", bc)
		if err != nil {
			slog.Warn("eş adresi tablosu açılamadı; öğrenilen adresler bellekte tutulacak", "err", err)
			book = network.MemoryAddrBook(bc)
		}
		defer book.Close()
		p2p.EnableDiscovery(book, seeds)
	}
	// Yapılandırılmış eş yoksa keşif açıkken önceki çalıştırmanın tablosu hemen yedek olarak
	// denenir (network/backup.go); tablo da boşsa düğüm eşsizdir.
	if len(peers) == 0 {
		if book != nil && book.Len() > 0 {
			slog.Warn("-peer verilmedi ve bu ağın gömülü başlangıç listesi boş: yalnızca adres tablosundaki adresler yedek olarak kullanılacak",
				"network", params.Name, "tablo", book.Len())
		} else {
			slog.Warn("-peer verilmedi ve bu ağın gömülü başlangıç listesi boş: düğüm eşsiz çalışıyor", "network", params.Name)
		}
	}

	// 4. Borsa API sunucusu
	if !isLocalListen(*apiAddr) {
		slog.Warn("HTTP API yerel olmayan bir adreste dinleyecek: kimlik doğrulaması yoktur, ağdan erişebilen herkes kullanabilir",
			"addr", *apiAddr, "tls", *tlsCert != "")
	}
	apiServer := network.NewAPIServer(*apiAddr, bc)
	apiServer.TLSCert, apiServer.TLSKey = *tlsCert, *tlsKey
	apiServer.Mempool = p2p.Mempool
	apiServer.OnTxAccepted = p2p.RelayTx

	// Kazım arayüzü (docs/HAVUZ.md): düğümün dışındaki havuz sunucusuna iş verir. Adres sunuculardan önce
	// açılır: şifresiz ve yerel olmayan bir adresle düğüm başlamaz.
	var work *network.MiningAPI
	var workLn net.Listener
	if *miningAPI != "" {
		if work, err = network.NewMiningAPI(p2p, miningID, miningSecret); err == nil {
			workLn, err = work.Listen(*miningAPI, *miningCert, *miningKey)
		}
		if err != nil {
			slog.Error("kazım arayüzü açılamadı", "addr", *miningAPI, "err", err)
			if book != nil {
				book.Close()
			}
			bc.Close()
			os.Exit(2)
		}
	}

	errCh := make(chan error, 3)
	go func() { errCh <- fmt.Errorf("p2p: %w", p2p.Start()) }()
	go func() { errCh <- fmt.Errorf("api: %w", apiServer.Start()) }()
	if work != nil {
		go func() { errCh <- fmt.Errorf("kazım arayüzü: %w", work.Serve(workLn)) }()
	}

	// 5. Kazım (isteğe bağlı): zincir kilidi tutulmadan, uç değişince şablon yenilenerek.
	stopMining := make(chan struct{})
	if *mineTo != "" {
		miner, err := network.NewMiner(p2p, minerID)
		if err != nil {
			slog.Error("geçersiz kazım adresi", "address", minerAddr, "err", err)
			os.Exit(2)
		}
		slog.Info("kazım başlıyor", "address", minerAddr, "network", params.Name, "is_parcacigi", threads)
		go miner.Run(stopMining)
	}

	// Havuz düzenli olarak (değiştiyse) ve kapanışta kaydedilir: çökmede en çok bir aralık kaybolur.
	stopSaver := make(chan struct{})
	saverDone := make(chan struct{})
	go func() {
		defer close(saverDone)
		t := time.NewTicker(mempoolSaveInterval)
		defer t.Stop()
		for {
			select {
			case <-stopSaver:
				return
			case <-t.C:
				if _, err := p2p.Mempool.Save(); err != nil {
					slog.Error("havuz kaydedilemedi", "err", err)
				}
			}
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)

	select {
	case err := <-errCh:
		slog.Error("sunucu durdu", "err", err)
	case s := <-sig:
		slog.Info("kapatma sinyali alındı", "signal", s.String())
	}

	close(stopMining)
	close(stopSaver)
	<-saverDone
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if work != nil {
		if err := work.Shutdown(ctx); err != nil {
			slog.Error("kazım arayüzü düzgün kapatılamadı", "err", err)
		}
	}
	if err := apiServer.Shutdown(ctx); err != nil {
		slog.Error("API düzgün kapatılamadı", "err", err)
	}
	// Son kayıt API kapandıktan sonra, zincir kapanmadan (ertelenmiş bc.Close'dan önce) yapılır.
	if saved, err := p2p.Mempool.Save(); err != nil {
		slog.Error("havuz kapanışta kaydedilemedi", "err", err)
	} else if saved {
		slog.Info("havuz kaydedildi")
	}
}

// mustAddress komut satırındaki ödül adresini p ağının adresi olarak çözer; hesap kimliğini ve adresin
// kanonik yazımını döndürür. Adres geçersizse ya da başka ağınsa düğüm başlamaz (çıkış kodu 2).
func mustAddress(p *core.Params, text string) (string, address.Address) {
	id, err := address.Decode(p.Name, text)
	var addr address.Address
	if err == nil {
		addr, err = address.Encode(p.Name, id)
	}
	if err != nil {
		prefix, _ := address.Prefix(p.Name)
		slog.Error("geçersiz kazım adresi", "address", text, "network", p.Name, "beklenen", prefix+"1...", "err", err)
		os.Exit(2)
	}
	return id, addr
}

// openGPU GPU kazıcısını açar ve p ağının height yüksekliğinin tablosunu kurar; açılamazsa hatayı
// günlüğe yazar ve döndürür (çağıran çıkış kodu 2 ile durur).
func openGPU(p *core.Params, device int, batch uint64, height int64) (gpu.Backend, error) {
	slog.Info("GPU kazıcısı açılıyor; Autolykos tablosu kuruluyor", "network", p.Name, "aygit", device,
		"tablo_eleman", p.PowTableSize, "yukseklik", height)
	start := time.Now()
	backend, err := gpu.Open(p, device, batch, height)
	if err != nil {
		slog.Error("GPU kazıcısı açılamadı", "err", err, "ipucu", "-gpu-list ile aygıtları görün; tablo aygıt belleğine sığmalı")
		return nil, err
	}
	slog.Info("GPU kazıcısı hazır", "aygit", backend.Name(), "tur", backend.RoundSize(),
		"kurulum_sn", time.Since(start).Seconds())
	return backend, nil
}

// backendClose os.Exit'ten önce (ertelenmiş çağrılar çalışmaz) GPU kaynaklarını bırakır.
func backendClose(b gpu.Backend) {
	if b != nil {
		b.Close()
	}
}

// networkHelp -network bayrağının yardım metnidir. Mainnet'in seçilebilir olup olmadığı gömülü
// lansman dosyasından gelir (core/mainnet.json): lansman commit'i bu metne dokunmaz. Varsayılan ağ
// lansmandan sonra da testnet kalır; mainnet açıkça seçilir.
func networkHelp(mainnetLaunched bool) string {
	if mainnetLaunched {
		return "Ağ: mainnet, testnet, regtest"
	}
	return "Ağ: testnet, regtest (mainnet genesis'i lansmanda tanımlanacak)"
}
