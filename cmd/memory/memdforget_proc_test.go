package main

// Real processes, for what a simulated error cannot show: a killed forget, and two daemons
// started at once. Each child is this test binary; TestMain gives it its own runtime dir.

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	childDirEnv  = "MEMORY_TEST_CHILD_DIR"
	childKillEnv = "MEMORY_TEST_KILL_STEP"
)

func TestMemdForgetKilledChild(t *testing.T) {
	dir, step := os.Getenv(childDirEnv), os.Getenv(childKillEnv)
	if dir == "" || step == "" {
		t.Skip("runs as a child of TestMemdForgetKilled")
	}
	t.Setenv("MEMORY_DIR", dir)
	t.Setenv("CLAUDECODE", "")
	memdForgetStep = func(s string) error {
		if s == step {
			syscall.Kill(os.Getpid(), syscall.SIGKILL)
			time.Sleep(time.Minute)
		}
		return nil
	}
	runForget(t, "--match", secretWord, "--yes")
	t.Fatal("survived the kill")
}

func TestMemdForgetKilled(t *testing.T) {
	for _, step := range forgetSteps {
		t.Run(step, func(t *testing.T) {
			dir := seedForget(t)
			cmd := exec.Command(os.Args[0], "-test.run=^TestMemdForgetKilledChild$")
			cmd.Env = append(os.Environ(), childDirEnv+"="+dir, childKillEnv+"="+step)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(err.Error(), "killed") {
				t.Fatalf("child: %v\n%s", err, out)
			}
			if got := forgetCount(t, dir, `SELECT count(*) FROM observations`); got != 4 {
				t.Errorf("after the kill: %d observations, want all 4", got)
			}
			// The next forget works and clears what the killed one left.
			if code, out := runForget(t, "--match", secretWord, "--yes"); code != 0 {
				t.Fatalf("second forget:\n%s", out)
			}
			if hits := fileHas(t, dir, secretWord); len(hits) != 0 {
				t.Errorf("secret still in %v", hits)
			}
		})
	}
}

func TestMemdForgetWithDaemonUp(t *testing.T) {
	dir := seedForget(t)
	alive := memdPidAlive
	memdPidAlive = func(int) bool { return false } // the "daemon" is this test process
	t.Cleanup(func() { memdPidAlive = alive })
	sock, _ := startTestDaemon(t, dir)

	code, out := runForget(t, "--match", secretWord)
	if code != 0 || !strings.Contains(out, "from observations") {
		t.Fatalf("preview with the daemon up %d:\n%s", code, out)
	}
	if _, err := memGet(sock, "/healthz", time.Second); err != nil {
		t.Fatalf("a preview stopped the daemon: %v", err)
	}
	code, out = runForget(t, "--match", secretWord, "--yes")
	if code != 0 {
		t.Fatalf("forget with the daemon up %d:\n%s", code, out)
	}
	// Not restarted from this terminal, which lacks Claude Code's settings (excluded
	// directories among them); the next hook starts it, and the command says so.
	if !strings.Contains(out, "next Claude Code session you start") {
		t.Errorf("output does not say when memory records again:\n%s", out)
	}
	if _, err := memGet(sock, "/healthz", time.Second); err == nil {
		t.Error("a daemon answers after the forget")
	}
	if hits := fileHas(t, dir, secretWord); len(hits) != 0 {
		t.Errorf("secret still in %v", hits)
	}
}

func TestMemdServeChild(t *testing.T) {
	dir := os.Getenv(childDirEnv)
	if dir == "" || os.Getenv(childKillEnv) != "" {
		t.Skip("runs as a child of TestMemdTwoDaemonsAtOnce")
	}
	t.Setenv("MEMORY_DIR", dir)
	fastWorkers(t)
	memdUIAddr = freeLoopbackAddr(t)
	freeQuackURI(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := memdServe(ctx, dir, map[string]string{t.TempDir(): "a"}); err != nil {
		t.Logf("serve: %v", err)
		return
	}
	t.Log("served")
}

// Two daemons on one state dir, from different runtime dirs: one serves, the other leaves.
func TestMemdTwoDaemonsAtOnce(t *testing.T) {
	dir := t.TempDir()
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	var outs [2]bytes.Buffer
	var cmds [2]*exec.Cmd
	for i := range cmds {
		cmds[i] = exec.Command(os.Args[0], "-test.v", "-test.run=^TestMemdServeChild$")
		cmds[i].Env = append(os.Environ(), childDirEnv+"="+dir)
		cmds[i].Stdout, cmds[i].Stderr = &outs[i], &outs[i]
		if err := cmds[i].Start(); err != nil {
			t.Fatal(err)
		}
	}
	served := 0
	for i := range cmds {
		if err := cmds[i].Wait(); err != nil {
			t.Errorf("child %d: %v\n%s", i, err, outs[i].String())
		}
		if strings.Contains(outs[i].String(), ": served") {
			served++
		}
	}
	if served != 1 {
		t.Errorf("%d daemons served, want 1\n%s\n%s", served, outs[0].String(), outs[1].String())
	}
	if _, err := os.Stat(filepath.Join(dir, daemonRecordName)); !os.IsNotExist(err) {
		t.Errorf("daemon.json left: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, daemonErrorName)); err == nil {
		t.Errorf("the loser recorded a start failure: %s", b)
	}
}
