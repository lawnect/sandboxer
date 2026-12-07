package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/lawnect/sandboxer/internal/software"
)

const settingSoftware = "software"

// SoftwareLists는 다음 이미지 빌드에 더해질 목록이다(레시피 기본 목록에 더하는 것).
type SoftwareLists struct {
	Debian    []string `json:"debian"`
	Pip       []string `json:"pip"`
	Npm       []string `json:"npm"`
	UpdatedAt string   `json:"updatedAt,omitempty"`
}

func (l SoftwareLists) byKind() map[software.Kind][]string {
	return map[software.Kind][]string{software.Debian: l.Debian, software.Pip: l.Pip, software.Npm: l.Npm}
}

func emptyIfNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (s *Store) readSoftware(ctx context.Context, q execer) (SoftwareLists, error) {
	lists := SoftwareLists{Debian: []string{}, Pip: []string{}, Npm: []string{}}
	value, found, err := s.getSetting(ctx, q, settingSoftware)
	if err != nil || !found {
		return lists, err
	}
	if err := json.Unmarshal([]byte(value), &lists); err != nil {
		return lists, fmt.Errorf("stored software lists are unreadable: %w", err)
	}
	lists.Debian, lists.Pip, lists.Npm = emptyIfNil(lists.Debian), emptyIfNil(lists.Pip), emptyIfNil(lists.Npm)
	var updated string
	if err := q.QueryRowContext(ctx, "SELECT updated_at FROM settings WHERE key = ?", settingSoftware).Scan(&updated); err == nil {
		lists.UpdatedAt = updated
	}
	return lists, nil
}

// Software는 저장된 목록을 돌려준다.
func (s *Store) Software(ctx context.Context) (SoftwareLists, error) {
	return s.readSoftware(ctx, s.db)
}

func softwareError(field string, err error) *Error {
	var listErr *software.ListError
	if !errors.As(err, &listErr) {
		return internal(err)
	}
	if listErr.Index < 0 {
		return invalid(field, string(listErr.Reason), fmt.Sprintf("the %s list has too many entries (at most %d)", field, software.MaxEntries))
	}
	message := fmt.Sprintf("%q is not a valid %s package name", listErr.Name, field)
	switch listErr.Reason {
	case software.ReasonDuplicate:
		message = fmt.Sprintf("%q is listed twice", listErr.Name)
	case software.ReasonTooLong:
		message = fmt.Sprintf("the %s package name is longer than %d characters", field, software.MaxLength)
	case software.ReasonEmpty:
		message = fmt.Sprintf("the %s list has an empty entry", field)
	}
	return invalid(fmt.Sprintf("%s[%d]", field, listErr.Index), string(listErr.Reason), message)
}

// UpdateSoftware는 세 목록을 검증해 저장하고 이미지 도구가 읽는 파일로 내보낸다.
func (s *Store) UpdateSoftware(ctx context.Context, who Actor, in SoftwareLists) (SoftwareLists, *Error) {
	debian, err := software.Validate(software.Debian, in.Debian)
	if err != nil {
		return SoftwareLists{}, softwareError("debian", err)
	}
	pip, err := software.Validate(software.Pip, in.Pip)
	if err != nil {
		return SoftwareLists{}, softwareError("pip", err)
	}
	npm, err := software.Validate(software.Npm, in.Npm)
	if err != nil {
		return SoftwareLists{}, softwareError("npm", err)
	}
	next := SoftwareLists{Debian: emptyIfNil(debian), Pip: emptyIfNil(pip), Npm: emptyIfNil(npm)}
	s.softwareMu.Lock()
	defer s.softwareMu.Unlock()
	var saved SoftwareLists
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		before, err := s.readSoftware(ctx, tx)
		if err != nil {
			return err
		}
		detail := map[string]any{}
		for name, pair := range map[string][2][]string{"debian": {before.Debian, next.Debian}, "pip": {before.Pip, next.Pip}, "npm": {before.Npm, next.Npm}} {
			added, removed := diff(pair[0], pair[1])
			if len(added)+len(removed) > 0 {
				detail[name] = map[string]any{"added": added, "removed": removed}
			}
		}
		if len(detail) == 0 {
			saved = before
			return nil
		}
		encoded, err := json.Marshal(SoftwareLists{Debian: next.Debian, Pip: next.Pip, Npm: next.Npm})
		if err != nil {
			return err
		}
		if err := s.putSetting(ctx, tx, settingSoftware, string(encoded)); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, who, "software.update", "", detail, outcomeOK); err != nil {
			return err
		}
		if saved, err = s.readSoftware(ctx, tx); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return SoftwareLists{}, asError(err)
	}
	// 커밋한 뒤 파일로 내보낸다. 내보내기에 실패해도 서버가 다시 뜰 때 저장소 값으로 다시 쓴다.
	if err := software.Export(s.dir, saved.byKind()); err != nil {
		return SoftwareLists{}, internal(fmt.Errorf("saved, but could not write the lists for the image tool: %w", err))
	}
	return saved, nil
}

// SyncSoftwareFiles는 저장된 목록으로 내보내기 파일을 다시 쓴다. 서버가 뜰 때 부른다.
func (s *Store) SyncSoftwareFiles(ctx context.Context) error {
	s.softwareMu.Lock()
	defer s.softwareMu.Unlock()
	lists, err := s.readSoftware(ctx, s.db)
	if err != nil {
		return err
	}
	return software.Export(s.dir, lists.byKind())
}

// diff는 before에서 after로 가면서 생긴 추가·삭제 항목을 정렬해 돌려준다.
func diff(before, after []string) (added, removed []string) {
	added, removed = []string{}, []string{}
	for _, name := range after {
		if !slices.Contains(before, name) {
			added = append(added, name)
		}
	}
	for _, name := range before {
		if !slices.Contains(after, name) {
			removed = append(removed, name)
		}
	}
	return
}
