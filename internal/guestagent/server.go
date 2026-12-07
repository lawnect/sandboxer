package guestagent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"sync"
	"time"
)

// 한 요청이 받을 수 있는 입력 창(바이트). 클라이언트는 이 한도 안에서만 `in` 프레임을 보낸다.
const inputWindow = 256 << 10

// 종료할 때 진행 중인 요청이 정리되길 기다리는 시간.
const shutdownGrace = 5 * time.Second

// handler는 op 하나를 처리한다. 결과 값은 JSON으로 바뀌어 응답의 result가 된다.
type handler func(r *request) (any, error)

// Server는 프레임 스트림 하나를 맡는 요청 분배기다.
type Server struct {
	cfg Config
	log *Logger

	outbox     chan []byte
	outboxDone chan struct{}

	mu       sync.Mutex
	requests map[int64]*request
	handlers map[string]handler
	closing  bool
	wg       sync.WaitGroup

	exec    *execState
	session *sessionState
}

// New는 설정으로 서버를 만든다.
func New(cfg Config, log *Logger) *Server {
	cfg = cfg.withDefaults()
	if log == nil {
		log = NewLogger(io.Discard, nil)
	}
	s := &Server{cfg: cfg, log: log, outbox: make(chan []byte, 64), outboxDone: make(chan struct{}), requests: map[int64]*request{}}
	s.exec = newExecState()
	s.session = newSessionState()
	s.handlers = map[string]handler{
		"exec.start":     s.opExecStart,
		"exec.kill":      s.opExecKill,
		"files.read":     s.opFilesRead,
		"files.write":    s.opFilesWrite,
		"files.list":     s.opFilesSimple,
		"files.stat":     s.opFilesSimple,
		"files.mkdir":    s.opFilesSimple,
		"files.remove":   s.opFilesSimple,
		"files.rename":   s.opFilesSimple,
		"downloads.list": s.opDownloadsList,
		"downloads.put":  s.opDownloadsPut,
		"downloads.get":  s.opDownloadsGet,
		"input.paste":    s.opInputPaste,
		"clipboard.read": s.opClipboardRead,
		"session.start":  s.opSessionStart,
		"session.status": s.opSessionStatus,
	}
	s.registerBrowserOps()
	return s
}

// Ops는 처리할 수 있는 op 이름을 정렬해 돌려준다.
func (s *Server) Ops() []string {
	names := make([]string, 0, len(s.handlers))
	for name := range s.handlers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// inbound는 클라이언트가 보내는 프레임이다.
type inbound struct {
	T    string          `json:"t"`
	ID   int64           `json:"id"`
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args"`
	Data string          `json:"data"`
	EOF  bool            `json:"eof"`
}

// Serve는 in에서 프레임을 읽어 처리하고 응답을 out에 쓴다. 입력이 끝나거나 ctx가 끝나면 진행 중인 요청과
// 자식 프로세스를 정리하고 돌아온다. 프레임이 깨졌으면 오류를 돌려준다.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.killStaleCommands()
	writerDone := make(chan error, 1)
	writerStop := make(chan struct{})
	go func() { writerDone <- s.writeLoop(out, writerStop) }()

	s.send(map[string]any{
		"t": "hello", "version": ProtocolVersion, "agent": s.cfg.Build, "ops": s.Ops(),
		"limits": map[string]any{
			"maxFrameBytes": MaxFrameBytes, "chunkBytes": ChunkBytes, "inputWindow": inputWindow,
			"maxExec": s.cfg.MaxExec, "defaultExecTimeoutSeconds": s.cfg.DefaultExecTimeout.Seconds(),
			"maxExecTimeoutSeconds": s.cfg.MaxExecTimeout.Seconds(),
			"defaultOutputBytes":    s.cfg.DefaultOutputBytes, "maxOutputBytes": s.cfg.MaxOutputBytes,
		},
	})

	readErr := make(chan error, 1)
	go func() { readErr <- s.readLoop(ctx, in) }()

	var err error
	select {
	case err = <-readErr:
	case err = <-writerDone:
		// 쓰기가 막혔으면 더 처리할 수 없다.
		writerDone <- err
		if err == nil {
			err = errors.New("output closed")
		}
	case <-ctx.Done():
		err = ctx.Err()
	}
	if errors.Is(err, io.EOF) {
		err = nil
	}
	s.shutdown(cancel)
	close(writerStop)
	if werr := <-writerDone; werr != nil && err == nil {
		err = werr
	}
	return err
}

func (s *Server) readLoop(ctx context.Context, in io.Reader) error {
	for {
		payload, err := ReadFrame(in, MaxFrameBytes)
		if err != nil {
			return err
		}
		var m inbound
		if err := json.Unmarshal(payload, &m); err != nil {
			s.log.Warnf("dropped a frame that is not valid JSON: %v", err)
			continue
		}
		switch m.T {
		case "req":
			s.startRequest(ctx, &m)
		case "in":
			s.deliverInput(&m)
		case "cancel":
			if r := s.lookup(m.ID); r != nil {
				r.cancel(errCancelled)
			}
		default:
			s.log.Warnf("dropped a frame of unknown type %q", m.T)
		}
	}
}

func (s *Server) lookup(id int64) *request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[id]
}

func (s *Server) startRequest(ctx context.Context, m *inbound) {
	if m.ID <= 0 {
		s.log.Warnf("dropped a request with invalid id %d", m.ID)
		return
	}
	h := s.handlers[m.Op]
	s.mu.Lock()
	_, dup := s.requests[m.ID]
	closing := s.closing
	if dup || closing || h == nil {
		s.mu.Unlock()
		switch {
		case dup:
			s.log.Warnf("request %d: duplicate id", m.ID)
			s.sendResponse(m.ID, nil, rpcErr(CodeBadRequest, "request id %d is already in use", m.ID))
		case closing:
			s.sendResponse(m.ID, nil, rpcErr(CodeCancelled, "agent is shutting down"))
		default:
			s.log.Warnf("request %d: unknown op %q", m.ID, m.Op)
			s.sendResponse(m.ID, nil, rpcErr(CodeUnknownOp, "unknown operation %q", m.Op))
		}
		return
	}
	rctx, cancel := context.WithCancelCause(ctx)
	r := &request{id: m.ID, op: m.Op, args: m.Args, ctx: rctx, cancelCause: cancel, srv: s}
	s.requests[m.ID] = r
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		result, err := s.run(h, r)
		s.mu.Lock()
		delete(s.requests, r.id)
		s.mu.Unlock()
		cancel(nil)
		s.sendResponse(r.id, result, err)
	}()
}

// run은 핸들러를 돌린다. 핸들러가 패닉해도 데몬은 죽지 않고 그 요청만 internal 오류로 끝난다.
func (s *Server) run(h handler, r *request) (result any, err error) {
	defer func() {
		if p := recover(); p != nil {
			s.log.Errorf("request %d (%s): handler panicked: %v", r.id, r.op, p)
			result, err = nil, rpcErr(CodeInternal, "internal error")
		}
	}()
	result, err = h(r)
	if err != nil {
		rpc := asRPCError(err)
		// 호스트가 부른 일이 실패한 이유는 항상 게스트 로그에 남긴다.
		if rpc.Code == CodeInternal {
			s.log.Errorf("request %d (%s): %v", r.id, r.op, err)
		} else {
			s.log.Warnf("request %d (%s) failed: %s: %s", r.id, r.op, rpc.Code, rpc.Message)
		}
		return nil, rpc
	}
	return result, nil
}

func (s *Server) deliverInput(m *inbound) {
	r := s.lookup(m.ID)
	if r == nil {
		s.log.Warnf("input for unknown request %d dropped", m.ID)
		return
	}
	in := r.input()
	if in == nil {
		s.log.Warnf("request %d (%s): unexpected input frame", r.id, r.op)
		r.cancel(rpcErr(CodeProtocol, "this operation takes no input"))
		return
	}
	var raw []byte
	if m.Data != "" {
		var err error
		raw, err = base64.StdEncoding.DecodeString(m.Data)
		if err != nil {
			r.cancel(rpcErr(CodeBadRequest, "input data is not valid base64"))
			return
		}
	}
	if err := in.deliver(raw, m.EOF); err != nil {
		s.log.Warnf("request %d (%s): %v", r.id, r.op, err)
		r.cancel(err)
	}
}

// shutdown은 모든 요청을 취소하고 끝나길 기다린 뒤 자식 프로세스를 정리한다.
func (s *Server) shutdown(cancel context.CancelFunc) {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	cancel()
	s.exec.killAll(s.log)
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(shutdownGrace):
		s.log.Warnf("shutdown: requests still running after %s", shutdownGrace)
	}
	s.session.shutdown(s.log)
}

func (s *Server) writeLoop(out io.Writer, stop <-chan struct{}) error {
	defer close(s.outboxDone)
	for {
		select {
		case frame := <-s.outbox:
			if err := WriteFrame(out, frame, MaxFrameBytes); err != nil {
				s.log.Errorf("output write failed: %v", err)
				return err
			}
		case <-stop:
			// 남은 응답을 모두 내보낸 뒤 끝낸다.
			for {
				select {
				case frame := <-s.outbox:
					if err := WriteFrame(out, frame, MaxFrameBytes); err != nil {
						return err
					}
				default:
					return nil
				}
			}
		}
	}
}

// enqueue는 직렬화된 프레임 하나를 보낸다. writeLoop가 끝났으면 막히지 않고 돌아온다.
func (s *Server) enqueue(payload []byte) {
	select {
	case s.outbox <- payload:
	case <-s.outboxDone:
	}
}

// send는 프레임 하나를 보낸다. 출력이 가득 차 있으면 기다린다(출력 파이프가 느리면 생산자가 느려진다).
func (s *Server) send(v any) {
	payload, err := json.Marshal(v)
	if err != nil {
		s.log.Errorf("frame encode failed: %v", err)
		return
	}
	if len(payload) > MaxFrameBytes {
		s.log.Errorf("frame of %d bytes dropped: over the limit", len(payload))
		return
	}
	s.enqueue(payload)
}

type responseFrame struct {
	T      string    `json:"t"`
	ID     int64     `json:"id"`
	OK     bool      `json:"ok"`
	Result any       `json:"result,omitempty"`
	Error  *RPCError `json:"error,omitempty"`
}

func (s *Server) sendResponse(id int64, result any, err error) {
	if err != nil {
		s.send(responseFrame{T: "res", ID: id, Error: asRPCError(err)})
		return
	}
	if result == nil {
		result = struct{}{}
	}
	payload, merr := json.Marshal(responseFrame{T: "res", ID: id, OK: true, Result: result})
	if merr != nil {
		s.log.Errorf("request %d: response encode failed: %v", id, merr)
		s.send(responseFrame{T: "res", ID: id, Error: rpcErr(CodeInternal, "response could not be encoded")})
		return
	}
	if len(payload) > MaxFrameBytes {
		s.log.Errorf("request %d: response of %d bytes exceeds frame limit %d", id, len(payload), MaxFrameBytes)
		s.send(responseFrame{T: "res", ID: id, Error: rpcErr(CodeTooLarge, "response exceeds the maximum frame size of %d bytes", MaxFrameBytes)})
		return
	}
	s.enqueue(payload)
}

type eventFrame struct {
	T    string `json:"t"`
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Data any    `json:"data,omitempty"`
}

var errCancelled = rpcErr(CodeCancelled, "request cancelled")

// request는 처리 중인 요청 하나다.
type request struct {
	id          int64
	op          string
	args        json.RawMessage
	ctx         context.Context
	cancelCause context.CancelCauseFunc
	srv         *Server

	mu sync.Mutex
	in *inStream
}

// cancel은 요청을 취소한다. cause가 응답 오류가 된다.
func (r *request) cancel(cause error) { r.cancelCause(cause) }

// decode는 args를 구조체로 읽는다. 알 수 없는 키는 오타일 가능성이 커서 거절한다.
func (r *request) decode(v any) error {
	if len(r.args) == 0 || string(r.args) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(r.args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return rpcErr(CodeBadRequest, "invalid arguments: %v", err)
	}
	return nil
}

// event는 이 요청의 진행 이벤트 하나를 보낸다.
func (r *request) event(name string, data any) {
	r.srv.send(eventFrame{T: "evt", ID: r.id, Name: name, Data: data})
}

// chunk는 바이트를 조각으로 나눠 data 이벤트로 보낸다. 요청이 취소되면 멈춘다.
func (r *request) chunk(b []byte) error {
	for len(b) > 0 {
		if err := r.ctx.Err(); err != nil {
			return context.Cause(r.ctx)
		}
		n := min(len(b), ChunkBytes)
		r.event("data", map[string]string{"data": base64.StdEncoding.EncodeToString(b[:n])})
		b = b[n:]
	}
	return nil
}

// input은 입력 스트림을 돌려준다. 열지 않았으면 nil이다.
func (r *request) input() *inStream {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.in
}

// openInput은 이 요청이 `in` 프레임을 받도록 입력 스트림을 연다. 시작 창만큼 크레딧을 알린다.
func (r *request) openInput() *inStream {
	r.mu.Lock()
	created := false
	if r.in == nil {
		r.in = &inStream{req: r, ready: make(chan struct{}, 1), granted: inputWindow}
		created = true
	}
	in := r.in
	r.mu.Unlock()
	if created {
		r.event("credit", map[string]int{"bytes": inputWindow})
	}
	return in
}

// inStream은 클라이언트가 `in` 프레임으로 보내는 바이트를 읽는 io.Reader다.
// 크레딧 창 안에서만 받으며, 소비한 만큼 크레딧을 돌려줘 호스트가 느린 소비자 앞에 데이터를 쌓지 못하게 한다.
type inStream struct {
	req *request

	mu       sync.Mutex
	queue    [][]byte
	eof      bool
	closed   bool
	granted  int // 지금까지 허락한 총량
	received int // 지금까지 받은 총량
	consumed int
	credited int // 이미 돌려준 소비량
	ready    chan struct{}
}

// close는 소비자 쪽이 읽기를 마쳤음을 알려 대기 중인 Read가 곧바로 EOF로 끝나게 한다.
func (s *inStream) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

func (s *inStream) deliver(data []byte, eof bool) *RPCError {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.eof {
		return rpcErr(CodeProtocol, "input after the end of the stream")
	}
	if len(data) > 0 {
		if s.received+len(data) > s.granted {
			return rpcErr(CodeProtocol, "input exceeds the granted window")
		}
		s.received += len(data)
		s.queue = append(s.queue, data)
	}
	if eof {
		s.eof = true
	}
	select {
	case s.ready <- struct{}{}:
	default:
	}
	return nil
}

// Read는 io.Reader다. 요청이 취소되면 취소 원인을 돌려준다.
func (s *inStream) Read(p []byte) (int, error) {
	for {
		s.mu.Lock()
		if len(s.queue) > 0 {
			n := copy(p, s.queue[0])
			s.queue[0] = s.queue[0][n:]
			if len(s.queue[0]) == 0 {
				s.queue[0] = nil
				s.queue = s.queue[1:]
			}
			s.consumed += n
			grant := 0
			if s.consumed-s.credited >= inputWindow/4 {
				grant = s.consumed - s.credited
				s.credited = s.consumed
				s.granted += grant
			}
			s.mu.Unlock()
			if grant > 0 {
				s.req.event("credit", map[string]int{"bytes": grant})
			}
			return n, nil
		}
		if s.eof || s.closed {
			s.mu.Unlock()
			return 0, io.EOF
		}
		s.mu.Unlock()
		select {
		case <-s.ready:
		case <-s.req.ctx.Done():
			return 0, context.Cause(s.req.ctx)
		}
	}
}
