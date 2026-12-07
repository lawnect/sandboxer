package xclipboard

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"syscall"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// X는 X 서버 연결이다. xgb(순수 Go X 클라이언트)로 말하고 Backend를 구현한다.
//
// 화면에 나오지 않는 입력 전용 창 하나를 만들어 소유자 창과 읽기 창으로 같이 쓴다.
// 이벤트는 고루틴 하나가 읽어 Events 통로로 넘기고, 연결이 끊기면 통로가 닫힌다.
type X struct {
	c         *xgb.Conn
	win       xproto.Window
	atoms     Atoms
	work      Atom // 클립보드를 읽어 올 때 소유자가 값을 써 주는 우리 창의 속성
	stamp     Atom // 서버 시각을 얻는 데 쓰는 속성
	barrier   Atom // Barrier 표식을 낳는 데 쓰는 속성
	wake      Atom // 요청자를 깨우는 ClientMessage의 종류(Notify를 보라)
	chunk     int
	events    chan Event
	done      chan struct{}
	closeOnce sync.Once

	mu    sync.Mutex
	names map[Atom]string
}

var _ Backend = (*X)(nil)

// 한 번에 쓸 속성 크기의 상한. 서버가 더 큰 요청을 받아도 INCR 조각은 이 정도로 끊는다.
const maxChunkCap = 1 << 20

// Dial은 X 서버에 연결한다. display가 비어 있으면 DISPLAY 환경 변수를, 인증은 XAUTHORITY를 따른다.
//
// 연결을 닫자마자 다시 맺는 것처럼 빠르게 연결이 오가면 서버가 새 연결의 첫 응답 전에 연결을 끊는 일이 있다
// (Xvfb에서 열에 하나쯤 EOF·연결 재설정·끊어진 파이프로 실패했다). 이런 일시적인 실패는 잠깐 쉬고 다시 시도한다.
// 서버가 없거나 인증이 거절된 것 같은 나머지 실패는 바로 돌려준다.
func Dial(display string) (*X, error) {
	var c *xgb.Conn
	var err error
	for attempt := 0; attempt < dialAttempts; attempt++ {
		c, err = xgb.NewConnDisplay(display)
		if err == nil || !transientDial(err) {
			break
		}
		time.Sleep(dialRetryGap)
	}
	if err != nil {
		return nil, err
	}
	x := &X{c: c, events: make(chan Event, 256), done: make(chan struct{}), names: map[Atom]string{}}
	if err = x.setup(); err != nil {
		c.Close()
		return nil, err
	}
	go x.pump()
	return x, nil
}

const (
	dialAttempts = 5
	dialRetryGap = 30 * time.Millisecond
)

// transientDial은 연결을 맺는 도중 서버가 연결을 끊어서 난 실패인지 본다.
func transientDial(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

func (x *X) setup() error {
	info := xproto.Setup(x.c)
	screen := info.DefaultScreen(x.c)
	// 요청 하나의 머리글(24바이트)과 여유를 뺀 것이 속성 하나에 쓸 수 있는 크기다.
	x.chunk = min(int(info.MaximumRequestLength)*4-256, maxChunkCap)
	win, err := xproto.NewWindowId(x.c)
	if err != nil {
		return err
	}
	// 입력 전용 창은 화면에 나오지 않는다. 속성 변화 알림은 읽기와 시각 얻기에 쓴다.
	err = xproto.CreateWindowChecked(x.c, 0, win, screen.Root, 0, 0, 1, 1, 0, xproto.WindowClassInputOnly, 0,
		xproto.CwEventMask, []uint32{xproto.EventMaskPropertyChange}).Check()
	if err != nil {
		return fmt.Errorf("create window: %w", err)
	}
	x.win = win
	names := []string{"CLIPBOARD", "TARGETS", "TIMESTAMP", "MULTIPLE", "INCR", "UTF8_STRING", "TEXT", "text/plain", "text/plain;charset=utf-8", "SANDBOXER_CLIPBOARD", "SANDBOXER_TIME", "SANDBOXER_BARRIER", "SANDBOXER_WAKE"}
	cookies := make([]xproto.InternAtomCookie, len(names))
	for i, n := range names {
		cookies[i] = xproto.InternAtom(x.c, false, uint16(len(n)), n)
	}
	ids := make([]Atom, len(names))
	for i, ck := range cookies {
		r, err := ck.Reply()
		if err != nil {
			return fmt.Errorf("intern %s: %w", names[i], err)
		}
		ids[i] = Atom(r.Atom)
	}
	x.atoms = Atoms{Clipboard: ids[0], Targets: ids[1], Timestamp: ids[2], Multiple: ids[3], Incr: ids[4],
		UTF8String: ids[5], Text: ids[6], TextPlain: ids[7], TextPlainUTF8: ids[8]}
	x.work, x.stamp, x.barrier, x.wake = ids[9], ids[10], ids[11], ids[12]
	return nil
}

// pump는 X 서버의 이벤트를 소유자가 아는 이벤트로 바꿔 통로로 넘긴다. 연결이 끊기면 통로를 닫는다.
func (x *X) pump() {
	defer close(x.events)
	for {
		ev, xerr := x.c.WaitForEvent()
		if ev == nil && xerr == nil {
			return
		}
		var out Event
		switch e := ev.(type) {
		case xproto.SelectionRequestEvent:
			out = Request{Time: uint32(e.Time), Requestor: Window(e.Requestor), Selection: Atom(e.Selection), Target: Atom(e.Target), Property: Atom(e.Property)}
		case xproto.SelectionClearEvent:
			out = Clear{Selection: Atom(e.Selection)}
		case xproto.SelectionNotifyEvent:
			out = Notify{Requestor: Window(e.Requestor), Selection: Atom(e.Selection), Target: Atom(e.Target), Property: Atom(e.Property)}
		case xproto.PropertyNotifyEvent:
			if Window(e.Window) == Window(x.win) && Atom(e.Atom) == x.barrier {
				out = Barrier{}
				break
			}
			out = PropertyChange{Window: Window(e.Window), Atom: Atom(e.Atom), Deleted: e.State == xproto.PropertyDelete, Time: uint32(e.Time)}
		}
		if xerr != nil {
			out = XError{Err: xerr}
		}
		if out != nil {
			select {
			case x.events <- out:
			case <-x.done:
				return
			}
		}
	}
}

// Atoms는 소유자가 쓰는 원자를 돌려준다.
func (x *X) Atoms() Atoms { return x.atoms }

// MaxChunk는 속성 하나에 한 번에 쓸 수 있는 최대 바이트다.
func (x *X) MaxChunk() int { return x.chunk }

// Events는 이벤트 통로다. 연결이 끊기면 닫힌다.
func (x *X) Events() <-chan Event { return x.events }

// Close는 연결을 닫는다. 소유하던 선택은 서버가 거둔다.
func (x *X) Close() {
	x.closeOnce.Do(func() {
		close(x.done)
		x.c.Close()
	})
}

// SetProperty는 요청자 창의 속성을 쓴다.
//
// 서버의 응답을 기다리지 않는다(Check 없음). 서버가 거절하면 그 오류가 XError 이벤트로 오고 소유자가 기록에 남긴다.
// 응답을 기다리는 동안 요청한 앱은 다음 요청을 못 낸다. 요청 하나에 왕복이 두 번 끼면 붙여넣기가 앱에서 느려지고,
// 같은 시험(한 글자씩 1,400번 붙여넣기)에서 글자를 잃는 일이 4배(1.9%) 많았다(응답을 기다리지 않으면 0.4%).
// 같은 연결의 요청은 순서대로 처리되므로 속성은 뒤따르는 Notify보다 먼저 쓰인다.
func (x *X) SetProperty(window Window, property, typ Atom, format uint8, data []byte) error {
	units := len(data) / int(format/8)
	xproto.ChangeProperty(x.c, xproto.PropModeReplace, xproto.Window(window), xproto.Atom(property), xproto.Atom(typ),
		format, uint32(units), data)
	return nil
}

// Notify는 요청자에게 SelectionNotify를 보내고, 이어서 뜻 없는 ClientMessage 하나를 더 보낸다.
//
// 서버의 응답은 기다리지 않는다(SetProperty를 보라).
//
// ClientMessage는 요청자의 이벤트 처리를 깨우려는 것이다. Chromium 156은 SelectionNotify를 받고도 소켓에 다음 입력이
// 올 때까지 처리를 미루는 일이 있었다. 마지막 요청 뒤 약 0.3초 멈췄다가 우리가 소유권을 놓는 순간 풀렸는데,
// 그때는 소유자가 바뀐 뒤라 붙여넣기가 무효가 되었다(글자가 사라짐). 이 이벤트를 보내면 같은 시험에서
// 글자를 잃는 일이 1,400번에 6번에서 2,800번에 1번으로 줄었다. 앱은 모르는 ClientMessage를 무시한다.
// 답 하나만으로는 모자랐다. 한글 조합 시험에서 둘째·셋째 글자가 요청 세 건(형식, 글자, 형식)만 오고 멈춘 채 끝나는 붙여넣기가
// 있었다. 그래서 글자를 준 뒤 요청이 멎은 동안에는 같은 메시지를 되풀이해서 보낸다(Nudge).
func (x *X) Notify(req Request, property Atom) error {
	ev := xproto.SelectionNotifyEvent{
		Time:      xproto.Timestamp(req.Time),
		Requestor: xproto.Window(req.Requestor),
		Selection: xproto.Atom(req.Selection),
		Target:    xproto.Atom(req.Target),
		Property:  xproto.Atom(property),
	}
	// 이벤트 마스크 0은 요청자 창을 만든 클라이언트에게 보낸다(ICCCM).
	xproto.SendEvent(x.c, false, xproto.Window(req.Requestor), 0, string(ev.Bytes()))
	x.wakeUp(req.Requestor)
	return nil
}

// wakeUp은 요청자 창에 뜻 없는 ClientMessage를 보낸다. 서버의 응답은 기다리지 않는다.
func (x *X) wakeUp(window Window) {
	wake := xproto.ClientMessageEvent{
		Format: 32, Window: xproto.Window(window), Type: xproto.Atom(x.wake),
		Data: xproto.ClientMessageDataUnionData32New([]uint32{0, 0, 0, 0, 0}),
	}
	xproto.SendEvent(x.c, false, xproto.Window(window), 0, string(wake.Bytes()))
}

// Nudge는 요청자 창을 깨운다(Notify의 ClientMessage와 같다). 글자를 준 뒤 요청이 멎은 동안 되풀이해서 부른다.
func (x *X) Nudge(window Window) error {
	x.wakeUp(window)
	return nil
}

// WatchProperty는 요청자 창의 속성 변화 알림을 받거나 끊는다.
func (x *X) WatchProperty(window Window, on bool) error {
	mask := uint32(0)
	if on {
		mask = xproto.EventMaskPropertyChange
	}
	return xproto.ChangeWindowAttributesChecked(x.c, xproto.Window(window), xproto.CwEventMask, []uint32{mask}).Check()
}

// Release는 CLIPBOARD 소유권을 놓는다. 소유자가 우리 창이 아니면(이미 다른 앱이 가져갔다) 아무것도 하지 않는다.
// 놓을 때 쓰는 시각은 우리가 소유권을 얻은 시각이다. 서버는 더 늦은 시각에 바뀐 선택의 변경을 무시하므로,
// 확인과 놓기 사이에 다른 앱이 가져가도 그 앱의 소유권을 지우지 않는다.
func (x *X) Release(acquired uint32) error {
	r, err := xproto.GetSelectionOwner(x.c, xproto.Atom(x.atoms.Clipboard)).Reply()
	if err != nil {
		return fmt.Errorf("get selection owner: %w", err)
	}
	if r.Owner != x.win {
		return nil
	}
	if err = xproto.SetSelectionOwnerChecked(x.c, 0, xproto.Atom(x.atoms.Clipboard), xproto.Timestamp(acquired)).Check(); err != nil {
		return fmt.Errorf("set selection owner: %w", err)
	}
	return nil
}

// Barrier는 우리 창의 표식 속성에 길이 0 덧붙이기를 해서 PropertyNotify를 낳는다. 펌프가 이것을 Barrier 이벤트로 바꾼다.
func (x *X) Barrier() error {
	err := xproto.ChangePropertyChecked(x.c, xproto.PropModeAppend, x.win, xproto.Atom(x.barrier), xproto.Atom(x.atoms.UTF8String), 8, 0, nil).Check()
	if err != nil {
		return fmt.Errorf("change property: %w", err)
	}
	return nil
}

// AtomName은 원자 이름을 서버에서 물어 돌려준다. 같은 원자는 한 번만 묻는다.
func (x *X) AtomName(a Atom) string {
	x.mu.Lock()
	n, ok := x.names[a]
	x.mu.Unlock()
	if ok {
		return n
	}
	r, err := xproto.GetAtomName(x.c, xproto.Atom(a)).Reply()
	if err != nil {
		return ""
	}
	x.mu.Lock()
	x.names[a] = r.Name
	x.mu.Unlock()
	return r.Name
}

// serverTime은 서버의 현재 시각을 얻는다. 길이 0짜리 속성 덧붙이기가 낳는 PropertyNotify의 시각을 쓴다(ICCCM이 권하는 방법).
func (x *X) serverTime() (uint32, error) {
	err := xproto.ChangePropertyChecked(x.c, xproto.PropModeAppend, x.win, xproto.Atom(x.stamp), xproto.Atom(x.atoms.UTF8String), 8, 0, nil).Check()
	if err != nil {
		return 0, fmt.Errorf("get server time: %w", err)
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case ev, ok := <-x.events:
			if !ok {
				return 0, ErrClosed
			}
			if p, isProp := ev.(PropertyChange); isProp && p.Window == Window(x.win) && p.Atom == x.stamp && !p.Deleted {
				return p.Time, nil
			}
		case <-timer.C:
			return 0, errors.New("get server time: no PropertyNotify within 5s")
		}
	}
}

// Acquire는 CLIPBOARD의 소유자가 되고 소유권을 얻은 서버 시각을 돌려준다. Backend.Acquire를 보라.
func (x *X) Acquire(since uint32) (uint32, error) {
	t := since
	if t == 0 {
		var err error
		if t, err = x.serverTime(); err != nil {
			return 0, err
		}
	}
	err := xproto.SetSelectionOwnerChecked(x.c, x.win, xproto.Atom(x.atoms.Clipboard), xproto.Timestamp(t)).Check()
	if err != nil {
		return 0, fmt.Errorf("set selection owner: %w", err)
	}
	// 서버는 더 늦은 시각에 이미 바뀐 선택의 요청을 조용히 무시한다. 실제로 소유자가 됐는지 확인한다.
	r, err := xproto.GetSelectionOwner(x.c, xproto.Atom(x.atoms.Clipboard)).Reply()
	if err != nil {
		return 0, fmt.Errorf("get selection owner: %w", err)
	}
	if r.Owner != x.win {
		if since != 0 {
			return 0, ErrSuperseded
		}
		return 0, fmt.Errorf("could not become the clipboard owner (the owner is window %d)", r.Owner)
	}
	return t, nil
}

// ErrTooLarge는 읽으려는 클립보드 글자가 상한을 넘는다는 뜻이다.
var ErrTooLarge = errors.New("clipboard text too large")

// ReadText는 지금 클립보드의 글자를 UTF8_STRING으로 읽는다. 큰 글자는 INCR로 이어 받는다.
// 소유자가 없거나 글자 형식을 줄 수 없으면 nil이다. 소유자가 timeout 안에 답하지 않으면 오류다.
func (x *X) ReadText(limit int, timeout time.Duration) ([]byte, error) {
	own, err := xproto.GetSelectionOwner(x.c, xproto.Atom(x.atoms.Clipboard)).Reply()
	if err != nil {
		return nil, fmt.Errorf("get selection owner: %w", err)
	}
	if own.Owner == 0 {
		return nil, nil
	}
	// 앞선 읽기가 남긴 값이 있으면 지운다.
	if err = xproto.DeletePropertyChecked(x.c, x.win, xproto.Atom(x.work)).Check(); err != nil {
		return nil, fmt.Errorf("delete property: %w", err)
	}
	err = xproto.ConvertSelectionChecked(x.c, x.win, xproto.Atom(x.atoms.Clipboard), xproto.Atom(x.atoms.UTF8String), xproto.Atom(x.work), 0).Check()
	if err != nil {
		return nil, fmt.Errorf("convert selection: %w", err)
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for answered := false; !answered; {
		select {
		case ev, ok := <-x.events:
			if !ok {
				return nil, ErrClosed
			}
			n, isNotify := ev.(Notify)
			if !isNotify || n.Requestor != Window(x.win) || n.Selection != x.atoms.Clipboard {
				continue
			}
			if n.Property == 0 {
				// 소유자가 글자 형식을 줄 수 없다(이미지만 복사한 경우 등). 되돌릴 글자가 없다.
				return nil, nil
			}
			answered = true
		case <-timer.C:
			return nil, fmt.Errorf("the clipboard owner (window %d) did not answer within %v", own.Owner, timeout)
		}
	}
	head, err := x.probe()
	if err != nil {
		return nil, err
	}
	switch {
	case head.Format == 0:
		return nil, nil
	case head.Type == xproto.Atom(x.atoms.Incr):
		return x.readIncr(limit, timeout)
	case head.Type != xproto.Atom(x.atoms.UTF8String) || head.Format != 8:
		x.dropWork()
		return nil, nil
	case int(head.BytesAfter) > limit:
		x.dropWork()
		return nil, ErrTooLarge
	}
	return x.take(int(head.BytesAfter))
}

// probe는 우리 창의 작업 속성을 지우지 않고 형식과 크기만 본다.
func (x *X) probe() (*xproto.GetPropertyReply, error) {
	r, err := xproto.GetProperty(x.c, false, x.win, xproto.Atom(x.work), xproto.GetPropertyTypeAny, 0, 0).Reply()
	if err != nil {
		return nil, fmt.Errorf("get property: %w", err)
	}
	return r, nil
}

// take는 작업 속성의 값을 n바이트 읽고 지운다. 지우면 소유자가 읽혔음을 안다(INCR이면 다음 조각을 쓴다).
func (x *X) take(n int) ([]byte, error) {
	r, err := xproto.GetProperty(x.c, true, x.win, xproto.Atom(x.work), xproto.GetPropertyTypeAny, 0, uint32((n+3)/4)).Reply()
	if err != nil {
		return nil, fmt.Errorf("get property: %w", err)
	}
	if int(r.ValueLen) > len(r.Value) {
		return nil, errors.New("get property: short value")
	}
	if r.BytesAfter != 0 {
		x.dropWork()
		return nil, errors.New("get property: property grew during read")
	}
	return append([]byte(nil), r.Value[:r.ValueLen]...), nil
}

func (x *X) dropWork() { _ = xproto.DeletePropertyChecked(x.c, x.win, xproto.Atom(x.work)).Check() }

// readIncr는 INCR로 오는 조각을 이어 받는다(ICCCM 2.7.2). 우리가 INCR 속성을 지우면 소유자가 첫 조각을 쓰고,
// 조각을 읽어 지울 때마다 다음 조각이 온다. 길이 0 조각이 끝이다. 조각 사이가 stall을 넘거나 전체 기한을 넘으면 오류다.
func (x *X) readIncr(limit int, stall time.Duration) ([]byte, error) {
	if _, err := x.take(4); err != nil {
		return nil, err
	}
	var out []byte
	timer := time.NewTimer(stall)
	defer timer.Stop()
	totalLimit := max(stall*6, 30*time.Second)
	totalTimer := time.NewTimer(totalLimit)
	defer totalTimer.Stop()
	for {
		select {
		case ev, ok := <-x.events:
			if !ok {
				return nil, ErrClosed
			}
			p, isProp := ev.(PropertyChange)
			if !isProp || p.Window != Window(x.win) || p.Atom != x.work || p.Deleted {
				continue
			}
			head, err := x.probe()
			if err != nil {
				return nil, err
			}
			if head.Format == 0 {
				// 이미 지워진 속성의 알림이다. 조각이 아니므로 끝으로 보지 않는다.
				continue
			}
			if head.Format != 8 {
				x.dropWork()
				return nil, fmt.Errorf("unexpected INCR property format %d", head.Format)
			}
			if len(out)+int(head.BytesAfter) > limit {
				x.dropWork()
				return nil, ErrTooLarge
			}
			part, err := x.take(int(head.BytesAfter))
			if err != nil {
				return nil, err
			}
			if len(part) == 0 {
				return out, nil
			}
			out = append(out, part...)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(stall)
		case <-timer.C:
			x.dropWork()
			return nil, fmt.Errorf("the clipboard owner stopped sending INCR parts after %d bytes (%v)", len(out), stall)
		case <-totalTimer.C:
			x.dropWork()
			return nil, fmt.Errorf("the clipboard INCR transfer exceeded %v after %d bytes", totalLimit, len(out))
		}
	}
}
