package server_test

import (
	"os"
	"testing"

	"baton/internal/store"
)

// 시험 속도를 위해 PBKDF2 반복 횟수를 낮춘다(운영 기본값 600000 은 store 시험이 형식으로 확인한다).
func TestMain(m *testing.M) {
	store.PasswordIterations = 1000
	os.Exit(m.Run())
}
