// Package pki 는 baton 사설 CA 와 서버 인증서 발급을 구현한다.
package pki

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

const (
	CACert     = "ca.pem"
	CAKey      = "ca.key"
	ServerCert = "server.crt"
	ServerKey  = "server.key"

	caValidity     = 10 * 365 * 24 * time.Hour
	serverValidity = 3 * 365 * 24 * time.Hour
)

func serial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
}

// pemFile 은 설치할 PEM 파일 하나다.
type pemFile struct {
	name string
	typ  string
	der  []byte
}

// installPair 는 파일들을 모두 임시 파일에 쓴 뒤 rename 으로 설치한다. 한 단계라도 실패하면
// 이미 설치한 것을 되돌리고(덮어쓴 기존 파일은 복원) 임시 파일을 지운다.
// overwrite 가 false 면 기존 파일이 있을 때 아무것도 쓰기 전에 실패한다.
func installPair(dir string, overwrite bool, files ...pemFile) (err error) {
	if !overwrite {
		names := make([]string, len(files))
		for i, f := range files {
			names[i] = f.name
		}
		if err := ensureAbsent(dir, names...); err != nil {
			return err
		}
	}
	tmps := make([]string, len(files))
	defer func() {
		for _, t := range tmps {
			if t != "" {
				os.Remove(t)
			}
		}
	}()
	for i, f := range files {
		t, err := os.CreateTemp(dir, "."+f.name+".tmp*") // 0600 으로 만들어진다
		if err != nil {
			return err
		}
		tmps[i] = t.Name()
		if err := pem.Encode(t, &pem.Block{Type: f.typ, Bytes: f.der}); err != nil {
			t.Close()
			return err
		}
		if err := t.Close(); err != nil {
			return err
		}
	}
	backups := make([]string, len(files))
	installed := make([]bool, len(files))
	rollback := func() {
		for i, f := range files {
			dst := filepath.Join(dir, f.name)
			if installed[i] {
				os.Remove(dst)
			}
			if backups[i] != "" {
				os.Rename(backups[i], dst)
			}
		}
	}
	for i, f := range files {
		dst := filepath.Join(dir, f.name)
		if _, err := os.Lstat(dst); err == nil {
			// 백업 이름은 임시 파일 생성으로 고유하게 잡는다. 빈 임시 파일 위로 rename 하므로
			// 대상이 이미 있어도 되는 rename(POSIX, Windows MoveFileEx REPLACE_EXISTING)에 기댄다.
			bf, err := os.CreateTemp(dir, "."+f.name+".bak*")
			if err != nil {
				rollback()
				return err
			}
			bf.Close()
			backups[i] = bf.Name()
			if err := os.Rename(dst, backups[i]); err != nil {
				os.Remove(backups[i])
				backups[i] = ""
				rollback()
				return err
			}
		}
		if err := os.Rename(tmps[i], dst); err != nil {
			rollback()
			return err
		}
		tmps[i] = ""
		installed[i] = true
	}
	for _, b := range backups {
		if b != "" {
			os.Remove(b)
		}
	}
	return nil
}

// ensureAbsent 는 파일이 하나라도 있으면 아무것도 쓰기 전에 실패한다(부분 쓰기 방지).
func ensureAbsent(dir string, names ...string) error {
	for _, n := range names {
		if _, err := os.Lstat(filepath.Join(dir, n)); err == nil {
			return fmt.Errorf("%s 가 이미 있다", filepath.Join(dir, n))
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func keyDER(key *ecdsa.PrivateKey) ([]byte, error) { return x509.MarshalPKCS8PrivateKey(key) }

// InitCA 는 ECDSA P-256 자체 서명 CA(10년)를 out 에 만든다. 이미 있으면 덮어쓰지 않고 실패한다.
func InitCA(out string, now time.Time) error {
	if err := ensureAbsent(out, CAKey, CACert); err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	sn, err := serial()
	if err != nil {
		return err
	}
	tpl := &x509.Certificate{
		SerialNumber:          sn,
		Subject:               pkix.Name{CommonName: "baton CA", Organization: []string{"baton"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(caValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	kd, err := keyDER(key)
	if err != nil {
		return err
	}
	return installPair(out, false, pemFile{CAKey, "PRIVATE KEY", kd}, pemFile{CACert, "CERTIFICATE", der})
}

func loadCA(dir string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cb, err := os.ReadFile(filepath.Join(dir, CACert))
	if err != nil {
		return nil, nil, err
	}
	kb, err := os.ReadFile(filepath.Join(dir, CAKey))
	if err != nil {
		return nil, nil, err
	}
	cp, _ := pem.Decode(cb)
	kp, _ := pem.Decode(kb)
	if cp == nil || kp == nil {
		return nil, nil, errors.New("CA PEM 을 해석할 수 없다")
	}
	cert, err := x509.ParseCertificate(cp.Bytes)
	if err != nil {
		return nil, nil, err
	}
	k, err := x509.ParsePKCS8PrivateKey(kp.Bytes)
	if err != nil {
		return nil, nil, err
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, errors.New("CA 키가 ECDSA 가 아니다")
	}
	return cert, ek, nil
}

// IssueServer 는 CA 로 서버 인증서(3년)를 발급해 out 에 server.crt/server.key(0600)로 쓴다.
// dns, ips 중 하나 이상이 필요하다. overwrite 가 false 면 기존 파일이 있을 때 실패한다.
func IssueServer(caDir string, dns, ips []string, out string, now time.Time, overwrite bool) error {
	if len(dns) == 0 && len(ips) == 0 {
		return errors.New("--dns 나 --ip 가 하나 이상 필요하다")
	}
	var ipAddrs []net.IP
	for _, s := range ips {
		ip := net.ParseIP(s)
		if ip == nil {
			return fmt.Errorf("IP 형식 오류: %q", s)
		}
		ipAddrs = append(ipAddrs, ip)
	}
	caCert, caKey, err := loadCA(caDir)
	if err != nil {
		return fmt.Errorf("CA 로드: %w", err)
	}
	if !overwrite {
		if err := ensureAbsent(out, ServerKey, ServerCert); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	sn, err := serial()
	if err != nil {
		return err
	}
	cn := "baton server"
	if len(dns) > 0 {
		cn = dns[0]
	}
	tpl := &x509.Certificate{
		SerialNumber: sn,
		Subject:      pkix.Name{CommonName: cn, Organization: []string{"baton"}},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(serverValidity),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dns,
		IPAddresses:  ipAddrs,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		return err
	}
	kd, err := keyDER(key)
	if err != nil {
		return err
	}
	return installPair(out, overwrite, pemFile{ServerKey, "PRIVATE KEY", kd}, pemFile{ServerCert, "CERTIFICATE", der})
}

// Fingerprint 는 CA 인증서 PEM 을 정규화하고 지문을 계산한다. PEM→DER→pem.Encode(LF, 64열)로 다시
// 인코딩한 바이트가 canonical 이고, hex 는 그 바이트의 SHA-256(소문자 64자)이다. 이것이 ca_sha256 이다
// (docs/DIST.md 3.1). CERTIFICATE 블록만 받는다: 인증서가 없거나, 다른 종류의 블록(개인 키 포함)이나
// PEM 밖의 잔여 바이트가 있거나, DER 이 인증서로 해석되지 않으면 오류다.
func Fingerprint(pemBytes []byte) (canonical []byte, hexSum string, err error) {
	rest := pemBytes
	n := 0
	for {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			break
		}
		if blk.Type != "CERTIFICATE" {
			return nil, "", fmt.Errorf("PEM 블록 종류가 CERTIFICATE 가 아니다: %q", blk.Type)
		}
		if _, err := x509.ParseCertificate(blk.Bytes); err != nil {
			return nil, "", fmt.Errorf("인증서 해석 실패: %w", err)
		}
		canonical = append(canonical, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: blk.Bytes})...)
		n++
	}
	if n == 0 {
		return nil, "", errors.New("PEM 인증서가 없다")
	}
	if len(bytes.TrimSpace(rest)) > 0 {
		return nil, "", errors.New("PEM 밖에 해석할 수 없는 바이트가 있다")
	}
	sum := sha256.Sum256(canonical)
	return canonical, hex.EncodeToString(sum[:]), nil
}
