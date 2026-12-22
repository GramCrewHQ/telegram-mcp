package mtproto

import (
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tgerr"
)

func TestErrorClassHasNoText(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{tgerr.New(420, "FLOOD_WAIT_30"), ClassFloodWait},
		{fmt.Errorf("check: %w", auth.ErrPasswordInvalid), Class2FABadPassword},
		{tgerr.New(400, "PASSWORD_HASH_INVALID"), Class2FABadPassword},
		{tgerr.New(401, "SESSION_REVOKED"), ClassSessionRevoked},
		{errReauthenticate, ClassSessionRevoked},
		{tgerr.New(500, "INTERNAL"), ClassTelegramServer},
		{tgerr.New(400, "PEER_ID_INVALID"), ClassTelegramRequest},
		{fmt.Errorf("read: %w", io.EOF), ClassNetwork},
		{ErrForbiddenWrite, ClassBlockedByGuard},
		{errors.New("open /nonexistent/x: denied"), ClassInternal},
	} {
		if got := ErrorClass(tc.err); got != tc.want {
			t.Errorf("ErrorClass(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
