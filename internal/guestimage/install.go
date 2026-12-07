package guestimage

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const root = "/build-root"

func copyFile(src, dst string, mode os.FileMode) {
	run("install", "-m", fmt.Sprintf("%04o", mode), src, dst)
}
func aptUpdate() {
	run("apt-get", "-o", "Acquire::Retries=3", "-o", "Debug::Acquire::gpgv=true", "update", "--error-on=any")
}
func containerStage(level int) {
	os.Setenv("LC_ALL", "C")
	os.Setenv("DEBIAN_FRONTEND", "noninteractive")
	copyFile("/stage/snapshot.sources", "/etc/apt/sources.list.d/debian.sources", 0644)
	aptUpdate()
	run("apt-get", "-o", "Acquire::Retries=3", "install", "-y", "--no-install-recommends", "erofs-utils")
	run("fsck.erofs", "--extract="+root, "/base.erofs")
	copyFile("/stage/snapshot.sources", root+"/etc/apt/sources.list.d/debian.sources", 0644)
	run("mv", root+"/etc/resolv.conf", "/tmp/guest-resolver")
	copyFile("/etc/resolv.conf", root+"/etc/resolv.conf", 0644)
	run("mount", "-t", "proc", "proc", root+"/proc")
	run("mount", "--bind", "/dev", root+"/dev")
	for _, name := range []string{"stage", "deb-cache", "input-cache"} {
		if _, err := os.Stat("/" + name); os.IsNotExist(err) {
			continue
		}
		mkdir(root + "/" + name)
		run("mount", "--bind", "/"+name, root+"/"+name)
	}
	run("chroot", root, "/usr/bin/env", "SANDBOXER_CHROOT=1", "/stage/sandboxer-image", "install")
	for _, name := range []string{"input-cache", "deb-cache", "stage", "dev", "proc"} {
		if _, err := os.Stat(root + "/" + name); err == nil {
			run("umount", root+"/"+name)
			if name != "dev" && name != "proc" {
				must(os.Remove(root + "/" + name))
			}
		}
	}
	run("mv", "-Tf", "/tmp/guest-resolver", root+"/etc/resolv.conf")
	dir := root + "/opt/sandboxer"
	mkdir(dir + "/bin")
	copyFile("/stage/sandboxer-guest", dir+"/bin/sandboxer-guest", 0755)
	mkdir(root + "/etc/sandboxer")
	copyFile("/guest/display.conf", root+"/etc/sandboxer/display.conf", 0644)
	mkdir(root + "/etc/chromium/policies/managed")
	copyFile("/guest/chromium-policy.json", root+"/etc/chromium/policies/managed/network.json", 0644)
	copyFile("/guest/chromium-browser.json", root+"/etc/chromium/policies/managed/browser.json", 0644)
	mkdir(dir + "/share")
	for _, f := range value(filepath.Glob("/guest/pages/*")) {
		copyFile(f, dir+"/share/"+filepath.Base(f), 0644)
	}
	run("mkfs.erofs", "--quiet", fmt.Sprintf("-zzstd,level=%d", level), "-C65536", "-T0", "-L", "kwroot", "/stage/guest.erofs", root)
	run("dump.erofs", "-s", "/stage/guest.erofs")
	run("fsck.erofs", "/stage/guest.erofs")
}
func specs(name string) []string {
	var result []string
	for _, s := range strings.Split(string(contents("/stage/config/"+name+".txt")), "\n") {
		s = strings.TrimSpace(s)
		if s != "" && !strings.HasPrefix(s, "#") {
			result = append(result, s)
		}
	}
	return result
}
func installPackages(action ...string) {
	args := append([]string{"--print-uris", "-qq", "-y", "-o", "Acquire::ForceHash=SHA256", "--no-install-recommends"}, action...)
	rows := strings.Split(strings.TrimSpace(output("apt-get", args...)), "\n")
	mkdir("/var/cache/apt/archives/partial")
	for _, row := range rows {
		if row == "" {
			continue
		}
		f := strings.Fields(row)
		if len(f) != 4 || filepath.Base(f[1]) != f[1] || !strings.HasSuffix(f[1], ".deb") || !strings.HasPrefix(f[3], "SHA256:") {
			must(fmt.Errorf("invalid apt record: %s", row))
		}
		url := strings.Trim(f[0], "'")
		if !strings.HasPrefix(url, "https://snapshot.debian.org/archive/") {
			must(errors.New("unexpected apt archive"))
		}
		sha := strings.TrimPrefix(f[3], "SHA256:")
		if len(value(hex.DecodeString(sha))) != 32 {
			must(errors.New("invalid archive hash"))
		}
		size := value(strconv.ParseInt(f[2], 10, 64))
		file := "/deb-cache/" + sha
		if candidate := "/input-cache/debs/" + sha; exists(candidate) {
			file = candidate
		}
		fetch(File{f[1], url, size, sha}, file)
		copyFile(file, "/var/cache/apt/archives/"+f[1], 0644)
	}
	fmt.Printf("verified_deb_archives=%d action=%s\n", len(rows), action[0])
	run("apt-get", append([]string{"-y", "--no-download", "--no-install-recommends"}, action...)...)
}
func exists(path string) bool {
	_, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		must(err)
	}
	return err == nil
}
func install() {
	if string(contents("/etc/apt/sources.list.d/debian.sources")) != string(contents("/stage/snapshot.sources")) {
		must(errors.New("snapshot configuration mismatch"))
	}
	const policy = "/usr/sbin/policy-rc.d"
	if exists(policy) {
		must(os.Rename(policy, policy+".bak"))
		defer func() { must(os.Rename(policy+".bak", policy)) }()
	}
	must(os.Symlink("/stage/sandboxer-image", policy))
	defer func() { must(os.Remove(policy)) }()
	aptUpdate()
	// APT가 인증한 InRelease에서 압축 소스 색인의 크기와 고정 해시를 확인한다.
	var cfg Config
	jsonRead("/stage/config/release.json", &cfg)
	for _, a := range cfg.Archives {
		matched := false
		for _, path := range value(filepath.Glob("/var/lib/apt/lists/*_dists_" + a.Suite + "_InRelease")) {
			for _, line := range strings.Split(string(contents(path)), "\n") {
				v := strings.Fields(line)
				if len(v) == 3 && v[0] == a.SourceIndexSha256 && v[1] == strconv.FormatInt(a.SourceIndexBytes, 10) && v[2] == "main/source/Sources.xz" {
					matched = true
				}
			}
		}
		if !matched {
			must(fmt.Errorf("source index absent from authenticated release: %s", a.Suite))
		}
		fmt.Println("authenticated source index", a.Suite, a.SourceIndexSha256)
	}
	installPackages("dist-upgrade")
	installPackages(append([]string{"install"}, specs("packages")...)...)
	if pkgs := specs("pip"); len(pkgs) > 0 {
		run("python3", "-m", "venv", "/opt/guest-python")
		run("/opt/guest-python/bin/pip", append([]string{"install", "--"}, pkgs...)...)
		for _, f := range value(filepath.Glob("/opt/guest-python/bin/*")) {
			info := value(os.Stat(f))
			if info.Mode().IsRegular() && info.Mode()&0111 != 0 {
				dst := "/usr/local/bin/" + filepath.Base(f)
				if !exists(dst) {
					must(os.Symlink(f, dst))
				}
			}
		}
	}
	if pkgs := specs("npm"); len(pkgs) > 0 {
		run("npm", append([]string{"install", "-g", "--"}, pkgs...)...)
	}
	run("apt-get", "clean")
	for _, f := range value(os.ReadDir("/var/lib/apt/lists")) {
		must(os.RemoveAll("/var/lib/apt/lists/" + f.Name()))
	}
	for _, f := range value(os.ReadDir("/etc/sudoers.d")) {
		must(os.RemoveAll("/etc/sudoers.d/" + f.Name()))
	}
	must(os.WriteFile("/etc/sudoers", []byte("Defaults env_reset\nroot ALL=(ALL:ALL) ALL\n"), 0440))
	must(os.Chmod("/etc/sudoers", 0440))
	run("visudo", "-cf", "/etc/sudoers")
	run("usermod", "-G", "", "user")
	run("passwd", "-l", "root")
	for _, u := range []string{"agent", "browser"} {
		run("useradd", "--create-home", "--user-group", "--shell", "/bin/sh", u)
		must(os.Chmod("/home/"+u, 0700))
	}
	must(os.Chmod("/home/user", 0700))
	for _, p := range []string{"/var/lib/dbus/machine-id", "/etc/machine-id"} {
		if exists(p) {
			must(os.Remove(p))
		}
	}
	data := output("dpkg-query", "-W", "-f=${db:Status-Status}\\t${Package}\\t${Architecture}\\t${Version}\\t${source:Package}\\t${source:Version}\\n")
	must(os.WriteFile("/stage/packages.tsv", []byte(data), 0644))
}
