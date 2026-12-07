package admin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawnect/sandboxer/internal/software"
)

func TestSoftwareListsAreValidatedSavedExportedAndAudited(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	empty, err := s.Software(ctx)
	if err != nil || len(empty.Debian)+len(empty.Pip)+len(empty.Npm) != 0 || empty.Debian == nil {
		t.Fatalf("empty lists = %+v, %v", empty, err)
	}
	saved, e := s.UpdateSoftware(ctx, who, SoftwareLists{
		Debian: []string{" ripgrep ", "jq"},
		Pip:    []string{"requests==2.32.3", "numpy"},
		Npm:    []string{"@scope/pkg@1.2.3", "left-pad"},
	})
	mustOK(t, e)
	if strings.Join(saved.Debian, ",") != "ripgrep,jq" {
		t.Fatalf("debian = %v (surrounding spaces must be trimmed)", saved.Debian)
	}
	if saved.UpdatedAt == "" {
		t.Error("UpdatedAt is empty")
	}
	// 이미지 도구가 읽는 파일로 내보내고, 같은 규칙으로 다시 읽힌다.
	exported, err := software.Read(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(exported[software.Pip], ",") != "requests==2.32.3,numpy" || len(exported[software.Npm]) != 2 {
		t.Fatalf("exported = %v", exported)
	}
	info, err := os.Stat(filepath.Join(software.Dir(s.dir), "packages.txt"))
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("packages.txt = %v, %v", info, err)
	}

	// 바뀐 항목만 기록한다. 같은 값을 다시 저장하면 기록이 없다.
	page, _ := s.ListAudit(ctx, AuditQuery{Category: "software."})
	if page.Total != 1 {
		t.Fatalf("software audit entries = %d", page.Total)
	}
	again, e := s.UpdateSoftware(ctx, who, saved)
	mustOK(t, e)
	if page, _ = s.ListAudit(ctx, AuditQuery{Category: "software."}); page.Total != 1 {
		t.Fatalf("a no-op save was recorded (%d)", page.Total)
	}
	if strings.Join(again.Debian, ",") != "ripgrep,jq" {
		t.Fatalf("no-op save changed the lists: %+v", again)
	}
	next, e := s.UpdateSoftware(ctx, who, SoftwareLists{Debian: []string{"jq", "tmux"}})
	mustOK(t, e)
	if len(next.Pip) != 0 || len(next.Npm) != 0 {
		t.Fatalf("lists left out of the request must be emptied: %+v", next)
	}
	page, _ = s.ListAudit(ctx, AuditQuery{Category: "software."})
	detail := page.Entries[0].Detail["debian"].(map[string]any)
	if toList(detail["added"]) != "tmux" || toList(detail["removed"]) != "ripgrep" {
		t.Fatalf("audit detail = %v", page.Entries[0].Detail)
	}
	if exported, _ = software.Read(s.dir); len(exported[software.Pip]) != 0 {
		t.Fatalf("export did not follow the save: %v", exported)
	}
}

func toList(v any) string {
	items, _ := v.([]any)
	var out []string
	for _, item := range items {
		out = append(out, item.(string))
	}
	return strings.Join(out, ",")
}

func TestSoftwareValidationRefusesUnsafeNamesAndKeepsTheOldLists(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	_, e := s.UpdateSoftware(ctx, who, SoftwareLists{Debian: []string{"jq"}})
	mustOK(t, e)
	for _, c := range []struct {
		name  string
		lists SoftwareLists
		field string
	}{
		{"debian option", SoftwareLists{Debian: []string{"-oAPT::Foo=1"}}, "debian[0]"},
		{"debian duplicate", SoftwareLists{Debian: []string{"jq", "jq"}}, "debian[1]"},
		{"debian upper", SoftwareLists{Debian: []string{"jq", "Bad_Name"}}, "debian[1]"},
		{"debian trailing dash", SoftwareLists{Debian: []string{"pkg-"}}, "debian[0]"},
		{"pip url", SoftwareLists{Pip: []string{"git+https://example.com/x.git"}}, "pip[0]"},
		{"pip path", SoftwareLists{Pip: []string{"./local"}}, "pip[0]"},
		{"pip requirement file", SoftwareLists{Pip: []string{"-r other.txt"}}, "pip[0]"},
		{"npm url", SoftwareLists{Npm: []string{"https://example.com/x.tgz"}}, "npm[0]"},
		{"npm github shorthand", SoftwareLists{Npm: []string{"user/repo"}}, "npm[0]"},
		{"too many", SoftwareLists{Debian: manyNames(software.MaxEntries + 1)}, "debian"},
		{"too long", SoftwareLists{Debian: []string{strings.Repeat("a", software.MaxLength+1)}}, "debian[0]"},
	} {
		_, e := s.UpdateSoftware(ctx, who, c.lists)
		if e == nil || e.Status != 422 || e.Field != c.field {
			t.Errorf("%s: error = %v, want 422 on %s", c.name, e, c.field)
		}
	}
	lists, _ := s.Software(ctx)
	if strings.Join(lists.Debian, ",") != "jq" {
		t.Fatalf("a refused save changed the stored lists: %+v", lists)
	}
	if page, _ := s.ListAudit(ctx, AuditQuery{Category: "software."}); page.Total != 1 {
		t.Fatalf("refused saves were recorded as changes (%d)", page.Total)
	}
}

func manyNames(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "pkg" + strings.Repeat("a", i%20) + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('a'+(i/676)%26))
	}
	return out
}

func TestSyncSoftwareFilesRewritesExportsFromTheDatabase(t *testing.T) {
	s, who := newHostFixture(t)
	ctx := context.Background()
	_, e := s.UpdateSoftware(ctx, who, SoftwareLists{Npm: []string{"left-pad"}})
	mustOK(t, e)
	if err := os.RemoveAll(software.Dir(s.dir)); err != nil {
		t.Fatal(err)
	}
	if err := s.SyncSoftwareFiles(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := software.Read(s.dir)
	if err != nil || strings.Join(got[software.Npm], ",") != "left-pad" {
		t.Fatalf("after sync = %v, %v", got, err)
	}
}
