package main

import (
	"fmt"
	"path/filepath"
	"strings"
)

// config 는 런처 입력이다(10.2). 우선순위는 인자 > BATON_* > CLAUDE_PLUGIN_OPTION_* > 기본값이다.
type config struct {
	root, data, server, caSHA string
}

// launcherFlags 는 `launcher check|reinstall` 의 --data --server --ca-sha256 이다.
// 빈 값은 "지정 안 함"으로 본다(doctor 가 미설정 userConfig 를 빈 문자열로 넘길 수 있다).
type launcherFlags struct {
	data, server, caSHA string
}

func parseLauncherFlags(args []string) (launcherFlags, error) {
	var f launcherFlags
	for i := 0; i < len(args); i++ {
		name, val, hasVal := strings.Cut(args[i], "=")
		var dst *string
		switch name {
		case "--data":
			dst = &f.data
		case "--server":
			dst = &f.server
		case "--ca-sha256":
			dst = &f.caSHA
		default:
			return f, fmt.Errorf("알 수 없는 인자 %q", args[i])
		}
		if !hasVal {
			if i+1 >= len(args) {
				return f, fmt.Errorf("%s 값이 없음", name)
			}
			i++
			val = args[i]
		}
		*dst = val
	}
	return f, nil
}

// asciiSpace 는 ca_sha256 정규화가 자르는 공백이다. 3개 구현(sh·Go 런처·본 바이너리)이 같은 집합을 쓴다.
const asciiSpace = " \t\r\n\v\f"

func first(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func (a *app) config(f launcherFlags) config {
	root := a.getenv("CLAUDE_PLUGIN_ROOT")
	if root == "" && a.execPath != "" {
		// 런처는 ROOT/libexec/baton.exe 에 있다.
		root = filepath.Dir(filepath.Dir(a.execPath))
	}
	return config{
		root:   root,
		data:   first(f.data, a.getenv("BATON_DATA"), a.getenv("CLAUDE_PLUGIN_DATA")),
		server: strings.TrimRight(first(f.server, a.getenv("BATON_SERVER"), a.getenv("CLAUDE_PLUGIN_OPTION_SERVER_URL"), defaultServer), "/"),
		caSHA:  strings.ToLower(strings.Trim(first(f.caSHA, a.getenv("BATON_CA_SHA256"), a.getenv("CLAUDE_PLUGIN_OPTION_CA_SHA256")), asciiSpace)),
	}
}
