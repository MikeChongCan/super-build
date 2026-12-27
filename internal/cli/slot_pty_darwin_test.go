package cli

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTimedSlotTerminal(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the pseudo-terminal test")
	}
	bin := filepath.Join(t.TempDir(), "super-build")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/super-build").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	repo := newRepo(t, "App")
	t.Setenv("SUPER_BUILD_SLOTS_DIR", filepath.Join(t.TempDir(), "slots"))
	t.Setenv("SUPER_BUILD_MAX_PARALLEL", "1")
	t.Setenv("SUPER_BUILD_KILL_GRACE_MS", "100")

	for _, tc := range []struct {
		name, want string
	}{
		{"read", "RESULT:0:restored"},
		{"alone", "RESULT:0:restored"},
		{"background", "RESULT:0:restored"},
		{"interrupt", "RESULT:130:restored"},
		{"timeout", "RESULT:124:restored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(python, "-c", ptySlotTest, bin, tc.name)
			cmd.Dir = repo
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), tc.want) || !strings.Contains(string(out), "SHELL_GOT:again") {
				t.Fatalf("terminal session failed: %v\n%s", err, out)
			}
			if (tc.name == "read" || tc.name == "alone") && !strings.Contains(string(out), "got:hello") {
				t.Fatalf("terminal read failed:\n%s", out)
			}
		})
	}
}

// The session leader acts as a shell, keeping super-build in its own foreground
// group so the test detects both background reads and failure to restore it.
const ptySlotTest = `
import errno, os, pty, select, signal, sys, time
binary, case = sys.argv[1:]
pid, master = pty.fork()
if pid == 0:
    signal.signal(signal.SIGTTOU, signal.SIG_IGN)
    r, w = os.pipe()
    child = os.fork()
    if child == 0:
        os.close(w)
        os.setpgid(0, 0)
        os.read(r, 1)
        signal.signal(signal.SIGTTOU, signal.SIG_DFL)
        limit = '1s' if case == 'timeout' else '6s'
        flags = ['--alone'] if case == 'alone' else ['--timeout', limit]
        script = 'echo CHILD_READY; read x; echo "got:$x"'
        if case == 'background':
            script = 'exec "$1" -c "import os, sys; sys.exit(os.tcgetpgrp(0) == os.getpgrp())"'
        os.execv(binary, [binary, 'slot', *flags, '--', 'sh', '-c', script, 'sh', sys.executable])
    os.close(r)
    os.setpgid(child, child)
    foreground = os.getpgrp() if case == "background" else child
    os.tcsetpgrp(0, foreground)
    os.write(w, b'x')
    os.close(w)
    print('SLOT_PID:%d' % child, flush=True)
    _, status = os.waitpid(child, 0)
    restored = os.tcgetpgrp(0) == foreground
    os.tcsetpgrp(0, os.getpgrp())
    print('RESULT:%d:%s' % (os.waitstatus_to_exitcode(status), 'restored' if restored else 'not-restored'), flush=True)
    print('SHELL_READY', flush=True)
    print('SHELL_GOT:' + sys.stdin.readline().strip(), flush=True)
    os._exit(0)

output = b''
sent_child = sent_shell = False
deadline = time.monotonic() + 9
try:
    while time.monotonic() < deadline:
        ready, _, _ = select.select([master], [], [], 0.1)
        if not ready:
            continue
        try:
            data = os.read(master, 4096)
        except OSError as e:
            if e.errno == errno.EIO:
                break
            raise
        if not data:
            break
        output += data
        if b'CHILD_READY' in output and not sent_child:
            sent_child = True
            if case in ('read', 'alone'):
                os.write(master, b'hello\n')
            elif case == 'interrupt':
                os.write(master, b'\x03')
        if b'SHELL_READY' in output and not sent_shell:
            sent_shell = True
            os.write(master, b'again\n')
    else:
        raise RuntimeError('terminal session timed out')
finally:
    import re
    match = re.search(rb'SLOT_PID:(\d+)', output)
    if match and b'RESULT:' not in output:
        try: os.killpg(int(match.group(1)), signal.SIGKILL)
        except ProcessLookupError: pass
    try: os.kill(pid, signal.SIGKILL)
    except ProcessLookupError: pass
    os.waitpid(pid, 0)
    sys.stdout.buffer.write(output)
`
