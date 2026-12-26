// qbtc-pool madencilik havuzu sunucusudur: bir düğümün kazım arayüzünden iş alır, kazıcılara böler,
// paylarını doğrular ve kaydeder (docs/HAVUZ.md). Para göndermez ve özel anahtar tutmaz.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"quantum-bitcoin/core"
	"quantum-bitcoin/pool"
	"quantum-bitcoin/workapi"
)

// Çıkış kodları.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

const (
	startupTimeout = 15 * time.Second
	httpTimeout    = 10 * time.Second
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stderr))
}

// run havuzu açar ve ctx bitene kadar çalıştırır. Düğüme açılışta ulaşılamaması hata değildir (sonra
// açılabilir); başka ağın düğümü ve reddedilen erişim anahtarı hatadır.
func run(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("qbtc-pool", flag.ContinueOnError)
	fs.SetOutput(stderr)
	netName := fs.String("network", "testnet", "Ağ: testnet ya da regtest (mainnet henüz başlamadı)")
	node := fs.String("node", "http://127.0.0.1:9101", "Düğümün kazım arayüzü (-mining-api); başka bilgisayardaysa https")
	nodeCA := fs.String("node-ca", "", "https düğümün sertifikasını doğrulayan PEM dosyası (boşsa sistemin kökleri)")
	tokenFile := fs.String("token-file", "", "Düğümün erişim anahtarını taşıyan dosya (-mining-token-file ile aynı anahtar)")
	db := fs.String("db", "", "Pay kaydının klasörü (boşsa qbtc_pool_<ağ>_db)")
	listen := fs.String("listen", "127.0.0.1:3333", "Kazıcıların bağlanacağı adres; dışarıya açmadan önce docs/HAVUZ.md \"Dışarıya açma\"")
	cert := fs.String("tls-cert", "", "Kazıcı bağlantıları için TLS sertifikası (boşsa şifresiz)")
	key := fs.String("tls-key", "", "Kazıcı bağlantıları için TLS anahtarı")
	status := fs.String("status", "127.0.0.1:3380", "Durum ve rapor sayfalarının adresi; yalnızca yerel, boşsa kapalı")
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
		return usage(errors.New("beklenmeyen argüman; seçenekler: qbtc-pool -h"))
	}
	if (*cert == "") != (*key == "") {
		return usage(errors.New("-tls-cert ve -tls-key birlikte verilmeli"))
	}
	params, err := core.ParamsByName(*netName)
	if err != nil {
		return usage(err)
	}
	if params.GenesisHash == "" {
		return usage(fmt.Errorf("%s henüz başlamadı: genesis'i yok", params.Name))
	}
	if *tokenFile == "" {
		return usage(errors.New("-token-file gerekli: düğümün erişim anahtarı"))
	}
	token, err := workapi.ReadToken(*tokenFile)
	if err != nil {
		return usage(err)
	}
	client, err := pool.NewNodeClient(*node, token, *nodeCA, params)
	if err != nil {
		return usage(err)
	}
	log := slog.New(slog.NewJSONHandler(stderr, nil))

	checkCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	err = client.Check(checkCtx)
	cancel()
	switch {
	case errors.Is(err, pool.ErrWrongChain), errors.Is(err, pool.ErrNodeAuth):
		fmt.Fprintln(stderr, err)
		return exitError
	case err != nil:
		log.Warn("düğümden şu an iş alınamıyor; havuz yine de açılıyor", "err", err)
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(stderr, "dinlenemedi:", err)
		return exitError
	}
	defer ln.Close()
	if *cert != "" {
		pair, err := tls.LoadX509KeyPair(*cert, *key)
		if err != nil {
			return usage(fmt.Errorf("sertifika okunamadı: %w", err))
		}
		ln = tls.NewListener(ln, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}})
	} else if !loopback(ln) {
		log.Warn("kazıcı bağlantıları şifresiz ve dışarıya açık: araya giren biri kazıcıların adresini değiştirebilir; -tls-cert ve -tls-key verin")
	}
	var statusLn net.Listener
	if *status != "" {
		if statusLn, err = net.Listen("tcp", *status); err != nil {
			fmt.Fprintln(stderr, "durum adresi dinlenemedi:", err)
			return exitError
		}
		defer statusLn.Close()
		if !loopback(statusLn) {
			return usage(errors.New("-status yalnızca yerel bir adres olabilir (ör. 127.0.0.1:3380)"))
		}
	}
	if *db == "" {
		*db = "qbtc_pool_" + params.Name + "_db"
	}
	ledger, err := pool.OpenLedger(*db, params)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	defer ledger.Close() // Serve süren pay kayıtlarını bekleyip döner

	srv := pool.NewServer(pool.Config{Params: params, Node: client, Ledger: ledger, Log: log})
	if statusLn != nil {
		web := &http.Server{Handler: srv.StatusHandler(), ReadHeaderTimeout: httpTimeout, ReadTimeout: httpTimeout,
			WriteTimeout: httpTimeout, MaxHeaderBytes: 8 << 10}
		done := make(chan struct{})
		go func() { defer close(done); _ = web.Serve(statusLn) }()
		defer func() {
			stopCtx, cancelStop := context.WithTimeout(context.Background(), httpTimeout)
			defer cancelStop()
			_ = web.Shutdown(stopCtx) // süren rapor kayıt kapanmadan biter
			<-done
		}()
	}
	log.Info("havuz açıldı", "addr", ln.Addr().String(), "network", params.Name, "tls", *cert != "", "db", *db)
	if err := srv.Serve(ctx, ln); err != nil {
		fmt.Fprintln(stderr, "sunucu durdu:", err)
		return exitError
	}
	return exitOK
}

func loopback(ln net.Listener) bool {
	a, ok := ln.Addr().(*net.TCPAddr)
	return ok && a.IP.IsLoopback()
}
