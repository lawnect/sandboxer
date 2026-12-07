package guestagent

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// fsRequest는 보조 프로세스가 첫 줄로 받는 요청이다. 경로는 데몬이 이미 절대 경로로 바꿔 넘긴다.
type fsRequest struct {
	Op          string `json:"op"`
	Path        string `json:"path,omitempty"`
	From        string `json:"from,omitempty"`
	To          string `json:"to,omitempty"`
	Offset      int64  `json:"offset,omitempty"`
	Length      int64  `json:"length,omitempty"`
	Limit       int64  `json:"limit,omitempty"`
	Mode        *int   `json:"mode,omitempty"`
	Disposition string `json:"disposition,omitempty"`
	Parents     bool   `json:"parents,omitempty"`
	Recursive   bool   `json:"recursive,omitempty"`
	Overwrite   bool   `json:"overwrite,omitempty"`
	Follow      bool   `json:"follow,omitempty"`
	Entries     int    `json:"entries,omitempty"`
}

// FileInfo는 stat과 list가 돌려주는 항목이다. modified는 유닉스 밀리초다.
type FileInfo struct {
	Name     string `json:"name,omitempty"`
	Path     string `json:"path,omitempty"`
	Type     string `json:"type"`
	Size     int64  `json:"size"`
	Mode     int    `json:"mode"`
	Modified int64  `json:"modified"`
	Target   string `json:"target,omitempty"`
}

func fileType(m fs.FileMode) string {
	switch {
	case m.IsRegular():
		return "file"
	case m.IsDir():
		return "dir"
	case m&fs.ModeSymlink != 0:
		return "symlink"
	}
	return "other"
}

func infoOf(name string, fi fs.FileInfo) FileInfo {
	return FileInfo{Name: name, Type: fileType(fi.Mode()), Size: fi.Size(), Mode: int(fi.Mode().Perm()) | permExtra(fi.Mode()), Modified: fi.ModTime().UnixMilli()}
}

// unixToFSMode는 유닉스 모드 정수(0~07777)를 Go의 fs.FileMode로 바꾼다.
func unixToFSMode(mode int) fs.FileMode {
	m := fs.FileMode(mode & 0o777)
	if mode&0o4000 != 0 {
		m |= fs.ModeSetuid
	}
	if mode&0o2000 != 0 {
		m |= fs.ModeSetgid
	}
	if mode&0o1000 != 0 {
		m |= fs.ModeSticky
	}
	return m
}

// permExtra는 setuid·setgid·sticky 비트를 유닉스 모드 값으로 바꾼다.
func permExtra(m fs.FileMode) int {
	v := 0
	if m&fs.ModeSetuid != 0 {
		v |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		v |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		v |= 0o1000
	}
	return v
}

// RunFSHelper는 agent 자격으로 도는 파일 보조 프로세스의 본체다. 첫 줄의 JSON 요청을 읽어 동작 하나를 하고,
// 읽기는 `{"size":N}` 줄 뒤에 바이트를, 나머지는 JSON 한 줄을 표준 출력에 쓴다. 실패하면 표준 오류에 오류 JSON을 쓰고 1을 돌려준다.
// 권한은 이 프로세스의 자격으로 커널이 판정한다. root로 돌리는 것은 `sandboxer-guest`의 진입점이 막는다.
func RunFSHelper(in io.Reader, out, errw io.Writer) int {
	br := bufio.NewReaderSize(in, 64<<10)
	line, err := readLine(br, 1<<20)
	if err != nil {
		return fsFail(errw, rpcErr(CodeBadRequest, "no request: %v", err))
	}
	var req fsRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return fsFail(errw, rpcErr(CodeBadRequest, "invalid request: %v", err))
	}
	syscall.Umask(0)
	var result any
	switch req.Op {
	case "read":
		err = fsRead(req, out)
	case "write":
		result, err = fsWrite(req, br)
	case "list":
		result, err = fsList(req)
	case "stat":
		result, err = fsStat(req)
	case "mkdir":
		result, err = fsMkdir(req)
	case "remove":
		result, err = fsRemove(req)
	case "rename":
		result, err = fsRename(req)
	default:
		err = rpcErr(CodeBadRequest, "unknown file operation %q", req.Op)
	}
	if err != nil {
		return fsFail(errw, asRPCError(err))
	}
	if result != nil {
		b, _ := json.Marshal(result)
		_, _ = out.Write(append(b, '\n'))
	}
	return 0
}

func fsFail(w io.Writer, e *RPCError) int {
	b, _ := json.Marshal(e)
	_, _ = w.Write(append(b, '\n'))
	return 1
}

func fsRead(req fsRequest, out io.Writer) error {
	f, err := os.OpenFile(req.Path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fsError(err, CodeIO)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return fsError(err, CodeIO)
	}
	switch {
	case fi.IsDir():
		return rpcErr(CodeIsDirectory, "%s is a directory", req.Path)
	case !fi.Mode().IsRegular():
		return rpcErr(CodeBadRequest, "%s is not a regular file", req.Path)
	case req.Offset < 0 || req.Length < 0:
		return rpcErr(CodeBadRequest, "offset and length must not be negative")
	}
	size := fi.Size()
	if req.Length == 0 && size == 0 {
		// 빈 일반 파일 또는 크기를 보고하지 않는 의사 파일(/proc 등): 상한+1까지 읽어 보고 초과 여부를 판정한다.
		if req.Offset > 0 {
			if _, err := f.Seek(req.Offset, io.SeekStart); err != nil {
				return fsError(err, CodeIO)
			}
		}
		data, err := io.ReadAll(io.LimitReader(f, req.Limit+1))
		if err != nil {
			return fsError(err, CodeIO)
		}
		if int64(len(data)) > req.Limit {
			return rpcErr(CodeTooLarge, "read is over the limit of %d; ask for a range with offset and length", req.Limit)
		}
		header, _ := json.Marshal(map[string]int64{"size": req.Offset + int64(len(data))})
		if _, err := out.Write(append(header, '\n')); err != nil {
			return err
		}
		if len(data) > 0 {
			if _, err := out.Write(data); err != nil {
				return err
			}
		}
		return nil
	}
	want := req.Length
	if want == 0 {
		want = max(size-req.Offset, 0)
	}
	if want > req.Limit {
		return rpcErr(CodeTooLarge, "read of %d bytes is over the limit of %d; ask for a range with offset and length", want, req.Limit)
	}
	if _, err := f.Seek(req.Offset, io.SeekStart); err != nil {
		return fsError(err, CodeIO)
	}
	// 파일 크기를 먼저 알려 호스트가 진행을 그릴 수 있게 한다.
	header, _ := json.Marshal(map[string]int64{"size": size})
	if _, err := out.Write(append(header, '\n')); err != nil {
		return err
	}
	// O_NONBLOCK은 FIFO 같은 특수 파일에서 열기가 막히지 않게 하려는 것이다. 일반 파일 읽기에는 영향이 없다.
	n, err := io.Copy(out, io.LimitReader(f, want))
	if err != nil {
		return fsError(fmt.Errorf("read after %d bytes: %w", n, err), CodeIO)
	}
	return nil
}

func fsWrite(req fsRequest, in io.Reader) (any, error) {
	flags := os.O_WRONLY | os.O_CREATE
	switch req.Disposition {
	case "", "overwrite":
		flags |= os.O_TRUNC
	case "create":
		flags |= os.O_EXCL
	case "append":
		flags |= os.O_APPEND
	default:
		return nil, rpcErr(CodeBadRequest, "disposition must be overwrite, create or append")
	}
	mode := 0o644
	if req.Mode != nil {
		mode = *req.Mode
	}
	if mode < 0 || mode > 0o7777 {
		return nil, rpcErr(CodeBadRequest, "mode must be between 0 and 07777")
	}
	if req.Parents {
		if err := os.MkdirAll(filepath.Dir(req.Path), 0o755); err != nil {
			return nil, fsError(err, CodeIO)
		}
	}
	fsMode := unixToFSMode(mode)
	f, err := os.OpenFile(req.Path, flags, fsMode)
	if err != nil {
		return nil, fsError(err, CodeIO)
	}
	if req.Mode != nil && mode > 0o777 {
		if err := f.Chmod(fsMode); err != nil {
			_ = f.Close()
			return nil, fsError(err, CodeIO)
		}
	}
	n, copyErr := io.Copy(f, in)
	fi, statErr := f.Stat()
	closeErr := f.Close()
	if copyErr != nil {
		return nil, fsError(fmt.Errorf("write after %d bytes: %w", n, copyErr), CodeIO)
	}
	if closeErr != nil {
		return nil, fsError(closeErr, CodeIO)
	}
	if statErr != nil {
		return nil, fsError(statErr, CodeIO)
	}
	return map[string]int64{"bytes": n, "size": fi.Size()}, nil
}

func fsList(req fsRequest) (any, error) {
	dir, err := os.Open(req.Path)
	if err != nil {
		return nil, fsError(err, CodeIO)
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, fsError(err, CodeIO)
	}
	sort.Strings(names)
	limit := req.Entries
	truncated := false
	if limit > 0 && len(names) > limit {
		names, truncated = names[:limit], true
	}
	const maxListPayload = MaxFrameBytes - 64<<10
	used := len(req.Path) + 128
	entries := make([]FileInfo, 0, len(names))
	for _, name := range names {
		full := filepath.Join(req.Path, name)
		fi, err := os.Lstat(full)
		if err != nil {
			// 목록을 읽는 사이에 지워진 항목은 건너뛴다.
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fsError(err, CodeIO)
		}
		e := infoOf(name, fi)
		if fi.Mode()&fs.ModeSymlink != 0 {
			e.Target, _ = os.Readlink(full)
		}
		b, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		if used+len(b)+1 > maxListPayload {
			truncated = true
			break
		}
		used += len(b) + 1
		entries = append(entries, e)
	}
	return map[string]any{"path": req.Path, "entries": entries, "truncated": truncated}, nil
}

func fsStat(req fsRequest) (any, error) {
	var fi fs.FileInfo
	var err error
	if req.Follow {
		fi, err = os.Stat(req.Path)
	} else {
		fi, err = os.Lstat(req.Path)
	}
	if err != nil {
		return nil, fsError(err, CodeIO)
	}
	e := infoOf(filepath.Base(req.Path), fi)
	e.Path = req.Path
	if fi.Mode()&fs.ModeSymlink != 0 {
		e.Target, _ = os.Readlink(req.Path)
	}
	return e, nil
}

func fsMkdir(req fsRequest) (any, error) {
	mode := 0o755
	if req.Mode != nil {
		mode = *req.Mode
	}
	if mode < 0 || mode > 0o7777 {
		return nil, rpcErr(CodeBadRequest, "mode must be between 0 and 07777")
	}
	fsMode := unixToFSMode(mode)
	var err error
	if req.Parents {
		err = os.MkdirAll(req.Path, fsMode)
	} else {
		err = os.Mkdir(req.Path, fsMode)
	}
	if err != nil {
		return nil, fsError(err, CodeIO)
	}
	if req.Mode != nil && mode > 0o777 {
		if err := os.Chmod(req.Path, fsMode); err != nil {
			return nil, fsError(err, CodeIO)
		}
	}
	return map[string]bool{"created": true}, nil
}

func fsRemove(req fsRequest) (any, error) {
	if filepath.Clean(req.Path) == "/" {
		return nil, rpcErr(CodeBadRequest, "refusing to remove the root directory")
	}
	if _, err := os.Lstat(req.Path); err != nil {
		return nil, fsError(err, CodeIO)
	}
	var err error
	if req.Recursive {
		err = os.RemoveAll(req.Path)
	} else {
		err = os.Remove(req.Path)
	}
	if err != nil {
		return nil, fsError(err, CodeIO)
	}
	return map[string]bool{"removed": true}, nil
}

func fsRename(req fsRequest) (any, error) {
	if _, err := os.Lstat(req.From); err != nil {
		return nil, fsError(err, CodeIO)
	}
	if !req.Overwrite {
		if _, err := os.Lstat(req.To); err == nil {
			return nil, rpcErr(CodeExists, "%s already exists", req.To)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, fsError(err, CodeIO)
		}
	}
	if err := os.Rename(req.From, req.To); err != nil {
		return nil, fsError(err, CodeIO)
	}
	return map[string]bool{"renamed": true}, nil
}

// ResolvePath는 호스트가 준 경로를 보조 프로세스에 넘길 경로로 바꾼다. 절대 경로는 그대로, 상대 경로는 홈 기준이다.
// 경로를 정리(Clean)하지 않는다: `..`와 심볼릭 링크의 해석은 커널이 한다.
func ResolvePath(home, p string) (string, error) {
	switch {
	case p == "":
		return "", rpcErr(CodeInvalidPath, "path is empty")
	case len(p) > 4096:
		return "", rpcErr(CodeInvalidPath, "path is longer than 4096 bytes")
	case strings.ContainsRune(p, 0):
		return "", rpcErr(CodeInvalidPath, "path contains a NUL byte")
	case strings.HasPrefix(p, "/"):
		return p, nil
	}
	return strings.TrimRight(home, "/") + "/" + p, nil
}
