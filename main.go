package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"geosort/internal/platform"
	"geosort/internal/server"
	"geosort/internal/version"
	"geosort/web"
)

func main() {
	port := flag.Int("port", 0, "Local port to bind (0 = automatic free port)")
	noBrowser := flag.Bool("no-browser", false, "Do not automatically open the app window")
	noAutoExit := flag.Bool("no-auto-exit", false, "Keep running after the app window closes")
	dirFlag := flag.String("dir", "", "Initial photo folder to scan on startup")
	showVersion := flag.Bool("version", false, "Print version information and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version.String())
		return
	}

	initialDir := *dirFlag
	// Support dragging a folder onto geosort.exe on Windows
	if initialDir == "" && flag.NArg() > 0 {
		candidate := flag.Arg(0)
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			initialDir = candidate
		}
	}

	addr := fmt.Sprintf("127.0.0.1:%d", *port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("Failed to listen on %s: %v", addr, err)
	}
	url := fmt.Sprintf("http://%s", ln.Addr().String())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	autoExit := !*noAutoExit && !*noBrowser && runtime.GOOS == "windows"

	srv := server.New(server.Options{
		StaticFS:   web.StaticFS(),
		InitialDir: initialDir,
		AutoExit:   autoExit,
		ShutdownFn: cancel,
	})

	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
		<-sigCh
		cancel()
	}()

	go func() {
		if err := httpServer.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("HTTP server error: %v", err)
			cancel()
		}
	}()

	fmt.Printf("%s running at %s\n", version.String(), url)
	if !*noBrowser {
		if err := platform.OpenAppURL(url); err != nil {
			log.Printf("Could not open browser automatically (%v). Open %s manually.", err, url)
		}
	}

	<-ctx.Done()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer shutdownCancel()
	_ = httpServer.Shutdown(shutdownCtx)
}
