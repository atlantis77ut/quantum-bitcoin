// qbtc-explorer salt-okunur blok gezginidir: bir düğümün HTTP API'sini okur ve zinciri HTML
// sayfaları olarak sunar (docs/GEZGIN.md).
package main

import (
	"context"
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
	"quantum-bitcoin/explorer"
)

// Çıkış kodları.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

const (
	defaultListen   = "127.0.0.1:8080"
	startupTimeout  = 15 * time.Second
	shutdownTimeout = 10 * time.Second
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stderr))
}

// run gezgini açar ve ctx bitene kadar sunar. Düğüme açılışta ulaşılamaması hata değildir (düğüm
// sonra açılabilir); başka bir ağın düğümü hatadır.
func run(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("qbtc-explorer", flag.ContinueOnError)
	fs.SetOutput(stderr)
	netName := fs.String("network", "testnet", "Ağ: testnet ya da regtest (mainnet henüz başlamadı)")
	node := fs.String("node", explorer.DefaultNode, "Okunacak düğümün API adresi")
	listen := fs.String("listen", defaultListen, "Gezginin dinleyeceği adres; dışarıya açmadan önce docs/GEZGIN.md \"Dışarıya açma\"")
	insecure := fs.Bool("allow-insecure-http", false, "Başka bilgisayardaki düğüme şifresiz http ile bağlanmaya izin verir")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "beklenmeyen argüman; seçenekler: qbtc-explorer -h")
		return exitUsage
	}
	params, err := core.ParamsByName(*netName)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitUsage
	}
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	srv, err := explorer.New(explorer.Config{Params: params, NodeURL: *node, AllowInsecure: *insecure, Log: log})
	if errors.Is(err, core.ErrNoGenesis) {
		fmt.Fprintf(stderr, "%s henüz başlamadı: genesis'i yok\n", params.Name)
		return exitUsage
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitUsage
	}

	checkCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	err = srv.CheckChain(checkCtx)
	cancel()
	if errors.Is(err, explorer.ErrWrongChain) {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	if err != nil {
		log.Warn("düğüm şu an okunamıyor; gezgin yine de açılıyor", "err", err)
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(stderr, "dinlenemedi:", err)
		return exitError
	}
	server := srv.HTTPServer(*listen)
	log.Info("gezgin açıldı", "addr", ln.Addr().String(), "network", params.Name)
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	select {
	case err := <-done:
		fmt.Fprintln(stderr, "sunucu durdu:", err)
		return exitError
	case <-ctx.Done():
	}
	stopCtx, cancelStop := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancelStop()
	if err := server.Shutdown(stopCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Warn("açık istekler beklenmeden kapatıldı", "err", err)
	}
	return exitOK
}
