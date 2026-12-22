package daemon

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h)
	const stillActive = 259
	var code uint32
	return windows.GetExitCodeProcess(h, &code) == nil && code == stillActive
}

// checkPrivate has nothing to check: mode bits mean nothing on Windows, and
// the user profile's own ACL keeps other users out of the data dir.
func checkPrivate(*os.File) error { return nil }
