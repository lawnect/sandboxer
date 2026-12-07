package admin

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// 빌드 상태 값이다.
const (
	BuildRunning     = "running"
	BuildSucceeded   = "succeeded"
	BuildFailed      = "failed"
	BuildInterrupted = "interrupted"
)

const (
	logTailLines   = 200      // API가 돌려주는 로그 줄 수
	logLineLimit   = 2000     // 줄 하나의 최대 글자 수
	logFileLimit   = 4 << 20  // 빌드 로그 파일 하나의 최대 크기
	buildsDirName  = "builds" // 데이터 폴더 안의 빌드 로그 폴더
	historyEntries = 10       // API가 돌려주는 지난 빌드 수
	stopGrace      = 15 * time.Second
)

// BuildInfo는 이미지 빌드 한 번의 기록이다.
type BuildInfo struct {
	ID         int64  `json:"id"`
	State      string `json:"state"`
	StartedAt  string `json:"startedAt"`
	FinishedAt string `json:"finishedAt,omitempty"`
	StartedBy  string `json:"startedBy"`
	Level      int    `json:"level"`
	Error      string `json:"error,omitempty"`
}

// BuildStatus는 빌드 화면이 그리는 전부다.
type BuildStatus struct {
	// Enabled가 false이면 이 서버는 이미지 빌드를 켜지 않았다(--builder docker가 없다).
	Enabled bool        `json:"enabled"`
	Running bool        `json:"running"`
	Current *BuildInfo  `json:"current"`
	History []BuildInfo `json:"history"`
	Log     []string    `json:"log"`
}

// Runner는 외부 명령을 돌린다. 시험이 대신할 수 있게 인터페이스로 둔다.
type Runner interface {
	Run(ctx context.Context, dir, name string, args []string, out io.Writer) error
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, dir, name string, args []string, out io.Writer) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = out, out
	// 자식 프로세스(go run → sandboxer-image → docker) 전체에 인터럽트를 전달하도록 별도 프로세스 그룹을 연다.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// 중지할 때는 먼저 프로세스 그룹에 인터럽트로 정리할 틈을 주고, 그래도 끝나지 않으면 강제로 끝낸다.
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
			return cmd.Process.Signal(syscall.SIGINT)
		}
		return nil
	}
	cmd.WaitDelay = stopGrace
	return cmd.Run()
}

// BuilderConfig는 이미지 빌드 켜기에 필요한 값이다. Mode가 비어 있으면 빌드는 꺼진다.
type BuilderConfig struct {
	Mode     string // "" 또는 "docker"
	RepoDir  string // image/ 레시피와 cmd/가 있는 소스 폴더
	ImageDir string
	Runner   Runner
	// Preflight가 있으면 시작할 때 도구 점검 대신 이것을 부른다(시험용).
	Preflight func() error
}

// Builder는 이미지 빌드를 한 번에 하나만 돌린다.
type Builder struct {
	cfg   BuilderConfig
	store *Store

	mu      sync.Mutex
	running *runningBuild
	wg      sync.WaitGroup
	closing bool
}

type runningBuild struct {
	info   BuildInfo
	cancel context.CancelFunc
	log    *tailBuffer
}

// NewBuilder는 빌드 설정을 점검하고 Builder를 만든다. Mode가 비어 있으면 빌드가 꺼진 Builder다.
// 지난 실행에서 끝나지 못한 빌드 기록은 interrupted로 바꾼다.
func NewBuilder(store *Store, cfg BuilderConfig) (*Builder, error) {
	b := &Builder{cfg: cfg, store: store}
	if _, err := store.db.Exec("UPDATE image_builds SET state = ?, finished_at = ?, error = 'the server stopped during the build' WHERE state = ?",
		BuildInterrupted, stamp(store.now()), BuildRunning); err != nil {
		return nil, fmt.Errorf("mark interrupted builds: %w", err)
	}
	if cfg.Mode == "" {
		return b, nil
	}
	if cfg.Mode != "docker" {
		return nil, fmt.Errorf("unknown builder %q (only \"docker\" is supported)", cfg.Mode)
	}
	if b.cfg.Runner == nil {
		b.cfg.Runner = execRunner{}
	}
	check := cfg.Preflight
	if check == nil {
		check = b.defaultPreflight
	}
	if err := check(); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *Builder) defaultPreflight() error {
	for _, tool := range []string{"docker", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("--builder docker needs %s in PATH: %w", tool, err)
		}
	}
	recipe := filepath.Join(b.cfg.RepoDir, "image", "config", "release.json")
	if _, err := os.Stat(recipe); err != nil {
		return fmt.Errorf("--builder-dir %q is not a source checkout with the image recipe: %w", b.cfg.RepoDir, err)
	}
	return nil
}

// Enabled는 이미지 빌드 동작이 켜져 있는지다.
func (b *Builder) Enabled() bool { return b.cfg.Mode != "" }

// Start는 빌드를 백그라운드로 시작한다. 이미 돌고 있으면 거절한다.
func (b *Builder) Start(ctx context.Context, who Actor, level int) (BuildInfo, *Error) {
	if !b.Enabled() {
		return BuildInfo{}, conflict("builder_off", "image builds are not enabled on this server")
	}
	if level == 0 {
		level = 3
	}
	if level < 1 || level > 22 {
		return BuildInfo{}, invalid("level", "out_of_range", "the compression level must be between 1 and 22")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closing {
		return BuildInfo{}, conflict("shutting_down", "the server is shutting down")
	}
	if b.running != nil {
		return BuildInfo{}, conflict("build_running", "an image build is already running")
	}
	info := BuildInfo{State: BuildRunning, StartedAt: stamp(b.store.now()), StartedBy: who.Name, Level: level}
	err := b.store.inTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "INSERT INTO image_builds(started_at, state, started_by, level) VALUES (?, ?, ?, ?)", info.StartedAt, info.State, info.StartedBy, level)
		if err != nil {
			return err
		}
		if info.ID, err = result.LastInsertId(); err != nil {
			return err
		}
		return b.store.appendAudit(ctx, tx, who, "image.build_start", strconv.FormatInt(info.ID, 10), map[string]any{"level": level}, outcomeOK)
	})
	if err != nil {
		return BuildInfo{}, internal(err)
	}
	logFile, err := b.openLog(info.ID)
	if err != nil {
		slog.Warn("build log file unavailable; the log stays in memory only", "build", info.ID, "error", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	run := &runningBuild{info: info, cancel: cancel, log: newTailBuffer(logTailLines, logFile)}
	b.running = run
	b.wg.Add(1)
	go b.run(runCtx, run, who)
	return info, nil
}

func (b *Builder) openLog(id int64) (*os.File, error) {
	dir := filepath.Join(b.store.dir, buildsDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(dir, fmt.Sprintf("%d.log", id)), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
}

func (b *Builder) run(ctx context.Context, run *runningBuild, who Actor) {
	defer b.wg.Done()
	defer run.cancel()
	args := []string{"run", "./cmd/sandboxer-image", "build", "--out", b.cfg.ImageDir, "--level", strconv.Itoa(run.info.Level), "--packages-from", b.store.dir}
	fmt.Fprintf(run.log, "$ go %s\n", strings.Join(args, " "))
	err := b.cfg.Runner.Run(ctx, b.cfg.RepoDir, "go", args, run.log)
	run.log.Close()

	finished := run.info
	finished.FinishedAt = stamp(b.store.now())
	action := "image.build_finish"
	outcome := outcomeOK
	switch {
	case err == nil:
		finished.State = BuildSucceeded
	case ctx.Err() != nil:
		finished.State, finished.Error = BuildInterrupted, "the build was stopped"
		action, outcome = "image.build_failed", outcomeFailed
	default:
		finished.State, finished.Error = BuildFailed, shorten(err.Error(), 500)
		action, outcome = "image.build_failed", outcomeFailed
		slog.Error("image build failed", "build", finished.ID, "error", err)
	}
	// 마무리 기록은 서버가 닫히는 중에도 남겨야 하므로 끊긴 컨텍스트로 쓴다.
	writeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if dbErr := b.store.inTx(writeCtx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(writeCtx, "UPDATE image_builds SET state = ?, finished_at = ?, error = ? WHERE id = ?", finished.State, finished.FinishedAt, finished.Error, finished.ID); err != nil {
			return err
		}
		detail := map[string]any{"state": finished.State}
		if finished.Error != "" {
			detail["error"] = finished.Error
		}
		return b.store.appendAudit(writeCtx, tx, Actor{Name: who.Name}, action, strconv.FormatInt(finished.ID, 10), detail, outcome)
	}); dbErr != nil {
		slog.Error("could not record the end of an image build", "build", finished.ID, "error", dbErr)
	}
	b.mu.Lock()
	b.running = nil
	b.mu.Unlock()
}

func shorten(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// Status는 지금 돌고 있는 빌드나 가장 최근 빌드와 로그 끝부분, 지난 기록을 돌려준다.
func (b *Builder) Status(ctx context.Context) (BuildStatus, error) {
	status := BuildStatus{Enabled: b.Enabled(), History: []BuildInfo{}, Log: []string{}}
	if !status.Enabled {
		return status, nil
	}
	rows, err := b.store.db.QueryContext(ctx, `SELECT id, state, started_at, COALESCE(finished_at, ''), started_by, level, error
		FROM image_builds ORDER BY id DESC LIMIT ?`, historyEntries)
	if err != nil {
		return status, err
	}
	defer rows.Close()
	for rows.Next() {
		var info BuildInfo
		if err := rows.Scan(&info.ID, &info.State, &info.StartedAt, &info.FinishedAt, &info.StartedBy, &info.Level, &info.Error); err != nil {
			return status, err
		}
		status.History = append(status.History, info)
	}
	if err := rows.Err(); err != nil {
		return status, err
	}
	b.mu.Lock()
	running := b.running
	b.mu.Unlock()
	switch {
	case running != nil:
		status.Running = true
		info := running.info
		status.Current = &info
		status.Log = running.log.Lines()
	case len(status.History) > 0:
		current := status.History[0]
		status.Current = &current
		status.Log = b.readLogTail(current.ID)
	}
	return status, nil
}

func (b *Builder) readLogTail(id int64) []string {
	data, err := os.ReadFile(filepath.Join(b.store.dir, buildsDirName, fmt.Sprintf("%d.log", id)))
	if err != nil {
		return []string{}
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return []string{}
	}
	if len(lines) > logTailLines {
		lines = lines[len(lines)-logTailLines:]
	}
	for i, line := range lines {
		lines[i] = shorten(strings.TrimRight(line, "\r"), logLineLimit)
	}
	return lines
}

// Close는 돌고 있는 빌드를 멈추고 마무리 기록이 끝나기를 기다린다.
func (b *Builder) Close() {
	b.mu.Lock()
	b.closing = true
	running := b.running
	b.mu.Unlock()
	if running != nil {
		running.cancel()
	}
	done := make(chan struct{})
	go func() { b.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(stopGrace + 5*time.Second):
		slog.Warn("an image build did not stop in time")
	}
}

// tailBuffer는 명령 출력을 줄로 나눠 마지막 n줄만 메모리에 두고, 파일에도 이어 쓴다(크기 상한 있음).
type tailBuffer struct {
	mu      sync.Mutex
	lines   []string
	max     int
	pending []byte
	file    *os.File
	written int
}

func newTailBuffer(max int, file *os.File) *tailBuffer { return &tailBuffer{max: max, file: file} }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file != nil && t.written < logFileLimit {
		n := min(len(p), logFileLimit-t.written)
		if _, err := t.file.Write(p[:n]); err != nil {
			slog.Warn("build log file write failed; the log stays in memory only", "error", err)
			t.file.Close()
			t.file = nil
		}
		t.written += n
		if t.written >= logFileLimit && t.file != nil {
			t.file.WriteString("\n[log file limit reached; the rest is not saved]\n")
		}
	}
	t.pending = append(t.pending, p...)
	for {
		i := bytes.IndexByte(t.pending, '\n')
		if i < 0 {
			break
		}
		t.addLine(string(t.pending[:i]))
		t.pending = t.pending[i+1:]
	}
	if len(t.pending) > 1<<20 { // 줄바꿈 없는 긴 출력이 메모리를 채우지 않게 한다
		t.addLine(shorten(string(t.pending), logLineLimit))
		t.pending = nil
	}
	return len(p), nil
}

func (t *tailBuffer) addLine(line string) {
	line = shorten(strings.TrimRight(line, "\r"), logLineLimit)
	t.lines = append(t.lines, line)
	if over := len(t.lines) - t.max; over > 0 {
		t.lines = append([]string(nil), t.lines[over:]...)
	}
}

// Lines는 지금까지의 마지막 줄들이다(아직 줄바꿈이 오지 않은 끝부분 포함).
func (t *tailBuffer) Lines() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := append([]string{}, t.lines...)
	if len(t.pending) > 0 {
		out = append(out, shorten(strings.TrimRight(string(t.pending), "\r"), logLineLimit))
	}
	if over := len(out) - t.max; over > 0 {
		out = out[over:]
	}
	return out
}

// Close는 로그 파일을 닫고 줄바꿈 없이 끝난 마지막 줄을 남긴다.
func (t *tailBuffer) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.pending) > 0 {
		t.addLine(string(t.pending))
		t.pending = nil
	}
	if t.file != nil {
		t.file.Close()
		t.file = nil
	}
}
