// 게스트 시작 명령은 리눅스 이미지 안에서 실행한다.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const displayDir = "/run/sandboxer-display"
const browserDir = "/run/sandboxer-browser"
const authority = displayDir + "/authority"

func launch(logPath, name string, args ...string) (*os.Process, error) {
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd.Process, nil
}

func ids(account string) (int, int, error) {
	u, err := user.Lookup(account)
	if err != nil {
		return 0, 0, err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, 0, err
	}
	gid, err := strconv.Atoi(u.Gid)
	return uid, gid, err
}

func inputConfig() (string, error) {
	data, err := os.ReadFile("/etc/sandboxer/display.conf")
	if err != nil {
		return "", err
	}
	var keyboard, pointer string
	events, err := filepath.Glob("/sys/class/input/event*")
	if err != nil {
		return "", err
	}
	for _, event := range events {
		name, err := os.ReadFile(filepath.Join(event, "device/name"))
		if err != nil {
			continue
		}
		dev := filepath.Join("/dev/input", filepath.Base(event))
		info, err := os.Stat(dev)
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			continue
		}
		label := strings.ToLower(string(name))
		switch {
		case strings.Contains(label, "keyboard"):
			keyboard = dev
		case strings.Contains(label, "tablet") || strings.Contains(label, "absolute"):
			pointer = dev
		}
	}
	if keyboard == "" || pointer == "" {
		return "", errors.New("missing keyboard or absolute pointer")
	}
	return strings.NewReplacer("@KEYBOARD@", keyboard, "@POINTER@", pointer).Replace(string(data)), nil
}

func display(uid, gid int) error {
	if os.Geteuid() != 0 {
		return errors.New("display requires root")
	}
	config, err := inputConfig()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(displayDir, 0750); err != nil {
		return err
	}
	if err = os.Chown(displayDir, 0, gid); err != nil {
		return err
	}
	if err = os.MkdirAll(browserDir, 0700); err != nil {
		return err
	}
	if err = os.Chown(browserDir, uid, gid); err != nil {
		return err
	}
	if err = os.WriteFile(displayDir+"/display.conf", []byte(config), 0600); err != nil {
		return err
	}
	var cookie [16]byte
	if _, err = rand.Read(cookie[:]); err != nil {
		return err
	}
	if err = os.WriteFile(authority, nil, 0600); err != nil {
		return err
	}
	// X 인증 쿠키가 /proc/<pid>/cmdline에 노출되지 않도록 표준 입력(source -)으로 넘긴다.
	cmd := exec.Command("xauth", "-f", authority, "source", "-")
	cmd.Stdin = strings.NewReader("add :0 . " + hex.EncodeToString(cookie[:]) + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("xauth: %w: %s", err, out)
	}
	if err = os.Chown(authority, 0, gid); err != nil {
		return err
	}
	if err = os.Chmod(authority, 0640); err != nil {
		return err
	}
	proc, err := launch(displayDir+"/start.log", "/usr/lib/xorg/Xorg", ":0", "-noreset", "-nolisten", "tcp", "-auth", authority, "-config", displayDir+"/display.conf", "-logfile", displayDir+"/server.log")
	if err != nil {
		return err
	}
	for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); {
		if exec.Command("xdpyinfo").Run() == nil {
			return proc.Release()
		}
		var ws syscall.WaitStatus
		if pid, err := syscall.Wait4(proc.Pid, &ws, syscall.WNOHANG, nil); err == nil && pid == proc.Pid {
			return fmt.Errorf("Xorg exited before display became ready (status %d)", ws.ExitStatus())
		}
		time.Sleep(250 * time.Millisecond)
	}
	_ = proc.Kill()
	_, _ = proc.Wait()
	return errors.New("display readiness timed out")
}

func run(args []string) error {
	if handled, err := storageCommand(args); handled {
		return err
	}
	os.Setenv("DISPLAY", ":0")
	os.Setenv("XAUTHORITY", authority)
	if handled, err := userCommand(args); handled {
		return err
	}
	if handled, err := agentCommand(args); handled {
		return err
	}
	uid, gid, err := ids("browser")
	if err != nil {
		return err
	}
	if len(args) == 2 && args[0] == "display" && args[1] == "start" {
		return display(uid, gid)
	}
	return errors.New("usage: sandboxer-guest display start | agent | input text | clipboard read | clipboard hold --since N | files list|put|get | storage open|status|check | packages install")
}
func main() {
	if err := run(os.Args[1:]); err != nil {
		reportFailure(os.Stderr, err)
		os.Exit(1)
	}
}
