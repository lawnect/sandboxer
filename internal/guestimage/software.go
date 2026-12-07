package guestimage

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/lawnect/sandboxer/internal/software"
)

// MergeSoftware는 관리 콘솔이 데이터 폴더에 내보낸 추가 목록을 빌드 단계의 레시피 설정(configDir)에 합친다.
// 레시피의 기본 목록이 먼저 오고 추가 목록이 뒤에 붙으므로 기본으로 깔리는 것은 빠지지 않는다.
// 합친 파일이 매니페스트의 구성 해시에 들어가 어떤 목록으로 빌드했는지 남는다.
func MergeSoftware(configDir, dataDir string) (added map[software.Kind]int, err error) {
	extras, err := software.Read(dataDir)
	if err != nil {
		return nil, fmt.Errorf("read the console's software lists: %w", err)
	}
	added = map[software.Kind]int{}
	for _, kind := range software.Kinds {
		path := filepath.Join(configDir, string(kind)+".txt")
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		defaults, err := software.Parse(data)
		if err != nil {
			return nil, fmt.Errorf("%s.txt: %w", kind, err)
		}
		merged := software.Merge(defaults, extras[kind])
		added[kind] = len(merged) - len(defaults)
		if added[kind] == 0 {
			continue
		}
		out := append(data, '\n')
		for _, name := range merged[len(defaults):] {
			out = append(out, name+"\n"...)
		}
		if err := os.WriteFile(path, out, 0o644); err != nil {
			return nil, err
		}
	}
	return added, nil
}
