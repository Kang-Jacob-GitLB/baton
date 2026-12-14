package server

import (
	"os"
	"time"
)

// SetHashHook 은 외부 시험 패키지가 비밀번호 해시 구간에 끼어들게 한다.
func (s *Server) SetHashHook(f func()) { s.hashHook = f }

// SetUploadRateCheck 는 느린 업로드 검사 주기를 시험용으로 바꾸고 되돌리는 함수를 돌려준다.
func SetUploadRateCheck(d time.Duration) func() {
	old := uploadRateCheck
	uploadRateCheck = d
	return func() { uploadRateCheck = old }
}

// SetLargeLimits 는 대용량 첨부의 조각 크기·파일 상한·사람당 상한을 시험용으로 바꾸고 되돌리는 함수를 돌려준다.
func SetLargeLimits(chunk, file, person int64) func() {
	oc, of, op := largeChunkSize, maxLargeSize, maxLargePerPerson
	largeChunkSize, maxLargeSize, maxLargePerPerson = chunk, file, person
	return func() { largeChunkSize, maxLargeSize, maxLargePerPerson = oc, of, op }
}

// SetDLPWindow 는 완료 때 DLP 창과 겹침 크기를 시험용으로 바꾼다.
func SetDLPWindow(window, overlap int) func() {
	ow, oo := dlpWindow, dlpOverlap
	dlpWindow, dlpOverlap = window, overlap
	return func() { dlpWindow, dlpOverlap = ow, oo }
}

// SetDiskFree 는 디스크 여유 조회를 시험용으로 바꾼다(ok=false 면 검사를 건너뛴다).
func SetDiskFree(f func(string) (uint64, bool)) func() {
	old := diskFreeFn
	diskFreeFn = f
	return func() { diskFreeFn = old }
}

// SetDownloadExtend 는 대용량 내려받기의 쓰기 기한 연장 시간을 시험용으로 바꾼다.
func SetDownloadExtend(d time.Duration) func() {
	old := downloadExtend
	downloadExtend = d
	return func() { downloadExtend = old }
}

// SetLargeDownloadLimits 는 대용량 내려받기 동시 처리 한도(사람당, 서버 전체)를 시험용으로 바꾼다.
func SetLargeDownloadLimits(person, total int) func() {
	old := largeDLLimits
	largeDLLimits = [2]int{person, total}
	return func() { largeDLLimits = old }
}

// SetChunkHook 은 조각 본문을 읽기 직전에 부를 함수를 정한다.
func (s *Server) SetChunkHook(f func(id string)) { s.chunkHook = f }

// SetAllocPart 는 조각 파일 공간 확보 방식을 시험용으로 바꾼다.
func SetAllocPart(f func(*os.File, int64) (bool, error)) func() {
	old := allocPartFn
	allocPartFn = f
	return func() { allocPartFn = old }
}

// SetLargeDownloadMax 는 /v1 세션 대용량 내려받기의 요청당 상한 시간을 시험용으로 바꾼다.
func SetLargeDownloadMax(d time.Duration) func() {
	old := largeDownloadMax
	largeDownloadMax = d
	return func() { largeDownloadMax = old }
}
