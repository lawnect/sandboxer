package admin

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRunner는 시험이 직접 끝내거나 실패시키는 빌드 명령이다.
type fakeRunner struct {
	mu      sync.Mutex
	calls   [][]string
	dirs    []string
	started chan struct{}
	release chan error
	output  string
}

func newFakeRunner(output string) *fakeRunner {
	return &fakeRunner{started: make(chan struct{}, 4), release: make(chan error, 4), output: output}
}

func (f *fakeRunner) Run(ctx context.Context, dir, name string, args []string, out io.Writer) error {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string{name}, args...))
	f.dirs = append(f.dirs, dir)
	f.mu.Unlock()
	io.WriteString(out, f.output)
	f.started <- struct{}{}
	select {
	case err := <-f.release:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func newTestBuilder(t *testing.T, s *testStore, runner Runner) *Builder {
	t.Helper()
	b, err := NewBuilder(s.Store, BuilderConfig{Mode: "docker", RepoDir: "/src/checkout", ImageDir: "/images", Runner: runner, Preflight: func() error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return b
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestBuilderIsOffUnlessEnabled(t *testing.T) {
	s, who := newHostFixture(t)
	b, err := NewBuilder(s.Store, BuilderConfig{})
	if err != nil {
		t.Fatal(err)
	}
	status, err := b.Status(context.Background())
	if err != nil || status.Enabled || status.Running {
		t.Fatalf("status = %+v, %v", status, err)
	}
	_, e := b.Start(context.Background(), who, 0)
	mustFailWith(t, e, 409, "conflict", "builder_off")
	if _, err := NewBuilder(s.Store, BuilderConfig{Mode: "podman"}); err == nil {
		t.Fatal("an unknown builder was accepted")
	}
	// 점검이 실패하면 시작할 때 원인과 함께 막는다.
	_, err = NewBuilder(s.Store, BuilderConfig{Mode: "docker", Preflight: func() error { return errors.New("docker missing") }})
	if err == nil || !strings.Contains(err.Error(), "docker missing") {
		t.Fatalf("preflight error = %v", err)
	}
}

func TestBuilderRunsOneBuildAtATimeAndKeepsLogAndResult(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	runner := newFakeRunner("step one\nstep two\npartial")
	b := newTestBuilder(t, s, runner)

	info, e := b.Start(ctx, who, 5)
	mustOK(t, e)
	if info.State != BuildRunning || info.Level != 5 || info.StartedBy != "owner" || info.ID == 0 {
		t.Fatalf("info = %+v", info)
	}
	<-runner.started
	// 돌고 있는 동안: 두 번째 시작은 거절하고, 로그는 줄 단위로 보인다(줄바꿈 전 끝부분 포함).
	_, e = b.Start(ctx, who, 5)
	mustFailWith(t, e, 409, "conflict", "build_running")
	status, err := b.Status(ctx)
	if err != nil || !status.Running || status.Current == nil || status.Current.ID != info.ID {
		t.Fatalf("running status = %+v, %v", status, err)
	}
	waitFor(t, "the log", func() bool { st, _ := b.Status(ctx); return len(st.Log) >= 4 })
	status, _ = b.Status(ctx)
	if got := strings.Join(status.Log, "|"); !strings.HasPrefix(got, "$ go run ./cmd/sandboxer-image build --out /images --level 5 --packages-from "+s.dir) || !strings.HasSuffix(got, "|step one|step two|partial") {
		t.Fatalf("log = %q", got)
	}

	runner.release <- nil
	waitFor(t, "the build to finish", func() bool { st, _ := b.Status(ctx); return !st.Running })
	status, _ = b.Status(ctx)
	if status.Current.State != BuildSucceeded || status.Current.FinishedAt == "" || status.Current.Error != "" {
		t.Fatalf("finished = %+v", status.Current)
	}
	if len(status.History) != 1 || status.History[0].ID != info.ID {
		t.Fatalf("history = %+v", status.History)
	}
	if call := runner.calls[0]; call[0] != "go" || runner.dirs[0] != "/src/checkout" {
		t.Fatalf("command = %v in %s", call, runner.dirs[0])
	}
	// 끝난 빌드의 로그는 파일에서 읽는다(서버를 다시 띄워도 남는다).
	if !strings.Contains(strings.Join(status.Log, "\n"), "step two") || !strings.HasSuffix(status.Log[len(status.Log)-1], "partial") {
		t.Fatalf("finished log = %v", status.Log)
	}
	info2, err := os.Stat(filepath.Join(s.dir, buildsDirName, "1.log"))
	if err != nil || info2.Mode().Perm() != 0o600 {
		t.Fatalf("build log file = %v, %v", info2, err)
	}

	// 끝나면 다시 시작할 수 있다. 시작과 결과가 모두 기록에 남는다.
	_, e = b.Start(ctx, who, 0)
	mustOK(t, e)
	<-runner.started
	runner.release <- nil
	waitFor(t, "second build", func() bool { st, _ := b.Status(ctx); return !st.Running && len(st.History) == 2 })
	page, _ := s.ListAudit(ctx, AuditQuery{Category: "image."})
	if page.Total != 4 {
		t.Fatalf("image audit entries = %d: %+v", page.Total, page.Entries)
	}
	if !strings.Contains(strings.Join(runner.calls[1], " "), "--level 3") {
		t.Fatalf("the default level was not used: %v", runner.calls[1])
	}
}

func TestBuilderRecordsFailureWithItsReason(t *testing.T) {
	logs := captureLogs(t)
	s, who := newHostFixture(t)
	ctx := context.Background()
	runner := newFakeRunner("boom\n")
	b := newTestBuilder(t, s, runner)
	_, e := b.Start(ctx, who, 3)
	mustOK(t, e)
	<-runner.started
	runner.release <- errors.New("exit status 2")
	waitFor(t, "failure", func() bool { st, _ := b.Status(ctx); return !st.Running })
	status, _ := b.Status(ctx)
	if status.Current.State != BuildFailed || !strings.Contains(status.Current.Error, "exit status 2") {
		t.Fatalf("status = %+v", status.Current)
	}
	if !strings.Contains(logs.String(), "image build failed") || !strings.Contains(logs.String(), "exit status 2") {
		t.Fatalf("failure not logged with its reason:\n%s", logs.String())
	}
	page, _ := s.ListAudit(ctx, AuditQuery{Category: "image.build_failed"})
	if page.Total != 1 || page.Entries[0].Outcome != outcomeFailed {
		t.Fatalf("audit = %+v", page)
	}
	// 실패 뒤에도 새 빌드를 시작할 수 있다.
	if _, e := b.Start(ctx, who, 3); e != nil {
		t.Fatal(e)
	}
	<-runner.started
	runner.release <- nil
	waitFor(t, "retry", func() bool { st, _ := b.Status(ctx); return !st.Running })
}

func TestBuilderCloseStopsARunningBuildAndRecordsIt(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	runner := newFakeRunner("")
	b := newTestBuilder(t, s, runner)
	info, e := b.Start(ctx, who, 3)
	mustOK(t, e)
	<-runner.started
	b.Close()
	var state string
	if err := s.db.QueryRow("SELECT state FROM image_builds WHERE id = ?", info.ID).Scan(&state); err != nil || state != BuildInterrupted {
		t.Fatalf("state after close = %q, %v", state, err)
	}
	_, e = b.Start(ctx, who, 3)
	mustFailWith(t, e, 409, "conflict", "shutting_down")
}

func TestBuildsLeftRunningByACrashAreMarkedInterrupted(t *testing.T) {
	s, _ := newHostFixture(t)
	if _, err := s.db.Exec(`INSERT INTO image_builds(started_at, state, started_by, level) VALUES ('2026-12-07T08:00:00.000Z', 'running', 'owner', 3)`); err != nil {
		t.Fatal(err)
	}
	b := newTestBuilder(t, s, newFakeRunner(""))
	status, err := b.Status(context.Background())
	if err != nil || len(status.History) != 1 || status.History[0].State != BuildInterrupted || status.History[0].FinishedAt == "" {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if status.Running {
		t.Fatal("a build from a previous run is reported as running")
	}
}

func TestBuildLevelIsValidated(t *testing.T) {
	s, who := newHostFixture(t)
	b := newTestBuilder(t, s, newFakeRunner(""))
	for _, level := range []int{-1, 23, 100} {
		_, e := b.Start(context.Background(), who, level)
		mustFailWith(t, e, 422, "invalid_value", "out_of_range")
	}
}

func TestTailBufferKeepsTheLastLinesAndBoundsLongOnes(t *testing.T) {
	buf := newTailBuffer(3, nil)
	io.WriteString(buf, "a\nb\r\nc\nd\ne")
	if got := strings.Join(buf.Lines(), "|"); got != "c|d|e" {
		t.Fatalf("lines = %q", got)
	}
	io.WriteString(buf, "f\n")
	buf.Close()
	if got := strings.Join(buf.Lines(), "|"); got != "c|d|ef" {
		t.Fatalf("lines after more writes = %q", got)
	}
	long := newTailBuffer(5, nil)
	io.WriteString(long, strings.Repeat("x", logLineLimit+500)+"\n")
	if lines := long.Lines(); len(lines) != 1 || len([]rune(lines[0])) != logLineLimit+1 {
		t.Fatalf("a long line was not cut: %d runes", len([]rune(lines[0])))
	}
}
