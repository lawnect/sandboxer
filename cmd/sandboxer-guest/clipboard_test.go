package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawnect/sandboxer/internal/xclipboard"
)

// 시험 실행 파일을 "clipboard hold"로 다시 불러 spawnHolder가 띄우는 떼어 낸 소유자 프로세스를 흉내 낸다.
// 동작은 SANDBOXER_FAKE_HOLD가 정한다(owned·superseded·error·crash·hang).
func TestMain(m *testing.M) {
	if len(os.Args) >= 3 && os.Args[1] == "clipboard" && os.Args[2] == "hold" && os.Getenv("SANDBOXER_FAKE_HOLD") != "" {
		os.Exit(fakeHolder(os.Getenv("SANDBOXER_FAKE_HOLD"), os.Args[3:]))
	}
	os.Exit(m.Run())
}

func fakeHolder(mode string, args []string) int {
	text, _ := io.ReadAll(os.Stdin)
	if out := os.Getenv("SANDBOXER_FAKE_HOLD_OUT"); out != "" {
		_ = os.WriteFile(out, append([]byte(strings.Join(args, " ")+"\n"), text...), 0600)
	}
	switch mode {
	case "owned":
		os.Stdout.WriteString("owned\n")
		time.Sleep(300 * time.Millisecond) // 부른 쪽이 기다리지 않고 돌아가도 자식은 살아 있어야 한다
		return 0
	case "superseded":
		os.Stdout.WriteString("superseded\n")
	case "error":
		os.Stdout.WriteString("error: boom\n")
		return 1
	case "crash":
		return 2
	case "hang":
		time.Sleep(10 * time.Second)
	}
	return 0
}

// 시험용 원자 번호.
const (
	fClipboard xclipboard.Atom = 1 + iota
	fTargets
	fTimestamp
	fMultiple
	fIncr
	fUTF8
	fText
	fPlain
	fPlainUTF8
)

// fakeX는 xclipboard.Backend의 가짜다. 앱이 보내는 요청은 fakeApp이 이벤트로 넣는다.
type fakeX struct {
	events     chan xclipboard.Event
	previous   []byte
	readErr    error
	acquireErr error
	acquired   uint32

	auto    bool          // Acquire가 끝나면 앱이 형식 질문과 글자 요청을 바로 보낸다
	running *atomic.Int32 // 지금 열려 있는 붙여넣기 수. 닫으면 줄어든다.

	mu     sync.Mutex
	texts  [][]byte // 속성에 쓴 글자
	since  []uint32
	closed atomic.Int32
}

func newFakeX() *fakeX {
	return &fakeX{events: make(chan xclipboard.Event, 16), acquired: 4000}
}

func (f *fakeX) SetProperty(window xclipboard.Window, property, typ xclipboard.Atom, format uint8, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if typ == fUTF8 || typ == fPlainUTF8 || typ == fPlain {
		f.texts = append(f.texts, append([]byte(nil), data...))
	}
	return nil
}
func (f *fakeX) Notify(req xclipboard.Request, property xclipboard.Atom) error { return nil }
func (f *fakeX) WatchProperty(w xclipboard.Window, on bool) error              { return nil }
func (f *fakeX) AtomName(a xclipboard.Atom) string                             { return "" }
func (f *fakeX) Release(uint32) error                                          { return nil }
func (f *fakeX) Nudge(xclipboard.Window) error                                 { return nil }

// Barrier는 서버가 표식 앞에 이미 보낸 이벤트를 모두 낸 뒤 표식을 보내는 것을 흉내 낸다.
func (f *fakeX) Barrier() error {
	f.events <- xclipboard.Barrier{}
	return nil
}
func (f *fakeX) Atoms() xclipboard.Atoms {
	return xclipboard.Atoms{Clipboard: fClipboard, Targets: fTargets, Timestamp: fTimestamp, Multiple: fMultiple, Incr: fIncr,
		UTF8String: fUTF8, Text: fText, TextPlain: fPlain, TextPlainUTF8: fPlainUTF8}
}
func (f *fakeX) MaxChunk() int                   { return 1 << 20 }
func (f *fakeX) Events() <-chan xclipboard.Event { return f.events }
func (f *fakeX) Close() {
	f.closed.Add(1)
	if f.running != nil {
		f.running.Add(-1)
	}
}
func (f *fakeX) ReadText(int, time.Duration) ([]byte, error) { return f.previous, f.readErr }
func (f *fakeX) Acquire(since uint32) (uint32, error) {
	f.mu.Lock()
	f.since = append(f.since, since)
	f.mu.Unlock()
	if f.acquireErr != nil {
		return 0, f.acquireErr
	}
	if f.auto {
		f.events <- req(fTargets)
		f.events <- req(fUTF8)
	}
	if since != 0 {
		return since, nil
	}
	return f.acquired, nil
}

func (f *fakeX) pasted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, t := range f.texts {
		out = append(out, string(t))
	}
	return out
}

func req(target xclipboard.Atom) xclipboard.Request {
	return xclipboard.Request{Requestor: 9, Selection: fClipboard, Target: target, Property: 77}
}

// fakeReady는 ready 알림을 받으면 가짜 앱이 요청을 보낸다.
//   - 기본: 형식 질문(TARGETS) 뒤 글자(UTF8_STRING)를 요청한다. gap은 두 요청 사이다.
//   - formatsOnly: 형식 질문만 하고 글자는 요청하지 않는다.
//   - silent: 아무 요청도 하지 않는다.
type fakeReady struct {
	x           *fakeX
	gap         time.Duration
	formatsOnly bool
	silent      bool
	mu          sync.Mutex
	got         []string
	app         sync.WaitGroup
}

func (r *fakeReady) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.got = append(r.got, string(p))
	r.mu.Unlock()
	if r.silent {
		return len(p), nil
	}
	r.app.Add(1)
	go func() {
		defer r.app.Done()
		r.x.events <- req(fTargets)
		if r.formatsOnly {
			return
		}
		time.Sleep(r.gap)
		r.x.events <- req(fUTF8)
	}()
	return len(p), nil
}

// 가짜 X 연결·되돌리기를 끼우고 기다리는 시간을 줄인다. 되돌리기 호출은 restores에 쌓인다.
type restoreCall struct {
	text  string
	since uint32
}

func useFakeX(t *testing.T) (*fakeX, *[]restoreCall) {
	t.Helper()
	f := newFakeX()
	var restores []restoreCall
	oldDial, oldRestore := dialX, restoreClipboard
	oldRead, oldBase, oldStall, oldQuiet, oldOnce, oldLockWait, oldLockPath := readTimeout, pasteBaseWait, pasteStallWait, pasteQuietWait, pasteQuietOnceWait, lockWait, lockPath
	dialX = func() (xclipboard.Backend, error) { return f, nil }
	restoreClipboard = func(previous []byte, since uint32) error {
		restores = append(restores, restoreCall{string(previous), since})
		return nil
	}
	readTimeout, pasteBaseWait, pasteStallWait, pasteQuietWait, pasteQuietOnceWait, lockWait = 2*time.Second, time.Second, 300*time.Millisecond, 60*time.Millisecond, 60*time.Millisecond, 5*time.Second
	lockPath = filepath.Join(t.TempDir(), "input.lock")
	t.Cleanup(func() {
		dialX, restoreClipboard = oldDial, oldRestore
		readTimeout, pasteBaseWait, pasteStallWait, pasteQuietWait, pasteQuietOnceWait, lockWait, lockPath = oldRead, oldBase, oldStall, oldQuiet, oldOnce, oldLockWait, oldLockPath
	})
	return f, &restores
}

func TestPasteGivesTextAndRestoresTheClipboard(t *testing.T) {
	x, restores := useFakeX(t)
	x.previous = []byte("이용자가 복사한 글")
	ready := &fakeReady{x: x, gap: 5 * time.Millisecond}
	if err := pasteText([]byte("홍길동 변호사"), ready); err != nil {
		t.Fatal(err)
	}
	ready.app.Wait()
	// 호스트에는 소유자가 준비됐다는 한 줄만 알린다. 키를 다시 누르게 하는 두 번째 알림은 없다.
	if len(ready.got) != 1 || ready.got[0] != "ready\n" {
		t.Fatalf("ready %q", ready.got)
	}
	if got := x.pasted(); len(got) != 1 || got[0] != "홍길동 변호사" {
		t.Fatalf("pasted %q", got)
	}
	// 글자를 준 뒤에 이전 클립보드를 되돌린다. 되돌릴 때는 소유권을 얻은 시각을 같이 넘긴다.
	if len(*restores) != 1 || (*restores)[0].text != "이용자가 복사한 글" || (*restores)[0].since != 4000 {
		t.Fatalf("restores %+v", *restores)
	}
	if x.closed.Load() != 1 {
		t.Fatalf("connection closed %d times", x.closed.Load())
	}
}

// 형식 질문 뒤 글자 요청이 조용한 시간(pasteQuietWait)보다 한참 늦게 와도 소유자가 살아 있어 글자를 준다.
// 이전 방식은 첫 요청 뒤 일정 시간만 기다려서 느린 컴퓨터에서 글자 요청이 올 때 소유자가 사라지고 이전 클립보드가 되돌아와 있었다.
func TestPasteWaitsForTheTextRequestAfterAFormatQuery(t *testing.T) {
	x, restores := useFakeX(t)
	x.previous = []byte("이용자가 복사한 글")
	ready := &fakeReady{x: x, gap: 6 * pasteQuietWait}
	if err := pasteText([]byte("길"), ready); err != nil {
		t.Fatal(err)
	}
	if got := x.pasted(); len(got) != 1 || got[0] != "길" {
		t.Fatalf("pasted %q", got)
	}
	// 글자를 받은 뒤에 되돌린다. 그 전에 되돌렸다면 늦은 요청이 이용자의 글을 받았을 것이다.
	if len(*restores) != 1 {
		t.Fatalf("restores %+v", *restores)
	}
}

// 형식만 묻고 글자는 끝내 가져가지 않으면 오류로 끝난다. 키를 다시 누르라는 알림은 없고, 이전 클립보드도 되돌리지 않는다.
func TestPasteFailsWhenOnlyTheFormatsWereRequested(t *testing.T) {
	x, restores := useFakeX(t)
	x.previous = []byte("keep")
	pasteBaseWait, pasteStallWait = 150*time.Millisecond, 50*time.Millisecond
	ready := &fakeReady{x: x, formatsOnly: true}
	err := pasteText([]byte("abc"), ready)
	ready.app.Wait()
	if !errors.Is(err, xclipboard.ErrNotRead) || !strings.Contains(err.Error(), "TARGETS") || !strings.Contains(err.Error(), "never for the text") {
		t.Fatalf("error %v", err)
	}
	if len(ready.got) != 1 {
		t.Fatalf("ready written %d times, want 1", len(ready.got))
	}
	if len(*restores) != 0 || len(x.pasted()) != 0 {
		t.Fatalf("restores %+v pasted %q", *restores, x.pasted())
	}
}

func TestPasteFailsWhenNoApplicationReads(t *testing.T) {
	x, restores := useFakeX(t)
	x.previous = []byte("keep")
	pasteBaseWait, pasteStallWait = 120*time.Millisecond, 50*time.Millisecond
	err := pasteText([]byte("abc"), &fakeReady{x: x, silent: true})
	if !errors.Is(err, xclipboard.ErrNotRead) || !strings.Contains(err.Error(), "no request at all") {
		t.Fatalf("error %v", err)
	}
	if len(*restores) != 0 {
		t.Fatalf("restores %+v", *restores)
	}
}

func TestPasteWithoutAPreviousClipboardRestoresNothing(t *testing.T) {
	x, restores := useFakeX(t)
	if err := pasteText([]byte("abc"), &fakeReady{x: x}); err != nil {
		t.Fatal(err)
	}
	if len(*restores) != 0 || len(x.pasted()) != 1 {
		t.Fatalf("restores %+v pasted %q", *restores, x.pasted())
	}
}

func TestPasteReportsADisplayThatCannotBeReached(t *testing.T) {
	useFakeX(t)
	dialX = func() (xclipboard.Backend, error) { return nil, errors.New("connection refused") }
	err := pasteText([]byte("abc"), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "connect to the display") || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("error %v", err)
	}
}

func TestPasteFailsWhenTheOwnerCannotStart(t *testing.T) {
	x, _ := useFakeX(t)
	x.acquireErr = errors.New("BadAccess")
	var ready bytes.Buffer
	err := pasteText([]byte("abc"), &ready)
	if err == nil || !strings.Contains(err.Error(), "clipboard owner did not start") {
		t.Fatalf("error %v", err)
	}
	// 소유자가 되지 못했는데 호스트가 붙여넣기 키를 누르면 이전 클립보드가 붙는다. 알리지 않는다.
	if ready.Len() != 0 {
		t.Fatalf("ready written: %q", ready.String())
	}
}

func TestPasteRejectsUnsuitableText(t *testing.T) {
	x, _ := useFakeX(t)
	for name, text := range map[string][]byte{
		"nul":     []byte("a\x00b"),
		"invalid": []byte("a\xffb"),
		"large":   bytes.Repeat([]byte("a"), maxTextBytes+1),
	} {
		if err := pasteText(text, io.Discard); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := pasteText(nil, io.Discard); err != nil {
		t.Fatal("empty text is a no-op:", err)
	}
	if len(x.pasted()) != 0 || len(x.since) != 0 {
		t.Fatalf("pasted %q acquired %v", x.pasted(), x.since)
	}
}

// 같은 시간에 붙여넣기가 둘 이상 오면 파일 잠금으로 줄을 세운다. 소유자가 둘이면 서로 덮어쓴다.
func TestPastesRunOneAtATime(t *testing.T) {
	useFakeX(t)
	var running, maxRun atomic.Int32
	dialX = func() (xclipboard.Backend, error) {
		f := newFakeX()
		f.auto, f.running = true, &running
		n := running.Add(1)
		for m := maxRun.Load(); n > m && !maxRun.CompareAndSwap(m, n); m = maxRun.Load() {
		}
		return f, nil
	}
	var wg sync.WaitGroup
	for _, text := range []string{"첫째", "둘째", "셋째"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := pasteText([]byte(text), io.Discard); err != nil {
				t.Error(text, err)
			}
		}()
	}
	wg.Wait()
	if maxRun.Load() != 1 {
		t.Fatalf("%d pastes owned the clipboard at the same time", maxRun.Load())
	}
}

func TestReadClipboardCommand(t *testing.T) {
	x, _ := useFakeX(t)
	var out bytes.Buffer
	if err := clipboardCommand([]string{"read"}, &out); err != nil || out.Len() != 0 {
		t.Fatalf("empty clipboard: %q %v", out.String(), err)
	}
	x.previous = []byte("한글 복사")
	if err := clipboardCommand([]string{"read"}, &out); err != nil || out.String() != "한글 복사" {
		t.Fatal(out.String(), err)
	}
	x.readErr = xclipboard.ErrTooLarge
	if err := clipboardCommand([]string{"read"}, io.Discard); !errors.Is(err, xclipboard.ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	for _, bad := range [][]string{nil, {"write"}, {"read", "x"}, {"hold"}} {
		if err := clipboardCommand(bad, io.Discard); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if x.closed.Load() != 3 {
		t.Fatalf("connections closed %d times, want 3 (one per read)", x.closed.Load())
	}
}

func TestInputCommandReadsStandardInput(t *testing.T) {
	x, _ := useFakeX(t)
	ready := &fakeReady{x: x}
	if err := inputCommand([]string{"text"}, strings.NewReader("표준 입력 글자"), ready); err != nil {
		t.Fatal(err)
	}
	if got := x.pasted(); len(got) != 1 || got[0] != "표준 입력 글자" {
		t.Fatalf("pasted %q", got)
	}
	// 다시 누르기(--attempts)는 없다. 옛 인자는 받지 않는다.
	for _, bad := range [][]string{nil, {"key"}, {"text", "x"}, {"text", "--attempts", "2"}, {"text", "--attempts"}, {"--attempts", "2", "text"}} {
		if err := inputCommand(bad, strings.NewReader("a"), io.Discard); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestHoldCommand(t *testing.T) {
	x, _ := useFakeX(t)
	var out bytes.Buffer
	x.events <- req(fUTF8)
	x.events <- xclipboard.Clear{Selection: fClipboard}
	if err := holdCommand([]string{"--since", "4242"}, strings.NewReader("이전 글"), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "owned\n" {
		t.Fatalf("output %q", out.String())
	}
	if got := x.pasted(); len(got) != 1 || got[0] != "이전 글" || len(x.since) != 1 || x.since[0] != 4242 {
		t.Fatalf("pasted %q since %v", got, x.since)
	}

	// 정해 둔 시각 뒤에 다른 앱이 가져갔으면 소유자가 되지 않고 알린다.
	x2, _ := useFakeX(t)
	x2.acquireErr = xclipboard.ErrSuperseded
	out.Reset()
	if err := holdCommand([]string{"--since", "1"}, strings.NewReader("x"), &out); err != nil || out.String() != "superseded\n" {
		t.Fatalf("superseded: %q %v", out.String(), err)
	}

	for _, bad := range [][]string{nil, {"--since"}, {"--since", "x"}, {"--since", "-1"}, {"--since", "4294967296"}, {"--until", "1"}, {"--since", "1", "x"}} {
		if err := holdCommand(bad, strings.NewReader("x"), io.Discard); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if err := holdCommand([]string{"--since", "1"}, strings.NewReader(""), io.Discard); err == nil {
		t.Error("empty text accepted")
	}
}

// spawnHolder는 떼어 낸 소유자 프로세스의 첫 줄(owned·superseded·오류)로 결과를 가른다.
func useFakeHolder(t *testing.T, mode string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "hold.out")
	oldSelf, oldWait := selfPath, restoreWait
	selfPath = func() (string, error) { return self, nil }
	restoreWait = 2 * time.Second
	t.Setenv("SANDBOXER_FAKE_HOLD", mode)
	t.Setenv("SANDBOXER_FAKE_HOLD_OUT", record)
	t.Cleanup(func() { selfPath, restoreWait = oldSelf, oldWait })
	return record
}

func TestSpawnHolderHandsTheTextToADetachedOwner(t *testing.T) {
	record := useFakeHolder(t, "owned")
	text := strings.Repeat("이전 클립보드 ", 50000) // 파이프 버퍼보다 큰 글자
	begin := time.Now()
	if err := spawnHolder([]byte(text), 4321); err != nil {
		t.Fatal(err)
	}
	// 소유권을 쥐었다는 알림에 돌아온다. 자식이 끝나길 기다리지 않는다(자식은 300ms 더 산다).
	if took := time.Since(begin); took > 250*time.Millisecond {
		t.Fatalf("spawnHolder waited %v for the detached owner to end", took)
	}
	got, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if want := "--since 4321\n" + text; string(got) != want {
		t.Fatalf("holder got %d bytes starting %q", len(got), got[:min(len(got), 40)])
	}
}

func TestSpawnHolderResults(t *testing.T) {
	for mode, want := range map[string]string{
		"superseded": xclipboard.ErrSuperseded.Error(),
		"error":      "clipboard holder: error: boom",
		"crash":      "exited without a result",
	} {
		useFakeHolder(t, mode)
		err := spawnHolder([]byte("x"), 1)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", mode, err, want)
		}
		if mode == "superseded" && !errors.Is(err, xclipboard.ErrSuperseded) {
			t.Errorf("superseded is not ErrSuperseded: %v", err)
		}
	}
}

func TestSpawnHolderGivesUpOnASilentHolder(t *testing.T) {
	useFakeHolder(t, "hang")
	restoreWait = 200 * time.Millisecond
	begin := time.Now()
	err := spawnHolder([]byte("x"), 1)
	if err == nil || !strings.Contains(err.Error(), "did not own the clipboard") {
		t.Fatalf("error %v", err)
	}
	if took := time.Since(begin); took > 3*time.Second {
		t.Fatalf("waited %v", took)
	}
}
