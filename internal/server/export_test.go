package server

import "time"

// SetHashHook 은 외부 시험 패키지가 비밀번호 해시 구간에 끼어들게 한다.
func (s *Server) SetHashHook(f func()) { s.hashHook = f }

// SetUploadRateCheck 는 느린 업로드 검사 주기를 시험용으로 바꾸고 되돌리는 함수를 돌려준다.
func SetUploadRateCheck(d time.Duration) func() {
	old := uploadRateCheck
	uploadRateCheck = d
	return func() { uploadRateCheck = old }
}
