package xclipboard

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// 이 파일의 시험은 실제 X 서버가 필요하다. DISPLAY가 없으면 건너뛴다.
// 리눅스 컨테이너에서 `xvfb-run`으로 돌리면 소유자(Owner)와 읽는 쪽(ReadText)이 실제 X 프로토콜로 맞물리는지 본다.
func dialX(t *testing.T) *X {
	t.Helper()
	if os.Getenv("DISPLAY") == "" {
		t.Skip("DISPLAY is not set; these tests need an X server (for example under xvfb-run)")
	}
	x, err := Dial("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(x.Close)
	return x
}

var realWait = Wait{Deadline: 20 * time.Second, Stall: 5 * time.Second, Quiet: 150 * time.Millisecond}

// pasteAndRead는 한 연결이 text를 붙여넣을 수 있게 올리고, 다른 연결이 읽어 가는 것을 돌려준다.
func pasteAndRead(t *testing.T, owner, reader *X, text []byte, cfg PasteConfig) []byte {
	t.Helper()
	var got []byte
	var readErr error
	readerDone := make(chan struct{})
	err := Paste(owner, text, cfg, func() error {
		go func() {
			defer close(readerDone)
			got, readErr = reader.ReadText(len(text)+1, 10*time.Second)
		}()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-readerDone
	if readErr != nil {
		t.Fatal(readErr)
	}
	return got
}

func TestXOwnerServesTextToAReader(t *testing.T) {
	reader := dialX(t)
	big := bytes.Repeat([]byte("홍길동 변호사 계약서\n"), 100000) // 약 3 MiB: 속성 하나에 못 들어가 INCR로 간다
	maxed := bytes.Repeat([]byte("한"), 8<<20/3)
	for name, text := range map[string][]byte{
		"korean":  []byte("홍길동 변호사"),
		"newline": []byte("줄1\n줄2\t탭 😀"),
		"large":   big,
		"maximum": maxed,
	} {
		var log bytes.Buffer
		cfg := PasteConfig{ReadTimeout: 5 * time.Second, Wait: realWait, MaxText: 8 << 20, Log: &log}
		// 붙여넣기마다 새 프로세스가 소유자가 되는 것처럼 연결을 새로 맺는다. 끝난 소유자의 연결이 남으면 다음 읽기가 응답 없는 소유자를 기다린다.
		owner := dialX(t)
		begin := time.Now()
		got := pasteAndRead(t, owner, reader, text, cfg)
		owner.Close()
		t.Logf("%s: %d bytes in %v", name, len(text), time.Since(begin))
		if !bytes.Equal(got, text) {
			t.Errorf("%s: read %d bytes, want %d", name, len(got), len(text))
		}
		if !strings.Contains(log.String(), "UTF8_STRING@") {
			t.Errorf("%s: log %q", name, log.String())
		}
	}
}

func TestXReadTextReportsAnEmptyClipboard(t *testing.T) {
	reader := dialX(t)
	// 소유자가 없는 클립보드는 빈 글자다. 앞 시험이 남긴 소유자는 연결이 닫힐 때 서버가 거두었다.
	holder := dialX(t)
	owned := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- Hold(holder, []byte("x"), 0, func() { close(owned) }) }()
	<-owned
	holder.Close()
	<-done
	// 소유자의 연결이 끊긴 뒤 서버는 소유자를 지운다. 잠시 기다린다.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got, err := reader.ReadText(1<<20, time.Second); err == nil && got == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the clipboard still has an owner after its connection closed")
}

// 읽는 쪽의 상한을 넘는 글자는 읽지 않고 오류로 끝낸다. 읽기를 그만둔 INCR 전송은 소유자가 끝났다고 보지 않는다.
func TestXReadTextRejectsTextOverTheLimit(t *testing.T) {
	owner, reader := dialX(t), dialX(t)
	text := bytes.Repeat([]byte("a"), 1<<20)
	var readErr error
	done := make(chan struct{})
	err := Paste(owner, text, PasteConfig{ReadTimeout: time.Second, Wait: Wait{Deadline: 500 * time.Millisecond, Stall: 300 * time.Millisecond, Quiet: 100 * time.Millisecond}, MaxText: 1 << 20}, func() error {
		go func() {
			defer close(done)
			_, readErr = reader.ReadText(1000, 5*time.Second) // 작은 상한
		}()
		return nil
	})
	<-done
	if !errors.Is(readErr, ErrTooLarge) {
		t.Fatalf("read error %v", readErr)
	}
	if !errors.Is(err, ErrNotRead) || !strings.Contains(err.Error(), "INCR transfer did not finish") {
		t.Fatalf("paste error %v", err)
	}
}

// 이용자의 이전 클립보드는 글자를 준 뒤에 되돌아온다. 되돌릴 때 그 사이에 다른 앱이 가져갔으면 건드리지 않는다.
func TestXPasteRestoresThePreviousClipboard(t *testing.T) {
	owner, reader, user := dialX(t), dialX(t), dialX(t)
	// 이용자가 복사해 둔 글자의 소유자.
	userOwned := make(chan struct{})
	go func() { _ = Hold(user, []byte("이용자가 복사한 글"), 0, func() { close(userOwned) }) }()
	<-userOwned
	holders := make(chan *X, 4)
	cfg := PasteConfig{ReadTimeout: 5 * time.Second, Wait: realWait, MaxText: 1 << 20,
		Restore: func(previous []byte, since uint32) error {
			// 되돌리기는 소유자 연결과 따로 한 연결이 소유자가 되어 낸다(게스트에서는 떨어져 나간 프로세스다).
			h, err := Dial("")
			if err != nil {
				return err
			}
			holders <- h
			owned := make(chan error, 1)
			go func() {
				err := Hold(h, previous, since, func() { owned <- nil })
				if err != nil {
					owned <- err
				}
			}()
			return <-owned
		},
	}
	got := pasteAndRead(t, owner, reader, []byte("붙여넣을 글"), cfg)
	if string(got) != "붙여넣을 글" {
		t.Fatalf("pasted %q", got)
	}
	owner.Close()
	if back, err := reader.ReadText(1<<20, 5*time.Second); err != nil || string(back) != "이용자가 복사한 글" {
		t.Fatalf("the clipboard after the paste: %q %v", back, err)
	}
	for len(holders) > 0 {
		(<-holders).Close()
	}
}

func TestXHoldDoesNotTakeOverANewerOwner(t *testing.T) {
	first, second, late := dialX(t), dialX(t), dialX(t)
	start, err := first.Acquire(0)
	if err != nil {
		t.Fatal(err)
	}
	// 뒤에 다른 앱이 가져간다. 서버 시각이 앞서도록 조금 기다린다.
	time.Sleep(20 * time.Millisecond)
	if _, err = second.Acquire(0); err != nil {
		t.Fatal(err)
	}
	if err = Hold(late, []byte("late"), start, nil); !errors.Is(err, ErrSuperseded) {
		t.Fatalf("Hold over a newer owner: %v", err)
	}
	// 서버에는 여전히 두 번째 연결이 소유자다.
	own, err := second.Acquire(0)
	if err != nil || own == 0 {
		t.Fatalf("acquire %d %v", own, err)
	}
}

// xclip이 있으면 앱처럼 요청해 본다. 형식 질문과 글자, 모르는 형식을 실제 요청자가 어떻게 받는지 본다.
func TestXOwnerAnswersARealRequestor(t *testing.T) {
	if _, err := exec.LookPath("xclip"); err != nil {
		t.Skip("xclip is not installed")
	}
	owner := dialX(t)
	run := func(target string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "xclip", "-selection", "clipboard", "-o", "-t", target).Output()
		return string(out), err
	}
	var got struct{ targets, text, html, plain string }
	var htmlErr error
	cfg := PasteConfig{ReadTimeout: time.Second, Wait: realWait, MaxText: 1 << 20}
	appDone := make(chan struct{})
	err := Paste(owner, []byte("홍길동 변호사"), cfg, func() error {
		go func() {
			defer close(appDone)
			got.targets, _ = run("TARGETS")
			_, htmlErr = run("text/html")
			got.text, _ = run("UTF8_STRING")
			got.plain, _ = run("text/plain;charset=utf-8")
		}()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-appDone
	if !strings.Contains(got.targets, "UTF8_STRING") || !strings.Contains(got.targets, "TARGETS") {
		t.Errorf("TARGETS %q", got.targets)
	}
	if htmlErr == nil {
		t.Error("text/html was answered")
	}
	if got.text != "홍길동 변호사" || got.plain != "홍길동 변호사" {
		t.Errorf("text %q plain %q", got.text, got.plain)
	}
}

// notifyFor는 app 연결이 받은 SelectionNotify를 기다려 돌려준다.
func notifyFor(t *testing.T, app *X) Notify {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-app.events:
			if !ok {
				t.Fatal("the connection closed before the SelectionNotify")
			}
			if n, isNotify := ev.(Notify); isNotify {
				return n
			}
		case <-timeout:
			t.Fatal("no SelectionNotify within 5s: the request was left unanswered")
		}
	}
}

// 서버가 이미 소유자에게 넘긴 요청은 소유자가 읽기 전에 붙여넣기가 끝나도 Finish가 답한다.
// 답 없이 연결이 닫히면 요청한 앱(Chromium 156)은 그 요청을 영영 기다려 클립보드를 못 읽는다.
// 소유권을 놓은 뒤의 새 요청은 서버가 소유자 없음으로 바로 거절한다.
func TestXFinishAnswersARequestThatWasAlreadyForwarded(t *testing.T) {
	owner, app := dialX(t), dialX(t)
	acquired, err := owner.Acquire(0)
	if err != nil {
		t.Fatal(err)
	}
	o := NewOwner(owner, owner.Atoms(), []byte("홍길동"), acquired, owner.MaxChunk())
	// Check는 서버가 요청을 처리한 뒤에 돌아오므로, 이 시점에 서버는 요청을 소유자에게 이미 넘겼다. 소유자는 아직 읽지 않았다.
	err = xproto.ConvertSelectionChecked(app.c, app.win, xproto.Atom(app.atoms.Clipboard), xproto.Atom(app.atoms.Targets), xproto.Atom(app.work), 0).Check()
	if err != nil {
		t.Fatal(err)
	}
	if err = o.Finish(owner.Events(), true, 3*time.Second); err != nil {
		t.Fatal(err)
	}
	if n := notifyFor(t, app); n.Property == 0 {
		t.Fatalf("the forwarded request was refused: %+v", n)
	}
	r, err := xproto.GetSelectionOwner(app.c, xproto.Atom(app.atoms.Clipboard)).Reply()
	if err != nil {
		t.Fatal(err)
	}
	if r.Owner != 0 {
		t.Fatalf("the clipboard still has owner window %d", r.Owner)
	}
	err = xproto.ConvertSelectionChecked(app.c, app.win, xproto.Atom(app.atoms.Clipboard), xproto.Atom(app.atoms.UTF8String), xproto.Atom(app.work), 0).Check()
	if err != nil {
		t.Fatal(err)
	}
	if n := notifyFor(t, app); n.Property != 0 {
		t.Fatalf("a request after the release was answered with a property: %+v", n)
	}
}

// 소유권을 이미 다른 앱이 가져갔으면 Release는 그 앱의 소유권을 지우지 않는다.
func TestXReleaseLeavesANewerOwnerAlone(t *testing.T) {
	first, second := dialX(t), dialX(t)
	start, err := first.Acquire(0)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err = second.Acquire(0); err != nil {
		t.Fatal(err)
	}
	if err = first.Release(start); err != nil {
		t.Fatal(err)
	}
	r, err := xproto.GetSelectionOwner(second.c, xproto.Atom(second.atoms.Clipboard)).Reply()
	if err != nil {
		t.Fatal(err)
	}
	if r.Owner != second.win {
		t.Fatalf("the owner is window %d, want %d", r.Owner, second.win)
	}
}

// 깨우기(Nudge)는 요청자 창을 만든 연결에 뜻 없는 ClientMessage로 닿는다.
func TestXNudgeReachesTheClientThatOwnsTheWindow(t *testing.T) {
	owner := dialX(t)
	app, err := xgb.NewConnDisplay("")
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	win, err := xproto.NewWindowId(app)
	if err != nil {
		t.Fatal(err)
	}
	screen := xproto.Setup(app).DefaultScreen(app)
	if err = xproto.CreateWindowChecked(app, screen.RootDepth, win, screen.Root, 0, 0, 1, 1, 0,
		xproto.WindowClassInputOutput, screen.RootVisual, 0, nil).Check(); err != nil {
		t.Fatal(err)
	}
	name := "SANDBOXER_WAKE"
	atom, err := xproto.InternAtom(app, false, uint16(len(name)), name).Reply()
	if err != nil {
		t.Fatal(err)
	}
	if err = owner.Nudge(Window(win)); err != nil {
		t.Fatal(err)
	}
	got := make(chan xgb.Event, 1)
	go func() {
		ev, _ := app.WaitForEvent()
		got <- ev
	}()
	select {
	case ev := <-got:
		msg, ok := ev.(xproto.ClientMessageEvent)
		if !ok {
			t.Fatalf("the application got %T, want a ClientMessage", ev)
		}
		if msg.Window != win || msg.Type != atom.Atom || msg.Format != 32 {
			t.Fatalf("message window %d type %d format %d, want window %d type %d format 32", msg.Window, msg.Type, msg.Format, win, atom.Atom)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the application did not get the wake message")
	}
}
