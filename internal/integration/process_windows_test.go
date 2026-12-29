package integration

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestEndedProcessWithAnOpenHandleIsNotRunning(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(h)
	pid := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if pidAlive(pid) {
		t.Fatal("an ended process counts as running")
	}
}
