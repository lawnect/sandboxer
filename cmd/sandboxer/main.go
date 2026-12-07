package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/lawnect/sandboxer/internal/admin"
	"github.com/lawnect/sandboxer/internal/devserver"
	"github.com/lawnect/sandboxer/internal/egress"
	"github.com/lawnect/sandboxer/web"
)

// version은 릴리스 빌드 때 -ldflags -X로 채운다.
var version = "0.0.0-dev"

const usage = `usage: sandboxer dev --image-dir <directory> [--data-dir <directory>]
       sandboxer serve --data-dir <directory> --public-url <https://host>
       sandboxer healthcheck [--url http://127.0.0.1:8080/healthz]
       sandboxer version

dev (development only):

  --image-dir     image directory (default image/out)
  --listen        sandbox page address (default 127.0.0.1:8080)
  --web-dir       override the built page directory
  --data-dir      turn on the admin console and keep its data here
  --admin-listen  admin console address (default 127.0.0.1:8081)
  --admin-host    extra Host name the admin console accepts (comma separated)
  --builder       "docker" lets the console build images (needs docker and go in PATH)
  --builder-dir   source checkout that holds image/ and cmd/ (default .)`

func main() {
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "serve":
			serveCommand(os.Args[2:])
			return
		case "healthcheck":
			healthcheckCommand(os.Args[2:])
			return
		case "version", "--version", "-version":
			fmt.Println("sandboxer " + version)
			return
		}
	}
	if len(os.Args) < 2 || os.Args[1] != "dev" {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	flags := flag.NewFlagSet("dev", flag.ExitOnError)
	flags.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	dir := flags.String("image-dir", "image/out", "image directory")
	listen := flags.String("listen", "127.0.0.1:8080", "development address")
	webDir := flags.String("web-dir", "", "override the built page directory")
	dataDir := flags.String("data-dir", "", "admin console data directory")
	adminListen := flags.String("admin-listen", "127.0.0.1:8081", "admin console address")
	adminHost := flags.String("admin-host", "", "extra Host names the admin console accepts (comma separated)")
	builder := flags.String("builder", "", "image builder (docker)")
	builderDir := flags.String("builder-dir", ".", "source checkout with image/ and cmd/")
	flags.Parse(os.Args[2:])

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *dir, *listen, *webDir, *dataDir, *adminListen, *adminHost, *builder, *builderDir); err != nil {
		slog.Error("sandboxer stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, dir, listen, webDir, dataDir, adminListen, adminHost, builder, builderDir string) error {
	holder := egress.NewHolder(nil)
	if dataDir == "" {
		if builder != "" {
			return errors.New("--builder needs --data-dir")
		}
		return devserver.Serve(ctx, devserver.Options{Listen: listen, ImageDir: dir, WebDir: webDir, Egress: holder})
	}
	assets := web.Assets(dir)
	if webDir != "" {
		assets = os.DirFS(webDir)
	}
	if _, err := fs.Stat(assets, "admin/index.html"); err != nil {
		return fmt.Errorf("the admin page is not built (run npm run build in web/): %w", err)
	}
	var hosts []string
	for _, name := range strings.Split(adminHost, ",") {
		if name = strings.TrimSpace(name); name != "" {
			hosts = append(hosts, name)
		}
	}
	envSSO, ssoWarnings := admin.SSOFromEnv(os.Getenv)
	for _, w := range ssoWarnings {
		slog.Warn(w)
	}
	console, err := admin.New(ctx, admin.Config{
		Listen: adminListen, DataDir: dataDir, ImageDir: dir, Assets: assets, Egress: holder, AllowedHosts: hosts,
		Builder: admin.BuilderConfig{Mode: builder, RepoDir: builderDir},
		Store:   admin.Options{EnvSSO: envSSO},
	})
	if err != nil {
		return err
	}
	// 한쪽 리스너가 멈추면 다른 쪽도 같이 닫는다.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	failures := make(chan error, 2)
	go func() { failures <- console.Serve(ctx) }()
	count := 1
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		// 이미지가 아직 없으면 샌드박스 페이지는 열 수 없다. 콘솔에서 이미지를 만든 뒤 다시 시작한다.
		slog.Warn("no image found, so only the admin console is running; build an image, then restart", "imageDir", dir)
	} else {
		count++
		go func() {
			err := devserver.Serve(ctx, devserver.Options{Listen: listen, ImageDir: dir, WebDir: webDir, Egress: holder, Hosts: console.Store()})
			if err != nil {
				err = fmt.Errorf("sandbox page: %w", err)
			}
			failures <- err
		}()
	}
	var first error
	for range count {
		err := <-failures
		if first == nil {
			first = err
		}
		cancel()
	}
	return first
}
