package guestimage

import (
	"context"
	"debug/elf"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func Main(args []string) (err error) {
	defer func() {
		if p := recover(); p != nil {
			if e, ok := p.(failure); ok {
				err = e.error
			} else {
				panic(p)
			}
		}
	}()
	if filepath.Base(args[0]) == "policy-rc.d" {
		os.Exit(101)
	}
	if len(args) < 2 {
		return errors.New("usage: sandboxer-image build | verify | sources")
	}
	flags := flag.NewFlagSet(args[1], flag.ContinueOnError)
	dir := flags.String("out", "image/out", "output directory")
	level := flags.Int("level", 3, "zstd level")
	limit := flags.Int("limit", -1, "number of Debian source versions")
	reuse := flags.String("input-cache", "", "read-only base and archive cache")
	packagesFrom := flags.String("packages-from", "", "console data directory whose software lists are added to the recipe lists")
	if err = flags.Parse(args[2:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || *level < 1 || *level > 22 || *limit < -1 || (*packagesFrom != "" && args[1] != "build") {
		return errors.New("invalid arguments")
	}
	switch args[1] {
	case "container":
		if runtime.GOOS != "linux" {
			return errors.New("requires the build container")
		}
		_, err = os.Stat("/.dockerenv")
		must(err)
		containerStage(*level)
		return nil
	case "install":
		if runtime.GOOS != "linux" || os.Getenv("SANDBOXER_CHROOT") != "1" {
			return errors.New("requires the build chroot")
		}
		install()
		return nil
	case "build", "verify", "sources":
	default:
		return errors.New("unknown command")
	}
	out := value(filepath.Abs(*dir))
	mkdir(out)
	lock := value(os.OpenFile(filepath.Join(out, ".build.lock"), os.O_CREATE|os.O_RDWR, 0600))
	defer lock.Close()
	must(syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	switch args[1] {
	case "build":
		build(out, *reuse, *level, *packagesFrom)
	case "verify":
		Verify(out)
	case "sources":
		sources(out, *limit)
	}
	return nil
}

func snapshot(c Config, a Archive) string {
	return "https://snapshot.debian.org/archive/" + a.Name + "/" + c.Snapshot
}
func build(out, reuse string, level int, packagesFrom string) {
	start := time.Now()
	stage := value(os.MkdirTemp(out, ".build-"))
	defer os.RemoveAll(stage)
	cache := filepath.Join(out, "cache")
	mkdir(filepath.Join(cache, "debs"))
	recipe := value(filepath.Abs("image"))
	configDir := filepath.Join(stage, "config")
	run("cp", "-R", filepath.Join(recipe, "config"), configDir)
	if packagesFrom != "" {
		added := value(MergeSoftware(configDir, value(filepath.Abs(packagesFrom))))
		fmt.Printf("console_software added_debian=%d added_pip=%d added_npm=%d\n", added["packages"], added["pip"], added["npm"])
	}
	var c Config
	jsonRead(filepath.Join(configDir, "release.json"), &c)
	baseURL := "https://github.com/pithings/unkernel/releases/download/" + c.Release + "/"
	download(baseURL+"distros.json", filepath.Join(stage, "distros.json"))
	var index struct{ Distros []Base }
	jsonRead(filepath.Join(stage, "distros.json"), &index)
	count := 0
	for _, b := range index.Distros {
		if b.Name == c.Base.Name {
			count++
			if b != c.Base {
				must(errors.New("pinned base differs from release"))
			}
		}
	}
	if count != 1 {
		must(errors.New("missing or ambiguous base"))
	}
	disk := filepath.Join(cache, c.Base.File)
	cacheDisk := disk
	var mountedCache string
	if reuse != "" {
		mountedCache = value(filepath.Abs(reuse))
		candidate := filepath.Join(mountedCache, c.Base.File)
		if _, err := os.Stat(candidate); err == nil {
			disk = candidate
		}
	}
	if disk == cacheDisk {
		fetch(File{c.Base.File, baseURL + c.Base.File, c.Base.Size, c.Base.SHA}, disk)
	} else {
		must(verifyFile(disk, c.Base.Size, c.Base.SHA))
	}
	fmt.Printf("verified_base=%s sha256=%s bytes=%d\n", c.Base.Image, c.Base.SHA, c.Base.Size)
	var stanzas []string
	for _, a := range c.Archives {
		stanzas = append(stanzas, fmt.Sprintf("Types: deb\nURIs: %s/\nSuites: %s\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\nCheck-Valid-Until: no\n", snapshot(c, a), a.Suite))
	}
	must(os.WriteFile(filepath.Join(stage, "snapshot.sources"), []byte(strings.Join(stanzas, "\n")), 0644))
	for _, name := range []string{"sandboxer-image", "sandboxer-guest"} {
		cmd := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(stage, name), "./cmd/"+name)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=arm64")
		cmd.Stderr = os.Stderr
		must(cmd.Run())
		binary := value(elf.Open(filepath.Join(stage, name)))
		if binary.Machine != elf.EM_AARCH64 || binary.Class != elf.ELFCLASS64 {
			must(fmt.Errorf("unexpected architecture for %s", name))
		}
		for _, segment := range binary.Progs {
			if segment.Type == elf.PT_INTERP || segment.Type == elf.PT_DYNAMIC {
				must(fmt.Errorf("dynamic executable: %s", name))
			}
		}
		must(binary.Close())
		fmt.Printf("verified static linux/arm64 %s sha256=%s\n", name, digest(filepath.Join(stage, name)))
	}
	bindMount := func(src, dst string, ro bool) string {
		if strings.ContainsAny(src, ",\"") || strings.ContainsAny(dst, ",\"") {
			must(fmt.Errorf("mount path contains unsupported character: %s", src))
		}
		spec := fmt.Sprintf("type=bind,src=%s,dst=%s", src, dst)
		if ro {
			spec += ",readonly"
		}
		return spec
	}
	args := []string{
		"run", "--rm", "--platform", "linux/arm64", "--cap-add", "SYS_ADMIN", "--security-opt", "apparmor=unconfined",
		"--cidfile", filepath.Join(stage, "container.id"),
		"--mount", bindMount(stage, "/stage", false),
		"--mount", bindMount(disk, "/base.erofs", true),
		"--mount", bindMount(filepath.Join(cache, "debs"), "/deb-cache", false),
		"--mount", bindMount(filepath.Join(recipe, "guest"), "/guest", true),
	}
	if mountedCache != "" {
		args = append(args, "--mount", bindMount(mountedCache, "/input-cache", true))
	}
	defer func() {
		if b, err := os.ReadFile(filepath.Join(stage, "container.id")); err == nil {
			if cid := strings.TrimSpace(string(b)); cid != "" {
				_ = exec.Command("docker", "rm", "-f", cid).Run()
			}
		}
	}()
	sigCtx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()
	dockerCmd := exec.CommandContext(sigCtx, "docker", append(args, c.Builder, "/stage/sandboxer-image", "container", "--level", strconv.Itoa(level))...)
	dockerCmd.Stdout, dockerCmd.Stderr = os.Stdout, os.Stderr
	must(dockerCmd.Run())
	name := "sandboxer-guest-" + c.Version + ".erofs"
	img := filepath.Join(stage, name)
	must(os.Rename(filepath.Join(stage, "guest.erofs"), img))
	hashes := map[string]string{}
	for _, f := range value(os.ReadDir(configDir)) {
		hashes[f.Name()] = digest(filepath.Join(configDir, f.Name()))
	}
	m := Manifest{c.Version, name, value(os.Stat(img)).Size(), digest(img), map[string]any{"codec": "zstd", "level": level}, c.Base, c.Release, c.Snapshot, hashes, value(packages(string(contents(filepath.Join(stage, "packages.tsv")))))}
	jsonWrite(filepath.Join(stage, "manifest.json"), m)
	jsonWrite(filepath.Join(stage, "chunks.json"), Chunks{name, m.ImageBytes, m.ImageSHA, c.ChunkSize, chunkList(img, c.ChunkSize)})
	must(os.WriteFile(filepath.Join(stage, "SHA256SUMS"), []byte(sums(stage, m)), 0644))
	Verify(stage)
	if err := os.Remove(filepath.Join(out, "SHA256SUMS")); err != nil && !os.IsNotExist(err) {
		must(err)
	}
	for _, file := range []string{name, "chunks.json", "manifest.json", "SHA256SUMS"} {
		must(os.Rename(filepath.Join(stage, file), filepath.Join(out, file)))
	}
	fmt.Printf("image_bytes=%d image_sha256=%s packages=%d build_seconds=%.3f\n", m.ImageBytes, m.ImageSHA, len(m.Packages), time.Since(start).Seconds())
}
