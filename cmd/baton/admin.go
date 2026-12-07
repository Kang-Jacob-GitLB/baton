package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"baton/internal/store"
)

const adminUsage = `사용법: baton admin <명령> --db PATH
  init
  person add <id> [--admin] [--url URL]   (--admin 은 초대 없이 만든다. password set 으로 비밀번호를 정한다)
  person admin <id> on|off
  person disable <id> | person enable <id>   (퇴사자 처리: 토큰·세션·초대·비밀번호를 회수하고 발송·로그인·목록에서 뺀다. enable 은 접근을 복구하지 않는다: 다시 invite issue)
  password set <id>                      (관리자 계정 전용. 터미널에서 대화형으로 입력한다: 파이프·echo 로 넘기지 말 것. 비밀번호를 두 번 읽는다)
  invite issue <person> [--reset] [--url URL]   (--reset: 비밀번호 재설정 링크. 관리자 계정에는 발급하지 않는다)
  invite revoke <person>
  invite list
  token issue <person>
  token revoke <prefix>
  token revoke --all <person>            (계정 침해 대응: 토큰 전부·콘솔 세션·대기 초대를 회수하고 비밀번호를 지운다. 복구는 invite issue)
  audit [--limit N]
  session list --person P
  session end --person P | --name 정식이름
`

func runAdmin(args []string) int {
	fs := flag.NewFlagSet("admin", flag.ContinueOnError)
	dbPath := fs.String("db", "", "SQLite DB 경로")
	limit := fs.Int("limit", 50, "audit 출력 건수")
	person := fs.String("person", "", "session 명령 대상 사람")
	name := fs.String("name", "", "session end 대상 정식 세션 이름")
	asAdmin := fs.Bool("admin", false, "person add: 웹 콘솔 관리자로 추가")
	revokeAll := fs.Bool("all", false, "token revoke: 사람의 토큰 전부·콘솔 세션·대기 초대 회수와 비밀번호 삭제")
	asReset := fs.Bool("reset", false, "invite issue: 가입 초대 대신 비밀번호 재설정 링크를 발급")
	consoleURL := fs.String("url", os.Getenv("BATON_CONSOLE_URL"), "초대 링크의 서버 주소(예: https://host:7443). 기본은 환경변수 BATON_CONSOLE_URL")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return 2
	}
	if *dbPath == "" || len(pos) == 0 {
		fmt.Fprint(os.Stderr, adminUsage)
		return 2
	}
	db, err := store.Open(*dbPath)
	if err != nil {
		return fail("DB 열기: %v", err)
	}
	defer db.Close()

	cmd := strings.Join(pos[:min(len(pos), 2)], " ")
	rest := pos[min(len(pos), 2):]
	switch {
	case pos[0] == "init" && len(pos) == 1:
		err = db.Update(func(tx *store.Tx) error { return tx.Audit("cli", "admin.init", *dbPath, "", nil) })
		if err == nil {
			fmt.Printf("DB 준비 완료: %s (스키마 v%d)\n", *dbPath, store.SchemaVersion())
		}
	case cmd == "person add" && len(rest) == 1:
		var code string
		err = db.Update(func(tx *store.Tx) error {
			if err := tx.AddPerson(rest[0]); err != nil {
				return err
			}
			if *asAdmin {
				if err := tx.SetPersonAdmin(rest[0], true); err != nil {
					return err
				}
			}
			if err := tx.Audit("cli", "person.add", rest[0], "", map[string]bool{"admin": *asAdmin}); err != nil {
				return err
			}
			if *asAdmin { // 관리자는 토큰·초대를 쓰지 않는다: 비밀번호는 password set 으로만 정한다
				return nil
			}
			var err error
			code, err = issueInvite(tx, rest[0], store.InviteJoin)
			return err
		})
		if err == nil { // 출력은 커밋이 성공한 뒤에만 한다(롤백된 초대 링크를 보이지 않는다)
			fmt.Printf("사람 추가: %s\n", rest[0])
			if *asAdmin {
				fmt.Printf("관리자 계정은 초대를 만들지 않는다. 비밀번호를 정하라: baton admin password set %s --db %s\n", rest[0], *dbPath)
			} else {
				printInvite(rest[0], code, store.InviteJoin, *consoleURL, -1)
			}
		}
	case cmd == "person admin" && len(rest) == 2 && (rest[1] == "on" || rest[1] == "off"):
		on := rest[1] == "on"
		err = db.Update(func(tx *store.Tx) error {
			if err := tx.SetPersonAdmin(rest[0], on); err != nil {
				return err
			}
			detail := map[string]any{"admin": on}
			if on {
				// 관리자 계정은 토큰·초대·개인 세션을 쓰지 않는다: 토큰·Claude 세션·개인 콘솔 세션·대기 초대를 모두 회수하고
				// 개인 비밀번호도 지운다(관리자 비밀번호는 password set 으로 새로 정한다).
				tokens, _, err := tx.RevokeAllTokens(rest[0])
				if err != nil {
					return err
				}
				ended, err := tx.EndSessionsByPerson(rest[0])
				if err != nil {
					return err
				}
				console, err := tx.DeleteConsoleSessionsByPerson(rest[0])
				if err != nil {
					return err
				}
				own, err := tx.RevokeInvites(rest[0])
				if err != nil {
					return err
				}
				if err := tx.SetPassword(rest[0], ""); err != nil {
					return err
				}
				// 이미 관리자여도 다시 실행하면 열려 있던 관리 세션을 끊는다.
				adm, err := tx.DeleteAdminSessionsByPerson(rest[0])
				if err != nil {
					return err
				}
				// 관리자는 방 참여자가 될 수 없으니 이미 들어 있던 방에서 뺀다(방 기록을 읽을 수 있는 경로를 남기지 않는다).
				rooms, err := tx.RemoveFromAllRooms(rest[0])
				if err != nil {
					return err
				}
				for _, slug := range rooms {
					if err := tx.Audit("cli", "room.member_remove", slug, "", map[string]any{"person": rest[0], "via": "admin_on"}); err != nil {
						return err
					}
				}
				if len(rooms) > 0 {
					detail["rooms_removed"] = len(rooms)
				}
				detail["tokens_revoked"], detail["ended_sessions"], detail["console_sessions"] = tokens, len(ended), console
				detail["invites_revoked"], detail["admin_sessions"] = own, adm
			} else {
				// 권한을 회수하면 그 사람이 발급한 대기 초대와 그 사람 본인의 대기 초대로 다시 들어오지 못하게 한다.
				byMe, err := tx.RevokeInvitesCreatedBy(rest[0])
				if err != nil {
					return err
				}
				own, err := tx.RevokeInvites(rest[0])
				if err != nil {
					return err
				}
				detail["invites_revoked"] = byMe + own
				// 관리 세션을 끊고 관리자 비밀번호를 지운다(일반 사람이 되어 그 비밀번호로 로그인하지 못하게).
				adm, err := tx.DeleteAdminSessionsByPerson(rest[0])
				if err != nil {
					return err
				}
				if err := tx.SetPassword(rest[0], ""); err != nil {
					return err
				}
				detail["admin_sessions"] = adm
			}
			return tx.Audit("cli", "person.admin", rest[0], "", detail)
		})
		if err == nil {
			fmt.Printf("%s 관리자: %s\n", rest[0], rest[1])
		}
	case cmd == "person disable" && len(rest) == 1:
		var res store.DisableResult
		err = db.Update(func(tx *store.Tx) error {
			var err error
			if res, err = tx.DisablePerson(rest[0]); err != nil {
				return err
			}
			if err := tx.Audit("cli", "person.disable", rest[0], "", map[string]any{"revoked": res.Revoked, "ended_sessions": res.EndedSessions,
				"console_sessions": res.ConsoleSessions, "invites_revoked": res.InvitesRevoked}); err != nil {
				return err
			}
			for _, slug := range res.Rooms {
				if err := tx.Audit("cli", "room.member_remove", slug, "", map[string]any{"person": rest[0], "via": "disable"}); err != nil {
					return err
				}
			}
			return nil
		})
		if err == nil {
			fmt.Printf("%s 비활성화: 토큰 %d개 회수, 세션 %d개 종료, 콘솔 세션 %d개 삭제, 대기 초대 %d개 폐기, 비밀번호 삭제\n",
				rest[0], res.Revoked, res.EndedSessions, res.ConsoleSessions, res.InvitesRevoked)
		}
	case cmd == "person enable" && len(rest) == 1:
		err = db.Update(func(tx *store.Tx) error {
			if err := tx.EnablePerson(rest[0]); err != nil {
				return err
			}
			return tx.Audit("cli", "person.enable", rest[0], "", nil)
		})
		if err == nil {
			fmt.Printf("%s 활성화(토큰·비밀번호는 복구되지 않는다. 접근하려면 baton admin invite issue %s)\n", rest[0], rest[0])
		}
	case cmd == "invite issue" && len(rest) == 1:
		var code string
		kind := store.InviteJoin
		if *asReset {
			kind = store.InviteReset
		}
		activeTokens := -1
		err = db.Update(func(tx *store.Tx) error {
			if adm, err := tx.PersonAdmin(rest[0]); err != nil {
				return err
			} else if adm {
				return errors.New("관리자 계정에는 초대를 발급하지 않는다(비밀번호는 password set)")
			}
			var err error
			if code, err = issueInvite(tx, rest[0], kind); err != nil {
				return err
			}
			if kind == store.InviteReset {
				activeTokens, err = tx.ActiveTokenCount(rest[0])
			}
			return err
		})
		if err == nil {
			printInvite(rest[0], code, kind, *consoleURL, activeTokens)
		}
	case cmd == "password set" && len(rest) == 1:
		if err = setAdminPassword(db, rest[0], os.Stdin); err == nil { // 출력은 커밋이 성공한 뒤에만 한다
			fmt.Printf("%s 비밀번호를 설정했다\n", rest[0])
		}
	case cmd == "invite revoke" && len(rest) == 1:
		var n int
		err = db.Update(func(tx *store.Tx) error {
			var err error
			if n, err = tx.RevokeInvites(rest[0]); err != nil {
				return err
			}
			return tx.Audit("cli", "invite.revoke", rest[0], "", map[string]int{"revoked": n})
		})
		if err == nil {
			fmt.Printf("폐기한 대기 초대: %d개\n", n)
		}
	case cmd == "invite list" && len(rest) == 0:
		err = db.Update(func(tx *store.Tx) error {
			list, err := tx.ListInvites()
			for _, i := range list {
				fmt.Printf("%s\t%s\t%s\tcreated=%s\texpires=%s\n", i.Person, i.Kind, i.Status(tx.Now()),
					i.Created.Format("2006-01-02T15:04:05Z"), i.Expires.Format("2006-01-02T15:04:05Z"))
			}
			return err
		})
	case cmd == "token issue" && len(rest) == 1:
		var tok string
		err = db.Update(func(tx *store.Tx) error {
			if adm, err := tx.PersonAdmin(rest[0]); err != nil {
				return err
			} else if adm {
				return errors.New("관리자 계정에는 토큰을 발급하지 않는다(비밀번호는 password set)")
			}
			var err error
			if tok, err = tx.IssueToken(rest[0]); err != nil {
				return err
			}
			return tx.Audit("cli", "token.issue", rest[0], "", map[string]string{"prefix": tok[:len("btk_"+rest[0]+"_")+6]})
		})
		if err == nil {
			fmt.Println(tok) // 1회만 출력된다. 해시만 저장한다.
		}
	case cmd == "token revoke" && len(rest) == 1 && *revokeAll:
		var res store.DisableResult
		err = db.Update(func(tx *store.Tx) error {
			if ok, err := tx.PersonExists(rest[0]); err != nil {
				return err
			} else if !ok {
				return fmt.Errorf("사람 %q 이 없다: %w", rest[0], store.ErrNotFound)
			}
			if adm, err := tx.PersonAdmin(rest[0]); err != nil {
				return err
			} else if adm {
				return errors.New("관리자는 password set 으로 비밀번호를 바꾸고 관리 세션을 끊는다(token revoke --all 은 일반 사람 전용이다)")
			}
			var err error
			if res, err = tx.RevokeAllAccess(rest[0]); err != nil {
				return err
			}
			return tx.Audit("cli", "token.revoke", rest[0], "", map[string]any{"scope": "all", "revoked": res.Revoked, "ended_sessions": res.EndedSessions,
				"console_sessions": res.ConsoleSessions, "invites_revoked": res.InvitesRevoked, "password_cleared": true})
		})
		if err == nil {
			fmt.Printf("%s 전부 회수: 토큰 %d개, 세션 %d개 종료, 콘솔 세션 %d개, 대기 초대 %d개 폐기, 비밀번호 삭제(복구: baton admin invite issue %s)\n",
				rest[0], res.Revoked, res.EndedSessions, res.ConsoleSessions, res.InvitesRevoked, rest[0])
		}
	case cmd == "token revoke" && len(rest) == 1:
		err = db.Update(func(tx *store.Tx) error {
			tk, err := tx.RevokePrefix(rest[0])
			if err != nil {
				return err
			}
			invites, err := tx.RevokeInvites(tk.Person) // 대기 초대로 새 토큰을 받아 가지 못하게 한다
			if err != nil {
				return err
			}
			fmt.Printf("회수: %s (%s), 종료한 세션 %d개, 폐기한 대기 초대 %d개\n", tk.Prefix, tk.Person, tk.EndedSessions, invites)
			return tx.Audit("cli", "token.revoke", tk.Person, "", map[string]any{"prefix": tk.Prefix, "ended_sessions": tk.EndedSessions, "invites_revoked": invites})
		})
	case cmd == "session list" && len(rest) == 0 && *person != "":
		err = db.Update(func(tx *store.Tx) error {
			live, err := tx.LiveSessions(*person, "", "")
			for _, l := range live {
				fmt.Printf("%q\t%s\tlast_seen=%s\n", l.Name, l.State, l.LastSeen.Format("2006-01-02T15:04:05Z"))
			}
			return err
		})
	case cmd == "session end" && len(rest) == 0 && (*person != "") != (*name != ""):
		err = db.Update(func(tx *store.Tx) error {
			var ended []string
			if *person != "" {
				var err error
				if ended, err = tx.EndSessionsByPerson(*person); err != nil {
					return err
				}
			} else {
				if err := tx.EndSessionByName(*name); err != nil {
					return err
				}
				ended = []string{*name}
			}
			fmt.Printf("종료한 세션 %d개\n", len(ended))
			return tx.Audit("cli", "session.admin_end", *person+*name, "", map[string]any{"sessions": ended})
		})
	case pos[0] == "audit" && len(pos) == 1:
		var rows []store.AuditRow
		err = db.Update(func(tx *store.Tx) (err error) {
			rows, err = tx.ListAudit(*limit)
			return
		})
		for i := len(rows) - 1; i >= 0; i-- {
			r := rows[i]
			fmt.Printf("%s\t%q\t%q\t%q\t%q\t%q\n", r.At.Format("2006-01-02T15:04:05Z"), r.Actor, r.Action, r.Target, r.IP, r.Detail)
		}
	default:
		fmt.Fprint(os.Stderr, adminUsage)
		return 2
	}
	if err != nil {
		return fail("%v", err)
	}
	return 0
}

// issueInvite 는 초대 코드를 만들고 감사를 남긴다. 코드 평문은 호출자가 커밋 뒤에 printInvite 로 출력한다.
func issueInvite(tx *store.Tx, person, kind string) (string, error) {
	code, err := tx.CreateInviteKind(person, "cli", kind)
	if err != nil {
		return "", err
	}
	return code, tx.Audit("cli", "invite.create", person, "", map[string]string{"kind": kind})
}

// printInvite 는 초대 링크를 출력한다. 코드는 이 출력에서만 보인다(해시만 저장).
// activeTokens 는 재설정 링크 발급 시점의 활성 토큰 수다(가입 초대는 -1).
func printInvite(person, code, kind, baseURL string, activeTokens int) {
	base := strings.TrimRight(baseURL, "/")
	if base == "" {
		fmt.Fprintln(os.Stderr, "경고: --url 도 BATON_CONSOLE_URL 도 없어 상대 경로만 출력한다. 서버 주소를 앞에 붙여 전달하라")
	}
	if kind == store.InviteReset && activeTokens == 0 {
		fmt.Printf("재설정 링크(24시간, 1회용, %s 는 활성 토큰이 없어 링크만으로 재설정한다. 재설정 뒤 24시간 동안은 새 토큰을 발급할 수 없다):\n%s/console/reset#%s\n", person, base, code)
		return
	}
	if kind == store.InviteReset {
		fmt.Printf("재설정 링크(24시간, 1회용, %s 의 토큰은 유지된다. 본인의 플러그인 토큰이 필요하다):\n%s/console/reset#%s\n", person, base, code)
		return
	}
	fmt.Printf("초대 링크(24시간, 1회용, 사용하면 %s 의 기존 토큰이 모두 회수된다):\n%s/console/invite#%s\n", person, base, code)
}

// setAdminPassword 는 표준입력에서 비밀번호를 두 번 읽어 관리자 계정의 비밀번호로 정한다. 비밀번호는 argv·감사·출력에 남지 않는다.
// 터미널이면 입력을 숨기려 stty 를 시도한다(실패해도 계속한다).
func setAdminPassword(db *store.DB, id string, in *os.File) error {
	if fi, err := in.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		off := exec.Command("stty", "-echo")
		off.Stdin = in
		if off.Run() == nil {
			var once sync.Once
			restore := func() {
				once.Do(func() {
					on := exec.Command("stty", "echo")
					on.Stdin = in
					on.Run()
					fmt.Fprintln(os.Stderr)
				})
			}
			// Ctrl-C·종료 신호로 중단돼도 터미널 에코를 되돌린다.
			sig := make(chan os.Signal, 1)
			signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
			go func() {
				if _, ok := <-sig; ok {
					restore()
					os.Exit(130)
				}
			}()
			defer func() {
				signal.Stop(sig)
				close(sig)
				restore()
			}()
		}
	}
	rd := bufio.NewReader(in)
	readLine := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		line, err := rd.ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && line != "") {
			return "", errors.New("표준입력에서 비밀번호를 읽지 못했다")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	pw, err := readLine("새 비밀번호: ")
	if err != nil {
		return err
	}
	again, err := readLine("다시 한 번: ")
	if err != nil {
		return err
	}
	if pw != again {
		return errors.New("두 번 입력한 비밀번호가 다르다")
	}
	if err := store.CheckPassword(id, pw); err != nil {
		return err
	}
	hash, err := store.HashPassword(pw) // 트랜잭션 밖에서 계산한다
	if err != nil {
		return err
	}
	return db.Update(func(tx *store.Tx) error {
		if adm, err := tx.PersonAdmin(id); err != nil {
			return err
		} else if !adm {
			return fmt.Errorf("%q 은 관리자 계정이 아니다(관리자 계정에만 CLI 로 비밀번호를 정한다): %w", id, store.ErrNotFound)
		}
		if err := tx.SetPassword(id, hash); err != nil {
			return err
		}
		ended, err := tx.DeleteAdminSessionsByPerson(id) // 옛 비밀번호로 연 관리 세션은 끊는다
		if err != nil {
			return err
		}
		if err := tx.Audit("cli", "password.set", id, "", map[string]any{"via": "cli", "admin_sessions": ended}); err != nil {
			return err
		}
		return nil
	})
}
