package daemon

import (
	"os"
	"os/exec"
	"testing"
)

// deadPID is the pid of a process that has already ended.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}
