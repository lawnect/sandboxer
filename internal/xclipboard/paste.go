package xclipboard

import (
	"errors"
	"fmt"
	"io"
	"time"
)

// Backend는 X 서버 연결이 붙여넣기에 해 주는 일이다. 시험에서는 가짜로 바꾼다.
type Backend interface {
	Display
	// Atoms는 소유자가 쓰는 원자를 돌려준다.
	Atoms() Atoms
	// MaxChunk는 속성 하나에 한 번에 쓸 수 있는 최대 바이트다.
	MaxChunk() int
	// Events는 SelectionRequest 같은 이벤트가 오는 통로다. 연결이 끊기면 닫힌다.
	Events() <-chan Event
	// ReadText는 지금 클립보드의 글자(UTF8_STRING)를 읽는다. 소유자가 없거나 글자를 줄 수 없으면 nil이다.
	ReadText(limit int, timeout time.Duration) ([]byte, error)
	// Acquire는 CLIPBOARD의 소유자가 되고 소유권을 얻은 서버 시각을 돌려준다.
	// since가 0이 아니면 그 시각으로 얻는다. 그 뒤에 다른 앱이 가져갔다면 얻지 못하고 ErrSuperseded를 돌려준다.
	Acquire(since uint32) (uint32, error)
	Close()
}

// ErrSuperseded는 정해 둔 시각 뒤에 다른 앱이 클립보드를 가져가서 소유자가 되지 못했다는 뜻이다.
var ErrSuperseded = errors.New("another application owns the clipboard now")

// PasteConfig는 Paste의 기다리는 시간과 연결 고리다.
type PasteConfig struct {
	// ReadTimeout은 이용자의 이전 클립보드를 읽을 때 소유자의 응답을 기다리는 시간이다.
	ReadTimeout time.Duration
	// Wait는 글자 요청을 기다리는 시간이다. Hold는 쓰지 않는다.
	Wait Wait
	// FinishWait은 붙여넣기를 끝낼 때 서버가 이미 보낸 요청에 답하며 기다리는 시간의 상한이다. 0이면 기본값(2초)이다.
	FinishWait time.Duration
	// MaxText는 이전 클립보드로 받아 줄 글자의 상한(바이트)이다.
	MaxText int
	// Restore는 글자를 준 뒤 이용자의 이전 클립보드를 되돌린다. since는 우리가 소유권을 얻은 서버 시각이다.
	// 되돌릴 때 그 뒤에 다른 앱이 가져갔다면 건드리지 않아야 한다(ErrSuperseded).
	Restore func(previous []byte, since uint32) error
	// Log는 진단 줄을 받는다. nil이면 쓰지 않는다.
	Log io.Writer
}

// defaultFinishWait는 FinishWait의 기본값이다. 서버가 요청을 넘기는 데는 밀리초면 충분해서 넉넉히 잡았다.
const defaultFinishWait = 2 * time.Second

func (c PasteConfig) finishWait() time.Duration {
	if c.FinishWait > 0 {
		return c.FinishWait
	}
	return defaultFinishWait
}

func (c PasteConfig) logf(format string, args ...any) {
	if c.Log != nil {
		fmt.Fprintf(c.Log, format+"\n", args...)
	}
}

// Paste는 text를 붙여넣을 수 있게 클립보드에 올리고, 앱이 글자를 가져갈 때까지 소유자로 응답한다.
//
// 파이프라인: 이전 클립보드 읽기 → 소유권 얻기 → ready 알림 → 요청 응답(끝 판정은 Owner.Serve) → 이전 클립보드 되돌리기
// → 이미 서버가 보낸 요청에 마저 답하고 소유권 놓기(Owner.Finish).
//
// 불변식:
//   - ready는 소유권을 얻은 뒤에만 한 번 알린다. 그 전에 앱이 요청해도 받을 소유자가 있다.
//   - 이전 클립보드는 글자를 준 뒤에만 되돌린다. 글자를 못 준 채(기한 초과·소유권 빼앗김)로 끝나면 되돌리지 않는다.
//     되돌린 뒤 늦게 온 요청이 이전 내용을 받아 다른 글이 붙여넣어지는 일을 막기 위해서다.
//   - 소유권을 빼앗겼으면 되돌리지 않는다. 빼앗은 앱의 내용을 덮어쓰면 안 된다.
//   - 어떤 경로로 끝나든 연결을 닫기 전에 Finish를 거친다. 답 없이 남은 요청이 있으면 요청한 앱이 클립보드를 영영 못 읽는다.
func Paste(b Backend, text []byte, cfg PasteConfig, ready func() error) error {
	previous, err := b.ReadText(cfg.MaxText, cfg.ReadTimeout)
	if err != nil {
		// 읽을 수 없는 클립보드는 되돌릴 것이 없는 것으로 본다. 붙여넣기는 계속한다.
		cfg.logf("previous clipboard unreadable: %v", err)
		previous = nil
	}
	acquired, err := b.Acquire(0)
	if err != nil {
		return fmt.Errorf("clipboard owner did not start: %w", err)
	}
	owner := NewOwner(b, b.Atoms(), text, acquired, b.MaxChunk())
	restored := false
	defer func() {
		// 되돌리기 소유자가 소유권을 가져갔으면 놓을 것이 없다. 아니면 우리가 놓는다.
		if ferr := owner.Finish(b.Events(), !restored, cfg.finishWait()); ferr != nil {
			cfg.logf("finishing the paste: %v", ferr)
		}
	}()
	if err = ready(); err != nil {
		return err
	}
	owner.Mark("ready")
	err = owner.Serve(b.Events(), cfg.Wait)
	if err != nil {
		// 오류 문장에 요청 기록이 이미 들어 있다.
		return err
	}
	cfg.logf("paste: requests %s", owner.Summary())
	if len(previous) == 0 || owner.Cleared() || cfg.Restore == nil {
		return nil
	}
	if err = cfg.Restore(previous, acquired); err != nil {
		if errors.Is(err, ErrSuperseded) {
			cfg.logf("clipboard not restored: %v", err)
		} else {
			cfg.logf("clipboard restore failed: %v", err)
		}
		return nil
	}
	restored = true
	return nil
}

// Hold는 text를 CLIPBOARD로 내주며 다른 앱이 가져갈 때까지 소유자로 남는다. 이용자의 이전 클립보드를 되돌리는 데 쓴다.
// since 뒤에 다른 앱이 클립보드를 가져갔다면 소유자가 되지 못하고 ErrSuperseded를 돌려준다.
// owned는 소유자가 된 직후 한 번 불린다.
func Hold(b Backend, text []byte, since uint32, owned func()) error {
	acquired, err := b.Acquire(since)
	if err != nil {
		return err
	}
	owner := NewOwner(b, b.Atoms(), text, acquired, b.MaxChunk())
	if owned != nil {
		owned()
	}
	err = owner.Serve(b.Events(), Wait{Hold: true})
	if err == nil {
		// 소유권을 넘기기 전에 이미 도착한 요청에 마저 응답해 상대 앱이 멈추지 않게 한다.
		_ = owner.Finish(b.Events(), false, defaultFinishWait)
	}
	return err
}
