package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/lawnect/sandboxer/internal/admin"
	"github.com/lawnect/sandboxer/internal/session"
)

// Directory는 관리 콘솔 저장소를 프록시 세션의 호스트 목록으로 쓰게 하는 어댑터다.
// 호스트의 공개키는 저장소(SQLite)에서만 읽는다. 바깥 호출은 없다.
type Directory struct{ Store *admin.Store }

// Key는 [session.Directory]를 채운다.
func (d Directory) Key(ctx context.Context, hostID, kid string) (session.Key, error) {
	key, err := d.Store.VerificationKey(ctx, hostID, kid)
	switch {
	case errors.Is(err, admin.ErrNoSuchHost):
		return session.Key{}, session.ErrUnknownHost
	case errors.Is(err, admin.ErrHostDisabled):
		return session.Key{}, session.ErrHostDisabled
	case errors.Is(err, admin.ErrNoSuchKey):
		return session.Key{}, session.ErrUnknownKey
	case err != nil:
		return session.Key{}, err
	}
	return session.Key{Algorithm: key.Algorithm, Public: key.Public}, nil
}

// WatchHosts는 콘솔에서 호스트를 끄거나 지우거나 키를 지우면 열린 세션을 곧바로 다시 확인하게 한다(재시작이 필요 없다).
// 확인은 저장소를 다시 읽으므로 알림을 부른 쓰기와 따로 비동기로 돈다.
func WatchHosts(store *admin.Store, sessions *session.Manager) {
	store.OnHostsChanged(func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			sessions.Revalidate(ctx)
		}()
	})
	slog.Debug("proxy sessions follow host changes in the admin console")
}
