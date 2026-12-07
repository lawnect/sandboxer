package guestagent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
)

// 이 파일의 동작은 browser 자격 보조 프로세스가 한다. 화면 서버의 X 인증과 ~/Downloads가 모두 그 계정의 것이다.
// 보조 프로세스는 `sandboxer-guest`의 하위 명령(files, input, clipboard)이다.

// browserEnv는 browser 자격 보조 프로세스의 환경이다(X 연결 정보 포함).
func (s *Server) browserEnv() []string {
	env, _ := commandEnv(s.cfg.Browser, nil)
	return append(env,
		"DISPLAY=:0",
		"XAUTHORITY="+s.cfg.Paths.DisplayDir+"/authority",
		"XDG_RUNTIME_DIR="+s.cfg.Paths.BrowserDir,
	)
}

func (s *Server) runUser(ctx context.Context, args ...string) (*helperProc, error) {
	return s.spawnHelper(ctx, s.cfg.Browser, s.browserEnv(), s.cfg.Browser.Home, s.cfg.helper(args...))
}

func (s *Server) opDownloadsList(r *request) (any, error) {
	if err := r.decode(&struct{}{}); err != nil {
		return nil, err
	}
	h, err := s.runUser(r.ctx, "files", "list")
	if err != nil {
		return nil, err
	}
	_ = h.stdin.Close()
	body, readErr := io.ReadAll(io.LimitReader(h.stdout, MaxFrameBytes-4096))
	_, _ = io.Copy(io.Discard, h.stdout)
	if err := h.wait(); err != nil {
		return nil, err
	}
	if readErr != nil {
		return nil, readErr
	}
	var files json.RawMessage
	if err := json.Unmarshal(body, &files); err != nil {
		return nil, rpcErr(CodeIO, "file list helper sent invalid output")
	}
	return map[string]any{"files": files}, nil
}

type putArgs struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

func (s *Server) opDownloadsPut(r *request) (any, error) {
	var a putArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	if a.Size < 0 {
		return nil, rpcErr(CodeBadRequest, "size must not be negative")
	}
	h, err := s.runUser(r.ctx, "files", "put", a.Name, strconv.FormatInt(a.Size, 10))
	if err != nil {
		return nil, err
	}
	in := r.openInput()
	_, copyErr := io.Copy(h.stdin, in)
	_ = h.stdin.Close()
	out, _ := io.ReadAll(io.LimitReader(h.stdout, 4096))
	_, _ = io.Copy(io.Discard, h.stdout)
	if err := h.wait(); err != nil {
		return nil, err
	}
	if copyErr != nil {
		return nil, copyErr
	}
	return map[string]string{"name": strings.TrimSpace(string(out))}, nil
}

type getArgs struct {
	Name string `json:"name"`
}

func (s *Server) opDownloadsGet(r *request) (any, error) {
	var a getArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	h, err := s.runUser(r.ctx, "files", "get", a.Name)
	if err != nil {
		return nil, err
	}
	_ = h.stdin.Close()
	sent, streamErr := s.relayOutput(r, h.stdout)
	if err := h.wait(); err != nil {
		return nil, err
	}
	if streamErr != nil {
		return nil, streamErr
	}
	return map[string]int64{"bytes": sent}, nil
}

// relayOutput은 보조 프로세스의 표준 출력을 끝까지 data 이벤트로 흘린다.
func (s *Server) relayOutput(r *request, src io.Reader) (int64, error) {
	var sent int64
	buf := make([]byte, ChunkBytes)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			sent += int64(n)
			if cerr := r.chunk(buf[:n]); cerr != nil {
				_, _ = io.Copy(io.Discard, src)
				return sent, cerr
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return sent, nil
			}
			return sent, rpcErr(CodeIO, "helper read failed: %v", err)
		}
	}
}

// opInputPaste는 입력 스트림의 글자를 게스트 클립보드에 올린다. 소유자가 되면 ready 이벤트를 한 번 보내고,
// 호스트가 Ctrl+V를 누른 뒤 앱이 글자 형식을 요청해 가져가면 끝난다. 다시 누르게 하는 재시도는 없다.
// 앱이 기한 안에 글자를 요청하지 않으면 요청 대상 목록과 기다린 시간이 담긴 오류로 끝난다.
// 보조 프로세스가 표준 오류에 남긴 요청 순서는 성공해도 게스트 로그에 남긴다.
func (s *Server) opInputPaste(r *request) (any, error) {
	if err := r.decode(&struct{}{}); err != nil {
		return nil, err
	}
	h, err := s.runUser(r.ctx, "input", "text")
	if err != nil {
		return nil, err
	}
	in := r.openInput()
	inDone := make(chan struct{})
	go func() {
		defer close(inDone)
		_, _ = io.Copy(h.stdin, in)
		_ = h.stdin.Close()
	}()
	br := bufio.NewReader(h.stdout)
	for {
		line, err := readLine(br, 4096)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				_, _ = io.Copy(io.Discard, br)
			}
			break
		}
		if strings.TrimSpace(string(line)) == "ready" {
			r.event("ready", nil)
		}
	}
	in.close()
	_ = h.stdin.Close()
	<-inDone
	if err := h.wait(); err != nil {
		return nil, err
	}
	if detail := h.stderr.String(); detail != "" {
		s.log.Infof("request %d: input.paste: %s", r.id, strings.ReplaceAll(detail, "\n", " | "))
	}
	return nil, nil
}

func (s *Server) opClipboardRead(r *request) (any, error) {
	if err := r.decode(&struct{}{}); err != nil {
		return nil, err
	}
	h, err := s.runUser(r.ctx, "clipboard", "read")
	if err != nil {
		return nil, err
	}
	_ = h.stdin.Close()
	sent, streamErr := s.relayOutput(r, h.stdout)
	if err := h.wait(); err != nil {
		return nil, err
	}
	if streamErr != nil {
		return nil, streamErr
	}
	return map[string]int64{"bytes": sent}, nil
}
