package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"simpleftp/internal/client"
	"simpleftp/internal/mdns"
)

const defaultPort = "8000"

const usageText = `SimpleFTP：在區域網路內傳檔案

啟動主機：
  simpleftp [參數]                       分享資料夾，讓其他裝置用瀏覽器連線

連到其他主機：
  simpleftp discover                     找出區域網路上的主機
  simpleftp list [資料夾]                列出主機上的檔案
  simpleftp send <檔案...> [-to 資料夾]  把檔案傳到主機
  simpleftp get <檔案...> [-o 位置]      從主機下載檔案

「simpleftp <指令> -h」顯示該指令的參數。
`

// errUsage means the problem was already explained to the user.
var errUsage = errors.New("usage")

// runCLI runs a client command and returns the process's exit code.
func runCLI(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var err error
	switch args[0] {
	case "discover":
		err = cmdDiscover(ctx, args[1:])
	case "list", "ls":
		err = cmdList(ctx, args[1:])
	case "send":
		err = cmdSend(ctx, args[1:])
	case "get":
		err = cmdGet(ctx, args[1:])
	case "help":
		fmt.Print(usageText)
	default:
		fmt.Fprintf(os.Stderr, "錯誤：沒有「%s」這個指令\n\n%s", args[0], usageText)
		return 2
	}
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		return 2
	case ctx.Err() != nil:
		fmt.Fprintln(os.Stderr, "已中斷。")
		return 130
	}
	fmt.Fprintln(os.Stderr, "錯誤："+explain(err))
	return 1
}

// parseArgs parses flags wherever they are, unlike flag.Parse, which stops at
// the first file name.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, errUsage // flag has printed it
		}
		left := fs.Args()
		if len(left) == 0 {
			return rest, nil
		}
		if n := len(args) - len(left); n > 0 && args[n-1] == "--" {
			return append(rest, left...), nil // the rest are names, even with a dash
		}
		rest = append(rest, left[0])
		args = left[1:]
	}
}

func newFlags(name, usage string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "用法：simpleftp %s\n\n", usage)
		fs.PrintDefaults()
	}
	return fs
}

// ---- finding and logging in to a host ----

type hostFlags struct{ host, pin, fingerprint *string }

func addHostFlags(fs *flag.FlagSet) hostFlags {
	return hostFlags{
		host:        fs.String("host", "", "主機的名稱或網址，例如 192.168.1.10:8000（預設：自動尋找）"),
		pin:         fs.String("pin", "", "主機畫面上的 PIN 碼（也可以用環境變數 SIMPLEFTP_PIN；都沒有時會詢問）"),
		fingerprint: fs.String("fingerprint", "", "接受這個 SHA-256 指紋的自簽憑證（主機使用 -tls 時）"),
	}
}

func browse(ctx context.Context) ([]mdns.Host, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return mdns.Browse(ctx)
}

// hostURL turns what the user gave for -host into a URL. ok is false if it
// looks like the name of a host to search for.
func hostURL(s string) (u string, ok bool) {
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		scheme, rest, _ := strings.Cut(s, "://")
		rest, _, _ = strings.Cut(rest, "/") // copied from the browser, maybe with #pin=
		return scheme + "://" + withPort(rest), true
	}
	if strings.EqualFold(s, "localhost") || net.ParseIP(s) != nil {
		return "http://" + withPort(s), true
	}
	if strings.ContainsAny(s, " ()") {
		return "", false
	}
	if _, _, err := net.SplitHostPort(s); err == nil || strings.Contains(s, ".") {
		return "http://" + withPort(s), true
	}
	return "", false
}

func withPort(hostport string) string {
	if h, p, err := net.SplitHostPort(hostport); err == nil && p != "" {
		return net.JoinHostPort(h, p)
	}
	return net.JoinHostPort(strings.Trim(hostport, "[]"), defaultPort)
}

// findHost works out which host to use.
func findHost(ctx context.Context, want string) (string, error) {
	if want != "" {
		if u, ok := hostURL(want); ok {
			return u, nil
		}
	}
	fmt.Fprintln(os.Stderr, "正在尋找區域網路上的主機…")
	hosts, err := browse(ctx)
	if err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if want != "" {
		for _, h := range hosts {
			if strings.EqualFold(h.Instance, want) {
				hosts = []mdns.Host{h}
				want = ""
				break
			}
		}
		if want != "" {
			return "", fmt.Errorf("找不到名為「%s」的主機，可以改用 -host 指定主機畫面上的網址", want)
		}
	}
	switch len(hosts) {
	case 0:
		return "", errors.New("找不到主機。請確認主機已啟動，而且在同一個網路；有些網路會擋掉自動尋找，可以用 -host 指定主機畫面上的網址")
	case 1:
		fmt.Fprintf(os.Stderr, "找到主機：%s（%s）\n", hosts[0].Instance, hosts[0].URL())
		return hosts[0].URL(), nil
	}
	printHosts(os.Stderr, hosts)
	return "", errors.New("找到不只一台主機，請用 -host 指定名稱或網址")
}

// connect finds the host and logs in.
func (hf hostFlags) connect(ctx context.Context) (*client.Client, error) {
	base, err := findHost(ctx, *hf.host)
	if err != nil {
		return nil, err
	}
	c := client.New(base, *hf.fingerprint)
	need, err := c.AuthRequired(ctx)
	if err != nil {
		return nil, err
	}
	if !need {
		return c, nil
	}
	pin := *hf.pin
	if pin == "" {
		pin = os.Getenv("SIMPLEFTP_PIN")
	}
	if pin == "" {
		if !isTerminal(os.Stdin) {
			return nil, errors.New("需要 PIN 碼，請用 -pin 或環境變數 SIMPLEFTP_PIN 指定")
		}
		if pin, err = askPIN(ctx); err != nil {
			return nil, err
		}
	}
	// The host shows the PIN as "123 456".
	return c, c.Login(ctx, strings.ReplaceAll(pin, " ", ""))
}

func askPIN(ctx context.Context) (string, error) {
	fmt.Fprint(os.Stderr, "請輸入主機畫面上的 PIN 碼：")
	line := make(chan string, 1)
	go func() { // reading cannot be interrupted, so Ctrl+C is watched here
		s, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		line <- strings.TrimSpace(s)
	}()
	select {
	case s := <-line:
		if s == "" {
			return "", errors.New("沒有輸入 PIN 碼")
		}
		return s, nil
	case <-ctx.Done():
		fmt.Fprintln(os.Stderr)
		return "", ctx.Err()
	}
}

func logout(c *client.Client) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c.Logout(ctx)
}

// explain makes connection errors readable.
func explain(err error) string {
	var cert *client.CertError
	if errors.As(err, &cert) {
		return "主機的憑證不受信任。請比對主機畫面上的 SHA-256 指紋，相同的話加上這個參數再執行一次：\n  -fingerprint " + cert.Fingerprint
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return fmt.Sprintf("無法連線到主機（%v）。請確認主機已啟動、在同一個網路，而且防火牆已允許 SimpleFTP。", op.Err)
	}
	return printable(err.Error())
}

// printable keeps names and messages from the network from sending control
// codes to the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, s)
}

// ---- commands ----

func printHosts(w *os.File, hosts []mdns.Host) {
	for _, h := range hosts {
		note := ""
		if v := h.TXT["version"]; v != "" {
			note = "版本 " + v
		}
		if h.TXT["auth"] == "0" {
			note += "，不需要 PIN"
		}
		fmt.Fprintf(w, "  %s  %s  %s\n", printable(h.Instance), h.URL(), printable(strings.TrimPrefix(note, "，")))
	}
}

func cmdDiscover(ctx context.Context, args []string) error {
	fs := newFlags("discover", "discover")
	rest, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		fs.Usage()
		return errUsage
	}
	hosts, err := browse(ctx)
	if err != nil {
		return err
	}
	if len(hosts) == 0 {
		return errors.New("找不到主機。請確認主機已啟動，而且在同一個網路")
	}
	printHosts(os.Stdout, hosts)
	return nil
}

func cmdList(ctx context.Context, args []string) error {
	fs := newFlags("list", "list [資料夾] [參數]")
	hf := addHostFlags(fs)
	rest, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 1 {
		fs.Usage()
		return errUsage
	}
	dir := ""
	if len(rest) == 1 {
		dir = rest[0]
	}
	c, err := hf.connect(ctx)
	if err != nil {
		return err
	}
	defer logout(c)
	entries, err := c.List(ctx, dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		size, name := fmtSize(e.Size), printable(e.Name)
		if e.IsDir {
			size, name = "-", name+"/"
		}
		fmt.Printf("%10s  %s  %s\n", size, e.ModTime.Local().Format("2006-01-02 15:04"), name)
	}
	if len(entries) == 0 {
		fmt.Fprintln(os.Stderr, "（沒有檔案）")
	}
	return nil
}

func cmdSend(ctx context.Context, args []string) error {
	fs := newFlags("send", "send <檔案...> [參數]")
	hf := addHostFlags(fs)
	to := fs.String("to", "", "放到共享資料夾裡的哪個子資料夾（必須已存在）")
	rest, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		fs.Usage()
		return errUsage
	}
	files, err := expandFiles(rest)
	if err != nil {
		return err
	}
	c, err := hf.connect(ctx)
	if err != nil {
		return err
	}
	defer logout(c)
	for _, f := range files {
		p := newProgress(filepath.Base(f))
		res, err := c.Upload(ctx, f, *to, p.update)
		p.clear()
		if err != nil {
			fmt.Fprintf(os.Stderr, "✗ %s 沒有傳完。再執行一次相同的指令，會從中斷的地方繼續。\n", f)
			return err
		}
		note := ""
		if res.Resumed > 0 {
			note = fmt.Sprintf("，接續上次的 %s", fmtSize(res.Resumed))
		}
		if res.Name != filepath.Base(f) {
			note += "，存成 " + printable(res.Name)
		}
		fmt.Printf("✓ %s（%s%s）\n", filepath.Base(f), fmtSize(res.Size), note)
	}
	return nil
}

// expandFiles checks all files before anything is sent. It also expands
// wildcards, which Windows shells leave to the program.
func expandFiles(args []string) ([]string, error) {
	var files []string
	for _, a := range args {
		info, err := os.Stat(a)
		if err != nil {
			if m, _ := filepath.Glob(a); strings.ContainsAny(a, "*?[") && len(m) > 0 {
				for _, f := range m {
					if info, err := os.Stat(f); err == nil && info.Mode().IsRegular() {
						files = append(files, f)
					}
				}
				continue
			}
			return nil, fmt.Errorf("找不到檔案 %s", a)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("%s 是資料夾，目前只能傳檔案", a)
		}
		files = append(files, a)
	}
	if len(files) == 0 {
		return nil, errors.New("沒有符合的檔案")
	}
	return files, nil
}

func cmdGet(ctx context.Context, args []string) error {
	fs := newFlags("get", "get <主機上的檔案...> [參數]")
	hf := addHostFlags(fs)
	out := fs.String("o", ".", "存到這個資料夾；只下載一個檔案時也可以是新檔名")
	rest, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		fs.Usage()
		return errUsage
	}
	info, err := os.Stat(*out)
	toDir := err == nil && info.IsDir()
	if !toDir && len(rest) > 1 {
		return fmt.Errorf("資料夾 %s 不存在", *out)
	}
	c, err := hf.connect(ctx)
	if err != nil {
		return err
	}
	defer logout(c)
	for _, remote := range rest {
		name := path.Base(client.CleanRemote(remote))
		target := *out
		if toDir {
			if name == "." || !filepath.IsLocal(name) {
				return fmt.Errorf("檔名 %q 不能存在這台電腦上，請用 -o 指定檔名", name)
			}
			target = filepath.Join(*out, name)
		}
		p := newProgress(name)
		n, err := c.Download(ctx, remote, target, p.update)
		p.clear()
		if err != nil {
			return err
		}
		fmt.Printf("✓ %s（%s）\n", target, fmtSize(n))
	}
	return nil
}

// ---- output ----

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// progress is a status line that is rewritten in place. It shows nothing when
// the output goes to a file.
type progress struct {
	name  string
	on    bool
	start time.Time

	mu    sync.Mutex
	last  time.Time
	first int64 // already there when we started, so not part of the speed
	begun bool
	width int // of the line on screen
}

func newProgress(name string) *progress {
	return &progress{name: printable(name), on: isTerminal(os.Stderr), start: time.Now()}
}

func (p *progress) update(done, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.begun {
		p.begun, p.first = true, done
	}
	now := time.Now()
	if !p.on || total <= 0 || now.Sub(p.last) < 200*time.Millisecond {
		return
	}
	p.last = now
	speed := int64(float64(done-p.first) / max(now.Sub(p.start).Seconds(), 0.001))
	p.show(fmt.Sprintf("%3d%%  %s / %s  %s/s  %s", done*100/total, fmtSize(done), fmtSize(total), fmtSize(speed), shorten(p.name, 24)))
}

// show replaces the line. It pads with spaces instead of using an escape code
// to erase, as older Windows consoles print those codes.
func (p *progress) show(line string) {
	w := 0
	for _, r := range line {
		w++
		if r >= 0x1100 { // roughly: CJK and emoji take two columns
			w++
		}
	}
	fmt.Fprint(os.Stderr, "\r"+line+strings.Repeat(" ", max(p.width-w, 0)))
	p.width = w
}

func (p *progress) clear() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.width > 0 {
		p.show("")
		fmt.Fprint(os.Stderr, "\r")
	}
}

func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func fmtSize(n int64) string {
	const units = "KMGTPE"
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	f, i := float64(n)/1024, 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %cB", f, units[i])
}
