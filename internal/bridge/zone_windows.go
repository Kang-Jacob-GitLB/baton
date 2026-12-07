//go:build windows

package bridge

import "os"

// markDownloaded 는 저장한 파일에 인터넷 영역 표시(Mark of the Web)를 단다. 실패해도 저장은 유지한다.
func markDownloaded(path string) {
	_ = os.WriteFile(path+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0o600)
}
