package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Actor는 변경 기록에 남는 "누가"다. 로그인 전의 시도처럼 관리자가 없으면 ID가 비어 있다.
type Actor struct {
	ID   string
	Name string
	IP   string
}

// AuditEntry는 변경 기록 한 줄이다.
type AuditEntry struct {
	ID      int64          `json:"id"`
	At      string         `json:"at"`
	Actor   string         `json:"actor"`
	ActorID string         `json:"actorId,omitempty"`
	Action  string         `json:"action"`
	Target  string         `json:"target"`
	Detail  map[string]any `json:"detail"`
	IP      string         `json:"ip"`
	Outcome string         `json:"outcome"`
}

// 변경 기록의 결과 값이다.
const (
	outcomeOK     = "ok"
	outcomeFailed = "failed"
)

// appendAudit은 q(트랜잭션이면 그 트랜잭션)에 변경 기록 한 줄을 더한다.
// detail에는 비밀값을 넣지 않는다. 호출하는 쪽이 이름·개수·바뀐 칸 이름만 넘긴다.
func (s *Store) appendAudit(ctx context.Context, q execer, who Actor, action, target string, detail map[string]any, outcome string) error {
	if detail == nil {
		detail = map[string]any{}
	}
	encoded, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("encode audit detail: %w", err)
	}
	var actorID any
	if who.ID != "" {
		actorID = who.ID
	}
	_, err = q.ExecContext(ctx, `INSERT INTO audit(at, actor_id, actor_name, action, target, detail, ip, outcome) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		stamp(s.now()), actorID, who.Name, action, target, string(encoded), who.IP, outcome)
	return err
}

// AuditQuery는 변경 기록 목록의 조건이다.
type AuditQuery struct {
	Limit    int
	Offset   int
	Category string // "host." 처럼 작업 이름의 앞부분. 비우면 전체
	Text     string // 사람·대상·내용에서 찾을 글
}

// AuditPage는 한 쪽의 기록과 조건에 맞는 전체 수다.
type AuditPage struct {
	Entries []AuditEntry `json:"entries"`
	Total   int          `json:"total"`
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// ListAudit은 최근 기록부터 돌려준다.
func (s *Store) ListAudit(ctx context.Context, q AuditQuery) (AuditPage, error) {
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 20
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	where := []string{"1 = 1"}
	var args []any
	if q.Category != "" {
		where = append(where, `action LIKE ? ESCAPE '\'`)
		args = append(args, escapeLike(q.Category)+"%")
	}
	if text := strings.TrimSpace(q.Text); text != "" {
		like := "%" + escapeLike(text) + "%"
		where = append(where, `(actor_name LIKE ? ESCAPE '\' OR target LIKE ? ESCAPE '\' OR detail LIKE ? ESCAPE '\' OR action LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like, like)
	}
	clause := strings.Join(where, " AND ")
	page := AuditPage{Entries: []AuditEntry{}}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit WHERE "+clause, args...).Scan(&page.Total); err != nil {
		return page, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, at, COALESCE(actor_id, ''), actor_name, action, target, detail, ip, outcome
		FROM audit WHERE `+clause+` ORDER BY id DESC LIMIT ? OFFSET ?`, append(args, q.Limit, q.Offset)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var e AuditEntry
		var detail string
		if err := rows.Scan(&e.ID, &e.At, &e.ActorID, &e.Actor, &e.Action, &e.Target, &detail, &e.IP, &e.Outcome); err != nil {
			return page, err
		}
		if err := json.Unmarshal([]byte(detail), &e.Detail); err != nil || e.Detail == nil {
			e.Detail = map[string]any{}
		}
		page.Entries = append(page.Entries, e)
	}
	return page, rows.Err()
}
