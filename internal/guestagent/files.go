package guestagent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"
)

// 짧은 파일 동작(stat·list·mkdir·remove·rename)의 시간 제한. 멈춘 파일 시스템 때문에 요청이 영원히 매달리지 않게 한다.
const filesQuickTimeout = 60 * time.Second

// agentEnv는 agent 자격 보조 프로세스의 환경이다.
func (s *Server) agentEnv() []string {
	env, _ := commandEnv(s.cfg.Agent, nil)
	return env
}

// runFS는 파일 보조 프로세스를 agent 자격으로 띄워 요청 첫 줄을 쓴다.
func (s *Server) runFS(ctx context.Context, req fsRequest) (*helperProc, error) {
	h, err := s.spawnHelper(ctx, s.cfg.Agent, s.agentEnv(), s.cfg.Agent.Home, s.cfg.helper("fs-helper"))
	if err != nil {
		return nil, err
	}
	line, _ := json.Marshal(req)
	if _, err := h.stdin.Write(append(line, '\n')); err != nil {
		_ = h.stdin.Close()
		_ = h.wait()
		return nil, rpcErr(CodeIO, "file helper did not take the request: %v", err)
	}
	return h, nil
}

type readArgs struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
}

func (s *Server) opFilesRead(r *request) (any, error) {
	var a readArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	path, err := ResolvePath(s.cfg.Agent.Home, a.Path)
	if err != nil {
		return nil, err
	}
	h, err := s.runFS(r.ctx, fsRequest{Op: "read", Path: path, Offset: a.Offset, Length: a.Length, Limit: s.cfg.MaxReadBytes})
	if err != nil {
		return nil, err
	}
	_ = h.stdin.Close()
	br := bufio.NewReaderSize(h.stdout, 128<<10)
	header, err := readLine(br, 4096)
	if err != nil {
		// 보조 프로세스가 머리글 전에 실패했다.
		_, _ = io.Copy(io.Discard, br)
		if werr := h.wait(); werr != nil {
			return nil, werr
		}
		var rpc *RPCError
		if errors.As(err, &rpc) {
			return nil, rpc
		}
		return nil, rpcErr(CodeIO, "file helper ended without a header: %v", err)
	}
	var meta struct {
		Size int64 `json:"size"`
	}
	if err := json.Unmarshal(header, &meta); err != nil {
		_, _ = io.Copy(io.Discard, br)
		_ = h.wait()
		return nil, rpcErr(CodeIO, "file helper sent an invalid header")
	}
	var sent int64
	var readErr error
	buf := make([]byte, ChunkBytes)
	for {
		n, rerr := br.Read(buf)
		if n > 0 {
			sent += int64(n)
			if err := r.chunk(buf[:n]); err != nil {
				_, _ = io.Copy(io.Discard, br)
				_ = h.wait()
				return nil, err
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				readErr = rerr
			}
			break
		}
	}
	if err := h.wait(); err != nil {
		return nil, err
	}
	if readErr != nil {
		return nil, rpcErr(CodeIO, "file helper read failed: %v", readErr)
	}
	return map[string]any{"size": meta.Size, "bytes": sent, "eof": a.Offset+sent >= meta.Size}, nil
}

type writeArgs struct {
	Path        string `json:"path"`
	Mode        *int   `json:"mode"`
	Disposition string `json:"disposition"`
	Parents     bool   `json:"parents"`
}

func (s *Server) opFilesWrite(r *request) (any, error) {
	var a writeArgs
	if err := r.decode(&a); err != nil {
		return nil, err
	}
	path, err := ResolvePath(s.cfg.Agent.Home, a.Path)
	if err != nil {
		return nil, err
	}
	h, err := s.runFS(r.ctx, fsRequest{Op: "write", Path: path, Mode: a.Mode, Disposition: a.Disposition, Parents: a.Parents})
	if err != nil {
		return nil, err
	}
	in := r.openInput()
	_, copyErr := io.Copy(h.stdin, in)
	_ = h.stdin.Close()
	br := bufio.NewReader(h.stdout)
	line, readErr := readLine(br, 4096)
	_, _ = io.Copy(io.Discard, br)
	if werr := h.wait(); werr != nil {
		return nil, werr
	}
	if copyErr != nil {
		return nil, copyErr
	}
	if readErr != nil {
		var rpc *RPCError
		if errors.As(readErr, &rpc) {
			return nil, rpc
		}
		return nil, rpcErr(CodeIO, "file helper ended without a result: %v", readErr)
	}
	if !json.Valid(line) {
		return nil, rpcErr(CodeIO, "file helper sent invalid output")
	}
	return json.RawMessage(line), nil
}

type listArgs struct {
	Path  string `json:"path"`
	Limit int    `json:"limit"`
}

type statArgs struct {
	Path   string `json:"path"`
	Follow bool   `json:"follow"`
}

type mkdirArgs struct {
	Path    string `json:"path"`
	Mode    *int   `json:"mode"`
	Parents bool   `json:"parents"`
}

type removeArgs struct {
	Path      string `json:"path"`
	Recursive bool   `json:"recursive"`
}

type renameArgs struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Overwrite bool   `json:"overwrite"`
}

// opFilesSimple은 결과가 JSON 한 줄인 파일 동작을 처리한다.
func (s *Server) opFilesSimple(r *request) (any, error) {
	home := s.cfg.Agent.Home
	var req fsRequest
	switch r.op {
	case "files.list":
		var a listArgs
		if err := r.decode(&a); err != nil {
			return nil, err
		}
		path, err := ResolvePath(home, a.Path)
		if err != nil {
			return nil, err
		}
		limit := a.Limit
		if limit < 0 {
			return nil, rpcErr(CodeBadRequest, "limit must not be negative")
		}
		if limit == 0 || limit > s.cfg.MaxListEntries {
			limit = s.cfg.MaxListEntries
		}
		req = fsRequest{Op: "list", Path: path, Entries: limit}
	case "files.stat":
		var a statArgs
		if err := r.decode(&a); err != nil {
			return nil, err
		}
		path, err := ResolvePath(home, a.Path)
		if err != nil {
			return nil, err
		}
		req = fsRequest{Op: "stat", Path: path, Follow: a.Follow}
	case "files.mkdir":
		var a mkdirArgs
		if err := r.decode(&a); err != nil {
			return nil, err
		}
		path, err := ResolvePath(home, a.Path)
		if err != nil {
			return nil, err
		}
		req = fsRequest{Op: "mkdir", Path: path, Mode: a.Mode, Parents: a.Parents}
	case "files.remove":
		var a removeArgs
		if err := r.decode(&a); err != nil {
			return nil, err
		}
		path, err := ResolvePath(home, a.Path)
		if err != nil {
			return nil, err
		}
		req = fsRequest{Op: "remove", Path: path, Recursive: a.Recursive}
	case "files.rename":
		var a renameArgs
		if err := r.decode(&a); err != nil {
			return nil, err
		}
		from, err := ResolvePath(home, a.From)
		if err != nil {
			return nil, err
		}
		to, err := ResolvePath(home, a.To)
		if err != nil {
			return nil, err
		}
		req = fsRequest{Op: "rename", From: from, To: to, Overwrite: a.Overwrite}
	}
	ctx, cancel := context.WithTimeout(r.ctx, filesQuickTimeout)
	defer cancel()
	h, err := s.runFS(ctx, req)
	if err != nil {
		return nil, err
	}
	_ = h.stdin.Close()
	br := bufio.NewReaderSize(h.stdout, 1<<20)
	line, readErr := readLine(br, MaxFrameBytes-4096)
	_, _ = io.Copy(io.Discard, br)
	if werr := h.wait(); werr != nil {
		return nil, werr
	}
	if readErr != nil {
		var rpc *RPCError
		if errors.As(readErr, &rpc) {
			return nil, rpc
		}
		return nil, rpcErr(CodeIO, "file helper ended without a result: %v", readErr)
	}
	if !json.Valid(line) {
		return nil, rpcErr(CodeIO, "file helper sent invalid output")
	}
	return json.RawMessage(line), nil
}
