//go:build !console

package main

import "testing"

// 콘솔 자산이 없는 빌드는 --no-console 없이 serve 를 시작하지 않는다(TLS·DB 를 열기 전에 거부한다).
func TestServeRefusesWithoutConsole(t *testing.T) {
	if rc := runServe([]string{"--db", t.TempDir() + "/m.db", "--tls-dir", t.TempDir()}); rc == 0 {
		t.Fatal("콘솔 없는 빌드가 --no-console 없이 시작됐다")
	}
}
