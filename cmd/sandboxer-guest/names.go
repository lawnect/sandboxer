package main

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lawnect/sandboxer/internal/guestagent"
)

// 파일 이름 한 개를 검증한다. 경로 조각이 섞이면 ~/Downloads 밖을 가리킬 수 있으므로
// 올리기·내려받기 모두 이 함수를 거친다.
const maxNameBytes = 255

// 올리기 중인 임시 파일은 이 접두어로 만든다. 같은 접두어의 이름은 받지 않는다.
const uploadPrefix = ".sandboxer-upload-"

func validateName(name string) error {
	switch {
	case name == "":
		return codedError(guestagent.CodeInvalidPath, "empty file name")
	case len(name) > maxNameBytes:
		return codedError(guestagent.CodeInvalidPath, "file name too long")
	case name == "." || name == "..":
		return codedError(guestagent.CodeInvalidPath, "file name is a path component")
	case !utf8.ValidString(name):
		return codedError(guestagent.CodeInvalidPath, "file name is not valid UTF-8")
	case strings.HasPrefix(name, uploadPrefix):
		return codedError(guestagent.CodeInvalidPath, "file name uses a reserved prefix")
	}
	for _, r := range name {
		switch {
		case r == '/' || r == '\\':
			return codedError(guestagent.CodeInvalidPath, "file name contains a path separator")
		case unicode.IsControl(r):
			return codedError(guestagent.CodeInvalidPath, "file name contains a control character")
		case isBidiControl(r):
			return codedError(guestagent.CodeInvalidPath, "file name contains a text direction control")
		}
	}
	return nil
}

// 글자 방향을 바꿔 확장자를 가리는 제어 문자인지 본다.
func isBidiControl(r rune) bool {
	return r == 0x200e || r == 0x200f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069)
}

// 같은 이름이 이미 있을 때 "이름 (1).확장자"처럼 번호를 붙인 후보를 만든다.
func numberedName(name string, n int) string {
	if n == 0 {
		return name
	}
	dot := strings.LastIndex(name, ".")
	if dot <= 0 {
		return name + " (" + strconv.Itoa(n) + ")"
	}
	return name[:dot] + " (" + strconv.Itoa(n) + ")" + name[dot:]
}
