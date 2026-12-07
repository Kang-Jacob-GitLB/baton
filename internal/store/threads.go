package store

import "strings"

// ThreadSummary 는 콘솔 스레드 목록의 한 줄이다. 방 글은 들어가지 않는다.
type ThreadSummary struct {
	ThreadID     string
	Subject      string // 스레드 원글(가장 작은 seq)의 제목
	Participants []string
	Count        int
	Unread       int
	Frozen       bool
	Last         Message          // Text 는 당사자 글일 때만 채운다
	LastRecv     []RecipientState // 마지막 글의 수신 행
	LastParty    bool             // 조회한 사람이 마지막 글의 당사자인가
}

// threadDriveMax 는 mine 목록이 내 글 후보 집합(IN)으로 시작하는 상한이다. 넘으면 seq 내림차순 훑기로 한다.
const threadDriveMax = 5000

// ThreadSummaries 는 스레드를 마지막 글 seq 내림차순으로 돌려준다(limit 건, 더 있는지는 호출자가 limit+1 로 판단).
// mine 이 true 이면 person 이 당사자(발신·수신)인 글만 세고 box(in|out|all)로 스레드를 거른다.
// mine 이 false 이면 팀 전체(system 제외)이고 filter(사람)·q(세션 이름 부분 일치)를 TeamEnvelopes 와 같게 적용한다.
// 쿼리 수는 쪽 크기와 무관하게 상수다.
func (t *Tx) ThreadSummaries(person string, mine bool, box, filter, q string, before int64, limit int) ([]ThreadSummary, error) {
	// vis 는 별칭 a 의 글이 이 목록에 들어가는지의 조건(과 인자)이다.
	vis := func(a string) (string, []any) {
		w, args := a+`.room_id=0`, []any{}
		if mine {
			w += ` AND ((` + a + `.from_person=? AND ` + a + `.from_sid>0) OR EXISTS(SELECT 1 FROM recipients r WHERE r.message_id=` + a + `.id AND r.person=?))`
			return w, append(args, person, person)
		}
		w += ` AND ` + a + `.kind<>'system'`
		if filter != "" {
			w += ` AND (` + a + `.from_person=? OR EXISTS(SELECT 1 FROM recipients r WHERE r.message_id=` + a + `.id AND r.person=?))`
			args = append(args, filter, filter)
		}
		if q != "" {
			w += ` AND (instr(lower(` + a + `.from_session), lower(?))>0 OR EXISTS(SELECT 1 FROM recipients r WHERE r.message_id=` + a + `.id AND instr(lower(r.session_name), lower(?))>0))`
			args = append(args, q, q)
		}
		return w, args
	}
	if before <= 0 {
		before = 1<<62 - 1
	}
	// 마지막 글 seq 내림차순으로 훑으며(seq 기본키 순) "같은 스레드에 더 새로운 보이는 글이 없는" 글만 고른다. limit 개가 모이면 멈추므로
	// 비용은 messages 전체가 아니라 쪽 크기에 비례한다(더 새로운 글 확인은 messages_thread 인덱스).
	var args []any
	var where string
	// 글이 적은 사람은 내 글만 후보로 삼아 전체 표를 훑지 않는다. 많은 사람은 seq 순 훑기가 limit 개에서 멈추므로 더 싸다.
	driven := false
	if mine {
		var mineN int
		if err := t.tx.QueryRow(`SELECT (SELECT COUNT(*) FROM (SELECT 1 FROM recipients WHERE person=? LIMIT ?)) + (SELECT COUNT(*) FROM (SELECT 1 FROM messages WHERE from_person=? AND from_sid>0 LIMIT ?))`, person, threadDriveMax, person, threadDriveMax).Scan(&mineN); err != nil {
			return nil, err
		}
		driven = mineN < threadDriveMax
	}
	if driven {
		where = `m.seq IN (SELECT seq FROM messages WHERE from_person=? AND from_sid>0 UNION SELECT x.seq FROM recipients r JOIN messages x ON x.id=r.message_id WHERE r.person=?) AND `
		args = append(args, person, person)
	}
	vm, va := vis("m")
	where += vm + ` AND m.seq<?`
	args = append(append(args, va...), before)
	if mine && box == "in" {
		where += ` AND EXISTS(SELECT 1 FROM messages b JOIN recipients r ON r.message_id=b.id WHERE b.thread_id=m.thread_id AND b.room_id=0 AND r.person=? AND NOT (b.from_person=? AND b.from_sid>0))`
		args = append(args, person, person)
	} else if mine && box == "out" {
		where += ` AND EXISTS(SELECT 1 FROM messages b WHERE b.thread_id=m.thread_id AND b.room_id=0 AND b.from_person=? AND b.from_sid>0)`
		args = append(args, person)
	}
	v2, a2 := vis("m2")
	where += ` AND NOT EXISTS(SELECT 1 FROM messages m2 WHERE m2.thread_id=m.thread_id AND m2.seq>m.seq AND ` + v2 + `)`
	args = append(append(args, a2...), limit)
	rows, err := t.tx.Query(`SELECT m.thread_id, m.seq FROM messages m WHERE `+where+` ORDER BY m.seq DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	var out []ThreadSummary
	var lastSeqs []int64
	idx := map[string]int{}
	for rows.Next() {
		var s ThreadSummary
		var seq int64
		if err := rows.Scan(&s.ThreadID, &seq); err != nil {
			rows.Close()
			return nil, err
		}
		idx[s.ThreadID] = len(out)
		out = append(out, s)
		lastSeqs = append(lastSeqs, seq)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	tids := make([]any, len(out))
	for i, s := range out {
		tids[i] = s.ThreadID
	}
	inT := `(` + strings.TrimSuffix(strings.Repeat("?,", len(tids)), ",") + `)`

	// 글 수(이 목록에 들어가는 글만).
	va2, vaargs := vis("a")
	crows, err := t.tx.Query(`SELECT a.thread_id, COUNT(*) FROM messages a WHERE a.thread_id IN `+inT+` AND `+va2+` GROUP BY a.thread_id`, append(append([]any{}, tids...), vaargs...)...)
	if err != nil {
		return nil, err
	}
	for crows.Next() {
		var tid string
		var n int
		if err := crows.Scan(&tid, &n); err != nil {
			crows.Close()
			return nil, err
		}
		out[idx[tid]].Count = n
	}
	crows.Close()
	if err := crows.Err(); err != nil {
		return nil, err
	}

	// 마지막 글(본문 포함)과 스레드 동결 여부.
	seqArgs := make([]any, len(lastSeqs))
	for i, s := range lastSeqs {
		seqArgs[i] = s
	}
	lrows, err := t.tx.Query(`SELECT `+msgCols+`, COALESCE(th.frozen,0) FROM messages m LEFT JOIN threads th ON th.thread_id=m.thread_id WHERE m.seq IN (`+
		strings.TrimSuffix(strings.Repeat("?,", len(seqArgs)), ",")+`)`, seqArgs...)
	if err != nil {
		return nil, err
	}
	for lrows.Next() {
		m, frozen, err := scanMessageFrozen(lrows)
		if err != nil {
			lrows.Close()
			return nil, err
		}
		i := idx[m.ThreadID]
		out[i].Last, out[i].Frozen = m, frozen
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return nil, err
	}

	// 마지막 글의 수신 행.
	ids := make([]any, 0, len(out))
	byID := map[string]int{}
	for i := range out {
		ids = append(ids, out[i].Last.ID)
		byID[out[i].Last.ID] = i
	}
	rrows, err := t.tx.Query(`SELECT message_id, session_name, person, delivered_at, read_at, read_via, acked_at, dlq_reason FROM recipients WHERE message_id IN (`+
		strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`) ORDER BY rowid`, ids...)
	if err != nil {
		return nil, err
	}
	for rrows.Next() {
		var id string
		var r RecipientState
		var d, rd, a int64
		if err := rrows.Scan(&id, &r.Session, &r.Person, &d, &rd, &r.ReadVia, &a, &r.DLQReason); err != nil {
			rrows.Close()
			return nil, err
		}
		r.DeliveredAt, r.ReadAt, r.AckedAt = fromTS(d), fromTS(rd), fromTS(a)
		i := byID[id]
		out[i].LastRecv = append(out[i].LastRecv, r)
		if r.Person == person {
			out[i].LastParty = true
		}
	}
	rrows.Close()
	if err := rrows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Last.FromPerson == person && out[i].Last.FromSID > 0 {
			out[i].LastParty = true
		}
		if !out[i].LastParty {
			out[i].Last.Text = "" // 당사자가 아닌 글의 본문은 절대 내보내지 않는다
		}
	}

	// 원글 제목과 참여 사람(발신·수신 사람 id, system 발신 제외).
	srows, err := t.tx.Query(`SELECT thread_id, subject FROM messages WHERE seq IN (SELECT MIN(seq) FROM messages WHERE thread_id IN `+inT+` AND room_id=0 GROUP BY thread_id)`, tids...)
	if err != nil {
		return nil, err
	}
	for srows.Next() {
		var tid, subj string
		if err := srows.Scan(&tid, &subj); err != nil {
			srows.Close()
			return nil, err
		}
		out[idx[tid]].Subject = subj
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		return nil, err
	}
	prows, err := t.tx.Query(`SELECT thread_id, p FROM (
			SELECT thread_id, from_person AS p FROM messages WHERE thread_id IN `+inT+` AND room_id=0 AND from_sid>0
			UNION
			SELECT m.thread_id, r.person FROM recipients r JOIN messages m ON m.id=r.message_id WHERE m.thread_id IN `+inT+` AND m.room_id=0
		) ORDER BY thread_id, p`, append(append([]any{}, tids...), tids...)...)
	if err != nil {
		return nil, err
	}
	for prows.Next() {
		var tid, p string
		if err := prows.Scan(&tid, &p); err != nil {
			prows.Close()
			return nil, err
		}
		i := idx[tid]
		out[i].Participants = append(out[i].Participants, p)
	}
	prows.Close()
	if err := prows.Err(); err != nil {
		return nil, err
	}

	// 안 읽음: 내가 받은 행(내가 보낸 글 제외) 중 read_at·acked_at 이 모두 빈 행이 있는 글의 수(콘솔 isUnread 와 같은 기준).
	if mine {
		urows, err := t.tx.Query(`SELECT m.thread_id, COUNT(DISTINCT m.id) FROM recipients r JOIN messages m ON m.id=r.message_id
			WHERE r.person=? AND r.read_at=0 AND r.acked_at=0 AND m.room_id=0 AND NOT (m.from_person=? AND m.from_sid>0) AND m.thread_id IN `+inT+` GROUP BY m.thread_id`,
			append([]any{person, person}, tids...)...)
		if err != nil {
			return nil, err
		}
		for urows.Next() {
			var tid string
			var n int
			if err := urows.Scan(&tid, &n); err != nil {
				urows.Close()
				return nil, err
			}
			out[idx[tid]].Unread = n
		}
		urows.Close()
		if err := urows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// MarkThreadReadByPerson 은 스레드에서 사람이 받은 안 읽은 행(방 글·내가 보낸 글 제외)을 모두 읽음으로 기록하고 행 수를 돌려준다.
// MarkReadByPerson 과 같은 범위다: Claude 세션 행도 찍으므로 콘솔에서 읽은 글은 그 세션을 깨우지 않고 반송 알림도 없다.
// `<사람>.console` 행은 delivered_at 도 함께 기록한다.
func (t *Tx) MarkThreadReadByPerson(threadID, person, via string) (int, error) {
	r, err := t.tx.Exec(`UPDATE recipients SET read_at=?, read_via=?,
			delivered_at=CASE WHEN session_name=? AND delivered_at=0 THEN ? ELSE delivered_at END
		WHERE person=? AND read_at=0 AND message_id IN
			(SELECT id FROM messages WHERE thread_id=? AND room_id=0 AND NOT (from_person=? AND from_sid>0))`,
		ts(t.now), via, person+".console", ts(t.now), person, threadID, person)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	return int(n), nil
}

// ThreadIsRoom 은 스레드가 방 글 스레드인지 알려 준다.
func (t *Tx) ThreadIsRoom(threadID string) (bool, error) {
	room, err := t.threadRoom(threadID)
	return room != 0, err
}

type extraIntScanner struct {
	r rowScanner
	v *int
}

func (e *extraIntScanner) Scan(dest ...any) error { return e.r.Scan(append(dest, e.v)...) }

func scanMessageFrozen(r rowScanner) (Message, bool, error) {
	var frozen int
	m, err := scanMessage(&extraIntScanner{r, &frozen})
	return m, frozen != 0, err
}
