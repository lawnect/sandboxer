package guestagent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"syscall"
)

// 오류 코드. 호스트가 분기에 쓰는 안정된 이름이다. 메시지는 사람이 읽는 영어 문장이다.
const (
	CodeBadRequest       = "bad_request"
	CodeUnknownOp        = "unknown_op"
	CodeBusy             = "busy"
	CodeNotFound         = "not_found"
	CodePermissionDenied = "permission_denied"
	CodeExists           = "exists"
	CodeIsDirectory      = "is_directory"
	CodeNotDirectory     = "not_directory"
	CodeInvalidPath      = "invalid_path"
	CodeTooLarge         = "too_large"
	CodeIO               = "io_error"
	CodeTimeout          = "timeout"
	CodeCancelled        = "cancelled"
	CodeProtocol         = "protocol"
	CodeExecFailed       = "exec_failed"
	CodeBrowserDown      = "browser_unavailable"
	CodeBrowserError     = "browser_error"
	CodeNotAllowed       = "not_allowed"
	CodeStaleRef         = "stale_ref"
	CodeNotVisible       = "not_visible"
	CodeInternal         = "internal"
)

// RPCError는 응답의 error 필드로 나가는 오류다.
type RPCError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return e.Code + ": " + e.Message }

func rpcErr(code, format string, args ...any) *RPCError {
	return &RPCError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// asRPCError는 임의의 오류를 응답용 오류로 바꾼다. 알 수 없는 오류는 internal로 두고 호출한 쪽이 로그에 남긴다.
func asRPCError(err error) *RPCError {
	var rpc *RPCError
	var denied *ErrCDPNotAllowed
	switch {
	case errors.As(err, &rpc):
		return rpc
	case errors.As(err, &denied):
		return rpcErr(CodeNotAllowed, "%s", denied.Error())
	case errors.Is(err, context.Canceled):
		return rpcErr(CodeCancelled, "request cancelled")
	case errors.Is(err, context.DeadlineExceeded):
		return rpcErr(CodeTimeout, "operation timed out")
	}
	return fsError(err, CodeInternal)
}

// fsError는 파일 시스템 오류를 코드로 바꾼다. 분류되지 않으면 fallback 코드를 쓴다.
func fsError(err error, fallback string) *RPCError {
	code := fallback
	switch {
	case errors.Is(err, fs.ErrNotExist):
		code = CodeNotFound
	case errors.Is(err, fs.ErrPermission):
		code = CodePermissionDenied
	case errors.Is(err, fs.ErrExist):
		code = CodeExists
	case errors.Is(err, syscall.EISDIR):
		code = CodeIsDirectory
	case errors.Is(err, syscall.ENOTDIR):
		code = CodeNotDirectory
	case errors.Is(err, syscall.ENOTEMPTY):
		code = CodeExists
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		code = CodeIO
	}
	return &RPCError{Code: code, Message: err.Error()}
}
