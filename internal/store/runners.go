package store

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// RunnerCount 는 러너 캐릭터 종류 수다. 번호는 0..RunnerCount-1 이고 한 번호는 한 사람만 가진다.
const RunnerCount = 36

var (
	// ErrRunnerTaken 은 이미 다른 사람이 쓰는 러너 번호를 고르려 할 때의 오류다.
	ErrRunnerTaken = errors.New("이미 다른 사람이 쓰는 러너 번호다")
	// ErrRunnerRange 는 러너 번호가 0..RunnerCount-1 이 아닐 때의 오류다.
	ErrRunnerRange = fmt.Errorf("러너 번호는 0~%d 여야 한다", RunnerCount-1)
)

// PersonRunner 는 사람의 러너 번호를 돌려준다. 번호가 없거나 사람이 없으면 ok=false.
func (t *Tx) PersonRunner(id string) (n int, ok bool, err error) {
	var v sql.NullInt64
	err = t.tx.QueryRow(`SELECT runner FROM persons WHERE id=?`, id).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return int(v.Int64), v.Valid, nil
}

// Runners 는 러너 번호가 있는 모든 사람의 번호다(세션이 없는 사람 포함). 비활성·관리자는 번호를 갖지 않는다(반납·정리).
func (t *Tx) Runners() (map[string]int, error) {
	rows, err := t.tx.Query(`SELECT id, runner FROM persons WHERE runner IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// TakenRunners 는 쓰이는 러너 번호를 오름차순으로 돌려준다(누가 쓰는지는 담지 않는다).
func (t *Tx) TakenRunners() ([]int, error) {
	rows, err := t.tx.Query(`SELECT runner FROM persons WHERE runner IS NOT NULL ORDER BY runner`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int{}
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// SetRunner 는 사람의 러너 번호를 정한다. 범위 밖이면 ErrRunnerRange, 남이 쓰면 ErrRunnerTaken, 없는 사람이면 ErrNotFound.
// 같은 번호를 다시 정하면 아무것도 바뀌지 않고 성공한다. 이전 번호는 풀려 다른 사람이 고를 수 있다.
func (t *Tx) SetRunner(id string, n int) error {
	if n < 0 || n >= RunnerCount {
		return ErrRunnerRange
	}
	r, err := t.tx.Exec(`UPDATE persons SET runner=? WHERE id=?`, n, id)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return ErrRunnerTaken
		}
		return err
	}
	if c, _ := r.RowsAffected(); c == 0 {
		return fmt.Errorf("사람 %q 이 없다: %w", id, ErrNotFound)
	}
	return nil
}

// AssignRandomRunner 는 번호가 없는 사람에게 남은 번호 중 하나를 무작위로 준다. 이미 있으면 그대로 두고,
// 남은 번호가 없으면 NULL 로 둔다.
func (t *Tx) AssignRandomRunner(id string) error {
	if _, has, err := t.PersonRunner(id); err != nil || has {
		return err
	}
	taken, err := t.TakenRunners()
	if err != nil {
		return err
	}
	used := map[int]bool{}
	for _, n := range taken {
		used[n] = true
	}
	var free []int
	for n := 0; n < RunnerCount; n++ {
		if !used[n] {
			free = append(free, n)
		}
	}
	if len(free) == 0 {
		return nil
	}
	k, err := rand.Int(rand.Reader, big.NewInt(int64(len(free))))
	if err != nil {
		return err
	}
	return t.SetRunner(id, free[k.Int64()])
}
