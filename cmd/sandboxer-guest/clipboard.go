package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/lawnect/sandboxer/internal/xclipboard"
)

// 게스트 클립보드는 X 선택(CLIPBOARD)이다. 한글 같은 조합 입력은 키 이벤트로 만들 수 없어서
// 글자를 클립보드에 넣고 붙여넣는다(S0에서 확인한 경로).
// 이 프로그램이 X 프로토콜로 직접 클립보드의 소유자가 된다(internal/xclipboard). 외부 도구(xclip)는 앱이 무엇을
// 요청했는지(형식 질문인지 글자인지) 알려 주지 않아서 끝을 시간으로 짐작해야 했고, 그래서 글자가 겹치거나 사라졌다.
// Ctrl+V는 이 프로그램이 누르지 않는다. 호스트가 이용자의 다른 키와 같은 evdev 키보드로 누른다.
// XTEST로 따로 누르면 evdev가 쥔 수식키와 서로 덮어써서 Ctrl 없이 v만 들어가는 일이 있었다.
// 붙여넣은 뒤에는 이용자가 복사해 둔 글자를 되돌린다.

// 한 번에 다룰 글자의 상한. 페이지의 붙여넣기도 같은 상한을 적용한다.
const maxTextBytes = 8 << 20

// 기다리는 시간 모음. 시험에서는 짧게 줄인다.
var (
	// 이용자의 이전 클립보드를 읽을 때 소유자의 응답을 기다리는 시간.
	readTimeout = 5 * time.Second
	// 앱이 글자를 가져가기를 기다리는 시간의 바탕. 글자가 크면 1 MiB마다 1초를 더한다.
	pasteBaseWait = 5 * time.Second
	// 큰 글자를 INCR 조각으로 나눠 줄 때 조각이 오가는 동안 기한이 늘어나는 폭.
	pasteStallWait = 5 * time.Second
	// 글자를 가져간 뒤 같은 붙여넣기의 요청이 더 이어지는지 보는 조용한 시간. 마지막 요청(형식 질문 포함)을 처리한 때부터 잰다.
	pasteQuietWait = 300 * time.Millisecond
	// 글자를 한 번만 읽힌 붙여넣기가 끝나기 전에 요청 없이 지나야 하는 시간(Wait.QuietOnce를 보라).
	pasteQuietOnceWait = 1500 * time.Millisecond
	// 글자를 준 뒤 요청이 멎은 동안 마지막 요청자를 깨우는 간격.
	pasteNudgeEvery = 20 * time.Millisecond
	// 되돌리기 소유자가 소유권을 쥐었다고 알리기를 기다리는 시간.
	restoreWait = 5 * time.Second
	lockWait    = 10 * time.Second
	lockPath    = browserDir + "/input.lock"
)

// 시험에서 X 서버 연결·되돌리기·자기 실행 파일을 가짜로 바꾼다.
var (
	dialX = func() (xclipboard.Backend, error) {
		x, err := xclipboard.Dial("")
		if err != nil {
			return nil, err
		}
		return x, nil
	}
	restoreClipboard = spawnHolder
	selfPath         = os.Executable
)

// 같은 시간에 두 번 붙여넣으면 클립보드 소유자가 서로 덮어쓰므로 파일 잠금으로 줄을 세운다.
func lockInput() (func(), error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(lockWait)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if err != syscall.EWOULDBLOCK || time.Now().After(deadline) {
			f.Close()
			if err == syscall.EWOULDBLOCK {
				return nil, errors.New("another paste is still running")
			}
			return nil, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// 게스트 클립보드의 글자를 읽는다. 비어 있거나 글자가 아니면 nil을 돌려준다.
func readClipboard() ([]byte, error) {
	b, err := dialX()
	if err != nil {
		return nil, fmt.Errorf("connect to the display: %w", err)
	}
	defer b.Close()
	return b.ReadText(maxTextBytes, readTimeout)
}

// 글자를 붙여넣을 수 있게 클립보드에 올린다. 소유자가 되면 ready에 한 줄을 써서 알리고,
// 호스트가 붙여넣기 키를 누르면 앱이 글자 형식을 요청해 가져가는 것을 확인한 뒤 이용자의 클립보드를 되돌린다.
// 요청 처리와 끝 판정은 xclipboard.Paste가 한다. 끝은 시간 짐작이 아니라 "글자 형식 요청을 처리했는가"다.
// 키를 다시 누르게 하는 재시도는 없다. 앱이 무엇을 요청했는지 알기 때문이다. 기한 안에 글자 요청이 끝내 없으면 오류로 끝난다.
func pasteText(text []byte, ready io.Writer) error {
	if len(text) == 0 {
		return nil
	}
	if len(text) > maxTextBytes {
		return errors.New("text too large")
	}
	if !utf8.Valid(text) || bytes.IndexByte(text, 0) >= 0 {
		return errors.New("text is not valid UTF-8")
	}
	unlock, err := lockInput()
	if err != nil {
		return err
	}
	defer unlock()
	b, err := dialX()
	if err != nil {
		return fmt.Errorf("connect to the display: %w", err)
	}
	defer b.Close()
	cfg := xclipboard.PasteConfig{
		ReadTimeout: readTimeout,
		Wait: xclipboard.Wait{
			Deadline:  pasteBaseWait + time.Duration(len(text)/(1<<20))*time.Second,
			Stall:     pasteStallWait,
			Quiet:     pasteQuietWait,
			QuietOnce: pasteQuietOnceWait,
			Nudge:     pasteNudgeEvery,
		},
		MaxText: maxTextBytes,
		Restore: restoreClipboard,
		Log:     os.Stderr,
	}
	return xclipboard.Paste(b, text, cfg, func() error {
		_, err := io.WriteString(ready, "ready\n")
		return err
	})
}

// spawnHolder는 이용자의 이전 클립보드 글자를 내주는 소유자를 떼어 낸 프로세스로 띄운다.
// 붙여넣기 프로세스는 끝나면 소유권이 사라지므로, 되돌린 글자를 쥘 프로세스가 따로 남아야 한다
// (xclip -in이 배경에 남던 것과 같다). 새 세션으로 띄워서 에이전트가 붙여넣기 프로세스 그룹을 끝내도 살아남고,
// 다른 앱이 클립보드를 가져가면 스스로 끝난다. 소유권을 쥐었다는 알림을 받은 뒤에 돌아온다.
func spawnHolder(previous []byte, since uint32) error {
	self, err := selfPath()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, "clipboard", "hold", "--since", strconv.FormatUint(uint64(since), 10))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	if err = cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return err
	}
	// 글자가 파이프 버퍼보다 커도 막히지 않게 따로 쓴다.
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		_, _ = stdin.Write(previous)
		_ = stdin.Close()
	}()
	lines := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		lines <- strings.TrimSpace(line)
	}()
	select {
	case line := <-lines:
		switch line {
		case "owned":
			<-writeDone
			// 이 프로세스는 곧 끝나므로 기다리지 않는다. 자식은 init이 거둔다.
			return cmd.Process.Release()
		case "superseded":
			<-writeDone
			_ = cmd.Wait()
			return xclipboard.ErrSuperseded
		}
		<-writeDone
		_ = cmd.Wait()
		if line == "" {
			return errors.New("clipboard holder exited without a result")
		}
		return errors.New("clipboard holder: " + line)
	case <-time.After(restoreWait):
		_ = cmd.Process.Kill()
		_ = stdin.Close()
		<-writeDone
		<-lines
		_ = cmd.Wait()
		return fmt.Errorf("clipboard holder did not own the clipboard within %v", restoreWait)
	}
}

// input text: 표준 입력의 글자를 붙여넣을 수 있게 클립보드에 올리고 표준 출력에 "ready"를 쓴다.
// 호스트가 그 뒤에 Ctrl+V를 누르면 포커스 창이 글자를 가져가고 끝난다. "ready"는 한 번만 쓴다.
func inputCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 1 || args[0] != "text" {
		return errors.New("usage: sandboxer-guest input text")
	}
	text, err := io.ReadAll(io.LimitReader(in, maxTextBytes+1))
	if err != nil {
		return err
	}
	return pasteText(text, out)
}

// clipboard read: 게스트 클립보드의 글자를 표준 출력으로 낸다.
func clipboardCommand(args []string, out io.Writer) error {
	if len(args) != 1 || args[0] != "read" {
		return errors.New("usage: sandboxer-guest clipboard read | clipboard hold --since N")
	}
	text, err := readClipboard()
	if err != nil {
		return err
	}
	_, err = out.Write(text)
	return err
}

// clipboard hold --since N: 표준 입력의 글자를 CLIPBOARD로 내주며 다른 앱이 가져갈 때까지 남는다.
// 소유권을 쥐면 표준 출력에 "owned"를, N 뒤에 다른 앱이 이미 가져갔으면 "superseded"를 쓴다.
// 붙여넣기가 끝난 뒤 이용자의 이전 클립보드를 되돌리는 데 쓰며 spawnHolder가 부른다.
func holdCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 2 || args[0] != "--since" {
		return errors.New("usage: sandboxer-guest clipboard hold --since N")
	}
	since, err := strconv.ParseUint(args[1], 10, 32)
	if err != nil {
		return errors.New("--since must be a server time (an unsigned 32-bit number)")
	}
	text, err := io.ReadAll(io.LimitReader(in, maxTextBytes+1))
	if err != nil {
		return err
	}
	if len(text) == 0 || len(text) > maxTextBytes {
		return errors.New("clipboard hold needs 1 byte to 8 MiB of text on standard input")
	}
	b, err := dialX()
	if err != nil {
		return fmt.Errorf("connect to the display: %w", err)
	}
	defer b.Close()
	err = xclipboard.Hold(b, text, uint32(since), func() { _, _ = io.WriteString(out, "owned\n") })
	if errors.Is(err, xclipboard.ErrSuperseded) {
		_, _ = io.WriteString(out, "superseded\n")
		return nil
	}
	if err != nil && !errors.Is(err, xclipboard.ErrClosed) {
		_, _ = io.WriteString(out, "error: "+err.Error()+"\n")
	}
	return err
}
