package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/lawnect/sandboxer/internal/guestagent"
)

// 파일 하위 명령은 browser 계정의 ~/Downloads를 페이지와 주고받는 통로다.
// 이 폴더는 게스트 Chromium의 기본 내려받기 폴더이기도 하다.
const downloadFolder = "Downloads"

// 올리는 파일 뒤에 남겨 둘 여유 공간. 게스트 메모리가 바닥나 브라우저가 죽는 일을 막는다.
const reserveBytes = 64 << 20

// 올릴 수 있는 한 파일의 상한. 크기 인자가 터무니없는 값이면 거절한다.
const maxUploadBytes = 1 << 40

// 목록의 한 줄. modified는 유닉스 초다.
type fileEntry struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
	Partial  bool   `json:"partial,omitempty"`
}

// 시험에서 바꿀 수 있는 지점: 여유 공간 조회와 내려받기 폴더 위치.
var (
	freeBytes    = freeSpace
	downloadsDir = browserDownloads
)

func browserDownloads() (string, error) {
	u, err := user.Lookup("browser")
	if err != nil {
		return "", err
	}
	return filepath.Join(u.HomeDir, downloadFolder), nil
}

func freeSpace(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// openDownloadsRoot는 dir 자체가 심볼릭 링크가 아닌 실제 디렉터리인지 확인한 뒤 Root로 연다.
// create가 참이면 없을 때 새로 만든다.
func openDownloadsRoot(dir string, create bool) (*os.Root, error) {
	parent := filepath.Dir(dir)
	base := filepath.Base(dir)
	if create {
		if err := os.MkdirAll(parent, 0700); err != nil {
			return nil, err
		}
	}
	parentRoot, err := os.OpenRoot(parent)
	if err != nil {
		return nil, err
	}
	defer parentRoot.Close()
	info, err := parentRoot.Lstat(base)
	if errors.Is(err, fs.ErrNotExist) && create {
		if mkErr := parentRoot.Mkdir(base, 0700); mkErr != nil && !errors.Is(mkErr, fs.ErrExist) {
			return nil, mkErr
		}
		info, err = parentRoot.Lstat(base)
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("downloads path is not a directory")
	}
	return parentRoot.OpenRoot(base)
}

// 내려받다 만 Chromium 임시 파일인지 본다. 목록에는 올리되 받을 수 없게 표시한다.
func isPartial(name string) bool {
	return strings.HasSuffix(name, ".crdownload")
}

// Chromium과 이 도구가 쓰는 숨은 임시 파일은 목록에서 뺀다.
func isTemporary(name string) bool {
	return strings.HasPrefix(name, uploadPrefix) || strings.HasPrefix(name, ".com.google.Chrome.") || strings.HasPrefix(name, ".org.chromium.Chromium.")
}

func listFiles(dir string) ([]fileEntry, error) {
	root, err := openDownloadsRoot(dir, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	d, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	items, err := d.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	files := []fileEntry{}
	for _, item := range items {
		name := item.Name()
		if isTemporary(name) || validateName(name) != nil || !item.Type().IsRegular() {
			continue
		}
		info, err := item.Info()
		if err != nil {
			// 목록을 읽는 사이에 지워진 파일은 건너뛴다.
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		files = append(files, fileEntry{name, info.Size(), info.ModTime().Unix(), isPartial(name)})
	}
	sort.SliceStable(files, func(i, j int) bool {
		if files[i].Modified != files[j].Modified {
			return files[i].Modified > files[j].Modified
		}
		return files[i].Name < files[j].Name
	})
	return files, nil
}

// 표준 입력으로 받은 바이트를 임시 파일에 모두 쓴 뒤 이름을 붙여 공개한다.
// 크기가 맞지 않거나 도중에 끊기면 임시 파일을 지워 반쪽 파일이 남지 않게 한다.
// 같은 이름이 있으면 덮어쓰지 않고 번호를 붙인 이름으로 저장하며, 최종 이름을 돌려준다.
func putFile(dir, name string, size int64, src io.Reader) (final string, err error) {
	if err = validateName(name); err != nil {
		return "", err
	}
	if size < 0 {
		return "", errors.New("invalid file size")
	}
	if size > maxUploadBytes {
		return "", codedError(guestagent.CodeTooLarge, "file is larger than the upload limit of %d bytes", int64(maxUploadBytes))
	}
	root, err := openDownloadsRoot(dir, true)
	if err != nil {
		return "", err
	}
	defer root.Close()
	free, err := freeBytes(dir)
	if err != nil {
		return "", err
	}
	if size > free-reserveBytes {
		return "", codedError(guestagent.CodeTooLarge, "not enough free space: need %d bytes, %d available", size, free)
	}
	var token [8]byte
	if _, err = rand.Read(token[:]); err != nil {
		return "", err
	}
	temp := uploadPrefix + hex.EncodeToString(token[:])
	out, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return "", err
	}
	defer func() {
		out.Close()
		// 공개에 성공하면 임시 이름은 이미 없다. 실패하면 남은 임시 파일을 치운다.
		root.Remove(temp)
	}()
	got, err := io.Copy(out, io.LimitReader(src, size+1))
	if err != nil {
		return "", err
	}
	if got != size {
		return "", fmt.Errorf("received %d bytes, expected %d", got, size)
	}
	if err = out.Close(); err != nil {
		return "", err
	}
	for n := 0; n < 10000; n++ {
		final = numberedName(name, n)
		if len(final) > maxNameBytes {
			return "", codedError(guestagent.CodeInvalidPath, "file name too long")
		}
		// 하드 링크는 이미 있는 이름이면 실패하므로 덮어쓰기 없이 이름을 선점한다.
		err = root.Link(temp, final)
		if err == nil {
			return final, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", errors.New("too many files with the same name")
}

// 일반 파일 하나를 w로 내보낸다. 심볼릭 링크와 특수 파일은 열지 않는다.
func getFile(dir, name string, w io.Writer) error {
	if err := validateName(name); err != nil {
		return err
	}
	if isPartial(name) {
		return errors.New("download in progress")
	}
	root, err := openDownloadsRoot(dir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return codedError(guestagent.CodeNotFound, "no file named %q in Downloads", name)
	}
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return codedError(guestagent.CodeNotFound, "no file named %q in Downloads", name)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	_, err = io.Copy(w, f)
	return err
}

// files list | put <이름> <크기> | get <이름>
func filesCommand(args []string, in io.Reader, out io.Writer) error {
	dir, err := downloadsDir()
	if err != nil {
		return err
	}
	switch {
	case len(args) == 1 && args[0] == "list":
		files, err := listFiles(dir)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(files)
	case len(args) == 3 && args[0] == "put":
		size, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return errors.New("invalid file size")
		}
		final, err := putFile(dir, args[1], size, in)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, final)
		return err
	case len(args) == 2 && args[0] == "get":
		return getFile(dir, args[1], out)
	}
	return errors.New("usage: sandboxer-guest files list | put <name> <size> | get <name>")
}
