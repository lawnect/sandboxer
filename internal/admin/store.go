// Package admin은 관리 콘솔의 서버 쪽이다: 저장소, 로그인, 설정 API, 화면 전달.
//
// ## 목적
//   - 관리자가 호스트, 미리 설치할 소프트웨어, 네트워크 정책, 이미지를 한 곳에서 고치게 한다.
//   - 모든 설정 변경과 로그인을 누가 언제 했는지 남긴다(비밀값 제외).
//
// ## 파이프라인
//
//	브라우저 → 관리 리스너([Serve]) → 호스트·Origin 검사 → 세션·CSRF 검사 → 핸들러
//	  → [Store] 트랜잭션(변경 + 변경 기록) → 커밋 뒤 적용(egress 정책 교체, 목록 파일 내보내기)
//
// ## 불변식
//   - 비밀값(상위 프록시 암호)은 AES-GCM으로 암호화해서만 저장하고, API는 설정 여부만 돌려준다.
//   - 설정 변경과 그 변경 기록은 같은 트랜잭션이다. 둘 중 하나만 남지 않는다.
//   - 세션은 서버 쪽에 저장하고 쿠키에는 무작위 토큰만 둔다(저장소에는 해시만).
//   - 실패하는 모든 분기는 실제 원인과 함께 서버 로그에 남는다. 응답에는 일반 문구만 나간다.
package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // 순수 Go SQLite 드라이버
)

// DatabaseFile은 데이터 폴더 안의 SQLite 파일 이름이다.
const DatabaseFile = "sandboxer.db"

// Options는 시험에서 시계와 비용을 바꿀 때 쓴다. 비워 두면 운영 값이다.
type Options struct {
	Now            func() time.Time
	PasswordParams *PasswordParams
	SessionLife    time.Duration // 절대 수명, 기본 12시간
	SessionIdle    time.Duration // 마지막 사용 뒤 유지 시간, 기본 2시간
	EnvSSO         *SSOSettings  // 환경 변수로 구성한 SSO 설정(있으면 콘솔 저장값보다 우선)
}

// Store는 SQLite 저장소와 비밀값 상자를 묶는다.
type Store struct {
	db       *sql.DB
	dir      string
	now      func() time.Time
	secrets  *secretBox
	passwd   PasswordParams
	life     time.Duration
	idle     time.Duration
	failures *limiter
	envSSO   *SSOSettings

	hostsChanged hostsChangedHook
	hostsVer     atomic.Uint64

	softwareMu sync.Mutex

	dummyOnce sync.Once
	dummy     string
}

// Open은 데이터 폴더를 만들고 DB를 열어 마이그레이션까지 마친다.
func Open(dir string, opts Options) (*Store, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	if info, err := os.Stat(abs); err == nil && info.Mode().Perm()&0o077 != 0 {
		// 데이터 폴더에는 암호화 키와 설정 코드가 있다. 다른 계정이 열어 볼 수 없게 좁힌다.
		if err := os.Chmod(abs, 0o700); err != nil {
			return nil, fmt.Errorf("restrict data directory permissions: %w", err)
		}
	}
	query := url.Values{}
	query.Add("_pragma", "busy_timeout(5000)")
	query.Add("_pragma", "journal_mode(WAL)")
	query.Add("_pragma", "foreign_keys(1)")
	query.Add("_pragma", "synchronous(NORMAL)")
	query.Set("_txlock", "immediate")
	dsn := (&url.URL{Scheme: "file", Path: filepath.Join(abs, DatabaseFile), RawQuery: query.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	s := &Store{db: db, dir: abs, now: opts.Now, passwd: DefaultPasswordParams, life: opts.SessionLife, idle: opts.SessionIdle, failures: newLimiter()}
	if opts.EnvSSO != nil {
		cp := *opts.EnvSSO
		s.envSSO = &cp
	}
	if s.now == nil {
		s.now = time.Now
	}
	if opts.PasswordParams != nil {
		s.passwd = *opts.PasswordParams
	}
	if s.life == 0 {
		s.life = 12 * time.Hour
	}
	if s.idle == 0 {
		s.idle = 2 * time.Hour
	}
	if err := migrate(context.Background(), db, len(migrations)); err != nil {
		db.Close()
		return nil, err
	}
	if s.secrets, err = openSecretBox(abs); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.reconcileStartupSSO(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close는 DB를 닫는다(WAL을 정리한다).
func (s *Store) Close() error { return s.db.Close() }

// Dir는 데이터 폴더의 절대 경로다.
func (s *Store) Dir() string { return s.dir }

// stamp는 시각을 저장 형식(UTC RFC 3339, 밀리초)으로 만든다. 문자열 비교가 시간 순서와 같다.
func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func parseStamp(s string) time.Time {
	t, err := time.Parse("2006-01-02T15:04:05.000Z", s)
	if err != nil {
		return time.Time{}
	}
	return t
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// inTx는 fn을 한 트랜잭션으로 돌린다. fn이 에러를 돌려주면 롤백한다.
func (s *Store) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		if rollback := tx.Rollback(); rollback != nil && !errors.Is(rollback, sql.ErrTxDone) {
			return errors.Join(err, rollback)
		}
		return err
	}
	return tx.Commit()
}

func (s *Store) getSetting(ctx context.Context, q execer, key string) (string, bool, error) {
	var value string
	err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

func (s *Store) putSetting(ctx context.Context, q execer, key, value string) error {
	return s.putSettingAt(ctx, q, key, value, stamp(s.now()))
}

func (s *Store) putSettingAt(ctx context.Context, q execer, key, value, updatedAt string) error {
	_, err := q.ExecContext(ctx, `INSERT INTO settings(key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, key, value, updatedAt)
	return err
}
