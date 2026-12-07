package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/lawnect/sandboxer/internal/guestagent"
)

// 호스트 화면이 종류별 문장으로 보여 줄 실패. 메시지는 로그용 영어 문장이고, 화면은 코드만 보고 고른다.
func codedError(code, format string, args ...any) error {
	return &guestagent.RPCError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// 하위 명령의 실패를 표준 오류에 남긴다. 코드가 있는 실패는 에이전트 데몬이 읽도록 JSON 한 줄로 쓰고,
// 나머지는 글 그대로 쓴다(데몬은 io_error로 싣는다).
func reportFailure(w io.Writer, err error) {
	var coded *guestagent.RPCError
	if errors.As(err, &coded) {
		_ = json.NewEncoder(w).Encode(coded)
		return
	}
	fmt.Fprintln(w, err)
}
