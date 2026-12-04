//go:build linux || darwin

package main

import (
	"bufio"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), ioctlReadTermios)
	return err == nil
}

// readSecret 은 에코를 끄고 한 줄을 읽는다. Ctrl-C 로 끊겨도 터미널 설정을 되돌린다.
func readSecret(f *os.File) (string, error) {
	fd := int(f.Fd())
	old, err := unix.IoctlGetTermios(fd, ioctlReadTermios)
	if err != nil {
		return "", err
	}
	noecho := *old
	noecho.Lflag &^= unix.ECHO
	if err := unix.IoctlSetTermios(fd, ioctlWriteTermios, &noecho); err != nil {
		return "", err
	}
	restore := func() { _ = unix.IoctlSetTermios(fd, ioctlWriteTermios, old) }
	defer restore()
	// 종료 신호(Ctrl-C·TERM·HUP·QUIT)에도 되돌린다. Ctrl-Z(SIGTSTP)는 읽는 동안 무시한다: 멈췄다가 fg 로 돌아오면 에코가 켜진 채 입력을 받게 된다.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	signal.Ignore(syscall.SIGTSTP)
	defer signal.Reset(syscall.SIGTSTP)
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
