//go:build !windows

package bridge

// markDownloaded 는 Windows 에서만 하는 일이다(인터넷 영역 표시).
func markDownloaded(string) {}
