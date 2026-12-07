package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/lawnect/sandboxer/internal/guest/storage"
)

// 저장소(데이터 디스크)와 호스트 꾸러미 명령은 root만 돌린다.
// 페이지가 AI에게 제어를 넘기기 전에 부르고, 결과는 JSON 한 덩어리로 표준 출력에 낸다.
// 실패는 표준 오류의 마지막 줄 "sandboxer-storage: <코드>: <이유>"로 알린다.
func storageCommand(args []string) (bool, error) {
	if len(args) == 0 || (args[0] != "storage" && args[0] != "packages") {
		return false, nil
	}
	if os.Geteuid() != 0 {
		return true, errors.New(args[0] + " requires root")
	}
	err := runStorage(args, os.Stdin, os.Stdout)
	var coded *storage.Error
	if errors.As(err, &coded) {
		fmt.Fprintln(os.Stderr, "sandboxer-storage:", coded.Error())
		return true, errors.New(coded.Code)
	}
	return true, err
}

func printJSON(out io.Writer, v any) error {
	return json.NewEncoder(out).Encode(v)
}

func runStorage(args []string, in io.Reader, out io.Writer) error {
	g := storage.NewGuest()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	switch {
	case args[0] == "storage" && len(args) >= 2 && args[1] == "open":
		flags := flag.NewFlagSet("storage open", flag.ContinueOnError)
		device := flags.String("device", "", "block device of the home disk")
		keep := flags.Bool("keep-logins", false, "keep the browser profile under /home")
		if err := flags.Parse(args[2:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New("unexpected arguments for storage open")
		}
		state, err := g.Open(ctx, storage.OpenOptions{Device: *device, KeepLogins: *keep})
		if err != nil {
			return err
		}
		return printJSON(out, state)
	case args[0] == "storage" && len(args) == 2 && args[1] == "status":
		usage, err := g.Status()
		if err != nil {
			return err
		}
		return printJSON(out, usage)
	case args[0] == "storage" && len(args) == 2 && args[1] == "check":
		result, err := g.Check(ctx)
		if err != nil {
			return err
		}
		return printJSON(out, result)
	case args[0] == "packages" && len(args) == 2 && args[1] == "install":
		var lists storage.PackageLists
		dec := json.NewDecoder(io.LimitReader(in, 1<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&lists); err != nil {
			return fmt.Errorf("package list: %w", err)
		}
		report, err := g.Install(ctx, lists, func(line string) { fmt.Fprintln(os.Stderr, "sandboxer-packages:", line) })
		if err != nil {
			return err
		}
		return printJSON(out, report)
	}
	return errors.New("usage: sandboxer-guest storage open --device <dev> [--keep-logins] | storage status | storage check | packages install")
}
