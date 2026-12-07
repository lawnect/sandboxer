package main

import (
	"bufio"
	"errors"
	"os"
)

// 글자 넣기·클립보드·파일 하위 명령은 browser 계정으로만 돈다.
// 화면 서버의 X 인증과 ~/Downloads가 모두 이 계정의 것이기 때문이다.
func userCommand(args []string) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "input", "clipboard", "files":
	default:
		return false, nil
	}
	uid, _, err := ids("browser")
	if err != nil {
		return true, err
	}
	if os.Geteuid() != uid {
		return true, errors.New(args[0] + " requires the browser account")
	}
	// 화면 서버 연결 정보는 호출자가 넘기지 않아도 되게 여기서 고정한다.
	os.Setenv("DISPLAY", ":0")
	os.Setenv("XAUTHORITY", authority)
	out := bufio.NewWriterSize(os.Stdout, 256<<10)
	var runErr error
	switch args[0] {
	case "input":
		// "ready"는 호스트가 바로 읽어야 해서 버퍼를 거치지 않고 쓴다.
		runErr = inputCommand(args[1:], os.Stdin, os.Stdout)
	case "clipboard":
		if len(args) > 1 && args[1] == "hold" {
			// "owned"는 부른 쪽이 바로 읽어야 해서 버퍼를 거치지 않고 쓴다.
			runErr = holdCommand(args[2:], os.Stdin, os.Stdout)
		} else {
			runErr = clipboardCommand(args[1:], out)
		}
	case "files":
		runErr = filesCommand(args[1:], bufio.NewReaderSize(os.Stdin, 256<<10), out)
	}
	if err := out.Flush(); err != nil && runErr == nil {
		runErr = err
	}
	return true, runErr
}
