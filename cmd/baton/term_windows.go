//go:build windows

package main

import (
	"bufio"
	"os"
	"os/signal"
	"strings"

	"golang.org/x/sys/windows"
)

func isTerminal(f *os.File) bool {
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) == nil
}

// readSecret 은 콘솔 에코를 끄고 한 줄을 읽는다.
func readSecret(f *os.File) (string, error) {
	h := windows.Handle(f.Fd())
	var old uint32
	if err := windows.GetConsoleMode(h, &old); err != nil {
		return "", err
	}
	if err := windows.SetConsoleMode(h, old&^windows.ENABLE_ECHO_INPUT); err != nil {
		return "", err
	}
	restore := func() { _ = windows.SetConsoleMode(h, old) }
	defer restore()
	// 콘솔 모드는 프로세스가 죽어도 남으므로 Ctrl-C 로 끊겨도 되돌린다.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	defer signal.Stop(sig)
	go func() {
		if _, ok := <-sig; ok {
			restore()
			os.Stderr.WriteString("\n")
			os.Exit(130)
		}
	}()
	s, err := bufio.NewReader(f).ReadString('\n')
	if err != nil && s == "" {
		return "", err
	}
	return strings.TrimRight(s, "\r\n"), nil
}
