package xclipboard

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBackend는 Paste가 X 서버에 하는 일을 순서대로 적어 둔다.
type fakeBackend struct {
	*fakeDisplay
	events   chan Event
	previous []byte
	readErr  error
	acquire  error
	log      []string
	mu       sync.Mutex
}

func newFakeBackend() *fakeBackend {
	b := &fakeBackend{fakeDisplay: newFakeDisplay(), events: make(chan Event, 16)}
	b.barrierTo = b.events
	return b
}

func (b *fakeBackend) note(s string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.log = append(b.log, s)
}

func (b *fakeBackend) calls() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.log, ",")
}

func (b *fakeBackend) Atoms() Atoms         { return testAtoms }
func (b *fakeBackend) MaxChunk() int        { return 1 << 20 }
func (b *fakeBackend) Events() <-chan Event { return b.events }
func (b *fakeBackend) Close()               {}
func (b *fakeBackend) ReadText(limit int, timeout time.Duration) ([]byte, error) {
	b.note("read")
	return b.previous, b.readErr
}
func (b *fakeBackend) Acquire(since uint32) (uint32, error) {
	b.note("acquire")
	if b.acquire != nil {
		return 0, b.acquire
	}
	return 1000, nil
}

type restoreCall struct {
	text  []byte
	since uint32
}

var pasteWait = Wait{Deadline: 600 * time.Millisecond, Stall: 200 * time.Millisecond, Quiet: 50 * time.Millisecond}

// pasteWith는 ready가 불리면 app이 요청을 보내는 앱을 흉내 내 Paste를 돌린다.
func pasteWith(t *testing.T, b *fakeBackend, text string, wait Wait, app func(events chan<- Event)) (restores []restoreCall, log string, err error) {
	t.Helper()
	var out bytes.Buffer
	cfg := PasteConfig{
		ReadTimeout: time.Second, Wait: wait, MaxText: 1 << 20, Log: &out,
		Restore: func(prev []byte, since uint32) error {
			b.note("restore")
			restores = append(restores, restoreCall{prev, since})
			return nil
		},
	}
	err = Paste(b, []byte(text), cfg, func() error {
		b.note("ready")
		if app != nil {
			go app(b.events)
		}
		return nil
	})
	return restores, out.String(), err
}

func TestPasteGivesTextAndThenRestoresThePreviousClipboard(t *testing.T) {
	b := newFakeBackend()
	b.previous = []byte("이용자가 복사한 글")
	restores, log, err := pasteWith(t, b, "홍길동", pasteWait, func(ev chan<- Event) {
		ev <- request(tTargets)
		ev <- request(tUTF8)
	})
	if err != nil {
		t.Fatal(err)
	}
	// 이전 클립보드를 읽고, 소유자가 된 뒤에 ready를 알리고, 글자를 준 뒤에 되돌린다.
	if got := b.calls(); got != "read,acquire,ready,restore" {
		t.Fatalf("calls %s", got)
	}
	if len(restores) != 1 || string(restores[0].text) != "이용자가 복사한 글" || restores[0].since != 1000 {
		t.Fatalf("restores %+v", restores)
	}
	if w := b.lastWrite(t); string(w.data) != "홍길동" {
		t.Fatalf("write %+v", w)
	}
	for _, want := range []string{"paste: requests", "ready@", "TARGETS@", "UTF8_STRING@"} {
		if !strings.Contains(log, want) {
			t.Errorf("log %q lacks %q", log, want)
		}
	}
}

// 글자 요청이 늦게 와도(형식 질문 뒤 조용한 시간보다 한참 뒤) 이전 클립보드가 아니라 글자를 받는다.
func TestPasteServesTheTextToALateRequestNotThePreviousClipboard(t *testing.T) {
	b := newFakeBackend()
	b.previous = []byte("이용자가 복사한 글")
	restores, _, err := pasteWith(t, b, "길", pasteWait, func(ev chan<- Event) {
		ev <- request(tTargets)
		time.Sleep(4 * pasteWait.Quiet)
		ev <- request(tUTF8)
	})
	if err != nil {
		t.Fatal(err)
	}
	if w := b.lastWrite(t); string(w.data) != "길" {
		t.Fatalf("the late request got %q", w.data)
	}
	if len(restores) != 1 {
		t.Fatalf("restores %+v", restores)
	}
}

// 글자를 못 준 채 끝나면 이전 클립보드를 되돌리지 않는다. 되돌리면 늦게 온 요청이 이전 내용을 받아 다른 글이 붙여넣어진다.
func TestPasteDoesNotRestoreWhenTheTextWasNeverRead(t *testing.T) {
	b := newFakeBackend()
	b.previous = []byte("keep")
	restores, _, err := pasteWith(t, b, "abc", Wait{Deadline: 120 * time.Millisecond, Stall: 50 * time.Millisecond, Quiet: 20 * time.Millisecond}, func(ev chan<- Event) {
		ev <- request(tTargets)
	})
	if !errors.Is(err, ErrNotRead) || !strings.Contains(err.Error(), "TARGETS") || !strings.Contains(err.Error(), "ready@") {
		t.Fatalf("error %v", err)
	}
	if len(restores) != 0 {
		t.Fatalf("restored %+v", restores)
	}
}

// 다른 앱이 클립보드를 가져갔으면 그 내용을 덮어쓰지 않는다.
func TestPasteDoesNotRestoreOverAnotherOwner(t *testing.T) {
	b := newFakeBackend()
	b.previous = []byte("keep")
	restores, _, err := pasteWith(t, b, "abc", pasteWait, func(ev chan<- Event) {
		ev <- request(tUTF8)
		ev <- Clear{Selection: tClipboard}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(restores) != 0 {
		t.Fatalf("restored over the new owner: %+v", restores)
	}
}

func TestPasteWithoutAPreviousClipboardRestoresNothing(t *testing.T) {
	b := newFakeBackend()
	restores, _, err := pasteWith(t, b, "abc", pasteWait, func(ev chan<- Event) { ev <- request(tUTF8) })
	if err != nil || len(restores) != 0 {
		t.Fatalf("err %v restores %+v", err, restores)
	}
}

func TestPasteContinuesWhenThePreviousClipboardIsUnreadable(t *testing.T) {
	b := newFakeBackend()
	b.previous = []byte("ignored")
	b.readErr = errors.New("owner did not answer")
	restores, log, err := pasteWith(t, b, "abc", pasteWait, func(ev chan<- Event) { ev <- request(tUTF8) })
	if err != nil {
		t.Fatal(err)
	}
	if len(restores) != 0 || !strings.Contains(log, "previous clipboard unreadable: owner did not answer") {
		t.Fatalf("restores %+v log %q", restores, log)
	}
}

func TestPasteReportsARestoreFailureWithoutFailingThePaste(t *testing.T) {
	b := newFakeBackend()
	b.previous = []byte("keep")
	var out bytes.Buffer
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"failed":     {errors.New("spawn failed"), "clipboard restore failed: spawn failed"},
		"superseded": {ErrSuperseded, "clipboard not restored: " + ErrSuperseded.Error()},
	} {
		out.Reset()
		cfg := PasteConfig{ReadTimeout: time.Second, Wait: pasteWait, MaxText: 1 << 20, Log: &out,
			Restore: func([]byte, uint32) error { return c.err }}
		err := Paste(b, []byte("abc"), cfg, func() error {
			go func() { b.events <- request(tUTF8) }()
			return nil
		})
		if err != nil || !strings.Contains(out.String(), c.want) {
			t.Errorf("%s: err %v log %q", name, err, out.String())
		}
	}
}

func TestPasteFailsWhenTheOwnerCannotStart(t *testing.T) {
	b := newFakeBackend()
	b.acquire = errors.New("BadAccess")
	readied := false
	err := Paste(b, []byte("abc"), PasteConfig{Wait: pasteWait}, func() error { readied = true; return nil })
	if err == nil || !strings.Contains(err.Error(), "clipboard owner did not start") || !strings.Contains(err.Error(), "BadAccess") {
		t.Fatalf("error %v", err)
	}
	// 소유자가 되지 못했으면 호스트에 준비됐다고 알리지 않는다.
	if readied {
		t.Fatal("ready was announced without owning the clipboard")
	}
}

func TestPasteStopsWhenReadyCannotBeWritten(t *testing.T) {
	b := newFakeBackend()
	err := Paste(b, []byte("abc"), PasteConfig{Wait: pasteWait}, func() error { return errors.New("broken pipe") })
	if err == nil || !strings.Contains(err.Error(), "broken pipe") {
		t.Fatalf("error %v", err)
	}
}

// Hold는 정해 둔 시각 뒤에 다른 앱이 가져갔다면 소유자가 되지 못한다.
func TestHoldDoesNotTakeOverANewerOwner(t *testing.T) {
	b := newFakeBackend()
	b.acquire = ErrSuperseded
	owned := false
	if err := Hold(b, []byte("keep"), 1000, func() { owned = true }); !errors.Is(err, ErrSuperseded) || owned {
		t.Fatalf("err %v owned %v", err, owned)
	}
}

func TestHoldServesUntilCleared(t *testing.T) {
	b := newFakeBackend()
	done := make(chan error, 1)
	ready := make(chan struct{})
	go func() { done <- Hold(b, []byte("keep"), 1000, func() { close(ready) }) }()
	<-ready
	b.events <- request(tUTF8)
	b.events <- Clear{Selection: tClipboard}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Hold did not end after the clipboard was taken")
	}
	if w := b.lastWrite(t); string(w.data) != "keep" {
		t.Fatalf("write %+v", w)
	}
}

// 붙여넣기가 끝날 때 서버가 이미 보낸 요청에는 답한다. 답 없이 연결을 닫으면 요청한 앱의 클립보드 읽기가 영영 막힌다.
func TestPasteAnswersRequestsThatWereAlreadyOnTheWireWhenItEnds(t *testing.T) {
	b := newFakeBackend()
	b.beforeBarrier = []Event{request(tTargets)}
	_, _, err := pasteWith(t, b, "홍", pasteWait, func(ev chan<- Event) {
		ev <- request(tTargets)
		ev <- request(tUTF8)
	})
	if err != nil {
		t.Fatal(err)
	}
	// TARGETS, UTF8_STRING, 그리고 표식 앞에 있던 TARGETS까지 세 번 답했다.
	if len(b.notes) != 3 {
		t.Fatalf("answered %d requests: %+v", len(b.notes), b.notes)
	}
	if len(b.releases) != 1 {
		t.Fatalf("releases %v: without a previous clipboard the owner lets go itself", b.releases)
	}
}

// 이전 클립보드를 되돌린 경우 그 소유자가 소유권을 가져갔으므로 우리는 놓지 않는다(되돌린 것을 지우게 된다).
func TestPasteDoesNotReleaseAfterRestoringThePreviousClipboard(t *testing.T) {
	b := newFakeBackend()
	b.previous = []byte("이용자가 복사한 글")
	_, _, err := pasteWith(t, b, "길", pasteWait, func(ev chan<- Event) {
		ev <- request(tUTF8)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.releases) != 0 {
		t.Fatalf("released %v after the restore owner took over", b.releases)
	}
	if b.barriers != 1 {
		t.Fatalf("barriers %d", b.barriers)
	}
}

// 글자를 못 준 실패에서도 이미 온 요청에 답하고 소유권을 놓는다.
func TestPasteFinishesAlsoWhenTheTextWasNeverRead(t *testing.T) {
	b := newFakeBackend()
	b.beforeBarrier = []Event{request(tTargets)}
	_, log, err := pasteWith(t, b, "사", Wait{Deadline: 100 * time.Millisecond, Stall: 50 * time.Millisecond, Quiet: 20 * time.Millisecond}, nil)
	if !errors.Is(err, ErrNotRead) {
		t.Fatalf("error %v, log %s", err, log)
	}
	if len(b.notes) != 1 || len(b.releases) != 1 || b.barriers != 1 {
		t.Fatalf("notes %d releases %v barriers %d", len(b.notes), b.releases, b.barriers)
	}
}

func TestPasteLogsAFailureToFinish(t *testing.T) {
	b := newFakeBackend()
	b.releaseErr = errors.New("boom")
	_, log, err := pasteWith(t, b, "홍", pasteWait, func(ev chan<- Event) { ev <- request(tUTF8) })
	if err != nil {
		t.Fatalf("a failed release must not fail the paste: %v", err)
	}
	if !strings.Contains(log, "finishing the paste") || !strings.Contains(log, "boom") {
		t.Fatalf("log %q", log)
	}
}
