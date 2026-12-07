package xclipboard

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// 시험용 원자 번호.
const (
	tClipboard Atom = 100 + iota
	tTargets
	tTimestamp
	tMultiple
	tIncr
	tUTF8
	tText
	tPlain
	tPlainUTF8
	tImage // 소유자가 모르는 형식
	tHTML
	tProp // 요청자가 정한 속성
	tProp2
)

var testAtoms = Atoms{Clipboard: tClipboard, Targets: tTargets, Timestamp: tTimestamp, Multiple: tMultiple, Incr: tIncr,
	UTF8String: tUTF8, Text: tText, TextPlain: tPlain, TextPlainUTF8: tPlainUTF8}

const testRequestor Window = 7

type propWrite struct {
	window   Window
	property Atom
	typ      Atom
	format   uint8
	data     []byte
}

type notified struct {
	req      Request
	property Atom
}

// fakeDisplay는 X 서버 대신 소유자가 한 일을 적어 둔다.
type fakeDisplay struct {
	mu       sync.Mutex
	writes   []propWrite
	notes    []notified
	watching map[Window]bool
	setErr   error
	names    map[Atom]string

	releases      []uint32     // Release가 받은 시각
	onRelease     func()       // Release가 불릴 때 부르는 고리
	onBarrierCall func()       // Barrier가 불릴 때 부르는 고리
	releaseErr    error        // Release가 돌려줄 오류
	barrierTo     chan<- Event // 있으면 Barrier가 여기로 표식을 보낸다
	barrierErr    error        // Barrier가 돌려줄 오류
	beforeBarrier []Event      // Barrier가 표식 앞에 먼저 보내는 이벤트(서버가 이미 보낸 요청)
	barriers      int          // Barrier를 부른 횟수
	nudged        []Window     // Nudge가 받은 창
	nudgeErr      error        // Nudge가 돌려줄 오류
}

func newFakeDisplay() *fakeDisplay {
	return &fakeDisplay{watching: map[Window]bool{}, names: map[Atom]string{tImage: "image/png", tHTML: "text/html"}}
}

func (d *fakeDisplay) SetProperty(window Window, property, typ Atom, format uint8, data []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.setErr != nil {
		return d.setErr
	}
	d.writes = append(d.writes, propWrite{window, property, typ, format, append([]byte(nil), data...)})
	return nil
}

func (d *fakeDisplay) Notify(req Request, property Atom) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.notes = append(d.notes, notified{req, property})
	return nil
}

func (d *fakeDisplay) WatchProperty(window Window, on bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.watching[window] = on
	return nil
}

func (d *fakeDisplay) AtomName(a Atom) string { return d.names[a] }

func (d *fakeDisplay) Nudge(window Window) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nudged = append(d.nudged, window)
	return d.nudgeErr
}

func (d *fakeDisplay) nudgeCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.nudged)
}

func (d *fakeDisplay) Release(acquired uint32) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.releases = append(d.releases, acquired)
	if d.onRelease != nil {
		d.onRelease()
	}
	return d.releaseErr
}

func (d *fakeDisplay) Barrier() error {
	d.mu.Lock()
	to, err, before := d.barrierTo, d.barrierErr, d.beforeBarrier
	d.barriers++
	hook := d.onBarrierCall
	d.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return err
	}
	if to != nil {
		// 서버가 표식보다 먼저 우리에게 보낸 이벤트를 흉내 낸다.
		for _, ev := range before {
			to <- ev
		}
		to <- Barrier{}
	}
	return nil
}

func (d *fakeDisplay) lastNote(t *testing.T) notified {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.notes) == 0 {
		t.Fatal("no SelectionNotify was sent")
	}
	return d.notes[len(d.notes)-1]
}

func (d *fakeDisplay) lastWrite(t *testing.T) propWrite {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.writes) == 0 {
		t.Fatal("no property was written")
	}
	return d.writes[len(d.writes)-1]
}

func newTestOwner(d Display, text string) *Owner {
	return NewOwner(d, testAtoms, []byte(text), 1000, 1<<20)
}

func request(target Atom) Request {
	return Request{Requestor: testRequestor, Selection: tClipboard, Target: target, Property: tProp}
}

func atomsOf(data []byte) []Atom {
	var out []Atom
	for i := 0; i+4 <= len(data); i += 4 {
		out = append(out, binary.LittleEndian.Uint32(data[i:]))
	}
	return out
}

func contains(list []Atom, a Atom) bool {
	for _, v := range list {
		if v == a {
			return true
		}
	}
	return false
}

func TestTargetsAnswersWithTextFormats(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "홍길동")
	o.Request(request(tTargets))
	w := d.lastWrite(t)
	if w.window != testRequestor || w.property != tProp || w.typ != AtomAtom || w.format != 32 {
		t.Fatalf("write %+v", w)
	}
	list := atomsOf(w.data)
	for _, want := range []Atom{tTargets, tTimestamp, tUTF8, tPlainUTF8, tPlain, tText} {
		if !contains(list, want) {
			t.Errorf("TARGETS misses atom %d: %v", want, list)
		}
	}
	// 한글에는 ISO 8859-1 글자가 아닌 것이 있어 STRING을 알리지 않는다. 모르는 MULTIPLE도 알리지 않는다.
	if contains(list, AtomString) || contains(list, tMultiple) {
		t.Errorf("TARGETS lists a format it cannot serve: %v", list)
	}
	if n := d.lastNote(t); n.property != tProp {
		t.Fatalf("notify %+v", n)
	}
	// 형식 질문은 글자를 준 것이 아니다.
	if o.Texts() != 0 {
		t.Fatalf("texts %d after TARGETS", o.Texts())
	}
}

func TestTargetsListsStringForLatin1Text(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "café")
	o.Request(request(tTargets))
	if !contains(atomsOf(d.lastWrite(t).data), AtomString) {
		t.Fatal("STRING is missing for text that fits ISO 8859-1")
	}
	o.Request(request(AtomString))
	if w := d.lastWrite(t); w.typ != AtomString || !bytes.Equal(w.data, []byte{'c', 'a', 'f', 0xE9}) {
		t.Fatalf("STRING write %+v", w)
	}
}

func TestTextFormatsServeTheText(t *testing.T) {
	text := "홍길동 변호사\n두 번째 줄"
	for name, c := range map[string]struct {
		target Atom
		typ    Atom
	}{
		"UTF8_STRING":              {tUTF8, tUTF8},
		"text/plain;charset=utf-8": {tPlainUTF8, tPlainUTF8},
		"text/plain":               {tPlain, tPlain},
		// TEXT는 UTF-8로 주고 형식은 UTF8_STRING으로 밝힌다.
		"TEXT": {tText, tUTF8},
	} {
		d := newFakeDisplay()
		o := newTestOwner(d, text)
		o.Request(request(c.target))
		w := d.lastWrite(t)
		if string(w.data) != text || w.typ != c.typ || w.format != 8 || w.property != tProp {
			t.Errorf("%s: write %+v", name, w)
		}
		if o.Texts() != 1 {
			t.Errorf("%s: texts %d", name, o.Texts())
		}
		if n := d.lastNote(t); n.property != tProp {
			t.Errorf("%s: notify %+v", name, n)
		}
	}
}

func TestStringIsRefusedWhenTheTextIsNotLatin1(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "한글")
	o.Request(request(AtomString))
	if n := d.lastNote(t); n.property != 0 {
		t.Fatalf("STRING of Korean text was answered: %+v", n)
	}
	// 거절한 글자 요청은 글자를 준 것이 아니다.
	if o.Texts() != 0 || len(d.writes) != 0 {
		t.Fatalf("texts %d writes %d", o.Texts(), len(d.writes))
	}
}

func TestUnknownTargetsAreRefused(t *testing.T) {
	for _, target := range []Atom{tImage, tHTML, tMultiple, 9999} {
		d := newFakeDisplay()
		o := newTestOwner(d, "abc")
		o.Request(request(target))
		if n := d.lastNote(t); n.property != 0 {
			t.Errorf("target %d was answered: %+v", target, n)
		}
		if len(d.writes) != 0 || o.Texts() != 0 {
			t.Errorf("target %d: writes %d texts %d", target, len(d.writes), o.Texts())
		}
		if got := o.Summary(); !strings.Contains(got, "refused(unsupported target)") {
			t.Errorf("summary %q", got)
		}
	}
}

func TestRequestForAnotherSelectionIsRefused(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "abc")
	r := request(tUTF8)
	r.Selection = 5
	o.Request(r)
	if n := d.lastNote(t); n.property != 0 || len(d.writes) != 0 {
		t.Fatalf("notify %+v writes %d", n, len(d.writes))
	}
}

func TestTimestampTarget(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "abc")
	o.Request(request(tTimestamp))
	w := d.lastWrite(t)
	if w.typ != AtomInteger || w.format != 32 || binary.LittleEndian.Uint32(w.data) != 1000 {
		t.Fatalf("write %+v", w)
	}
}

func TestRequestsOlderThanOwnershipAreRefused(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "abc")
	r := request(tUTF8)
	r.Time = 999
	o.Request(r)
	if n := d.lastNote(t); n.property != 0 || o.Texts() != 0 {
		t.Fatalf("older request answered: %+v", n)
	}
	// 같은 시각과 CurrentTime(0)은 받는다.
	for _, at := range []uint32{1000, 5000, 0} {
		r.Time = at
		o.Request(r)
	}
	if o.Texts() != 3 {
		t.Fatalf("texts %d, want 3", o.Texts())
	}
	// 서버 시각이 한 바퀴 돌아도 앞뒤를 가린다.
	if !timeBefore(0xFFFFFFF0, 5) || timeBefore(5, 0xFFFFFFF0) {
		t.Fatal("timeBefore does not handle wrap-around")
	}
}

func TestEmptyPropertyUsesTheTargetAsProperty(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "abc")
	r := request(tUTF8)
	r.Property = 0
	o.Request(r)
	if w := d.lastWrite(t); w.property != tUTF8 {
		t.Fatalf("property %d, want the target %d", w.property, tUTF8)
	}
}

func TestPropertyWriteFailureRefuses(t *testing.T) {
	d := newFakeDisplay()
	d.setErr = errors.New("BadAlloc")
	o := newTestOwner(d, "abc")
	o.Request(request(tUTF8))
	if n := d.lastNote(t); n.property != 0 || o.Texts() != 0 {
		t.Fatalf("notify %+v texts %d", n, o.Texts())
	}
	if !strings.Contains(o.Summary(), "BadAlloc") {
		t.Fatalf("summary %q", o.Summary())
	}
}

// 큰 글자는 INCR로 나눠 준다. 요청자가 속성을 지울 때마다 다음 조각이 오고, 길이 0 조각이 끝이다.
func TestLargeTextIsSentWithIncr(t *testing.T) {
	text := strings.Repeat("가나다라마바사", 2000) // 42000바이트
	d := newFakeDisplay()
	o := NewOwner(d, testAtoms, []byte(text), 1000, 10000)
	o.Request(request(tUTF8))
	w := d.lastWrite(t)
	if w.typ != tIncr || w.format != 32 || binary.LittleEndian.Uint32(w.data) != uint32(len(text)) {
		t.Fatalf("INCR announcement %+v", w)
	}
	if n := d.lastNote(t); n.property != tProp {
		t.Fatalf("notify %+v", n)
	}
	if !d.watching[testRequestor] {
		t.Fatal("the requestor's property changes are not watched")
	}
	if o.Texts() != 0 {
		t.Fatal("INCR start counted as served")
	}
	var got []byte
	parts := 0
	del := PropertyChange{Window: testRequestor, Atom: tProp, Deleted: true}
	for i := 0; i < 50 && o.Texts() == 0; i++ {
		// 요청자가 속성을 지우면 다음 조각이 쓰인다.
		before := len(d.writes)
		o.Property(PropertyChange{Window: testRequestor, Atom: tProp}) // 새 값 알림은 무시한다
		if len(d.writes) != before {
			t.Fatal("a NewValue notification triggered a write")
		}
		o.Property(del)
		if o.Texts() == 0 && len(d.writes) == before {
			t.Fatal("deleting the property did not produce the next part")
		}
		if o.Texts() == 0 {
			p := d.lastWrite(t)
			if p.typ != tUTF8 || p.format != 8 || len(p.data) > 10000 {
				t.Fatalf("part %+v", p)
			}
			got = append(got, p.data...)
			parts++
		}
	}
	if string(got) != text {
		t.Fatalf("reassembled %d bytes, want %d", len(got), len(text))
	}
	// 마지막 조각은 길이 0이고, 그것을 지운 뒤에야 끝난다. 42000바이트는 5조각이다(4개 가득 + 나머지 + 빈 조각).
	if parts != 6 || len(d.lastWrite(t).data) != 0 {
		t.Fatalf("parts %d, last length %d", parts, len(d.lastWrite(t).data))
	}
	if o.Texts() != 1 || d.watching[testRequestor] {
		t.Fatalf("texts %d watching %v", o.Texts(), d.watching[testRequestor])
	}
	// 끝난 전송의 속성 삭제는 더 쓰지 않는다.
	n := len(d.writes)
	o.Property(del)
	if len(d.writes) != n {
		t.Fatal("wrote after the transfer ended")
	}
}

// 8 MiB 상한 글자도 서버가 받는 요청 크기로 나눠 보낼 수 있어야 한다.
func TestIncrCarriesTheLargestAllowedText(t *testing.T) {
	text := bytes.Repeat([]byte("한"), 8<<20/3)
	d := newFakeDisplay()
	o := NewOwner(d, testAtoms, text, 1000, 262140-256)
	o.Request(request(tUTF8))
	var got []byte
	del := PropertyChange{Window: testRequestor, Atom: tProp, Deleted: true}
	for o.Texts() == 0 {
		o.Property(del)
		if w := d.lastWrite(t); w.typ == tUTF8 {
			got = append(got, w.data...)
		}
	}
	if !bytes.Equal(got, text) {
		t.Fatalf("reassembled %d bytes, want %d", len(got), len(text))
	}
}

func TestIncrFailureStopsTheTransfer(t *testing.T) {
	d := newFakeDisplay()
	o := NewOwner(d, testAtoms, bytes.Repeat([]byte("a"), 9000), 1000, 4096)
	o.Request(request(tUTF8))
	d.setErr = errors.New("BadWindow")
	o.Property(PropertyChange{Window: testRequestor, Atom: tProp, Deleted: true})
	if o.Texts() != 0 || d.watching[testRequestor] || len(o.incr) != 0 {
		t.Fatalf("texts %d watching %v in-flight %d", o.Texts(), d.watching[testRequestor], len(o.incr))
	}
	if !strings.Contains(o.Summary(), "incr failed") {
		t.Fatalf("summary %q", o.Summary())
	}
}

// --- 끝 판정(Serve) ---

func serveInBackground(o *Owner, w Wait) (chan Event, chan error) {
	events := make(chan Event, 16)
	done := make(chan error, 1)
	go func() { done <- o.Serve(events, w) }()
	return events, done
}

func within(t *testing.T, done chan error, limit time.Duration) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("Serve did not return within %v", limit)
		return nil
	}
}

var shortWait = Wait{Deadline: 800 * time.Millisecond, Stall: 300 * time.Millisecond, Quiet: 60 * time.Millisecond}

func TestServeEndsAfterTheTextAndAQuietPeriod(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "홍")
	events, done := serveInBackground(o, shortWait)
	begin := time.Now()
	events <- request(tTargets)
	events <- request(tUTF8)
	if err := within(t, done, time.Second); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(begin); took < shortWait.Quiet {
		t.Fatalf("ended after %v, before the quiet period %v", took, shortWait.Quiet)
	}
	if o.Texts() != 1 {
		t.Fatalf("texts %d", o.Texts())
	}
}

// 형식 질문만 온 것은 끝이 아니다. 글자 요청이 조용한 시간보다 한참 늦게 와도 소유자가 살아서 글자를 줘야 한다.
// xclip은 이것을 시간으로 짐작해서 느린 컴퓨터에서 글자를 잃거나 이전 클립보드를 줬다.
func TestServeKeepsWaitingAfterOnlyAFormatQuery(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "길")
	events, done := serveInBackground(o, shortWait)
	events <- request(tTargets)
	select {
	case err := <-done:
		t.Fatalf("Serve ended after only TARGETS: %v", err)
	case <-time.After(5 * shortWait.Quiet):
	}
	events <- request(tUTF8)
	if err := within(t, done, time.Second); err != nil {
		t.Fatal(err)
	}
	if w := d.lastWrite(t); string(w.data) != "길" {
		t.Fatalf("write %+v", w)
	}
}

func TestServeFailsWhenOnlyFormatsWereRequested(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "사")
	o.Mark("ready")
	events, done := serveInBackground(o, Wait{Deadline: 150 * time.Millisecond, Stall: 50 * time.Millisecond, Quiet: 20 * time.Millisecond})
	events <- request(tTargets)
	err := within(t, done, time.Second)
	if !errors.Is(err, ErrNotRead) {
		t.Fatalf("error %v", err)
	}
	for _, want := range []string{"formats but never for the text", "TARGETS@", "after 1"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func TestServeFailsWhenNothingWasRequested(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "사")
	_, done := serveInBackground(o, Wait{Deadline: 100 * time.Millisecond, Stall: 50 * time.Millisecond, Quiet: 20 * time.Millisecond})
	err := within(t, done, time.Second)
	if !errors.Is(err, ErrNotRead) || !strings.Contains(err.Error(), "no request at all") || !strings.Contains(err.Error(), "no requests") {
		t.Fatalf("error %v", err)
	}
}

// 같은 붙여넣기가 글자를 한 번 더 읽어도 소유자가 아직 있어서 같은 글자를 준다.
func TestServeAnswersASecondReadInsideTheQuietPeriod(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "홍")
	events, done := serveInBackground(o, Wait{Deadline: time.Second, Stall: time.Second, Quiet: 150 * time.Millisecond})
	events <- request(tUTF8)
	time.Sleep(80 * time.Millisecond)
	events <- request(tPlainUTF8)
	if err := within(t, done, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if o.Texts() != 2 {
		t.Fatalf("texts %d, want 2", o.Texts())
	}
}

func TestServeStopsWhenAnotherApplicationTakesTheClipboard(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "홍")
	events, done := serveInBackground(o, shortWait)
	events <- request(tTargets)
	events <- Clear{Selection: tClipboard}
	err := within(t, done, time.Second)
	if !errors.Is(err, ErrCleared) {
		t.Fatalf("error %v", err)
	}
	if !o.Cleared() {
		t.Fatal("Cleared is false")
	}
	// 글자를 준 뒤에 빼앗기면 이미 읽힌 것이므로 정상이다.
	o2 := newTestOwner(newFakeDisplay(), "홍")
	events, done = serveInBackground(o2, shortWait)
	events <- request(tUTF8)
	events <- Clear{Selection: tClipboard}
	if err := within(t, done, time.Second); err != nil {
		t.Fatalf("clear after the text: %v", err)
	}
	if !o2.Cleared() {
		t.Fatal("Cleared is false after the text")
	}
}

func TestServeReportsAClosedConnection(t *testing.T) {
	o := newTestOwner(newFakeDisplay(), "홍")
	events, done := serveInBackground(o, shortWait)
	events <- request(tTargets)
	close(events)
	if err := within(t, done, time.Second); !errors.Is(err, ErrClosed) || !strings.Contains(err.Error(), "TARGETS") {
		t.Fatalf("error %v", err)
	}
}

// INCR 전송이 도는 동안에는 조용한 시간이 지나도 끝내지 않고, 조각이 오가는 한 기한도 늘어난다.
func TestServeWaitsForAnIncrTransferToFinish(t *testing.T) {
	d := newFakeDisplay()
	o := NewOwner(d, testAtoms, bytes.Repeat([]byte("a"), 9000), 1000, 4096)
	events, done := serveInBackground(o, Wait{Deadline: 200 * time.Millisecond, Stall: 200 * time.Millisecond, Quiet: 30 * time.Millisecond})
	events <- request(tUTF8)
	del := PropertyChange{Window: testRequestor, Atom: tProp, Deleted: true}
	// 기한(200ms)보다 오래 걸려도 조각이 계속 오가면 기다린다.
	for i := 0; i < 4; i++ {
		time.Sleep(90 * time.Millisecond)
		events <- del
	}
	select {
	case err := <-done:
		t.Fatalf("Serve ended mid-transfer: %v", err)
	default:
	}
	// 조각은 4096, 4096, 808바이트와 빈 조각이다. 위에서 넷을 지웠으니 빈 조각을 지우면 끝난다.
	events <- del
	if err := within(t, done, time.Second); err != nil {
		t.Fatal(err)
	}
	if o.Texts() != 1 {
		t.Fatalf("texts %d", o.Texts())
	}
}

func TestServeGivesUpOnAStalledIncrTransfer(t *testing.T) {
	o := NewOwner(newFakeDisplay(), testAtoms, bytes.Repeat([]byte("a"), 9000), 1000, 4096)
	events, done := serveInBackground(o, Wait{Deadline: 100 * time.Millisecond, Stall: 100 * time.Millisecond, Quiet: 20 * time.Millisecond})
	events <- request(tUTF8)
	err := within(t, done, time.Second)
	if !errors.Is(err, ErrNotRead) || !strings.Contains(err.Error(), "INCR transfer did not finish") {
		t.Fatalf("error %v", err)
	}
}

func TestHoldServesUntilClipboardIsTaken(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "이전 글")
	events, done := serveInBackground(o, Wait{Hold: true})
	for i := 0; i < 3; i++ {
		events <- request(tUTF8)
	}
	select {
	case err := <-done:
		t.Fatalf("Hold ended by itself: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	events <- Clear{Selection: tClipboard}
	if err := within(t, done, time.Second); err != nil {
		t.Fatal(err)
	}
	if o.Texts() != 3 {
		t.Fatalf("texts %d", o.Texts())
	}
}

func TestSummaryListsTheRequestOrder(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "abc")
	o.Mark("ready")
	o.Request(request(tTargets))
	o.Request(request(tUTF8))
	o.Request(request(tImage))
	got := o.Summary()
	var order []string
	for _, f := range strings.Split(got, "; ") {
		order = append(order, f[:strings.Index(f, "@")])
	}
	if want := "ready TARGETS UTF8_STRING image/png"; strings.Join(order, " ") != want {
		t.Fatalf("summary %q, order %q want %q", got, order, want)
	}
	for _, want := range []string{"TARGETS@", ":targets", ":text 3 bytes", ":refused(unsupported target)"} {
		if !strings.Contains(got, want) {
			t.Errorf("summary %q lacks %q", got, want)
		}
	}
	_ = fmt.Sprint(got)
}

// 글자를 준 뒤에도 형식 질문이 이어지는 동안은 끝내지 않는다. 마지막 요청을 처리한 때부터 조용한 시간을 잰다.
func TestServeStaysWhileFormatQueriesContinueAfterTheText(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "홍")
	events, done := serveInBackground(o, shortWait)
	events <- request(tUTF8)
	for range 4 {
		time.Sleep(shortWait.Quiet * 2 / 3)
		events <- request(tTargets)
	}
	select {
	case err := <-done:
		t.Fatalf("Serve ended while requests were still coming: %v", err)
	default:
	}
	begin := time.Now()
	if err := within(t, done, time.Second); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(begin); took < shortWait.Quiet/2 {
		t.Fatalf("ended %v after the last request, before the quiet period", took)
	}
	if o.Texts() != 1 {
		t.Fatalf("texts %d", o.Texts())
	}
}

// Finish는 서버가 표식 앞에 이미 보낸 요청에 답한다. 답이 없으면 요청한 앱의 클립보드 읽기가 영영 막힌다.
func TestFinishAnswersRequestsSentBeforeTheBarrier(t *testing.T) {
	d := newFakeDisplay()
	events := make(chan Event, 8)
	d.barrierTo = events
	d.beforeBarrier = []Event{request(tTargets), request(tUTF8)}
	o := newTestOwner(d, "홍")
	if err := o.Finish(events, true, time.Second); err != nil {
		t.Fatal(err)
	}
	if len(d.notes) != 2 || d.notes[0].property == 0 || d.notes[1].property == 0 {
		t.Fatalf("the requests were not answered: %+v", d.notes)
	}
	if w := d.lastWrite(t); string(w.data) != "홍" {
		t.Fatalf("write %+v", w)
	}
	if len(d.releases) != 1 || d.releases[0] != 1000 {
		t.Fatalf("releases %v, want one at the acquired time", d.releases)
	}
}

// 소유권을 놓은 다음에 표식을 요청해야 한다. 순서가 바뀌면 놓기 전에 도착한 요청을 표식이 못 덮는다.
func TestFinishReleasesBeforeRequestingTheBarrier(t *testing.T) {
	d := newFakeDisplay()
	events := make(chan Event, 8)
	var order []string
	d.barrierTo = events
	d.onRelease = func() { order = append(order, "release") }
	d.onBarrierCall = func() { order = append(order, "barrier") }
	o := newTestOwner(d, "홍")
	if err := o.Finish(events, true, time.Second); err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "release,barrier" {
		t.Fatalf("order %v", order)
	}
}

func TestFinishDoesNotReleaseWhenAskedNotToOrAlreadyCleared(t *testing.T) {
	for _, tc := range []struct {
		name    string
		release bool
		clear   bool
	}{{"not asked", false, false}, {"cleared by another application", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			d := newFakeDisplay()
			events := make(chan Event, 8)
			d.barrierTo = events
			o := newTestOwner(d, "홍")
			if tc.clear {
				o.dispatch(Clear{Selection: tClipboard})
			}
			if err := o.Finish(events, tc.release, time.Second); err != nil {
				t.Fatal(err)
			}
			if len(d.releases) != 0 {
				t.Fatalf("released %v", d.releases)
			}
			if d.barriers != 1 {
				t.Fatalf("barriers %d, the pending requests still have to be drained", d.barriers)
			}
		})
	}
}

// 놓기에 실패해도 표식까지는 받아야 한다. 이미 온 요청을 답 없이 두면 안 된다.
func TestFinishDrainsEvenWhenReleaseFails(t *testing.T) {
	d := newFakeDisplay()
	events := make(chan Event, 8)
	d.barrierTo = events
	d.beforeBarrier = []Event{request(tUTF8)}
	d.releaseErr = errors.New("boom")
	o := newTestOwner(d, "홍")
	err := o.Finish(events, true, time.Second)
	if err == nil || !strings.Contains(err.Error(), "release the clipboard") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error %v", err)
	}
	if len(d.notes) != 1 {
		t.Fatalf("the request before the barrier was not answered: %+v", d.notes)
	}
}

func TestFinishGivesUpWithoutABarrier(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "홍")
	events := make(chan Event)
	err := o.Finish(events, false, 40*time.Millisecond)
	if !errors.Is(err, ErrNoBarrier) {
		t.Fatalf("error %v", err)
	}
}

func TestFinishReportsABarrierRequestFailure(t *testing.T) {
	d := newFakeDisplay()
	d.barrierErr = errors.New("no window")
	o := newTestOwner(d, "홍")
	err := o.Finish(make(chan Event), true, time.Second)
	if err == nil || !strings.Contains(err.Error(), "request the barrier") || !strings.Contains(err.Error(), "no window") {
		t.Fatalf("error %v", err)
	}
}

func TestFinishReportsAClosedConnection(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "홍")
	events := make(chan Event)
	close(events)
	err := o.Finish(events, false, time.Second)
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("error %v", err)
	}
}

func TestServeNudgesTheRequestorWhileItIsQuiet(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "홍")
	w := Wait{Deadline: 2 * time.Second, Stall: time.Second, Quiet: 200 * time.Millisecond, Nudge: 20 * time.Millisecond}
	events, done := serveInBackground(o, w)
	events <- request(tTargets)
	events <- request(tUTF8)
	if err := within(t, done, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	n := d.nudgeCount()
	// 조용한 시간 200ms 동안 20ms 간격이면 여러 번이다. 시간이 흔들려도 3번은 넘는다.
	if n < 3 || n > 11 {
		t.Fatalf("nudged %d times in a quiet period of %v every %v", n, w.Quiet, w.Nudge)
	}
	for _, win := range d.nudged {
		if win != testRequestor {
			t.Fatalf("nudged window %d, want the requestor %d", win, testRequestor)
		}
	}
	if !strings.Contains(o.Summary(), "nudged") {
		t.Fatalf("summary does not tell the nudges: %s", o.Summary())
	}
}

func TestServeDoesNotNudgeWhenTurnedOffOrBeforeTheTextWasServed(t *testing.T) {
	// 깨우기를 끄면 깨우지 않는다.
	d := newFakeDisplay()
	o := newTestOwner(d, "홍")
	events, done := serveInBackground(o, shortWait)
	events <- request(tTargets)
	events <- request(tUTF8)
	if err := within(t, done, time.Second); err != nil {
		t.Fatal(err)
	}
	if n := d.nudgeCount(); n != 0 {
		t.Fatalf("nudged %d times while turned off", n)
	}
	// 글자를 주기 전(형식 질문만 온 동안)에는 기한을 기다릴 뿐 깨우지 않는다. 앱이 글자를 안 읽은 것이다.
	d = newFakeDisplay()
	o = newTestOwner(d, "홍")
	w := Wait{Deadline: 150 * time.Millisecond, Stall: time.Second, Quiet: 20 * time.Millisecond, Nudge: 10 * time.Millisecond}
	events, done = serveInBackground(o, w)
	events <- request(tTargets)
	if err := within(t, done, time.Second); !errors.Is(err, ErrNotRead) {
		t.Fatalf("got %v, want ErrNotRead", err)
	}
	if n := d.nudgeCount(); n != 0 {
		t.Fatalf("nudged %d times before the text was served", n)
	}
}

func TestServeRestartsTheQuietPeriodAndNudgingOnANewRequest(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "홍")
	w := Wait{Deadline: 2 * time.Second, Stall: time.Second, Quiet: 120 * time.Millisecond, Nudge: 30 * time.Millisecond}
	events, done := serveInBackground(o, w)
	events <- request(tTargets)
	events <- request(tUTF8)
	time.Sleep(80 * time.Millisecond)
	before := d.nudgeCount()
	if before < 1 {
		t.Fatalf("no nudge in 80ms (every %v)", w.Nudge)
	}
	// 늦게 온 요청도 받고, 그 뒤 조용한 시간을 처음부터 다시 잰다.
	events <- request(tTargets)
	begin := time.Now()
	if err := within(t, done, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(begin); took < w.Quiet-20*time.Millisecond {
		t.Fatalf("ended %v after the late request, before the quiet period %v", took, w.Quiet)
	}
}

func TestServeKeepsGoingWhenANudgeFails(t *testing.T) {
	d := newFakeDisplay()
	d.nudgeErr = errors.New("connection reset")
	o := newTestOwner(d, "홍")
	w := Wait{Deadline: 2 * time.Second, Stall: time.Second, Quiet: 100 * time.Millisecond, Nudge: 20 * time.Millisecond}
	events, done := serveInBackground(o, w)
	events <- request(tTargets)
	events <- request(tUTF8)
	if err := within(t, done, 2*time.Second); err != nil {
		t.Fatalf("a failed nudge ended the paste with %v", err)
	}
	if !strings.Contains(o.Summary(), "nudge") || !strings.Contains(o.Summary(), "connection reset") {
		t.Fatalf("the failed nudge is not in the summary: %s", o.Summary())
	}
}

func TestServeWaitsLongerWhenTheTextWasReadOnlyOnce(t *testing.T) {
	w := Wait{Deadline: 2 * time.Second, Stall: time.Second, Quiet: 60 * time.Millisecond, QuietOnce: 400 * time.Millisecond}
	// 글자를 한 번 읽고 멈추면 QuietOnce가 지나야 끝난다.
	d := newFakeDisplay()
	o := newTestOwner(d, "홍")
	events, done := serveInBackground(o, w)
	begin := time.Now()
	events <- request(tTargets)
	events <- request(tUTF8)
	if err := within(t, done, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(begin); took < w.QuietOnce-20*time.Millisecond {
		t.Fatalf("a text read once ended after %v, before %v", took, w.QuietOnce)
	}
	// 글자를 두 번 읽으면 짧은 Quiet로 끝난다.
	d = newFakeDisplay()
	o = newTestOwner(d, "홍")
	events, done = serveInBackground(o, w)
	begin = time.Now()
	events <- request(tTargets)
	events <- request(tUTF8)
	events <- request(tTargets)
	events <- request(tUTF8)
	if err := within(t, done, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(begin); took >= w.QuietOnce {
		t.Fatalf("a text read twice still waited %v (quiet %v, once %v)", took, w.Quiet, w.QuietOnce)
	}
}

func TestServeGivesALateSecondReadTheTextAfterASlowPause(t *testing.T) {
	// 첫 읽기 뒤 0.2초 멈췄다가 두 번째 읽기가 오면 같은 글자를 받고, 그 뒤에는 짧은 Quiet로 끝난다.
	w := Wait{Deadline: 2 * time.Second, Stall: time.Second, Quiet: 60 * time.Millisecond, QuietOnce: 400 * time.Millisecond}
	d := newFakeDisplay()
	o := newTestOwner(d, "홍")
	events, done := serveInBackground(o, w)
	events <- request(tTargets)
	events <- request(tUTF8)
	time.Sleep(200 * time.Millisecond)
	events <- request(tUTF8)
	if err := within(t, done, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if o.Texts() != 2 {
		t.Fatalf("texts %d, want 2", o.Texts())
	}
}

func TestServeStopsNudgingAfterAnXErrorAndTellsItOnce(t *testing.T) {
	d := newFakeDisplay()
	o := newTestOwner(d, "홍")
	w := Wait{Deadline: 2 * time.Second, Stall: time.Second, Quiet: 200 * time.Millisecond, Nudge: 20 * time.Millisecond}
	events, done := serveInBackground(o, w)
	events <- request(tTargets)
	events <- request(tUTF8)
	time.Sleep(50 * time.Millisecond)
	// 요청자 창이 사라진 뒤 깨우기마다 같은 오류가 온다.
	for i := 0; i < 5; i++ {
		events <- XError{Err: fmt.Errorf("BadWindow {NiceName: Window, Sequence: %d, BadValue: 7}", 40+i)}
	}
	if err := within(t, done, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(o.Summary(), "BadWindow {"); n != 1 {
		t.Fatalf("the same error is in the summary %d times: %s", n, o.Summary())
	}
	nudged := d.nudgeCount()
	if nudged > 4 {
		t.Fatalf("nudging went on after the error: %d nudges", nudged)
	}
}
