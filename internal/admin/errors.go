package admin

import (
	"errors"
	"fmt"
	"net/http"
)

// Error는 API가 사용자에게 돌려줄 수 있는 실패다.
//
// Code는 큰 갈래(요청 형식, 검증, 권한 …)이고 Reason은 화면이 사람 말로 바꾸는 세부 이유다.
// Message는 영어 실행 메시지이며 비밀을 담지 않는다. Cause는 로그에만 남고 응답에는 실리지 않는다.
type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Reason  string `json:"reason,omitempty"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
	Cause   error  `json:"-"`
	// RetryAfter가 있으면 몇 초 뒤에 다시 시도할 수 있는지 알린다(429).
	RetryAfter int `json:"retryAfterSeconds,omitempty"`
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Cause }

// invalid는 값 하나가 규칙에 맞지 않을 때의 422 응답이다.
func invalid(field string, reason, message string) *Error {
	return &Error{Status: http.StatusUnprocessableEntity, Code: "invalid_value", Reason: reason, Field: field, Message: message}
}

func notFound(what string) *Error {
	return &Error{Status: http.StatusNotFound, Code: "not_found", Message: what + " not found"}
}

func conflict(reason, message string) *Error {
	return &Error{Status: http.StatusConflict, Code: "conflict", Reason: reason, Message: message}
}

func forbidden(code, message string) *Error {
	return &Error{Status: http.StatusForbidden, Code: code, Message: message}
}

var errUnauthenticated = &Error{Status: http.StatusUnauthorized, Code: "unauthenticated", Message: "sign in required"}

// internal은 서버 안쪽 실패다. 응답에는 일반 문구만 나가고 원인은 로그에 남는다.
func internal(cause error) *Error {
	return &Error{Status: http.StatusInternalServerError, Code: "internal", Message: "internal error", Cause: cause}
}

// asError는 임의의 error를 *Error로 바꾼다. *Error가 아니면 내부 실패로 본다.
func asError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return internal(err)
}
