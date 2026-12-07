// Package xclipboard는 X 선택(CLIPBOARD)의 소유자와 읽는 쪽을 순수 Go로 구현한다.
//
// 게스트는 xclip을 거치지 않고 이 패키지로 클립보드 소유자가 된다. xclip은 앱이 무엇을 요청했는지(형식 질문인지
// 글자인지) 알려 주지 않아서 붙여넣기의 끝을 시간으로 짐작해야 했고, 그 짐작이 틀리면 글자가 겹치거나 사라졌다.
// 이 패키지는 SelectionRequest마다 요청 대상(target)을 알고, "글자 형식 요청을 처리했는가"로 끝을 판정한다.
//
// 요청 처리부(Owner)는 X 연결과 떼어 두었다. X 서버와 말하는 일은 Display 인터페이스 뒤에 있어서
// X 서버 없이도 대상별 응답, INCR 나누기, 끝 판정, 기한 초과, 끝낼 때 이미 온 요청에 답하기를 시험할 수 있다.
//
// 끝낼 때는 소유권을 놓고 이미 서버가 보낸 요청에 마저 답한 뒤 연결을 닫는다(Owner.Finish). 요청한 앱이
// Chromium 156처럼 요청에 시간 제한이 없으면, 답 없이 사라진 요청 하나가 그 앱의 클립보드 읽기를 영영 막는다.
//
// 요청자는 우리 답을 받고도 연결의 다음 입력이 올 때까지 처리를 미루는 일이 있다. 그래서 답마다 뜻 없는
// ClientMessage를 하나 덧붙이고, 글자를 준 뒤 요청이 멎은 동안에는 몇 ms마다 같은 메시지로 요청자를 깨운다(Wait.Nudge).
package xclipboard

import (
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// X 오류 글자에 든 요청 번호. 같은 오류를 알아볼 때 뺀다.
var sequenceNumber = regexp.MustCompile(`Sequence: \d+, `)

// Atom은 X 원자 번호, Window는 X 창 번호다.
type Atom = uint32
type Window = uint32

// X 프로토콜이 미리 정해 둔 원자.
const (
	AtomAtom    Atom = 4
	AtomInteger Atom = 19
	AtomString  Atom = 31
)

// Atoms는 소유자가 쓰는 원자 모음이다. X 서버에서 이름으로 받아 채운다.
type Atoms struct {
	Clipboard, Targets, Timestamp, Multiple, Incr Atom
	UTF8String, Text, TextPlain, TextPlainUTF8    Atom
}

// Request는 SelectionRequest 이벤트다. 앱이 선택 내용을 달라는 요청이다.
type Request struct {
	Time      uint32
	Requestor Window
	Selection Atom
	Target    Atom
	Property  Atom
}

// Event는 연결이 소유자에게 넘기는 이벤트다. Request, Clear, PropertyChange, Notify, Barrier, XError 중 하나다.
type Event interface{ isEvent() }

// Clear는 다른 앱이 선택의 소유권을 가져갔다는 알림이다(SelectionClear).
type Clear struct{ Selection Atom }

// PropertyChange는 우리가 지켜보는 창의 속성이 바뀌었다는 알림이다. INCR 전송이 이것으로 진행된다.
type PropertyChange struct {
	Window  Window
	Atom    Atom
	Deleted bool
	Time    uint32 // 바뀐 서버 시각
}

// Notify는 우리가 낸 변환 요청(ConvertSelection)에 대한 답이다. Property가 0이면 소유자가 거절한 것이다.
type Notify struct {
	Requestor Window
	Selection Atom
	Target    Atom
	Property  Atom
}

// Barrier는 Display.Barrier가 낳은 표식이다. 표식을 요청하기 전에 서버가 낸 이벤트는 모두 이 이벤트보다 먼저 온다.
type Barrier struct{}

// XError는 X 서버가 비동기로 알려 준 오류다. 소유자는 기록만 하고 계속한다.
type XError struct{ Err error }

func (Request) isEvent()        {}
func (Clear) isEvent()          {}
func (PropertyChange) isEvent() {}
func (Notify) isEvent()         {}
func (Barrier) isEvent()        {}
func (XError) isEvent()         {}

// Display는 소유자가 X 서버에 시키는 일이다. 시험에서는 가짜로 바꾼다.
type Display interface {
	// SetProperty는 요청자 창의 속성을 바꾼다. format은 8·16·32이고, data는 X 서버의 바이트 순서(리틀 엔디언)로 직렬화한 값이다.
	// 서버의 응답을 기다리지 않는 구현도 된다. 그 경우 서버의 거절은 XError 이벤트로 온다.
	SetProperty(window Window, property, typ Atom, format uint8, data []byte) error
	// Notify는 요청자에게 SelectionNotify를 보낸다. property가 0이면 거절이다.
	Notify(req Request, property Atom) error
	// WatchProperty는 요청자 창의 속성 변화 알림을 받거나 끊는다(INCR).
	WatchProperty(window Window, on bool) error
	// AtomName은 원자 이름을 돌려준다. 기록에만 쓰므로 모르면 빈 글자를 돌려줘도 된다.
	AtomName(a Atom) string
	// Release는 CLIPBOARD 소유권을 놓는다. 이미 다른 앱이 가져갔으면 건드리지 않는다. acquired는 우리가 소유권을 얻은 서버 시각이다.
	Release(acquired uint32) error
	// Nudge는 요청자 창에 뜻 없는 이벤트를 하나 보내 그 앱이 연결에 쌓인 이벤트를 처리하게 깨운다.
	// 서버의 응답을 기다리지 않는다. 앱은 모르는 이벤트를 무시한다.
	Nudge(window Window) error
	// Barrier는 표식 이벤트(Barrier)를 하나 낳게 한다. 서버는 이벤트를 낸 순서대로 보내므로,
	// 이 이벤트가 오면 그 앞서 서버가 우리에게 보낸 SelectionRequest는 모두 이미 받은 것이다.
	Barrier() error
}

// Record는 소유자가 받은 요청 하나와 처리 결과다. 실패 보고와 요청 순서 기록에 쓴다.
type Record struct {
	At      time.Duration // 소유자를 만든 때부터 잰 시각
	Target  string
	Outcome string
}

func (r Record) String() string {
	if r.Outcome == "mark" {
		return fmt.Sprintf("%s@%dms", r.Target, r.At.Milliseconds())
	}
	return fmt.Sprintf("%s@%dms:%s", r.Target, r.At.Milliseconds(), r.Outcome)
}

// 소유자가 INCR 없이 한 번에 줄 수 있는 크기의 하한. 서버가 더 작은 값을 알려 줘도 이보다는 쓴다.
const (
	minChunk        = 4096
	maxOwnerRecords = 256
	incrStaleAfter  = 30 * time.Second
)

type incrKey struct {
	window   Window
	property Atom
}

// incrState는 진행 중인 INCR 전송 하나다. 요청자가 속성을 지울 때마다 다음 조각을 쓴다.
type incrState struct {
	data     []byte
	typ      Atom
	name     string
	sent     int
	finished bool // 길이 0 조각까지 썼다. 요청자가 그것을 지우면 끝난다.
	updated  time.Time
}

// Owner는 글자 하나를 CLIPBOARD로 내주는 소유자의 요청 처리부다. 한 고루틴에서만 쓴다.
//
// 불변식: 요청마다 정확히 한 번 응답한다(SelectionNotify). 모르는 대상·거절할 때도 property 0으로 응답한다.
// 서버가 이미 보낸 요청에는 끝낼 때도 답한다(Finish).
type Owner struct {
	d        Display
	atoms    Atoms
	text     []byte
	latin1   []byte // STRING(ISO 8859-1)으로 줄 수 있을 때만 있다. 한글 같은 글자가 있으면 nil이다.
	chunk    int
	acquired uint32
	now      func() time.Time
	begin    time.Time

	incr       map[incrKey]*incrState
	requests   int       // 받은 SelectionRequest 수(표시 기록은 세지 않는다)
	texts      int       // 끝까지 전달한 글자 요청 수
	lastActive time.Time // 마지막으로 요청이나 INCR 알림을 처리한 시각. 조용한 시간은 여기서부터 잰다.
	requestor  Window    // 마지막 요청자 창. 깨울 때 쓴다.
	lastNudge  time.Time // 마지막으로 요청자를 깨운 시각
	nudges     int       // 조용한 시간 동안 요청자를 깨운 횟수
	progress   time.Time // 마지막 INCR 조각을 쓴 시각
	cleared    bool
	records    []Record
	names      map[Atom]string
}

// NewOwner는 text를 내줄 소유자를 만든다. acquired는 소유권을 얻은 서버 시각이고,
// chunk는 속성 하나에 한 번에 쓸 수 있는 최대 바이트다(이보다 큰 글자는 INCR로 나눠 준다).
func NewOwner(d Display, atoms Atoms, text []byte, acquired uint32, chunk int) *Owner {
	if chunk < minChunk {
		chunk = minChunk
	}
	o := &Owner{d: d, atoms: atoms, text: text, chunk: chunk, acquired: acquired, now: time.Now, incr: map[incrKey]*incrState{}, names: map[Atom]string{}}
	o.begin = o.now()
	o.latin1 = toLatin1(string(text))
	return o
}

// toLatin1은 모든 글자가 ISO 8859-1에 있을 때만 변환한다. 없는 글자를 '?'로 바꾸면 글자를 몰래 바꾸게 되므로 STRING을 내지 않는다.
func toLatin1(s string) []byte {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		if r > 0xFF {
			return nil
		}
		out = append(out, byte(r))
	}
	return out
}

func le32(values ...uint32) []byte {
	out := make([]byte, 4*len(values))
	for i, v := range values {
		binary.LittleEndian.PutUint32(out[4*i:], v)
	}
	return out
}

// timeBefore는 X 서버 시각(32비트, 한 바퀴 돎) a가 b보다 앞서는지 본다.
func timeBefore(a, b uint32) bool { return int32(a-b) < 0 }

// name은 원자 이름을 기록용 글자로 바꾼다.
func (o *Owner) name(a Atom) string {
	switch a {
	case 0:
		return "None"
	case o.atoms.Clipboard:
		return "CLIPBOARD"
	case o.atoms.Targets:
		return "TARGETS"
	case o.atoms.Timestamp:
		return "TIMESTAMP"
	case o.atoms.Multiple:
		return "MULTIPLE"
	case o.atoms.Incr:
		return "INCR"
	case o.atoms.UTF8String:
		return "UTF8_STRING"
	case o.atoms.Text:
		return "TEXT"
	case o.atoms.TextPlain:
		return "text/plain"
	case o.atoms.TextPlainUTF8:
		return "text/plain;charset=utf-8"
	case AtomString:
		return "STRING"
	}
	if n, ok := o.names[a]; ok {
		return n
	}
	n := o.d.AtomName(a)
	if n == "" {
		n = fmt.Sprintf("atom#%d", a)
	}
	o.names[a] = n
	return n
}

// isTextTarget은 글자를 달라는 형식인지 본다. 이 형식 요청을 처리해야 붙여넣기가 읽힌 것이다.
func (o *Owner) isTextTarget(t Atom) bool {
	switch t {
	case o.atoms.UTF8String, o.atoms.Text, o.atoms.TextPlain, o.atoms.TextPlainUTF8, AtomString:
		return true
	}
	return false
}

// targetList는 TARGETS 요청에 알려 줄 형식 목록이다.
func (o *Owner) targetList() []Atom {
	list := []Atom{o.atoms.Targets, o.atoms.Timestamp, o.atoms.UTF8String, o.atoms.TextPlainUTF8, o.atoms.TextPlain, o.atoms.Text}
	if o.latin1 != nil {
		list = append(list, AtomString)
	}
	return list
}

// payload는 글자 형식 target에 줄 바이트와 속성 형식을 돌려준다. 줄 수 없으면 ok가 false다.
func (o *Owner) payload(target Atom) (data []byte, typ Atom, ok bool) {
	switch target {
	case o.atoms.UTF8String, o.atoms.TextPlainUTF8, o.atoms.TextPlain:
		return o.text, target, true
	case o.atoms.Text:
		// TEXT는 소유자가 고른 인코딩으로 준다. UTF-8로 주고 형식은 UTF8_STRING으로 밝힌다.
		return o.text, o.atoms.UTF8String, true
	case AtomString:
		if o.latin1 != nil {
			return o.latin1, AtomString, true
		}
	}
	return nil, 0, false
}

func (o *Owner) elapsed() time.Duration { return o.now().Sub(o.begin) }

// nudge는 마지막 요청자를 깨운다. 실패해도 붙여넣기는 계속한다. 깨우기는 도움일 뿐이라 기록만 남긴다.
func (o *Owner) nudge(now time.Time) {
	o.lastNudge = now
	if err := o.d.Nudge(o.requestor); err != nil {
		o.record("nudge", "failed: "+err.Error())
		return
	}
	o.nudges++
}

func (o *Owner) record(target, outcome string) {
	if len(o.records) >= maxOwnerRecords {
		copy(o.records, o.records[1:])
		o.records = o.records[:maxOwnerRecords-1]
	}
	o.records = append(o.records, Record{At: o.elapsed(), Target: target, Outcome: outcome})
}

// Mark는 요청이 아닌 사건(예: 호스트에 준비됐다고 알린 때)을 기록에 남긴다.
func (o *Owner) Mark(what string) { o.record(what, "mark") }

// Summary는 요청 순서를 한 줄로 적는다(요청 사이는 "; "로 나눈다). 실패 보고와 게스트 로그에 쓴다.
func (o *Owner) Summary() string {
	if len(o.records) == 0 {
		return "no requests"
	}
	parts := make([]string, len(o.records))
	for i, r := range o.records {
		parts[i] = r.String()
	}
	if o.nudges > 0 {
		parts = append(parts, fmt.Sprintf("nudged %d times", o.nudges))
	}
	return strings.Join(parts, "; ")
}

// Texts는 끝까지 전달한 글자 요청 수다.
func (o *Owner) Texts() int { return o.texts }

// Cleared는 다른 앱이 소유권을 가져갔는지 돌려준다.
func (o *Owner) Cleared() bool { return o.cleared }

// refuse는 요청을 거절한다(property 0). 거절 응답을 보내지 못하면 요청자는 시간 초과를 기다리므로 실패는 기록에 남긴다.
func (o *Owner) refuse(r Request, target, why string) {
	if err := o.d.Notify(r, 0); err != nil {
		o.record(target, fmt.Sprintf("refused(%s) notify failed: %v", why, err))
		return
	}
	o.record(target, "refused("+why+")")
}

// Request는 SelectionRequest 하나에 응답한다.
func (o *Owner) Request(r Request) {
	o.requests++
	target := o.name(r.Target)
	if r.Selection != o.atoms.Clipboard {
		o.refuse(r, target, "not our selection")
		return
	}
	// ICCCM: 소유권을 얻은 때보다 앞선 시각의 요청은 거절한다. 0(CurrentTime)은 지금이다.
	if r.Time != 0 && timeBefore(r.Time, o.acquired) {
		o.refuse(r, target, "older than ownership")
		return
	}
	property := r.Property
	if property == 0 {
		// 옛 앱은 속성을 비워 보낸다. 규칙은 대상 이름을 속성으로 쓰는 것이다.
		property = r.Target
	}
	switch {
	case r.Target == o.atoms.Targets:
		o.setAndNotify(r, target, property, AtomAtom, 32, le32(o.targetList()...), "targets")
	case r.Target == o.atoms.Timestamp:
		o.setAndNotify(r, target, property, AtomInteger, 32, le32(o.acquired), "timestamp")
	case o.isTextTarget(r.Target):
		data, typ, ok := o.payload(r.Target)
		if !ok {
			o.refuse(r, target, "text not representable")
			return
		}
		if len(data) > o.chunk {
			o.startIncr(r, target, property, typ, data)
			return
		}
		if o.setAndNotify(r, target, property, typ, 8, data, fmt.Sprintf("text %d bytes", len(data))) {
			o.texts++
		}
	default:
		// MULTIPLE을 포함해 알리지 않은 형식은 거절한다.
		o.refuse(r, target, "unsupported target")
	}
}

// setAndNotify는 속성을 쓰고 알린다. 속성을 쓰지 못하면 거절로 응답한다. 성공했는지 돌려준다.
func (o *Owner) setAndNotify(r Request, target string, property, typ Atom, format uint8, data []byte, what string) bool {
	if err := o.d.SetProperty(r.Requestor, property, typ, format, data); err != nil {
		o.refuse(r, target, "property write failed: "+err.Error())
		return false
	}
	if err := o.d.Notify(r, property); err != nil {
		o.record(target, fmt.Sprintf("%s notify failed: %v", what, err))
		return false
	}
	o.record(target, what)
	return true
}

// startIncr는 한 번에 쓸 수 없는 큰 글자를 INCR로 보내기 시작한다(ICCCM 2.7.2).
// 요청자의 속성 변화를 지켜본 뒤, INCR 형식의 속성에 전체 크기를 써서 알린다. 조각은 요청자가 속성을 지울 때마다 쓴다.
func (o *Owner) startIncr(r Request, target string, property, typ Atom, data []byte) {
	o.expireIncr()
	key := incrKey{r.Requestor, property}
	if old := o.incr[key]; old != nil {
		// 같은 속성으로 새 요청이 왔다. 앞의 전송은 버린다.
		delete(o.incr, key)
		o.record(old.name, "incr superseded")
	}
	if err := o.d.WatchProperty(r.Requestor, true); err != nil {
		o.refuse(r, target, "watch failed: "+err.Error())
		return
	}
	if err := o.d.SetProperty(r.Requestor, property, o.atoms.Incr, 32, le32(uint32(len(data)))); err != nil {
		o.unwatchIfIdle(r.Requestor)
		o.refuse(r, target, "property write failed: "+err.Error())
		return
	}
	if err := o.d.Notify(r, property); err != nil {
		o.unwatchIfIdle(r.Requestor)
		o.record(target, fmt.Sprintf("incr notify failed: %v", err))
		return
	}
	now := o.now()
	o.incr[key] = &incrState{data: data, typ: typ, name: target, updated: now}
	o.progress = now
	o.record(target, fmt.Sprintf("incr start %d bytes", len(data)))
}

// expireIncr는 요청자가 속성을 지우지 않고 방치한 오래된 INCR 전송을 정리한다.
func (o *Owner) expireIncr() {
	now := o.now()
	for k, st := range o.incr {
		if now.Sub(st.updated) > incrStaleAfter {
			delete(o.incr, k)
			o.unwatchIfIdle(k.window)
			o.record(st.name, "incr expired")
		}
	}
}

// Property는 지켜보는 창의 속성 변화를 받는다. 요청자가 속성을 지우면 INCR의 다음 조각을 쓴다.
func (o *Owner) Property(p PropertyChange) {
	if !p.Deleted {
		return
	}
	key := incrKey{p.Window, p.Atom}
	st := o.incr[key]
	if st == nil {
		return
	}
	if st.finished {
		// 길이 0 조각을 요청자가 지웠다. 전송이 끝났다.
		delete(o.incr, key)
		o.unwatchIfIdle(p.Window)
		o.texts++
		o.record(st.name, fmt.Sprintf("incr done %d bytes", len(st.data)))
		return
	}
	end := min(st.sent+o.chunk, len(st.data))
	part := st.data[st.sent:end]
	if err := o.d.SetProperty(p.Window, p.Atom, st.typ, 8, part); err != nil {
		delete(o.incr, key)
		o.unwatchIfIdle(p.Window)
		o.record(st.name, fmt.Sprintf("incr failed at %d/%d bytes: %v", st.sent, len(st.data), err))
		return
	}
	now := o.now()
	st.sent = end
	st.finished = len(part) == 0
	st.updated = now
	o.progress = now
}

func (o *Owner) unwatchIfIdle(w Window) {
	for k := range o.incr {
		if k.window == w {
			return
		}
	}
	_ = o.d.WatchProperty(w, false)
}

// Wait는 Serve가 기다리는 시간 모음이다.
type Wait struct {
	// Deadline 안에 글자 요청이 끝내 처리되지 않으면 오류로 끝낸다.
	Deadline time.Duration
	// Stall은 INCR 조각이 오가는 동안 기한이 늘어나는 폭이다. 마지막 조각을 쓴 때부터 이만큼은 더 기다린다.
	Stall time.Duration
	// Quiet은 글자를 다 준 뒤 같은 붙여넣기의 추가 읽기를 기다리는 시간이다. 이 시간 동안 요청이 없으면 끝낸다.
	Quiet time.Duration
	// QuietOnce는 글자를 한 번만 읽힌 붙여넣기가 끝나기 전에 요청 없이 지나야 하는 시간이다. Quiet보다 길 때만 쓴다(0이면 Quiet).
	// Chromium은 입력칸에 붙여넣을 때 글자를 두 번 읽는다(첫 읽기 뒤 중앙값 60ms, 가장 늦어도 0.3초 안에 두 번째). 한 번만 읽고
	// 멈춘 붙여넣기는 그 앱이 0.5초 넘게 다른 일에 막혀 있는 것일 수 있고, 그때 끝내면 소유권을 놓는 바람에 붙여넣기가 버려져
	// 글자를 잃거나, 막힌 붙여넣기가 나중에 깨어나 다음 붙여넣기의 글자를 가져가 글자가 겹친다.
	QuietOnce time.Duration
	// Nudge는 글자를 준 뒤 조용한 시간 동안 요청이 없으면 이 간격마다 마지막 요청자를 깨운다. 0이면 깨우지 않는다.
	// 요청자는 우리 답을 받고도 연결의 다음 입력이 올 때까지 처리를 미루는 일이 있다(Notify를 보라).
	// 그런 요청자가 마지막 답 하나 뒤에 멈춰 있으면 붙여넣기가 끝나기 전에 풀어 준다.
	Nudge time.Duration
	// Hold는 글자를 계속 내주다가 소유권을 잃으면 끝낸다. 기한도 조용한 시간도 없다.
	Hold bool
}

// 오류. 호출자가 종류를 가려 보고하게 한다.
var (
	// ErrNotRead는 기한 안에 글자 요청이 처리되지 않았다는 뜻이다.
	ErrNotRead = errors.New("no application read the pasted text")
	// ErrCleared는 글자를 주기 전에 다른 앱이 클립보드를 가져갔다는 뜻이다.
	ErrCleared = errors.New("another application took the clipboard before the text was read")
	// ErrClosed는 X 서버 연결이 끊겼다는 뜻이다.
	ErrClosed = errors.New("the X server connection closed")
)

// dispatch는 이벤트 하나를 처리한다.
func (o *Owner) dispatch(ev Event) {
	switch e := ev.(type) {
	case Request:
		o.Request(e)
		o.lastActive = o.now()
		o.requestor = e.Requestor
	case PropertyChange:
		o.Property(e)
		o.lastActive = o.now()
	case Clear:
		if e.Selection == o.atoms.Clipboard {
			o.cleared = true
		}
	case XError:
		// 서버가 거절한 오류가 비동기로 온다. 요청자 창이 사라진 뒤의 깨우기처럼 같은 오류가 되풀이될 수 있어 한 번만 적고,
		// 마지막 요청자가 그렇게 사라졌을 수 있으니 새 요청이 올 때까지 깨우기를 멈춘다.
		// 오류마다 달라지는 요청 번호(Sequence)는 같은 오류인지 볼 때 뺀다.
		msg := sequenceNumber.ReplaceAllString(e.Err.Error(), "")
		if n := len(o.records); n == 0 || o.records[n-1].Target != "x-error" || sequenceNumber.ReplaceAllString(o.records[n-1].Outcome, "") != msg {
			o.record("x-error", e.Err.Error())
		}
		o.requestor = 0
	}
}

// ErrNoBarrier는 Finish가 표식 이벤트를 기다리다 포기했다는 뜻이다.
var ErrNoBarrier = errors.New("the X server did not deliver the barrier event")

// Finish는 붙여넣기를 끝낼 때 불러, 서버가 이미 우리에게 보낸 요청에 빠짐없이 답한 뒤 돌아온다.
//
// 요청한 앱은 요청 하나에 답이 와야 다음 요청을 낸다. 시간 제한이 없는 구현(Chromium 156)이 있어서,
// 답 없이 사라진 요청 하나가 그 앱의 클립보드 읽기를 영영 막는다. 소유자가 연결을 닫는 순간 서버가 이미 보낸 요청이
// 읽히지 않은 채 남지 않게 하려고, 소유권을 놓아(release) 새 요청이 오지 않게 한 다음 표식 이벤트가 올 때까지
// 이벤트를 받아 평소처럼 응답한다. 소유권을 놓은 뒤의 요청은 서버가 소유자 없음으로 바로 거절한다.
// release가 거짓이면(다른 앱이나 되돌리기 소유자가 이미 가져갔다) 놓지 않고 표식만 기다린다.
func (o *Owner) Finish(events <-chan Event, release bool, limit time.Duration) error {
	var firstErr error
	if release && !o.cleared {
		if err := o.d.Release(o.acquired); err != nil {
			firstErr = fmt.Errorf("release the clipboard: %w", err)
		}
	}
	if err := o.d.Barrier(); err != nil {
		if firstErr == nil {
			firstErr = fmt.Errorf("request the barrier: %w", err)
		}
		return firstErr
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				if firstErr == nil {
					firstErr = fmt.Errorf("%w while draining requests", ErrClosed)
				}
				return firstErr
			}
			if _, isBarrier := ev.(Barrier); isBarrier {
				return firstErr
			}
			o.dispatch(ev)
		case <-timer.C:
			if firstErr == nil {
				firstErr = fmt.Errorf("%w within %v", ErrNoBarrier, limit)
			}
			return firstErr
		}
	}
}

// Serve는 이벤트를 받아 요청에 응답하다가 끝 판정이 서면 돌아온다.
//
// 끝 판정은 "글자 형식 요청을 처리했는가"다. 형식 질문(TARGETS)만 온 것은 끝이 아니다.
// 글자를 다 준 뒤 Quiet 동안 새 요청(형식 질문 포함)이 없으면 nil로 끝난다. 진행 중인 INCR 전송이 있으면 그것이 끝날 때까지 끝내지 않는다.
// Deadline 안에 글자 요청이 처리되지 않으면 ErrNotRead(요청 기록을 덧붙임)로 끝난다.
func (o *Owner) Serve(events <-chan Event, w Wait) error {
	o.begin = o.now()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		if o.cleared {
			switch {
			case w.Hold:
				return nil
			case o.texts > 0 && len(o.incr) == 0:
				return nil
			case o.texts > 0:
				return fmt.Errorf("%w while an INCR transfer was running (requests: %s)", ErrCleared, o.Summary())
			default:
				return fmt.Errorf("%w (requests: %s)", ErrCleared, o.Summary())
			}
		}
		var left time.Duration
		if !w.Hold {
			now := o.now()
			if o.texts > 0 && len(o.incr) == 0 {
				quiet := w.Quiet
				if o.texts == 1 && w.QuietOnce > quiet {
					quiet = w.QuietOnce
				}
				if left = o.lastActive.Add(quiet).Sub(now); left <= 0 {
					return nil
				}
				if w.Nudge > 0 && o.requestor != 0 {
					from := o.lastActive
					if o.lastNudge.After(from) {
						from = o.lastNudge
					}
					if due := from.Add(w.Nudge); !due.After(now) {
						o.nudge(now)
						from = now
					}
					if d := from.Add(w.Nudge).Sub(now); d < left {
						left = d
					}
				}
			} else {
				deadline := o.begin.Add(w.Deadline)
				if o.progress.After(o.begin) {
					if stall := o.progress.Add(w.Stall); stall.After(deadline) {
						deadline = stall
					}
				}
				if left = deadline.Sub(now); left <= 0 {
					return o.notRead(now)
				}
			}
			timer.Reset(left)
		}
		select {
		case ev, ok := <-events:
			if !ok {
				return fmt.Errorf("%w (requests: %s)", ErrClosed, o.Summary())
			}
			o.dispatch(ev)
		case <-timer.C:
		}
	}
}

// notRead는 기한 안에 글자 요청이 처리되지 않은 오류를 만든다. 무엇이 요청됐는지와 기다린 시간을 싣는다.
func (o *Owner) notRead(now time.Time) error {
	waited := now.Sub(o.begin).Milliseconds()
	kind := "no request at all"
	switch {
	case len(o.incr) > 0:
		kind = "an INCR transfer did not finish"
	case o.requests > 0:
		kind = "the application asked for the formats but never for the text"
	}
	return fmt.Errorf("%w: %s after %dms (requests: %s)", ErrNotRead, kind, waited, o.Summary())
}
