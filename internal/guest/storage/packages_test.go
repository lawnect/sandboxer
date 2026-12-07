package storage

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallDoesNothingForEmptyLists(t *testing.T) {
	r := newRig(t)
	report, err := r.g.Install(context.Background(), PackageLists{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 0 || len(report.Installed) != 0 {
		t.Fatalf("calls = %v report = %+v", r.calls, report)
	}
	if _, err := os.Stat(filepath.Join(r.root, packageMarker)); err == nil {
		t.Fatal("no marker without a list")
	}
}

func TestInstallRejectsUnsafeNamesBeforeRunningAnything(t *testing.T) {
	r := newRig(t)
	for _, lists := range []PackageLists{
		{Debian: []string{"--allow-unauthenticated"}},
		{Debian: []string{"curl;rm"}},
		{Pip: []string{"https://example.com/x.tar.gz"}},
		{Pip: []string{"git+https://example.com/x"}},
		{Npm: []string{"file:../x"}},
		{Debian: []string{"curl", "curl"}},
	} {
		_, err := r.g.Install(context.Background(), lists, nil)
		mustErrorCode(t, err, CodeInternal)
	}
	if len(r.calls) != 0 {
		t.Fatalf("calls = %v", r.calls)
	}
}

func TestInstallSkipsWhatIsAlreadyInstalled(t *testing.T) {
	r := newRig(t)
	r.answer("dpkg-query -W -f ${db:Status-Abbrev} curl", RunResult{Output: "ii "})
	r.answer("python3 -m pip list", RunResult{Output: `[{"name":"Requests","version":"2.32.0"}]`})
	r.answer("npm ls", RunResult{Output: `{"dependencies":{"left-pad":{"version":"1.3.0"}}}`})
	report, err := r.g.Install(context.Background(), PackageLists{
		Debian: []string{"curl"}, Pip: []string{"requests"}, Npm: []string{"left-pad"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range r.calls {
		if strings.Contains(c.String(), "install") {
			t.Fatalf("nothing should be installed: %v", c)
		}
	}
	if len(report.Installed["debian"]) != 0 || len(report.Skipped["debian"]) != 1 || len(report.Skipped["pip"]) != 1 || len(report.Skipped["npm"]) != 1 {
		t.Fatalf("report = %+v", report)
	}
}

func TestInstallInstallsOnlyMissingPackagesInOneCallPerKind(t *testing.T) {
	r := newRig(t)
	r.answer("dpkg-query -W -f ${db:Status-Abbrev} curl", RunResult{Output: "ii "})
	r.answer("dpkg-query", RunResult{ExitCode: 1, Output: "no packages found"})
	r.answer("python3 -m pip list", RunResult{Output: `[{"name":"six","version":"1.16.0"}]`})
	r.answer("npm ls", RunResult{Output: `{}`})
	var lines []string
	report, err := r.g.Install(context.Background(), PackageLists{
		Debian: []string{"curl", "figlet", "cowsay"}, Pip: []string{"six", "pyfiglet==1.0.2"}, Npm: []string{"left-pad@1.3.0"},
	}, func(s string) { lines = append(lines, s) })
	if err != nil {
		t.Fatal(err)
	}
	if !r.ran("env DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends figlet cowsay") {
		t.Fatalf("apt call: %v", r.calls)
	}
	if !r.ran("python3 -m pip install --break-system-packages --disable-pip-version-check --no-input -q pyfiglet==1.0.2") {
		t.Fatalf("pip call: %v", r.calls)
	}
	if !r.ran("npm install -g --no-fund --no-audit --loglevel=error left-pad@1.3.0") {
		t.Fatalf("npm call: %v", r.calls)
	}
	if len(lines) != 4 {
		t.Fatalf("progress lines = %v", lines)
	}
	if got := report.Skipped["debian"]; len(got) != 1 || got[0] != "curl" {
		t.Fatalf("skipped = %v", report.Skipped)
	}
	var marker struct{ Lists PackageLists }
	data, err := os.ReadFile(filepath.Join(r.root, packageMarker))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &marker); err != nil || len(marker.Lists.Debian) != 3 {
		t.Fatalf("marker = %s %v", data, err)
	}
}

func TestInstallReinstallsAPipPackageWhoseVersionDiffers(t *testing.T) {
	r := newRig(t)
	r.answer("python3 -m pip list", RunResult{Output: `[{"name":"pyfiglet","version":"0.8"}]`})
	if _, err := r.g.Install(context.Background(), PackageLists{Pip: []string{"pyfiglet==1.0.2"}}, nil); err != nil {
		t.Fatal(err)
	}
	if !r.ran("python3 -m pip install") {
		t.Fatalf("calls = %v", r.calls)
	}
}

func TestInstallStopsWhenTheNetworkIsNotReady(t *testing.T) {
	r := newRig(t)
	r.answer("/usr/lib/kw/net wait", RunResult{ExitCode: 1, Output: "kw-net: no DHCP lease on eth0"})
	_, err := r.g.Install(context.Background(), PackageLists{Debian: []string{"figlet"}}, nil)
	mustErrorCode(t, err, CodeInternal)
	if !strings.Contains(err.Error(), "no DHCP lease") {
		t.Fatalf("the real reason must be kept: %v", err)
	}
	if r.ran("apt-get") {
		t.Fatal("no install without a network")
	}
}

func TestInstallReportsTheRealFailure(t *testing.T) {
	r := newRig(t)
	r.answer("dpkg-query", RunResult{ExitCode: 1})
	r.answer("env DEBIAN_FRONTEND=noninteractive apt-get install", RunResult{ExitCode: 100, Output: "E: Unable to locate package figlet"})
	_, err := r.g.Install(context.Background(), PackageLists{Debian: []string{"figlet"}}, nil)
	mustErrorCode(t, err, CodeInternal)
	if !strings.Contains(err.Error(), "Unable to locate package figlet") {
		t.Fatalf("error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.root, packageMarker)); err == nil {
		t.Fatal("a failed install must not leave a success marker")
	}
}

func TestPipKeyNormalisesNames(t *testing.T) {
	for _, pair := range [][2]string{{"Foo_Bar", "foo-bar"}, {"foo.bar", "foo-bar"}, {"FOO--bar", "foo-bar"}} {
		if got := pipKey(pair[0]); got != pair[1] {
			t.Fatalf("pipKey(%q) = %q", pair[0], got)
		}
	}
}
