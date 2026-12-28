package cli

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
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

	for _, name := range []string{"read", "alone", "background", "interrupt", "caught", "suspend", "loop", "loop-null", "pipeline", "timeout-tree", "term", "hup", "trap"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, python, "-c", ptySlotTest, bin, name)
			cmd.Dir = repo
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("terminal session failed: %v\n%s", err, out)
			}
		})
	}
}

// A real interactive shell supplies job control and keeps the caller in a
// different process group from each foreground job.
const ptySlotTest = `
import errno, os, pty, re, select, shlex, signal, sys, time
binary, case = sys.argv[1:]
pid, master = pty.fork()
if pid == 0:
    os.environ['PS1'] = ''
    os.environ['LC_ALL'] = 'C'
    os.execv('/bin/sh', ['/bin/sh', '-i'])

output = b''
groups = set()
children = set()
def send(data):
    os.write(master, data.encode())
def wait_for(pattern, timeout=6):
    global output
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        match = re.search(pattern, output)
        if match:
            return match
        ready, _, _ = select.select([master], [], [], 0.1)
        if not ready:
            continue
        try:
            groups.add(os.tcgetpgrp(master))
            data = os.read(master, 4096)
        except OSError as e:
            if e.errno == errno.EIO:
                break
            raise
        if not data:
            break
        output += data
        os.write(1, data)
    raise RuntimeError('did not see %r' % pattern)
def command(script):
    send(script + '; printf "SHELL_STATUS:%s\\n" "$?"\n')
def slot(script, limit='6s'):
    return shlex.quote(binary) + ' slot --timeout ' + limit + ' -- ' + script

def py(code):
    return shlex.quote(sys.executable) + ' -c ' + shlex.quote(code)

try:
    send('set +H; stty -echo; echo SHELL_READY\n')
    wait_for(rb'(?:^|\n)SHELL_READY\r?\n')
    if case in ('read', 'alone'):
        job = slot("sh -c 'echo CHILD_READY; read x; echo got:$x'")
        command(job.replace('--timeout 6s', '--alone') if case == 'alone' else job)
        wait_for(rb'CHILD_READY\r?\n')
        send('hello\n')
        wait_for(rb'got:hello\r?\n')
        wait_for(rb'SHELL_STATUS:0\r?\n')
    elif case == 'background':
        check = py('import os,sys; sys.exit(os.tcgetpgrp(0) == os.getpgrp())')
        command(slot(check) + ' & wait $!')
        wait_for(rb'SHELL_STATUS:0\r?\n')
    elif case == 'caught':
        code = "import os,signal,time; signal.signal(signal.SIGINT,lambda *_: os.write(1,b'CAUGHT\\n')); print('CHILD_READY',flush=True); time.sleep(0.6)"
        command(slot(py(code)))
        wait_for(rb'CHILD_READY\r?\n')
        send('\x03')
        wait_for(rb'SHELL_STATUS:0\r?\n')
        if output.count(b'CAUGHT') != 1:
            raise RuntimeError('expected one interrupt')
    elif case in ('interrupt', 'suspend', 'loop', 'loop-null'):
        child = py("import os,signal,time; signal.signal(signal.SIGINT,signal.SIG_DFL); signal.signal(signal.SIGCONT,lambda *_: os.write(1,b'CHILD_CONTINUED\\n')); print('CHILD_READY',flush=True); time.sleep(30)")
        job = slot(child) if case == 'suspend' else slot("sh -c 'echo CHILD_READY; exec sleep 30'")
        if case in ('loop', 'loop-null'):
            redirect = ' </dev/null' if case == 'loop-null' else ''
            inner = 'for i in 1 2; do echo ITERATION:$i; ' + job + redirect + '; done; echo LOOP_FINISHED'
            job = 'sh -c ' + shlex.quote(inner)
        command(job)
        wait_for(rb'CHILD_READY\r?\n')
        if case == 'suspend':
            send('\x1a')
            wait_for(rb'Stopped', 4)
            send('echo SHELL_AFTER_STOP\n')
            wait_for(rb'SHELL_AFTER_STOP\r?\n')
            command('fg')
            wait_for(rb'CHILD_CONTINUED\r?\n')
        send('\x03')
        wait_for(rb'SHELL_STATUS:130\r?\n')
        if case in ('loop', 'loop-null') and re.search(rb'(^|\n)(ITERATION:2|LOOP_FINISHED)\r?\n', output):
            raise RuntimeError('interrupt did not stop the loop')
    elif case == 'pipeline':
        command(slot("sh -c 'echo start; sleep 30'", '2s') + " | sh -c 'read x; echo PAGER_READY; read x </dev/tty; echo pager:$x; cat'")
        wait_for(rb'PAGER_READY\r?\n')
        send('hello\n')
        wait_for(rb'pager:hello\r?\n')
        wait_for(rb'SHELL_STATUS:0\r?\n', 5)
        if b'stopped' not in output:
            raise RuntimeError('missing timeout message')
    elif case == 'timeout-tree':
        code = "import os,signal,time; signal.signal(signal.SIGTERM,signal.SIG_IGN); p=os.fork(); p or os.fork(); print('TREE_PID:%d' % os.getpid(),flush=True); time.sleep(30)"
        command(slot(py(code), '2s'))
        wait_for(rb'(?:TREE_PID:\d+\r?\n.*){3}', 4)
        children.update(int(x) for x in re.findall(rb'TREE_PID:(\d+)', output))
        if len(children) != 3:
            raise RuntimeError('missing process in tree')
        wait_for(rb'SHELL_STATUS:124\r?\n', 5)
        deadline = time.monotonic() + 2
        while children and time.monotonic() < deadline:
            for child_pid in list(children):
                try: os.kill(child_pid, 0)
                except ProcessLookupError: children.remove(child_pid)
            time.sleep(0.05)
        if children:
            raise RuntimeError('descendants survived timeout: %r' % children)
    elif case in ('term', 'hup'):
        sig = signal.SIGTERM if case == 'term' else signal.SIGHUP
        code = "import os,signal,time; signal.signal(%d,lambda *_: exit(37)); print('PARENT_PID:%%d' %% os.getppid(),flush=True); time.sleep(30)" % sig
        command(slot(py(code)))
        match = wait_for(rb'PARENT_PID:(\d+)\r?\n')
        os.kill(int(match.group(1)), sig)
        wait_for(rb'SHELL_STATUS:37\r?\n')
    elif case == 'trap':
        command(slot("sh -c 'kill -TRAP $$'"))
        wait_for(rb'SHELL_STATUS:133\r?\n')
        if re.search(rb'goroutine \d+ \[', output):
            raise RuntimeError('SIGTRAP produced a Go goroutine dump')
    send('echo CALLER_ALIVE\n')
    wait_for(rb'CALLER_ALIVE\r?\n')
finally:
    os.close(master)
    for child_pid in children:
        try: os.kill(child_pid, signal.SIGKILL)
        except ProcessLookupError: pass
    if b'CALLER_ALIVE' not in output:
        for group in groups | {pid}:
            if group > 0:
                try: os.killpg(group, signal.SIGKILL)
                except ProcessLookupError: pass
    os.waitpid(pid, 0)
`
