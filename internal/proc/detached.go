package proc

import (
	"os/exec"
	"runtime"
	"syscall"
)

// StartDetached starts a program that nobody waits for. It has its own session, so it goes on when
// this process or its terminal ends, and a low priority for the processor and the disk. It runs in
// the folder "/", so env must not have relative paths.
func StartDetached(env []string, name string, args ...string) error {
	argv := []string{"nice", "-n", "19"}
	if runtime.GOOS == "darwin" {
		// The clamp also lowers the disk priority. "background" could take hours on a busy disk.
		argv = []string{"/usr/sbin/taskpolicy", "-c", "utility"}
	}
	argv = append(append(argv, name), args...)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = "/" // it must not keep a worktree or a disk in use
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
