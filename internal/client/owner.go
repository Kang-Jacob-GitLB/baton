package client

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ownerFile 은 이 PC 가 쓰는 토큰의 소유자(사람 id)를 적어 두는 DATA 안의 파일이다(0600). 토큰은 담지 않는다.
// `claude plugin configure --json` 은 sensitive 값인 token 을 "" 로 마스킹해 내므로, PC 연결(pair)의 사람 힌트는
// 설정 조회가 아니라 이 파일에서 읽는다. 한계: 무인증 start 의 힌트라 공격자가 PC 를 가장하면 소용없다.
// 막는 것은 다른 사람이 자기 계정으로 "대신 승인"해 PC 가 엉뚱한 계정에 묶이는 사고다.
const ownerFile = "owner"

var ownerRe = regexp.MustCompile(`^btk_([a-z][a-z0-9]{1,15})_`)

// OwnerOf 는 토큰의 btk_<id>_ 접두에서 사람 id 만 꺼낸다(형식이 아니면 "").
func OwnerOf(token string) string {
	if m := ownerRe.FindStringSubmatch(token); m != nil {
		return m[1]
	}
	return ""
}

var personRe = regexp.MustCompile(`^[a-z][a-z0-9]{1,15}$`)

// LoadOwner 는 DATA/owner 의 사람 id 를 읽는다. 없거나 형식이 틀리면 "".
func LoadOwner(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dataDir, ownerFile))
	if err != nil {
		return ""
	}
	if id := strings.TrimSpace(string(b)); personRe.MatchString(id) {
		return id
	}
	return ""
}

// SaveOwner 는 사람 id 를 DATA/owner 에 쓴다(같은 값이면 쓰지 않는다).
func SaveOwner(dataDir, person string) error {
	if dataDir == "" || !personRe.MatchString(person) || LoadOwner(dataDir) == person {
		return nil
	}
	return WriteFile0600(filepath.Join(dataDir, ownerFile), []byte(person+"\n"))
}

// recordOwner 는 서버가 이 클라이언트의 토큰을 받아들였을 때 소유자를 남긴다(실패해도 본 동작에 영향 없다).
func (c *Client) recordOwner() {
	if id := OwnerOf(c.cfg.Token); id != "" {
		_ = SaveOwner(c.cfg.DataDir, id)
	}
}
