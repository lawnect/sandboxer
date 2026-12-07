package guestimage

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

type sourceKey struct {
	Name    string `json:"source"`
	Version string `json:"version"`
}
type sourceRecord struct {
	sourceKey
	Files []File `json:"files"`
}

func parseIndex(r io.Reader, base string, required map[sourceKey]bool, records map[sourceKey][]File) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 65536), 4<<20)
	fields := map[string]string{}
	var last string
	finish := func() error {
		k := sourceKey{fields["Package"], fields["Version"]}
		if !required[k] {
			return nil
		}
		dir := fields["Directory"]
		if !strings.HasPrefix(dir, "pool/") || !filepath.IsLocal(dir) {
			return errors.New("invalid source directory")
		}
		var files []File
		control := false
		for _, row := range strings.Split(strings.TrimSpace(fields["Checksums-Sha256"]), "\n") {
			f := strings.Fields(row)
			if len(f) != 3 {
				return errors.New("invalid source checksum")
			}
			sha, err := hex.DecodeString(f[0])
			if err != nil || len(sha) != 32 || filepath.Base(f[2]) != f[2] || !filepath.IsLocal(f[2]) {
				return errors.New("invalid source entry")
			}
			size, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil || size < 0 {
				return errors.New("invalid source size")
			}
			files = append(files, File{f[2], base + "/" + dir + "/" + url.PathEscape(f[2]), size, f[0]})
			control = control || strings.HasSuffix(f[2], ".dsc")
		}
		if !control {
			return fmt.Errorf("missing .dsc: %v", k)
		}
		if prev, ok := records[k]; ok {
			if len(prev) != len(files) {
				return fmt.Errorf("conflicting source: %v", k)
			}
			for i := range files {
				old := prev[i]
				old.URL = files[i].URL
				if !reflect.DeepEqual(old, files[i]) {
					return fmt.Errorf("conflicting source: %v", k)
				}
			}
		}
		records[k] = files
		return nil
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := finish(); err != nil {
				return err
			}
			clear(fields)
			last = ""
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if last == "Checksums-Sha256" {
				fields[last] += "\n" + line
			}
			continue
		}
		key, v, ok := strings.Cut(line, ":")
		if !ok {
			return errors.New("invalid source index")
		}
		last = key
		switch key {
		case "Package", "Version", "Directory", "Checksums-Sha256":
			fields[key] = strings.TrimSpace(v)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return finish()
}
func resolveSources(c Config, required map[sourceKey]bool, cache string) map[sourceKey][]File {
	records := map[sourceKey][]File{}
	for _, a := range c.Archives {
		base := snapshot(c, a)
		index := filepath.Join(cache, a.SourceIndexSha256+".xz")
		fetch(File{"Sources.xz", base + "/dists/" + a.Suite + "/main/source/Sources.xz", a.SourceIndexBytes, a.SourceIndexSha256}, index)
		cmd := command("xz", "-dc", index)
		pipe := value(cmd.StdoutPipe())
		must(cmd.Start())
		err := parseIndex(pipe, base, required, records)
		pipe.Close()
		wait := cmd.Wait()
		must(err)
		must(wait)
	}
	for k := range required {
		if _, ok := records[k]; !ok {
			must(fmt.Errorf("source version missing: %v", k))
		}
	}
	return records
}
func sources(out string, limit int) {
	Verify(out)
	var m Manifest
	jsonRead(filepath.Join(out, "manifest.json"), &m)
	var c Config
	var upstream []File
	for _, name := range []string{"release.json", "upstream.json"} {
		if digest("image/config/"+name) != m.ConfigHashes[name] {
			must(fmt.Errorf("configuration mismatch: %s", name))
		}
	}
	jsonRead("image/config/release.json", &c)
	jsonRead("image/config/upstream.json", &upstream)
	if m.Release != c.Release || m.Snapshot != c.Snapshot || len(m.Packages) == 0 {
		must(errors.New("manifest release mismatch or empty package list"))
	}
	required := map[sourceKey]bool{}
	for _, p := range m.Packages {
		for _, s := range []string{p.Source, p.SourceVersion} {
			if !filepath.IsLocal(s) || filepath.Base(s) != s {
				must(errors.New("invalid source identity"))
			}
		}
		required[sourceKey{p.Source, p.SourceVersion}] = true
	}
	records := resolveSources(c, required, filepath.Join(out, "cache/sources"))
	var list []sourceRecord
	var total int64
	for k, fs := range records {
		list = append(list, sourceRecord{k, fs})
		for _, f := range fs {
			total += f.Bytes
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Name == list[j].Name {
			return list[i].Version < list[j].Version
		}
		return list[i].Name < list[j].Name
	})
	dir := filepath.Join(out, "sources")
	mkdir(dir)
	var verified []sourceKey
	for i, p := range list {
		if limit >= 0 && i >= limit {
			break
		}
		for _, f := range p.Files {
			fetch(f, filepath.Join(dir, "debian", p.Name, strings.ReplaceAll(p.Version, ":", "%3A"), f.Name))
		}
		verified = append(verified, p.sourceKey)
		fmt.Println("verified source", p.Name, p.Version)
	}
	for _, f := range upstream {
		if f.Name == "" || filepath.Base(f.Name) != f.Name || !filepath.IsLocal(f.Name) {
			must(fmt.Errorf("invalid upstream file name: %q", f.Name))
		}
		total += f.Bytes
		fetch(f, filepath.Join(dir, "upstream", f.Name))
		fmt.Println("verified upstream", f.Name, f.Bytes)
	}
	jsonWrite(filepath.Join(dir, "index.tmp"), map[string]any{"imageSha256": m.ImageSHA, "snapshot": c.Snapshot, "totalSourceBytes": total, "packages": list, "upstream": upstream, "verifiedSourceVersions": verified})
	must(os.Rename(filepath.Join(dir, "index.tmp"), filepath.Join(dir, "index.json")))
	fmt.Printf("debian_source_versions=%d selected_versions=%d total_source_bytes=%d\nPASS source verification\n", len(list), len(verified), total)
}
