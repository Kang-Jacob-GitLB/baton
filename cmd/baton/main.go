// baton 은 서버(serve/admin/ca/cert)와 클라이언트(bridge/hook)를 한 바이너리로 묶는다.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"baton/internal/bridge"
	"baton/internal/console"
	"baton/internal/hook"
	"baton/internal/pki"
	"baton/internal/server"
	"baton/internal/store"
)

const usage = `사용법: baton <서브커맨드> [인자]
  serve   --db PATH --tls-dir DIR [--listen 127.0.0.1:7443] [--dist-dir DIR]
  admin   init|person add|token issue|token revoke|audit  (--db PATH)
  ca      init --out DIR | fingerprint --ca FILE
  cert    issue --ca DIR --dns a,b --ip 1.2.3.4 --out DIR [--force]
  bridge  (MCP stdio)
  hook    session-start|prompt|wait|pretool|session-end
  token   [--stdin]  (새 토큰을 에코 없이 입력받아 플러그인 설정에 저장. Claude Code 밖 터미널에서 실행)
          pair-start [--label L] | pair-wait [--timeout 9m]  (콘솔 승인으로 토큰 교체, TTY 불필요)
  version
`

// version·commit 은 빌드 때 -ldflags "-X main.version=<ver> -X main.commit=<짧은 커밋 해시>" 로 주입한다.
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	args := os.Args[2:]
	bridge.Version = version
	switch os.Args[1] {
	case "version":
		fmt.Printf("%s (%s)\n", version, commit)
	case "serve":
		os.Exit(runServe(args))
	case "admin":
		os.Exit(runAdmin(args))
	case "ca":
		os.Exit(runCA(args))
	case "cert":
		os.Exit(runCert(args))
	case "bridge":
		os.Exit(bridge.Main(args))
	case "hook":
		os.Exit(hook.Main(args))
	case "token":
		os.Exit(runToken(args))
	case "-h", "--help", "help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "알 수 없는 서브커맨드: %s\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
}

// parseArgs 는 플래그와 위치 인자를 섞어 쓸 수 있게 파싱하고 위치 인자를 돌려준다.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func fail(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "baton: "+format+"\n", a...)
	return 1
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	dbPath := fs.String("db", "", "SQLite DB 경로")
	tlsDir := fs.String("tls-dir", "", "server.crt/server.key 가 있는 디렉터리")
	listen := fs.String("listen", "127.0.0.1:7443", "리슨 주소(외부 인터페이스는 명시할 때만)")
	distDir := fs.String("dist-dir", "", "배포할 바이너리 디렉터리(<version>/baton-<os>-<arch>). 비우면 /dist/sha256 은 404")
	filesDir := fs.String("files-dir", "", "첨부 파일 저장 디렉터리(기본: DB 옆 files/, off 이면 파일 전송을 끈다)")
	filesMax := fs.Int64("files-max", 4<<30, "첨부 파일 서버 전체 보관 상한(바이트)")
	filesRetention := fs.Duration("files-retention", 30*24*time.Hour, "메시지에 단 첨부의 보존 기간(지나면 내용만 지운다)")
	filesLargeMax := fs.Int64("files-large-max", 50<<30, "대용량 첨부 서버 전체 상한(바이트, 올리는 중인 예약 포함)")
	filesLargeRetention := fs.Duration("files-large-retention", 168*time.Hour, "메시지에 단 대용량 첨부의 보존 기간(지나면 내용만 지운다)")
	noConsole := fs.Bool("no-console", false, "웹 콘솔 자산이 없는 빌드(-tags console 없이 빌드)로 서버를 띄우는 것을 허용한다(초대·재설정 링크가 404 가 된다)")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) > 0 || *dbPath == "" || *tlsDir == "" || *filesMax <= 0 || *filesRetention <= 0 || *filesLargeMax <= 0 || *filesLargeRetention <= 0 {
		fmt.Fprintln(os.Stderr, "사용법: baton serve --db PATH --tls-dir DIR [--listen 127.0.0.1:7443] [--dist-dir DIR] [--files-dir DIR|off] [--files-max BYTES] [--files-retention 720h] [--files-large-max BYTES] [--files-large-retention 168h]")
		return 2
	}
	if !console.Available && !*noConsole {
		return fail("이 바이너리에는 웹 콘솔이 없다(-tags console 없이 빌드). scripts/build-server.sh 로 빌드하거나, 콘솔 없이 띄우려면 --no-console 을 준다")
	}
	cert, err := tls.LoadX509KeyPair(*tlsDir+"/"+pki.ServerCert, *tlsDir+"/"+pki.ServerKey)
	if err != nil {
		return fail("TLS 로드: %v", err)
	}
	db, err := store.Open(*dbPath)
	if err != nil {
		return fail("DB 열기: %v", err)
	}
	defer db.Close()

	logger := log.New(os.Stderr, "baton: ", log.LstdFlags)
	if !console.Available {
		logger.Printf("경고: 웹 콘솔 없이 시작한다(--no-console). /console 정적 페이지와 초대·재설정·페어링 링크는 404 다")
	}
	if host, _, err := net.SplitHostPort(*listen); err != nil || !isLoopback(host) {
		logger.Printf("경고: 루프백이 아닌 주소 %s 에 바인드한다", *listen)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// ca.pem 이 있으면 /dist/ca.pem 으로 낸다(없으면 404). 정규화는 서버가 한다.
	caPEM, err := os.ReadFile(filepath.Join(*tlsDir, pki.CACert))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fail("CA 로드: %v", err)
	}
	switch *filesDir {
	case "":
		*filesDir = filepath.Join(filepath.Dir(*dbPath), "files")
	case "off":
		*filesDir = "" // 서버는 FilesDir 가 비면 첨부 API 를 404 files_disabled 로 닫는다
	}
	srv := server.New(server.Config{DB: db, Logger: logger, DistDir: *distDir, CAPEM: caPEM, Version: version, Commit: commit,
		FilesDir: *filesDir, FilesMax: *filesMax, FilesRetention: *filesRetention,
		FilesLargeMax: *filesLargeMax, FilesLargeRetention: *filesLargeRetention})
	if fp := srv.CAFingerprint(); fp != "" {
		logger.Printf("CA 지문(ca_sha256)=%s", fp)
	}
	if *distDir != "" {
		logger.Printf("dist 인덱스: %d개 파일", srv.DistFiles())
	}
	go srv.RunSweeper(ctx)
	hs := srv.HTTPServer(*listen)
	hs.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	hs.BaseContext = func(net.Listener) context.Context { return ctx }
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return fail("listen: %v", err)
	}
	logger.Printf("listening on %s", ln.Addr())
	errc := make(chan error, 1)
	go func() { errc <- hs.ServeTLS(ln, "", "") }()
	select {
	case err := <-errc:
		return fail("serve: %v", err)
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := hs.Shutdown(shut); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return fail("shutdown: %v", err)
	}
	return 0
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func runCA(args []string) int {
	fs := flag.NewFlagSet("ca", flag.ContinueOnError)
	out := fs.String("out", "", "CA 를 만들 디렉터리")
	caFile := fs.String("ca", "", "지문을 낼 ca.pem 파일(fingerprint)")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 1 && pos[0] == "fingerprint" && *caFile != "" {
		b, err := os.ReadFile(*caFile)
		if err != nil {
			return fail("ca fingerprint: %v", err)
		}
		_, sum, err := pki.Fingerprint(b)
		if err != nil {
			return fail("ca fingerprint: %v", err)
		}
		fmt.Println(sum)
		return 0
	}
	if len(pos) != 1 || pos[0] != "init" || *out == "" {
		fmt.Fprintln(os.Stderr, "사용법: baton ca init --out DIR | baton ca fingerprint --ca FILE")
		return 2
	}
	if err := pki.InitCA(*out, time.Now()); err != nil {
		return fail("ca init: %v", err)
	}
	fmt.Printf("CA 생성: %s/%s, %s/%s\n", *out, pki.CACert, *out, pki.CAKey)
	return 0
}

func runCert(args []string) int {
	fs := flag.NewFlagSet("cert", flag.ContinueOnError)
	caDir := fs.String("ca", "", "CA 디렉터리")
	dns := fs.String("dns", "", "DNS SAN(쉼표 구분)")
	ip := fs.String("ip", "", "IP SAN(쉼표 구분)")
	out := fs.String("out", "", "server.crt/server.key 출력 디렉터리")
	force := fs.Bool("force", false, "기존 server.crt/server.key 덮어쓰기")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 || pos[0] != "issue" || *caDir == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "사용법: baton cert issue --ca DIR --dns a,b --ip 1.2.3.4 --out DIR [--force]")
		return 2
	}
	if err := pki.IssueServer(*caDir, splitList(*dns), splitList(*ip), *out, time.Now(), *force); err != nil {
		return fail("cert issue: %v", err)
	}
	fmt.Printf("서버 인증서 발급: %s/%s, %s/%s\n", *out, pki.ServerCert, *out, pki.ServerKey)
	return 0
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
