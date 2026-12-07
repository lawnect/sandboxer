package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/lawnect/sandboxer/internal/guestagent"
)

// 에이전트 데몬의 판 이름. 호스트가 hello 프레임으로 확인한다.
const agentVersion = "0.1.0-dev"

// 데몬 로그 폴더. root만 읽는다(agent·browser 계정은 이 로그를 볼 수 없다).
const agentLogDir = "/run/sandboxer-agent"

// agentCommand는 에이전트 관련 하위 명령을 처리한다.
//   - agent: root로 도는 데몬. 표준 입출력으로 길이 접두 JSON 프레임을 주고받는다.
//   - fs-helper: 데몬이 agent 자격으로 띄우는 파일 보조 프로세스. root로는 거절한다.
func agentCommand(args []string) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "agent":
		return true, runAgent(args[1:])
	case "fs-helper":
		return true, runFSHelper(args[1:])
	}
	return false, nil
}

func runAgent(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: sandboxer-guest agent")
	}
	if os.Geteuid() != 0 {
		return errors.New("agent requires root")
	}
	agent, err := guestagent.LookupAccount("agent")
	if err != nil {
		return err
	}
	browser, err := guestagent.LookupAccount("browser")
	if err != nil {
		return err
	}
	// 로그는 표준 오류(페이지가 읽어 콘솔에 요약한다)와 root 전용 파일에 같이 남긴다.
	sinks := []io.Writer{os.Stderr}
	if err := os.MkdirAll(agentLogDir, 0o700); err == nil {
		if f, err := os.OpenFile(agentLogDir+"/agent.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			defer f.Close()
			sinks = append(sinks, f)
		}
	}
	log := guestagent.NewLogger(sinks...)
	syscall.Umask(0o022)
	// 표준 출력이 닫혀도 SIGPIPE로 죽지 않고 쓰기 오류로 정리한다.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	srv := guestagent.New(guestagent.Config{Build: agentVersion, Agent: agent, Browser: browser}, log)
	log.Infof("agent %s started as uid %d (agent uid %d, browser uid %d)", agentVersion, os.Geteuid(), agent.UID, browser.UID)
	err = srv.Serve(ctx, os.Stdin, os.Stdout)
	if err != nil {
		log.Errorf("agent stopped: %v", err)
	} else {
		log.Infof("agent stopped")
	}
	return err
}

func runFSHelper(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: sandboxer-guest fs-helper")
	}
	// 파일 권한은 이 프로세스의 자격으로 커널이 판정한다. root로 돌면 그 보장이 없어 거절한다.
	if os.Geteuid() == 0 {
		return errors.New("fs-helper must not run as root")
	}
	os.Exit(guestagent.RunFSHelper(os.Stdin, os.Stdout, os.Stderr))
	return nil
}
