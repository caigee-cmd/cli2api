package qoder

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestExecProcessStopWaitsForExit(t *testing.T) {
	if os.Getenv("CLI2API_STOP_HELPER") == "1" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestExecProcessStopWaitsForExit$")
	cmd.Env = append(os.Environ(), "CLI2API_STOP_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	process := &execProcess{cmd: cmd, done: make(chan error, 1), exited: make(chan struct{})}
	go func() {
		process.done <- cmd.Wait()
		close(process.done)
		close(process.exited)
	}()
	if err := process.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case <-process.exited:
	default:
		t.Fatal("Stop returned before the child process exited")
	}
	if process.PID() == 0 {
		t.Fatal("PID disappeared before Stop")
	}
}
