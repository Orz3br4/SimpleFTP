// SimpleFTP shares a folder with devices on the same local network through a
// web page: phones and computers open the printed address (or scan the QR
// code) in a browser to upload and download files.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"time"

	"github.com/skip2/go-qrcode"

	"simpleftp/internal/auth"
	"simpleftp/internal/hub"
	"simpleftp/internal/netutil"
	"simpleftp/internal/server"
	"simpleftp/internal/storage"
	"simpleftp/internal/tlsutil"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	port := flag.Int("port", 8000, "監聽的連接埠")
	dir := flag.String("dir", "shared", "共享資料夾的路徑")
	bind := flag.String("bind", "", "只在這個 IP 上監聽（預設：所有網路介面）")
	maxMB := flag.Int64("max-size", 0, "單一檔案大小上限，單位 MB（0 = 不限制）")
	minFreeMB := flag.Int64("min-free", 256, "上傳後磁碟至少要保留的空間，單位 MB")
	pin := flag.String("pin", "", "固定的 PIN 碼（4–12 位數字；預設每次啟動隨機產生 6 位數）")
	noAuth := flag.Bool("no-auth", false, "關閉 PIN 驗證（同一網路中的任何人都能存取）")
	useTLS := flag.Bool("tls", false, "使用 HTTPS（自動產生自簽憑證）")
	certPath := flag.String("cert", "", "自備的 TLS 憑證檔（PEM，需搭配 -key，會自動啟用 HTTPS）")
	keyPath := flag.String("key", "", "自備的 TLS 私鑰檔（PEM）")
	noQR := flag.Bool("no-qr", false, "不要在終端機顯示 QR Code")
	showVersion := flag.Bool("version", false, "顯示版本後結束")
	flag.Parse()

	if *showVersion {
		fmt.Println("SimpleFTP", version)
		return
	}
	log.SetFlags(log.Ltime)

	// ---- auth ----
	var authMgr *auth.Manager
	if !*noAuth {
		p := *pin
		if p == "" {
			p = auth.GeneratePIN()
		} else if !auth.ValidPIN(p) {
			fatal("-pin 必須是 4 到 12 位數字")
		}
		authMgr = auth.New(p)
	} else if *pin != "" {
		fatal("-pin 和 -no-auth 不能同時使用")
	}
	if (*certPath == "") != (*keyPath == "") {
		fatal("-cert 和 -key 必須一起指定")
	}
	tlsOn := *useTLS || *certPath != ""

	// ---- storage ----
	absDir, err := filepath.Abs(*dir)
	if err != nil {
		fatal("共享資料夾路徑無效：%v", err)
	}
	store, err := storage.Open(absDir)
	if err != nil {
		fatal("無法開啟共享資料夾 %s：%v", absDir, err)
	}
	defer store.Close()

	// ---- listener & addresses ----
	ln, err := net.Listen("tcp", net.JoinHostPort(*bind, strconv.Itoa(*port)))
	if err != nil {
		fatal("無法監聽連接埠 %d：%v\n可能已有其他程式在使用，請改用 -port 指定其他連接埠。", *port, err)
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port

	scheme := "http"
	if tlsOn {
		scheme = "https"
	}
	type link struct{ ip, iface string }
	var links []link
	if *bind != "" && *bind != "0.0.0.0" {
		links = append(links, link{*bind, ""})
	} else {
		for _, a := range netutil.LANAddrs() {
			links = append(links, link{a.IP, a.Iface})
		}
		if len(links) == 0 {
			links = append(links, link{"127.0.0.1", "本機"})
		}
	}
	urls := make([]string, len(links))
	ips := make([]string, len(links))
	for i, l := range links {
		urls[i] = fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(l.ip, strconv.Itoa(actualPort)))
		ips[i] = l.ip
	}

	// ---- TLS ----
	var fingerprint, certNote string
	if tlsOn {
		var cert tls.Certificate
		if *certPath != "" {
			cert, err = tlsutil.Load(*certPath, *keyPath)
			if err != nil {
				fatal("無法載入憑證：%v", err)
			}
			certNote = "自備憑證"
		} else {
			certDir, err := tlsutil.DefaultDir()
			if err != nil {
				fatal("找不到存放憑證的資料夾：%v", err)
			}
			var created bool
			cert, created, err = tlsutil.LoadOrCreate(certDir, ips)
			if err != nil {
				fatal("無法產生自簽憑證：%v", err)
			}
			certNote = "自簽憑證，沿用 " + certDir
			if created {
				certNote = "已產生新的自簽憑證，存於 " + certDir
			}
		}
		fingerprint = tlsutil.Fingerprint(cert)
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	}

	events := hub.New()
	defer events.Close()
	handler := server.New(store, server.Options{
		MaxUploadBytes: *maxMB << 20,
		MinFreeBytes:   *minFreeMB << 20,
		URLs:           urls,
		Version:        version,
		Auth:           authMgr,
		Secure:         tlsOn,
		Hub:            events,
	})
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// No read/write timeouts: large transfers can legitimately take a long time.
		ErrorLog: log.New(quietTLS{}, "", log.Ltime),
	}

	// ---- banner ----
	fmt.Printf("\n  SimpleFTP %s 已啟動\n\n", version)
	fmt.Printf("  共享資料夾：%s\n\n", absDir)
	fmt.Println("  在同一個區域網路的裝置上，用瀏覽器開啟：")
	for i, l := range links {
		mark := "  "
		if i == 0 {
			mark = "➜ "
		}
		if l.iface != "" {
			fmt.Printf("   %s%-30s（%s）\n", mark, urls[i], l.iface)
		} else {
			fmt.Printf("   %s%s\n", mark, urls[i])
		}
	}
	if authMgr != nil {
		fmt.Printf("\n  🔑 連線 PIN 碼：%s\n", spaced(authMgr.PIN()))
	}
	if tlsOn {
		fmt.Printf("\n  🔒 HTTPS（%s）\n", certNote)
		fmt.Println("     瀏覽器會警告憑證不受信任，確認下方指紋與瀏覽器顯示的相同後再繼續：")
		fmt.Printf("     SHA-256 %s\n", fingerprint)
	}
	if !*noQR {
		qrURL := server.PairingURL(urls[0], authMgr)
		if q, err := qrcode.New(qrURL, qrcode.Low); err == nil {
			if authMgr != nil {
				fmt.Println("\n  手機掃描 QR Code 即可連線（已包含 PIN，免輸入）：")
			} else {
				fmt.Println("\n  手機掃描 QR Code 即可連線：")
			}
			fmt.Println(q.ToSmallString(false))
		}
	}
	if authMgr == nil {
		fmt.Println("  ⚠ 已關閉 PIN 驗證：同一網路中的任何人都能存取共享資料夾。")
	} else {
		if *pin == "" {
			fmt.Println("  只把 PIN 碼或 QR Code 給你信任的人。重新啟動後 PIN 碼會改變。")
		} else {
			fmt.Println("  只把 PIN 碼或 QR Code 給你信任的人。")
		}
	}
	fmt.Println("  按 Ctrl+C 停止。")
	fmt.Println()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		log.Println("正在停止伺服器…")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		events.Close() // ends the pages' live connections, which Shutdown does not wait for
		srv.Shutdown(shutdownCtx)
	}()

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fatal("伺服器錯誤：%v", err)
	}
}

// spaced formats a PIN as "123 456" for easier reading.
func spaced(p string) string {
	if len(p) == 6 {
		return p[:3] + " " + p[3:]
	}
	return p
}

// quietTLS drops "TLS handshake error" lines, which browsers cause every time
// they reject the self-signed certificate, and passes other server errors on.
type quietTLS struct{}

func (quietTLS) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("TLS handshake error")) {
		return len(p), nil
	}
	return os.Stderr.Write(p)
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "錯誤："+format+"\n", args...)
	os.Exit(1)
}
