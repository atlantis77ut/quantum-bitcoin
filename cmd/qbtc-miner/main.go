// qbtc-miner bir havuza (qbtc-pool) bağlanan kazıcıdır: zinciri indirmeden, havuzun verdiği işi GPU ya
// da işlemciyle kazar (docs/HAVUZ.md).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"quantum-bitcoin/core"
	"quantum-bitcoin/gpu"
	"quantum-bitcoin/pool"
)

// Çıkış kodları.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stderr))
}

// run havuza bağlanır ve ctx bitene ya da kalıcı bir hataya kadar kazar.
func run(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("qbtc-miner", flag.ContinueOnError)
	fs.SetOutput(stderr)
	netName := fs.String("network", "testnet", "Ağ: testnet ya da regtest (mainnet henüz başlamadı)")
	poolURL := fs.String("pool", "tcp://127.0.0.1:3333", "Havuzun adresi: tls://sunucu:kapı ya da tcp://sunucu:kapı")
	poolCA := fs.String("pool-ca", "", "tls:// havuzun sertifikasını doğrulayan PEM dosyası (boşsa sistemin kökleri)")
	insecure := fs.Bool("allow-insecure", false, "Başka bilgisayardaki havuza şifresiz (tcp://) bağlanmaya izin verir")
	addr := fs.String("address", "", "Payların yazılacağı adres: bu ağın adresi")
	worker := fs.String("worker", "", "Kazıcının adı (isteğe bağlı; harf, rakam, nokta, alt çizgi, kısa çizgi)")
	threads := fs.Int("threads", 0, "İşlemci kazımının iş parçacığı sayısı (0: tüm çekirdekler)")
	useGPU := fs.Bool("gpu", false, "OpenCL aygıtında kazar (-tags opencl ile derlenmiş olmalı)")
	device := fs.Int("gpu-device", 0, "OpenCL aygıtı (qbtc -gpu-list ile listelenir)")
	batch := fs.Uint64("gpu-batch", 0, "GPU turundaki nonce sayısı (0: ölçülerek seçilir)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	usage := func(err error) int {
		fmt.Fprintln(stderr, err)
		return exitUsage
	}
	if fs.NArg() > 0 {
		return usage(errors.New("beklenmeyen argüman; seçenekler: qbtc-miner -h"))
	}
	params, err := core.ParamsByName(*netName)
	if err != nil {
		return usage(err)
	}
	if params.GenesisHash == "" {
		return usage(fmt.Errorf("%s henüz başlamadı: genesis'i yok", params.Name))
	}
	if *threads == 0 {
		*threads = core.DefaultMineWorkers()
	}
	backend, err := core.NewCPUBackend(params, *threads)
	if err != nil {
		return usage(err)
	}
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	cfg := pool.MinerConfig{Params: params, URL: *poolURL, Address: *addr, Worker: *worker, Agent: "qbtc-miner",
		Backend: backend, CAFile: *poolCA, AllowInsecure: *insecure, Log: log}
	if _, err := pool.NewMiner(cfg); err != nil { // GPU tablosu kurulmadan önce: yanlış ayar hemen görünür
		return usage(err)
	}
	if *useGPU {
		log.Info("GPU kazıcısı açılıyor; Autolykos tablosu kuruluyor", "aygit", *device, "tablo_eleman", params.PowTableSize)
		dev, err := gpu.Open(params, *device, *batch, 0) // ilk işte dönem farklıysa tablo yeniden kurulur
		if err != nil {
			return usage(fmt.Errorf("GPU kazıcısı açılamadı: %w", err))
		}
		defer dev.Close()
		cfg.Backend = dev
	}
	miner, err := pool.NewMiner(cfg)
	if err != nil {
		return usage(err)
	}
	if err := miner.Run(ctx); err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	return exitOK
}
