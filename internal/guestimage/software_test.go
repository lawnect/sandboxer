package guestimage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawnect/sandboxer/internal/software"
)

func writeRecipe(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestMergeSoftwareAppendsToRecipeDefaults(t *testing.T) {
	config := writeRecipe(t, map[string]string{
		"packages.txt": "# base\nchromium\npython3\n",
		"pip.txt":      "# 전역 목록\n",
		"npm.txt":      "# none",
	})
	data := t.TempDir()
	if err := software.Export(data, map[software.Kind][]string{
		software.Debian: {"git", "chromium"}, // chromium은 기본에 이미 있다.
		software.Pip:    {"requests==2.32.3"},
	}); err != nil {
		t.Fatal(err)
	}
	added, err := MergeSoftware(config, data)
	if err != nil {
		t.Fatal(err)
	}
	if added[software.Debian] != 1 || added[software.Pip] != 1 || added[software.Npm] != 0 {
		t.Fatalf("added = %v", added)
	}
	debian, _ := os.ReadFile(filepath.Join(config, "packages.txt"))
	if got, err := software.Parse(debian); err != nil || strings.Join(got, ",") != "chromium,python3,git" {
		t.Fatalf("packages.txt entries %v (%v):\n%s", got, err, debian)
	}
	// 기본 목록의 주석과 순서는 그대로여야 한다.
	if !strings.HasPrefix(string(debian), "# base\nchromium\npython3\n") {
		t.Fatalf("defaults were rewritten:\n%s", debian)
	}
	pip, _ := os.ReadFile(filepath.Join(config, "pip.txt"))
	if got, err := software.Parse(pip); err != nil || strings.Join(got, ",") != "requests==2.32.3" {
		t.Fatalf("pip.txt: %v (%v)", got, err)
	}
	npm, _ := os.ReadFile(filepath.Join(config, "npm.txt"))
	if string(npm) != "# none" {
		t.Fatalf("npm.txt changed without additions: %q", npm)
	}
}

func TestMergeSoftwareRefusesTamperedLists(t *testing.T) {
	config := writeRecipe(t, map[string]string{"packages.txt": "chromium\n", "pip.txt": "", "npm.txt": ""})
	data := t.TempDir()
	if err := os.MkdirAll(software.Dir(data), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(software.Dir(data), "packages.txt"), []byte("git\n--allow-unauthenticated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(config, "packages.txt"))
	if _, err := MergeSoftware(config, data); err == nil {
		t.Fatal("tampered list accepted")
	}
	after, _ := os.ReadFile(filepath.Join(config, "packages.txt"))
	if string(before) != string(after) {
		t.Fatal("recipe lists changed even though the console list was refused")
	}
}

func TestMergeSoftwareWithoutExportChangesNothing(t *testing.T) {
	config := writeRecipe(t, map[string]string{"packages.txt": "chromium\n", "pip.txt": "", "npm.txt": ""})
	added, err := MergeSoftware(config, t.TempDir())
	if err != nil || added[software.Debian]+added[software.Pip]+added[software.Npm] != 0 {
		t.Fatalf("%v %v", added, err)
	}
}
